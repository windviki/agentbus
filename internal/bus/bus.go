// Package bus implements the in-memory session registry and message-routing
// core of agentbus: unique naming, per-session inboxes, presence (pid or TTL
// liveness), rate limiting, dedupe, and a persistable snapshot.
package bus

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/windviki/agentbus/internal/pathutil"
	"github.com/windviki/agentbus/internal/procinfo"
)

var (
	ErrUnknownSession = errors.New("unknown session")
	ErrNameTaken      = errors.New("name taken")
	ErrRateLimited    = errors.New("rate limited")
	ErrBadInput       = errors.New("bad input")
	ErrNotUnread      = errors.New("message is not unread")
)

const (
	MaxBody      = 8192
	MaxStatus    = 200
	InboxCap     = 200
	MineCap      = 5
	RecentCap    = 300
	NameMax      = 32
	dupWindowS   = 60
	claimTTL     = 30
	fileTouchTTL = 10 * 60
)

// Msg is one message on the bus. The JSON field names follow the A2A message
// envelope where sensible (messageId, replyTo, kind) so the HTTP/A2A boundary
// can map losslessly.
type WorkContext struct {
	Cwd    string `json:"cwd,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
	Status string `json:"status,omitempty"`
}

type Delivery struct {
	Driver   string `json:"driver"`
	Address  string `json:"address,omitempty"`
	NativeID string `json:"native_id,omitempty"`
	Wake     string `json:"wake,omitempty"`
	Token    string `json:"-"`
}

type Receipt struct {
	State     string `json:"state"`
	Driver    string `json:"driver,omitempty"`
	Error     string `json:"error,omitempty"`
	UpdatedAt int64  `json:"updated_at"`
}

const (
	DeliveryQueued   = "queued"
	DeliveryPushing  = "pushing"
	DeliveryAccepted = "accepted"
)

type Msg struct {
	ID      string `json:"messageId"`
	ReplyTo string `json:"replyTo,omitempty"`
	From    string `json:"from"`
	To      string `json:"to"` // session name or "all"
	Kind    string `json:"kind,omitempty"`
	// Recipients is how many inboxes the message reached (1 for a direct
	// message or the human side, N for a broadcast). The dashboard uses it to
	// show the difference between a broadcast and a one-to-one message.
	Recipients int          `json:"recipients,omitempty"`
	Body       string       `json:"body"`
	Ts         int64        `json:"ts"`
	Context    *WorkContext `json:"context,omitempty"`
}

// Message kinds — they drive delivery behaviour (see docs/design.md "delivery
// ladder"): urgent, and a request addressed directly to one session, may wake
// an idle session via the Stop hook; chat, notice, reply and broadcast
// requests are injected at the next natural boundary (next tool call / next
// prompt).
const (
	KindChat    = "chat"    // default conversation message
	KindRequest = "request" // expects an answer (agentbus ask)
	KindReply   = "reply"   // answer to a request (carries ReplyTo)
	KindNotice  = "notice"  // one-way FYI, no reply expected
	KindUrgent  = "urgent"  // may wake an idle session (human interrupt)
)

func ValidKind(k string) bool {
	switch k {
	case KindChat, KindRequest, KindReply, KindNotice, KindUrgent:
		return true
	}
	return false
}

// HasUrgent reports whether any message in the list is urgent.
func HasUrgent(msgs []Msg) bool {
	for _, m := range msgs {
		if m.Kind == KindUrgent {
			return true
		}
	}
	return false
}

// WakesIdle reports whether a queued batch should interrupt an idle session
// named name. Urgent messages always wake. A request wakes only when it is
// addressed directly to this session: asking one specific peer a question
// implies an answer is needed even if that peer has already stopped. Broadcast
// requests deliberately do not wake every idle session — N wakes for one
// message is expensive, and a request storm is worse than a slow answer.
func WakesIdle(msgs []Msg, name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	for _, m := range msgs {
		if m.Kind == KindUrgent {
			return true
		}
		if name != "" && m.Kind == KindRequest && m.To != "all" && strings.EqualFold(m.To, name) {
			return true
		}
	}
	return false
}

func WakesIdlePolicy(msgs []Msg, name, policy string) bool {
	switch policy {
	case "all":
		return len(msgs) > 0
	case "urgent":
		return HasUrgent(msgs)
	default:
		return WakesIdle(msgs, name)
	}
}

// Activity states a harness can report. Presence answers "does this session
// still exist"; state answers "is it doing something right now". A harness
// tells the bus at turn boundaries: working while a turn runs, idle once it
// sits at the prompt. Idle is not death — a directed request may still wake
// it (the DSH plugin steers an idle agent), so idle sessions stay registered
// and addressable; they are just not shown as parallel work by default.
const (
	StateWorking = "working"
	StateIdle    = "idle"
)

// Session is one agent session on the bus. ID is a stable client-side key
// ("sid:<uuid>" from a hook session id, or "pid:<pid>:<start>"); Name is the
// short human/agent-facing handle messages are addressed to.
type Session struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Agent    string    `json:"agent,omitempty"`
	Cwd      string    `json:"cwd,omitempty"`
	Repo     string    `json:"repo,omitempty"` // git common dir (groups worktrees)
	Branch   string    `json:"branch,omitempty"`
	Pid      int       `json:"pid,omitempty"`
	PidStart string    `json:"pid_start,omitempty"`
	Status   string    `json:"status,omitempty"`
	Delivery *Delivery `json:"delivery,omitempty"`
	// State is the activity state last asserted by the harness ("working" or
	// "idle"); StateAt is when it entered that state (unchanged by repeated
	// assertions of the same state, so it means "since").
	State   string `json:"state,omitempty"`
	StateAt int64  `json:"state_at,omitempty"`
	// Working is derived on read (Who): true while the session is inside a
	// turn. It is never persisted.
	Working   bool  `json:"working,omitempty"`
	CreatedAt int64 `json:"created_at"`
	LastSeen  int64 `json:"last_seen"`
}

// FileOverlap describes another active session that recently touched the same
// file path within the ephemeral overlap TTL.
type FileOverlap struct {
	Session string `json:"session"`
	Agent   string `json:"agent,omitempty"`
	Path    string `json:"path"`
	AgeSec  int64  `json:"age_sec"`
}

type fileTouch struct {
	repo string
	ts   int64
}

// Options tunes bus behaviour (injected by tests).
type Options struct {
	Now            func() time.Time
	PidAlive       func(pid int, start string) bool
	TTLSeconds     int64 // sessions without a pid expire after this idle time
	IdleTTLSeconds int64 // StateIdle sessions expire after this idle time even when pid is alive (0 disables)
	MsgTTLSeconds  int64
	TombTTLSeconds int64 // freed names stay reserved this long
	RatePerMinute  int
	// BusyTTLSeconds bounds how long a "working" assertion stays credible
	// without any further hook/activity (checked against LastSeen). A crashed
	// or killed turn must not look like parallel work forever.
	BusyTTLSeconds int64
	// UnknownActiveSeconds is the fallback for clients that report no state
	// (older binaries, MCP-only harnesses, manual register): recent bus
	// activity counts as working, older presences count as idle.
	UnknownActiveSeconds int64
	// ReapInterval throttles lazy reaping inside bus operations (0 = no throttle).
	ReapInterval time.Duration
}

func envInt64(name string, def int64, allowZero bool) int64 {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return def
	}
	if v < 0 || (!allowZero && v == 0) {
		return def
	}
	return v
}

func DefaultOptions() Options {
	return Options{
		Now:                  time.Now,
		PidAlive:             procinfo.Alive,
		TTLSeconds:           6 * 3600,
		IdleTTLSeconds:       envInt64("AGENTBUS_IDLE_TTL", 24*3600, true),
		MsgTTLSeconds:        6 * 3600,
		TombTTLSeconds:       3600,
		RatePerMinute:        20,
		BusyTTLSeconds:       envInt64("AGENTBUS_BUSY_TTL", 1200, false),
		UnknownActiveSeconds: 10 * 60,
		ReapInterval:         5 * time.Second,
	}
}

// State is the persistable snapshot of the bus.
type State struct {
	Version  int                           `json:"version"`
	Seq      int64                         `json:"seq"`
	Sessions []*Session                    `json:"sessions"`
	Inboxes  map[string][]Msg              `json:"inboxes"`
	Mine     map[string][]Msg              `json:"mine,omitempty"`
	Recent   []Msg                         `json:"recent,omitempty"`
	Receipts map[string]map[string]Receipt `json:"receipts,omitempty"`
	Tomb     map[string]int64              `json:"tomb"`
}

type claim struct {
	owner   string
	expires int64
}

type dupEntry struct {
	m  Msg
	ts int64
}

type Bus struct {
	mu       sync.Mutex
	opt      Options
	sess     map[string]*Session // by ID
	byName   map[string]*Session
	inbox    map[string][]Msg // by name
	mine     map[string][]Msg // recently accepted, by name
	claims   map[string]map[string]claim
	receipts map[string]map[string]Receipt
	tomb     map[string]int64 // name -> free-at unix
	recent   []Msg
	rates    map[string][]int64
	dup      map[string]dupEntry
	touches  map[string]map[string]fileTouch // ephemeral: absPath -> sessionID -> touch
	notify   chan struct{}                   // closed & replaced under b.mu on wake events
	lastReap time.Time
	seq      int64
}

func New(o Options) *Bus {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.PidAlive == nil {
		o.PidAlive = func(int, string) bool { return true }
	}
	if o.TTLSeconds <= 0 {
		o.TTLSeconds = 6 * 3600
	}
	if o.MsgTTLSeconds <= 0 {
		o.MsgTTLSeconds = 6 * 3600
	}
	if o.TombTTLSeconds <= 0 {
		o.TombTTLSeconds = 3600
	}
	if o.RatePerMinute <= 0 {
		o.RatePerMinute = 20
	}
	if o.BusyTTLSeconds <= 0 {
		o.BusyTTLSeconds = 1200
	}
	if o.UnknownActiveSeconds <= 0 {
		o.UnknownActiveSeconds = 10 * 60
	}
	return &Bus{
		opt:      o,
		sess:     map[string]*Session{},
		byName:   map[string]*Session{},
		inbox:    map[string][]Msg{},
		mine:     map[string][]Msg{},
		claims:   map[string]map[string]claim{},
		receipts: map[string]map[string]Receipt{},
		tomb:     map[string]int64{},
		rates:    map[string][]int64{},
		dup:      map[string]dupEntry{},
		notify:   make(chan struct{}),
	}
}

func (b *Bus) notifyLocked() {
	if b.notify != nil {
		close(b.notify)
	}
	b.notify = make(chan struct{})
}

func cloneSession(s *Session) *Session {
	if s == nil {
		return nil
	}
	cp := *s
	if s.Delivery != nil {
		d := *s.Delivery
		cp.Delivery = &d
	}
	return &cp
}

func (b *Bus) now() int64 { return b.opt.Now().Unix() }

// Register creates a session or refreshes an existing one (idempotent by ID).
// want may be empty (auto name). The second return value is the originally
// requested name when a collision forced a rename.
func (b *Bus) Register(id, want, agent, cwd, branch string, pid int, pidStart string) (*Session, string, error) {
	if id == "" {
		return nil, "", fmt.Errorf("%w: empty session id", ErrBadInput)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reapLocked(false)
	if s := b.sess[id]; s != nil {
		s.LastSeen = b.now()
		if agent != "" {
			s.Agent = agent
		}
		if cwd != "" {
			s.Cwd = cwd
		}
		if branch != "" {
			s.Branch = branch
		}
		if pid != 0 {
			s.Pid, s.PidStart = pid, pidStart
		}
		return cloneSession(s), "", nil
	}
	name, renamed, err := b.pickNameLocked(want)
	if err != nil {
		return nil, "", err
	}
	n := b.now()
	s := &Session{
		ID: id, Name: name, Agent: agent, Cwd: cwd, Branch: branch,
		Pid: pid, PidStart: pidStart, CreatedAt: n, LastSeen: n,
	}
	b.sess[id] = s
	b.byName[name] = s
	return cloneSession(s), renamed, nil
}

// SetRepo records the repo identity (git common dir) for workspace-aware
// discovery. It is optional and backward compatible with old state files.
func (b *Bus) SetRepo(id, repo string) {
	if repo == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if s := b.sess[id]; s != nil {
		s.Repo = repo
	}
}

func (b *Bus) SetDelivery(id string, d Delivery) error {
	if d.Driver == "" {
		return fmt.Errorf("%w: empty delivery driver", ErrBadInput)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sess[id]
	if s == nil {
		return fmt.Errorf("%w: %s", ErrUnknownSession, id)
	}
	cp := d
	s.Delivery = &cp
	return nil
}

// NameOf resolves a session id to its display name.
func (b *Bus) NameOf(id string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sess[id]
	if s == nil {
		return "", false
	}
	return s.Name, true
}

// SetState records the activity state the session's harness reports. Hooks
// call it at turn boundaries: "working" when a prompt or tool call starts,
// "idle" when the turn finishes. Repeating the same state only refreshes
// presence, so StateAt keeps meaning "when this state began" even when an
// idle poller re-asserts idle every few seconds.
func (b *Bus) SetState(id, state string) (*Session, error) {
	state = strings.ToLower(strings.TrimSpace(state))
	if state != StateWorking && state != StateIdle {
		return nil, fmt.Errorf("%w: state must be %q or %q", ErrBadInput, StateWorking, StateIdle)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reapLocked(false)
	s := b.sess[id]
	if s == nil {
		return nil, fmt.Errorf("%w: %s", ErrUnknownSession, id)
	}
	now := b.now()
	s.LastSeen = now
	changed := s.State != state
	if changed {
		s.State, s.StateAt = state, now
	}
	if state == StateIdle {
		b.clearTouchesLocked(s.ID)
	}
	if changed {
		b.notifyLocked()
	}
	return cloneSession(s), nil
}

// workingLocked derives "is this session inside a turn right now".
func (b *Bus) workingLocked(s *Session, now int64) bool {
	switch s.State {
	case StateWorking:
		// A stale LastSeen means the turn was abandoned without a Stop hook
		// (crash, killed host) or went quiet for > BusyTTLSeconds: do not keep
		// advertising it as parallel work. StateAt stays unchanged so callers
		// can still display how long the turn has been running.
		return now-s.LastSeen <= b.opt.BusyTTLSeconds
	case StateIdle:
		return false
	default:
		// No state was ever reported (older client, MCP-only harness, manual
		// register): recent bus activity is the only signal available.
		return now-s.LastSeen <= b.opt.UnknownActiveSeconds
	}
}

// Announce publishes/updates the session's status ("doing X in worktree Y").
func (b *Bus) Announce(id, status string) (*Session, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reapLocked(false)
	s := b.sess[id]
	if s == nil {
		return nil, fmt.Errorf("%w: %s", ErrUnknownSession, id)
	}
	s.Status = Trunc(strings.TrimSpace(status), MaxStatus)
	s.LastSeen = b.now()
	return cloneSession(s), nil
}

// Send routes one message. to = "all" broadcasts to every live session except
// the sender. kind selects the delivery class (chat/request/reply/notice/
// urgent); replyTo correlates a reply with the message it answers. Returns
// the message, recipient count, and whether it was dropped as a duplicate of
// a recent identical send.
func (b *Bus) Send(from, to, body, kind, replyTo string) (Msg, int, bool, error) {
	m, n, _, dup, err := b.SendScoped(from, to, body, kind, replyTo, "", true)
	return m, n, dup, err
}

// SendScoped routes one message with optional repository-scoped broadcasting.
// When to == "all" and !global, if repo != "" (or the sender session has a
// Repo set), only peers in that same repo receive the broadcast and the number
// of skipped cross-repo peers is returned. If global == true or no repo scope
// applies, broadcasts reach all live peers.
func (b *Bus) SendScoped(from, to, body, kind, replyTo, repo string, global bool) (Msg, int, int, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reapLocked(false)

	body = strings.TrimSpace(body)
	if body == "" || len(body) > MaxBody {
		return Msg{}, 0, 0, false, fmt.Errorf("%w: body must be 1..%d bytes", ErrBadInput, MaxBody)
	}
	from = NormName(from)
	if from == "" {
		return Msg{}, 0, 0, false, fmt.Errorf("%w: empty sender", ErrBadInput)
	}
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "" {
		kind = KindChat
	}
	if !ValidKind(kind) {
		return Msg{}, 0, 0, false, fmt.Errorf("%w: kind must be chat|request|reply|notice|urgent", ErrBadInput)
	}
	now := b.now()
	if !b.allowRateLocked(from, now) {
		return Msg{}, 0, 0, false, fmt.Errorf("%w: over %d msgs/min from %q — pause and summarize", ErrRateLimited, b.opt.RatePerMinute, from)
	}
	to = strings.ToLower(strings.TrimSpace(to))
	broadcast := to == "" || to == "all" || to == "#all"
	dest := to
	if broadcast {
		dest = "all"
	}
	// "user" is the human side of the bus: there is no session process to
	// deliver to, but the message belongs in the global log/dashboard so a
	// human can read it. This makes `agentbus reply` work for human messages
	// (for example an urgent interrupt sent from the CLI/dashboard).
	human := dest == "user" || dest == "user-web"
	m := Msg{ID: b.nextIDLocked(), ReplyTo: replyTo, From: from, To: dest, Kind: kind, Body: body, Ts: now}
	sender := b.byName[from]
	if sender != nil {
		m.Context = &WorkContext{Cwd: sender.Cwd, Repo: sender.Repo, Branch: sender.Branch, Status: sender.Status}
	}

	scopeRepo := ""
	if broadcast && !global {
		scopeRepo = strings.TrimSpace(repo)
		if scopeRepo == "" && sender != nil {
			scopeRepo = sender.Repo
		}
	}

	scopeKey := ""
	if scopeRepo != "" {
		scopeKey = "repo:" + pathutil.Key(scopeRepo)
	}
	key := from + "\x00" + dest + "\x00" + kind + "\x00" + scopeKey + "\x00" + body
	if d, ok := b.dup[key]; ok && now-d.ts < dupWindowS {
		return d.m, 0, 0, true, nil
	}

	var targets []*Session
	skipped := 0
	if human {
		// no session inbox; the message is delivered to the log below
	} else if broadcast {
		for _, s := range b.sess {
			if s.Name == from {
				continue
			}
			if scopeRepo != "" && !pathutil.Equal(s.Repo, scopeRepo) {
				skipped++
				continue
			}
			targets = append(targets, s)
		}
	} else {
		t := b.byName[dest]
		if t == nil {
			return Msg{}, 0, 0, false, fmt.Errorf("%w: no live session %q%s", ErrUnknownSession, dest, b.suggestLocked(dest))
		}
		targets = []*Session{t}
	}
	// Record the audience once, so every copy (inbox, recent log, state.json,
	// dashboard) agrees on broadcast vs one-to-one.
	if human {
		m.Recipients = 1
	} else {
		m.Recipients = len(targets)
	}
	for _, t := range targets {
		q := append(b.inbox[t.Name], m)
		if len(q) > InboxCap {
			q = q[len(q)-InboxCap:]
		}
		b.inbox[t.Name] = q
		b.setReceiptLocked(m.ID, t.Name, Receipt{State: DeliveryQueued, UpdatedAt: now})
	}
	b.appendRecentLocked(m)
	b.dup[key] = dupEntry{m, now}
	b.bumpRateLocked(from, now)
	if len(targets) > 0 {
		b.notifyLocked()
	}
	if human {
		return m, 1, 0, false, nil
	}
	return m, len(targets), skipped, false, nil
}

type PollOptions struct {
	Ack        bool
	Wait       time.Duration
	WakeOnly   bool
	WakePolicy string
	ActiveOnly bool
	Claim      string
	Driver     string
}

// Poll fetches pending messages for a session. With ack=true they are removed
// from the inbox (and remembered as accepted). wait > 0 long-polls.
func (b *Bus) Poll(id string, ack bool, wait time.Duration) ([]Msg, string, error) {
	return b.PollWithOptions(id, PollOptions{Ack: ack, Wait: wait})
}

// PollWithOptions can restrict delivery to messages that may wake an idle
// session, stop an async watcher when its turn ends, or claim a batch for a
// native push driver. Claimed messages are invisible to every other consumer
// until the driver accepts or releases them (or the short claim expires).
func (b *Bus) PollWithOptions(id string, opt PollOptions) ([]Msg, string, error) {
	return b.PollWithContext(context.Background(), id, opt)
}

// PollWithContext is like PollWithOptions, but wakes immediately on bus events
// (message enqueue, state transition, session leave) and cancels cleanly if
// ctx is done — never acking or claiming messages after cancellation.
func (b *Bus) PollWithContext(ctx context.Context, id string, opt PollOptions) ([]Msg, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := b.opt.Now().Add(opt.Wait)
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		b.mu.Lock()
		b.reapLocked(false)
		s := b.sess[id]
		if s == nil {
			b.mu.Unlock()
			return nil, "", fmt.Errorf("%w: %s", ErrUnknownSession, id)
		}
		name := s.Name
		now := b.now()
		s.LastSeen = now
		if opt.ActiveOnly && !b.workingLocked(s, now) {
			b.mu.Unlock()
			return nil, name, nil
		}
		q := b.unclaimedLocked(name, now)
		if len(q) > 0 && (!opt.WakeOnly || WakesIdlePolicy(q, name, opt.WakePolicy)) {
			if err := ctx.Err(); err != nil {
				b.mu.Unlock()
				return nil, name, err
			}
			msgs := append([]Msg(nil), q...)
			switch {
			case opt.Claim != "":
				claims := b.claims[name]
				if claims == nil {
					claims = map[string]claim{}
					b.claims[name] = claims
				}
				for _, m := range msgs {
					claims[m.ID] = claim{owner: opt.Claim, expires: now + claimTTL}
					b.setReceiptLocked(m.ID, name, Receipt{State: DeliveryPushing, Driver: opt.Driver, UpdatedAt: now})
				}
			case opt.Ack:
				b.removeFromInboxLocked(name, msgs)
				b.rememberAcceptedLocked(name, msgs)
				for _, m := range msgs {
					b.setReceiptLocked(m.ID, name, Receipt{State: DeliveryAccepted, Driver: "hook", UpdatedAt: now})
				}
			}
			b.mu.Unlock()
			return msgs, name, nil
		}
		ch := b.notify
		waitDur := deadline.Sub(b.opt.Now())
		if waitDur > 0 {
			if claimRem := b.nextClaimExpiryLocked(name, now); claimRem > 0 && claimRem < waitDur {
				waitDur = claimRem
			}
		}
		b.mu.Unlock()
		if waitDur <= 0 {
			return nil, name, nil
		}
		if timer == nil {
			timer = time.NewTimer(waitDur)
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(waitDur)
		}
		select {
		case <-ctx.Done():
			return nil, name, ctx.Err()
		case <-ch:
		case <-timer.C:
		}
	}
}

func (b *Bus) nextClaimExpiryLocked(name string, now int64) time.Duration {
	claims := b.claims[name]
	if len(claims) == 0 {
		return 0
	}
	var earliest int64
	for _, c := range claims {
		if c.expires > now && (earliest == 0 || c.expires < earliest) {
			earliest = c.expires
		}
	}
	if earliest == 0 {
		return 0
	}
	return time.Duration(earliest-now) * time.Second
}

// CompleteClaim turns a native driver's accepted batch into normal delivered
// history, or releases it back to the ordinary hook delivery ladder on error.
func (b *Bus) CompleteClaim(id, owner, driver string, deliveryErr error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sess[id]
	if s == nil {
		return fmt.Errorf("%w: %s", ErrUnknownSession, id)
	}
	name := s.Name
	now := b.now()
	claims := b.claims[name]
	var msgs []Msg
	for _, m := range b.inbox[name] {
		c, ok := claims[m.ID]
		if !ok || c.owner != owner {
			continue
		}
		msgs = append(msgs, m)
		delete(claims, m.ID)
	}
	if len(msgs) == 0 {
		return nil
	}
	if deliveryErr == nil {
		b.removeFromInboxLocked(name, msgs)
		b.rememberAcceptedLocked(name, msgs)
	}
	for _, m := range msgs {
		r := Receipt{State: DeliveryQueued, Driver: driver, UpdatedAt: now}
		if deliveryErr == nil {
			r.State = DeliveryAccepted
		} else {
			r.Error = Trunc(deliveryErr.Error(), 240)
		}
		b.setReceiptLocked(m.ID, name, r)
	}
	if deliveryErr != nil {
		b.notifyLocked()
	}
	return nil
}

func (b *Bus) unclaimedLocked(name string, now int64) []Msg {
	claims := b.claims[name]
	for id, c := range claims {
		if c.expires <= now {
			delete(claims, id)
		}
	}
	q := b.inbox[name]
	out := make([]Msg, 0, len(q))
	for _, m := range q {
		if _, ok := claims[m.ID]; !ok {
			out = append(out, m)
		}
	}
	return out
}

func (b *Bus) removeFromInboxLocked(name string, msgs []Msg) {
	remove := map[string]bool{}
	for _, m := range msgs {
		remove[m.ID] = true
	}
	q := b.inbox[name]
	kept := q[:0]
	for _, m := range q {
		if !remove[m.ID] {
			kept = append(kept, m)
		}
	}
	if len(kept) == 0 {
		delete(b.inbox, name)
	} else {
		b.inbox[name] = kept
	}
}

func (b *Bus) rememberAcceptedLocked(name string, msgs []Msg) {
	b.mine[name] = append(b.mine[name], msgs...)
	if len(b.mine[name]) > MineCap {
		b.mine[name] = b.mine[name][len(b.mine[name])-MineCap:]
	}
}

// TakeFrom waits for and removes the first message sent by peer. It is kept
// for compatibility with older callers; ask uses TakeReply for correlation.
func (b *Bus) TakeFrom(id, peer string, wait time.Duration) (Msg, bool, string) {
	return b.takeReply(context.Background(), id, peer, "", "", wait)
}

// TakeReply waits for a reply from peer. Once requestID is supplied, chat and
// notices from the same peer can no longer be mistaken for the answer. An
// empty replyTo remains accepted for interoperability with older agents.
func (b *Bus) TakeReply(id, peer, requestID string, wait time.Duration) (Msg, bool, string) {
	return b.TakeReplyWithContext(context.Background(), id, peer, requestID, wait)
}

// TakeReplyWithContext is like TakeReply, but wakes immediately on bus events
// and stops without consuming any inbox message if ctx is cancelled.
func (b *Bus) TakeReplyWithContext(ctx context.Context, id, peer, requestID string, wait time.Duration) (Msg, bool, string) {
	return b.takeReply(ctx, id, peer, requestID, KindReply, wait)
}

func (b *Bus) takeReply(ctx context.Context, id, peer, requestID, kind string, wait time.Duration) (Msg, bool, string) {
	if ctx == nil {
		ctx = context.Background()
	}
	peer = strings.ToLower(strings.TrimSpace(peer))
	deadline := b.opt.Now().Add(wait)
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		if ctx.Err() != nil {
			return Msg{}, false, ""
		}
		b.mu.Lock()
		b.reapLocked(false)
		s := b.sess[id]
		if s == nil {
			b.mu.Unlock()
			return Msg{}, false, ""
		}
		name := s.Name
		now := b.now()
		s.LastSeen = now
		q := b.unclaimedLocked(name, now)
		for _, m := range q {
			matches := m.From == peer && (m.To == name || m.To == "all")
			if requestID != "" {
				matches = matches && m.Kind == kind && (m.ReplyTo == requestID || m.ReplyTo == "")
			}
			if matches {
				if ctx.Err() != nil {
					b.mu.Unlock()
					return Msg{}, false, name
				}
				b.removeFromInboxLocked(name, []Msg{m})
				b.rememberAcceptedLocked(name, []Msg{m})
				b.setReceiptLocked(m.ID, name, Receipt{State: DeliveryAccepted, Driver: "ask", UpdatedAt: now})
				b.mu.Unlock()
				return m, true, name
			}
		}
		ch := b.notify
		waitDur := deadline.Sub(b.opt.Now())
		if waitDur > 0 {
			if claimRem := b.nextClaimExpiryLocked(name, now); claimRem > 0 && claimRem < waitDur {
				waitDur = claimRem
			}
		}
		b.mu.Unlock()
		if waitDur <= 0 {
			return Msg{}, false, name
		}
		if timer == nil {
			timer = time.NewTimer(waitDur)
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(waitDur)
		}
		select {
		case <-ctx.Done():
			return Msg{}, false, name
		case <-ch:
		case <-timer.C:
		}
	}
}

// Who returns live sessions sorted by name, with the derived Working flag
// filled in (explicit state, staleness, or the presence fallback).
func (b *Bus) Who() []Session {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reapLocked(false)
	now := b.now()
	out := make([]Session, 0, len(b.sess))
	for _, s := range b.sess {
		cp := *cloneSession(s)
		cp.Working = b.workingLocked(s, now)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// PendingNative returns copies of live sessions that have a native delivery
// driver configured and at least one unclaimed message waiting in their inbox.
// When no inbox has pending mail, it returns nil with zero allocations.
func (b *Bus) PendingNative() []Session {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.inbox) == 0 {
		return nil
	}
	now := b.now()
	var out []Session
	for _, s := range b.sess {
		if s.Delivery == nil || s.Delivery.Driver == "" {
			continue
		}
		if len(b.inbox[s.Name]) == 0 {
			continue
		}
		if len(b.unclaimedLocked(s.Name, now)) == 0 {
			continue
		}
		cp := *cloneSession(s)
		cp.Working = b.workingLocked(s, now)
		out = append(out, cp)
	}
	return out
}

// Prune evicts idle sessions on demand. When maxIdleSec <= 0, all currently
// idle sessions are evicted; otherwise only idle sessions with
// now - LastSeen >= maxIdleSec are evicted. Returns the number of idle
// sessions evicted.
func (b *Bus) Prune(maxIdleSec int64) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	pruned := b.reapLocked(true)
	now := b.now()
	for _, s := range b.sess {
		if b.workingLocked(s, now) {
			continue
		}
		if maxIdleSec <= 0 || now-s.LastSeen >= maxIdleSec {
			b.removeLocked(s)
			pruned++
		}
	}
	return pruned
}

// TouchFile records that sessionID touched absPath and returns any other
// currently working (or recently active) sessions that touched the same path
// within the ephemeral 10-minute TTL. Touch state is purely in-memory and
// never persisted.
func (b *Bus) TouchFile(sessionID, repo, absPath string) []FileOverlap {
	absPath = strings.TrimSpace(absPath)
	if sessionID == "" || absPath == "" {
		return nil
	}
	absPath = filepath.Clean(absPath)
	if absPath == "." {
		return nil
	}
	repo = strings.TrimSpace(repo)

	b.mu.Lock()
	defer b.mu.Unlock()
	b.reapLocked(false)
	self := b.sess[sessionID]
	if self == nil {
		return nil
	}
	now := b.now()
	if b.touches == nil {
		b.touches = map[string]map[string]fileTouch{}
	}
	touchKey := pathutil.Key(absPath)
	bySess := b.touches[touchKey]
	if bySess == nil {
		bySess = map[string]fileTouch{}
		b.touches[touchKey] = bySess
	}
	if repo == "" {
		repo = self.Repo
	}
	bySess[sessionID] = fileTouch{repo: repo, ts: now}

	var overlaps []FileOverlap
	for otherID, t := range bySess {
		if otherID == sessionID {
			continue
		}
		if now-t.ts > fileTouchTTL {
			delete(bySess, otherID)
			continue
		}
		other := b.sess[otherID]
		if other == nil {
			delete(bySess, otherID)
			continue
		}
		if !b.workingLocked(other, now) {
			if other.State == StateIdle {
				delete(bySess, otherID)
			}
			continue
		}
		if repo != "" && t.repo != "" && !pathutil.Equal(repo, t.repo) {
			continue
		}
		age := now - t.ts
		if age < 0 {
			age = 0
		}
		overlaps = append(overlaps, FileOverlap{
			Session: other.Name,
			Agent:   other.Agent,
			Path:    absPath,
			AgeSec:  age,
		})
	}
	sort.Slice(overlaps, func(i, j int) bool {
		if overlaps[i].AgeSec != overlaps[j].AgeSec {
			return overlaps[i].AgeSec < overlaps[j].AgeSec
		}
		return overlaps[i].Session < overlaps[j].Session
	})
	return overlaps
}

func (b *Bus) clearTouchesLocked(sessionID string) {
	for path, bySess := range b.touches {
		delete(bySess, sessionID)
		if len(bySess) == 0 {
			delete(b.touches, path)
		}
	}
}

// WorkingOnly keeps the sessions currently inside a turn — the set a new
// session cares about for conflict avoidance.
func WorkingOnly(sessions []Session) []Session {
	out := make([]Session, 0, len(sessions))
	for _, s := range sessions {
		if s.Working {
			out = append(out, s)
		}
	}
	return out
}

// CountWorking reports how many sessions are working and how many are idle
// (alive but not inside a turn).
func CountWorking(sessions []Session) (working, idle int) {
	for _, s := range sessions {
		if s.Working {
			working++
		} else {
			idle++
		}
	}
	return working, idle
}

// Leave removes a session and reserves its name briefly against reuse.
func (b *Bus) Leave(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sess[id]
	if s == nil {
		return false
	}
	b.removeLocked(s)
	return true
}

// Mine returns recently-delivered messages (post-ack, for re-reading).
func (b *Bus) Mine(id string) ([]Msg, string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sess[id]
	if s == nil {
		return nil, "", fmt.Errorf("%w: %s", ErrUnknownSession, id)
	}
	return append([]Msg(nil), b.mine[s.Name]...), s.Name, nil
}

// LastPeer returns the most recently accepted message that came from a live
// peer session (optionally only from `peer`) — the message `agentbus reply`
// answers. Messages from the human ("user") and from sessions that have
// already left are skipped so a reply always has a real recipient.
func (b *Bus) LastPeer(id, peer string) (Msg, bool) {
	peer = strings.ToLower(strings.TrimSpace(peer))
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sess[id]
	if s == nil {
		return Msg{}, false
	}
	name := s.Name
	// A reply target can come from three places: already-delivered mail
	// (mine), mail the agent only peeked at (still in the inbox), or the
	// persisted global history after a daemon restart (recent). The newest
	// addressable non-self message wins.
	var best Msg
	var found bool
	bestTs := int64(-1)
	consider := func(m Msg) {
		if m.From == "" || m.From == name {
			return
		}
		if m.To != name && m.To != "all" {
			return
		}
		if peer != "" && strings.ToLower(m.From) != peer {
			return
		}
		// "user"/"user-web" are the addressable human side; other senders
		// must still be live for a reply to reach them.
		if m.From != "user" && m.From != "user-web" && b.byName[m.From] == nil {
			return
		}
		if m.Ts >= bestTs {
			best, bestTs, found = m, m.Ts, true
		}
	}
	for _, m := range b.recent {
		consider(m)
	}
	for _, m := range b.mine[name] {
		consider(m)
	}
	for _, m := range b.inbox[name] {
		consider(m)
	}
	return best, found
}

// Log returns the tail of the global message history (all deliveries).
func (b *Bus) Log(n int) []Msg {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n <= 0 || n > len(b.recent) {
		n = len(b.recent)
	}
	out := append([]Msg(nil), b.recent[len(b.recent)-n:]...)
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// UnreadByMessage returns, for each message still sitting in at least one
// session inbox, the names of those sessions. A copy in "mine" has already
// been delivered (read) and does not count. The dashboard uses this to mark
// pending mail as unread and to decide what may be deleted.
func (b *Bus) UnreadByMessage() map[string][]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reapLocked(false)
	out := map[string][]string{}
	for name, q := range b.inbox {
		for _, m := range q {
			out[m.ID] = append(out[m.ID], name)
		}
	}
	for _, names := range out {
		sort.Strings(names)
	}
	return out
}

func (b *Bus) Receipts(messageID string) map[string]Receipt {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]Receipt{}
	for name, r := range b.receipts[messageID] {
		out[name] = r
	}
	return out
}

func (b *Bus) ReceiptsByMessage() map[string]map[string]Receipt {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]map[string]Receipt{}
	for id, recipients := range b.receipts {
		for name, r := range recipients {
			if out[id] == nil {
				out[id] = map[string]Receipt{}
			}
			out[id][name] = r
		}
	}
	return out
}

func (b *Bus) setReceiptLocked(id, name string, r Receipt) {
	if b.receipts[id] == nil {
		b.receipts[id] = map[string]Receipt{}
	}
	b.receipts[id][name] = r
}

func (b *Bus) appendRecentLocked(m Msg) {
	b.recent = append(b.recent, m)
	if len(b.recent) > RecentCap {
		dropped := b.recent[:len(b.recent)-RecentCap]
		b.recent = b.recent[len(b.recent)-RecentCap:]
		for _, old := range dropped {
			delete(b.receipts, old.ID)
		}
	}
}

// DeleteMessage removes a message that is still unread in at least one inbox.
// It removes every unread copy, the recently-delivered copies, and the global
// history entry, so the dashboard can discard stale pending mail without
// leaving a reply target behind. Already-delivered messages are refused:
// deletion is for unread pending mail, not for rewriting read history.
func (b *Bus) DeleteMessage(id string) (int, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return 0, fmt.Errorf("%w: empty message id", ErrBadInput)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reapLocked(false)

	removed := 0
	for name, q := range b.inbox {
		kept := q[:0]
		for _, m := range q {
			if m.ID == id {
				removed++
				continue
			}
			kept = append(kept, m)
		}
		if len(kept) == 0 {
			delete(b.inbox, name)
		} else {
			b.inbox[name] = kept
		}
	}
	if removed == 0 {
		return 0, fmt.Errorf("%w: %s (already delivered or unknown)", ErrNotUnread, id)
	}
	for name, q := range b.mine {
		kept := q[:0]
		for _, m := range q {
			if m.ID != id {
				kept = append(kept, m)
			}
		}
		if len(kept) == 0 {
			delete(b.mine, name)
		} else {
			b.mine[name] = kept
		}
	}
	keptRecent := b.recent[:0]
	for _, m := range b.recent {
		if m.ID != id {
			keptRecent = append(keptRecent, m)
		}
	}
	b.recent = keptRecent
	for k, d := range b.dup {
		if d.m.ID == id {
			delete(b.dup, k)
		}
	}
	for _, claims := range b.claims {
		delete(claims, id)
	}
	delete(b.receipts, id)
	return removed, nil
}

// Reap forces a liveness pass (also run lazily inside most ops).
func (b *Bus) Reap() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reapLocked(true)
}

func (b *Bus) reapLocked(force bool) int {
	nowTime := b.opt.Now()
	if !force && b.opt.ReapInterval > 0 && !b.lastReap.IsZero() && nowTime.Sub(b.lastReap) < b.opt.ReapInterval {
		return 0
	}
	b.lastReap = nowTime
	now := nowTime.Unix()
	type pidKey struct {
		pid   int
		start string
	}
	var pidCache map[pidKey]bool
	reapedIdle := 0
	for _, s := range b.sess {
		alive := false
		if s.Pid > 0 {
			k := pidKey{pid: s.Pid, start: s.PidStart}
			if pidCache == nil {
				pidCache = make(map[pidKey]bool)
			}
			v, cached := pidCache[k]
			if !cached {
				v = b.opt.PidAlive(s.Pid, s.PidStart)
				pidCache[k] = v
			}
			alive = v
		} else {
			alive = now-s.LastSeen < b.opt.TTLSeconds
		}
		if alive && s.State == StateIdle && b.opt.IdleTTLSeconds > 0 && now-s.LastSeen >= b.opt.IdleTTLSeconds {
			alive = false
			reapedIdle++
		}
		if !alive {
			b.removeLocked(s)
		}
	}
	for n, exp := range b.tomb {
		if exp <= now {
			delete(b.tomb, n)
		}
	}
	for name, q := range b.inbox {
		kept := q[:0]
		for _, m := range q {
			if now-m.Ts < b.opt.MsgTTLSeconds {
				kept = append(kept, m)
			}
		}
		if len(kept) == 0 && len(q) > 0 {
			delete(b.inbox, name)
		} else {
			b.inbox[name] = kept
		}
	}
	if len(b.recent) > RecentCap {
		b.recent = b.recent[len(b.recent)-RecentCap:]
	}
	for from, ts := range b.rates {
		kept := ts[:0]
		for _, t := range ts {
			if now-t < 60 {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(b.rates, from)
		} else {
			b.rates[from] = kept
		}
	}
	for k, d := range b.dup {
		if now-d.ts >= dupWindowS {
			delete(b.dup, k)
		}
	}
	for path, bySess := range b.touches {
		for sid, t := range bySess {
			if now-t.ts > fileTouchTTL || b.sess[sid] == nil {
				delete(bySess, sid)
			}
		}
		if len(bySess) == 0 {
			delete(b.touches, path)
		}
	}
	return reapedIdle
}

func (b *Bus) removeLocked(s *Session) {
	delete(b.sess, s.ID)
	if cur := b.byName[s.Name]; cur == s {
		delete(b.byName, s.Name)
	}
	delete(b.inbox, s.Name)
	delete(b.mine, s.Name)
	delete(b.claims, s.Name)
	delete(b.rates, s.Name)
	b.clearTouchesLocked(s.ID)
	for _, recipients := range b.receipts {
		delete(recipients, s.Name)
	}
	b.tomb[s.Name] = b.now() + b.opt.TombTTLSeconds
	b.notifyLocked()
}

func (b *Bus) pickNameLocked(want string) (string, string, error) {
	now := b.now()
	if want == "" {
		for i := 0; i < 64; i++ {
			n := adjectives[rand.Intn(len(adjectives))] + "-" + nouns[rand.Intn(len(nouns))]
			if i >= 48 {
				n += "-" + fmt.Sprint(rand.Intn(90)+10)
			}
			if b.freeLocked(n, now) {
				return n, "", nil
			}
		}
		return "", "", fmt.Errorf("%w: name generator exhausted", ErrNameTaken)
	}
	want = NormName(want)
	if want == "" {
		return b.pickNameLocked("")
	}
	if b.freeLocked(want, now) {
		return want, "", nil
	}
	for i := 2; i <= 9; i++ {
		c := fmt.Sprintf("%s-%d", want, i)
		if b.freeLocked(c, now) {
			return c, want, nil
		}
	}
	return "", "", fmt.Errorf("%w: %q and variants 2..9 in use (agentbus who)", ErrNameTaken, want)
}

func (b *Bus) freeLocked(n string, now int64) bool {
	if b.byName[n] != nil {
		return false
	}
	if exp, ok := b.tomb[n]; ok && exp > now {
		return false
	}
	return true
}

func (b *Bus) suggestLocked(want string) string {
	var hits []string
	for name := range b.byName {
		if strings.HasPrefix(name, want) || strings.Contains(name, want) || strings.Contains(want, name) {
			hits = append(hits, name)
		}
	}
	sort.Strings(hits)
	if len(hits) > 3 {
		hits = hits[:3]
	}
	if len(hits) == 0 {
		return " (agentbus who)"
	}
	return " (did you mean: " + strings.Join(hits, ", ") + "?)"
}

func (b *Bus) allowRateLocked(from string, now int64) bool {
	ts := b.rates[from]
	kept := ts[:0]
	for _, t := range ts {
		if now-t < 60 {
			kept = append(kept, t)
		}
	}
	b.rates[from] = kept
	return len(kept) < b.opt.RatePerMinute
}

func (b *Bus) bumpRateLocked(from string, now int64) {
	b.rates[from] = append(b.rates[from], now)
}

func (b *Bus) nextIDLocked() string {
	b.seq++
	return fmt.Sprintf("m%x-%x", b.opt.Now().UnixNano(), b.seq)
}

// Snapshot returns a persistable copy of the bus state.
func (b *Bus) Snapshot() *State {
	b.mu.Lock()
	defer b.mu.Unlock()
	st := &State{
		Version: 2, Seq: b.seq,
		Sessions: make([]*Session, 0, len(b.sess)),
		Inboxes:  map[string][]Msg{},
		Tomb:     map[string]int64{},
	}
	for _, s := range b.sess {
		cp := cloneSession(s)
		cp.Working = false // derived on read, never persisted
		st.Sessions = append(st.Sessions, cp)
	}
	for n, q := range b.inbox {
		st.Inboxes[n] = append([]Msg(nil), q...)
	}
	st.Mine = map[string][]Msg{}
	for n, q := range b.mine {
		st.Mine[n] = append([]Msg(nil), q...)
	}
	st.Recent = append([]Msg(nil), b.recent...)
	st.Receipts = map[string]map[string]Receipt{}
	for id, recipients := range b.receipts {
		for name, r := range recipients {
			if st.Receipts[id] == nil {
				st.Receipts[id] = map[string]Receipt{}
			}
			st.Receipts[id][name] = r
		}
	}
	for n, e := range b.tomb {
		st.Tomb[n] = e
	}
	return st
}

// Restore resets the bus from a snapshot.
func (b *Bus) Restore(st *State) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sess = map[string]*Session{}
	b.byName = map[string]*Session{}
	b.inbox = map[string][]Msg{}
	b.mine = map[string][]Msg{}
	b.claims = map[string]map[string]claim{}
	b.receipts = map[string]map[string]Receipt{}
	b.tomb = map[string]int64{}
	b.rates = map[string][]int64{}
	b.dup = map[string]dupEntry{}
	b.touches = nil
	b.lastReap = time.Time{}
	b.recent = append([]Msg(nil), st.Recent...)
	for n, q := range st.Mine {
		b.mine[n] = append([]Msg(nil), q...)
	}
	b.seq = st.Seq
	for id, recipients := range st.Receipts {
		for name, r := range recipients {
			if r.State == DeliveryPushing {
				r.State = DeliveryQueued
			}
			b.setReceiptLocked(id, name, r)
		}
	}
	for _, s := range st.Sessions {
		cp := cloneSession(s)
		b.sess[cp.ID] = cp
		b.byName[cp.Name] = cp
	}
	for n, q := range st.Inboxes {
		if len(q) > 0 {
			b.inbox[n] = append([]Msg(nil), q...)
		}
	}
	for n, e := range st.Tomb {
		b.tomb[n] = e
	}
	b.notifyLocked()
}

// NormName normalizes a requested name: lowercase, [a-z0-9-], no leading/
// trailing dash, max NameMax bytes. Whitespace, underscores, path separators
// and dots act as word separators. Returns "" when nothing usable remains.
func NormName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, sep := range []string{" ", "\t", "_", "/", "\\", ".", ",", ":"} {
		s = strings.ReplaceAll(s, sep, "-")
	}
	var bd strings.Builder
	lastDash := true // suppress leading dash
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if r == '-' {
			if lastDash {
				continue
			}
			lastDash = true
			bd.WriteRune('-')
			continue
		}
		if !ok {
			continue
		}
		lastDash = false
		bd.WriteRune(r)
		if bd.Len() >= NameMax {
			break
		}
	}
	out := strings.TrimRight(bd.String(), "-")
	if len(out) > NameMax {
		out = out[:NameMax]
	}
	return out
}

// Trunc shortens s to at most n bytes on a valid UTF-8 rune boundary.
func Trunc(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	end := 0
	for i := range s {
		if i > n {
			break
		}
		end = i
	}
	return s[:end]
}

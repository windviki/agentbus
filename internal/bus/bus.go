// Package bus implements the in-memory session registry and message-routing
// core of agentbus: unique naming, per-session inboxes, presence (pid or TTL
// liveness), rate limiting, dedupe, and a persistable snapshot.
package bus

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"net/url"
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
	ErrUnknownSession  = errors.New("unknown session")
	ErrAmbiguousTarget = errors.New("ambiguous target")
	ErrNameTaken       = errors.New("name taken")
	ErrRateLimited     = errors.New("rate limited")
	ErrBadInput        = errors.New("bad input")
	ErrNotUnread       = errors.New("message is not unread")
)

const (
	MaxBody      = 8192
	MaxStatus    = 200
	MaxTitle     = 512
	InboxCap     = 200
	MineCap      = 5
	RecentCap    = 300
	NameMax      = 48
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
	Driver    string `json:"driver"`
	Address   string `json:"address,omitempty"`
	NativeID  string `json:"native_id,omitempty"`
	Wake      string `json:"wake,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
	Bin       string `json:"bin,omitempty"`
	Token     string `json:"-"`
}

// Control actions that pause or stop a live session at its next boundary (or
// via a native cancel API when supported).
const (
	ControlNone = ""
	ControlHold = "hold" // stay paused at hook boundaries until explicitly resumed
	ControlStop = "stop" // stop the current turn; auto-clears once the session becomes idle
)

// SessionControl records an active halt/pause directive on a session.
type SessionControl struct {
	Action    string `json:"action"`
	Reason    string `json:"reason,omitempty"`
	SetBy     string `json:"set_by,omitempty"`
	UpdatedAt int64  `json:"updated_at"`
}

// Capabilities describes what live delivery and control primitives a session's
// harness currently supports. Derived on read; never persisted.
type Capabilities struct {
	Push     bool `json:"push,omitempty"`
	Wake     bool `json:"wake,omitempty"`
	Cancel   bool `json:"cancel,omitempty"`
	SoftStop bool `json:"soft_stop,omitempty"`
	Spawn    bool `json:"spawn,omitempty"`
}

type Receipt struct {
	State     string `json:"state"`
	Driver    string `json:"driver,omitempty"`
	Error     string `json:"error,omitempty"`
	UpdatedAt int64  `json:"updated_at"`
}

const (
	DeliveryQueued      = "queued"
	DeliveryPushing     = "pushing"
	DeliveryAccepted    = "accepted"
	DeliveryExpired     = "expired"
	DeliveryUndelivered = "undelivered"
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
	Recipients    int          `json:"recipients,omitempty"`
	Body          string       `json:"body"`
	Ts            int64        `json:"ts"`
	Context       *WorkContext `json:"context,omitempty"`
	RelayTarget   string       `json:"relayTarget,omitempty"`
	RelayNativeID string       `json:"relayNativeId,omitempty"`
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
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "none", "never", "off":
		return false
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

// Delegate describes an unregistered child or swarm worker managed by a
// coordinator session, enabling discovery and coordinator-relayed delivery.
type Delegate struct {
	Name     string `json:"name"`
	NativeID string `json:"native_id,omitempty"`
	Role     string `json:"role,omitempty"`
	State    string `json:"state,omitempty"`
}

// SessionMeta carries optional native identity, hierarchy, and delegate
// metadata applied during RegisterWithMeta or SetMeta. Updating metadata
// never mutates a registered session's canonical bus Name.
type SessionMeta struct {
	Title        string
	NativeName   string
	ParentID     string
	RootID       string
	Group        string
	Depth        int
	Aliases      []string
	Delegates    []Delegate
	HasDelegates bool
}

// ResolveResult describes how a target address resolved on the bus. When
// Relayed is true, Session is the coordinator receiving the message on behalf
// of the unregistered worker named by RelayTarget / RelayNativeID.
type ResolveResult struct {
	Session       *Session
	Relayed       bool
	RelayTarget   string
	RelayNativeID string
}

// SearchQuery filters sessions across identity fields and coordinator delegates.
type SearchQuery struct {
	Query string
	SID   string
	Repo  string
	Title string
	Agent string
}

// Session is one agent session on the bus. ID is a stable client-side key
// ("sid:<uuid>" from a hook session id, or "pid:<pid>:<start>"); Name is the
// short human/agent-facing handle messages are addressed to.
type Session struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Agent      string     `json:"agent,omitempty"`
	Cwd        string     `json:"cwd,omitempty"`
	Repo       string     `json:"repo,omitempty"` // git common dir (groups worktrees)
	Branch     string     `json:"branch,omitempty"`
	Pid        int        `json:"pid,omitempty"`
	PidStart   string     `json:"pid_start,omitempty"`
	Status     string     `json:"status,omitempty"`
	Title      string     `json:"title,omitempty"`
	NativeName string     `json:"native_name,omitempty"`
	ParentID   string     `json:"parent_id,omitempty"`
	RootID     string     `json:"root_id,omitempty"`
	Depth      int        `json:"depth,omitempty"`
	Group      string     `json:"group,omitempty"`
	Aliases    []string   `json:"aliases,omitempty"`
	Delegates  []Delegate `json:"delegates,omitempty"`
	Delivery   *Delivery  `json:"delivery,omitempty"`
	// State is the activity state last asserted by the harness ("working" or
	// "idle"); StateAt is when it entered that state (unchanged by repeated
	// assertions of the same state, so it means "since").
	State   string `json:"state,omitempty"`
	StateAt int64  `json:"state_at,omitempty"`
	// Waiting is true when the session is out of turn (StateIdle) but still
	// waiting on a timer or background task (e.g. Antigravity Stop with
	// fullyIdle=false). Cleared automatically when a turn resumes.
	Waiting bool `json:"waiting,omitempty"`
	// Control holds an active hold/stop directive set by a human (or opted-in peer).
	Control *SessionControl `json:"control,omitempty"`
	// Working and Capabilities are derived on read (Who) and never persisted.
	Working      bool          `json:"working,omitempty"`
	Capabilities *Capabilities `json:"capabilities,omitempty"`
	CreatedAt    int64         `json:"created_at"`
	LastSeen     int64         `json:"last_seen"`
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
	Now                    func() time.Time
	PidAlive               func(pid int, start string) bool
	TTLSeconds             int64 // sessions without a pid expire after this idle time
	IdleTTLSeconds         int64 // StateIdle sessions expire after this idle time even when pid is alive (0 disables)
	SubagentIdleTTLSeconds int64 // StateIdle subagent sessions (Depth > 0 || ParentID != "") expire after this idle time (0 disables)
	MsgTTLSeconds          int64
	TombTTLSeconds         int64 // freed names stay reserved this long
	RatePerMinute          int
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

// DefaultAskWait is how long `agentbus ask` blocks for a reply unless --wait
// says otherwise (env AGENTBUS_ASK_WAIT). A working peer answers at its next
// tool boundary within seconds, an idle peer without native push never does,
// and a late reply is delivered by hooks anyway — so 120 s only ever added
// blocked turn time (usage audit F2: 44 % of callers opted out with --wait 0).
const DefaultAskWait = 60

// DefaultAskWaitSeconds is the configured default wait for ask, in seconds.
func DefaultAskWaitSeconds() int {
	return int(envInt64("AGENTBUS_ASK_WAIT", DefaultAskWait, true))
}

func DefaultOptions() Options {
	return Options{
		Now:                    time.Now,
		PidAlive:               procinfo.Alive,
		TTLSeconds:             6 * 3600,
		IdleTTLSeconds:         envInt64("AGENTBUS_IDLE_TTL", 24*3600, true),
		SubagentIdleTTLSeconds: envInt64("AGENTBUS_SUBAGENT_IDLE_TTL", 1800, true),
		MsgTTLSeconds:          6 * 3600,
		TombTTLSeconds:         3600,
		RatePerMinute:          20,
		BusyTTLSeconds:         envInt64("AGENTBUS_BUSY_TTL", 1200, false),
		UnknownActiveSeconds:   10 * 60,
		ReapInterval:           5 * time.Second,
	}
}

// ReclaimEntry remembers which bus name a session ID held when it left so the
// same session ID can reclaim its original name on re-registration (e.g. Kimi
// wake after SessionEnd, Claude --resume, or Antigravity wake after idle reap)
// instead of flipping to a new name and breaking in-flight reply correlation.
type ReclaimEntry struct {
	Name    string `json:"name"`
	Expires int64  `json:"expires"`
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
	Reclaim  map[string]ReclaimEntry       `json:"reclaim,omitempty"`
}

type agyHostCred struct {
	Token string
	Bin   string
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
	reclaim  map[string]ReclaimEntry
	agyCreds map[string]agyHostCred // in-memory loopback LS credentials by normalized origin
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
		reclaim:  map[string]ReclaimEntry{},
		agyCreds: map[string]agyHostCred{},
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
	if s.Control != nil {
		c := *s.Control
		cp.Control = &c
	}
	if s.Capabilities != nil {
		capCopy := *s.Capabilities
		cp.Capabilities = &capCopy
	}
	if len(s.Aliases) > 0 {
		cp.Aliases = append([]string(nil), s.Aliases...)
	} else {
		cp.Aliases = nil
	}
	if len(s.Delegates) > 0 {
		cp.Delegates = append([]Delegate(nil), s.Delegates...)
	} else {
		cp.Delegates = nil
	}
	return &cp
}

func (b *Bus) now() int64 { return b.opt.Now().Unix() }

// Register creates a session or refreshes an existing one (idempotent by ID).
// want may be empty (auto name). The second return value is the originally
// requested name when a collision forced a rename.
func (b *Bus) Register(id, want, agent, cwd, branch string, pid int, pidStart string) (*Session, string, error) {
	return b.RegisterWithMeta(id, want, agent, cwd, branch, pid, pidStart, SessionMeta{})
}

// RegisterWithMeta creates a session or refreshes an existing one (idempotent
// by ID) while applying native session metadata. On first registration,
// meta.ParentID (or meta.RootID) enables parent-aware name collision
// disambiguation. Once registered, a session's canonical Name is immutable.
func (b *Bus) RegisterWithMeta(id, want, agent, cwd, branch string, pid int, pidStart string, meta SessionMeta) (*Session, string, error) {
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
		b.applyMetaLocked(s, meta)
		return cloneSession(s), "", nil
	}
	n := b.now()
	var name, renamed string
	var err error
	reclaimed := false
	if rec, ok := b.reclaim[id]; ok && rec.Expires > n && b.byName[rec.Name] == nil {
		if want == "" || NormName(want) == rec.Name {
			name = rec.Name
			reclaimed = true
			delete(b.tomb, rec.Name)
			delete(b.reclaim, id)
		}
	}
	if !reclaimed {
		parentForName := meta.ParentID
		if strings.TrimSpace(parentForName) == "" {
			parentForName = meta.RootID
		}
		name, renamed, err = b.pickNameLocked(want, id, parentForName)
		if err != nil {
			return nil, "", err
		}
		delete(b.reclaim, id)
	}
	s := &Session{
		ID: id, Name: name, Agent: agent, Cwd: cwd, Branch: branch,
		Pid: pid, PidStart: pidStart, CreatedAt: n, LastSeen: n,
	}
	b.applyMetaLocked(s, meta)
	b.sess[id] = s
	b.byName[name] = s
	return cloneSession(s), renamed, nil
}

// SetMeta refreshes native identity, hierarchy, and delegate metadata for an
// existing session without ever mutating its canonical bus Name.
func (b *Bus) SetMeta(id string, meta SessionMeta) {
	if id == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if s := b.sess[id]; s != nil {
		b.applyMetaLocked(s, meta)
	}
}

func isSyntheticBusTitle(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(low, "[agentbus]") ||
		strings.HasPrefix(low, "[agentbus ") ||
		strings.HasPrefix(low, "<hook_result")
}

func (b *Bus) applyMetaLocked(s *Session, meta SessionMeta) {
	if v := strings.TrimSpace(meta.Title); v != "" && !isSyntheticBusTitle(v) {
		s.Title = Trunc(v, MaxTitle)
	}
	if v := strings.TrimSpace(meta.NativeName); v != "" {
		s.NativeName = Trunc(v, 256)
	}
	if v := strings.TrimSpace(meta.ParentID); v != "" {
		s.ParentID = v
	}
	if v := strings.TrimSpace(meta.RootID); v != "" {
		s.RootID = v
	}
	if v := strings.TrimSpace(meta.Group); v != "" {
		s.Group = Trunc(v, 256)
	}
	if meta.Depth > 0 {
		s.Depth = meta.Depth
	}
	if len(meta.Aliases) > 0 {
		seen := make(map[string]bool, len(s.Aliases)+len(meta.Aliases))
		for _, a := range s.Aliases {
			seen[strings.ToLower(a)] = true
		}
		for _, raw := range meta.Aliases {
			a := strings.TrimSpace(raw)
			if a == "" || strings.EqualFold(a, s.Name) {
				continue
			}
			k := strings.ToLower(a)
			if !seen[k] {
				seen[k] = true
				s.Aliases = append(s.Aliases, a)
			}
		}
	}
	if meta.HasDelegates || len(meta.Delegates) > 0 {
		if len(meta.Delegates) == 0 {
			s.Delegates = nil
		} else {
			cp := make([]Delegate, 0, len(meta.Delegates))
			for _, d := range meta.Delegates {
				d.Name = strings.TrimSpace(d.Name)
				if d.Name == "" {
					continue
				}
				d.NativeID = strings.TrimSpace(d.NativeID)
				d.Role = strings.TrimSpace(d.Role)
				d.State = strings.TrimSpace(d.State)
				cp = append(cp, d)
			}
			if len(cp) == 0 {
				s.Delegates = nil
			} else {
				s.Delegates = cp
			}
		}
	}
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

func agyAddrKey(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ""
	}
	rawURL := addr
	if !strings.Contains(rawURL, "://") {
		rawURL = "http://" + rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	if host == "" {
		return ""
	}
	if host != "localhost" {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return ""
		}
	}
	u.Path = ""
	u.RawQuery = ""
	u.Fragment = ""
	return strings.ToLower(strings.TrimRight(u.String(), "/"))
}

func (b *Bus) hydrateAntigravityLocked(s *Session) {
	if s == nil || s.Delivery == nil || s.Delivery.Driver != "antigravity" {
		return
	}
	if s.Delivery.Token != "" {
		return
	}
	key := agyAddrKey(s.Delivery.Address)
	if key == "" {
		return
	}
	cred, ok := b.agyCreds[key]
	if !ok || cred.Token == "" {
		return
	}
	s.Delivery.Token = cred.Token
	if s.Delivery.Bin == "" && cred.Bin != "" {
		s.Delivery.Bin = cred.Bin
	}
}

func (b *Bus) SetDelivery(id string, d Delivery) error {
	_, err := b.SetDeliveryHydrated(id, d)
	return err
}

// SetDeliveryHydrated updates a session's native delivery metadata and returns
// the IDs of any sibling sessions on the same loopback Antigravity Language
// Server whose missing post-restart token was hydrated from this update.
func (b *Bus) SetDeliveryHydrated(id string, d Delivery) ([]string, error) {
	if d.Driver == "" {
		return nil, fmt.Errorf("%w: empty delivery driver", ErrBadInput)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sess[id]
	if s == nil {
		return nil, fmt.Errorf("%w: %s", ErrUnknownSession, id)
	}
	cp := d
	if prev := s.Delivery; prev != nil && prev.Driver == cp.Driver {
		if cp.Address == "" {
			cp.Address = prev.Address
		}
		if cp.NativeID == "" {
			cp.NativeID = prev.NativeID
		}
		if cp.ProjectID == "" {
			cp.ProjectID = prev.ProjectID
		}
		if cp.Bin == "" {
			cp.Bin = prev.Bin
		}
		if cp.Token == "" && (cp.Address == prev.Address || cp.Address == "") {
			cp.Token = prev.Token
		}
	}
	s.Delivery = &cp
	var hydrated []string
	if cp.Driver == "antigravity" {
		if key := agyAddrKey(cp.Address); key != "" {
			if cp.Token != "" {
				if b.agyCreds == nil {
					b.agyCreds = map[string]agyHostCred{}
				}
				cred := b.agyCreds[key]
				cred.Token = cp.Token
				if cp.Bin != "" {
					cred.Bin = cp.Bin
				}
				b.agyCreds[key] = cred
				// Hydrate sibling Antigravity sessions restored after a daemon
				// restart that share the exact same loopback Language Server.
				for _, other := range b.sess {
					if other != s && other.Delivery != nil && other.Delivery.Driver == "antigravity" &&
						other.Delivery.Token == "" && agyAddrKey(other.Delivery.Address) == key {
						other.Delivery.Token = cred.Token
						if other.Delivery.Bin == "" && cred.Bin != "" {
							other.Delivery.Bin = cred.Bin
						}
						hydrated = append(hydrated, other.ID)
					}
				}
			} else {
				b.hydrateAntigravityLocked(s)
			}
		}
	}
	return hydrated, nil
}

// LiveSessionsWithDelivery returns cloned copies of all live sessions including
// their in-memory Delivery credentials for daemon-internal dispatch/spawn.
// Tokens carry json:"-" and are never serialized to state.json or API responses.
func (b *Bus) LiveSessionsWithDelivery() []Session {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reapLocked(false)
	now := b.now()
	out := make([]Session, 0, len(b.sess))
	for _, s := range b.sess {
		cp := *cloneSession(s)
		cp.Working = b.workingLocked(s, now)
		cp.Capabilities = CapabilitiesFor(cp)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastSeen != out[j].LastSeen {
			return out[i].LastSeen > out[j].LastSeen
		}
		return out[i].Name < out[j].Name
	})
	return out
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
	return b.SetStateWithWaiting(id, state, false)
}

// SetStateWithWaiting is SetState plus an optional waiting flag indicating the
// session left its turn with background tasks or timers still pending (such as
// Antigravity's Stop hook with fullyIdle=false).
func (b *Bus) SetStateWithWaiting(id, state string, waiting bool) (*Session, error) {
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
	nextWaiting := state == StateIdle && waiting
	if s.Waiting != nextWaiting {
		s.Waiting = nextWaiting
		changed = true
	}
	if state == StateIdle {
		b.clearTouchesLocked(s.ID)
		// A one-shot turn stop completes once the session enters idle; a hold
		// stays armed across turns until explicitly resumed.
		if s.Control != nil && s.Control.Action == ControlStop {
			s.Control = nil
			changed = true
		}
	}
	if changed {
		b.notifyLocked()
	}
	cp := cloneSession(s)
	cp.Working = b.workingLocked(s, now)
	cp.Capabilities = CapabilitiesFor(*cp)
	return cp, nil
}

// CapabilitiesFor derives the runtime delivery and control capabilities for a
// session from its harness and active delivery metadata.
func CapabilitiesFor(s Session) *Capabilities {
	agent := strings.ToLower(strings.TrimSpace(s.Agent))
	cap := &Capabilities{}
	switch agent {
	case "antigravity", "agy", "claude-code", "claude", "codex", "zcode", "dsh", "kimi", "kimi-code", "kimi_code_cli":
		cap.SoftStop = true
	}
	switch agent {
	case "dsh":
		cap.Push = true
		cap.Wake = true
	case "codex":
		cap.Push = true
	}
	if s.Delivery != nil {
		switch s.Delivery.Driver {
		case "claude":
			if s.Delivery.Address != "" && s.Delivery.NativeID != "" && s.Delivery.Token != "" {
				cap.Push = true
				cap.Wake = true
			}
		case "kimi":
			if s.Delivery.NativeID != "" {
				cap.Push = true
				cap.Wake = true
				cap.Cancel = true
				cap.Spawn = true
			}
		case "antigravity":
			if s.Delivery.Address != "" && s.Delivery.NativeID != "" && s.Delivery.Token != "" {
				cap.Wake = true
			}
			if s.Delivery.Address != "" && s.Delivery.Token != "" {
				cap.Spawn = true
			}
		}
	}
	return cap
}

// NormalizeControlAction maps user-facing aliases (halt/interrupt/stop,
// pause/hold) to canonical ControlStop / ControlHold values.
func NormalizeControlAction(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "stop", "halt", "interrupt":
		return ControlStop, true
	case "hold", "pause":
		return ControlHold, true
	default:
		return "", false
	}
}

// SetControl arms a stop or hold directive on the resolved target session.
func (b *Bus) SetControl(target, action, reason, setBy string) (*Session, error) {
	canon, ok := NormalizeControlAction(action)
	if !ok {
		return nil, fmt.Errorf("%w: control action must be stop|halt|hold|pause", ErrBadInput)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reapLocked(false)
	res, err := b.resolveTargetLocked(target)
	if err != nil {
		return nil, err
	}
	if res.Relayed {
		return nil, fmt.Errorf("%w: cannot control unregistered delegate %q directly; target coordinator %q instead", ErrBadInput, target, res.Session.Name)
	}
	s := b.sess[res.Session.ID]
	if s == nil {
		return nil, fmt.Errorf("%w: %s", ErrUnknownSession, target)
	}
	now := b.now()
	who := NormName(setBy)
	if who == "" {
		who = "user"
	}
	s.Control = &SessionControl{
		Action:    canon,
		Reason:    Trunc(strings.TrimSpace(reason), MaxStatus),
		SetBy:     who,
		UpdatedAt: now,
	}
	b.notifyLocked()
	cp := cloneSession(s)
	cp.Working = b.workingLocked(s, now)
	cp.Capabilities = CapabilitiesFor(*cp)
	return cp, nil
}

// ClearControl clears any active hold/stop directive on the resolved target
// session and returns the updated session alongside the previous control state.
func (b *Bus) ClearControl(target string) (*Session, *SessionControl, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reapLocked(false)
	res, err := b.resolveTargetLocked(target)
	if err != nil {
		return nil, nil, err
	}
	if res.Relayed {
		return nil, nil, fmt.Errorf("%w: cannot control unregistered delegate %q directly; target coordinator %q instead", ErrBadInput, target, res.Session.Name)
	}
	s := b.sess[res.Session.ID]
	if s == nil {
		return nil, nil, fmt.Errorf("%w: %s", ErrUnknownSession, target)
	}
	var prev *SessionControl
	if s.Control != nil {
		c := *s.Control
		prev = &c
		s.Control = nil
		b.notifyLocked()
	}
	now := b.now()
	cp := cloneSession(s)
	cp.Working = b.workingLocked(s, now)
	cp.Capabilities = CapabilitiesFor(*cp)
	return cp, prev, nil
}

// ClearControlByID clears a session's control directive if onlyAction is empty
// or matches the active action (used after native cancel completes).
func (b *Bus) ClearControlByID(id, onlyAction string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sess[id]
	if s == nil || s.Control == nil {
		return false
	}
	if onlyAction != "" && s.Control.Action != onlyAction {
		return false
	}
	s.Control = nil
	b.notifyLocked()
	return true
}

// ControlOf returns a copy of the session's active control directive, or nil.
func (b *Bus) ControlOf(id string) *SessionControl {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sess[id]
	if s == nil || s.Control == nil {
		return nil
	}
	c := *s.Control
	return &c
}

// SessionByID returns a snapshot copy of one live session (including in-memory
// delivery credentials for daemon-internal dispatch).
func (b *Bus) SessionByID(id string) (*Session, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reapLocked(false)
	s := b.sess[id]
	if s == nil {
		return nil, false
	}
	now := b.now()
	cp := cloneSession(s)
	cp.Working = b.workingLocked(s, now)
	cp.Capabilities = CapabilitiesFor(*cp)
	return cp, true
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

// ResolveTarget resolves a target string (hierarchical parent/child, explicit
// sid:/title:/repo: selector, name, alias, raw session ID, native name, title,
// or unregistered coordinator delegate) to a live session (directly or via
// coordinator relay).
func (b *Bus) ResolveTarget(to string) (ResolveResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reapLocked(false)
	return b.resolveTargetLocked(to)
}

// SendOptions controls broadcast scoping and filtering for SendWithOptions.
type SendOptions struct {
	Repo        string
	Global      bool
	WorkingOnly bool
}

// SendResult carries full routing and target-liveness metadata for one send so
// callers can surface immediate delivery warnings (idle peer without wake,
// paused target, 0 working recipients) instead of silently queueing into a void.
type SendResult struct {
	Msg               Msg
	Recipients        int
	WorkingRecipients int
	IdleRecipients    int
	Skipped           int
	Dup               bool
	Resolved          *ResolveResult
	Target            *Session
}

// Send routes one message. to = "all" broadcasts to every live session except
// the sender. kind selects the delivery class (chat/request/reply/notice/
// urgent); replyTo correlates a reply with the message it answers. Returns
// the message, recipient count, and whether it was dropped as a duplicate of
// a recent identical send.
func (b *Bus) Send(from, to, body, kind, replyTo string) (Msg, int, bool, error) {
	m, n, dup, _, err := b.SendDetailed(from, to, body, kind, replyTo)
	return m, n, dup, err
}

// SendDetailed routes one message and additionally returns target resolution
// metadata (including coordinator relay details for unregistered workers).
func (b *Bus) SendDetailed(from, to, body, kind, replyTo string) (Msg, int, bool, *ResolveResult, error) {
	res, err := b.sendCore(from, to, body, kind, replyTo, SendOptions{Global: true})
	return res.Msg, res.Recipients, res.Dup, res.Resolved, err
}

// SendScoped routes one message with optional repository-scoped broadcasting.
// When to == "all" and !global, if repo != "" (or the sender session has a
// Repo set), only peers in that same repo receive the broadcast and the number
// of skipped cross-repo peers is returned. If global == true or no repo scope
// applies, broadcasts reach all live peers.
func (b *Bus) SendScoped(from, to, body, kind, replyTo, repo string, global bool) (Msg, int, int, bool, error) {
	res, err := b.sendCore(from, to, body, kind, replyTo, SendOptions{Repo: repo, Global: global})
	return res.Msg, res.Recipients, res.Skipped, res.Dup, err
}

// SendScopedDetailed combines SendScoped's repository-scoped broadcast support
// with SendDetailed's target resolution and relay metadata.
func (b *Bus) SendScopedDetailed(from, to, body, kind, replyTo, repo string, global bool) (Msg, int, int, bool, *ResolveResult, error) {
	res, err := b.sendCore(from, to, body, kind, replyTo, SendOptions{Repo: repo, Global: global})
	return res.Msg, res.Recipients, res.Skipped, res.Dup, res.Resolved, err
}

// SendWithOptions routes one message and returns the full SendResult including
// target state, capabilities, and working/idle recipient counts.
func (b *Bus) SendWithOptions(from, to, body, kind, replyTo string, opt SendOptions) (SendResult, error) {
	return b.sendCore(from, to, body, kind, replyTo, opt)
}

func (b *Bus) sendCore(from, to, body, kind, replyTo string, opt SendOptions) (SendResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reapLocked(false)

	rawBody := strings.TrimSpace(body)
	if rawBody == "" || len(rawBody) > MaxBody {
		return SendResult{}, fmt.Errorf("%w: body must be 1..%d bytes", ErrBadInput, MaxBody)
	}
	from = NormName(from)
	if from == "" {
		return SendResult{}, fmt.Errorf("%w: empty sender", ErrBadInput)
	}
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "" {
		kind = KindChat
	}
	if !ValidKind(kind) {
		return SendResult{}, fmt.Errorf("%w: kind must be chat|request|reply|notice|urgent", ErrBadInput)
	}
	now := b.now()
	if !b.allowRateLocked(from, now) {
		return SendResult{}, fmt.Errorf("%w: over %d msgs/min from %q — pause and summarize", ErrRateLimited, b.opt.RatePerMinute, from)
	}

	trimmedTo := strings.TrimSpace(to)
	lowerTo := strings.ToLower(trimmedTo)
	broadcast := lowerTo == "" || lowerTo == "all" || lowerTo == "#all"
	human := lowerTo == "user" || lowerTo == "user-web"

	dest := lowerTo
	if broadcast {
		dest = "all"
	}

	var resolved *ResolveResult
	var targets []*Session
	var targetSnap *Session
	skipped := 0
	finalBody := rawBody
	relayTarget := ""
	relayNativeID := ""

	sender := b.byName[from]
	scopeRepo := ""
	if broadcast && !opt.Global {
		scopeRepo = strings.TrimSpace(opt.Repo)
		if scopeRepo == "" && sender != nil {
			scopeRepo = sender.Repo
		}
	}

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
			if opt.WorkingOnly && !b.workingLocked(s, now) {
				continue
			}
			targets = append(targets, s)
		}
	} else {
		res, err := b.resolveTargetLocked(trimmedTo)
		if err != nil {
			return SendResult{}, err
		}
		resCopy := res
		resolved = &resCopy
		liveTarget := b.sess[res.Session.ID]
		if liveTarget == nil {
			return SendResult{}, fmt.Errorf("%w: no live session %q%s", ErrUnknownSession, trimmedTo, b.suggestLocked(trimmedTo))
		}
		// A directed message to the sender's own name never reaches another
		// session: on a shared-PID host it is the visible symptom of a shell
		// resolving to a sibling's identity (usage audit F4). A relay through
		// the coordinator's own delegate is a legitimate self-address.
		if sender != nil && sender.ID == liveTarget.ID && !res.Relayed {
			return SendResult{}, fmt.Errorf(
				"%w: %q is this session's own name — a message to yourself never reaches another session; if you meant a peer, this shell resolves to the wrong identity (see: agentbus doctor --probe)",
				ErrBadInput, from)
		}
		dest = liveTarget.Name
		targets = []*Session{liveTarget}
		snap := cloneSession(liveTarget)
		snap.Working = b.workingLocked(liveTarget, now)
		snap.Capabilities = CapabilitiesFor(*snap)
		targetSnap = snap
		if res.Relayed {
			relayTarget = res.RelayTarget
			relayNativeID = res.RelayNativeID
			finalBody = formatRelayBody(rawBody, relayTarget, relayNativeID)
		}
	}

	scopeKey := ""
	if scopeRepo != "" {
		scopeKey = "repo:" + pathutil.Key(scopeRepo)
	}
	if broadcast && opt.WorkingOnly {
		scopeKey += ":working"
	}
	key := from + "\x00" + dest + "\x00" + relayTarget + "\x00" + kind + "\x00" + scopeKey + "\x00" + rawBody
	if d, ok := b.dup[key]; ok && now-d.ts < dupWindowS {
		return SendResult{Msg: d.m, Dup: true, Resolved: resolved, Target: targetSnap}, nil
	}

	m := Msg{
		ID:            b.nextIDLocked(),
		ReplyTo:       replyTo,
		From:          from,
		To:            dest,
		Kind:          kind,
		Body:          finalBody,
		Ts:            now,
		RelayTarget:   relayTarget,
		RelayNativeID: relayNativeID,
	}
	if sender != nil {
		m.Context = &WorkContext{Cwd: sender.Cwd, Repo: sender.Repo, Branch: sender.Branch, Status: sender.Status}
	}
	// Record the audience once, so every copy (inbox, recent log, state.json,
	// dashboard) agrees on broadcast vs one-to-one.
	if human {
		m.Recipients = 1
		b.setReceiptLocked(m.ID, dest, Receipt{State: DeliveryAccepted, Driver: "web", UpdatedAt: now})
	} else {
		m.Recipients = len(targets)
	}
	workingCount, idleCount := 0, 0
	for _, t := range targets {
		if b.workingLocked(t, now) {
			workingCount++
		} else {
			idleCount++
		}
		q := append(b.inbox[t.Name], m)
		if len(q) > InboxCap {
			dropped := q[:len(q)-InboxCap]
			q = q[len(q)-InboxCap:]
			for _, dm := range dropped {
				b.markReceiptIfPendingLocked(dm.ID, t.Name, DeliveryExpired, "inbox full; oldest unread message dropped", now)
			}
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
		return SendResult{Msg: m, Recipients: 1}, nil
	}
	return SendResult{
		Msg:               m,
		Recipients:        len(targets),
		WorkingRecipients: workingCount,
		IdleRecipients:    idleCount,
		Skipped:           skipped,
		Resolved:          resolved,
		Target:            targetSnap,
	}, nil
}

func formatRelayBody(body, target, nativeID string) string {
	var prefix string
	if sid := shortSID(nativeID); sid != "" {
		prefix = fmt.Sprintf("[relay → @%s (%s)] ", target, sid)
	} else {
		prefix = fmt.Sprintf("[relay → @%s] ", target)
	}
	if strings.HasPrefix(body, prefix) || strings.HasPrefix(body, "[relay → @"+target) {
		return Trunc(body, MaxBody)
	}
	if len(prefix)+len(body) > MaxBody {
		return prefix + Trunc(body, MaxBody-len(prefix))
	}
	return prefix + body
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
		// Daemon-internal native push claims must not refresh LastSeen;
		// otherwise periodic flush probes keep idle sessions alive forever.
		if opt.Claim == "" {
			s.LastSeen = now
		}
		if opt.ActiveOnly && !b.workingLocked(s, now) {
			b.mu.Unlock()
			return nil, name, nil
		}
		q := b.unclaimedLocked(name, now)
		if len(q) > 0 && (!opt.WakeOnly || (s.Control == nil && WakesIdlePolicy(q, name, opt.WakePolicy))) {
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
	m, ok, _, name := b.takeReply(context.Background(), id, peer, "", 0, "", wait, false)
	return m, ok, name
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
	m, ok, _, name := b.takeReply(ctx, id, peer, requestID, 0, KindReply, wait, false)
	return m, ok, name
}

// TakeReplyAfter is TakeReplyWithContext restricted to replies that postdate
// since (unix seconds). An older reply-kind message carrying no reply_to can no
// longer be mistaken for the answer to a new question (usage audit F2).
func (b *Bus) TakeReplyAfter(ctx context.Context, id, peer, requestID string, since int64, wait time.Duration) (Msg, bool, string) {
	m, ok, _, name := b.takeReply(ctx, id, peer, requestID, since, KindReply, wait, false)
	return m, ok, name
}

// TakeReplyOrGone is TakeReplyAfter with early exit when the target peer
// leaves the bus before replying, avoiding a full 60s block waiting on a dead
// session.
func (b *Bus) TakeReplyOrGone(ctx context.Context, id, peer, requestID string, since int64, wait time.Duration) (Msg, bool, bool, string) {
	return b.takeReply(ctx, id, peer, requestID, since, KindReply, wait, true)
}

func (b *Bus) takeReply(ctx context.Context, id, peer, requestID string, since int64, kind string, wait time.Duration, exitOnGone bool) (Msg, bool, bool, string) {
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
			return Msg{}, false, false, ""
		}
		b.mu.Lock()
		b.reapLocked(false)
		s := b.sess[id]
		if s == nil {
			b.mu.Unlock()
			return Msg{}, false, false, ""
		}
		name := s.Name
		now := b.now()
		s.LastSeen = now
		q := b.unclaimedLocked(name, now)
		for _, m := range q {
			matches := m.From == peer && (m.To == name || m.To == "all")
			if requestID != "" {
				matches = matches && m.Kind == kind && (m.ReplyTo == requestID || (m.ReplyTo == "" && replyPostdates(m, requestID, since)))
			}
			if matches {
				if ctx.Err() != nil {
					b.mu.Unlock()
					return Msg{}, false, false, name
				}
				b.removeFromInboxLocked(name, []Msg{m})
				b.rememberAcceptedLocked(name, []Msg{m})
				b.setReceiptLocked(m.ID, name, Receipt{State: DeliveryAccepted, Driver: "ask", UpdatedAt: now})
				b.mu.Unlock()
				return m, true, false, name
			}
		}
		if exitOnGone && peer != "" && peer != "user" && peer != "user-web" && b.byName[peer] == nil {
			b.mu.Unlock()
			return Msg{}, false, true, name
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
			return Msg{}, false, false, name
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
			return Msg{}, false, false, name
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
		cp.Capabilities = CapabilitiesFor(cp)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// PendingNative returns copies of live sessions that have a native delivery
// driver configured and at least one unclaimed message currently eligible for
// push/wake. When no session has pushable mail, it returns nil with zero
// allocations (avoiding a 1-second spin across idle inboxes holding only
// non-waking broadcasts).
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
		if s.Control != nil {
			continue
		}
		if len(b.inbox[s.Name]) == 0 {
			continue
		}
		working := b.workingLocked(s, now)
		if s.Delivery.Driver == "antigravity" && working {
			continue
		}
		unclaimed := b.unclaimedLocked(s.Name, now)
		if len(unclaimed) == 0 {
			continue
		}
		if !working && !WakesIdlePolicy(unclaimed, s.Name, s.Delivery.Wake) {
			continue
		}
		cp := *cloneSession(s)
		cp.Working = working
		out = append(out, cp)
	}
	return out
}

func idleSinceLocked(s *Session) int64 {
	if s.State == StateIdle && s.StateAt != 0 {
		return s.StateAt
	}
	return s.LastSeen
}

// Prune evicts idle sessions on demand. When maxIdleSec <= 0, all currently
// idle sessions are evicted; otherwise only idle sessions idle for at least
// maxIdleSec (measured from StateAt when idle, else LastSeen) are evicted.
// Returns the number of idle sessions evicted.
func (b *Bus) Prune(maxIdleSec int64) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	pruned := b.reapLocked(true)
	now := b.now()
	for _, s := range b.sess {
		if b.workingLocked(s, now) {
			continue
		}
		if maxIdleSec <= 0 || now-idleSinceLocked(s) >= maxIdleSec {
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
// IdleRowCap bounds how many idle rows a roster prints with --all. Shared-PID
// hosts keep idle sessions for as long as the host lives (150 in one
// workspace during the usage audit) and the harness truncated the output.
const IdleRowCap = 25

// ActivityTs is when a session last changed turn state (or was last seen).
func ActivityTs(s Session) int64 {
	if s.StateAt != 0 {
		return s.StateAt
	}
	return s.LastSeen
}

// CapIdleRows keeps every working session in order and at most max idle ones
// (the most recently active), reporting how many idle rows were dropped.
func CapIdleRows(sessions []Session, max int) ([]Session, int) {
	var idleIdx []int
	for i, s := range sessions {
		if !s.Working {
			idleIdx = append(idleIdx, i)
		}
	}
	if max < 0 {
		max = 0
	}
	if len(idleIdx) <= max {
		return sessions, 0
	}
	sort.Slice(idleIdx, func(i, j int) bool {
		ti, tj := ActivityTs(sessions[idleIdx[i]]), ActivityTs(sessions[idleIdx[j]])
		if ti != tj {
			return ti > tj
		}
		return idleIdx[i] < idleIdx[j]
	})
	keepIdle := make(map[int]bool, max)
	for _, idx := range idleIdx[:max] {
		keepIdle[idx] = true
	}
	kept := make([]Session, 0, len(sessions)-(len(idleIdx)-max))
	dropped := 0
	for i, s := range sessions {
		if s.Working || keepIdle[i] {
			kept = append(kept, s)
		} else {
			dropped++
		}
	}
	return kept, dropped
}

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

// replyPostdates reports whether an uncorrelated reply-kind message was sent
// after the request it might answer. Seconds are compared first; within one
// second the nanosecond timestamp and monotonic sequence embedded in the ids
// decide (so coarse timer ticks on Windows or fake clocks still order cleanly).
func replyPostdates(m Msg, requestID string, since int64) bool {
	if m.Ts != since {
		return m.Ts > since
	}
	na, sa, okA := msgOrder(m.ID)
	nb, sb, okB := msgOrder(requestID)
	if !okA || !okB {
		return true
	}
	if na != nb {
		return na > nb
	}
	return sa > sb
}

// msgAfter reports whether a is strictly newer than or equal to b when
// picking the latest message across recent / mine / inbox.
func msgAfter(a, b Msg) bool {
	if a.Ts != b.Ts {
		return a.Ts > b.Ts
	}
	na, sa, okA := msgOrder(a.ID)
	nb, sb, okB := msgOrder(b.ID)
	if !okA || !okB {
		return true
	}
	if na != nb {
		return na > nb
	}
	return sa >= sb
}

// msgOrder parses the nanosecond timestamp and sequence counter encoded in a
// message id (m<unix-nano-hex>-<seq-hex>).
func msgOrder(id string) (nanos int64, seq uint64, ok bool) {
	i := strings.IndexByte(id, '-')
	if len(id) < 4 || id[0] != 'm' || i <= 1 || i+1 >= len(id) {
		return 0, 0, false
	}
	n, err := strconv.ParseInt(id[1:i], 16, 64)
	if err != nil {
		return 0, 0, false
	}
	s, err := strconv.ParseUint(id[i+1:], 16, 64)
	if err != nil {
		return 0, 0, false
	}
	return n, s, true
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

// Reply-target diagnostics: why a `reply` had nothing to answer.
const (
	ReplyNone = ""     // no message from anyone addressed to this session
	ReplyGone = "gone" // the newest message exists but its sender left the bus
	ReplySelf = "self" // the newest message was sent under this session's own name
)

// LastPeer returns the most recently accepted message that came from a live
// peer session (optionally only from `peer`) — the message `agentbus reply`
// answers. Messages from the human ("user") and from sessions that have
// already left are skipped so a reply always has a real recipient.
func (b *Bus) LastPeer(id, peer string) (Msg, bool) {
	m, ok, _ := b.ReplyTarget(id, peer)
	return m, ok
}

// SessionByName returns a snapshot copy of one live session by canonical name.
func (b *Bus) SessionByName(name string) (*Session, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reapLocked(false)
	s := b.byName[strings.ToLower(strings.TrimSpace(name))]
	if s == nil {
		return nil, false
	}
	now := b.now()
	cp := cloneSession(s)
	cp.Working = b.workingLocked(s, now)
	cp.Capabilities = CapabilitiesFor(*cp)
	return cp, true
}

// ReplyTarget is LastPeer with a diagnosis for the miss, so the caller can say
// why there is nothing to answer instead of a blanket "no recent peer message":
// the sender has left the bus, or the newest message is this session's own
// (a shared-PID shell resolving to a sibling's identity, usage audit F4).
func (b *Bus) ReplyTarget(id, peer string) (Msg, bool, string) {
	rawPeer := strings.TrimSpace(peer)
	peer = strings.ToLower(rawPeer)
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sess[id]
	if s == nil {
		return Msg{}, false, ReplyNone
	}
	name := s.Name
	now := b.now()
	if rawPeer != "" && peer != "user" && peer != "user-web" && b.byName[peer] == nil {
		normPeer := NormName(rawPeer)
		// A recently departed bus name must never fall through to fuzzy title
		// matching (which can resolve to self or an unrelated session whose
		// title happens to quote that peer's name).
		if normPeer != "" && b.tomb[normPeer] > now {
			peer = normPeer
		} else if res, err := b.resolveTargetLocked(rawPeer); err == nil && res.Session != nil {
			resolvedName := strings.ToLower(res.Session.Name)
			if resolvedName != name || normPeer == name {
				peer = resolvedName
			}
		}
	}
	// A reply target can come from three places: already-delivered mail
	// (mine), mail the agent only peeked at (still in the inbox), or the
	// persisted global history after a daemon restart (recent). The newest
	// message from a sender that can still be reached wins; the newest message
	// overall is kept only to explain a miss.
	live := func(m Msg) bool {
		return m.From == "user" || m.From == "user-web" || b.byName[m.From] != nil
	}
	// Verify that a broadcast in global history actually reached this session
	// (cross-repo broadcasts carry To=="all" in recent, but must not leak into
	// unrelated repos as reply targets).
	reachedMe := func(m Msg, fromGlobal bool) bool {
		if m.To == name {
			return true
		}
		if m.To != "all" {
			return false
		}
		if !fromGlobal {
			return true
		}
		if recs := b.receipts[m.ID]; len(recs) > 0 {
			_, ok := recs[name]
			return ok
		}
		if m.Context != nil && m.Context.Repo != "" && s.Repo != "" {
			return pathutil.Equal(m.Context.Repo, s.Repo)
		}
		return true
	}
	var bestDirect, bestBroadcast, newest Msg
	var foundDirect, foundBroadcast, any bool
	consider := func(m Msg, fromGlobal bool) {
		if m.From == "" {
			return
		}
		if !reachedMe(m, fromGlobal) {
			return
		}
		if peer != "" && strings.ToLower(m.From) != peer {
			return
		}
		if !any || msgAfter(m, newest) {
			newest, any = m, true
		}
		// Own messages are never a reply target; they only explain a miss.
		if m.From == name || !live(m) {
			return
		}
		if m.To == name {
			if !foundDirect || msgAfter(m, bestDirect) {
				bestDirect, foundDirect = m, true
			}
		} else {
			if !foundBroadcast || msgAfter(m, bestBroadcast) {
				bestBroadcast, foundBroadcast = m, true
			}
		}
	}
	for _, m := range b.recent {
		consider(m, true)
	}
	for _, m := range b.mine[name] {
		consider(m, false)
	}
	for _, m := range b.inbox[name] {
		consider(m, false)
	}
	// When no explicit --to is given, do not let a one-way broadcast notice
	// hijack a reply intended for a direct peer message.
	if foundDirect && foundBroadcast {
		if peer == "" && bestBroadcast.Kind == KindNotice {
			return bestDirect, true, ReplyNone
		}
		if msgAfter(bestBroadcast, bestDirect) {
			return bestBroadcast, true, ReplyNone
		}
		return bestDirect, true, ReplyNone
	}
	if foundDirect {
		return bestDirect, true, ReplyNone
	}
	if foundBroadcast {
		return bestBroadcast, true, ReplyNone
	}
	if !any {
		if peer != "" && peer == name {
			return Msg{}, false, ReplySelf
		}
		if peer != "" && b.tomb[peer] > now {
			return Msg{}, false, ReplyGone
		}
		return Msg{}, false, ReplyNone
	}
	if newest.From == name {
		return Msg{}, false, ReplySelf
	}
	return Msg{}, false, ReplyGone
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

func (b *Bus) markReceiptIfPendingLocked(id, name, state, errMsg string, now int64) {
	recs := b.receipts[id]
	if recs == nil {
		return
	}
	cur, ok := recs[name]
	if !ok || cur.State == DeliveryAccepted {
		return
	}
	cur.State = state
	if errMsg != "" {
		cur.Error = Trunc(errMsg, 240)
	}
	cur.UpdatedAt = now
	recs[name] = cur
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
		idleTTL := b.opt.IdleTTLSeconds
		if (s.Depth > 0 || s.ParentID != "") && b.opt.SubagentIdleTTLSeconds > 0 {
			idleTTL = b.opt.SubagentIdleTTLSeconds
		}
		if alive && s.State == StateIdle && idleTTL > 0 && now-idleSinceLocked(s) >= idleTTL {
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
	for id, rec := range b.reclaim {
		if rec.Expires <= now {
			delete(b.reclaim, id)
		}
	}
	for name, q := range b.inbox {
		kept := q[:0]
		for _, m := range q {
			if now-m.Ts < b.opt.MsgTTLSeconds {
				kept = append(kept, m)
			} else {
				b.markReceiptIfPendingLocked(m.ID, name, DeliveryExpired, "message TTL exceeded before delivery", now)
				delete(b.claims[name], m.ID)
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
	now := b.now()
	for _, m := range b.inbox[s.Name] {
		b.markReceiptIfPendingLocked(m.ID, s.Name, DeliveryUndelivered, "session left before delivery", now)
	}
	delete(b.sess, s.ID)
	if cur := b.byName[s.Name]; cur == s {
		delete(b.byName, s.Name)
	}
	delete(b.inbox, s.Name)
	delete(b.mine, s.Name)
	delete(b.claims, s.Name)
	delete(b.rates, s.Name)
	b.clearTouchesLocked(s.ID)
	exp := now + b.opt.TombTTLSeconds
	b.tomb[s.Name] = exp
	if b.reclaim == nil {
		b.reclaim = map[string]ReclaimEntry{}
	}
	b.reclaim[s.ID] = ReclaimEntry{Name: s.Name, Expires: exp}
	b.notifyLocked()
}

func (b *Bus) pickNameLocked(want, selfID, parentID string) (string, string, error) {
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
		for i := 0; i < 64; i++ {
			n := fmt.Sprintf("agent-%04x", rand.Intn(0x10000))
			if b.freeLocked(n, now) {
				return n, "", nil
			}
		}
		return "", "", fmt.Errorf("%w: name generator exhausted", ErrNameTaken)
	}
	want = NormName(want)
	if want == "" {
		return b.pickNameLocked("", selfID, parentID)
	}
	if b.freeLocked(want, now) {
		return want, "", nil
	}
	if p4 := shortToken4(parentID); p4 != "" && !sameSessionID(parentID, selfID) && !strings.HasSuffix(want, "-"+p4) {
		c := withNameSuffix(want, p4)
		if b.freeLocked(c, now) {
			return c, want, nil
		}
	}
	if s4 := shortToken4(selfID); s4 != "" && !strings.HasSuffix(want, "-"+s4) {
		c := withNameSuffix(want, s4)
		if b.freeLocked(c, now) {
			return c, want, nil
		}
	}
	for i := 2; i <= 99; i++ {
		c := withNameSuffix(want, strconv.Itoa(i))
		if b.freeLocked(c, now) {
			return c, want, nil
		}
	}
	for i := 0; i < 64; i++ {
		c := withNameSuffix(want, fmt.Sprintf("%04x", rand.Intn(0x10000)))
		if b.freeLocked(c, now) {
			return c, want, nil
		}
	}
	for i := 0; i < 64; i++ {
		c := withNameSuffix(want, fmt.Sprintf("%08x", rand.Uint32()))
		if b.freeLocked(c, now) {
			return c, want, nil
		}
	}
	return "", "", fmt.Errorf("%w: %q variants exhausted (agentbus who)", ErrNameTaken, want)
}

func trimHarnessSIDPrefix(raw string) string {
	low := strings.ToLower(raw)
	for _, pfx := range []string{"session_", "sess_"} {
		if strings.HasPrefix(low, pfx) && len(raw) >= len(pfx)+4 {
			return raw[len(pfx):]
		}
	}
	return raw
}

func shortToken4(id string) string {
	s := strings.TrimSpace(id)
	if s == "" || strings.HasPrefix(strings.ToLower(s), "pid:") {
		return ""
	}
	s = trimHarnessSIDPrefix(stripSID(s))
	var bd strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			bd.WriteRune(r)
			if bd.Len() == 4 {
				return bd.String()
			}
		}
	}
	return ""
}

func withNameSuffix(base, suffix string) string {
	maxBase := NameMax - 1 - len(suffix)
	if maxBase < 1 {
		return NormName(suffix)
	}
	if len(base) > maxBase {
		base = strings.TrimRight(base[:maxBase], "-")
	}
	if base == "" {
		return suffix
	}
	return base + "-" + suffix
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
	ql := strings.ToLower(strings.TrimSpace(want))
	qn := NormName(want)
	seen := map[string]bool{}
	var hits []string
	add := func(label string) {
		if label == "" || seen[label] {
			return
		}
		seen[label] = true
		hits = append(hits, label)
	}
	// Deterministic order over sessions.
	sessions := b.sortedSessionsLocked()
	for _, s := range sessions {
		if ql != "" && (strings.HasPrefix(s.Name, ql) || strings.Contains(s.Name, ql) || strings.Contains(ql, s.Name)) {
			add(s.Name)
		} else if qn != "" && (strings.HasPrefix(s.Name, qn) || strings.Contains(s.Name, qn) || strings.Contains(qn, s.Name)) {
			add(s.Name)
		}
		if s.NativeName != "" {
			nl := strings.ToLower(s.NativeName)
			nn := NormName(s.NativeName)
			if (ql != "" && (strings.Contains(nl, ql) || strings.Contains(ql, nl))) ||
				(qn != "" && nn != "" && (strings.Contains(nn, qn) || strings.Contains(qn, nn))) {
				add(s.Name)
			}
		}
		if s.Title != "" && ql != "" && strings.Contains(strings.ToLower(s.Title), ql) {
			add(fmt.Sprintf("%s (title:%q)", s.Name, Trunc(s.Title, 40)))
		}
		for _, d := range s.Delegates {
			dl := strings.ToLower(d.Name)
			dn := NormName(d.Name)
			nid := strings.ToLower(stripSID(d.NativeID))
			if (ql != "" && (strings.HasPrefix(dl, ql) || strings.Contains(dl, ql) || (len(ql) >= 3 && nid != "" && strings.HasPrefix(nid, ql)))) ||
				(qn != "" && dn != "" && (strings.HasPrefix(dn, qn) || strings.Contains(dn, qn))) {
				prefix := shortSID(s.ID)
				if prefix == "" {
					prefix = s.Name
				}
				add(prefix + "/" + d.Name)
			}
		}
	}
	if len(hits) > 5 {
		hits = hits[:5]
	}
	if len(hits) == 0 {
		return " (agentbus who)"
	}
	return " (did you mean: " + strings.Join(hits, ", ") + "?)"
}

func (b *Bus) sortedSessionsLocked() []*Session {
	out := make([]*Session, 0, len(b.sess))
	for _, s := range b.sess {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func stripSID(id string) string {
	id = strings.TrimSpace(id)
	if len(id) >= 4 && strings.EqualFold(id[:4], "sid:") {
		return id[4:]
	}
	return id
}

// ShortSID returns a compact 8-character display ID for a session key.
// Common harness prefixes ("session_", "sess_") are stripped before slicing so
// Kimi and ZCode sessions do not all collapse to "session_" or "sess_xxx".
func ShortSID(id string) string {
	raw := trimHarnessSIDPrefix(stripSID(id))
	if len(raw) > 8 {
		return raw[:8]
	}
	return raw
}

func shortSID(id string) string {
	return ShortSID(id)
}

func sameSessionID(a, b string) bool {
	sa, sb := stripSID(a), stripSID(b)
	return sa != "" && sb != "" && strings.EqualFold(sa, sb)
}

func isChildOf(child, parent *Session) bool {
	if child == nil || parent == nil || child.ID == parent.ID {
		return false
	}
	return sameSessionID(child.ParentID, parent.ID) || sameSessionID(child.RootID, parent.ID)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func matchIDQuery(id, q string) (exact bool, prefix bool) {
	sid := strings.ToLower(stripSID(id))
	sq := strings.ToLower(stripSID(q))
	if sid == "" || sq == "" {
		return false, false
	}
	coreID := strings.ToLower(trimHarnessSIDPrefix(sid))
	coreQ := strings.ToLower(trimHarnessSIDPrefix(sq))
	if sid == sq || (coreID != "" && (coreID == sq || coreID == coreQ)) {
		return true, true
	}
	if len(sq) >= 4 && (strings.HasPrefix(sid, sq) || (coreID != sid && strings.HasPrefix(coreID, sq))) {
		return false, true
	}
	if coreQ != sq && len(coreQ) >= 4 && strings.HasPrefix(coreID, coreQ) {
		return false, true
	}
	return false, false
}

func matchAlias(s *Session, q string) bool {
	qn := ""
	if isASCII(q) {
		qn = NormName(q)
	}
	for _, a := range s.Aliases {
		if strings.EqualFold(strings.TrimSpace(a), q) {
			return true
		}
		if qn != "" && NormName(a) == qn {
			return true
		}
	}
	return false
}

func matchNativeName(s *Session, q string) bool {
	if strings.TrimSpace(s.NativeName) == "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(s.NativeName), q) {
		return true
	}
	if isASCII(q) {
		qn := NormName(q)
		if qn != "" && NormName(s.NativeName) == qn {
			return true
		}
	}
	return false
}

func matchDelegateName(d Delegate, q string) bool {
	if strings.TrimSpace(d.Name) == "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(d.Name), q) {
		return true
	}
	if isASCII(q) {
		qn := NormName(q)
		if qn != "" && NormName(d.Name) == qn {
			return true
		}
	}
	return false
}

func repoRootDir(repo string) string {
	p := filepath.Clean(strings.TrimSpace(repo))
	if p == "" || p == "." {
		return ""
	}
	if strings.EqualFold(filepath.Base(p), ".git") {
		p = filepath.Dir(p)
	}
	return p
}

func repoBasename(repo, cwd string) string {
	if r := repoRootDir(repo); r != "" && r != "/" && r != "." {
		base := filepath.Base(r)
		if strings.HasSuffix(strings.ToLower(base), ".git") && len(base) > 4 {
			base = base[:len(base)-4]
		}
		if base != "" && base != "." && base != "/" {
			return base
		}
	}
	if c := filepath.Clean(strings.TrimSpace(cwd)); c != "" && c != "." && c != "/" {
		return filepath.Base(c)
	}
	return ""
}

func formatSessionChoice(s *Session) string {
	var parts []string
	if sid := shortSID(s.ID); sid != "" {
		parts = append(parts, "sid:"+sid)
	}
	if s.Title != "" {
		parts = append(parts, fmt.Sprintf("title=%q", Trunc(s.Title, 40)))
	}
	if rb := repoBasename(s.Repo, s.Cwd); rb != "" {
		parts = append(parts, "repo="+rb)
	}
	if len(parts) == 0 {
		return s.Name
	}
	return fmt.Sprintf("%s (%s)", s.Name, strings.Join(parts, ", "))
}

func formatSessionChoices(matches []*Session) string {
	choices := make([]string, 0, len(matches))
	for _, s := range matches {
		choices = append(choices, formatSessionChoice(s))
	}
	return strings.Join(choices, "; ")
}

type delegateMatch struct {
	coord *Session
	del   Delegate
}

func formatDelegateChoices(matches []delegateMatch) string {
	choices := make([]string, 0, len(matches))
	for _, m := range matches {
		prefix := shortSID(m.coord.ID)
		if prefix == "" {
			prefix = m.coord.Name
		}
		choices = append(choices, fmt.Sprintf("%s/%s (via %s)", prefix, m.del.Name, m.coord.Name))
	}
	return strings.Join(choices, "; ")
}

func (b *Bus) resolveTargetLocked(to string) (ResolveResult, error) {
	raw := strings.TrimSpace(to)
	if raw == "" {
		return ResolveResult{}, fmt.Errorf("%w: empty target", ErrBadInput)
	}
	lower := strings.ToLower(raw)

	// 1. Explicit prefix selectors first so values containing '/' (such as
	//    repo:writing/recabyss or title:a/b) are never misparsed as parent/child.
	//    Note: sid:<parent>/<child> contains '/' and intentionally falls through
	//    to hierarchical resolution below.
	if strings.HasPrefix(lower, "repo:") {
		return b.resolveRepoSelectorLocked(raw, strings.TrimSpace(raw[5:]))
	}
	if strings.HasPrefix(lower, "title:") {
		return b.resolveTitleSelectorLocked(raw, strings.TrimSpace(raw[6:]))
	}
	if strings.HasPrefix(lower, "sid:") && !strings.Contains(raw, "/") {
		return b.resolveSIDSelectorLocked(raw, strings.TrimSpace(raw[4:]))
	}

	// 2. Hierarchical parent/child (contains '/' and is not an absolute path).
	if strings.Contains(raw, "/") && !pathutil.IsAbs(raw) {
		slash := strings.LastIndexByte(raw, '/')
		parentSpec := strings.TrimSpace(raw[:slash])
		childSpec := strings.TrimSpace(raw[slash+1:])
		if parentSpec != "" && childSpec != "" {
			return b.resolveHierarchicalLocked(raw, parentSpec, childSpec)
		}
	}

	sessions := b.sortedSessionsLocked()

	// 3. Exact live Name (byName[NormName(to)]).
	if isASCII(raw) {
		if norm := NormName(raw); norm != "" {
			if s := b.byName[norm]; s != nil {
				return ResolveResult{Session: cloneSession(s)}, nil
			}
		}
	}

	// 4. Exact live Alias.
	var aliasHits []*Session
	for _, s := range sessions {
		if matchAlias(s, raw) {
			aliasHits = append(aliasHits, s)
		}
	}
	if len(aliasHits) == 1 {
		return ResolveResult{Session: cloneSession(aliasHits[0])}, nil
	}
	if len(aliasHits) > 1 {
		return ResolveResult{}, fmt.Errorf("%w: alias %q matches multiple sessions: %s", ErrAmbiguousTarget, raw, formatSessionChoices(aliasHits))
	}

	// 5. Live session ID without sid: prefix (exact or unambiguous prefix >= 4 chars).
	var exactID, prefixID []*Session
	for _, s := range sessions {
		exact, prefix := matchIDQuery(s.ID, raw)
		if exact {
			exactID = append(exactID, s)
		} else if prefix {
			prefixID = append(prefixID, s)
		}
	}
	if len(exactID) == 1 {
		return ResolveResult{Session: cloneSession(exactID[0])}, nil
	}
	if len(exactID) > 1 {
		return ResolveResult{}, fmt.Errorf("%w: session id %q matches multiple sessions: %s", ErrAmbiguousTarget, raw, formatSessionChoices(exactID))
	}
	if len(prefixID) == 1 {
		return ResolveResult{Session: cloneSession(prefixID[0])}, nil
	}
	if len(prefixID) > 1 {
		return ResolveResult{}, fmt.Errorf("%w: session id prefix %q matches multiple sessions: %s", ErrAmbiguousTarget, raw, formatSessionChoices(prefixID))
	}

	// 6. Live NativeName (exact case-insensitive or NormName match).
	var nativeHits []*Session
	for _, s := range sessions {
		if matchNativeName(s, raw) {
			nativeHits = append(nativeHits, s)
		}
	}
	if len(nativeHits) == 1 {
		return ResolveResult{Session: cloneSession(nativeHits[0])}, nil
	}
	if len(nativeHits) > 1 {
		opts := make([]string, 0, len(nativeHits))
		for _, s := range nativeHits {
			parentKey := shortSID(s.ParentID)
			if parentKey == "" {
				parentKey = shortSID(s.RootID)
			}
			if parentKey != "" {
				opts = append(opts, fmt.Sprintf("%s/%s (name=%s, sid:%s)", parentKey, s.NativeName, s.Name, shortSID(s.ID)))
			} else {
				opts = append(opts, formatSessionChoice(s))
			}
		}
		return ResolveResult{}, fmt.Errorf("%w: native name %q matches multiple sessions; specify one of: %s", ErrAmbiguousTarget, raw, strings.Join(opts, "; "))
	}

	// Before falling through to fuzzy title matching, check whether raw is a
	// recently departed bus name (in tomb). Without this guard, messaging an
	// offline peer can silently misroute to another live session whose title
	// happens to mention that peer's name (or even back to the sender itself).
	if isASCII(raw) {
		if norm := NormName(raw); norm != "" && b.tomb[norm] > b.now() {
			return ResolveResult{}, fmt.Errorf("%w: %q left the bus recently — message cannot be delivered (agentbus who)", ErrUnknownSession, raw)
		}
	}

	// 7. Unambiguous Title match (exact case-insensitive first; then substring if len(q) >= 3 and matches exactly 1 live session).
	ql := strings.ToLower(raw)
	var exactTitle, subTitle []*Session
	for _, s := range sessions {
		if strings.TrimSpace(s.Title) == "" {
			continue
		}
		tl := strings.ToLower(strings.TrimSpace(s.Title))
		if tl == ql {
			exactTitle = append(exactTitle, s)
		} else if len(raw) >= 3 && strings.Contains(tl, ql) {
			subTitle = append(subTitle, s)
		}
	}
	if len(exactTitle) == 1 {
		return ResolveResult{Session: cloneSession(exactTitle[0])}, nil
	}
	if len(exactTitle) > 1 {
		return ResolveResult{}, fmt.Errorf("%w: title %q matches multiple sessions: %s", ErrAmbiguousTarget, raw, formatSessionChoices(exactTitle))
	}
	if len(subTitle) == 1 {
		return ResolveResult{Session: cloneSession(subTitle[0])}, nil
	}

	// 8. Unregistered Delegate fallback across all live coordinators.
	var nameDel, exactIDDel, prefixIDDel []delegateMatch
	for _, s := range sessions {
		for _, d := range s.Delegates {
			if matchDelegateName(d, raw) {
				nameDel = append(nameDel, delegateMatch{coord: s, del: d})
				continue
			}
			if d.NativeID != "" {
				exact, prefix := matchIDQuery(d.NativeID, raw)
				if exact {
					exactIDDel = append(exactIDDel, delegateMatch{coord: s, del: d})
				} else if prefix {
					prefixIDDel = append(prefixIDDel, delegateMatch{coord: s, del: d})
				}
			}
		}
	}
	for _, tier := range [][]delegateMatch{nameDel, exactIDDel, prefixIDDel} {
		if len(tier) == 1 {
			m := tier[0]
			return ResolveResult{
				Session:       cloneSession(m.coord),
				Relayed:       true,
				RelayTarget:   m.del.Name,
				RelayNativeID: m.del.NativeID,
			}, nil
		}
		if len(tier) > 1 {
			return ResolveResult{}, fmt.Errorf("%w: %q matches delegates on multiple coordinators; specify one of: %s", ErrAmbiguousTarget, raw, formatDelegateChoices(tier))
		}
	}

	// 9. Not found -> ErrUnknownSession with smart suggestions.
	return ResolveResult{}, fmt.Errorf("%w: no live session %q%s", ErrUnknownSession, raw, b.suggestLocked(raw))
}

func (b *Bus) resolveHierarchicalLocked(raw, parentSpec, childSpec string) (ResolveResult, error) {
	parent, err := b.resolveParentLocked(parentSpec)
	if err != nil {
		return ResolveResult{}, err
	}

	sessions := b.sortedSessionsLocked()
	var nameHits, aliasHits, exactIDHits, nativeHits, prefixIDHits []*Session
	for _, s := range sessions {
		if !isChildOf(s, parent) {
			continue
		}
		if isASCII(childSpec) {
			if cn := NormName(childSpec); cn != "" && s.Name == cn {
				nameHits = append(nameHits, s)
				continue
			}
		}
		if matchAlias(s, childSpec) {
			aliasHits = append(aliasHits, s)
			continue
		}
		exact, prefix := matchIDQuery(s.ID, childSpec)
		if exact {
			exactIDHits = append(exactIDHits, s)
			continue
		}
		if matchNativeName(s, childSpec) {
			nativeHits = append(nativeHits, s)
			continue
		}
		if prefix {
			prefixIDHits = append(prefixIDHits, s)
		}
	}
	for _, tier := range [][]*Session{nameHits, aliasHits, exactIDHits, nativeHits, prefixIDHits} {
		if len(tier) == 1 {
			return ResolveResult{Session: cloneSession(tier[0])}, nil
		}
		if len(tier) > 1 {
			return ResolveResult{}, fmt.Errorf("%w: %q matches multiple children of %s: %s", ErrAmbiguousTarget, raw, parent.Name, formatSessionChoices(tier))
		}
	}

	// Not found among live children -> match against parent.Delegates for coordinator relay.
	var delName, delExactID, delPrefixID []Delegate
	for _, d := range parent.Delegates {
		if matchDelegateName(d, childSpec) {
			delName = append(delName, d)
			continue
		}
		if d.NativeID != "" {
			exact, prefix := matchIDQuery(d.NativeID, childSpec)
			if exact {
				delExactID = append(delExactID, d)
			} else if prefix {
				delPrefixID = append(delPrefixID, d)
			}
		}
	}
	for _, tier := range [][]Delegate{delName, delExactID, delPrefixID} {
		if len(tier) == 1 {
			d := tier[0]
			return ResolveResult{
				Session:       cloneSession(parent),
				Relayed:       true,
				RelayTarget:   d.Name,
				RelayNativeID: d.NativeID,
			}, nil
		}
		if len(tier) > 1 {
			names := make([]string, 0, len(tier))
			for _, d := range tier {
				if sid := shortSID(d.NativeID); sid != "" {
					names = append(names, fmt.Sprintf("%s (sid:%s)", d.Name, sid))
				} else {
					names = append(names, d.Name)
				}
			}
			return ResolveResult{}, fmt.Errorf("%w: %q matches multiple delegates of %s: %s", ErrAmbiguousTarget, raw, parent.Name, strings.Join(names, "; "))
		}
	}

	var avail []string
	for _, s := range sessions {
		if isChildOf(s, parent) {
			avail = append(avail, s.Name)
		}
	}
	for _, d := range parent.Delegates {
		avail = append(avail, d.Name)
	}
	if len(avail) > 0 {
		return ResolveResult{}, fmt.Errorf("%w: no child or delegate %q under %s (available: %s)", ErrUnknownSession, childSpec, parent.Name, strings.Join(avail, ", "))
	}
	return ResolveResult{}, fmt.Errorf("%w: no child or delegate %q under %s", ErrUnknownSession, childSpec, parent.Name)
}

func (b *Bus) resolveParentLocked(parentSpec string) (*Session, error) {
	lower := strings.ToLower(parentSpec)
	if strings.HasPrefix(lower, "sid:") {
		q := strings.TrimSpace(parentSpec[4:])
		if q == "" {
			return nil, fmt.Errorf("%w: empty sid selector in %q", ErrBadInput, parentSpec)
		}
		return b.findLiveByIDLocked(parentSpec, q)
	}
	if strings.HasPrefix(lower, "title:") {
		res, err := b.resolveTitleSelectorLocked(parentSpec, strings.TrimSpace(parentSpec[6:]))
		if err != nil {
			return nil, err
		}
		return b.sess[res.Session.ID], nil
	}
	if strings.HasPrefix(lower, "repo:") {
		res, err := b.resolveRepoSelectorLocked(parentSpec, strings.TrimSpace(parentSpec[5:]))
		if err != nil {
			return nil, err
		}
		return b.sess[res.Session.ID], nil
	}

	sessions := b.sortedSessionsLocked()

	// Exact Name.
	if isASCII(parentSpec) {
		if norm := NormName(parentSpec); norm != "" {
			if s := b.byName[norm]; s != nil {
				return s, nil
			}
		}
	}
	// Exact Alias.
	var aliasHits []*Session
	for _, s := range sessions {
		if matchAlias(s, parentSpec) {
			aliasHits = append(aliasHits, s)
		}
	}
	if len(aliasHits) == 1 {
		return aliasHits[0], nil
	}
	if len(aliasHits) > 1 {
		return nil, fmt.Errorf("%w: parent alias %q matches multiple sessions: %s", ErrAmbiguousTarget, parentSpec, formatSessionChoices(aliasHits))
	}
	// Session ID exact/prefix >= 4.
	var exactID, prefixID []*Session
	for _, s := range sessions {
		exact, prefix := matchIDQuery(s.ID, parentSpec)
		if exact {
			exactID = append(exactID, s)
		} else if prefix {
			prefixID = append(prefixID, s)
		}
	}
	if len(exactID) == 1 {
		return exactID[0], nil
	}
	if len(exactID) > 1 {
		return nil, fmt.Errorf("%w: parent sid %q matches multiple sessions: %s", ErrAmbiguousTarget, parentSpec, formatSessionChoices(exactID))
	}
	if len(prefixID) == 1 {
		return prefixID[0], nil
	}
	if len(prefixID) > 1 {
		return nil, fmt.Errorf("%w: parent sid prefix %q matches multiple sessions: %s", ErrAmbiguousTarget, parentSpec, formatSessionChoices(prefixID))
	}
	// NativeName.
	var nativeHits []*Session
	for _, s := range sessions {
		if matchNativeName(s, parentSpec) {
			nativeHits = append(nativeHits, s)
		}
	}
	if len(nativeHits) == 1 {
		return nativeHits[0], nil
	}
	if len(nativeHits) > 1 {
		return nil, fmt.Errorf("%w: parent native name %q matches multiple sessions: %s", ErrAmbiguousTarget, parentSpec, formatSessionChoices(nativeHits))
	}
	// Title (exact or unique substring >= 3).
	ql := strings.ToLower(parentSpec)
	var exactTitle, subTitle []*Session
	for _, s := range sessions {
		if strings.TrimSpace(s.Title) == "" {
			continue
		}
		tl := strings.ToLower(strings.TrimSpace(s.Title))
		if tl == ql {
			exactTitle = append(exactTitle, s)
		} else if len(parentSpec) >= 3 && strings.Contains(tl, ql) {
			subTitle = append(subTitle, s)
		}
	}
	if len(exactTitle) == 1 {
		return exactTitle[0], nil
	}
	if len(exactTitle) > 1 {
		return nil, fmt.Errorf("%w: parent title %q matches multiple sessions: %s", ErrAmbiguousTarget, parentSpec, formatSessionChoices(exactTitle))
	}
	if len(subTitle) == 1 {
		return subTitle[0], nil
	}
	// Repo fallback.
	if res, err := b.resolveRepoSelectorLocked(parentSpec, parentSpec); err == nil {
		return b.sess[res.Session.ID], nil
	} else if errors.Is(err, ErrAmbiguousTarget) {
		return nil, err
	}
	if len(subTitle) > 1 {
		return nil, fmt.Errorf("%w: parent title %q matches multiple sessions: %s", ErrAmbiguousTarget, parentSpec, formatSessionChoices(subTitle))
	}
	return nil, fmt.Errorf("%w: no live parent session %q%s", ErrUnknownSession, parentSpec, b.suggestLocked(parentSpec))
}

func (b *Bus) findLiveByIDLocked(raw, q string) (*Session, error) {
	sessions := b.sortedSessionsLocked()
	var exactHits, prefixHits []*Session
	for _, s := range sessions {
		exact, prefix := matchIDQuery(s.ID, q)
		if exact {
			exactHits = append(exactHits, s)
		} else if prefix {
			prefixHits = append(prefixHits, s)
		}
	}
	if len(exactHits) == 1 {
		return exactHits[0], nil
	}
	if len(exactHits) > 1 {
		return nil, fmt.Errorf("%w: %q matches multiple sessions: %s", ErrAmbiguousTarget, raw, formatSessionChoices(exactHits))
	}
	if len(prefixHits) == 1 {
		return prefixHits[0], nil
	}
	if len(prefixHits) > 1 {
		return nil, fmt.Errorf("%w: %q matches multiple sessions: %s", ErrAmbiguousTarget, raw, formatSessionChoices(prefixHits))
	}
	return nil, fmt.Errorf("%w: no live session %q%s", ErrUnknownSession, raw, b.suggestLocked(q))
}

func (b *Bus) resolveSIDSelectorLocked(raw, q string) (ResolveResult, error) {
	if q == "" {
		return ResolveResult{}, fmt.Errorf("%w: empty sid selector", ErrBadInput)
	}
	s, err := b.findLiveByIDLocked(raw, q)
	if err == nil {
		return ResolveResult{Session: cloneSession(s)}, nil
	}
	if errors.Is(err, ErrAmbiguousTarget) {
		return ResolveResult{}, err
	}
	// No live session matched -> search live coordinators' Delegates by NativeID.
	sessions := b.sortedSessionsLocked()
	var exactDel, prefixDel []delegateMatch
	for _, coord := range sessions {
		for _, d := range coord.Delegates {
			if d.NativeID == "" {
				continue
			}
			exact, prefix := matchIDQuery(d.NativeID, q)
			if exact {
				exactDel = append(exactDel, delegateMatch{coord: coord, del: d})
			} else if prefix {
				prefixDel = append(prefixDel, delegateMatch{coord: coord, del: d})
			}
		}
	}
	for _, tier := range [][]delegateMatch{exactDel, prefixDel} {
		if len(tier) == 1 {
			m := tier[0]
			return ResolveResult{
				Session:       cloneSession(m.coord),
				Relayed:       true,
				RelayTarget:   m.del.Name,
				RelayNativeID: m.del.NativeID,
			}, nil
		}
		if len(tier) > 1 {
			return ResolveResult{}, fmt.Errorf("%w: %q matches delegates on multiple coordinators: %s", ErrAmbiguousTarget, raw, formatDelegateChoices(tier))
		}
	}
	return ResolveResult{}, fmt.Errorf("%w: no live session or delegate %q%s", ErrUnknownSession, raw, b.suggestLocked(q))
}

func (b *Bus) resolveTitleSelectorLocked(raw, q string) (ResolveResult, error) {
	if q == "" {
		return ResolveResult{}, fmt.Errorf("%w: empty title selector", ErrBadInput)
	}
	ql := strings.ToLower(q)
	sessions := b.sortedSessionsLocked()
	var exactHits, subHits []*Session
	for _, s := range sessions {
		if strings.TrimSpace(s.Title) == "" {
			continue
		}
		tl := strings.ToLower(strings.TrimSpace(s.Title))
		if tl == ql {
			exactHits = append(exactHits, s)
		} else if strings.Contains(tl, ql) {
			subHits = append(subHits, s)
		}
	}
	if len(exactHits) == 1 {
		return ResolveResult{Session: cloneSession(exactHits[0])}, nil
	}
	if len(exactHits) > 1 {
		return ResolveResult{}, fmt.Errorf("%w: %q matches multiple sessions: %s", ErrAmbiguousTarget, raw, formatSessionChoices(exactHits))
	}
	if len(subHits) == 1 {
		return ResolveResult{Session: cloneSession(subHits[0])}, nil
	}
	if len(subHits) > 1 {
		return ResolveResult{}, fmt.Errorf("%w: %q matches multiple sessions: %s", ErrAmbiguousTarget, raw, formatSessionChoices(subHits))
	}
	return ResolveResult{}, fmt.Errorf("%w: no live session with title matching %q%s", ErrUnknownSession, q, b.suggestLocked(q))
}

func (b *Bus) resolveRepoSelectorLocked(raw, q string) (ResolveResult, error) {
	if q == "" {
		return ResolveResult{}, fmt.Errorf("%w: empty repo selector", ErrBadInput)
	}
	ql := strings.ToLower(q)
	qClean := filepath.Clean(q)
	sessions := b.sortedSessionsLocked()
	var exactHits, subHits []*Session
	for _, s := range sessions {
		rb := strings.ToLower(repoBasename(s.Repo, ""))
		cb := strings.ToLower(repoBasename("", s.Cwd))
		repoPath := strings.ToLower(strings.TrimSpace(s.Repo))
		cwdPath := strings.ToLower(strings.TrimSpace(s.Cwd))
		exact := (rb != "" && rb == ql) ||
			(cb != "" && cb == ql) ||
			(s.Repo != "" && pathutil.Equal(s.Repo, q)) ||
			(s.Cwd != "" && pathutil.Equal(s.Cwd, q)) ||
			(s.Repo != "" && pathutil.Equal(repoRootDir(s.Repo), qClean))
		if exact {
			exactHits = append(exactHits, s)
			continue
		}
		if (rb != "" && strings.Contains(rb, ql)) ||
			(cb != "" && strings.Contains(cb, ql)) ||
			(repoPath != "" && strings.Contains(repoPath, ql)) ||
			(cwdPath != "" && strings.Contains(cwdPath, ql)) {
			subHits = append(subHits, s)
		}
	}
	matches := exactHits
	if len(matches) == 0 {
		matches = subHits
	}
	if len(matches) == 0 {
		return ResolveResult{}, fmt.Errorf("%w: no live session in repo %q%s", ErrUnknownSession, q, b.suggestLocked(q))
	}
	if len(matches) == 1 {
		return ResolveResult{Session: cloneSession(matches[0])}, nil
	}
	now := b.now()
	var working []*Session
	for _, s := range matches {
		if b.workingLocked(s, now) {
			working = append(working, s)
		}
	}
	if len(working) == 1 {
		return ResolveResult{Session: cloneSession(working[0])}, nil
	}
	return ResolveResult{}, fmt.Errorf("%w: %q matches multiple sessions: %s", ErrAmbiguousTarget, raw, formatSessionChoices(matches))
}

// MatchSessions filters sessions case-insensitively by SID (including
// delegates' NativeID), Repo (repo dir, basename, cwd), Title (title & group),
// Agent, and free-text Query across all identity fields and delegates.
func MatchSessions(sessions []Session, q SearchQuery) []Session {
	qSID := strings.ToLower(stripSID(strings.TrimSpace(q.SID)))
	qRepo := strings.ToLower(strings.TrimSpace(q.Repo))
	qTitle := strings.ToLower(strings.TrimSpace(q.Title))
	qAgent := strings.ToLower(strings.TrimSpace(q.Agent))
	qFree := strings.ToLower(strings.TrimSpace(q.Query))

	out := make([]Session, 0, len(sessions))
	for i := range sessions {
		s := &sessions[i]
		if !sessionMatchesQuery(s, qSID, qRepo, qTitle, qAgent, qFree) {
			continue
		}
		out = append(out, *cloneSession(s))
	}
	return out
}

func sessionMatchesQuery(s *Session, qSID, qRepo, qTitle, qAgent, qFree string) bool {
	if qSID != "" {
		matched := strings.Contains(strings.ToLower(stripSID(s.ID)), qSID) ||
			strings.Contains(strings.ToLower(s.ID), qSID)
		if !matched {
			for _, d := range s.Delegates {
				if d.NativeID != "" && (strings.Contains(strings.ToLower(stripSID(d.NativeID)), qSID) ||
					strings.Contains(strings.ToLower(d.NativeID), qSID)) {
					matched = true
					break
				}
			}
		}
		if !matched {
			return false
		}
	}
	if qRepo != "" {
		matched := strings.Contains(strings.ToLower(s.Repo), qRepo) ||
			strings.Contains(strings.ToLower(repoBasename(s.Repo, "")), qRepo) ||
			strings.Contains(strings.ToLower(s.Cwd), qRepo) ||
			strings.Contains(strings.ToLower(repoBasename("", s.Cwd)), qRepo)
		if !matched {
			return false
		}
	}
	if qTitle != "" {
		matched := strings.Contains(strings.ToLower(s.Title), qTitle) ||
			strings.Contains(strings.ToLower(s.Group), qTitle)
		if !matched {
			return false
		}
	}
	if qAgent != "" {
		if !strings.Contains(strings.ToLower(s.Agent), qAgent) {
			return false
		}
	}
	if qFree != "" {
		if !sessionMatchesFreeToken(s, qFree) {
			tokens := strings.Fields(qFree)
			if len(tokens) <= 1 {
				return false
			}
			for _, tok := range tokens {
				if !sessionMatchesFreeToken(s, tok) {
					return false
				}
			}
		}
	}
	return true
}

func sessionMatchesFreeToken(s *Session, tok string) bool {
	tokStripped := strings.ToLower(stripSID(tok))
	fields := []string{
		s.ID,
		stripSID(s.ID),
		s.Name,
		s.Agent,
		s.Cwd,
		s.Repo,
		repoBasename(s.Repo, ""),
		repoBasename("", s.Cwd),
		s.Branch,
		s.Status,
		s.Title,
		s.NativeName,
		s.ParentID,
		stripSID(s.ParentID),
		s.RootID,
		stripSID(s.RootID),
		s.Group,
	}
	for _, f := range fields {
		if f != "" && strings.Contains(strings.ToLower(f), tok) {
			return true
		}
	}
	if tokStripped != tok && tokStripped != "" {
		if strings.Contains(strings.ToLower(stripSID(s.ID)), tokStripped) {
			return true
		}
	}
	for _, a := range s.Aliases {
		if strings.Contains(strings.ToLower(a), tok) {
			return true
		}
	}
	for _, d := range s.Delegates {
		if strings.Contains(strings.ToLower(d.Name), tok) ||
			strings.Contains(strings.ToLower(d.NativeID), tok) ||
			strings.Contains(strings.ToLower(stripSID(d.NativeID)), tok) ||
			(tokStripped != "" && d.NativeID != "" && strings.Contains(strings.ToLower(stripSID(d.NativeID)), tokStripped)) ||
			strings.Contains(strings.ToLower(d.Role), tok) ||
			strings.Contains(strings.ToLower(d.State), tok) {
			return true
		}
	}
	return false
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
		cp.Capabilities = nil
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
	if len(b.reclaim) > 0 {
		st.Reclaim = make(map[string]ReclaimEntry, len(b.reclaim))
		for id, rec := range b.reclaim {
			st.Reclaim[id] = rec
		}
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
	b.reclaim = map[string]ReclaimEntry{}
	b.agyCreds = map[string]agyHostCred{}
	b.rates = map[string][]int64{}
	b.dup = map[string]dupEntry{}
	b.touches = nil
	b.lastReap = time.Time{}
	b.recent = append([]Msg(nil), st.Recent...)
	for n, q := range st.Mine {
		b.mine[n] = append([]Msg(nil), q...)
	}
	b.seq = st.Seq
	for _, s := range st.Sessions {
		cp := cloneSession(s)
		if isSyntheticBusTitle(cp.Title) {
			cp.Title = ""
		}
		b.sess[cp.ID] = cp
		b.byName[cp.Name] = cp
	}
	inInbox := map[string]map[string]bool{}
	for n, q := range st.Inboxes {
		if len(q) > 0 {
			b.inbox[n] = append([]Msg(nil), q...)
			mset := make(map[string]bool, len(q))
			for _, m := range q {
				mset[m.ID] = true
			}
			inInbox[n] = mset
		}
	}
	now := b.now()
	for id, recipients := range st.Receipts {
		for name, r := range recipients {
			if r.State == DeliveryPushing {
				r.State = DeliveryQueued
			}
			// Heal legacy/orphaned "queued" receipts whose unread copy is no
			// longer in any live inbox (e.g. expired or departed before upgrade).
			if r.State == DeliveryQueued && !inInbox[name][id] {
				if b.byName[name] == nil {
					r.State = DeliveryUndelivered
					if r.Error == "" {
						r.Error = "session left before delivery"
					}
				} else {
					r.State = DeliveryExpired
					if r.Error == "" {
						r.Error = "message TTL exceeded before delivery"
					}
				}
				if r.UpdatedAt == 0 {
					r.UpdatedAt = now
				}
			}
			b.setReceiptLocked(id, name, r)
		}
	}
	for n, e := range st.Tomb {
		b.tomb[n] = e
	}
	for id, rec := range st.Reclaim {
		b.reclaim[id] = rec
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

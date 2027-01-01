// Package server is the agentbus daemon: a tiny local-socket JSON-lines
// server wrapping the bus, with atomic state persistence to state.json.
package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/windviki/agentbus/internal/bus"
	"github.com/windviki/agentbus/internal/client"
	"github.com/windviki/agentbus/internal/config"
	"github.com/windviki/agentbus/internal/delivery"
	"github.com/windviki/agentbus/internal/localconn"
	"github.com/windviki/agentbus/internal/proto"
	"github.com/windviki/agentbus/internal/sessionmeta"
	"github.com/windviki/agentbus/internal/web"
)

const defaultVersion = "0.4.1"

// Version may be stamped at link time via -ldflags "-X github.com/windviki/agentbus/internal/server.Version=...".
// When left empty, init() checks module build info (for `go install ...@vX.Y.Z`)
// and falls back to defaultVersion.
var Version = ""

func init() {
	if Version != "" {
		return // explicitly stamped via -ldflags
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		if v := parseBuildVersion(bi.Main.Version); v != "" {
			Version = v
			return
		}
	}
	Version = defaultVersion
}

func parseBuildVersion(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "(devel)" {
		return ""
	}
	v := strings.TrimPrefix(raw, "v")
	if strings.Contains(v, "+dirty") || strings.HasPrefix(v, "0.0.0-") || isPseudoVersion(v) {
		return ""
	}
	core := v
	if idx := strings.IndexAny(core, "-+"); idx >= 0 {
		core = core[:idx]
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return ""
	}
	for _, p := range parts {
		if p == "" {
			return ""
		}
		if _, err := strconv.Atoi(p); err != nil {
			return ""
		}
	}
	return v
}

// isPseudoVersion reports whether v looks like a Go VCS pseudo-version
// (e.g. 0.3.3-0.20261212172109-5d8196013268 or 1.2.3-rc.1.0.20261212172109-5d8196013268).
func isPseudoVersion(v string) bool {
	if plus := strings.IndexByte(v, '+'); plus >= 0 {
		v = v[:plus]
	}
	dash := strings.IndexByte(v, '-')
	if dash < 0 {
		return false
	}
	pre := v[dash+1:]
	lastDash := strings.LastIndexByte(pre, '-')
	if lastDash < 0 {
		return false
	}
	rev := pre[lastDash+1:]
	if len(rev) < 12 {
		return false
	}
	for _, r := range rev {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	tsPart := pre[:lastDash]
	if dot := strings.LastIndexByte(tsPart, '.'); dot >= 0 {
		tsPart = tsPart[dot+1:]
	}
	if len(tsPart) != 14 {
		return false
	}
	for _, r := range tsPart {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

type nativeRetry struct {
	next  time.Time
	fails int
}

type Server struct {
	home          string
	configPath    string
	b             *bus.Bus
	started       time.Time
	statePath     string
	saveMu        sync.Mutex
	writeMu       sync.Mutex
	saving        bool
	webAddr       string
	webUIDisabled bool
	flushMu       sync.Mutex
	flushStateMu  sync.Mutex
	flushRunning  bool
	flushPending  bool
	retryMu       sync.Mutex
	retryAt       map[string]nativeRetry
	commitMu      sync.Mutex
	commits       map[string][]chan struct{}
	metaResolver  func(sessionmeta.Input) sessionmeta.Info
	stopOnce      sync.Once
	stop          func()
}

// RunOptions overrides config.toml and AGENTBUS_* environment variables for
// a single daemon invocation (CLI flags > env > config.toml > defaults).
type RunOptions struct {
	ConfigPath string
	WebEnabled *bool
	WebUI      *bool
	WebHost    string
	WebPort    int
}

// Run serves in the foreground until SIGTERM/SIGINT or a shutdown op, loading
// configuration from <home>/config.toml (or AGENTBUS_CONFIG) and env vars.
func Run(home string) error {
	return RunWithOptions(home, RunOptions{})
}

// RunWithOptions serves in the foreground with optional CLI-level overrides.
func RunWithOptions(home string, opt RunOptions) error {
	cfg, err := config.LoadPath(home, opt.ConfigPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(opt.ConfigPath) != "" && !cfg.Exists {
		return fmt.Errorf("config file not found: %s", cfg.Path)
	}
	if opt.WebEnabled != nil {
		cfg.Web.Enabled = *opt.WebEnabled
	}
	if opt.WebUI != nil {
		cfg.Web.UI = *opt.WebUI
	}
	if h := strings.TrimSpace(opt.WebHost); h != "" {
		cfg.Web.Host = h
	}
	if opt.WebPort != 0 {
		if opt.WebPort < 1 || opt.WebPort > 65535 {
			return fmt.Errorf("invalid --web-port %d (expected 1-65535)", opt.WebPort)
		}
		cfg.Web.Port = opt.WebPort
	}

	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	lockFile, err := acquireDaemonLock(home)
	if err != nil {
		return fmt.Errorf("%w (%s)", err, client.SocketPath(home))
	}
	if lockFile != nil {
		defer lockFile.Close()
	}
	if client.Alive(home) {
		return fmt.Errorf("agentbus daemon already running (%s)", client.SocketPath(home))
	}
	s := &Server{home: home, configPath: opt.ConfigPath, started: time.Now(), statePath: filepath.Join(home, "state.json"), retryAt: map[string]nativeRetry{}}
	busOpts := bus.DefaultOptions()
	busOpts.IdleTTLSeconds = cfg.Bus.IdleTTLSeconds
	busOpts.SubagentIdleTTLSeconds = cfg.Bus.SubagentIdleTTLSeconds
	busOpts.BusyTTLSeconds = cfg.Bus.BusyTTLSeconds
	s.b = bus.New(busOpts)
	s.loadState()

	sock := client.SocketPath(home)
	_ = localconn.Cleanup(home) // safe: daemon.lock + Alive() proved nothing is listening
	ln, err := localconn.Listen(home)
	if err != nil {
		return err
	}
	_ = os.Chmod(sock, 0o600)
	pidFile := filepath.Join(home, "daemon.pid")
	_ = os.WriteFile(pidFile, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o600)
	stopCh := make(chan struct{})

	// Web dashboard + A2A boundary (configure via config.toml, AGENTBUS_WEB*, or serve flags).
	var webClose func()
	webOpts := web.OptionsFromConfig(cfg.Web)
	webOpts.Home = home
	webOpts.ConfigPath = opt.ConfigPath
	webOpts.ControlFn = func(ctx context.Context, req proto.Request) proto.Response {
		return s.handleControl(ctx, &req)
	}
	webOpts.SpawnFn = func(ctx context.Context, req proto.Request) proto.Response {
		return s.handleSpawn(ctx, &req)
	}
	webOpts.HostsFn = func(ctx context.Context) []proto.HostCapability {
		return s.discoverHosts(ctx)
	}
	s.webAddr, webClose = web.StartWithOptions(s.b, Version, s.started, webOpts, func() {
		s.save()
		s.triggerFlush()
	})
	s.webUIDisabled = s.webAddr != "" && !webOpts.UI
	s.stop = func() {
		s.stopOnce.Do(func() {
			close(stopCh)
			if webClose != nil {
				webClose()
			}
			s.saveNow()
			_ = ln.Close()
			_ = localconn.Cleanup(home)
			_ = os.Remove(pidFile)
		})
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sig)
	go func() {
		select {
		case <-sig:
			s.stop()
			if lockFile != nil {
				_ = lockFile.Close()
			}
			os.Exit(0)
		case <-stopCh:
		}
	}()
	go func() {
		if !backfillDisabled() {
			if n := s.backfillMeta(stopCh, false); n > 0 {
				s.b.Reap()
				s.save()
			}
		}
	}()
	go func() {
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				if !backfillDisabled() {
					s.backfillMeta(stopCh, true)
				}
				s.b.Reap()
				s.pruneRetryAt()
				s.saveNow()
			case <-stopCh:
				return
			}
		}
	}()
	go func() {
		t := time.NewTicker(1 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				if len(s.b.PendingNative()) > 0 {
					s.triggerFlush()
				}
			case <-stopCh:
				return
			}
		}
	}()

	defer func() {
		s.stop()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go s.handle(conn)
	}
}

func (s *Server) handle(conn net.Conn) {
	defer conn.Close()
	connCtx, cancelConn := context.WithCancel(context.Background())
	defer cancelConn()
	done := make(chan struct{})
	defer close(done)

	lines := make(chan string)
	go func() {
		defer close(lines)
		defer cancelConn()
		sc := bufio.NewScanner(conn)
		sc.Buffer(make([]byte, 0, 64*1024), 256*1024)
		for sc.Scan() {
			select {
			case lines <- sc.Text():
			case <-done:
				return
			}
		}
	}()

	for line := range lines {
		if len(line) == 0 {
			continue
		}
		var req proto.Request
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			if s.write(conn, proto.Response{Error: "bad request: " + err.Error()}) != nil {
				return
			}
			continue
		}
		reqCtx := context.Background()
		if req.WaitMs > 0 {
			reqCtx = connCtx
		}
		if req.Op == "mine" || req.Op == "poll" || req.Op == "reply" {
			s.waitPendingCommit(req.ID)
		} else if req.Op == "receipt" {
			s.waitPendingCommit("")
		}
		resp, shutdown, commit := s.dispatchCtx(reqCtx, &req, true)
		var finishCommit func()
		if commit != nil {
			finishCommit = s.beginPendingCommit(req.ID)
		}
		writeErr := s.write(conn, resp)
		if commit != nil {
			commit(writeErr)
			finishCommit()
		}
		if writeErr != nil {
			return
		}
		if shutdown {
			go func() {
				time.Sleep(100 * time.Millisecond) // let the reply flush
				if s.stop != nil {
					s.stop()
				}
			}()
		}
	}
}

func (s *Server) write(conn net.Conn, resp proto.Response) error {
	data, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	_, err = conn.Write(append(data, '\n'))
	return err
}

// beginPendingCommit registers a gate before writing a deferred-commit poll
// response to the socket so immediate follow-up calls (mine, reply, poll,
// receipt) from the same client do not race ahead of CompleteClaim.
func (s *Server) beginPendingCommit(id string) func() {
	if id == "" {
		return func() {}
	}
	done := make(chan struct{})
	s.commitMu.Lock()
	if s.commits == nil {
		s.commits = map[string][]chan struct{}{}
	}
	s.commits[id] = append(s.commits[id], done)
	s.commitMu.Unlock()
	return func() {
		s.commitMu.Lock()
		list := s.commits[id]
		for i, ch := range list {
			if ch == done {
				list = append(list[:i], list[i+1:]...)
				break
			}
		}
		if len(list) == 0 {
			delete(s.commits, id)
		} else {
			s.commits[id] = list
		}
		s.commitMu.Unlock()
		close(done)
	}
}

func (s *Server) waitPendingCommit(id string) {
	s.commitMu.Lock()
	var waits []chan struct{}
	if id != "" {
		waits = append(waits, s.commits[id]...)
	} else {
		for _, list := range s.commits {
			waits = append(waits, list...)
		}
	}
	s.commitMu.Unlock()
	if len(waits) == 0 {
		return
	}
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	for _, ch := range waits {
		select {
		case <-ch:
		case <-timer.C:
			return
		}
	}
}

func errResp(err error) proto.Response {
	return proto.Response{Error: err.Error()}
}

// replyMissHint explains why `reply` found nothing to answer. The wording is
// what the agent reads next, so it names the cause and the next command.
func replyMissHint(peer, why string) string {
	who := "this session"
	if peer != "" {
		who = "'" + peer + "'"
	}
	switch why {
	case bus.ReplyGone:
		return fmt.Sprintf(" — %s has left the bus, so a reply cannot reach it; nothing to do (roster: agentbus who)", who)
	case bus.ReplySelf:
		return fmt.Sprintf(" — the newest message from %s was sent under this session's own name: this shell resolves to a sibling session's identity (shared host). Check `agentbus doctor --probe` and pass --session <key> from your SessionStart summary", who)
	default:
		return " (use: agentbus send <name> \"...\")"
	}
}

func targetStateLabel(t *bus.Session) string {
	if t == nil {
		return ""
	}
	switch {
	case t.Working:
		return bus.StateWorking
	case t.Waiting:
		return "waiting"
	default:
		return bus.StateIdle
	}
}

func populateTargetDiagnostics(resp *proto.Response, target *bus.Session, kind string) {
	if target == nil {
		return
	}
	resp.TargetAgent = target.Agent
	resp.TargetState = targetStateLabel(target)
	resp.TargetCanWake = target.Capabilities != nil && target.Capabilities.Wake
	resp.TargetControl = ""
	if target.Control != nil {
		resp.TargetControl = target.Control.Action
	}
	resp.DeliveryWarning = ""
	if target.Control != nil && target.Control.Action == bus.ControlHold {
		resp.DeliveryWarning = fmt.Sprintf("target '%s' is paused (HOLD) — wakeups and tool execution are suppressed until resumed", target.Name)
		return
	}
	if target.Working {
		return
	}
	wakePolicy := ""
	if target.Delivery != nil {
		wakePolicy = strings.ToLower(strings.TrimSpace(target.Delivery.Wake))
	}
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		k = bus.KindChat
	}
	switch k {
	case bus.KindRequest, bus.KindUrgent:
		switch wakePolicy {
		case "none", "never", "off":
			resp.DeliveryWarning = fmt.Sprintf("target '%s' has wake policy \"none\" — message will wait until its next turn", target.Name)
		case "urgent":
			if k == bus.KindRequest {
				resp.DeliveryWarning = fmt.Sprintf("target '%s' only wakes on urgent messages (AGENTBUS_WAKE=urgent) — use --urgent / --kind urgent if immediate wake is needed", target.Name)
			} else if !resp.TargetCanWake {
				resp.DeliveryWarning = fmt.Sprintf("target '%s' [%s] is %s and has no native wake — message stays queued until its next prompt", target.Name, target.Agent, resp.TargetState)
			}
		default:
			if !resp.TargetCanWake {
				resp.DeliveryWarning = fmt.Sprintf("target '%s' [%s] is %s and has no native wake — message stays queued until its next prompt", target.Name, target.Agent, resp.TargetState)
			}
		}
	case bus.KindChat, bus.KindNotice:
		switch {
		case wakePolicy == "all" && resp.TargetCanWake:
			// Target opted into waking on all message kinds.
		case !resp.TargetCanWake:
			resp.DeliveryWarning = fmt.Sprintf("target '%s' [%s] is %s and has no native wake — %s waits for its next prompt", target.Name, target.Agent, resp.TargetState, k)
		case wakePolicy == "none" || wakePolicy == "never" || wakePolicy == "off":
			resp.DeliveryWarning = fmt.Sprintf("target '%s' is %s with wake policy \"none\" — %s waits for its next turn", target.Name, resp.TargetState, k)
		case wakePolicy == "urgent":
			resp.DeliveryWarning = fmt.Sprintf("target '%s' is %s (AGENTBUS_WAKE=urgent) — %s will not wake it (waits for next turn; use --urgent if immediate wake is needed)", target.Name, resp.TargetState, k)
		default:
			resp.DeliveryWarning = fmt.Sprintf("target '%s' is %s — %s will not wake it (waits for next turn; use ask or --kind request to wake)", target.Name, resp.TargetState, k)
		}
	}
}

func (s *Server) applyDelivery(id string, d *proto.Delivery) (hydrated bool, err error) {
	if id == "" || d == nil {
		return false, nil
	}
	siblings, err := s.b.SetDeliveryHydrated(id, d.Bus())
	if err != nil {
		return false, err
	}
	s.clearNativeRetry(id)
	for _, sib := range siblings {
		s.clearNativeRetry(sib)
	}
	return len(siblings) > 0, nil
}

func populateBroadcastDiagnostics(resp *proto.Response, sr bus.SendResult) {
	resp.WorkingRecipients = sr.WorkingRecipients
	resp.IdleRecipients = sr.IdleRecipients
	if sr.Dup {
		return
	}
	switch {
	case sr.Recipients == 0 && sr.Skipped > 0:
		resp.DeliveryWarning = fmt.Sprintf("no other matching sessions in this repo (%d in other repos skipped; pass --global to include)", sr.Skipped)
	case sr.Recipients == 0:
		resp.DeliveryWarning = "no other matching live sessions on the bus"
	case sr.WorkingRecipients == 0 && sr.IdleRecipients > 0:
		resp.DeliveryWarning = fmt.Sprintf("all %d recipient(s) are idle — broadcast will not wake them", sr.IdleRecipients)
	}
}

func (s *Server) dispatch(r *proto.Request) (proto.Response, bool) {
	resp, shutdown, _ := s.dispatchCtx(context.Background(), r, false)
	return resp, shutdown
}

func (s *Server) dispatchCtx(ctx context.Context, r *proto.Request, deferCommit bool) (proto.Response, bool, func(error)) {
	resp := proto.Response{Ok: true}
	switch r.Op {
	case "ping":
		resp.Version, resp.Home, resp.Uptime = Version, s.home, int64(time.Since(s.started)/time.Second)
	case "register":
		sess, renamed, err := s.b.RegisterWithMeta(r.ID, r.Want, r.Agent, r.Cwd, r.Branch, r.Pid, r.PidStart, r.SessionMeta())
		if err != nil {
			return errResp(err), false, nil
		}
		s.b.SetRepo(r.ID, r.Repo)
		if r.Delivery != nil {
			if _, err := s.applyDelivery(r.ID, r.Delivery); err != nil {
				return errResp(err), false, nil
			}
		}
		// A hook may report the turn state with the same round-trip; a
		// SessionStart registers the session as idle until its first prompt.
		if r.State != "" {
			if _, err := s.b.SetStateWithWaiting(r.ID, r.State, r.Waiting); err != nil {
				return errResp(err), false, nil
			}
		}
		resp.Name, resp.RenamedFrom, resp.Agent = sess.Name, renamed, sess.Agent
		resp.Control = s.b.ControlOf(r.ID)
		resp.Sessions = others(s.b.Who(), sess.Name)
		s.save()
		s.triggerFlush()
	case "announce":
		if r.ID != "" && r.Delivery != nil {
			_, _ = s.applyDelivery(r.ID, r.Delivery)
			s.triggerFlush()
		}
		sess, err := s.b.Announce(r.ID, r.Status)
		if err != nil {
			return errResp(err), false, nil
		}
		resp.Name = sess.Name
		s.save()
	case "send":
		from := r.From
		if r.ID != "" {
			if r.Delivery != nil {
				if hydrated, _ := s.applyDelivery(r.ID, r.Delivery); hydrated {
					s.triggerFlush()
				}
			}
			name, ok := s.b.NameOf(r.ID)
			if !ok {
				return errResp(fmt.Errorf("%w: %s", bus.ErrUnknownSession, r.ID)), false, nil
			}
			from = name
		} else if from == "" {
			from = "user"
		}
		sr, err := s.b.SendWithOptions(from, r.To, r.Body, r.Kind, r.ReplyTo, bus.SendOptions{
			Repo: r.Repo, Global: r.Global, WorkingOnly: r.WorkingOnly,
		})
		if err != nil {
			return errResp(err), false, nil
		}
		m := sr.Msg
		resp.MsgID, resp.Recipients, resp.Skipped, resp.Dup = m.ID, sr.Recipients, sr.Skipped, sr.Dup
		if m.To != "" && m.To != "all" {
			resp.Peer = m.To
			populateTargetDiagnostics(&resp, sr.Target, m.Kind)
		} else if m.To == "all" {
			populateBroadcastDiagnostics(&resp, sr)
		}
		if sr.Resolved != nil && sr.Resolved.Relayed {
			resp.RelayedVia = sr.Resolved.Session.Name
			resp.RelayedTarget = sr.Resolved.RelayTarget
			resp.RelayedNativeID = sr.Resolved.RelayNativeID
		}
		s.save()
		s.triggerFlush()
	case "ask":
		// request + wait-for-reply: send kind=request (or kind=urgent when
		// explicitly requested), then long-wait for the first reply from the
		// peer (taken from the inbox so it is not double-delivered by hooks).
		if r.ID == "" {
			return errResp(fmt.Errorf("ask requires a session identity")), false, nil
		}
		if r.Delivery != nil {
			if hydrated, _ := s.applyDelivery(r.ID, r.Delivery); hydrated {
				s.triggerFlush()
			}
		}
		name, ok := s.b.NameOf(r.ID)
		if !ok {
			return errResp(fmt.Errorf("%w: %s", bus.ErrUnknownSession, r.ID)), false, nil
		}
		askKind := strings.ToLower(strings.TrimSpace(r.Kind))
		if askKind == "" {
			askKind = bus.KindRequest
		}
		if askKind != bus.KindRequest && askKind != bus.KindUrgent {
			return errResp(fmt.Errorf("%w: ask kind must be request or urgent", bus.ErrBadInput)), false, nil
		}
		sr, err := s.b.SendWithOptions(name, r.To, r.Body, askKind, "", bus.SendOptions{Global: true})
		if err != nil {
			return errResp(err), false, nil
		}
		m := sr.Msg
		resp.MsgID = m.ID
		resp.Dup = sr.Dup
		if m.To != "" && m.To != "all" {
			resp.Peer = m.To
			populateTargetDiagnostics(&resp, sr.Target, askKind)
		}
		if sr.Resolved != nil && sr.Resolved.Relayed {
			resp.RelayedVia = sr.Resolved.Session.Name
			resp.RelayedTarget = sr.Resolved.RelayTarget
			resp.RelayedNativeID = sr.Resolved.RelayNativeID
		}
		s.save()
		s.triggerFlush()
		if r.WaitMs > 0 {
			// Only a reply that postdates the request may answer it; an older
			// reply-kind note from the same peer stays in the inbox. Exit early
			// if the target leaves the bus while we wait.
			reply, got, gone, _ := s.b.TakeReplyOrGone(ctx, r.ID, m.To, m.ID, m.Ts, time.Duration(r.WaitMs)*time.Millisecond)
			if got {
				resp.Messages = []bus.Msg{reply}
				resp.DeliveryWarning = ""
			} else if gone {
				resp.TargetGone = true
				resp.TargetState = "gone"
				resp.DeliveryWarning = fmt.Sprintf("'%s' left the bus while waiting for a reply", m.To)
			} else {
				// Refresh live target diagnostics and surface any native push error.
				if cur, ok := s.b.SessionByName(m.To); ok {
					populateTargetDiagnostics(&resp, cur, askKind)
				}
				if rcpt, ok := s.b.Receipts(m.ID)[m.To]; ok && rcpt.Error != "" {
					resp.PushError = rcpt.Error
					resp.DeliveryWarning = fmt.Sprintf("native push to '%s' failed: %s", m.To, rcpt.Error)
				}
			}
			s.save()
		}
	case "reply":
		// Answer the most recent delivered peer message (kind=reply with
		// replyTo pointing at it), so agents can reply without bookkeeping
		// message ids themselves.
		if r.ID == "" {
			return errResp(fmt.Errorf("reply requires a session identity")), false, nil
		}
		if r.Delivery != nil {
			_ = s.b.SetDelivery(r.ID, r.Delivery.Bus())
		}
		name, ok := s.b.NameOf(r.ID)
		if !ok {
			return errResp(fmt.Errorf("%w: %s", bus.ErrUnknownSession, r.ID)), false, nil
		}
		last, ok, why := s.b.ReplyTarget(r.ID, r.To)
		if !ok {
			return errResp(fmt.Errorf("no recent peer message to reply to%s", replyMissHint(r.To, why))), false, nil
		}
		m, _, _, err := s.b.Send(name, last.From, r.Body, bus.KindReply, last.ID)
		if err != nil {
			return errResp(err), false, nil
		}
		resp.MsgID, resp.Peer = m.ID, last.From
		s.save()
		s.triggerFlush()
	case "poll":
		ack := true
		if r.Ack != nil {
			ack = *r.Ack
		}
		hasMeta := r.HasMeta()
		if hasMeta {
			s.b.SetMeta(r.ID, r.SessionMeta())
		}
		if r.Delivery != nil {
			if _, err := s.applyDelivery(r.ID, r.Delivery); err != nil {
				return errResp(err), false, nil
			}
		}
		// Hooks piggyback the turn state on every poll (the Stop hook says
		// "idle", the prompt/tool hooks say "working"), so presence and
		// activity stay one round-trip. Apply state BEFORE triggering native
		// flush so an Antigravity transition to idle can flush immediately.
		if r.State != "" {
			if _, err := s.b.SetStateWithWaiting(r.ID, r.State, r.Waiting); err != nil {
				return errResp(err), false, nil
			}
			s.clearNativeRetry(r.ID)
		}
		if r.Delivery != nil || strings.EqualFold(strings.TrimSpace(r.State), bus.StateIdle) {
			s.triggerFlush()
		}
		resp.Control = s.b.ControlOf(r.ID)
		pollOpt := bus.PollOptions{
			Ack: ack, Wait: time.Duration(r.WaitMs) * time.Millisecond,
			WakeOnly: r.WakeOnly, WakePolicy: r.WakePolicy, ActiveOnly: r.ActiveOnly, Claim: r.Claim, Driver: r.Driver,
		}
		var commit func(error)
		if deferCommit && ack && r.Claim == "" {
			// Claim before socket write, then accept on success or release on
			// write failure so a disconnected client never loses a message.
			claimOwner := fmt.Sprintf("poll-%d", time.Now().UnixNano())
			pollOpt.Ack = false
			pollOpt.Claim = claimOwner
			if pollOpt.Driver == "" {
				pollOpt.Driver = "hook"
			}
			msgs, name, err := s.b.PollWithContext(ctx, r.ID, pollOpt)
			if err != nil {
				return errResp(err), false, nil
			}
			resp.Messages, resp.Name = msgs, name
			if len(msgs) > 0 {
				id, driver := r.ID, pollOpt.Driver
				commit = func(writeErr error) {
					_ = s.b.CompleteClaim(id, claimOwner, driver, writeErr)
					if writeErr == nil || hasMeta {
						s.save()
					}
				}
			} else if hasMeta {
				s.save()
			}
			return resp, false, commit
		}
		msgs, name, err := s.b.PollWithContext(ctx, r.ID, pollOpt)
		if err != nil {
			return errResp(err), false, nil
		}
		resp.Messages, resp.Name = msgs, name
		if hasMeta || ((ack || r.Claim != "") && len(msgs) > 0) {
			s.save()
		}
	case "complete":
		var deliveryErr error
		if r.Error != "" {
			deliveryErr = fmt.Errorf("%s", r.Error)
		}
		if err := s.b.CompleteClaim(r.ID, r.Claim, r.Driver, deliveryErr); err != nil {
			return errResp(err), false, nil
		}
		s.save()
	case "receipt":
		resp.Receipts = s.b.Receipts(r.MsgID)
	case "state":
		// Explicit state report for harnesses that do not run `agentbus hook`
		// (MCP-only clients, integration scripts).
		if r.ID != "" && r.Delivery != nil {
			_, _ = s.applyDelivery(r.ID, r.Delivery)
		}
		sess, err := s.b.SetStateWithWaiting(r.ID, r.State, r.Waiting)
		if err != nil {
			return errResp(err), false, nil
		}
		s.clearNativeRetry(r.ID)
		resp.Name = sess.Name
		resp.Control = sess.Control
		s.save()
		if r.Delivery != nil || sess.State == bus.StateIdle {
			s.triggerFlush()
		}
	case "control":
		return s.handleControl(ctx, r), false, nil
	case "hosts":
		resp.Hosts = s.discoverHosts(ctx)
	case "spawn":
		return s.handleSpawn(ctx, r), false, nil
	case "prune":
		resp.Pruned = s.b.Prune(r.MaxIdleSec)
		s.pruneRetryAt()
		if resp.Pruned > 0 {
			s.save()
		}
	case "touch":
		if r.ID == "" {
			return errResp(fmt.Errorf("%w: touch requires a session identity", bus.ErrBadInput)), false, nil
		}
		if _, ok := s.b.NameOf(r.ID); !ok {
			return errResp(fmt.Errorf("%w: %s", bus.ErrUnknownSession, r.ID)), false, nil
		}
		resp.Overlaps = s.b.TouchFile(r.ID, r.Repo, r.Path)
	case "mine":
		mine, name, err := s.b.Mine(r.ID)
		if err != nil {
			return errResp(err), false, nil
		}
		resp.Mine, resp.Name = mine, name
	case "who":
		resp.Sessions = s.b.Who()
	case "leave":
		if !s.b.Leave(r.ID) {
			return errResp(fmt.Errorf("%w: %s", bus.ErrUnknownSession, r.ID)), false, nil
		}
		s.clearNativeRetry(r.ID)
		s.save()
	case "log":
		resp.Recent = s.b.Log(r.N)
	case "status":
		resp.Version, resp.Home, resp.WebAddr, resp.WebUIDisabled = Version, s.home, s.webAddr, s.webUIDisabled
		resp.Uptime = int64(time.Since(s.started) / time.Second)
		resp.Sessions = s.b.Who()
	case "shutdown":
		return proto.Response{Ok: true, Version: Version}, true, nil
	default:
		return errResp(fmt.Errorf("unknown op %q", r.Op)), false, nil
	}
	return resp, false, nil
}

func (s *Server) triggerFlush() {
	s.flushStateMu.Lock()
	if s.flushRunning {
		s.flushPending = true
		s.flushStateMu.Unlock()
		return
	}
	s.flushRunning = true
	s.flushStateMu.Unlock()
	go s.runFlushLoop()
}

func (s *Server) runFlushLoop() {
	for {
		s.flushNativeOnce()
		s.flushStateMu.Lock()
		if !s.flushPending {
			s.flushRunning = false
			s.flushStateMu.Unlock()
			return
		}
		s.flushPending = false
		s.flushStateMu.Unlock()
	}
}

// flushNative runs one serialized native-delivery pass synchronously (waiting
// for any in-flight flush pass to finish so callers/tests observe settled state).
func (s *Server) flushNative() {
	s.flushNativeOnce()
}

func (s *Server) flushNativeOnce() {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	pending := s.b.PendingNative()
	if len(pending) == 0 {
		return
	}
	for _, sess := range pending {
		if sess.Control != nil {
			continue // never wake or push into a held/stopping session
		}
		if !delivery.ShouldPush(sess) || s.nativeRetryBlocked(sess.ID) {
			continue
		}
		owner := fmt.Sprintf("native-%d", time.Now().UnixNano())
		msgs, _, err := s.b.PollWithOptions(sess.ID, bus.PollOptions{
			Claim: owner, Driver: sess.Delivery.Driver, WakeOnly: !sess.Working, WakePolicy: sess.Delivery.Wake,
		})
		if err != nil || len(msgs) == 0 {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		pushErr := delivery.Push(ctx, sess, msgs)
		cancel()
		if completeErr := s.b.CompleteClaim(sess.ID, owner, sess.Delivery.Driver, pushErr); completeErr != nil {
			continue
		}
		s.setNativeRetry(sess.ID, pushErr)
		s.save()
	}
}

func (s *Server) nativeRetryBlocked(id string) bool {
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	return s.retryAt[id].next.After(time.Now())
}

func (s *Server) setNativeRetry(id string, err error) {
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	if s.retryAt == nil {
		s.retryAt = map[string]nativeRetry{}
	}
	if err == nil {
		delete(s.retryAt, id)
		return
	}
	cur := s.retryAt[id]
	cur.fails++
	shift := cur.fails - 1
	if shift > 5 {
		shift = 5
	}
	backoff := time.Duration(2<<shift) * time.Second
	if backoff > 60*time.Second {
		backoff = 60 * time.Second
	}
	cur.next = time.Now().Add(backoff)
	s.retryAt[id] = cur
}

func (s *Server) clearNativeRetry(id string) {
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	delete(s.retryAt, id)
}

func (s *Server) pruneRetryAt() {
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	for id := range s.retryAt {
		if _, ok := s.b.NameOf(id); !ok {
			delete(s.retryAt, id)
		}
	}
}

func others(all []bus.Session, exclude string) []bus.Session {
	out := make([]bus.Session, 0, len(all))
	for _, s := range all {
		if s.Name != exclude {
			out = append(out, s)
		}
	}
	return out
}

// save schedules a debounced snapshot (coalesces bursts of messages).
func (s *Server) save() {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if s.saving {
		return
	}
	s.saving = true
	time.AfterFunc(300*time.Millisecond, func() {
		s.saveMu.Lock()
		s.saving = false
		s.saveMu.Unlock()
		s.saveNow()
	})
}

// saveNow writes state.json atomically (serialized + unique tmp + rename).
func (s *Server) saveNow() {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	st := s.b.Snapshot()
	data, err := json.Marshal(st)
	if err != nil {
		return
	}
	tmp := fmt.Sprintf("%s.%d.tmp", s.statePath, time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, s.statePath); err != nil {
		_ = os.Remove(tmp)
	}
}

func (s *Server) loadState() {
	data, err := os.ReadFile(s.statePath)
	if err != nil {
		return
	}
	var st bus.State
	if json.Unmarshal(data, &st) == nil {
		s.b.Restore(&st)
	}
}

const maxPeriodicBackfillSessions = 64

func backfillDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AGENTBUS_NO_BACKFILL"))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

// daemonMetaEnv exposes only host-wide app data overrides to sessionmeta while
// stripping any per-session ANTIGRAVITY_* conversation env vars inherited by
// the daemon process so one session's env can never leak onto other sessions.
func daemonMetaEnv(key string) string {
	switch key {
	case "ANTIGRAVITY_APP_DATA_DIR":
		return os.Getenv(key)
	default:
		return ""
	}
}

func supportsDiskMeta(agent string) bool {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "antigravity", "agy", "claude-code", "claude", "kimi", "kimi-code", "kimi_code_cli":
		return true
	default:
		return false
	}
}

func isAntigravityAgent(agent string) bool {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "antigravity", "agy":
		return true
	default:
		return false
	}
}

func hasBackfillSID(id string) bool {
	if !strings.HasPrefix(id, "sid:") {
		return false
	}
	return strings.TrimSpace(strings.TrimPrefix(id, "sid:")) != ""
}

func convertSessionMetaDelegates(in []sessionmeta.Delegate) []bus.Delegate {
	if len(in) == 0 {
		return nil
	}
	out := make([]bus.Delegate, 0, len(in))
	for _, d := range in {
		name := strings.TrimSpace(d.Name)
		if name == "" {
			continue
		}
		out = append(out, bus.Delegate{
			Name:     name,
			NativeID: strings.TrimSpace(d.NativeID),
			Role:     strings.TrimSpace(d.Role),
			State:    strings.TrimSpace(d.State),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func delegatesEqual(a, b []bus.Delegate) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sessionMetaChanges(sess bus.Session, meta bus.SessionMeta) bool {
	if v := strings.TrimSpace(meta.Title); v != "" && bus.Trunc(v, bus.MaxTitle) != sess.Title {
		return true
	}
	if v := strings.TrimSpace(meta.NativeName); v != "" && bus.Trunc(v, 256) != sess.NativeName {
		return true
	}
	if v := strings.TrimSpace(meta.ParentID); v != "" && v != sess.ParentID {
		return true
	}
	if v := strings.TrimSpace(meta.RootID); v != "" && v != sess.RootID {
		return true
	}
	if v := strings.TrimSpace(meta.Group); v != "" && bus.Trunc(v, 256) != sess.Group {
		return true
	}
	if meta.Depth > 0 && meta.Depth != sess.Depth {
		return true
	}
	if meta.HasDelegates || len(meta.Delegates) > 0 {
		if !delegatesEqual(sess.Delegates, meta.Delegates) {
			return true
		}
	}
	return false
}

// backfillMeta discovers native metadata from local disk (DisableHTTP: true)
// without ever mutating session names. When periodic is false (startup), it
// backfills missing metadata across all restored sessions and refreshes
// Antigravity root delegate rosters. When periodic is true (20s ticker), it
// refreshes Antigravity root delegates and missing titles for bounded root
// sessions.
func (s *Server) backfillMeta(stopCh <-chan struct{}, periodic bool) int {
	resolve := s.metaResolver
	if resolve == nil {
		resolve = sessionmeta.Resolve
	}
	sessions := s.b.Who()
	if len(sessions) == 0 {
		return 0
	}
	if periodic {
		// Prioritize working sessions and most recently active roots.
		sort.Slice(sessions, func(i, j int) bool {
			if sessions[i].Working != sessions[j].Working {
				return sessions[i].Working
			}
			if sessions[i].LastSeen != sessions[j].LastSeen {
				return sessions[i].LastSeen > sessions[j].LastSeen
			}
			return sessions[i].Name < sessions[j].Name
		})
	}

	updated := 0
	scanned := 0
	for _, sess := range sessions {
		if stopCh != nil {
			select {
			case <-stopCh:
				return updated
			default:
			}
		}
		if !hasBackfillSID(sess.ID) || !supportsDiskMeta(sess.Agent) {
			continue
		}
		isRoot := sess.Depth == 0 && sess.ParentID == ""
		isAgy := isAntigravityAgent(sess.Agent)
		if periodic {
			if !isRoot {
				continue
			}
			if !isAgy && sess.Title != "" {
				continue
			}
			if scanned >= maxPeriodicBackfillSessions {
				break
			}
		}
		scanned++

		info := resolve(sessionmeta.Input{
			Agent:       sess.Agent,
			SessionID:   sess.ID,
			Cwd:         sess.Cwd,
			Env:         daemonMetaEnv,
			DisableHTTP: true,
		})

		var meta bus.SessionMeta
		if sess.Title == "" && info.Title != "" {
			meta.Title = info.Title
		}
		if !periodic {
			if sess.NativeName == "" && info.NativeName != "" {
				meta.NativeName = info.NativeName
			}
			if sess.ParentID == "" && info.ParentID != "" {
				meta.ParentID = info.ParentID
			}
			if sess.RootID == "" && info.RootID != "" {
				meta.RootID = info.RootID
			}
			if sess.Group == "" && info.Group != "" {
				meta.Group = info.Group
			}
			if sess.Depth == 0 && info.Depth > 0 {
				meta.Depth = info.Depth
			}
		} else if sess.Group == "" && info.Group != "" {
			meta.Group = info.Group
		}

		// Refresh Antigravity swarm coordinator delegate roster & swarm title.
		if isAgy && isRoot && info.Depth == 0 && info.ParentID == "" && info.HasDelegates {
			meta.Delegates = convertSessionMetaDelegates(info.Delegates)
			meta.HasDelegates = true
			if info.Group != "" {
				meta.Group = info.Group
			}
		}

		if sessionMetaChanges(sess, meta) {
			s.b.SetMeta(sess.ID, meta)
			updated++
		}
	}
	return updated
}

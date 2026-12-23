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

type Server struct {
	home          string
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
	retryAt       map[string]time.Time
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
	s := &Server{home: home, started: time.Now(), statePath: filepath.Join(home, "state.json"), retryAt: map[string]time.Time{}}
	busOpts := bus.DefaultOptions()
	busOpts.IdleTTLSeconds = cfg.Bus.IdleTTLSeconds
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
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-t.C:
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
		resp, shutdown, commit := s.dispatchCtx(reqCtx, &req, true)
		writeErr := s.write(conn, resp)
		if commit != nil {
			commit(writeErr)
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

func errResp(err error) proto.Response {
	return proto.Response{Error: err.Error()}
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
		sess, renamed, err := s.b.Register(r.ID, r.Want, r.Agent, r.Cwd, r.Branch, r.Pid, r.PidStart)
		if err != nil {
			return errResp(err), false, nil
		}
		s.b.SetRepo(r.ID, r.Repo)
		if r.Delivery != nil {
			if err := s.b.SetDelivery(r.ID, r.Delivery.Bus()); err != nil {
				return errResp(err), false, nil
			}
		}
		// A hook may report the turn state with the same round-trip; a
		// SessionStart registers the session as idle until its first prompt.
		if r.State != "" {
			if _, err := s.b.SetState(r.ID, r.State); err != nil {
				return errResp(err), false, nil
			}
		}
		resp.Name, resp.RenamedFrom, resp.Agent = sess.Name, renamed, sess.Agent
		resp.Sessions = others(s.b.Who(), sess.Name)
		s.save()
		s.triggerFlush()
	case "announce":
		sess, err := s.b.Announce(r.ID, r.Status)
		if err != nil {
			return errResp(err), false, nil
		}
		resp.Name = sess.Name
		s.save()
	case "send":
		from := r.From
		if r.ID != "" {
			name, ok := s.b.NameOf(r.ID)
			if !ok {
				return errResp(fmt.Errorf("%w: %s", bus.ErrUnknownSession, r.ID)), false, nil
			}
			from = name
		} else if from == "" {
			from = "user"
		}
		m, n, skipped, dup, err := s.b.SendScoped(from, r.To, r.Body, r.Kind, r.ReplyTo, r.Repo, r.Global)
		if err != nil {
			return errResp(err), false, nil
		}
		resp.MsgID, resp.Recipients, resp.Skipped, resp.Dup = m.ID, n, skipped, dup
		s.save()
		s.triggerFlush()
	case "ask":
		// request + wait-for-reply: send kind=request, then long-wait for the
		// first message the peer sends back to us (taken from the inbox so it
		// is not double-delivered by hooks).
		if r.ID == "" {
			return errResp(fmt.Errorf("ask requires a session identity")), false, nil
		}
		name, ok := s.b.NameOf(r.ID)
		if !ok {
			return errResp(fmt.Errorf("%w: %s", bus.ErrUnknownSession, r.ID)), false, nil
		}
		m, _, _, err := s.b.Send(name, r.To, r.Body, bus.KindRequest, "")
		if err != nil {
			return errResp(err), false, nil
		}
		resp.MsgID = m.ID
		s.save()
		s.triggerFlush()
		if r.WaitMs > 0 {
			reply, got, _ := s.b.TakeReplyWithContext(ctx, r.ID, m.To, m.ID, time.Duration(r.WaitMs)*time.Millisecond)
			if got {
				resp.Messages = []bus.Msg{reply}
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
		name, ok := s.b.NameOf(r.ID)
		if !ok {
			return errResp(fmt.Errorf("%w: %s", bus.ErrUnknownSession, r.ID)), false, nil
		}
		last, ok := s.b.LastPeer(r.ID, r.To)
		if !ok {
			return errResp(fmt.Errorf("no recent peer message to reply to (use: agentbus send <name> \"...\")")), false, nil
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
		if r.Delivery != nil {
			if err := s.b.SetDelivery(r.ID, r.Delivery.Bus()); err != nil {
				return errResp(err), false, nil
			}
			s.triggerFlush()
		}
		// Hooks piggyback the turn state on every poll (the Stop hook says
		// "idle", the prompt/tool hooks say "working"), so presence and
		// activity stay one round-trip.
		if r.State != "" {
			if _, err := s.b.SetState(r.ID, r.State); err != nil {
				return errResp(err), false, nil
			}
		}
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
					if writeErr == nil {
						s.save()
					}
				}
			}
			return resp, false, commit
		}
		msgs, name, err := s.b.PollWithContext(ctx, r.ID, pollOpt)
		if err != nil {
			return errResp(err), false, nil
		}
		resp.Messages, resp.Name = msgs, name
		if (ack || r.Claim != "") && len(msgs) > 0 {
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
		sess, err := s.b.SetState(r.ID, r.State)
		if err != nil {
			return errResp(err), false, nil
		}
		resp.Name = sess.Name
		s.save()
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
		if !delivery.CanPush(sess) || s.nativeRetryBlocked(sess.ID) {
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
	return s.retryAt[id].After(time.Now())
}

func (s *Server) setNativeRetry(id string, err error) {
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	if s.retryAt == nil {
		s.retryAt = map[string]time.Time{}
	}
	if err == nil {
		delete(s.retryAt, id)
		return
	}
	s.retryAt[id] = time.Now().Add(2 * time.Second)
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

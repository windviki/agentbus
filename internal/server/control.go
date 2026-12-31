package server

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/windviki/agentbus/internal/bus"
	"github.com/windviki/agentbus/internal/config"
	"github.com/windviki/agentbus/internal/delivery"
	"github.com/windviki/agentbus/internal/pathutil"
	"github.com/windviki/agentbus/internal/proto"
)

func (s *Server) controlConfig() config.ControlConfig {
	if s.home == "" && s.configPath == "" {
		return config.DefaultConfig("").Control
	}
	cfg, err := config.LoadPath(s.home, s.configPath)
	if err != nil {
		return config.DefaultConfig(s.home).Control
	}
	return cfg.Control
}

func (s *Server) authorizeControl(callerID string) error {
	if strings.TrimSpace(callerID) == "" {
		return nil // human caller (Web Hub or non-agent shell)
	}
	if s.controlConfig().AllowPeer {
		return nil
	}
	return fmt.Errorf("control actions require human authority by default (use the Web Dashboard or a non-agent shell, or opt in via `agentbus config control.allow_peer true`)")
}

func (s *Server) authorizeSpawn(callerID string) error {
	if strings.TrimSpace(callerID) == "" {
		return nil // human caller
	}
	cfg := s.controlConfig()
	if !cfg.AllowPeer {
		return fmt.Errorf("spawning sessions requires human authority by default (use the Web Dashboard or a non-agent shell, or opt in via `agentbus config control.allow_peer true`)")
	}
	if sess, ok := s.b.SessionByID(callerID); ok && sess != nil {
		if sess.Depth >= cfg.MaxSpawnDepth {
			return fmt.Errorf("peer spawn depth limit reached (session depth=%d >= control.max_spawn_depth=%d)", sess.Depth, cfg.MaxSpawnDepth)
		}
	}
	return nil
}

func (s *Server) resolveControlActor(callerID, explicitFrom string) string {
	if strings.TrimSpace(callerID) != "" {
		if name, ok := s.b.NameOf(callerID); ok && name != "" {
			return name
		}
	}
	if f := bus.NormName(explicitFrom); f != "" {
		return f
	}
	return "user"
}

func (s *Server) handleControl(ctx context.Context, r *proto.Request) proto.Response {
	if err := s.authorizeControl(r.ID); err != nil {
		return errResp(err)
	}
	if strings.TrimSpace(r.To) == "" {
		return errResp(fmt.Errorf("%w: target session is required", bus.ErrBadInput))
	}
	actor := s.resolveControlActor(r.ID, r.From)
	action := strings.ToLower(strings.TrimSpace(r.Action))
	switch action {
	case "resume", "unhold", "clear":
		sess, prev, err := s.b.ClearControl(r.To)
		if err != nil {
			return errResp(err)
		}
		resp := proto.Response{
			Ok:            true,
			Name:          sess.Name,
			EffectiveMode: "resumed",
		}
		if prev == nil {
			resp.EffectiveMode = "already_clear"
		}
		if body := strings.TrimSpace(r.Body); body != "" {
			m, _, _, sendErr := s.b.Send(actor, sess.Name, body, bus.KindRequest, "")
			if sendErr != nil {
				return errResp(sendErr)
			}
			resp.MsgID = m.ID
		}
		s.save()
		s.triggerFlush()
		return resp

	case "stop", "halt", "interrupt", "hold", "pause":
		canon, _ := bus.NormalizeControlAction(action)
		sess, err := s.b.SetControl(r.To, canon, r.Reason, actor)
		if err != nil {
			return errResp(err)
		}
		resp := proto.Response{
			Ok:      true,
			Name:    sess.Name,
			Control: sess.Control,
		}
		wantCancel := (canon == bus.ControlStop || r.Cancel) && delivery.CanCancel(*sess) && sess.Working
		if wantCancel {
			cancelCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			cancelErr := delivery.Cancel(cancelCtx, *sess)
			cancel()
			if cancelErr == nil {
				if canon == bus.ControlStop {
					s.b.ClearControlByID(sess.ID, bus.ControlStop)
					resp.Control = nil
					resp.EffectiveMode = "native_cancel"
				} else {
					resp.EffectiveMode = "native_cancel+hold"
				}
			} else {
				resp.CancelError = bus.Trunc(cancelErr.Error(), 240)
				resp.EffectiveMode = "hook_boundary"
			}
		} else if !sess.Working {
			resp.EffectiveMode = "armed_idle"
		} else {
			resp.EffectiveMode = "hook_boundary"
		}
		s.save()
		return resp

	default:
		return errResp(fmt.Errorf("%w: action must be stop|halt|hold|pause|resume", bus.ErrBadInput))
	}
}

func normalizeSpawnAgent(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "antigravity", "agy":
		return "antigravity"
	case "kimi", "kimi-code", "kimi_code_cli":
		return "kimi"
	case "dsh":
		return "dsh"
	case "claude", "claude-code":
		return "claude-code"
	case "codex":
		return "codex"
	case "zcode":
		return "zcode"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func (s *Server) selectAntigravityHost(r *proto.Request) (addr, token, projectID string, ok bool) {
	if r != nil && r.Delivery != nil && r.Delivery.Driver == "antigravity" &&
		strings.TrimSpace(r.Delivery.Address) != "" && strings.TrimSpace(r.Delivery.Token) != "" {
		pid := strings.TrimSpace(r.ProjectID)
		if pid == "" {
			pid = strings.TrimSpace(r.Delivery.ProjectID)
		}
		return strings.TrimSpace(r.Delivery.Address), strings.TrimSpace(r.Delivery.Token), pid, true
	}

	sessions := s.b.LiveSessionsWithDelivery()
	wantPID := ""
	wantCwd := ""
	wantRepo := ""
	if r != nil {
		wantPID = strings.TrimSpace(r.ProjectID)
		wantCwd = strings.TrimSpace(r.Cwd)
		wantRepo = strings.TrimSpace(r.Repo)
	}
	var fallback *bus.Session
	for i := range sessions {
		sess := &sessions[i]
		if sess.Delivery == nil || sess.Delivery.Driver != "antigravity" {
			continue
		}
		if strings.TrimSpace(sess.Delivery.Address) == "" || strings.TrimSpace(sess.Delivery.Token) == "" {
			continue
		}
		if fallback == nil {
			fallback = sess
		}
		if wantPID != "" && strings.EqualFold(strings.TrimSpace(sess.Delivery.ProjectID), wantPID) {
			return strings.TrimSpace(sess.Delivery.Address), strings.TrimSpace(sess.Delivery.Token), wantPID, true
		}
		if wantCwd != "" && pathutil.Equal(sess.Cwd, wantCwd) {
			pid := wantPID
			if pid == "" {
				pid = strings.TrimSpace(sess.Delivery.ProjectID)
			}
			return strings.TrimSpace(sess.Delivery.Address), strings.TrimSpace(sess.Delivery.Token), pid, true
		}
		if wantRepo != "" && pathutil.Equal(sess.Repo, wantRepo) {
			pid := wantPID
			if pid == "" {
				pid = strings.TrimSpace(sess.Delivery.ProjectID)
			}
			return strings.TrimSpace(sess.Delivery.Address), strings.TrimSpace(sess.Delivery.Token), pid, true
		}
	}
	if fallback != nil {
		pid := wantPID
		if pid == "" {
			pid = strings.TrimSpace(fallback.Delivery.ProjectID)
		}
		return strings.TrimSpace(fallback.Delivery.Address), strings.TrimSpace(fallback.Delivery.Token), pid, true
	}
	return "", "", "", false
}

func (s *Server) selectKimiHost(r *proto.Request) (explicitURL, explicitToken string) {
	if r != nil && r.Delivery != nil && r.Delivery.Driver == "kimi" {
		if strings.TrimSpace(r.Delivery.Address) != "" || strings.TrimSpace(r.Delivery.Token) != "" {
			return strings.TrimSpace(r.Delivery.Address), strings.TrimSpace(r.Delivery.Token)
		}
	}
	for _, sess := range s.b.LiveSessionsWithDelivery() {
		if sess.Delivery != nil && sess.Delivery.Driver == "kimi" &&
			(strings.TrimSpace(sess.Delivery.Address) != "" || strings.TrimSpace(sess.Delivery.Token) != "") {
			return strings.TrimSpace(sess.Delivery.Address), strings.TrimSpace(sess.Delivery.Token)
		}
	}
	return "", ""
}

func (s *Server) handleSpawn(ctx context.Context, r *proto.Request) proto.Response {
	if err := s.authorizeSpawn(r.ID); err != nil {
		return errResp(err)
	}
	agent := normalizeSpawnAgent(r.Agent)
	if agent == "" {
		return errResp(fmt.Errorf("%w: target agent is required (e.g. antigravity or kimi)", bus.ErrBadInput))
	}
	spawnCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	req := delivery.SpawnRequest{
		Agent:     agent,
		Cwd:       strings.TrimSpace(r.Cwd),
		ProjectID: strings.TrimSpace(r.ProjectID),
		Model:     strings.TrimSpace(r.Model),
		Title:     strings.TrimSpace(r.Title),
		Tags:      r.Tags,
		Prompt:    strings.TrimSpace(r.Prompt),
	}

	var (
		out *delivery.SpawnOutput
		err error
	)
	switch agent {
	case "antigravity":
		addr, token, pid, ok := s.selectAntigravityHost(r)
		if !ok {
			return errResp(fmt.Errorf("no live Antigravity host available (start or interact with an Antigravity session so agentbus receives its loopback LS address and CSRF token)"))
		}
		if req.ProjectID == "" {
			req.ProjectID = pid
		}
		out, err = delivery.SpawnAntigravity(spawnCtx, addr, token, req)
	case "kimi":
		explicitURL, explicitToken := s.selectKimiHost(r)
		out, err = delivery.SpawnKimi(spawnCtx, explicitToken, explicitURL, req)
	default:
		hosts := s.discoverHosts(spawnCtx)
		var ready []string
		for _, h := range hosts {
			if h.Available && h.CanSpawn {
				ready = append(ready, h.Agent)
			}
		}
		hint := "none currently live"
		if len(ready) > 0 {
			hint = "live spawnable hosts: " + strings.Join(ready, ", ")
		}
		return errResp(fmt.Errorf("host-native spawn is not supported for %q (single-session CLI or no public host spawn API); %s", agent, hint))
	}
	if err != nil {
		return errResp(err)
	}
	return proto.Response{
		Ok: true,
		Spawned: &proto.SpawnResult{
			Agent:     out.Agent,
			Driver:    out.Driver,
			NativeID:  out.NativeID,
			Title:     out.Title,
			ProjectID: out.ProjectID,
			Cwd:       out.Cwd,
			RunState:  out.RunState,
		},
	}
}

func (s *Server) discoverHosts(ctx context.Context) []proto.HostCapability {
	sessions := s.b.LiveSessionsWithDelivery()

	agyAvailable := false
	agyProjects := []string{}
	agyProjectSeen := map[string]bool{}
	agyWorkspaces := []string{}
	agyWsSeen := map[string]bool{}

	kimiLiveSess := false
	kimiWorkspaces := []string{}
	kimiWsSeen := map[string]bool{}

	dshLive := false
	claudeLive := false
	codexLive := false
	zcodeLive := false

	for _, sess := range sessions {
		a := strings.ToLower(strings.TrimSpace(sess.Agent))
		switch {
		case isAntigravityAgent(a):
			if sess.Delivery != nil && sess.Delivery.Driver == "antigravity" &&
				strings.TrimSpace(sess.Delivery.Address) != "" && strings.TrimSpace(sess.Delivery.Token) != "" {
				agyAvailable = true
				if pid := strings.TrimSpace(sess.Delivery.ProjectID); pid != "" && !agyProjectSeen[pid] {
					agyProjectSeen[pid] = true
					agyProjects = append(agyProjects, pid)
				}
			}
			if w := strings.TrimSpace(sess.Cwd); w != "" && !agyWsSeen[w] {
				agyWsSeen[w] = true
				agyWorkspaces = append(agyWorkspaces, w)
			}
		case a == "kimi" || a == "kimi-code" || a == "kimi_code_cli":
			kimiLiveSess = true
			if w := strings.TrimSpace(sess.Cwd); w != "" && !kimiWsSeen[w] {
				kimiWsSeen[w] = true
				kimiWorkspaces = append(kimiWorkspaces, w)
			}
		case a == "dsh":
			dshLive = true
		case a == "claude-code" || a == "claude":
			claudeLive = true
		case a == "codex":
			codexLive = true
		case a == "zcode":
			zcodeLive = true
		}
	}

	probeCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	kimiAvailable := delivery.KimiServerAvailable(probeCtx)
	cancel()

	agyDetail := "waiting for an Antigravity session hook/CLI to report LS credentials"
	if agyAvailable {
		agyDetail = "live Language Server (ConversationService + agentapi)"
	}
	kimiDetail := "start `kimi web` or Kimi Desktop to enable host-native spawn and cancel"
	if kimiAvailable {
		kimiDetail = "live local Kimi Server API (/sessions, :cancel, /steer, /prompts)"
	} else if kimiLiveSess {
		kimiDetail = "Kimi sessions online, but no reachable local Kimi Server API"
	}

	return []proto.HostCapability{
		{
			Agent:       "antigravity",
			Driver:      "antigravity",
			Available:   agyAvailable,
			CanSpawn:    true,
			CanCancel:   false,
			CanWake:     true,
			CanSoftStop: true,
			Detail:      agyDetail,
			Projects:    agyProjects,
			Workspaces:  agyWorkspaces,
		},
		{
			Agent:       "kimi",
			Driver:      "kimi",
			Available:   kimiAvailable,
			CanSpawn:    true,
			CanCancel:   true,
			CanWake:     true,
			CanSoftStop: true,
			Detail:      kimiDetail,
			Workspaces:  kimiWorkspaces,
		},
		{
			Agent:       "dsh",
			Driver:      "dsh",
			Available:   dshLive,
			CanSpawn:    false,
			CanCancel:   false,
			CanWake:     true,
			CanSoftStop: true,
			Detail:      "Cordis plugin watcher (native push & wake; spawn planned)",
		},
		{
			Agent:       "claude-code",
			Driver:      "claude",
			Available:   claudeLive,
			CanSpawn:    false,
			CanCancel:   false,
			CanWake:     true,
			CanSoftStop: true,
			Detail:      "per-session inbox socket + PreToolUse soft-stop (no host spawn API)",
		},
		{
			Agent:       "codex",
			Driver:      "codex",
			Available:   codexLive,
			CanSpawn:    false,
			CanCancel:   false,
			CanWake:     false,
			CanSoftStop: true,
			Detail:      "async active-turn hook + PreToolUse soft-stop (no attachable host API)",
		},
		{
			Agent:       "zcode",
			Driver:      "zcode",
			Available:   zcodeLive,
			CanSpawn:    false,
			CanCancel:   false,
			CanWake:     false,
			CanSoftStop: true,
			Detail:      "lifecycle hooks + PreToolUse soft-stop (no host spawn API)",
		},
	}
}

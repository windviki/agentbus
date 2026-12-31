// Package delivery renders incoming mail, pushes batches into harness-native
// inboxes, and exposes host-native cancel/spawn adapters. Acceptance means the
// harness acknowledged its local transport, not that the model has read or
// acted on the message.
package delivery

import (
	"context"
	"fmt"

	"github.com/windviki/agentbus/internal/bus"
)

// SpawnRequest carries parameters for creating a new session on a live host.
type SpawnRequest struct {
	Agent     string
	Cwd       string
	ProjectID string
	Model     string
	Title     string
	Tags      []string
	Prompt    string
}

// SpawnOutput describes the session created on the live host.
type SpawnOutput struct {
	Agent     string
	Driver    string
	NativeID  string
	Title     string
	ProjectID string
	Cwd       string
	RunState  string
}

// CanPush reports whether s has a valid native delivery endpoint configured.
func CanPush(s bus.Session) bool {
	if s.Delivery == nil {
		return false
	}
	switch s.Delivery.Driver {
	case "claude":
		return s.Delivery.Address != "" && s.Delivery.NativeID != "" && s.Delivery.Token != ""
	case "kimi":
		return s.Delivery.NativeID != ""
	case "antigravity":
		return canPushAntigravity(s)
	default:
		return false
	}
}

// ShouldPush reports whether the daemon should proactively push pending mail to
// s in its current activity state. Antigravity uses synchronous PreInvocation
// hooks inside active turns and native push (agentapi send-message) only when
// out of turn (idle or waiting on a timer/background task).
func ShouldPush(s bus.Session) bool {
	if !CanPush(s) {
		return false
	}
	if s.Delivery.Driver == "antigravity" && s.Working {
		return false
	}
	return true
}

func Push(ctx context.Context, s bus.Session, msgs []bus.Msg) error {
	if len(msgs) == 0 || s.Delivery == nil {
		return nil
	}
	switch s.Delivery.Driver {
	case "claude":
		return pushClaude(ctx, s, msgs)
	case "kimi":
		return pushKimi(ctx, s, msgs)
	case "antigravity":
		return pushAntigravity(ctx, s, msgs)
	default:
		return fmt.Errorf("unsupported native delivery driver %q", s.Delivery.Driver)
	}
}

// CanCancel reports whether s supports native mid-turn cancellation.
func CanCancel(s bus.Session) bool {
	if s.Delivery == nil {
		return false
	}
	switch s.Delivery.Driver {
	case "kimi":
		return s.Delivery.NativeID != ""
	default:
		return false
	}
}

// Cancel attempts native mid-turn cancellation on s's host.
func Cancel(ctx context.Context, s bus.Session) error {
	if s.Delivery == nil {
		return fmt.Errorf("no native delivery driver configured")
	}
	switch s.Delivery.Driver {
	case "kimi":
		return CancelKimi(ctx, s)
	default:
		return fmt.Errorf("native cancel unsupported for driver %q", s.Delivery.Driver)
	}
}

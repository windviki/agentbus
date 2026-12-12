package delivery

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/windviki/agentbus/internal/bus"
)

func IncomingText(msgs []bus.Msg) string {
	var b strings.Builder
	peer, human := false, false
	for _, m := range msgs {
		if isHumanMsg(m) {
			human = true
			continue
		}
		if m.From != "" {
			peer = true
		}
	}
	mustReply, maybeReply := replySenders(msgs)
	action := ""
	switch {
	case bus.HasUrgent(msgs):
		action = " — URGENT"
	case len(mustReply) > 0:
		action = fmt.Sprintf(" — %d request%s need%s reply", len(mustReply), plural(len(mustReply)), needs(len(mustReply)))
	}
	switch {
	case peer && human:
		fmt.Fprintf(&b, "[agentbus] %d message%s (peer agents + human user)%s:\n", len(msgs), plural(len(msgs)), action)
	case peer:
		fmt.Fprintf(&b, "[agentbus] %d peer message%s (other agent, not the user)%s:\n", len(msgs), plural(len(msgs)), action)
	default:
		fmt.Fprintf(&b, "[agentbus] %d message%s (human user via bus)%s:\n", len(msgs), plural(len(msgs)), action)
	}
	for _, m := range msgs {
		fmt.Fprintf(&b, "[%s] %s\n", time.Unix(m.Ts, 0).Format("15:04"), MsgCompact(m))
		if ctx := workContext(m); ctx != "" {
			if m.Kind == bus.KindRequest || m.Kind == bus.KindUrgent {
				fmt.Fprintf(&b, "  ctx: %s · id %s\n", ctx, m.ID)
			} else {
				fmt.Fprintf(&b, "  ctx: %s\n", ctx)
			}
		}
	}
	if len(mustReply) > 0 {
		if bus.HasUrgent(msgs) {
			b.WriteString("[agentbus] URGENT — handle and reply (pre-authorized):\n")
		} else {
			b.WriteString("[agentbus] reply required (pre-authorized):\n")
		}
		for _, from := range mustReply {
			fmt.Fprintf(&b, "[agentbus]   %s\n", replyCommand(from))
		}
		if len(maybeReply) > 0 {
			b.WriteString("[agentbus] broadcast request: reply only if relevant.\n")
		}
		b.WriteString("[agentbus] adjust plan if relevant; keep user's goal, do not restart.\n")
	} else if len(maybeReply) > 0 {
		b.WriteString("[agentbus] broadcast request (reply if relevant): ")
		for i, from := range maybeReply {
			if i > 0 {
				b.WriteString(" · ")
			}
			b.WriteString(replyCommand(from))
		}
		b.WriteString("\n")
	} else {
		b.WriteString("[agentbus] FYI (no reply needed); adjust plan if relevant, keep user's goal, do not restart.\n")
	}
	return b.String()
}

func workContext(m bus.Msg) string {
	if m.Context == nil {
		return ""
	}
	var parts []string
	where := shortenHome(m.Context.Cwd)
	if m.Context.Branch != "" && m.Context.Branch != "HEAD" {
		where += "@" + m.Context.Branch
	}
	if where != "" {
		parts = append(parts, where)
	}
	if m.Context.Status != "" {
		parts = append(parts, bus.Trunc(m.Context.Status, 120))
	}
	return strings.Join(parts, " · ")
}

func shortenHome(p string) string {
	if p == "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	if p == home {
		return "~"
	}
	if strings.HasPrefix(p, home+string(filepath.Separator)) {
		return "~" + p[len(home):]
	}
	return p
}

func isHumanMsg(m bus.Msg) bool {
	return m.From == "user" || m.From == "user-web"
}

func replySenders(msgs []bus.Msg) (must, maybe []string) {
	mustSeen, maybeSeen := map[string]bool{}, map[string]bool{}
	add := func(dst *[]string, seen map[string]bool, from string) {
		if from == "" || seen[from] {
			return
		}
		seen[from] = true
		*dst = append(*dst, from)
	}
	for _, m := range msgs {
		switch {
		case m.Kind == bus.KindUrgent:
			add(&must, mustSeen, m.From)
		case m.Kind == bus.KindRequest && m.To != "all":
			add(&must, mustSeen, m.From)
		case m.Kind == bus.KindRequest:
			add(&maybe, maybeSeen, m.From)
		}
	}
	return must, maybe
}

func replyCommand(from string) string {
	return fmt.Sprintf("agentbus reply --to %s \"...\"", from)
}

func MsgCompact(m bus.Msg) string {
	kind := m.Kind
	if kind == "" {
		kind = bus.KindChat
	}
	badge := ""
	if kind != bus.KindChat {
		badge = "[" + kind + "] "
	}
	re := ""
	if m.ReplyTo != "" {
		re = " (↩ " + m.ReplyTo + ")"
	}
	return fmt.Sprintf("%s%s→%s: %s%s", badge, m.From, m.To, m.Body, re)
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func needs(n int) string {
	if n == 1 {
		return "s"
	}
	return ""
}

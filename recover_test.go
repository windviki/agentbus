package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/windviki/agentbus/internal/bus"
	"github.com/windviki/agentbus/internal/proto"
	"github.com/windviki/agentbus/internal/server"
)

func TestAgySessionMatchesOwnConversationID(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "conv-1")
	if !agySession("sid:conv-1") {
		t.Fatal("an identity taken from ANTIGRAVITY_CONVERSATION_ID is an agy session")
	}
	// anything else (another conversation, a pid identity, an explicit
	// --session) is left to fail the way it always did
	for _, key := range []string{"", "sid:conv-2", "pid:12:34", "conv-1"} {
		if agySession(key) {
			t.Fatalf("agySession(%q) = true", key)
		}
	}
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "")
	if agySession("sid:conv-1") {
		t.Fatal("outside Antigravity nothing is recovered")
	}
}

func TestJoinMsgCarriesTheSessionContract(t *testing.T) {
	t.Setenv("AGENTBUS_PRIMER", "1")
	msg := joinMsg(proto.Response{Name: "late-joiner", Agent: "antigravity"}, "/tmp/proj")
	if msg.From != "agentbus" || msg.To != "late-joiner" || msg.Kind != bus.KindNotice {
		t.Fatalf("unexpected message: %+v", msg)
	}
	// the same line a SessionStart hands out, so the session knows its name
	if !strings.Contains(msg.Body, "You are 'late-joiner' [antigravity] in /tmp/proj") {
		t.Fatalf("join summary lost the session line: %q", msg.Body)
	}
}

// fakeBuild writes a stand-in agentbus that only answers `version`.
func fakeBuild(t *testing.T, dir, version string) string {
	t.Helper()
	path := filepath.Join(dir, "agentbus")
	script := "#!/bin/sh\ncase \"$1\" in version) echo " + version + ";; esac\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestShadowCheckReportsOnlyStaleBuilds(t *testing.T) {
	base := t.TempDir()
	staleDir, sameDir, deadDir := filepath.Join(base, "stale"), filepath.Join(base, "same"), filepath.Join(base, "dead")
	for _, d := range []string{staleDir, sameDir, deadDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stale := fakeBuild(t, staleDir, "0.0.1")
	fakeBuild(t, sameDir, server.Version) // another copy of this build: fine
	if err := os.WriteFile(filepath.Join(deadDir, "agentbus"), []byte("not runnable\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", strings.Join([]string{staleDir, sameDir, deadDir, staleDir}, string(os.PathListSeparator)))
	self := filepath.Join(base, "self", "agentbus")

	beside := staleBuilds(self, self)
	if len(beside) != 1 || !strings.Contains(beside[0], "agentbus v0.0.1 at "+stale+" (also on PATH)") {
		t.Fatalf("only the stale build should be reported once: %q", beside)
	}
	ahead := staleBuilds(stale, self)
	if len(ahead) != 1 || !strings.Contains(ahead[0], "(first on PATH here)") {
		t.Fatalf("the build PATH resolves to should be marked as first: %q", ahead)
	}

	var out bytes.Buffer
	shadowCheck(&out, self, self)
	if strings.Count(out.String(), "[warn] PATH: agentbus v0.0.1") != 1 {
		t.Fatalf("doctor output: %q", out.String())
	}
}

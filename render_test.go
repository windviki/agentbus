package main

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/windviki/agentbus/internal/bus"
	"github.com/windviki/agentbus/internal/proto"
)

func TestJoinSummaryListsOnlyWorkingSessions(t *testing.T) {
	now := time.Now().Unix()
	repo := "/home/coder/proj/.git"
	resp := proto.Response{
		Name: "me", Agent: "dsh",
		Sessions: []bus.Session{
			{Name: "busy-one", Agent: "zcode", Cwd: "/home/coder/proj", Repo: repo,
				Working: true, State: bus.StateWorking, StateAt: now, Status: "editing parser"},
			{Name: "finished-one", Agent: "kimi", Cwd: "/home/coder/proj", Repo: repo,
				Working: false, State: bus.StateIdle, StateAt: now - 7200},
		},
	}
	out := joinSummary(resp, "/home/coder/proj", repo)
	if !strings.Contains(out, "busy-one") {
		t.Fatalf("working session missing from the roster:\n%s", out)
	}
	if strings.Contains(out, "finished-one") {
		t.Fatalf("idle session leaked into the roster:\n%s", out)
	}
	if !strings.Contains(out, "1 idle session(s) not listed") {
		t.Fatalf("idle count line missing:\n%s", out)
	}
}

func TestRosterActivityLabel(t *testing.T) {
	now := time.Now().Unix()
	cases := []struct {
		name string
		s    bus.Session
		want string
	}{
		{"working", bus.Session{Name: "a", Working: true, State: bus.StateWorking, StateAt: now - 120}, "working "},
		{"idle", bus.Session{Name: "b", Working: false, State: bus.StateIdle, StateAt: now - 7200}, "idle "},
		{"no-state", bus.Session{Name: "c", LastSeen: now - 60}, "idle "},
	}
	for _, tc := range cases {
		if got := sessionActivity(tc.s); !strings.HasPrefix(got, tc.want) {
			t.Errorf("%s: activity %q, want prefix %q", tc.name, got, tc.want)
		}
	}
}

func TestAgyHookJSON(t *testing.T) {
	inj := agyInjectJSON("hello <peer>")
	if !strings.Contains(inj, `"injectSteps"`) || !strings.Contains(inj, `"systemMessage":{"systemMessage":"hello <peer>"}`) {
		t.Fatalf("unexpected agyInjectJSON: %s", inj)
	}
	cont := agyStopContinueJSON("reply to bob")
	if !strings.Contains(cont, `"decision":"continue"`) || !strings.Contains(cont, `"reason":"reply to bob"`) {
		t.Fatalf("unexpected agyStopContinueJSON: %s", cont)
	}
}

func TestJoinSummaryCollapsesOtherRepos(t *testing.T) {
	t.Setenv("AGENTBUS_PRIMER", "1")
	now := time.Now().Unix()
	resp := proto.Response{
		Name: "me", Agent: "claude-code",
		Sessions: []bus.Session{
			{Name: "same-peer", Agent: "codex", Cwd: "/home/coder/proj", Repo: "/home/coder/proj/.git",
				Working: true, State: bus.StateWorking, StateAt: now, Status: "fixing parser"},
			{Name: "other-peer-1", Agent: "antigravity", Cwd: "/home/coder/unrelated-a", Repo: "/home/coder/unrelated-a/.git",
				Working: true, State: bus.StateWorking, StateAt: now, Status: "secret work"},
			{Name: "other-peer-2", Agent: "kimi", Cwd: "/home/coder/unrelated-b", Repo: "/home/coder/unrelated-b/.git",
				Working: true, State: bus.StateWorking, StateAt: now},
		},
	}
	out := joinSummary(resp, "/home/coder/proj", "/home/coder/proj/.git")
	if !strings.Contains(out, "same-peer") {
		t.Fatalf("same-repo peer missing:\n%s", out)
	}
	if strings.Contains(out, "other-peer-1") || strings.Contains(out, "secret work") {
		t.Fatalf("unrelated-repo peer should be collapsed:\n%s", out)
	}
	if !strings.Contains(out, "2 working in other repos — agentbus who") {
		t.Fatalf("missing collapsed other-repos count:\n%s", out)
	}
}

func TestTruncForUTF8(t *testing.T) {
	shortCJK := "测试中文状态消息一共十七个字符足够"
	if got := truncFor(shortCJK, 48); got != shortCJK {
		t.Fatalf("short multibyte string must not be truncated: got %q", got)
	}
	longCJK := "一二三四五六七八九十"
	got := truncFor(longCJK, 5)
	if !utf8.ValidString(got) {
		t.Fatalf("invalid UTF-8: %q", got)
	}
	if got != "一二三四…" {
		t.Fatalf("got %q, want 一二三四…", got)
	}
	if truncFor("abcdef", 4) != "abc…" {
		t.Fatalf("ascii trunc failed: %q", truncFor("abcdef", 4))
	}
	if truncFor("abc", 1) != "…" || truncFor("abc", 0) != "" {
		t.Fatalf("edge cases failed")
	}
}

func TestCompactRefresherAndOverlapWarning(t *testing.T) {
	ref := compactRefresher("bob", "fixing auth flow", 2, 1)
	if !strings.Contains(ref, "[agentbus] identity: you are 'bob'; scope: fixing auth flow; peers in repo: 2; unread: 1") {
		t.Fatalf("unexpected refresher: %q", ref)
	}
	warn := overlapWarning([]proto.FileOverlap{{Session: "alice", Path: "/repo/internal/auth.go", AgeSec: 40}}, "/repo")
	if !strings.Contains(warn, "[agentbus] overlap: alice edited internal/auth.go 40s ago — coordinate before overwriting") {
		t.Fatalf("unexpected overlap warning: %q", warn)
	}
	if overlapWarning(nil, "/repo") != "" {
		t.Fatalf("empty overlaps must emit empty string")
	}
	primer := primerText()
	if !strings.Contains(primer, "Antigravity") || !strings.Contains(primer, "Codex") {
		t.Fatalf("primerText should list Antigravity and Codex:\n%s", primer)
	}
}

func TestFormatLogTimeUsesSecondsNotRepeatedMinutes(t *testing.T) {
	ts := time.Date(2026, 12, 20, 9, 34, 56, 0, time.Local).Unix()
	if got := formatLogTime(ts); got != "12-20 09:34:56" {
		t.Fatalf("formatLogTime = %q, want 12-20 09:34:56", got)
	}
}

func TestRenderRosterHierarchyShortSIDAndDelegates(t *testing.T) {
	now := time.Now().Unix()
	sessions := []bus.Session{
		{
			ID: "sid:bb8e1f2c-e1d8-4f3e-926c-45bc7fe7bd6a", Name: "kindle-marten", Agent: "antigravity",
			Cwd: "/home/coder/vBookmarks", Branch: "main", Working: true, State: bus.StateWorking, StateAt: now,
			Title: "Aurora Theme And Read Later Feedback", Status: "coordinating swarm",
			Delegates: []bus.Delegate{
				{Name: "aurora-auditor", NativeID: "cd3da4e3-9999-4444-8888-111122223333", Role: "worker", State: "RUNNING"},
				{Name: "live-worker", NativeID: "11223344-aaaa-bbbb-cccc-ddddeeeeffff", Role: "worker", State: "RUNNING"},
			},
		},
		{
			ID: "sid:11223344-aaaa-bbbb-cccc-ddddeeeeffff", Name: "live-worker", NativeName: "live-worker",
			ParentID: "sid:bb8e1f2c-e1d8-4f3e-926c-45bc7fe7bd6a", Depth: 1,
			Agent: "antigravity", Cwd: "/home/coder/vBookmarks", Working: true, State: bus.StateWorking, StateAt: now,
		},
		{
			ID: "sid:00332b7d-5a8d-4131-8ef2-d828c3a99f2b", Name: "judge-ch092", NativeName: "G2 Blind Judge ch092-A",
			ParentID: "sid:offline-parent-9999", Depth: 1,
			Agent: "antigravity", Cwd: "/home/coder/writing", Working: false, State: bus.StateIdle, StateAt: now - 300,
		},
	}

	// Default (ShowDelegates=false, no query): shows short SID, title, nests live-worker under kindle-marten,
	// renders orphan judge-ch092 at top level with NativeName, hides unregistered delegate aurora-auditor.
	var defOut strings.Builder
	renderRoster(&defOut, sessions, rosterOptions{})
	gotDef := defOut.String()
	for _, want := range []string{"kindle-marten", "bb8e1f2c", "Aurora Theme", "  ↳ live-worker", "11223344", "judge-ch092", "G2 Blind Judge ch092-A"} {
		if !strings.Contains(gotDef, want) {
			t.Errorf("default renderRoster missing %q:\n%s", want, gotDef)
		}
	}
	if strings.Contains(gotDef, "@aurora-auditor") {
		t.Errorf("default renderRoster should not show unregistered delegates:\n%s", gotDef)
	}
	if strings.Index(gotDef, "kindle-marten") > strings.Index(gotDef, "  ↳ live-worker") {
		t.Errorf("live child should appear after its parent:\n%s", gotDef)
	}

	// ShowDelegates=true (--all / -v): shows unregistered @aurora-auditor and skips already-live live-worker delegate duplicate.
	var allOut strings.Builder
	renderRoster(&allOut, sessions, rosterOptions{ShowDelegates: true})
	gotAll := allOut.String()
	if !strings.Contains(gotAll, "  ↳ @aurora-auditor") || !strings.Contains(gotAll, "[swarm · via kindle-marten] (cd3da4e3)") {
		t.Errorf("all renderRoster missing delegate row:\n%s", gotAll)
	}
	if strings.Contains(gotAll, "@live-worker") {
		t.Errorf("independently registered live-worker must not duplicate as @delegate:\n%s", gotAll)
	}

	// Search query matching delegate NativeID reveals ONLY matching unregistered delegate.
	coordWithTwo := sessions[0]
	coordWithTwo.Delegates = append(coordWithTwo.Delegates, bus.Delegate{
		Name: "other-worker", NativeID: "99887766-1111-2222-3333-444455556666", Role: "worker", State: "WAITING",
	})
	var qOut strings.Builder
	renderRoster(&qOut, []bus.Session{coordWithTwo}, rosterOptions{Query: bus.SearchQuery{SID: "cd3da4e3"}})
	gotQ := qOut.String()
	if !strings.Contains(gotQ, "  ↳ @aurora-auditor") || !strings.Contains(gotQ, "cd3da4e3") {
		t.Errorf("query renderRoster missing matched delegate:\n%s", gotQ)
	}
	if strings.Contains(gotQ, "@other-worker") {
		t.Errorf("delegate-only SID search should hide non-matching sibling delegate:\n%s", gotQ)
	}

	// Free-text sid: prefix and multi-token + state query match delegate identically to bus.MatchSessions.
	var freeSIDOut strings.Builder
	renderRoster(&freeSIDOut, []bus.Session{coordWithTwo}, rosterOptions{Query: bus.SearchQuery{Query: "sid:cd3da4e3 running"}})
	if got := freeSIDOut.String(); !strings.Contains(got, "  ↳ @aurora-auditor") || strings.Contains(got, "@other-worker") {
		t.Errorf("free-text sid:+state query failed:\n%s", got)
	}

	// Searching by coordinator's own SID / title / repo shows ALL unregistered delegates beneath it.
	for _, q := range []bus.SearchQuery{
		{SID: "bb8e1f2c"},
		{Title: "Aurora"},
		{Repo: "vBookmarks"},
	} {
		var cOut strings.Builder
		renderRoster(&cOut, []bus.Session{coordWithTwo}, rosterOptions{Query: q})
		got := cOut.String()
		if !strings.Contains(got, "  ↳ @aurora-auditor") || !strings.Contains(got, "  ↳ @other-worker") {
			t.Errorf("coordinator self-match query %+v must show all unregistered delegates:\n%s", q, got)
		}
	}
}

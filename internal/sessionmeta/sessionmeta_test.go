package sessionmeta

import (
	"path/filepath"
	"sync"
	"testing"
)

func TestHookPassthroughForDSHZCodeCodex(t *testing.T) {
	t.Run("dsh_subagent_full_hook_metadata", func(t *testing.T) {
		info := Resolve(Input{
			Agent:          "dsh",
			SessionID:      "sid:dsh-child-1",
			HookTitle:      "排查认证问题",
			HookNativeName: "explorer",
			HookParentID:   "dsh-root-1",
			HookGroup:      "team-auth",
			Env:            envMap(nil),
			DisableHTTP:    true,
		})
		if info.Title != "排查认证问题" {
			t.Fatalf("Title=%q", info.Title)
		}
		if info.NativeName != "explorer" || info.Want != "explorer" {
			t.Fatalf("NativeName=%q Want=%q", info.NativeName, info.Want)
		}
		if info.ParentID != "sid:dsh-root-1" || info.Depth != 1 {
			t.Fatalf("lineage=%+v", info)
		}
		if info.Group != "team-auth" {
			t.Fatalf("Group=%q", info.Group)
		}
	})

	t.Run("dsh_root_title_only_keeps_want_empty", func(t *testing.T) {
		info := Resolve(Input{
			Agent:     "dsh",
			SessionID: "dsh-root-1",
			HookTitle: "Refactor Auth Middleware",
			Env:       envMap(nil),
		})
		if info.Title != "Refactor Auth Middleware" {
			t.Fatalf("Title=%q", info.Title)
		}
		if info.Want != "" {
			t.Fatalf("title-only root session must keep Want empty, got %q", info.Want)
		}
		if info.Depth != 0 || info.ParentID != "" {
			t.Fatalf("lineage=%+v", info)
		}
	})

	t.Run("zcode_and_codex_hook_passthrough", func(t *testing.T) {
		for _, agent := range []string{"zcode", "codex"} {
			info := Resolve(Input{
				Agent:          agent,
				SessionID:      "sess-1",
				HookTitle:      "Build Fix",
				HookNativeName: "reviewer",
				HookParentID:   "sid:parent-1",
				HookGroup:      "grp",
				Env:            envMap(nil),
			})
			if info.Title != "Build Fix" || info.NativeName != "reviewer" || info.Want != "reviewer" ||
				info.ParentID != "sid:parent-1" || info.Depth != 1 || info.Group != "grp" {
				t.Fatalf("agent=%s got %+v", agent, info)
			}
		}
	})

	t.Run("self_parent_ignored_and_non_ascii_native_name_clears_want", func(t *testing.T) {
		info := Resolve(Input{
			Agent:          "dsh",
			SessionID:      "sid:same-id",
			HookNativeName: "中文角色",
			HookParentID:   "same-id",
			Env:            envMap(nil),
		})
		if info.ParentID != "" || info.Depth != 0 {
			t.Fatalf("self parent must be ignored: %+v", info)
		}
		if info.NativeName != "中文角色" || info.Want != "" {
			t.Fatalf("non-ASCII NativeName must leave Want empty: %+v", info)
		}
	})
}

func TestFailOpenMissingCorruptAndTraversal(t *testing.T) {
	home := t.TempDir()
	appData := filepath.Join(home, ".gemini", "antigravity")

	// Write corrupt files for every agent.
	writeFixture(t, filepath.Join(appData, "annotations", "corrupt.pbtxt"), `title:"unterminated`)
	writeFixture(t, filepath.Join(appData, "brain", "corrupt", ".system_generated", "swarm", "members.json"), `{not-json`)
	writeFixture(t, filepath.Join(appData, "brain", "parent", ".system_generated", "subagents", "corrupt.json"), `{not-json`)
	writeFixture(t, filepath.Join(home, ".kimi-code", "session_index.jsonl"), `{"sessionId":"corrupt","sessionDir":"`+filepath.ToSlash(filepath.Join(home, "bad-kimi"))+`"}`+"\n")
	writeFixture(t, filepath.Join(home, "bad-kimi", "state.json"), `{bad-json`)
	badTranscript := filepath.Join(home, "bad.jsonl")
	writeFixture(t, badTranscript, "{broken\n{\"type\":\"custom-title\",bad}\n")

	for _, in := range []Input{
		{Agent: "antigravity", SessionID: "missing", UserHome: home, Env: envMap(nil), DisableHTTP: true},
		{Agent: "antigravity", SessionID: "corrupt", UserHome: home, Env: envMap(map[string]string{"ANTIGRAVITY_ROOT_CONVERSATION_ID": "parent"}), DisableHTTP: true},
		{Agent: "antigravity", SessionID: "../../etc/passwd", UserHome: home, Env: envMap(nil), DisableHTTP: true},
		{Agent: "claude-code", SessionID: "missing", UserHome: home, Env: envMap(nil)},
		{Agent: "claude-code", SessionID: "corrupt", TranscriptPath: badTranscript, UserHome: home, Env: envMap(nil)},
		{Agent: "claude-code", SessionID: "../escape", UserHome: home, Env: envMap(nil)},
		{Agent: "kimi", SessionID: "missing", UserHome: home, Env: envMap(nil)},
		{Agent: "kimi", SessionID: "corrupt", UserHome: home, Env: envMap(nil)},
		{Agent: "kimi", SessionID: "../escape", UserHome: home, Env: envMap(nil)},
		{Agent: "", SessionID: "", UserHome: home, Env: envMap(nil)},
	} {
		info := Resolve(in)
		if info.Title != "" || info.Want != "" {
			t.Errorf("expected fail-open empty Title/Want for %+v, got %+v", in, info)
		}
	}
}

func TestResolveConcurrentRaceSafe(t *testing.T) {
	home := t.TempDir()
	appData := filepath.Join(home, ".gemini", "antigravity")
	writeFixture(t, filepath.Join(appData, "annotations", "race-1.pbtxt"), `title:"Concurrent Safety"`)

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			info := Resolve(Input{
				Agent:       "antigravity",
				SessionID:   "race-1",
				UserHome:    home,
				Env:         envMap(nil),
				DisableHTTP: true,
			})
			if info.Title != "Concurrent Safety" {
				t.Errorf("Title=%q", info.Title)
			}
		}()
	}
	wg.Wait()
}

func TestAutoInferAgentWhenEmpty(t *testing.T) {
	home := t.TempDir()
	appData := filepath.Join(home, ".gemini", "antigravity")
	writeFixture(t, filepath.Join(appData, "annotations", "agy-inferred.pbtxt"), `title:"Inferred AGY"`)

	agyInfo := Resolve(Input{
		SessionID:   "agy-inferred",
		UserHome:    home,
		Env:         envMap(map[string]string{"ANTIGRAVITY_CONVERSATION_ID": "agy-inferred"}),
		DisableHTTP: true,
	})
	if agyInfo.Title != "Inferred AGY" {
		t.Fatalf("inferred antigravity Title=%q", agyInfo.Title)
	}

	transcript := filepath.Join(home, "inferred.jsonl")
	writeFixture(t, transcript, `{"type":"ai-title","aiTitle":"Inferred Claude"}`+"\n")
	claudeInfo := Resolve(Input{
		SessionID:      "inferred",
		TranscriptPath: transcript,
		UserHome:       home,
		Env:            envMap(nil),
	})
	if claudeInfo.Title != "Inferred Claude" {
		t.Fatalf("inferred claude Title=%q", claudeInfo.Title)
	}
}

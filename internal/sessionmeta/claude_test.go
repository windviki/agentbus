package sessionmeta

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestClaudeTranscriptResolution(t *testing.T) {
	t.Run("custom_title_overrides_ai_title_and_sets_ascii_want", func(t *testing.T) {
		dir := t.TempDir()
		transcript := filepath.Join(dir, "sess-1.jsonl")
		writeFixture(t, transcript, strings.Join([]string{
			`{"type":"user","sessionId":"sess-1","forkedFrom":{"sessionId":"parent-99"},"teamName":"core-team"}`,
			`{"type":"ai-title","aiTitle":"Auto Generated Title"}`,
			`{"type":"custom-title","customTitle":"old-name"}`,
			`{"type":"custom-title","customTitle":"auth-refactor"}`,
			`{"type":"ai-title","aiTitle":"Later Auto Title"}`,
		}, "\n")+"\n")

		info := Resolve(Input{
			Agent:          "claude-code",
			SessionID:      "sid:sess-1",
			TranscriptPath: transcript,
			Env:            envMap(nil),
			DisableHTTP:    true,
		})
		if info.Title != "auth-refactor" {
			t.Fatalf("Title=%q, want auth-refactor", info.Title)
		}
		if info.Want != "auth-refactor" {
			t.Fatalf("Want=%q, want auth-refactor", info.Want)
		}
		if info.Group != "core-team" {
			t.Fatalf("Group=%q, want core-team", info.Group)
		}
		if info.ParentID != "sid:parent-99" || info.Depth != 1 {
			t.Fatalf("lineage=%+v", info)
		}
	})

	t.Run("ai_title_only_leaves_want_empty", func(t *testing.T) {
		dir := t.TempDir()
		transcript := filepath.Join(dir, "sess-ai.jsonl")
		writeFixture(t, transcript, `{"type":"ai-title","aiTitle":"Investigating Login Flow"}`+"\n")

		info := Resolve(Input{
			Agent:          "claude-code",
			SessionID:      "sess-ai",
			TranscriptPath: transcript,
			Env:            envMap(nil),
		})
		if info.Title != "Investigating Login Flow" {
			t.Fatalf("Title=%q", info.Title)
		}
		if info.Want != "" {
			t.Fatalf("ai-title must leave Want empty, got %q", info.Want)
		}
	})

	t.Run("non_ascii_custom_title_keeps_title_and_empty_want", func(t *testing.T) {
		dir := t.TempDir()
		transcript := filepath.Join(dir, "sess-zh.jsonl")
		writeFixture(t, transcript, `{"type":"custom-title","title":"修复登录页样式"}`+"\n")

		info := Resolve(Input{
			Agent:          "claude-code",
			SessionID:      "sess-zh",
			TranscriptPath: transcript,
			Env:            envMap(nil),
		})
		if info.Title != "修复登录页样式" {
			t.Fatalf("Title=%q", info.Title)
		}
		if info.Want != "" {
			t.Fatalf("non-ASCII custom title must keep Want empty, got %q", info.Want)
		}
	})

	t.Run("agentName_wins_over_custom_title_for_want", func(t *testing.T) {
		dir := t.TempDir()
		transcript := filepath.Join(dir, "sess-agent.jsonl")
		writeFixture(t, transcript, strings.Join([]string{
			`{"type":"user","teamName":"alpha-team","agentName":"patcher"}`,
			`{"type":"custom-title","customTitle":"custom-slug"}`,
		}, "\n")+"\n")

		info := Resolve(Input{
			Agent:          "claude-code",
			SessionID:      "sess-agent",
			TranscriptPath: transcript,
			Env:            envMap(nil),
		})
		if info.NativeName != "patcher" || info.Want != "patcher" {
			t.Fatalf("NativeName=%q Want=%q", info.NativeName, info.Want)
		}
		if info.Group != "alpha-team" || info.Title != "custom-slug" {
			t.Fatalf("Group=%q Title=%q", info.Group, info.Title)
		}
	})

	t.Run("hook_fields_override_transcript", func(t *testing.T) {
		dir := t.TempDir()
		transcript := filepath.Join(dir, "sess-hook.jsonl")
		writeFixture(t, transcript, strings.Join([]string{
			`{"type":"user","teamName":"disk-team","agentName":"disk-agent","forkedFrom":{"sessionId":"disk-parent"}}`,
			`{"type":"ai-title","aiTitle":"Disk AI Title"}`,
		}, "\n")+"\n")

		info := Resolve(Input{
			Agent:          "claude-code",
			SessionID:      "sess-hook",
			TranscriptPath: transcript,
			HookTitle:      "Hook Title",
			HookNativeName: "hook-agent",
			HookParentID:   "hook-parent",
			HookGroup:      "hook-team",
			Env:            envMap(nil),
		})
		if info.Title != "Hook Title" || info.NativeName != "hook-agent" || info.Want != "hook-agent" ||
			info.ParentID != "sid:hook-parent" || info.Group != "hook-team" || info.Depth != 1 {
			t.Fatalf("unexpected hook override result: %+v", info)
		}
	})

	t.Run("auto_discover_project_transcript_and_large_file_head_tail", func(t *testing.T) {
		home := t.TempDir()
		cwd := "/home/coder/my-repo"
		transcript := filepath.Join(home, ".claude", "projects", "-home-coder-my-repo", "sess-large.jsonl")

		var sb strings.Builder
		sb.WriteString(`{"type":"user","teamName":"big-team","forkedFrom":{"sessionId":"root-01"}}` + "\n")
		// Pad middle with >400KB of boring assistant entries so head+tail slicing activates.
		filler := `{"type":"assistant","content":"` + strings.Repeat("x", 1024) + `"}` + "\n"
		for i := 0; i < 420; i++ {
			sb.WriteString(filler)
		}
		sb.WriteString(`{"type":"custom-title","customTitle":"large-tail-title"}` + "\n")
		writeFixture(t, transcript, sb.String())

		info := Resolve(Input{
			Agent:     "claude-code",
			SessionID: "sess-large",
			Cwd:       cwd,
			UserHome:  home,
			Env:       envMap(nil),
		})
		if info.Title != "large-tail-title" || info.Want != "large-tail-title" {
			t.Fatalf("tail title failed: %+v", info)
		}
		if info.Group != "big-team" || info.ParentID != "sid:root-01" || info.Depth != 1 {
			t.Fatalf("head metadata failed: %+v", info)
		}
	})

	t.Run("bounded_project_scan_when_cwd_empty_and_long_custom_title_not_want", func(t *testing.T) {
		home := t.TempDir()
		transcript := filepath.Join(home, ".claude", "projects", "-some-other-project", "sess-scan.jsonl")
		longTitle := "This is a very long custom title explaining a multi-week migration plan across services"
		writeFixture(t, transcript, `{"type":"custom-title","customTitle":"`+longTitle+`"}`+"\n")

		info := Resolve(Input{
			Agent:     "claude-code",
			SessionID: "sess-scan",
			UserHome:  home,
			Env:       envMap(nil),
		})
		if info.Title != longTitle {
			t.Fatalf("Title=%q, want %q", info.Title, longTitle)
		}
		if info.Want != "" {
			t.Fatalf("overly long custom title must not become Want, got %q", info.Want)
		}
	})
}

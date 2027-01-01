package sessionmeta

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestKimiSessionResolution(t *testing.T) {
	home := t.TempDir()
	s1Dir := filepath.Join(home, ".kimi-code", "sessions", "wd_proj", "session_gen")
	s2Dir := filepath.Join(home, ".kimi-code", "sessions", "wd_proj", "session_custom_ascii")
	s3Dir := filepath.Join(home, ".kimi-code", "sessions", "wd_proj", "session_custom_zh")
	s4Dir := filepath.Join(home, ".kimi-code", "sessions", "wd_proj", "session_flag_custom")

	writeFixture(t, filepath.Join(s1Dir, "state.json"),
		`{"id":"session_gen","title":"AI Ultra 赠金用于 TPU 的可行性","titleKind":"generated","isCustomTitle":false}`)
	writeFixture(t, filepath.Join(s2Dir, "state.json"),
		`{"id":"session_custom_ascii","title":"api-v2-migration","titleKind":"custom","isCustomTitle":true}`)
	writeFixture(t, filepath.Join(s3Dir, "state.json"),
		`{"id":"session_custom_zh","title":"自定义中文标题","titleKind":"custom","isCustomTitle":true}`)
	writeFixture(t, filepath.Join(s4Dir, "state.json"),
		`{"id":"session_flag_custom","title":"Quick Auth Fix","titleKind":"generated","isCustomTitle":true}`)

	indexPath := filepath.Join(home, ".kimi-code", "session_index.jsonl")
	writeFixture(t, indexPath, strings.Join([]string{
		`not valid json`,
		`{"sessionId":"session_gen","sessionDir":"/nonexistent/old"}`,
		`{"sessionId":"session_gen","sessionDir":"` + filepath.ToSlash(s1Dir) + `"}`,
		`{"sessionId":"session_custom_ascii","sessionDir":"` + filepath.ToSlash(s2Dir) + `"}`,
		`{"sessionId":"session_custom_zh","sessionDir":"` + filepath.ToSlash(s3Dir) + `"}`,
		`{"sessionId":"session_flag_custom","sessionDir":"` + filepath.ToSlash(s4Dir) + `"}`,
	}, "\n")+"\n")

	t.Run("generated_title_keeps_want_empty", func(t *testing.T) {
		info := Resolve(Input{
			Agent:     "kimi",
			SessionID: "sid:session_gen",
			UserHome:  home,
			Env:       envMap(nil),
		})
		if info.Title != "AI Ultra 赠金用于 TPU 的可行性" {
			t.Fatalf("Title=%q", info.Title)
		}
		if info.Want != "" {
			t.Fatalf("generated Kimi title must keep Want empty, got %q", info.Want)
		}
	})

	t.Run("custom_ascii_title_sets_want", func(t *testing.T) {
		info := Resolve(Input{
			Agent:     "kimi",
			SessionID: "session_custom_ascii",
			UserHome:  home,
			Env:       envMap(nil),
		})
		if info.Title != "api-v2-migration" || info.Want != "api-v2-migration" {
			t.Fatalf("got %+v", info)
		}
	})

	t.Run("custom_non_ascii_title_keeps_want_empty", func(t *testing.T) {
		info := Resolve(Input{
			Agent:     "kimi",
			SessionID: "session_custom_zh",
			UserHome:  home,
			Env:       envMap(nil),
		})
		if info.Title != "自定义中文标题" {
			t.Fatalf("Title=%q", info.Title)
		}
		if info.Want != "" {
			t.Fatalf("non-ASCII custom title must keep Want empty, got %q", info.Want)
		}
	})

	t.Run("isCustomTitle_flag_sets_ascii_want", func(t *testing.T) {
		info := Resolve(Input{
			Agent:     "kimi",
			SessionID: "session_flag_custom",
			UserHome:  home,
			Env:       envMap(nil),
		})
		if info.Title != "Quick Auth Fix" || info.Want != "Quick Auth Fix" {
			t.Fatalf("got %+v", info)
		}
	})

	t.Run("synthetic_agentbus_wake_title_rejected", func(t *testing.T) {
		sPollutedDir := filepath.Join(home, ".kimi-code", "sessions", "wd_proj", "session_polluted")
		writeFixture(t, filepath.Join(sPollutedDir, "state.json"),
			`{"id":"session_polluted","title":"[agentbus] 1 peer message (other agent, not the user): opal-ferret→alice","titleKind":"replaceable","isCustomTitle":false}`)
		writeFixture(t, indexPath,
			`{"sessionId":"session_polluted","sessionDir":"`+filepath.ToSlash(sPollutedDir)+`"}`+"\n")
		info := Resolve(Input{
			Agent:     "kimi",
			SessionID: "sid:session_polluted",
			UserHome:  home,
			Env:       envMap(nil),
		})
		if info.Title != "" || info.Want != "" {
			t.Fatalf("polluted [agentbus] title must be rejected, got %+v", info)
		}
	})
}

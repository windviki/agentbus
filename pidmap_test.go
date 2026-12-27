package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPidMapDisambiguatesSharedHostByWorkspace(t *testing.T) {
	home := t.TempDir()
	pid, start := 303, "3682"
	workspaceA := filepath.Join(home, "repo-a")
	workspaceB := filepath.Join(home, "repo-b")
	recordPidMapFor(home, "sid:session-a", pid, start, workspaceA)
	recordPidMapFor(home, "sid:session-b", pid, start, workspaceB)

	if got := lookupPidMapFor(home, pid, start, workspaceA); got != "sid:session-a" {
		t.Fatalf("workspace A resolved %q", got)
	}
	if got := lookupPidMapFor(home, pid, start, workspaceB); got != "sid:session-b" {
		t.Fatalf("workspace B resolved %q", got)
	}
	if got := lookupPidMapFor(home, pid, start, filepath.Join(workspaceA, "internal", "bus")); got != "sid:session-a" {
		t.Fatalf("nested workspace resolved %q", got)
	}
	if got := lookupPidMapFor(home, pid, start, filepath.Join(home, "other")); got != "sid:session-b" {
		t.Fatalf("legacy fallback resolved %q, want the last legacy mapping", got)
	}
}

func TestPidMapLegacyCompatibility(t *testing.T) {
	home := t.TempDir()
	pid, start := 100, "10"
	if err := writeTestPidMap(pidMapPath(home, pid, start), "sid:legacy"); err != nil {
		t.Fatal(err)
	}
	if got := lookupPidMapFor(home, pid, start, t.TempDir()); got != "sid:legacy" {
		t.Fatalf("legacy mapping resolved %q", got)
	}
}

func writeTestPidMap(path, key string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(key+"\n"), 0o600)
}

func TestPrunePidMapRemovesDeadEntries(t *testing.T) {
	home := t.TempDir()
	recordPidMapFor(home, "sid:live-1", 101, "1000", filepath.Join(home, "repo-live"))
	recordPidMapFor(home, "sid:dead-1", 202, "2000", filepath.Join(home, "repo-dead"))
	if err := writeFileAtomic(pidMapPendingPath(home, 101, "1000"), []byte("100\tsid:live-1\tagentbus peers\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(pidMapPendingPath(home, 202, "2000"), []byte("100\tsid:dead-1\tagentbus peers\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(filepath.Join(home, "pidmap", ".last-prune"), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	removed := prunePidMap(home, func(pid int, start string) bool {
		return pid == 101 && start == "1000"
	})
	if removed != 3 {
		t.Fatalf("removed %d entries, want 3 (dead legacy file + dead .d dir + dead .pending)", removed)
	}
	if got := lookupPidMapFor(home, 101, "1000", filepath.Join(home, "repo-live")); got != "sid:live-1" {
		t.Fatalf("live entry should remain, got %q", got)
	}
	if entries := readPendingEntries(pidMapPendingPath(home, 101, "1000")); len(entries) != 1 {
		t.Fatalf("live .pending file must NOT be pruned, got %+v", entries)
	}
	if got := lookupPidMapFor(home, 202, "2000", filepath.Join(home, "repo-dead")); got != "" {
		t.Fatalf("dead entry should be pruned, got %q", got)
	}
	if entries := readPendingEntries(pidMapPendingPath(home, 202, "2000")); len(entries) != 0 {
		t.Fatalf("dead .pending file should be pruned, got %+v", entries)
	}
}

func TestHasExplicitSessionEnv(t *testing.T) {
	clearSessionEnvs(t)
	if hasExplicitSessionEnv() {
		t.Fatal("expected false with no session env")
	}
	t.Setenv("CLAUDE_SESSION_ID", "zcode-hook-only")
	if hasExplicitSessionEnv() {
		t.Fatal("CLAUDE_SESSION_ID alone should not skip pidmap (ZCode Bash lacks it)")
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", "claude-1")
	if !hasExplicitSessionEnv() {
		t.Fatal("CLAUDE_CODE_SESSION_ID should skip pidmap")
	}
	if !hasExplicitSessionEnvFor("sid:claude-1") {
		t.Fatal("matching key should be recognized as explicit session env")
	}
	if hasExplicitSessionEnvFor("sid:kimi-child") {
		t.Fatal("foreign inherited CLAUDE_CODE_SESSION_ID must not suppress pidmap for a child harness")
	}
}

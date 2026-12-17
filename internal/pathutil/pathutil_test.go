package pathutil

import (
	"path/filepath"
	"testing"
)

func TestIsAbsAndRel(t *testing.T) {
	for _, p := range []string{"/repo/file.go", `C:\repo\file.go`, "C:/repo/file.go", filepath.Join(string(filepath.Separator), "repo", "file.go")} {
		if !IsAbs(p) {
			t.Errorf("IsAbs(%q) = false", p)
		}
	}
	for _, p := range []string{"src/main.go", "", `C:relative.go`} {
		if IsAbs(p) {
			t.Errorf("IsAbs(%q) = true", p)
		}
	}
	base := filepath.Join(string(filepath.Separator), "repo")
	if rel, ok := Rel(base, filepath.Join(base, "internal", "bus.go")); !ok || rel != "internal/bus.go" {
		t.Fatalf("Rel = %q, %v", rel, ok)
	}
	if _, ok := Rel(base, filepath.Join(string(filepath.Separator), "other", "file.go")); ok {
		t.Fatal("escaping relative path was accepted")
	}
}

func TestShortenHome(t *testing.T) {
	home := t.TempDir()
	if got := ShortenHome(filepath.Join(home, "work", "api"), home); got != "~/work/api" {
		t.Fatalf("ShortenHome = %q", got)
	}
}

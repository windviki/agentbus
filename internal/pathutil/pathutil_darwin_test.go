//go:build darwin

package pathutil

import "testing"

func TestDarwinPrivatePrefixNormalization(t *testing.T) {
	if !Equal("/tmp/repo", "/private/tmp/repo") {
		t.Fatal("Equal(/tmp/repo, /private/tmp/repo) = false")
	}
	if !Equal("/var/folders/ab/cd", "/private/var/folders/ab/cd") {
		t.Fatal("Equal(/var/folders/ab/cd, /private/var/folders/ab/cd) = false")
	}
	if !Equal("/etc/hosts", "/private/etc/hosts") {
		t.Fatal("Equal(/etc/hosts, /private/etc/hosts) = false")
	}
	if Equal("/tmp-other/repo", "/private/tmp-other/repo") {
		t.Fatal("Equal must not rewrite /tmp-other prefix")
	}

	if !Contains("/private/tmp/repo/sub/auth.go", "/tmp/repo") {
		t.Fatal("Contains(/private/tmp/repo/sub/auth.go, /tmp/repo) = false")
	}
	if !Contains("/tmp/repo/sub/auth.go", "/private/tmp/repo") {
		t.Fatal("Contains(/tmp/repo/sub/auth.go, /private/tmp/repo) = false")
	}

	if rel, ok := Rel("/tmp/repo", "/private/tmp/repo/internal/bus.go"); !ok || rel != "internal/bus.go" {
		t.Fatalf("Rel(/tmp/repo, /private/tmp/repo/internal/bus.go) = (%q, %v)", rel, ok)
	}
	if rel, ok := Rel("/private/tmp/repo", "/tmp/repo/internal/bus.go"); !ok || rel != "internal/bus.go" {
		t.Fatalf("Rel(/private/tmp/repo, /tmp/repo/internal/bus.go) = (%q, %v)", rel, ok)
	}

	if got := ShortenHome("/private/var/folders/x/work/api", "/var/folders/x"); got != "~/work/api" {
		t.Fatalf("ShortenHome = %q, want ~/work/api", got)
	}
}

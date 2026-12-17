//go:build windows

package pathutil

import "testing"

func TestWindowsPathsIgnoreCaseAndSeparatorDirection(t *testing.T) {
	if !Equal(`C:\Work\Repo`, `c:/work/repo`) {
		t.Fatal("case and slash variants are not equal")
	}
	if !Contains(`C:\Work\Repo\Internal\bus.go`, `c:/work/repo`) {
		t.Fatal("child path is not inside its workspace")
	}
	if Contains(`C:\Work\Repository\bus.go`, `C:\Work\Repo`) {
		t.Fatal("path prefix without a separator counts as containment")
	}
	if rel, ok := Rel(`C:\Work\Repo`, `c:\work\repo\internal\bus.go`); !ok || rel != "internal/bus.go" {
		t.Fatalf("Rel = %q, %v", rel, ok)
	}
}

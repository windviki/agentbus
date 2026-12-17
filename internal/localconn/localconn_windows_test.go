//go:build windows

package localconn

import (
	"strings"
	"testing"
)

func TestPipePathIsStableShortAndHomeScoped(t *testing.T) {
	home := t.TempDir()
	first := Path(home)
	second := Path(strings.ToUpper(home))
	if first != second {
		t.Fatalf("case variants produced different pipe names: %q != %q", first, second)
	}
	if !strings.HasPrefix(first, `\\.\pipe\agentbus-`) || len(first) > 64 {
		t.Fatalf("unexpected pipe path: %q", first)
	}
	if first == Path(home+"-other") {
		t.Fatal("different homes share a pipe name")
	}
	if !ValidAddress(first) || !ValidAddress(`C:\temp\claude.sock`) || ValidAddress("relative.sock") {
		t.Fatal("Windows ValidAddress checks failed")
	}
}

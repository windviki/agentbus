package procinfo

import (
	"os"
	"os/exec"
	"testing"
)

// TestFallbackAgentRoundTrip verifies the macOS fallback identity and the
// ps-based liveness check agree: Alive(pid, start) must be true for a live
// process and false for a dead one.
func TestFallbackAgentRoundTrip(t *testing.T) {
	if Supported() {
		t.Skip("linux path covered by Detect")
	}
	cmd := exec.Command("sleep", "5")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	a := FallbackAgent(pid)
	if a.Pid != pid || a.Start == "" {
		t.Fatalf("fallback = %+v", a)
	}
	if !Alive(pid, a.Start) {
		t.Fatalf("Alive(%d, %q) = false for a live process", pid, a.Start)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if Alive(pid, a.Start) {
		t.Fatalf("Alive(%d, %q) = true for a dead process", pid, a.Start)
	}
	if Alive(999999, "") {
		t.Fatal("Alive(999999) = true")
	}
	_ = os.Getpid()
}

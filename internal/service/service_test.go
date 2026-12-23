package service

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRenderTemplatesAllPlatforms(t *testing.T) {
	unit := RenderSystemdUnit(`/opt/my tools/agentbus`, `/tmp/custom home`, `/tmp/custom.toml`, true, true)
	for _, want := range []string{
		`ExecStart="/opt/my tools/agentbus" serve --autostart`,
		`Restart=on-failure`,
		`Environment="AGENTBUS_HOME=/tmp/custom home"`,
		`Environment="AGENTBUS_CONFIG=/tmp/custom.toml"`,
		`WantedBy=default.target`,
	} {
		if !strings.Contains(unit, want) {
			t.Fatalf("systemd unit missing %q:\n%s", want, unit)
		}
	}

	unitDefault := RenderSystemdUnit(`/usr/local/bin/agentbus`, `/home/u/.agentbus`, "", false, false)
	if strings.Contains(unitDefault, "Environment=") {
		t.Fatalf("default systemd unit should not bake Environment lines:\n%s", unitDefault)
	}

	plist := RenderLaunchdPlist(`/Applications/My & App/agentbus`, `/Users/u/.agentbus-alt`, `/Users/u/alt.toml`, true, true)
	if err := xml.Unmarshal([]byte(plist), new(any)); err != nil {
		t.Fatalf("LaunchAgent plist is not valid XML: %v\n%s", err, plist)
	}
	for _, want := range []string{
		`<string>com.agentbus.daemon</string>`,
		`<string>/Applications/My &amp; App/agentbus</string>`,
		`<string>--autostart</string>`,
		`<key>SuccessfulExit</key>`,
		`<key>AGENTBUS_HOME</key>`,
		`<key>AGENTBUS_CONFIG</key>`,
	} {
		if !strings.Contains(plist, want) {
			t.Fatalf("plist missing %q:\n%s", want, plist)
		}
	}

	winCmd := FormatWindowsRunCommand(`C:\Program Files\agentbus\agentbus.exe`, `D:\bus`, `D:\cfg.toml`, true, true)
	wantWin := `"C:\Program Files\agentbus\agentbus.exe" serve --detach --autostart --home "D:\bus" --config "D:\cfg.toml"`
	if winCmd != wantWin {
		t.Fatalf("FormatWindowsRunCommand = %q, want %q", winCmd, wantWin)
	}
	winDefault := FormatWindowsRunCommand(`C:\bin\agentbus.exe`, `C:\Users\u\.agentbus`, "", false, false)
	if strings.Contains(winDefault, "--home") || strings.Contains(winDefault, "--config") {
		t.Fatalf("default windows command should not include --home/--config: %q", winDefault)
	}
}

func TestInstallInspectUninstallSandboxedIdempotent(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("unsupported OS")
	}
	userHome := t.TempDir()
	busHome := filepath.Join(userHome, ".agentbus")
	opts := Options{
		UserHome:   userHome,
		BusHome:    busHome,
		BinaryPath: filepath.Join(userHome, "bin", "agentbus"),
		StartNow:   false,
		NoControl:  true,
	}

	st0 := Inspect(opts)
	if !st0.Supported || st0.Installed || st0.Enabled || !st0.Sandboxed {
		t.Fatalf("initial status unexpected: %+v", st0)
	}

	res1, err := Install(opts)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if !res1.Changed || res1.Target == "" {
		t.Fatalf("first Install should report Changed=true and Target: %+v", res1)
	}
	if _, err := os.Stat(res1.Target); err != nil {
		t.Fatalf("expected target file at %s: %v", res1.Target, err)
	}

	st1 := Inspect(opts)
	if !st1.Installed || !st1.Enabled {
		t.Fatalf("status after Install unexpected: %+v", st1)
	}

	// Second install must be an idempotent no-op.
	res2, err := Install(opts)
	if err != nil {
		t.Fatalf("second Install: %v", err)
	}
	if res2.Changed {
		t.Fatalf("second Install should be idempotent (Changed=false): %+v", res2)
	}

	// Sync(false) removes it cleanly.
	un1, err := Sync(opts, false)
	if err != nil {
		t.Fatalf("Sync(false): %v", err)
	}
	if !un1.Changed {
		t.Fatalf("Uninstall should report Changed=true: %+v", un1)
	}
	st2 := Inspect(opts)
	if st2.Installed || st2.Enabled {
		t.Fatalf("status after Uninstall unexpected: %+v", st2)
	}

	// Second uninstall is idempotent no-op.
	un2, err := Uninstall(opts)
	if err != nil {
		t.Fatalf("second Uninstall: %v", err)
	}
	if un2.Changed {
		t.Fatalf("second Uninstall should be idempotent (Changed=false): %+v", un2)
	}
}

package main

// agentbus setup: detect the AI CLIs installed on this machine, let the user
// pick which ones to wire, and configure them in one pass. The command is the
// single installer behind both `scripts/install.sh` and the npm package, so a
// from-source install and `npm i -g @aixyzstudio/agentbus-cli && agentbus setup` take the
// same code path.
//
// Everything it writes is idempotent: agentbus-owned hook entries are replaced,
// other entries survive, and each touched file is backed up once before the
// first rewrite. `agentbus setup --uninstall` removes what setup added.

import (
	"bufio"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/windviki/agentbus/internal/config"
	"github.com/windviki/agentbus/internal/pathutil"
	"github.com/windviki/agentbus/internal/server"
	"github.com/windviki/agentbus/internal/service"
)

//go:embed skills/agentbus/SKILL.md
var skillFS embed.FS

//go:embed integrations/dsh/plugin
var dshPluginFS embed.FS

//go:embed integrations/antigravity/plugin
var agyPluginFS embed.FS

const (
	skillRelPath   = "skills/agentbus/SKILL.md"
	dshPluginRel   = "integrations/dsh/plugin"
	dshPluginID    = "agentbus"
	dshPluginDest  = ".agentbus/integrations/dsh-plugin"
	agyPluginRel   = "integrations/antigravity/plugin"
	agyPluginDest  = ".gemini/config/plugins/agentbus"
	agentbusMarker = "agentbus hook"
)

type agentSpec struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Method     string   `json:"method"`
	Dir        string   `json:"-"`
	Dirs       []string `json:"-"`
	Bins       []string `json:"-"`
	Config     string   `json:"config"`
	Detected   bool     `json:"detected"`
	Evidence   string   `json:"evidence,omitempty"`
	Configured bool     `json:"configured"`
}

func discoverAgents(home string) []agentSpec {
	join := func(parts ...string) string { return filepath.Join(append([]string{home}, parts...)...) }
	claudeHome := claudeConfigDir(home)
	kimiHome := kimiCodeHomeDir(home)
	specs := []agentSpec{
		{
			ID: "claude", Name: "Claude Code", Method: "hooks",
			Dir: claudeHome, Bins: []string{"claude"},
			Config: filepath.Join(claudeHome, "settings.json"),
		},
		{
			ID: "zcode", Name: "ZCode", Method: "hooks",
			Dir: join(".zcode"), Bins: []string{"zcode"},
			Config: join(".zcode", "cli", "config.json"),
		},
		{
			ID: "kimi", Name: "Kimi Code", Method: "hooks + AGENTS.md",
			Dir: kimiHome, Dirs: []string{join(".kimi")}, Bins: []string{"kimi", "kimi-code"},
			Config: filepath.Join(kimiHome, "config.toml"),
		},
		{
			ID: "dsh", Name: "DSH", Method: "native plugin",
			Dir: dshHomeDir(home), Bins: []string{"dsh"},
			Config: filepath.Join(dshHomeDir(home), "profiles", "web", "cordis.patch.yml"),
		},
		{
			ID: "codex", Name: "Codex", Method: "hooks + async delivery",
			Dir: codexHomeDir(home), Bins: []string{"codex"},
			Config: filepath.Join(codexHomeDir(home), "hooks.json"),
		},
		{
			ID: "antigravity", Name: "Antigravity", Method: "native plugin",
			Dir:    join(".gemini", "antigravity-cli"),
			Dirs:   []string{join(".gemini", "antigravity"), join(".gemini", "antigravity-ide")},
			Bins:   []string{"agy", "antigravity", "antigravity-ide"},
			Config: join(".gemini", "config", "plugins", "agentbus", "hooks.json"),
		},
	}
	for i := range specs {
		s := &specs[i]
		var evidence []string
		for _, d := range append([]string{s.Dir}, s.Dirs...) {
			if st, err := os.Stat(d); err == nil && st.IsDir() {
				evidence = append(evidence, "config dir "+tildeDir(home, d))
			}
		}
		for _, b := range s.Bins {
			if p, err := exec.LookPath(b); err == nil {
				evidence = append(evidence, b+" on PATH ("+p+")")
				break
			}
		}
		s.Detected = len(evidence) > 0
		s.Evidence = strings.Join(evidence, "; ")
		s.Configured = agentConfigured(*s, home)
	}
	return specs
}

func claudeConfigDir(home string) string {
	if dir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); dir != "" {
		return dir
	}
	return filepath.Join(home, ".claude")
}

func kimiCodeHomeDir(home string) string {
	if dir := strings.TrimSpace(os.Getenv("KIMI_CODE_HOME")); dir != "" {
		return dir
	}
	return filepath.Join(home, ".kimi-code")
}

// dshHomeDir honors DSH_HOME so setup does not touch ~/.dsh when the user
// keeps DSH state elsewhere.
func dshHomeDir(home string) string {
	if h := strings.TrimSpace(os.Getenv("DSH_HOME")); h != "" {
		return h
	}
	return filepath.Join(home, ".dsh")
}

func codexHomeDir(home string) string {
	if h := strings.TrimSpace(os.Getenv("CODEX_HOME")); h != "" {
		return h
	}
	return filepath.Join(home, ".codex")
}

// tildeDir renders a path below home as ~/... for readable output.
func tildeDir(home, path string) string {
	if rel, ok := pathutil.Rel(home, path); ok && rel != "." {
		return "~/" + rel
	}
	return path
}

func agentConfigured(s agentSpec, home string) bool {
	switch s.ID {
	case "claude", "zcode", "codex":
		data, err := os.ReadFile(s.Config)
		return err == nil && strings.Contains(string(data), agentbusMarker)
	case "antigravity":
		data, err := os.ReadFile(s.Config)
		if err != nil || !strings.Contains(string(data), agentbusMarker) {
			return false
		}
		return !antigravityPluginDisabled(home)
	case "kimi":
		for _, p := range []string{
			filepath.Join(kimiCodeHomeDir(home), "config.toml"),
			filepath.Join(home, ".kimi", "config.toml"),
		} {
			if data, err := os.ReadFile(p); err == nil && kimiConfigHasAgentbus(string(data)) {
				return true
			}
		}
		data, err := os.ReadFile(filepath.Join(kimiCodeHomeDir(home), "AGENTS.md"))
		return err == nil && strings.Contains(string(data), "<!-- agentbus:begin -->")
	case "dsh":
		// The extracted plugin is only an asset; the profile has to reference
		// it (bundle patch or node_modules) before it is actually wired.
		for _, p := range []string{
			s.Config,
			filepath.Join(dshHomeDir(home), "profiles", "web", "package.json"),
			filepath.Join(dshHomeDir(home), "profiles", "web", "node_modules", "dsh-agentbus", "package.json"),
		} {
			if data, err := os.ReadFile(p); err == nil && strings.Contains(string(data), dshPluginID) {
				return true
			}
		}
		return false
	}
	return false
}

type setupAction struct {
	Agent   string `json:"agent"`
	Action  string `json:"action"`
	Target  string `json:"target,omitempty"`
	Changed bool   `json:"changed"`
	Note    string `json:"note,omitempty"`
	Warning string `json:"warning,omitempty"`
}

type setupReport struct {
	Version   string        `json:"version"`
	Home      string        `json:"home"`
	DryRun    bool          `json:"dryRun"`
	Uninstall bool          `json:"uninstall"`
	Detected  []agentSpec   `json:"detected"`
	Actions   []setupAction `json:"actions"`
	Warnings  []string      `json:"warnings,omitempty"`
}

type setupOptions struct {
	Yes         bool
	DryRun      bool
	JSON        bool
	Uninstall   bool
	NoSkill     bool
	NoAutoStart bool
	Agents      string
	Home        string
}

func cmdSetup(args []string) int {
	fs := newFlagSet("setup")
	opts := setupOptions{}
	fs.BoolVar(&opts.Yes, "yes", false, "non-interactive: wire every detected agent (for scripts/CI)")
	fs.BoolVar(&opts.DryRun, "dry-run", false, "show what would change without writing anything")
	fs.BoolVar(&opts.JSON, "json", false, "machine-readable report")
	fs.BoolVar(&opts.Uninstall, "uninstall", false, "remove the wiring agentbus added")
	fs.BoolVar(&opts.NoSkill, "no-skill", false, "do not install the agentbus skill")
	fs.BoolVar(&opts.NoAutoStart, "no-autostart", false, "do not register the platform auto-start service")
	fs.StringVar(&opts.Agents, "agents", "", "comma-separated: claude,zcode,kimi,dsh,codex,antigravity,all,none")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	if fs.NArg() > 0 {
		return fail("usage: agentbus setup [--yes] [--dry-run] [--no-autostart] [--agents claude,zcode,...] [--uninstall] [--json]")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fail("cannot determine home directory: %v", err)
	}
	opts.Home = home
	if opts.JSON {
		opts.Yes = true
	}

	specs := discoverAgents(home)
	selected, err := selectAgents(specs, opts)
	if err != nil {
		return fail("%v", err)
	}

	rep := setupReport{Version: server.Version, Home: home, DryRun: opts.DryRun, Uninstall: opts.Uninstall, Detected: specs}
	if !opts.JSON {
		printSetupBanner(specs, opts, selected)
	}

	bHome := busHome()
	cfg, cfgErr := config.Load(bHome)
	if cfgErr != nil {
		cfg = config.DefaultConfig(bHome)
	}
	wantService := !opts.NoAutoStart && cfg.Service.AutoStart

	var actions []setupAction
	if opts.Uninstall && opts.DryRun {
		if !opts.NoSkill && len(selected) > 0 {
			actions = append(actions, planUninstallSkills(home, specs, selected)...)
		}
		for _, s := range selected {
			actions = append(actions, planUninstallAgent(s, home))
		}
		if !opts.NoAutoStart && shouldUninstallService(specs, selected) {
			actions = append(actions, planUninstallService(home, bHome))
		}
	} else if opts.Uninstall {
		if !opts.NoSkill && len(selected) > 0 {
			actions = append(actions, uninstallSkills(home, specs, selected)...)
		}
		for _, s := range selected {
			actions = append(actions, uninstallAgent(s, home))
		}
		if !opts.NoAutoStart && shouldUninstallService(specs, selected) {
			actions = append(actions, uninstallService(home, bHome))
		}
	} else if opts.DryRun {
		if !opts.NoSkill {
			actions = append(actions, planSkills(home)...)
		}
		for _, s := range selected {
			actions = append(actions, planAgent(s, home))
		}
		if wantService {
			actions = append(actions, planService(home, bHome))
		} else if !opts.NoAutoStart && !cfg.Service.AutoStart {
			actions = append(actions, setupAction{Agent: "service", Action: "skip autostart", Note: "disabled in config.toml"})
		}
	} else {
		if !opts.NoSkill {
			actions = append(actions, installSkills(home)...)
		}
		for _, s := range selected {
			actions = append(actions, installAgent(s, home))
		}
		if wantService {
			actions = append(actions, installService(home, bHome))
		} else if !opts.NoAutoStart && !cfg.Service.AutoStart {
			actions = append(actions, setupAction{Agent: "service", Action: "skip autostart", Note: "disabled in config (`agentbus config service.autostart true` to enable)"})
		}
	}

	for _, a := range actions {
		if a.Target != "" {
			a.Target = tildeDir(home, a.Target)
		}
		rep.Actions = append(rep.Actions, a)
		if a.Warning != "" {
			rep.Warnings = append(rep.Warnings, a.Warning)
		}
	}
	if !opts.Uninstall && !opts.DryRun {
		self, _ := os.Executable()
		if p, err := lookPathAgentbus(); err != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("`agentbus` is not on PATH (binary: %s); hooks invoke it by name — add that directory to PATH", filepath.Dir(self)))
		} else {
			// the wiring just written is only as new as the build each shell resolves
			rep.Warnings = append(rep.Warnings, staleBuilds(p, self)...)
		}
	}
	return finishSetup(&opts, &rep)
}

// selectAgents resolves --agents / --yes / the interactive prompt into the
// ordered list of agents to act on.
func selectAgents(specs []agentSpec, opts setupOptions) ([]agentSpec, error) {
	if opts.Uninstall && strings.TrimSpace(opts.Agents) == "" {
		return specs, nil // remove everything we know about
	}
	wanted, err := parseAgentSelection(opts.Agents)
	if err != nil {
		return nil, err
	}
	if wanted != nil {
		if len(wanted) == 0 {
			return []agentSpec{}, nil
		}
		var out []agentSpec
		for _, s := range specs {
			if wanted[s.ID] {
				out = append(out, s)
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("no agent matched --agents=%s", opts.Agents)
		}
		return out, nil
	}
	if opts.Yes || opts.DryRun || opts.JSON || !stdinIsTTY() {
		return detectedAgents(specs), nil
	}

	fmt.Println()
	fmt.Println("  Integrate which agents?")
	for i, s := range specs {
		state := "not detected"
		if s.Detected {
			state = s.Method
		}
		if s.Configured {
			state += ", already wired"
		}
		fmt.Printf("    %d) %-12s %s\n", i+1, s.Name, state)
	}
	fmt.Print("\n  Numbers separated by commas, a=all, n=none [default: all detected]: ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "", "a", "all", "y", "yes":
		return detectedAgents(specs), nil
	case "n", "none", "no":
		return []agentSpec{}, nil
	}
	var out []agentSpec
	seen := map[string]bool{}
	for _, field := range strings.Split(line, ",") {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		idx := 0
		if _, err := fmt.Sscanf(field, "%d", &idx); err != nil || idx < 1 || idx > len(specs) {
			return nil, fmt.Errorf("invalid selection %q", field)
		}
		s := specs[idx-1]
		if seen[s.ID] {
			continue
		}
		seen[s.ID] = true
		out = append(out, s)
	}
	return out, nil
}

func detectedAgents(specs []agentSpec) []agentSpec {
	var out []agentSpec
	for _, s := range specs {
		if s.Detected {
			out = append(out, s)
		}
	}
	return out
}

func parseAgentSelection(csv string) (map[string]bool, error) {
	csv = strings.TrimSpace(csv)
	if csv == "" {
		return nil, nil
	}
	known := map[string]bool{"claude": true, "zcode": true, "kimi": true, "dsh": true, "codex": true, "antigravity": true}
	switch strings.ToLower(csv) {
	case "all":
		return known, nil
	case "none":
		return map[string]bool{}, nil
	}
	out := map[string]bool{}
	for _, field := range strings.Split(csv, ",") {
		id := strings.ToLower(strings.TrimSpace(field))
		if id == "agy" {
			id = "antigravity"
		}
		if !known[id] {
			return nil, fmt.Errorf("unknown agent %q (want claude, zcode, kimi, dsh, codex, antigravity, all or none)", field)
		}
		out[id] = true
	}
	return out, nil
}

func stdinIsTTY() bool {
	return isTerminalFile(os.Stdin)
}

func printSetupBanner(specs []agentSpec, opts setupOptions, selected []agentSpec) {
	fmt.Printf("agentbus setup — v%s\n\n", server.Version)
	if opts.Uninstall {
		fmt.Println("  Removing agentbus wiring (bus state and message history are kept).")
		return
	}
	fmt.Println("  Detected:")
	any := false
	for _, s := range specs {
		mark := "  ·"
		detail := "not found"
		if s.Detected {
			mark = "  ✓"
			detail = s.Method + " — " + s.Evidence
			any = true
		}
		if s.Configured {
			detail += "  [already wired]"
		}
		fmt.Printf("%s %-12s %s\n", mark, s.Name, detail)
	}
	if !any {
		fmt.Println("\n  No supported agent detected. The shared skill will still be installed;")
		fmt.Println("  any CLI can call `agentbus` or run `agentbus mcp` (see docs/integrations/generic.md).")
	}
	if len(selected) == 0 {
		fmt.Println("\n  Nothing selected — installing the shared skill only.")
	}
}

func finishSetup(opts *setupOptions, rep *setupReport) int {
	if opts.JSON {
		data, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Println(string(data))
		return 0
	}
	fmt.Println()
	if len(rep.Actions) == 0 {
		fmt.Println("  Nothing to do.")
	} else {
		fmt.Println("  Changes:")
		for _, a := range rep.Actions {
			mark := "  ·"
			if a.Changed {
				mark = "  +"
			}
			target := ""
			if a.Target != "" {
				target = "  " + a.Target
			}
			note := ""
			if a.Note != "" {
				note = " (" + a.Note + ")"
			}
			fmt.Printf("%s %-7s %-24s%s%s\n", mark, a.Agent, a.Action, target, note)
		}
	}
	if len(rep.Warnings) > 0 {
		fmt.Println("\n  Warnings:")
		for _, w := range rep.Warnings {
			fmt.Println("  ! " + w)
		}
	}
	if !opts.Uninstall {
		fmt.Println("\n  Next: start a new agent session, then run `agentbus doctor`.")
		fmt.Println("  Dashboard: run `agentbus status` for the URL.")
		fmt.Println("  Re-run `agentbus setup --yes` after reinstalling or upgrading agentbus.")
	}
	fmt.Println()
	return 0
}

// --- shared skill -----------------------------------------------------------

func skillBytes() []byte {
	data, err := skillFS.ReadFile(skillRelPath)
	if err != nil {
		return nil
	}
	return data
}

func skillTargets(home string) []string {
	targets := []string{filepath.Join(home, ".agents", "skills", "agentbus", "SKILL.md")}
	add := func(dir string) {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			targets = append(targets, filepath.Join(dir, "skills", "agentbus", "SKILL.md"))
		}
	}
	add(claudeConfigDir(home))
	add(kimiCodeHomeDir(home))
	add(filepath.Join(home, ".kimi"))
	add(codexHomeDir(home))
	// ZCode scans ~/.agents/skills, so a second copy would duplicate the
	// catalog entry; deliberately no ~/.zcode/skills copy.
	return targets
}

// --- platform auto-start service --------------------------------------------

func shouldUninstallService(specs, selected []agentSpec) bool {
	if len(selected) == 0 {
		return false
	}
	sel := make(map[string]bool, len(selected))
	for _, s := range selected {
		sel[s.ID] = true
	}
	allSelected := len(specs) > 0
	otherConfigured := false
	for _, s := range specs {
		if !sel[s.ID] {
			allSelected = false
			if s.Configured {
				otherConfigured = true
			}
		}
	}
	return allSelected || !otherConfigured
}

func setupServiceOpts(userHome, bHome string, startNow bool) service.Options {
	return service.Options{
		UserHome: userHome,
		BusHome:  bHome,
		StartNow: startNow && !service.IsSandboxedHome(userHome),
	}
}

func planService(userHome, bHome string) setupAction {
	st := service.Inspect(setupServiceOpts(userHome, bHome, false))
	if !st.Supported {
		return setupAction{Agent: "service", Action: "autostart unsupported", Note: st.Detail}
	}
	return setupAction{
		Agent:   "service",
		Action:  "would install autostart",
		Target:  st.Target,
		Changed: !st.Installed,
		Note:    st.Backend,
	}
}

func installService(userHome, bHome string) setupAction {
	res, err := service.Install(setupServiceOpts(userHome, bHome, true))
	a := setupAction{
		Agent:   "service",
		Action:  "install autostart",
		Target:  res.Target,
		Changed: res.Changed,
		Note:    joinNotes(res.Backend, res.Note),
		Warning: res.Warning,
	}
	if err != nil {
		a.Warning = fmt.Sprintf("autostart service: %v", err)
	}
	return a
}

func planUninstallService(userHome, bHome string) setupAction {
	st := service.Inspect(setupServiceOpts(userHome, bHome, false))
	if !st.Supported {
		return setupAction{Agent: "service", Action: "autostart unsupported", Changed: false}
	}
	return setupAction{
		Agent:   "service",
		Action:  "would remove autostart",
		Target:  st.Target,
		Changed: st.Installed,
		Note:    st.Backend,
	}
}

func uninstallService(userHome, bHome string) setupAction {
	res, err := service.Uninstall(setupServiceOpts(userHome, bHome, false))
	a := setupAction{
		Agent:   "service",
		Action:  "remove autostart",
		Target:  res.Target,
		Changed: res.Changed,
		Note:    joinNotes(res.Backend, res.Note),
		Warning: res.Warning,
	}
	if err != nil {
		a.Warning = fmt.Sprintf("remove autostart service: %v", err)
	}
	return a
}

func installSkills(home string) []setupAction {
	data := skillBytes()
	var out []setupAction
	for _, path := range skillTargets(home) {
		if len(data) == 0 {
			out = append(out, setupAction{Agent: "skill", Action: "embedded skill missing", Target: path, Warning: "the binary was built without the embedded skill"})
			continue
		}
		changed, err := writeIfDifferent(path, data, 0o644)
		a := setupAction{Agent: "skill", Action: "install", Target: path, Changed: changed}
		if err != nil {
			a.Warning = fmt.Sprintf("skill %s: %v", path, err)
		}
		out = append(out, a)
	}
	return out
}

func planSkills(home string) []setupAction {
	var out []setupAction
	for _, path := range skillTargets(home) {
		out = append(out, setupAction{Agent: "skill", Action: "would install", Target: path, Changed: !fileExists(path)})
	}
	return out
}

func uninstallSkillTargets(home string, specs, selected []agentSpec) []string {
	if len(selected) == 0 {
		return nil
	}
	sel := make(map[string]bool, len(selected))
	for _, s := range selected {
		sel[s.ID] = true
	}
	allSelected := len(specs) > 0
	otherConfigured := false
	for _, s := range specs {
		if !sel[s.ID] {
			allSelected = false
			if s.Configured {
				otherConfigured = true
			}
		}
	}
	var targets []string
	if allSelected || !otherConfigured {
		targets = append(targets, filepath.Join(home, ".agents", "skills", "agentbus", "SKILL.md"))
	}
	add := func(dir string) {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			targets = append(targets, filepath.Join(dir, "skills", "agentbus", "SKILL.md"))
		}
	}
	if sel["claude"] {
		add(claudeConfigDir(home))
	}
	if sel["kimi"] {
		add(kimiCodeHomeDir(home))
		add(filepath.Join(home, ".kimi"))
	}
	if sel["codex"] {
		add(codexHomeDir(home))
	}
	return targets
}

func uninstallSkills(home string, specs, selected []agentSpec) []setupAction {
	var out []setupAction
	sharedPath := filepath.Join(home, ".agents", "skills", "agentbus", "SKILL.md")
	removedShared := false
	for _, path := range uninstallSkillTargets(home, specs, selected) {
		dir := filepath.Dir(path)
		if !dirExists(dir) && !fileExists(path) {
			out = append(out, setupAction{Agent: "skill", Action: "remove", Target: dir, Changed: false})
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			out = append(out, setupAction{Agent: "skill", Action: "remove", Target: dir, Warning: fmt.Sprintf("skill %s: %v", dir, err)})
			continue
		}
		if path == sharedPath {
			removedShared = true
		}
		out = append(out, setupAction{Agent: "skill", Action: "remove", Target: dir, Changed: true})
	}
	if removedShared {
		_ = os.Remove(filepath.Join(home, ".agents", "skills"))
	}
	return out
}

// --- per-agent install ------------------------------------------------------

func installAgent(s agentSpec, home string) setupAction {
	switch s.ID {
	case "claude":
		return wireClaude(s, true)
	case "zcode":
		return wireZcode(s, true)
	case "kimi":
		return wireKimi(s, home, true)
	case "dsh":
		return wireDSH(s, home, true)
	case "codex":
		return wireCodex(s, true)
	case "antigravity":
		return wireAntigravity(s, home, true)
	}
	return setupAction{Agent: s.ID, Action: "unknown"}
}

func planAgent(s agentSpec, home string) setupAction {
	switch s.ID {
	case "claude", "zcode", "codex":
		return setupAction{Agent: s.ID, Action: "would merge hooks", Target: s.Config, Changed: !s.Configured}
	case "kimi":
		return setupAction{Agent: s.ID, Action: "would merge hooks + AGENTS.md", Target: s.Config, Changed: !s.Configured}
	case "dsh":
		return setupAction{Agent: s.ID, Action: "would install native plugin", Target: filepath.Join(home, dshPluginDest), Changed: !s.Configured}
	case "antigravity":
		return setupAction{Agent: s.ID, Action: "would install native plugin", Target: filepath.Join(home, agyPluginDest), Changed: !s.Configured}
	}
	return setupAction{Agent: s.ID, Action: "unknown"}
}

func planUninstallSkills(home string, specs, selected []agentSpec) []setupAction {
	var out []setupAction
	for _, path := range uninstallSkillTargets(home, specs, selected) {
		dir := filepath.Dir(path)
		out = append(out, setupAction{Agent: "skill", Action: "would remove", Target: dir, Changed: dirExists(dir) || fileExists(path)})
	}
	return out
}

func planUninstallAgent(s agentSpec, home string) setupAction {
	switch s.ID {
	case "claude", "zcode", "codex":
		return setupAction{Agent: s.ID, Action: "would remove hooks", Target: s.Config, Changed: s.Configured}
	case "kimi":
		return setupAction{Agent: s.ID, Action: "would remove hooks + AGENTS.md", Target: s.Config, Changed: s.Configured}
	case "dsh":
		return setupAction{Agent: s.ID, Action: "would remove plugin", Target: filepath.Join(home, dshPluginDest), Changed: s.Configured}
	case "antigravity":
		return setupAction{Agent: s.ID, Action: "would remove plugin", Target: filepath.Join(home, agyPluginDest), Changed: s.Configured}
	}
	return setupAction{Agent: s.ID, Action: "unknown"}
}

func uninstallAgent(s agentSpec, home string) setupAction {
	switch s.ID {
	case "claude":
		return wireClaude(s, false)
	case "zcode":
		return wireZcode(s, false)
	case "kimi":
		return wireKimi(s, home, false)
	case "dsh":
		return wireDSH(s, home, false)
	case "codex":
		return wireCodex(s, false)
	case "antigravity":
		return wireAntigravity(s, home, false)
	}
	return setupAction{Agent: s.ID, Action: "unknown"}
}

// --- Claude Code / ZCode JSON hooks ----------------------------------------

var claudeHookEvents = []struct {
	Event   string
	Timeout int
}{
	{"SessionStart", 15},
	{"UserPromptSubmit", 5},
	{"PreToolUse", 5},
	{"PostToolUse", 5},
	{"PostToolUseFailure", 5},
	{"PreCompact", 5},
	{"Stop", 5},
	{"StopFailure", 5},
	{"SessionEnd", 5},
}

var zcodeHookEvents = []struct {
	Event   string
	Timeout int
}{
	{"SessionStart", 15000},
	{"UserPromptSubmit", 5000},
	{"PreToolUse", 5000},
	{"PostToolUse", 5000},
	{"PostToolUseFailure", 5000},
	{"Stop", 5000},
}

func wireClaude(s agentSpec, install bool) setupAction {
	a := setupAction{Agent: "claude", Action: map[bool]string{true: "wire hooks", false: "remove hooks"}[install], Target: s.Config}
	cfg, existed, err := readJSONConfig(s.Config)
	if err != nil {
		a.Warning = err.Error()
		return a
	}
	if !existed && !install {
		a.Action, a.Changed = "no hooks file", false
		return a
	}
	hooks, err := hookMap(cfg, "hooks")
	if err != nil {
		a.Warning = fmt.Sprintf("%s: %v", s.Config, err)
		return a
	}
	for _, ev := range claudeHookEvents {
		kept := filterHookEntries(hooks[ev.Event])
		if install {
			kept = append(kept, map[string]any{"hooks": []any{
				map[string]any{"type": "command", "command": agentbusMarker, "timeout": ev.Timeout},
			}})
		}
		if len(kept) == 0 {
			delete(hooks, ev.Event)
		} else {
			hooks[ev.Event] = kept
		}
	}
	changed, err := writeJSONIfChanged(s.Config, cfg, existed)
	if err != nil {
		a.Warning = err.Error()
		return a
	}
	a.Changed = changed
	if changed {
		a.Note = backupNote(s.Config)
	}
	return a
}

func wireZcode(s agentSpec, install bool) setupAction {
	a := setupAction{Agent: "zcode", Action: map[bool]string{true: "wire hooks", false: "remove hooks"}[install], Target: s.Config}
	cfg, existed, err := readJSONConfig(s.Config)
	if err != nil {
		a.Warning = err.Error()
		return a
	}
	if !existed && !install {
		a.Action, a.Changed = "no hooks file", false
		return a
	}
	hooks, err := hookMap(cfg, "hooks")
	if err != nil {
		a.Warning = fmt.Sprintf("%s: %v", s.Config, err)
		return a
	}
	if install {
		hooks["enabled"] = true
	}
	events, err := hookMap(hooks, "events")
	if err != nil {
		a.Warning = fmt.Sprintf("%s: hooks.events: %v", s.Config, err)
		return a
	}
	for _, ev := range zcodeHookEvents {
		kept := filterHookEntries(events[ev.Event])
		if install {
			kept = append(kept, map[string]any{"hooks": []any{
				map[string]any{"type": "command", "command": agentbusMarker, "timeoutMs": ev.Timeout},
			}})
		}
		if len(kept) == 0 {
			delete(events, ev.Event)
		} else {
			events[ev.Event] = kept
		}
	}
	if len(events) == 0 {
		delete(hooks, "events")
	}
	changed, err := writeJSONIfChanged(s.Config, cfg, existed)
	if err != nil {
		a.Warning = err.Error()
		return a
	}
	a.Changed = changed
	if changed {
		a.Note = backupNote(s.Config)
	}
	return a
}

func wireCodex(s agentSpec, install bool) setupAction {
	a := setupAction{Agent: "codex", Action: map[bool]string{true: "wire hooks + async delivery", false: "remove hooks"}[install], Target: s.Config}
	cfg, existed, err := readJSONConfig(s.Config)
	if err != nil {
		a.Warning = err.Error()
		return a
	}
	if !existed && !install {
		a.Action, a.Changed = "no hooks file", false
		return a
	}
	hooks, err := hookMap(cfg, "hooks")
	if err != nil {
		a.Warning = fmt.Sprintf("%s: %v", s.Config, err)
		return a
	}
	prepared := map[string][]any{}
	for _, ev := range []struct {
		name    string
		timeout int
		async   bool
	}{
		{"SessionStart", 15, false},
		{"UserPromptSubmit", 5, false},
		{"UserPromptSubmit", 600, true},
		{"PreToolUse", 5, false},
		{"PostToolUse", 5, false},
		{"Stop", 5, false},
		{"Interrupt", 3, false},
		{"SessionEnd", 3, false},
	} {
		kept, seen := prepared[ev.name]
		if !seen {
			kept = filterHookEntries(hooks[ev.name])
		}
		if install {
			command := agentbusMarker
			if ev.async {
				command += " --async-watch"
			}
			kept = append(kept, map[string]any{"hooks": []any{
				map[string]any{"type": "command", "command": command, "timeout": ev.timeout, "async": ev.async},
			}})
		}
		prepared[ev.name] = kept
	}
	for name, kept := range prepared {
		if len(kept) == 0 {
			delete(hooks, name)
		} else {
			hooks[name] = kept
		}
	}
	changed, err := writeJSONIfChanged(s.Config, cfg, existed)
	if err != nil {
		a.Warning = err.Error()
		return a
	}
	a.Changed = changed
	if install {
		a.Note = "review and trust AgentBus hooks with /hooks"
	}
	if changed {
		a.Note = joinNotes(a.Note, backupNote(s.Config))
	}
	return a
}

func hookMap(parent map[string]any, key string) (map[string]any, error) {
	v, ok := parent[key]
	if !ok || v == nil {
		m := map[string]any{}
		parent[key] = m
		return m, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%q is not an object", key)
	}
	return m, nil
}

// filterHookEntries drops the entries agentbus owns and keeps everything else.
func filterHookEntries(v any) []any {
	arr, _ := v.([]any)
	var kept []any
	for _, e := range arr {
		data, _ := json.Marshal(e)
		if strings.Contains(string(data), agentbusMarker) {
			continue
		}
		kept = append(kept, e)
	}
	return kept
}

func readJSONConfig(path string) (map[string]any, bool, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return map[string]any{}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return map[string]any{}, true, nil
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, true, fmt.Errorf("%s is not valid JSON (%v); fix it or merge the hooks manually", tildeConfig(path), err)
	}
	if cfg == nil {
		cfg = map[string]any{}
	}
	return cfg, true, nil
}

// writeJSONIfChanged compares the serialized result with the original bytes so
// a second `agentbus setup` is a no-op (no rewrite, no backup churn).
func writeJSONIfChanged(path string, cfg map[string]any, existed bool) (bool, error) {
	after, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return false, err
	}
	after = append(after, '\n')
	original, _ := os.ReadFile(path)
	if string(after) == string(original) || (!existed && len(cfg) == 0) {
		return false, nil
	}
	if err := backupOnce(path); err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	mode := fs.FileMode(0o600)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	return true, os.WriteFile(path, after, mode)
}

func backupNote(path string) string {
	if fileExists(path + ".agentbus-bak") {
		return "backup: " + filepath.Base(path) + ".agentbus-bak"
	}
	return ""
}

// backupOnce keeps the original file for recovery; later runs never overwrite
// the first backup.
func backupOnce(path string) error {
	if !fileExists(path) || fileExists(path+".agentbus-bak") {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path+".agentbus-bak", data, st.Mode().Perm())
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func dirExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

func tildeConfig(path string) string {
	if home, err := os.UserHomeDir(); err == nil {
		return tildeDir(home, path)
	}
	return path
}

// --- Kimi Code: TOML hooks + AGENTS.md --------------------------------------

func wireKimi(s agentSpec, home string, install bool) setupAction {
	cfgPath := s.Config
	if _, err := os.Stat(cfgPath); err != nil {
		alt := filepath.Join(home, ".kimi", "config.toml")
		if fileExists(alt) {
			cfgPath = alt
		}
	}
	a := setupAction{Agent: "kimi", Action: map[bool]string{true: "wire hooks", false: "remove hooks"}[install], Target: cfgPath}
	data, err := os.ReadFile(cfgPath)
	existedBefore := err == nil
	if err != nil && !os.IsNotExist(err) {
		a.Warning = err.Error()
		return a
	}
	text, hadBlock := stripKimiBlock(string(data))
	if install {
		// Hooks wired by hand or by a setup that left no markers count as
		// "already wired" but are invisible to stripKimiBlock; adopted into
		// the managed block here, they would otherwise run a second time.
		text = stripLooseKimiHooks(text)
		next := text
		if next != "" && !strings.HasSuffix(next, "\n") {
			next += "\n"
		}
		if next != "" {
			next += "\n"
		}
		next += kimiBlock()
		if next != string(data) {
			if err := writeTextWithBackup(cfgPath, []byte(next), 0o600); err != nil {
				a.Warning = err.Error()
				return a
			}
			a.Changed = true
			a.Note = backupNote(cfgPath)
		}
	} else if !hadBlock {
		// no managed block in this file; AGENTS.md may still need cleanup below
	} else if strings.TrimSpace(text) == "" && existedBefore {
		if err := os.Remove(cfgPath); err != nil {
			a.Warning = err.Error()
			return a
		}
		a.Changed = true
	} else if text != string(data) {
		if err := writeTextWithBackup(cfgPath, []byte(text), 0o600); err != nil {
			a.Warning = err.Error()
			return a
		}
		a.Changed = true
	}

	agentsPath := filepath.Join(kimiCodeHomeDir(home), "AGENTS.md")
	if st, err := os.Stat(filepath.Join(home, ".kimi")); err == nil && st.IsDir() {
		if _, err := os.Stat(kimiCodeHomeDir(home)); os.IsNotExist(err) {
			agentsPath = filepath.Join(home, ".kimi", "AGENTS.md")
		}
	}
	existing, _ := os.ReadFile(agentsPath)
	current := string(existing)
	next := current
	foundBlock := false
	if install {
		next = upsertMarkerBlock(current, "<!-- agentbus:begin -->", "<!-- agentbus:end -->", primerText())
	} else {
		next, foundBlock = stripMarkerBlock(current, "<!-- agentbus:begin -->", "<!-- agentbus:end -->")
	}
	if !install && !foundBlock {
		return a
	}
	if next != current {
		if !install && strings.TrimSpace(next) == "" {
			if err := os.Remove(agentsPath); err != nil && !os.IsNotExist(err) {
				a.Warning = err.Error()
				return a
			}
			a.Changed = true
		} else {
			if err := writeTextWithBackup(agentsPath, []byte(next), 0o644); err != nil {
				a.Warning = err.Error()
				return a
			}
			a.Changed = true
			a.Note = joinNotes(a.Note, "instructions: "+tildeDir(home, agentsPath))
		}
	}
	return a
}

func joinNotes(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

func writeTextWithBackup(path string, data []byte, mode fs.FileMode) error {
	if err := backupOnce(path); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, mode)
}

func kimiBlock() string {
	cmd := agentbusCommand()
	var b strings.Builder
	b.WriteString("# >>> agentbus (managed by `agentbus setup`; remove with `agentbus setup --uninstall`)\n")
	for _, ev := range []struct {
		Event   string
		Timeout int
	}{
		{"SessionStart", 15},
		{"UserPromptSubmit", 5},
		{"TurnStarted", 5},
		// PreToolUse records the command a Bash call is about to run under the
		// session that issued it; on a shared-PID host that is what lets the
		// CLI tell sibling sessions apart (usage audit F4).
		{"PreToolUse", 5},
		{"PostToolUse", 5},
		{"Stop", 5},
		{"StopFailure", 5},
		{"Interrupt", 5},
		{"SessionHeartbeat", 5},
		{"SessionEnd", 5},
	} {
		fmt.Fprintf(&b, "[[hooks]]\nevent = %q\ncommand = %q\ntimeout = %d\n\n", ev.Event, cmd, ev.Timeout)
	}
	b.WriteString("# <<< agentbus\n")
	return b.String()
}

func quoteHookExe(exe string) string {
	if runtime.GOOS == "windows" {
		return `"` + exe + `"`
	}
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + replacer.Replace(exe) + `"`
}

func agentbusCommand() string {
	if _, err := lookPathAgentbus(); err == nil {
		return "agentbus hook"
	}
	if exe, err := os.Executable(); err == nil {
		// Quote the path: hook commands go through a shell, so a path with
		// spaces must stay one word. TOML/JSON escaping is applied by the
		// caller's %q.
		return quoteHookExe(exe) + " hook"
	}
	return "agentbus hook"
}

func stripKimiBlock(text string) (string, bool) {
	lines := strings.Split(text, "\n")
	var out []string
	found := false
	for i := 0; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, "# >>> agentbus") {
			found = true
			for i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "# <<< agentbus") {
				i++
			}
			continue
		}
		// Legacy block written by scripts/install.sh: marker then stanzas to EOF.
		if strings.HasPrefix(t, "# agentbus hooks (managed by agentbus") {
			found = true
			break
		}
		out = append(out, lines[i])
	}
	joined := strings.Join(out, "\n")
	if strings.TrimSpace(joined) == "" {
		return "", found
	}
	return strings.TrimRight(joined, "\n") + "\n", found
}

// stripLooseKimiHooks removes [[hooks]] tables that run the agentbus hook but
// sit outside the managed block, so the block written right after is the only
// copy. Other hook tables, and the comments between tables, are kept.
func stripLooseKimiHooks(text string) string {
	lines := strings.Split(text, "\n")
	var out []string
	for i := 0; i < len(lines); {
		if strings.TrimSpace(lines[i]) != "[[hooks]]" {
			out = append(out, lines[i])
			i++
			continue
		}
		// the table body ends at its first blank line, comment or table header
		j := i + 1
		for j < len(lines) {
			t := strings.TrimSpace(lines[j])
			if t == "" || strings.HasPrefix(t, "[") || strings.HasPrefix(t, "#") {
				break
			}
			j++
		}
		ours := false
		for _, line := range lines[i+1 : j] {
			if key, value, ok := tomlString(line); ok && key == "command" && isAgentbusHookCommand(value) {
				ours = true
			}
		}
		if !ours {
			out = append(out, lines[i:j]...)
			i = j
			continue
		}
		i = j
		for i < len(lines) && strings.TrimSpace(lines[i]) == "" { // drop the gap it left
			i++
		}
	}
	return strings.Join(out, "\n")
}

func kimiConfigHasAgentbus(text string) bool {
	if strings.Contains(text, agentbusMarker) || strings.Contains(text, "# >>> agentbus") {
		return true
	}
	for _, line := range strings.Split(text, "\n") {
		if key, value, ok := tomlString(line); ok && key == "command" && isAgentbusHookCommand(value) {
			return true
		}
	}
	return false
}

func isAgentbusHookCommand(cmd string) bool {
	cmd = strings.TrimSpace(cmd)
	if !strings.HasSuffix(cmd, " hook") {
		return false
	}
	bin := strings.TrimSpace(strings.TrimSuffix(cmd, " hook"))
	bin = strings.Trim(bin, "\"'")
	bin = strings.ToLower(strings.ReplaceAll(bin, "\\", "/"))
	for _, suffix := range []string{"agentbus", "agentbus.exe", "agentbus.cmd", "agentbus.bat"} {
		if bin == suffix || strings.HasSuffix(bin, "/"+suffix) {
			return true
		}
	}
	return false
}

// tomlString reads a `key = "value"` line (double or single quoted).
func tomlString(line string) (key, value string, ok bool) {
	left, right, found := strings.Cut(line, "=")
	if !found {
		return "", "", false
	}
	value = strings.TrimSpace(right)
	if len(value) < 2 || (value[0] != '"' && value[0] != '\'') || value[len(value)-1] != value[0] {
		return "", "", false
	}
	if value[0] == '"' {
		if unquoted, err := strconv.Unquote(value); err == nil {
			return strings.TrimSpace(left), unquoted, true
		}
	}
	return strings.TrimSpace(left), value[1 : len(value)-1], true
}

func upsertMarkerBlock(text, begin, end, body string) string {
	if i := strings.Index(text, begin); i >= 0 {
		if j := strings.Index(text[i:], end); j >= 0 {
			return text[:i] + begin + "\n" + body + end + text[i+j+len(end):]
		}
	}
	sep := ""
	if text != "" && !strings.HasSuffix(text, "\n") {
		sep = "\n"
	}
	if text != "" && !strings.HasSuffix(text, "\n\n") {
		sep += "\n"
	}
	return text + sep + begin + "\n" + body + end + "\n"
}

func stripMarkerBlock(text, begin, end string) (string, bool) {
	i := strings.Index(text, begin)
	if i < 0 {
		return text, false
	}
	j := strings.Index(text[i:], end)
	if j < 0 {
		return text, false
	}
	next := text[:i] + text[i+j+len(end):]
	return strings.TrimRight(next, "\n") + "\n", true
}

// --- Antigravity native plugin ----------------------------------------------

// antigravityPluginDisabled reports whether ~/.gemini/config/config.json
// explicitly disables the agentbus plugin (`"plugins": {"agentbus": {"enabled": false}}`).
func antigravityPluginDisabled(home string) bool {
	data, err := os.ReadFile(filepath.Join(home, ".gemini", "config", "config.json"))
	if err != nil {
		return false
	}
	var cfg struct {
		Plugins map[string]struct {
			Enabled *bool `json:"enabled"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return false
	}
	p, ok := cfg.Plugins["agentbus"]
	return ok && p.Enabled != nil && !*p.Enabled
}

// wireAntigravity installs or removes the native Antigravity plugin bundle.
// Antigravity deduplicates skills by name ("agentbus"), so keeping the synced
// skills/agentbus/SKILL.md inside the plugin produces no duplicate <skills>
// entry alongside ~/.agents/skills/agentbus while keeping standalone / --no-skill
// plugin installs self-contained and valid under `agy plugin validate --strict`.
func wireAntigravity(s agentSpec, home string, install bool) setupAction {
	dest := filepath.Join(home, agyPluginDest)
	a := setupAction{Agent: "antigravity", Action: map[bool]string{true: "install plugin", false: "remove plugin"}[install], Target: dest}
	if !install {
		if _, err := os.Stat(dest); os.IsNotExist(err) {
			a.Action, a.Changed = "no plugin dir", false
			return a
		}
		if err := os.RemoveAll(dest); err != nil {
			a.Warning = err.Error()
			return a
		}
		a.Changed = true
		return a
	}
	changed, err := syncFS(agyPluginFS, agyPluginRel, dest)
	if err != nil {
		a.Warning = fmt.Sprintf("install plugin: %v", err)
		return a
	}
	a.Changed = changed
	if antigravityPluginDisabled(home) {
		a.Note = "plugin is disabled in ~/.gemini/config/config.json; run 'agy plugin enable agentbus' to activate"
	}
	return a
}

// syncFS writes an embedded directory tree idempotently, reporting whether any
// file was created or updated.
func syncFS(fsys fs.FS, root, dest string) (bool, error) {
	anyChanged := false
	err := fs.WalkDir(fsys, root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		changed, err := writeIfDifferent(target, data, 0o644)
		if err != nil {
			return err
		}
		if changed {
			anyChanged = true
		}
		return nil
	})
	return anyChanged, err
}

// --- DSH native plugin ------------------------------------------------------

func wireDSH(s agentSpec, home string, install bool) setupAction {
	dest := filepath.Join(home, dshPluginDest)
	a := setupAction{Agent: "dsh", Action: map[bool]string{true: "install plugin", false: "remove plugin"}[install], Target: dest}
	if !install {
		configured := agentConfigured(s, home)
		extracted := dirExists(dest)
		if !configured && !extracted {
			a.Action, a.Changed = "no plugin installed", false
			return a
		}
		changed := false
		if configured {
			if _, err := exec.LookPath("dsh"); err == nil {
				if out, err := runCommand(120*time.Second, "dsh", "plugin", "--profile", "web", "remove", "dsh-agentbus"); err != nil {
					a.Warning = "dsh plugin remove: " + shortOutput(out, err)
				} else {
					a.Note = "dsh plugin removed"
					changed = true
				}
			}
			// pnpm removes the dependency; the profile's bundle list is ours to clean.
			bundleChanged, warn := setDSHProfileBundle(home, false)
			if bundleChanged {
				changed = true
			}
			if warn != "" && a.Warning == "" {
				a.Warning = warn
			}
		}
		if extracted {
			if err := os.RemoveAll(dest); err != nil {
				a.Warning = err.Error()
				return a
			}
			changed = true
		}
		a.Changed = changed
		return a
	}

	changed, err := syncFS(dshPluginFS, dshPluginRel, dest)
	if err != nil {
		a.Warning = fmt.Sprintf("extract plugin: %v", err)
		return a
	}
	a.Changed = changed
	if dshPluginAlreadyLinked(home, dest) {
		bundleChanged, warn := setDSHProfileBundle(home, true)
		if bundleChanged {
			a.Changed = true
		}
		if warn != "" {
			a.Warning = warn
			return a
		}
		if a.Changed {
			a.Note = "plugin files updated in place (already linked with the web profile)"
		} else {
			a.Note = "already linked with the web profile"
		}
		return a
	}
	if _, err := exec.LookPath("dsh"); err != nil {
		a.Warning = "dsh not on PATH: the plugin was extracted but not registered. Run: dsh plugin --profile web add " + dest
		return a
	}
	out, err := runCommand(180*time.Second, "dsh", "plugin", "--profile", "web", "add", dest)
	if err != nil {
		a.Warning = "could not register the DSH plugin automatically: " + shortOutput(out, err) +
			". Run: dsh plugin --profile web add " + dest + " (see docs/integrations/dsh.md)"
		return a
	}
	a.Changed = true
	if _, warn := setDSHProfileBundle(home, true); warn != "" {
		a.Warning = warn
		return a
	}
	a.Note = "registered with the web profile"
	return a
}

// dshPluginAlreadyLinked reports whether the DSH web profile's package.json
// already links dsh-agentbus to dest and its node_modules entry resolves to
// dest. When true, updating files in dest via syncFS is sufficient and avoids
// re-running `pnpm add` across unrelated profile dependencies.
func dshPluginAlreadyLinked(home, dest string) bool {
	profileDir := filepath.Join(dshHomeDir(home), "profiles", "web")
	data, err := os.ReadFile(filepath.Join(profileDir, "package.json"))
	if err != nil {
		return false
	}
	var pkg struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		return false
	}
	spec := strings.TrimSpace(pkg.Dependencies["dsh-agentbus"])
	if spec == "" {
		return false
	}
	var targetPath string
	switch {
	case strings.HasPrefix(spec, "link:"):
		targetPath = strings.TrimPrefix(spec, "link:")
	case strings.HasPrefix(spec, "file:"):
		targetPath = strings.TrimPrefix(spec, "file:")
	default:
		return false
	}
	if !filepath.IsAbs(targetPath) {
		targetPath = filepath.Join(profileDir, targetPath)
	}
	if !pathutil.Equal(filepath.Clean(targetPath), filepath.Clean(dest)) {
		return false
	}
	modPath := filepath.Join(profileDir, "node_modules", "dsh-agentbus")
	resolvedMod, err := filepath.EvalSymlinks(modPath)
	if err != nil {
		return false
	}
	resolvedDest, err := filepath.EvalSymlinks(dest)
	if err != nil {
		resolvedDest = filepath.Clean(dest)
	}
	return pathutil.Equal(resolvedMod, resolvedDest)
}

// setDSHProfileBundle adds or removes dsh-agentbus from the web profile's
// bundle list. `dsh plugin add` manages package.json dependencies, but the
// bundle list is what the loader actually mounts, so leaving a removed bundle
// behind would break the next DSH boot.
func setDSHProfileBundle(home string, present bool) (bool, string) {
	path := filepath.Join(dshHomeDir(home), "profiles", "web", "package.json")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		if present {
			return false, "DSH profile package.json not found; the plugin may need a manual loader row (see docs/integrations/dsh.md)"
		}
		return false, ""
	}
	if err != nil {
		return false, "DSH profile: " + err.Error()
	}
	var pkg map[string]any
	if err := json.Unmarshal(data, &pkg); err != nil {
		return false, "DSH profile package.json is not valid JSON: " + err.Error()
	}
	changed := false
	dsh, _ := pkg["dsh"].(map[string]any)
	if dsh == nil {
		dsh = map[string]any{}
		if present {
			pkg["dsh"] = dsh
		}
	}
	raw, _ := dsh["profile"].(map[string]any)
	if raw == nil {
		raw = map[string]any{}
		if present {
			dsh["profile"] = raw
		}
	}
	var bundles []any
	if arr, ok := raw["bundles"].([]any); ok {
		bundles = arr
	}
	next := make([]any, 0, len(bundles)+1)
	found := false
	for _, b := range bundles {
		name, _ := b.(string)
		if name == "dsh-agentbus" {
			found = true
			if !present {
				changed = true
				continue
			}
		}
		next = append(next, b)
	}
	if present && !found {
		next = append(next, "dsh-agentbus")
		changed = true
	}
	if !changed {
		return false, ""
	}
	raw["bundles"] = next
	out, err := json.MarshalIndent(pkg, "", "  ")
	if err != nil {
		return false, "DSH profile: " + err.Error()
	}
	out = append(out, '\n')
	if err := backupOnce(path); err != nil {
		return false, "DSH profile backup: " + err.Error()
	}
	mode := fs.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	if err := os.WriteFile(path, out, mode); err != nil {
		return false, "DSH profile: " + err.Error()
	}
	return true, ""
}

func runCommand(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = nil
	cmd.WaitDelay = 2 * time.Second
	configureCommandGroup(cmd)
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return string(out), fmt.Errorf("timed out after %s", timeout)
	}
	return string(out), err
}

func shortOutput(out string, err error) string {
	out = strings.TrimSpace(out)
	if len(out) > 400 {
		out = "..." + out[len(out)-400:]
	}
	if out == "" {
		return err.Error()
	}
	return out
}

// extractFS copies an embedded directory tree to dest, replacing an earlier
// copy so upgrades pick up the new plugin.
func extractFS(fsys fs.FS, root, dest string) error {
	if err := os.RemoveAll(dest); err != nil {
		return err
	}
	return fs.WalkDir(fsys, root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}

// writeIfDifferent avoids touching mtimes when the content already matches.
func writeIfDifferent(path string, data []byte, mode fs.FileMode) (bool, error) {
	if existing, err := os.ReadFile(path); err == nil && string(existing) == string(data) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	return true, os.WriteFile(path, data, mode)
}

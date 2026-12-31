package main

import (
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/windviki/agentbus/internal/bus"
	"github.com/windviki/agentbus/internal/client"
	"github.com/windviki/agentbus/internal/procinfo"
	"github.com/windviki/agentbus/internal/proto"
)

// controlDetectFn defaults to procinfo.Detect and is overridden in tests to
// simulate a standalone human shell when tests run inside an agent harness.
var controlDetectFn = procinfo.Detect

type multiStringFlag []string

func (m *multiStringFlag) String() string { return strings.Join(*m, ",") }
func (m *multiStringFlag) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		if s := strings.TrimSpace(part); s != "" {
			*m = append(*m, s)
		}
	}
	return nil
}

// nativeDeliveryForCLI captures Antigravity's loopback LS address, CSRF token,
// projectId, and agentapi binary hint when an Antigravity tool shell runs a
// session-scoped CLI command, keeping the daemon's in-memory endpoint fresh
// even if hooks did not carry every variable.
func nativeDeliveryForCLI(key string) *proto.Delivery {
	if os.Getenv("AGENTBUS_PUSH") == "0" {
		return nil
	}
	if !agySession(key) {
		return nil
	}
	addr := strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS"))
	token := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN"))
	if addr == "" || token == "" {
		return nil
	}
	return &proto.Delivery{
		Driver:    "antigravity",
		Address:   addr,
		NativeID:  strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONVERSATION_ID")),
		Wake:      wakeMode(),
		ProjectID: strings.TrimSpace(os.Getenv("ANTIGRAVITY_PROJECT_ID")),
		Bin:       strings.TrimSpace(os.Getenv("ANTIGRAVITY_AGENTAPI_EXE")),
		Token:     token,
	}
}

// controlCallerID determines whether a control/spawn CLI invocation is running
// inside an AI agent session (returning its session key so the daemon enforces
// control.allow_peer) or from a standalone human terminal (returning "").
func controlCallerID(explicitSession string) string {
	if s := strings.TrimSpace(explicitSession); s != "" {
		return s
	}
	info := (identityInputs{
		getenv:  os.Getenv,
		detect:  controlDetectFn,
		argv:    os.Args[1:],
		home:    busHome(),
		known:   daemonKnownSessions,
		pending: lookupPendingCommand,
		pidmap:  lookupPidMap,
	}).resolve("")
	return info.key
}

func cmdHalt(args []string) int {
	return cmdControlAction("halt", bus.ControlStop, args)
}

func cmdPause(args []string) int {
	return cmdControlAction("pause", bus.ControlHold, args)
}

func cmdControlAction(cmdName, action string, args []string) int {
	fs := newFlagSet(cmdName)
	reason := fs.String("reason", "", "reason shown to the target session")
	from := fs.String("from", "", "actor name (human default: user)")
	session := fs.String("session", "", "caller session override")
	cancelNow := false
	if action == bus.ControlHold {
		fs.BoolVar(&cancelNow, "cancel", false, "also attempt native mid-turn cancel immediately")
	}
	asJSON := fs.Bool("json", false, "")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	if fs.NArg() < 1 {
		return fail("usage: agentbus %s <target> [--reason \"...\"]", cmdName)
	}
	target := fs.Arg(0)
	if fs.NArg() > 1 && *reason == "" {
		*reason = strings.Join(fs.Args()[1:], " ")
	}
	callerID := controlCallerID(*session)
	resp, err := client.Call(busHome(), true, proto.Request{
		Op:     "control",
		ID:     callerID,
		From:   *from,
		To:     target,
		Action: action,
		Reason: *reason,
		Cancel: cancelNow,
	})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	if *asJSON {
		printJSON(resp)
		return 0
	}
	modeNote := ""
	switch resp.EffectiveMode {
	case "native_cancel":
		modeNote = "cancelled active turn via native host API"
	case "native_cancel+hold":
		modeNote = "cancelled active turn via native host API and armed HOLD"
	case "armed_idle":
		if action == bus.ControlHold {
			modeNote = "armed HOLD (session currently idle/waiting; wakeups suppressed until resumed)"
		} else {
			modeNote = "armed stop (session is currently idle/waiting)"
		}
	default:
		if action == bus.ControlHold {
			modeNote = "armed HOLD at next hook boundary (until `agentbus resume " + resp.Name + "`)"
		} else {
			modeNote = "armed soft-stop at next hook boundary"
		}
	}
	fmt.Printf("[agentbus] %s %s: %s\n", cmdName, resp.Name, modeNote)
	if resp.CancelError != "" {
		fmt.Printf("[agentbus] note: native cancel fell back to hook boundary (%s)\n", resp.CancelError)
	}
	return 0
}

func cmdResume(args []string) int {
	fs := newFlagSet("resume")
	msg := fs.String("message", "", "optional continuation request sent after resuming")
	fs.StringVar(msg, "m", "", "alias for --message")
	from := fs.String("from", "", "actor name (human default: user)")
	session := fs.String("session", "", "caller session override")
	asJSON := fs.Bool("json", false, "")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	if fs.NArg() < 1 {
		return fail("usage: agentbus resume <target> [--message \"...\"]")
	}
	target := fs.Arg(0)
	if fs.NArg() > 1 && *msg == "" {
		*msg = strings.Join(fs.Args()[1:], " ")
	}
	callerID := controlCallerID(*session)
	resp, err := client.Call(busHome(), true, proto.Request{
		Op:     "control",
		ID:     callerID,
		From:   *from,
		To:     target,
		Action: "resume",
		Body:   *msg,
	})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	if *asJSON {
		printJSON(resp)
		return 0
	}
	if resp.EffectiveMode == "already_clear" {
		fmt.Printf("[agentbus] %s was not paused or halted\n", resp.Name)
	} else {
		fmt.Printf("[agentbus] resumed %s\n", resp.Name)
	}
	if resp.MsgID != "" {
		fmt.Printf("[agentbus] queued resume message %s → %s\n", resp.MsgID, resp.Name)
	}
	return 0
}

func cmdSpawn(args []string) int {
	fs := newFlagSet("spawn")
	listHosts := fs.Bool("list", false, "list live hosts and control/spawn capabilities")
	agent := fs.String("agent", "", "target host harness (antigravity|agy, kimi)")
	cwdF := fs.String("cwd", "", "workspace directory")
	projectID := fs.String("project", "", "Antigravity projectId")
	model := fs.String("model", "", "model tier alias or model ID")
	title := fs.String("title", "", "optional conversation/session title")
	var tags multiStringFlag
	fs.Var(&tags, "tag", "optional tag (repeatable)")
	from := fs.String("from", "", "actor name")
	session := fs.String("session", "", "caller session override")
	asJSON := fs.Bool("json", false, "")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}

	if *listHosts {
		resp, err := client.Call(busHome(), true, proto.Request{Op: "hosts"})
		if err != nil {
			return fail("%v", err)
		}
		if !resp.Ok {
			return fail("%s", resp.Error)
		}
		if *asJSON {
			printJSON(resp.Hosts)
			return 0
		}
		printHostsTable(resp.Hosts)
		return 0
	}

	if strings.TrimSpace(*agent) == "" {
		return fail("usage: agentbus spawn --agent antigravity|kimi [--cwd DIR] [--model M] [--title T] [\"prompt\"] (or: agentbus spawn --list)")
	}
	prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))
	cwd := strings.TrimSpace(*cwdF)
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	repo := gitRepo(cwd)

	// Pass caller's live Antigravity/Kimi loopback endpoint if present in env so
	// `agentbus spawn` works even before a session hook has refreshed the daemon.
	var del *proto.Delivery
	switch strings.ToLower(strings.TrimSpace(*agent)) {
	case "antigravity", "agy":
		if addr, tok := strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS")), strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN")); addr != "" && tok != "" {
			del = &proto.Delivery{
				Driver:    "antigravity",
				Address:   addr,
				Token:     tok,
				ProjectID: strings.TrimSpace(os.Getenv("ANTIGRAVITY_PROJECT_ID")),
			}
		}
	case "kimi", "kimi-code", "kimi_code_cli":
		if u, tok := strings.TrimSpace(os.Getenv("AGENTBUS_KIMI_URL")), strings.TrimSpace(os.Getenv("AGENTBUS_KIMI_TOKEN")); u != "" || tok != "" {
			del = &proto.Delivery{Driver: "kimi", Address: u, Token: tok}
		}
	}

	callerID := controlCallerID(*session)
	resp, err := client.Call(busHome(), true, proto.Request{
		Op:        "spawn",
		ID:        callerID,
		From:      *from,
		Agent:     *agent,
		Cwd:       cwd,
		Repo:      repo,
		ProjectID: strings.TrimSpace(*projectID),
		Model:     strings.TrimSpace(*model),
		Title:     strings.TrimSpace(*title),
		Tags:      []string(tags),
		Prompt:    prompt,
		Delivery:  del,
	})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	if *asJSON {
		printJSON(resp.Spawned)
		return 0
	}
	sp := resp.Spawned
	if sp == nil {
		fmt.Println("[agentbus] spawned session")
		return 0
	}
	meta := []string{sp.Agent, "sid:" + sp.NativeID}
	if sp.Title != "" {
		meta = append(meta, fmt.Sprintf("%q", sp.Title))
	}
	if sp.RunState != "" {
		meta = append(meta, sp.RunState)
	}
	fmt.Printf("[agentbus] spawned %s\n", strings.Join(meta, " · "))
	return 0
}

func printHostsTable(hosts []proto.HostCapability) {
	if len(hosts) == 0 {
		fmt.Println("[agentbus] no host capabilities reported")
		return
	}
	w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	fmt.Fprintln(w, "AGENT\tLIVE\tSPAWN\tCANCEL\tWAKE\tSOFT-STOP\tDETAIL")
	yn := func(b bool) string {
		if b {
			return "yes"
		}
		return "-"
	}
	for _, h := range hosts {
		live := "no"
		if h.Available {
			live = "yes"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			h.Agent, live, yn(h.CanSpawn), yn(h.CanCancel), yn(h.CanWake), yn(h.CanSoftStop), h.Detail)
	}
	w.Flush()
}

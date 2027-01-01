// Package proto defines the JSON-lines request/response protocol spoken over
// the agentbus local socket (unix socket or Windows named pipe).
package proto

import "github.com/windviki/agentbus/internal/bus"

// FileOverlap aliases bus.FileOverlap for wire responses from the "touch" op.
type FileOverlap = bus.FileOverlap

// Delegate aliases bus.Delegate for wire requests carrying coordinator worker rosters.
type Delegate = bus.Delegate

// Delivery is the wire form of a native endpoint. Unlike bus.Delivery, Token
// is intentionally serialized so a hook can pass it to the daemon once; the
// bus session and persisted state always omit it.
type Delivery struct {
	Driver    string `json:"driver"`
	Address   string `json:"address,omitempty"`
	NativeID  string `json:"native_id,omitempty"`
	Wake      string `json:"wake,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
	Bin       string `json:"bin,omitempty"`
	Token     string `json:"token,omitempty"`
}

func (d Delivery) Bus() bus.Delivery {
	return bus.Delivery{
		Driver:    d.Driver,
		Address:   d.Address,
		NativeID:  d.NativeID,
		Wake:      d.Wake,
		ProjectID: d.ProjectID,
		Bin:       d.Bin,
		Token:     d.Token,
	}
}

// HostCapability describes a live harness host reachable for control/spawn.
type HostCapability struct {
	Agent       string   `json:"agent"`
	Driver      string   `json:"driver"`
	Available   bool     `json:"available"`
	CanSpawn    bool     `json:"can_spawn"`
	CanCancel   bool     `json:"can_cancel"`
	CanWake     bool     `json:"can_wake"`
	CanSoftStop bool     `json:"can_soft_stop"`
	Detail      string   `json:"detail,omitempty"`
	Projects    []string `json:"projects,omitempty"`
	Workspaces  []string `json:"workspaces,omitempty"`
}

// SpawnResult describes a session created on a live authenticated host.
type SpawnResult struct {
	Agent     string `json:"agent"`
	Driver    string `json:"driver"`
	NativeID  string `json:"native_id"`
	Title     string `json:"title,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
	Cwd       string `json:"cwd,omitempty"`
	RunState  string `json:"run_state,omitempty"`
}

// Request is one client -> daemon call. Session-scoped ops identify the
// caller by ID (the stable session key); senders may also use From directly
// (human "user" case).
type Request struct {
	Op       string `json:"op"`
	ID       string `json:"id,omitempty"`
	Want     string `json:"want,omitempty"`
	Agent    string `json:"agent,omitempty"`
	Cwd      string `json:"cwd,omitempty"`
	Repo     string `json:"repo,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Pid      int    `json:"pid,omitempty"`
	PidStart string `json:"pid_start,omitempty"`
	Status   string `json:"status,omitempty"`
	// State is the activity state a hook reports with a register, poll or
	// state op: "working" inside a turn, "idle" once at the prompt.
	State        string     `json:"state,omitempty"`
	Waiting      bool       `json:"waiting,omitempty"`
	Title        string     `json:"title,omitempty"`
	NativeName   string     `json:"native_name,omitempty"`
	ParentID     string     `json:"parent_id,omitempty"`
	RootID       string     `json:"root_id,omitempty"`
	Depth        int        `json:"depth,omitempty"`
	Group        string     `json:"group,omitempty"`
	Aliases      []string   `json:"aliases,omitempty"`
	Delegates    []Delegate `json:"delegates,omitempty"`
	HasDelegates bool       `json:"has_delegates,omitempty"`
	Delivery     *Delivery  `json:"delivery,omitempty"`
	To           string     `json:"to,omitempty"`
	From         string     `json:"from,omitempty"`
	Body         string     `json:"body,omitempty"`
	Kind         string     `json:"kind,omitempty"`
	ReplyTo      string     `json:"reply_to,omitempty"`
	WaitMs       int        `json:"wait_ms,omitempty"`
	Ack          *bool      `json:"ack,omitempty"`
	WakeOnly     bool       `json:"wake_only,omitempty"`
	WakePolicy   string     `json:"wake_policy,omitempty"`
	ActiveOnly   bool       `json:"active_only,omitempty"`
	Claim        string     `json:"claim,omitempty"`
	Driver       string     `json:"driver,omitempty"`
	Error        string     `json:"error,omitempty"`
	MsgID        string     `json:"msg_id,omitempty"`
	N            int        `json:"n,omitempty"`
	Global       bool       `json:"global,omitempty"`
	WorkingOnly  bool       `json:"working_only,omitempty"`
	Path         string     `json:"path,omitempty"`
	MaxIdleSec   int64      `json:"max_idle_sec,omitempty"`
	Action       string     `json:"action,omitempty"`
	Reason       string     `json:"reason,omitempty"`
	Cancel       bool       `json:"cancel,omitempty"`
	ProjectID    string     `json:"project_id,omitempty"`
	Model        string     `json:"model,omitempty"`
	Tags         []string   `json:"tags,omitempty"`
	Prompt       string     `json:"prompt,omitempty"`
}

// HasMeta reports whether the request carries any session metadata fields.
func (r *Request) HasMeta() bool {
	return r.Title != "" || r.NativeName != "" || r.ParentID != "" || r.RootID != "" ||
		r.Depth > 0 || r.Group != "" || len(r.Aliases) > 0 || r.HasDelegates || len(r.Delegates) > 0
}

// SessionMeta extracts the bus.SessionMeta payload from a wire request.
func (r *Request) SessionMeta() bus.SessionMeta {
	return bus.SessionMeta{
		Title:        r.Title,
		NativeName:   r.NativeName,
		ParentID:     r.ParentID,
		RootID:       r.RootID,
		Group:        r.Group,
		Depth:        r.Depth,
		Aliases:      r.Aliases,
		Delegates:    r.Delegates,
		HasDelegates: r.HasDelegates,
	}
}

// Response is the daemon's answer. Ok=false means Error carries the reason.
type Response struct {
	Ok                bool                   `json:"ok"`
	Error             string                 `json:"error,omitempty"`
	Version           string                 `json:"version,omitempty"`
	Home              string                 `json:"home,omitempty"`
	Uptime            int64                  `json:"uptime,omitempty"`
	Name              string                 `json:"name,omitempty"`
	Peer              string                 `json:"peer,omitempty"`
	RenamedFrom       string                 `json:"renamed_from,omitempty"`
	Agent             string                 `json:"agent,omitempty"`
	MsgID             string                 `json:"msg_id,omitempty"`
	Dup               bool                   `json:"dup,omitempty"`
	Recipients        int                    `json:"recipients,omitempty"`
	Sessions          []bus.Session          `json:"sessions,omitempty"`
	Messages          []bus.Msg              `json:"messages,omitempty"`
	Mine              []bus.Msg              `json:"mine,omitempty"`
	Recent            []bus.Msg              `json:"recent,omitempty"`
	Receipts          map[string]bus.Receipt `json:"receipts,omitempty"`
	WebAddr           string                 `json:"web_addr,omitempty"`
	WebUIDisabled     bool                   `json:"web_ui_disabled,omitempty"`
	Pruned            int                    `json:"pruned,omitempty"`
	Skipped           int                    `json:"skipped,omitempty"`
	Overlaps          []FileOverlap          `json:"overlaps,omitempty"`
	RelayedVia        string                 `json:"relayed_via,omitempty"`
	RelayedTarget     string                 `json:"relayed_target,omitempty"`
	RelayedNativeID   string                 `json:"relayed_native_id,omitempty"`
	TargetState       string                 `json:"target_state,omitempty"`
	TargetAgent       string                 `json:"target_agent,omitempty"`
	TargetCanWake     bool                   `json:"target_can_wake,omitempty"`
	TargetControl     string                 `json:"target_control,omitempty"`
	TargetGone        bool                   `json:"target_gone,omitempty"`
	PushError         string                 `json:"push_error,omitempty"`
	DeliveryWarning   string                 `json:"delivery_warning,omitempty"`
	WorkingRecipients int                    `json:"working_recipients,omitempty"`
	IdleRecipients    int                    `json:"idle_recipients,omitempty"`
	Control           *bus.SessionControl    `json:"control,omitempty"`
	EffectiveMode     string                 `json:"effective_mode,omitempty"`
	CancelError       string                 `json:"cancel_error,omitempty"`
	Hosts             []HostCapability       `json:"hosts,omitempty"`
	Spawned           *SpawnResult           `json:"spawned,omitempty"`
}

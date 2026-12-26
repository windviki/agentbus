package sessionmeta

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func writeFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestParsePbtxtTitle(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "english",
			in:   `title:"Aurora Theme And Read Later Feedback" last_user_view_time:{seconds:1798273060 nanos:250000000}`,
			want: "Aurora Theme And Read Later Feedback",
		},
		{
			name: "utf8_chinese",
			in:   `title:"红楼梦续写 ch092" last_user_view_time:{seconds:1798272363 nanos:912000000}`,
			want: "红楼梦续写 ch092",
		},
		{
			name: "octal_escaped_chinese",
			// UTF-8 bytes of "红楼梦续写" in protobuf text-format octal escapes:
			// 红=e7 ba a2 (\347\272\242), 楼=e6 a5 bc (\346\245\274), 梦=e6 a2 a6 (\346\242\246),
			// 续=e7 bb ad (\347\273\255), 写=e5 86 99 (\345\206\231)
			in:   `title:"\347\272\242\346\245\274\346\242\246\347\273\255\345\206\231 ch092" pinned:false`,
			want: "红楼梦续写 ch092",
		},
		{
			name: "quotes_backslashes_newlines",
			in:   `title:"Fix \"quote\" \\ path\nline2" pinned:true`,
			want: `Fix "quote" \ path` + "\nline2",
		},
		{
			name: "adjacent_string_concatenation",
			in:   "title: \"Hello \" \n \"World\"",
			want: "Hello World",
		},
		{
			name: "skip_comment_nested_and_similar_prefix",
			in: "# title:\"commented\"\n" +
				"subtitle:\"wrong\"\n" +
				"meta:{title:\"nested\"}\n" +
				"other:\"title:\\\"fake\\\"\"\n" +
				"title:\"Real Title\"\n",
			want: "Real Title",
		},
		{
			name: "hex_and_unicode_escapes",
			in:   `title:"\x41\x42 \u4e2d\u6587"`,
			want: "AB 中文",
		},
		{
			name: "corrupt_unterminated",
			in:   `title:"unterminated`,
			want: "",
		},
		{
			name: "empty_file",
			in:   "",
			want: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parsePbtxtTitle(tc.in)
			if got != tc.want {
				t.Fatalf("parsePbtxtTitle() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAntigravityRootAnnotations(t *testing.T) {
	home := t.TempDir()
	appData := filepath.Join(home, ".gemini", "antigravity")

	writeFixture(t, filepath.Join(appData, "annotations", "conv-en.pbtxt"),
		`title:"Aurora Theme And Read Later Feedback" last_user_view_time:{seconds:1}`)
	writeFixture(t, filepath.Join(appData, "annotations", "conv-zh.pbtxt"),
		`title:"Swarm 4.2.6 性能实测分析" pinned:false`)
	writeFixture(t, filepath.Join(appData, "annotations", "conv-octal.pbtxt"),
		`title:"\347\272\242\346\245\274\346\242\246\347\273\255\345\206\231 ch092" last_user_view_time:{seconds:1}`)

	for _, tc := range []struct {
		sid       string
		wantTitle string
	}{
		{"conv-en", "Aurora Theme And Read Later Feedback"},
		{"sid:conv-zh", "Swarm 4.2.6 性能实测分析"},
		{"conv-octal", "红楼梦续写 ch092"},
	} {
		info := Resolve(Input{
			Agent:       "antigravity",
			SessionID:   tc.sid,
			UserHome:    home,
			Env:         envMap(nil),
			DisableHTTP: true,
		})
		if info.Title != tc.wantTitle {
			t.Errorf("sid=%s Title=%q, want %q", tc.sid, info.Title, tc.wantTitle)
		}
		if info.Want != "" {
			t.Errorf("sid=%s root conversation must keep Want empty, got %q", tc.sid, info.Want)
		}
		if info.Depth != 0 {
			t.Errorf("sid=%s Depth=%d, want 0", tc.sid, info.Depth)
		}
		if info.HasDelegates {
			t.Errorf("sid=%s HasDelegates=true, want false", tc.sid)
		}
	}
}

func TestAntigravitySwarmCoordinatorDelegates(t *testing.T) {
	appData := t.TempDir()
	rootID := "coord-1111"

	writeFixture(t, filepath.Join(appData, "annotations", rootID+".pbtxt"),
		`title:"Version Update And Agent Naming Optimization"`)
	writeFixture(t, filepath.Join(appData, "brain", rootID, ".system_generated", "swarm", "members.json"), `{
		"title": "AgentBus Identity Upgrade",
		"members": {
			"coordinator": {
				"conversation_id": "coord-1111",
				"role": "coordinator",
				"phase": "RUNNING",
				"killed": false
			},
			"zeta-worker": {
				"conversation_id": "w-zeta",
				"role": "worker",
				"phase": "WAITING",
				"killed": false
			},
			"aurora-auditor": {
				"conversation_id": "w-aurora",
				"role": "worker",
				"phase": "RUNNING",
				"killed": false
			},
			"dead-worker": {
				"conversation_id": "w-dead",
				"role": "worker",
				"phase": "KILLED",
				"killed": true
			},
			"phase-killed": {
				"conversation_id": "w-phase-killed",
				"role": "worker",
				"phase": "KILLED",
				"killed": false
			}
		}
	}`)

	info := Resolve(Input{
		Agent:       "antigravity",
		SessionID:   "sid:" + rootID,
		Env:         envMap(map[string]string{"ANTIGRAVITY_APP_DATA_DIR": appData}),
		DisableHTTP: true,
	})

	if info.Title != "Version Update And Agent Naming Optimization" {
		t.Fatalf("Title=%q", info.Title)
	}
	if info.Want != "" {
		t.Fatalf("coordinator Want=%q, want empty", info.Want)
	}
	if info.Group != "AgentBus Identity Upgrade" {
		t.Fatalf("Group=%q", info.Group)
	}
	if !info.HasDelegates {
		t.Fatalf("HasDelegates=false, want true")
	}
	wantDelegates := []Delegate{
		{Name: "aurora-auditor", NativeID: "w-aurora", Role: "worker", State: "RUNNING"},
		{Name: "zeta-worker", NativeID: "w-zeta", Role: "worker", State: "WAITING"},
	}
	if !reflect.DeepEqual(info.Delegates, wantDelegates) {
		t.Fatalf("Delegates = %+v, want %+v", info.Delegates, wantDelegates)
	}
}

func TestAntigravitySwarmCoordinatorAllKilledHasDelegatesTrue(t *testing.T) {
	appData := t.TempDir()
	rootID := "coord-empty"
	writeFixture(t, filepath.Join(appData, "brain", rootID, ".system_generated", "swarm", "members.json"), `{
		"title": "Finished Swarm",
		"members": {
			"coordinator": {"conversation_id": "coord-empty", "role": "coordinator", "phase": "RUNNING", "killed": false},
			"done-worker": {"conversation_id": "w-1", "role": "worker", "phase": "KILLED", "killed": true}
		}
	}`)

	info := Resolve(Input{
		Agent:       "antigravity",
		SessionID:   rootID,
		Env:         envMap(map[string]string{"ANTIGRAVITY_APP_DATA_DIR": appData}),
		DisableHTTP: true,
	})
	if !info.HasDelegates {
		t.Fatalf("HasDelegates=false, want true even when all workers are killed")
	}
	if len(info.Delegates) != 0 {
		t.Fatalf("Delegates=%+v, want empty", info.Delegates)
	}
	if info.Group != "Finished Swarm" {
		t.Fatalf("Group=%q", info.Group)
	}
}

func TestAntigravitySubagentAndSwarmWorkerResolution(t *testing.T) {
	appData := t.TempDir()
	rootID := "root-conv-1"

	writeFixture(t, filepath.Join(appData, "brain", rootID, ".system_generated", "swarm", "members.json"), `{
		"title": "Aurora Swarm",
		"members": {
			"coordinator": {"conversation_id": "root-conv-1", "role": "coordinator", "phase": "RUNNING", "killed": false},
			"aurora-auditor": {"conversation_id": "sub-swarm-1", "role": "worker", "phase": "RUNNING", "killed": false}
		}
	}`)
	// Worker present in both members.json and subagents/*.json
	writeFixture(t, filepath.Join(appData, "brain", rootID, ".system_generated", "subagents", "sub-swarm-1.json"),
		`{"conversationId":"sub-swarm-1","subagentDescriptor":{"typeName":"worker","role":"Swarm Worker (aurora-auditor)"},"state":"SUBAGENT_STATE_ALIVE"}`)
	// Swarm Worker role without members.json match
	writeFixture(t, filepath.Join(appData, "brain", rootID, ".system_generated", "subagents", "sub-swarm-fallback.json"),
		`{"conversationId":"sub-swarm-fallback","subagentDescriptor":{"typeName":"worker","role":"Swarm Worker (patch-runner)"},"state":"SUBAGENT_STATE_ALIVE"}`)
	// Judge subagent with descriptive role
	writeFixture(t, filepath.Join(appData, "brain", rootID, ".system_generated", "subagents", "sub-judge-1.json"),
		`{"conversationId":"sub-judge-1","subagentDescriptor":{"typeName":"judge","role":"G2 Blind Judge ch092-A"},"state":"SUBAGENT_STATE_ALIVE"}`)
	// Non-ASCII role falls back to typeName for Want while preserving NativeName
	writeFixture(t, filepath.Join(appData, "brain", rootID, ".system_generated", "subagents", "sub-zh-role.json"),
		`{"conversationId":"sub-zh-role","subagentDescriptor":{"typeName":"judge","role":"盲审裁判"},"state":"SUBAGENT_STATE_ALIVE"}`)
	// Only typeName set
	writeFixture(t, filepath.Join(appData, "brain", rootID, ".system_generated", "subagents", "sub-type-only.json"),
		`{"conversationId":"sub-type-only","subagentDescriptor":{"typeName":"explorer","role":""},"state":"SUBAGENT_STATE_ALIVE"}`)

	env := envMap(map[string]string{
		"ANTIGRAVITY_APP_DATA_DIR":         appData,
		"ANTIGRAVITY_ROOT_CONVERSATION_ID": rootID,
	})

	t.Run("swarm_member_reverse_lookup", func(t *testing.T) {
		info := Resolve(Input{Agent: "antigravity", SessionID: "sub-swarm-1", Env: env, DisableHTTP: true})
		if info.NativeName != "aurora-auditor" || info.Want != "aurora-auditor" {
			t.Fatalf("got NativeName=%q Want=%q", info.NativeName, info.Want)
		}
		if info.Group != "Aurora Swarm" {
			t.Fatalf("Group=%q, want Aurora Swarm", info.Group)
		}
		if info.ParentID != "sid:"+rootID || info.RootID != "sid:"+rootID || info.Depth != 1 {
			t.Fatalf("lineage=%+v", info)
		}
	})

	t.Run("swarm_worker_role_extract", func(t *testing.T) {
		info := Resolve(Input{Agent: "antigravity", SessionID: "sub-swarm-fallback", Env: env, DisableHTTP: true})
		if info.NativeName != "patch-runner" || info.Want != "patch-runner" {
			t.Fatalf("got NativeName=%q Want=%q", info.NativeName, info.Want)
		}
	})

	t.Run("judge_role", func(t *testing.T) {
		info := Resolve(Input{Agent: "antigravity", SessionID: "sub-judge-1", Env: env, DisableHTTP: true})
		if info.NativeName != "G2 Blind Judge ch092-A" || info.Want != "G2 Blind Judge ch092-A" {
			t.Fatalf("got NativeName=%q Want=%q", info.NativeName, info.Want)
		}
		if info.ParentID != "sid:"+rootID || info.Depth != 1 {
			t.Fatalf("lineage=%+v", info)
		}
	})

	t.Run("non_ascii_role_falls_back_to_typeName_for_want", func(t *testing.T) {
		info := Resolve(Input{Agent: "antigravity", SessionID: "sub-zh-role", Env: env, DisableHTTP: true})
		if info.NativeName != "盲审裁判" {
			t.Fatalf("NativeName=%q, want 盲审裁判", info.NativeName)
		}
		if info.Want != "judge" {
			t.Fatalf("Want=%q, want judge", info.Want)
		}
	})

	t.Run("typeName_only", func(t *testing.T) {
		info := Resolve(Input{Agent: "antigravity", SessionID: "sub-type-only", Env: env, DisableHTTP: true})
		if info.NativeName != "explorer" || info.Want != "explorer" {
			t.Fatalf("got NativeName=%q Want=%q", info.NativeName, info.Want)
		}
	})
}

func TestAntigravityLoopbackHTTPGetConversation(t *testing.T) {
	// Ensure HTTP_PROXY cannot hijack loopback requests.
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("ALL_PROXY", "http://127.0.0.1:1")

	appData := t.TempDir()
	rootID := "http-root-1"
	parentID := "http-parent-1"
	childID := "http-child-1"

	writeFixture(t, filepath.Join(appData, "brain", rootID, ".system_generated", "swarm", "members.json"), `{
		"title": "HTTP Swarm",
		"members": {
			"coordinator": {"conversation_id": "http-root-1", "role": "coordinator", "phase": "RUNNING"},
			"helper-bot": {"conversation_id": "http-child-1", "role": "worker", "phase": "RUNNING"}
		}
	}`)

	var gotToken, gotProto, gotConvID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/product.v1.ConversationService/GetConversation" {
			http.NotFound(w, r)
			return
		}
		gotToken = r.Header.Get("x-antigravity-csrf-token")
		gotProto = r.Header.Get("Connect-Protocol-Version")
		var req struct {
			ConversationID string `json:"conversationId"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotConvID = req.ConversationID

		w.Header().Set("Content-Type", "application/json")
		switch req.ConversationID {
		case childID:
			_, _ = w.Write([]byte(`{
				"id": "http-child-1",
				"metadata": {"parentConversationId": "http-parent-1", "rootConversationId": "http-root-1"},
				"annotations": {"title": "Helper Conversation"},
				"state": {"summary": "Do not use this long summary"}
			}`))
		case "root-summary-only":
			// Wrapped in {"conversation": ...} and only has state.summary (empty annotations.title)
			_, _ = w.Write([]byte(`{
				"conversation": {
					"id": "root-summary-only",
					"metadata": {},
					"annotations": {"title": ""},
					"state": {"summary": "300 char prompt summary that must not become Title"}
				}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	addr := srv.Listener.Addr().String()
	env := envMap(map[string]string{
		"ANTIGRAVITY_APP_DATA_DIR": appData,
		"ANTIGRAVITY_LS_ADDRESS":   addr,
		"ANTIGRAVITY_CSRF_TOKEN":   "secret-csrf-123",
	})

	info := Resolve(Input{
		Agent:     "antigravity",
		SessionID: childID,
		Env:       env,
	})
	if gotToken != "secret-csrf-123" || gotProto != "1" || gotConvID != childID {
		t.Fatalf("unexpected HTTP headers/body: token=%q proto=%q convID=%q", gotToken, gotProto, gotConvID)
	}
	if info.Title != "Helper Conversation" {
		t.Fatalf("Title=%q, want Helper Conversation", info.Title)
	}
	if info.ParentID != "sid:"+parentID || info.RootID != "sid:"+rootID || info.Depth != 2 {
		t.Fatalf("lineage=%+v", info)
	}
	if info.NativeName != "helper-bot" || info.Want != "helper-bot" || info.Group != "HTTP Swarm" {
		t.Fatalf("worker info=%+v", info)
	}

	// Verify state.summary is NOT used when annotations.title is empty.
	summaryOnly := Resolve(Input{
		Agent:     "antigravity",
		SessionID: "root-summary-only",
		Env:       env,
	})
	if summaryOnly.Title != "" {
		t.Fatalf("Title=%q, want empty (must not use state.summary)", summaryOnly.Title)
	}
	if summaryOnly.Want != "" {
		t.Fatalf("Want=%q, want empty", summaryOnly.Want)
	}

	// Verify DisableHTTP skips HTTP call.
	offline := Resolve(Input{
		Agent:       "antigravity",
		SessionID:   childID,
		Env:         env,
		DisableHTTP: true,
	})
	if offline.Title != "" {
		t.Fatalf("DisableHTTP should not fetch HTTP title, got %q", offline.Title)
	}

	// Verify non-loopback addresses are rejected without making network requests.
	if _, ok := loopbackEndpoint("example.com:8080", "/product.v1.ConversationService/GetConversation"); ok {
		t.Fatalf("non-loopback endpoint must be rejected")
	}

	// Verify slow server respects bounded 150ms timeout and fails open.
	unblock := make(chan struct{})
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-unblock:
		case <-r.Context().Done():
		}
	}))
	defer func() {
		close(unblock)
		slowSrv.Close()
	}()
	start := time.Now()
	timedOut := Resolve(Input{
		Agent:     "antigravity",
		SessionID: "slow-conv",
		Env: envMap(map[string]string{
			"ANTIGRAVITY_APP_DATA_DIR": appData,
			"ANTIGRAVITY_LS_ADDRESS":   slowSrv.Listener.Addr().String(),
			"ANTIGRAVITY_CSRF_TOKEN":   "tok",
		}),
	})
	elapsed := time.Since(start)
	if timedOut.Title != "" {
		t.Fatalf("expected fail-open empty Title on timeout, got %q", timedOut.Title)
	}
	if elapsed > 400*time.Millisecond {
		t.Fatalf("HTTP timeout took too long: %v", elapsed)
	}
}

func TestAntigravityBoundedBrainScan(t *testing.T) {
	t.Run("bounded_to_30_newest_subagent_parents", func(t *testing.T) {
		appData := t.TempDir()
		brainDir := filepath.Join(appData, "brain")

		// Create 35 parent directories that all have .system_generated/subagents/
		// with distinct subagents/ mtimes; put sub-recent in newest and sub-old in
		// oldest (rank #35, beyond the 30-dir bound).
		baseTime := time.Now().Add(-2 * time.Hour)
		for i := 0; i < 35; i++ {
			dir := filepath.Join(brainDir, fmt.Sprintf("parent-%02d", i))
			subDir := filepath.Join(dir, ".system_generated", "subagents")
			if err := os.MkdirAll(subDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if i == 34 {
				writeFixture(t, filepath.Join(subDir, "sub-recent.json"),
					`{"conversationId":"sub-recent","subagentDescriptor":{"typeName":"judge","role":"Recent Judge"},"state":"SUBAGENT_STATE_ALIVE"}`)
			}
			if i == 0 {
				writeFixture(t, filepath.Join(subDir, "sub-too-old.json"),
					`{"conversationId":"sub-too-old","subagentDescriptor":{"typeName":"judge","role":"Old Judge"},"state":"SUBAGENT_STATE_ALIVE"}`)
			}
			mt := baseTime.Add(time.Duration(i) * time.Minute)
			if err := os.Chtimes(subDir, mt, mt); err != nil {
				t.Fatal(err)
			}
		}

		env := envMap(map[string]string{"ANTIGRAVITY_APP_DATA_DIR": appData})

		found := Resolve(Input{Agent: "antigravity", SessionID: "sub-recent", Env: env, DisableHTTP: true})
		if found.ParentID != "sid:parent-34" || found.RootID != "sid:parent-34" || found.Depth != 1 {
			t.Fatalf("recent scan lineage=%+v", found)
		}
		if found.NativeName != "Recent Judge" || found.Want != "Recent Judge" {
			t.Fatalf("recent scan identity=%+v", found)
		}

		skipped := Resolve(Input{Agent: "antigravity", SessionID: "sub-too-old", Env: env, DisableHTTP: true})
		if skipped.ParentID != "" || skipped.NativeName != "" {
			t.Fatalf("scan should be bounded to 30 newest parent dirs, unexpectedly found %+v", skipped)
		}
	})

	t.Run("older_parent_not_shadowed_by_40_newer_subagent_dirs", func(t *testing.T) {
		appData := t.TempDir()
		brainDir := filepath.Join(appData, "brain")
		oldTime := time.Now().Add(-3 * time.Hour)

		parentDir := filepath.Join(brainDir, "parent-root")
		subDir := filepath.Join(parentDir, ".system_generated", "subagents")
		writeFixture(t, filepath.Join(subDir, "sub-shadowed.json"),
			`{"conversationId":"sub-shadowed","subagentDescriptor":{"typeName":"judge","role":"G2 Blind Judge ch092-A"},"state":"SUBAGENT_STATE_ALIVE"}`)
		// Give brain/parent-root an old mtime (simulating Linux where creating a file in subagents/ does not bump brain/<parent>).
		if err := os.Chtimes(parentDir, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}

		// Create 45 newer leaf subagent dirs in brain/ (no .system_generated/subagents/).
		for i := 0; i < 45; i++ {
			leaf := filepath.Join(brainDir, fmt.Sprintf("leaf-subagent-%02d", i))
			if err := os.MkdirAll(leaf, 0o755); err != nil {
				t.Fatal(err)
			}
			mt := time.Now().Add(-time.Duration(45-i) * time.Second)
			if err := os.Chtimes(leaf, mt, mt); err != nil {
				t.Fatal(err)
			}
		}

		env := envMap(map[string]string{"ANTIGRAVITY_APP_DATA_DIR": appData})
		got := Resolve(Input{Agent: "antigravity", SessionID: "sub-shadowed", Env: env, DisableHTTP: true})
		if got.ParentID != "sid:parent-root" || got.RootID != "sid:parent-root" || got.Depth != 1 {
			t.Fatalf("shadowed subagent lineage=%+v, want parent-root", got)
		}
		if got.NativeName != "G2 Blind Judge ch092-A" || got.Want != "G2 Blind Judge ch092-A" {
			t.Fatalf("shadowed subagent identity=%+v", got)
		}
	})

	t.Run("annotations_pbtxt_fast_path_finds_subagent_despite_brain_clutter", func(t *testing.T) {
		appData := t.TempDir()
		brainDir := filepath.Join(appData, "brain")

		// Create 35 other parent dirs with newer subagents/ mtimes (and no annotations).
		now := time.Now()
		for i := 0; i < 35; i++ {
			subDir := filepath.Join(brainDir, fmt.Sprintf("other-parent-%02d", i), ".system_generated", "subagents")
			if err := os.MkdirAll(subDir, 0o755); err != nil {
				t.Fatal(err)
			}
			mt := now.Add(-time.Duration(i) * time.Second)
			if err := os.Chtimes(subDir, mt, mt); err != nil {
				t.Fatal(err)
			}
		}

		// Target root has a recent annotations/<root>.pbtxt, even with an older subagents/ mtime.
		rootID := "annotated-root"
		writeFixture(t, filepath.Join(appData, "annotations", rootID+".pbtxt"), `title:"Active Root"`)
		subDir := filepath.Join(brainDir, rootID, ".system_generated", "subagents")
		writeFixture(t, filepath.Join(subDir, "sub-via-ann.json"),
			`{"conversationId":"sub-via-ann","subagentDescriptor":{"typeName":"worker","role":"Swarm Worker (aurora-auditor)"},"state":"SUBAGENT_STATE_ALIVE"}`)
		old := now.Add(-4 * time.Hour)
		if err := os.Chtimes(subDir, old, old); err != nil {
			t.Fatal(err)
		}

		env := envMap(map[string]string{"ANTIGRAVITY_APP_DATA_DIR": appData})
		got := Resolve(Input{Agent: "antigravity", SessionID: "sub-via-ann", Env: env, DisableHTTP: true})
		if got.ParentID != "sid:"+rootID || got.NativeName != "aurora-auditor" || got.Want != "aurora-auditor" {
			t.Fatalf("annotations fast path failed: %+v", got)
		}
	})
}

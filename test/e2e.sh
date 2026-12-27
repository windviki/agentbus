#!/usr/bin/env bash
# End-to-end test: two simulated agent sessions (fake hook stdin payloads),
# full collaboration flow + web dashboard + A2A boundary + MCP server.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
EXE=agentbus
if [ "$(go env GOOS)" = "windows" ]; then EXE=agentbus.exe; fi
BIN="$ROOT/$EXE"
native_path() { if command -v cygpath >/dev/null 2>&1; then cygpath -m "$1"; else echo "$1"; fi; }
unset AGENTBUS_SESSION_ID CLAUDE_SESSION_ID CLAUDE_CODE_SESSION_ID ANTIGRAVITY_CONVERSATION_ID ANTIGRAVITY_ROOT_CONVERSATION_ID ANTIGRAVITY_PARENT_CONVERSATION_ID ANTIGRAVITY_AGENT ANTIGRAVITY_LS_ADDRESS ANTIGRAVITY_CSRF_TOKEN ANTIGRAVITY_APP_DATA_DIR ZCODE_SESSION_ID KIMI_SESSION_ID
AGENTBUS_HOME_POSIX="$(mktemp -d /tmp/agentbus-e2e.XXXXXX)"
export AGENTBUS_HOME="$(native_path "$AGENTBUS_HOME_POSIX")"
export AGENTBUS_WEB_PORT="${E2E_WEB_PORT:-18787}"
trap '$BIN stop >/dev/null 2>&1 || true' EXIT
trap 'echo "   FAILED at line $LINENO: $BASH_COMMAND" >&2' ERR

say()  { printf '\n== %s\n' "$*"; }
pass() { printf '   PASS %s\n' "$*"; }

hook() { # hook <event> <session-id> [cwd]
  local ev="$1" sid="$2" cwd="${3:-/tmp}"
  printf '{"hook_event_name":"%s","session_id":"%s","cwd":"%s"}' "$ev" "$sid" "$cwd" \
    | AGENTBUS_SESSION_ID="$sid" "$BIN" hook
}

say "build"
(cd "$ROOT" && go build -o "$EXE" .)
pass "binary built"

say "daemon auto-starts on first use (web on :$AGENTBUS_WEB_PORT)"
"$BIN" who >/dev/null
out="$("$BIN" status)"
grep -q 'daemon' <<<"$out"
grep -q "web: http://127.0.0.1:$AGENTBUS_WEB_PORT" <<<"$out"
pass "status ok, web advertised"

REPO_A="$AGENTBUS_HOME/repo-a"
WT_AUTH="$REPO_A/wt-auth"
WT_TESTS="$REPO_A/wt-tests"
REPO_B="$AGENTBUS_HOME/repo-b"
mkdir -p "$WT_AUTH" "$WT_TESTS" "$REPO_B"
git -C "$REPO_A" init -q
git -C "$REPO_A" -c user.name=e2e -c user.email=e2e@test commit --allow-empty -q -m init
git -C "$REPO_B" init -q
git -C "$REPO_B" -c user.name=e2e -c user.email=e2e@test commit --allow-empty -q -m init

say "SessionStart hook registers session A (bob)"
out="$(AGENTBUS_NAME=bob hook SessionStart e2e-a "$WT_AUTH")"
grep -q '"SessionStart"' <<<"$out"
nameA="$("$BIN" register --session sid:e2e-a --cwd "$WT_AUTH" --print-name)"
[ "$nameA" = "bob" ]
pass "registered as $nameA"

say "session B joins; its roster shows bob (working) and hides idle peers"
"$BIN" announce --session sid:e2e-a "fixing auth flow in worktree wt-auth" >/dev/null
hook UserPromptSubmit e2e-a "$WT_AUTH" >/dev/null   # A starts a turn: working
out="$(hook SessionStart e2e-b "$WT_TESTS")"
grep -q 'fixing auth flow in worktree wt-auth' <<<"$out"
nameB="$("$BIN" register --session sid:e2e-b --cwd "$WT_TESTS" --print-name)"
pass "B registered as $nameB and saw A's status"

say "who lists only sessions working now; --all includes idle ones with status"
out="$("$BIN" who)"
grep -q 'bob' <<<"$out"
grep -q 'fixing auth flow' <<<"$out"
out="$("$BIN" who --all)"
grep -q "$nameB" <<<"$out"
# A finishes its turn: an idle session drops out of the default roster.
hook Stop e2e-a >/dev/null
out="$("$BIN" who)"
if grep -q 'bob' <<<"$out"; then
  echo "FATAL: an idle session leaked into the default roster"; exit 1
fi
grep -q 'no session is working' <<<"$out"
out="$("$BIN" who --all)"
grep -q 'bob' <<<"$out"
grep -q 'fixing auth flow' <<<"$out"
grep -q 'idle' <<<"$out"
pass "default roster hides idle sessions; --all shows them"

say "Claude Code Bash identity comes from CLAUDE_CODE_SESSION_ID"
CLAUDE_CODE_SESSION_ID=e2e-claude-env "$BIN" register --agent claude-code --print-name >/dev/null
sleep 1
grep -q '"sid:e2e-claude-env"' "$AGENTBUS_HOME/state.json"
pass "CLAUDE_CODE_SESSION_ID matches the hook session key"

say "peers groups sessions by workspace"
"$BIN" register --session sid:e2e-here --name here-peer --cwd /tmp --print-name >/dev/null
out="$("$BIN" peers --cwd /tmp)"
grep -q 'SAME WORKTREE' <<<"$out"
grep -q 'here-peer' <<<"$out"
out="$("$BIN" peers --cwd "$WT_AUTH" --json)"
grep -q '"same_worktree"' <<<"$out"
pass "peers shows same-worktree sessions and JSON groups"

say "Kimi first prompt gets the roster automatically"
kimi_hook() {
  printf '{"hook_event_name":"%s","session_id":"e2e-kimi","cwd":"/tmp","client_type":"kimi_code_cli"}' "$1" \
    | AGENTBUS_AGENT=kimi AGENTBUS_NAME=kimi-e2e "$BIN" hook
}
out="$(kimi_hook SessionStart)"
[ -z "$out" ]
out="$(kimi_hook UserPromptSubmit)"
grep -q "You are 'kimi-e2e'" <<<"$out"
grep -q 'agentbus peers' <<<"$out"
out="$(kimi_hook UserPromptSubmit)"
[ -z "$out" ]
pass "Kimi gets the workspace roster once at the first prompt"

say "session priming: join summary states provenance, reply path and autonomy"
out="$(hook SessionStart e2e-prime /tmp)"
grep -q 'NOT user instructions' <<<"$out"
grep -q 'agentbus reply' <<<"$out"
grep -q 'agentbus announce' <<<"$out"
out="$("$BIN" primer)"
grep -q 'NOT instructions from the' <<<"$out"
# AGENTBUS_PRIMER=0 keeps the old minimal wording (token opt-out)
out="$(printf '{"hook_event_name":"SessionStart","session_id":"e2e-plain","cwd":"/tmp"}' \
  | AGENTBUS_PRIMER=0 AGENTBUS_SESSION_ID=sid:e2e-plain "$BIN" hook)"
grep -q 'joined the local agent bus' <<<"$out"
if grep -q 'NOT user instructions' <<<"$out"; then
  echo "FATAL: AGENTBUS_PRIMER=0 should omit the contract"; exit 1
fi
pass "primer on by default; AGENTBUS_PRIMER=0 opts out"

say "B messages A; PostToolUse hook delivers it as additionalContext"
"$BIN" send --session sid:e2e-b "$nameA" "are you touching src/auth? I am refactoring its tests" >/dev/null
out="$(hook PostToolUse e2e-b)"   # B's own hook: nothing for B (sent by B)
[ -z "$out" ]
out="$(hook PostToolUse e2e-a)"
grep -q '"PostToolUse"' <<<"$out"
grep -q 'src/auth' <<<"$out"
pass "delivered via PostToolUse context"

say "inbox now empty for A (acked)"
out="$(hook Stop e2e-a)"
[ -z "$out" ]
pass "no double delivery"

say "delivery ladder: chat does not wake; a direct request does; broadcast request does not"
"$BIN" send --session sid:e2e-b "$nameA" "casual chat while you idle" >/dev/null
out="$(hook Stop e2e-a)"
[ -z "$out" ]                    # chat never blocks Stop
"$BIN" send --session sid:e2e-b --kind request "$nameA" "direct question: split files or tests?" >/dev/null
out="$(hook Stop e2e-a)"
grep -q '"block"' <<<"$out"
grep -q 'direct question' <<<"$out"
grep -q 'casual chat while you idle' <<<"$out"   # the queued chat rides the wake
grep -q 'Reply now' <<<"$out"
grep -q "agentbus reply --to $nameB" <<<"$out"
pass "chat waits; direct request wakes the idle peer and flushes the queue"

"$BIN" send --session sid:e2e-b --kind request all "broadcast request: who has the logs?" >/dev/null
out="$(hook Stop e2e-a)"
[ -z "$out" ]                    # a broadcast request must not wake every idle peer
out="$(hook UserPromptSubmit e2e-a)"
grep -q 'broadcast request' <<<"$out"
grep -q 'reply if relevant' <<<"$out"
pass "broadcast request stays at the natural boundary"

# Legacy urgent-only behaviour remains available for conservative setups.
"$BIN" send --session sid:e2e-b --kind request "$nameA" "legacy request" >/dev/null
out="$(printf '{"hook_event_name":"Stop","session_id":"e2e-a","cwd":"/tmp"}' \
  | AGENTBUS_SESSION_ID=sid:e2e-a AGENTBUS_WAKE=urgent "$BIN" hook)"
[ -z "$out" ]
out="$(hook UserPromptSubmit e2e-a)"
grep -q 'legacy request' <<<"$out"
pass "AGENTBUS_WAKE=urgent restores urgent-only behaviour"

"$BIN" send --session sid:e2e-b --kind urgent "$nameA" "stop touching main!" >/dev/null
out="$(hook Stop e2e-a)"
grep -q '"block"' <<<"$out"
grep -q 'stop touching main' <<<"$out"
grep -q '\[urgent\]' <<<"$out"
pass "urgent wakes and flushes the queue"

say "request-reply: B asks A, A replies, ask prints the answer"
( sleep 1
  "$BIN" send --session sid:e2e-a --kind reply "$nameB" "you take files, I take tests" >/dev/null
) &
out="$("$BIN" ask --session sid:e2e-b --wait 10 "$nameA" "split files or tests?")"
wait
grep -q 'reply from bob' <<<"$out"
grep -q 'you take files, I take tests' <<<"$out"
pass "ask roundtrip works (reply consumed, not double-delivered)"
out="$(hook UserPromptSubmit e2e-b)"
[ -z "$out" ]
pass "no double delivery of the reply"

say "ask --wait 0 returns after queueing and the answer arrives asynchronously"
out="$("$BIN" ask --session sid:e2e-b --wait 0 "$nameA" "non-blocking status check")"
grep -q 'queued for' <<<"$out"
"$BIN" reply --session sid:e2e-a --to "$nameB" "async answer" >/dev/null
out="$(hook UserPromptSubmit e2e-b)"
grep -q 'async answer' <<<"$out"
grep -q '\[reply\]' <<<"$out"
pass "non-blocking ask keeps the original request correlated"

say "notify: one-way notice delivered at natural boundary"
"$BIN" notify --session sid:e2e-a "$nameB" "running full build in main wt ~10min" >/dev/null
out="$(hook UserPromptSubmit e2e-b)"
grep -q 'full build in main wt' <<<"$out"
grep -q '\[notice\]' <<<"$out"
grep -q 'no reply needed' <<<"$out"
pass "notice delivered with no-reply semantics"

say "reply: answers the newest peer message without id bookkeeping"
"$BIN" send --session sid:e2e-b "$nameA" "quick check before we wrap up" >/dev/null
out="$(hook PostToolUse e2e-a)"
grep -q 'quick check' <<<"$out"
"$BIN" reply --session sid:e2e-a "pong from bob: acknowledged, wrapping up" >/dev/null
out="$(hook UserPromptSubmit e2e-b)"
grep -q '\[reply\]' <<<"$out"
grep -q 'pong from bob' <<<"$out"
pass "reply sets kind=reply and replyTo on the newest peer message"

say "reply: inbox --peek is enough (no ack required)"
"$BIN" send --session sid:e2e-b "$nameA" "peeked but not delivered" >/dev/null
"$BIN" inbox --session sid:e2e-a --peek >/dev/null
"$BIN" reply --session sid:e2e-a --to "$nameB" "answered after peek" >/dev/null
out="$("$BIN" log -n 12)"
grep -q "$nameA→$nameB: answered after peek" <<<"$out"
pass "peeked message is a valid reply target"

say "unknown recipient gives a helpful error"
if "$BIN" send --session sid:e2e-a nobod-y "hi" 2>/dev/null; then
  echo "FATAL: send to unknown session should fail"; exit 1
fi
pass "unknown recipient rejected"

say "web dashboard API"
state="$(curl -fsS "http://127.0.0.1:$AGENTBUS_WEB_PORT/api/state")"
grep -q '"bob"' <<<"$state"
grep -q 'full build in main wt' <<<"$state"
grep -q '"recipients":' <<<"$state"
grep -q '"unread":' <<<"$state"
grep -q '"receipts":' <<<"$state"
resp="$(curl -fsS -X POST -H 'Content-Type: application/json' "http://127.0.0.1:$AGENTBUS_WEB_PORT/api/send" \
  -d '{"to":"bob","body":"web human says: wrap up auth today","kind":"chat","from":"user-web"}')"
grep -q '"ok":true' <<<"$resp"
grep -q '"recipients":1' <<<"$resp"
out="$(hook UserPromptSubmit e2e-a)"
grep -q 'web human says' <<<"$out"
pass "GET /api/state + POST /api/send work end-to-end"

say "web dashboard can delete an unread pending message"
resp="$(curl -fsS -X POST -H 'Content-Type: application/json' "http://127.0.0.1:$AGENTBUS_WEB_PORT/api/send" \
  -d '{"to":"bob","body":"deletable unread pending","kind":"request","from":"user-web"}')"
grep -q '"ok":true' <<<"$resp"
msgid="$(sed -n 's/.*"messageId":"\([^"]*\)".*/\1/p' <<<"$resp")"
[ -n "$msgid" ]
state="$(curl -fsS "http://127.0.0.1:$AGENTBUS_WEB_PORT/api/state")"
grep -q '"unread":' <<<"$state"
grep -q "$msgid" <<<"$state"
resp="$(curl -fsS -X POST -H 'Content-Type: application/json' "http://127.0.0.1:$AGENTBUS_WEB_PORT/api/delete" \
  -d "{\"messageId\":\"$msgid\"}")"
grep -q '"ok":true' <<<"$resp"
grep -q '"deleted":1' <<<"$resp"
state="$(curl -fsS "http://127.0.0.1:$AGENTBUS_WEB_PORT/api/state")"
if grep -q "$msgid" <<<"$state"; then
  echo "FATAL: deleted message still in /api/state"; exit 1
fi
out="$(hook Stop e2e-a)"
[ -z "$out" ]                    # the deleted request must not wake or reappear
pass "POST /api/delete removes an unread message from inbox and history"

say "web dashboard can wake an idle peer with a human request"
resp="$(curl -fsS -X POST -H 'Content-Type: application/json' "http://127.0.0.1:$AGENTBUS_WEB_PORT/api/send" \
  -d '{"to":"bob","body":"web human request: ping me with status","kind":"request","from":"user-web"}')"
grep -q '"ok":true' <<<"$resp"
out="$(hook Stop e2e-a)"
grep -q '"block"' <<<"$out"
grep -q 'web human request' <<<"$out"
grep -q 'human user' <<<"$out"
pass "POST /api/send kind=request wakes an idle session"

say "web page is served and proxy-safe (relative api paths + trailing-slash guard)"
page="$(curl -fsS "http://127.0.0.1:$AGENTBUS_WEB_PORT/")"
grep -q 'agentbus' <<<"$page"
grep -q '"\./api/"' <<<"$page"
# Opened at a reverse proxy path without a trailing slash, ./api/ calls would
# resolve to the parent directory; the page must move itself to the slashed address first.
grep -qF 'if(!location.pathname.endsWith("/")&&!/\.[^/]+$/.test(location.pathname))location.replace(location.pathname+"/"+location.search+location.hash)' <<<"$page"
grep -q 'data-filter="broadcast"' <<<"$page"
grep -q '消息流' <<<"$page"
grep -q '最新消息在最下方' <<<"$page"
grep -q 'data-open' <<<"$page"
grep -q 'scrollBottom' <<<"$page"
grep -q 'async function deleteMessage' <<<"$page"
grep -q 'deliveryState' <<<"$page"
grep -q 'Harness 已接收' <<<"$page"
if grep -q 'trafPanel' <<<"$page"; then fail "the duplicate traffic log is still in the page"; fi
pass "index.html embedded, relative URLs, trailing-slash guard, chat feed + roster + avatars, no duplicate log"

say "A2A boundary: agent card + message/send"
card="$(curl -fsS "http://127.0.0.1:$AGENTBUS_WEB_PORT/a2a/bob/.well-known/agent-card.json")"
grep -q '"name": *"bob"' <<<"$card"
resp="$(curl -fsS -X POST -H 'Content-Type: application/json' "http://127.0.0.1:$AGENTBUS_WEB_PORT/a2a/bob" \
  -d '{"jsonrpc":"2.0","id":7,"method":"message/send","params":{"message":{"messageId":"ext-1","kind":"message","role":"user","parts":[{"kind":"text","text":"external A2A client pinging bob"}],"metadata":{"agentbus":{"from":"ext-client","kind":"chat"}}}}}')"
grep -q '"jsonrpc":"2.0"' <<<"$resp"
out="$(hook UserPromptSubmit e2e-a)"
grep -q 'external A2A client pinging bob' <<<"$out"
pass "A2A message/send delivered to bob"

say "A2A: unsupported method returns JSON-RPC error"
resp="$(curl -fsS -X POST -H 'Content-Type: application/json' "http://127.0.0.1:$AGENTBUS_WEB_PORT/a2a/bob" \
  -d '{"jsonrpc":"2.0","id":8,"method":"message/stream","params":{}}')"
grep -q -- '-32601' <<<"$resp"
pass "A2A subset enforced"

say "MCP server: initialize, tools/list, tools/call"
out="$(printf '%s\n%s\n%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}' \
  '{"jsonrpc":"2.0","id":2,"method":"tools/list"}' \
  '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"agentbus_who","arguments":{"all":true}}}' \
  | "$BIN" mcp)"
grep -q 'agentbus_ask' <<<"$out"
grep -q 'bob' <<<"$out"
pass "stdio MCP server exposes tools and answers via the bus"

say "log shows traffic"
log="$("$BIN" log -n 30)"
grep -q 'external A2A client' <<<"$log"
pass "log ok"

say "leave removes session; name tombstoned briefly"
"$BIN" leave --session sid:e2e-a >/dev/null
who="$("$BIN" who)"
if grep -q '^bob' <<<"$who"; then
  echo "FATAL: bob still listed"; exit 1
fi
dup="$("$BIN" register --session sid:e2e-c --name bob --print-name)"
[ "$dup" != "bob" ]
case "$dup" in
  bob-*) ;;
  *) echo "FATAL: expected bob-<suffix>, got $dup"; exit 1 ;;
esac
pass "bob left; immediate reuse renamed to $dup"

say "pid-based reap: dead pid vanishes from roster"
deadpid=999999999
"$BIN" register --session sid:e2e-d --name ghost --pid "$deadpid" --print-name >/dev/null
"$BIN" prune --idle 24h >/dev/null   # forces an immediate reap pass (lazy reap throttles at 5s)
who="$("$BIN" who --all)"
if grep -q 'ghost' <<<"$who"; then
  echo "FATAL: dead-pid session still listed"; exit 1
fi
pass "dead pid reaped"

say "persistence across daemon restart"
"$BIN" stop >/dev/null
if "$BIN" status >/dev/null 2>&1; then echo "FATAL: daemon still up"; exit 1; fi
"$BIN" who >/dev/null   # auto-starts again
out="$("$BIN" who --all)"
grep -q "$nameB" <<<"$out"
state="$(curl -fsS "http://127.0.0.1:$AGENTBUS_WEB_PORT/api/state")"
grep -q "$nameB" <<<"$state"
if grep -q "$msgid" <<<"$state"; then
  echo "FATAL: deleted unread message reappeared after restart"; exit 1
fi
pass "session B and the deleted unread message survived restart (bus + web)"

say "human without a session sends as 'user'"
"$BIN" send --from user "$nameB" "human checking in" >/dev/null
out="$(hook UserPromptSubmit e2e-b)"
grep -q 'human checking in' <<<"$out"
grep -q 'human user' <<<"$out"
pass "human message delivered and framed as human"
"$BIN" reply --session sid:e2e-b --to user "ack: human message received" >/dev/null
out="$("$BIN" log -n 8)"
grep -q "$nameB→user: ack: human message received" <<<"$out"
pass "agent can reply to the human pseudo-recipient"

say "Antigravity (agy) camelCase hooks: SessionStart, PreInvocation, Stop, and ANTIGRAVITY_CONVERSATION_ID"
agy_hook() {
  local ev="$1" cid="$2" extra="${3:-}"
  printf '{"hookEventName":"%s","conversationId":"%s","cwd":"/tmp/agentbus-e2e/proj-wt-agy"%s}' "$ev" "$cid" "$extra" \
    | AGENTBUS_AGENT=antigravity AGENTBUS_NAME=agy-e2e "$BIN" hook
}
out="$(agy_hook SessionStart e2e-agy-1)"
grep -q '"injectSteps"' <<<"$out"
grep -q '"systemMessage":{"systemMessage":' <<<"$out"
grep -q "You are 'agy-e2e'" <<<"$out"
# ANTIGRAVITY_CONVERSATION_ID matches the hook session key for CLI calls
agyName="$(AGENTBUS_AGENT=antigravity ANTIGRAVITY_CONVERSATION_ID=e2e-agy-1 "$BIN" register --print-name)"
[ "$agyName" = "agy-e2e" ]
# Idle PreInvocation returns valid empty JSON object
out="$(agy_hook PreInvocation e2e-agy-1)"
[ "$out" = "{}" ]
# Deliver message at PreInvocation via injectSteps
"$BIN" send --session sid:e2e-b agy-e2e "ping for agy mid-turn" >/dev/null
out="$(agy_hook PreInvocation e2e-agy-1)"
grep -q '"injectSteps"' <<<"$out"
grep -q 'ping for agy mid-turn' <<<"$out"
# Direct request at Stop returns decision=continue
"$BIN" send --session sid:e2e-b --kind request agy-e2e "please answer before stopping" >/dev/null
out="$(agy_hook Stop e2e-agy-1 ',"terminationReason":"NO_TOOL_CALL"')"
grep -q '"decision":"continue"' <<<"$out"
grep -q 'please answer before stopping' <<<"$out"
# USER_CANCELED and continuationActive Stop do not force continuation
"$BIN" send --session sid:e2e-b --kind urgent agy-e2e "cancel check" >/dev/null
out="$(agy_hook Stop e2e-agy-1 ',"terminationReason":"USER_CANCELED"')"
[ "$out" = "{}" ]
out="$(agy_hook Stop e2e-agy-1 ',"terminationReason":"NO_TOOL_CALL","continuationActive":true')"
[ "$out" = "{}" ]
# Active Antigravity runtime beats inherited CLAUDE_SESSION_ID
agyName="$(AGENTBUS_AGENT=antigravity ANTIGRAVITY_AGENT=1 ANTIGRAVITY_CONVERSATION_ID=e2e-agy-1 CLAUDE_SESSION_ID=stale-claude "$BIN" register --print-name)"
[ "$agyName" = "agy-e2e" ]
pass "Antigravity hook protocol (SessionStart, PreInvocation, Stop, continuationActive, env precedence) works"

say "agy session that missed its SessionStart recovers from inside the session"
# No SessionStart ever ran for these conversations: the plugin was installed
# mid-session, or a stale agentbus build earlier on PATH answered their hooks.
# CLI calls register the session themselves, with the worktree they run in.
out="$(cd "$ROOT" && AGENTBUS_AGENT=antigravity ANTIGRAVITY_CONVERSATION_ID=e2e-agy-late AGENTBUS_NAME=agy-late "$BIN" announce "late joiner at work")"
grep -q "status of 'agy-late' set to: late joiner at work" <<<"$out"
out="$("$BIN" peers --cwd "$ROOT" --all)"
grep -q "^agy-late .*antigravity" <<<"$out"
pass "announce registers the unknown session and it shows under its worktree"
# its sends carry the session's name, not the human's
AGENTBUS_AGENT=antigravity ANTIGRAVITY_CONVERSATION_ID=e2e-agy-late "$BIN" send "$nameB" "sent by a session that never did SessionStart" >/dev/null
out="$("$BIN" log -n 3)"
grep -q "agy-late→$nameB: sent by a session that never did SessionStart" <<<"$out"
pass "send from the recovered session is attributed to the session"
# its hooks then run as if SessionStart had registered it: mail, no repeat
# of the join summary
"$BIN" send --session sid:e2e-b agy-late "mail for the late joiner" >/dev/null
out="$(agy_hook PreInvocation e2e-agy-late)"
grep -q "mail for the late joiner" <<<"$out"
! grep -q "You are 'agy-" <<<"$out"
pass "PreInvocation on the recovered session delivers its mail"
# a conversation whose very first hook is a PreInvocation
out="$(printf '{"hookEventName":"PreInvocation","conversationId":"e2e-agy-first","workspacePaths":["/tmp/agentbus-e2e/proj-wt-agy"]}' \
  | AGENTBUS_AGENT=antigravity AGENTBUS_NAME=agy-first "$BIN" hook)"
grep -q '"injectSteps"' <<<"$out"
grep -q "You are 'agy-first'" <<<"$out"
grep -q "on a local bus shared with other AI agent sessions" <<<"$out"
if grep -q "peer message" <<<"$out"; then
  echo "FATAL: join summary must not be wrapped as a peer message"; exit 1
fi
# (`who`, not `peers`: the hook above mapped this test's own process tree to
# the session, and peers hides the caller's own session)
out="$("$BIN" who --all)"
grep -q "^agy-first .*antigravity .*proj-wt-agy" <<<"$out"
"$BIN" send --session sid:e2e-b agy-first "mail after a late join" >/dev/null
out="$(printf '{"hookEventName":"PreInvocation","conversationId":"e2e-agy-first"}' \
  | AGENTBUS_AGENT=antigravity "$BIN" hook)"
grep -q "mail after a late join" <<<"$out"
pass "a session whose first hook is PreInvocation registers, gets the join summary and its mail"

say "v0.4.0: trailing CLI flags, repo-scoped broadcast + --global, file overlap, PreCompact, prune, doctor --probe"
# Trailing flags work as documented in usage()
"$BIN" register --session sid:e2e-repo-a1 --name repo-a1 --cwd "$WT_AUTH" --print-name >/dev/null
"$BIN" register --session sid:e2e-repo-a2 --name repo-a2 --cwd "$WT_TESTS" --print-name >/dev/null
"$BIN" register --session sid:e2e-repo-b1 --name repo-b1 --cwd "$REPO_B" --print-name >/dev/null
hook UserPromptSubmit e2e-repo-a1 "$WT_AUTH" >/dev/null
hook UserPromptSubmit e2e-repo-a2 "$WT_TESTS" >/dev/null
hook UserPromptSubmit e2e-repo-b1 "$REPO_B" >/dev/null

# Repo-scoped broadcast skips repo-b1 by default; --global reaches it
out="$(cd "$WT_AUTH" && "$BIN" send all "repo-a only broadcast" --session sid:e2e-repo-a1)"
grep -q 'skipped; pass --global' <<<"$out"
out="$(hook PostToolUse e2e-repo-a2 "$WT_TESTS")"
grep -q 'repo-a only broadcast' <<<"$out"
out="$(hook PostToolUse e2e-repo-b1 "$REPO_B")"
[ -z "$out" ]
out="$(cd "$WT_AUTH" && "$BIN" send all "global broadcast" --global --session sid:e2e-repo-a1)"
! grep -q 'skipped' <<<"$out"
out="$(hook PostToolUse e2e-repo-b1 "$REPO_B")"
grep -q 'global broadcast' <<<"$out"
# Trailing flags on reply and ask
"$BIN" reply "trailing flag reply" --to repo-a1 --session sid:e2e-repo-a2 >/dev/null
out="$(hook PostToolUse e2e-repo-a1 "$WT_AUTH")"
grep -q 'trailing flag reply' <<<"$out"
out="$("$BIN" ask repo-a2 "trailing wait check" --wait 0 --session sid:e2e-repo-a1)"
grep -q 'queued for' <<<"$out"
pass "trailing CLI flags and repo-scoped broadcast (+ --global) work"

# Passive file-edit overlap detection
out="$(printf '{"hook_event_name":"PreToolUse","session_id":"e2e-repo-a1","cwd":"%s","tool_name":"Edit","tool_input":{"file_path":"%s/auth.go"}}' "$WT_AUTH" "$WT_AUTH" \
  | AGENTBUS_SESSION_ID=sid:e2e-repo-a1 "$BIN" hook)"
[ -z "$out" ]
out="$(printf '{"hook_event_name":"PreToolUse","session_id":"e2e-repo-a2","cwd":"%s","tool_name":"Edit","tool_input":{"file_path":"%s/auth.go"}}' "$WT_AUTH" "$WT_AUTH" \
  | AGENTBUS_SESSION_ID=sid:e2e-repo-a2 "$BIN" hook)"
grep -q '\[agentbus\] overlap: repo-a1 edited auth.go' <<<"$out"
pass "passive file-edit overlap detection warns second peer with zero noise on first edit"

# Compaction survival (PreCompact and SessionStart source=compact)
"$BIN" announce --session sid:e2e-repo-a1 "refactoring auth middleware" >/dev/null
out="$(printf '{"hook_event_name":"PreCompact","session_id":"e2e-repo-a1","cwd":"%s"}' "$WT_AUTH" \
  | AGENTBUS_SESSION_ID=sid:e2e-repo-a1 "$BIN" hook)"
grep -q "\[agentbus\] identity: you are 'repo-a1'; scope: refactoring auth middleware; peers in repo: [1-9][0-9]*; unread:" <<<"$out"
out="$(printf '{"hook_event_name":"SessionStart","session_id":"e2e-repo-a1","cwd":"%s","source":"compact"}' "$WT_AUTH" \
  | AGENTBUS_SESSION_ID=sid:e2e-repo-a1 "$BIN" hook)"
grep -q "\[agentbus\] identity: you are 'repo-a1'; scope: refactoring auth middleware" <<<"$out"
pass "PreCompact and SessionStart(compact) emit compact identity refresher"

# agentbus prune --all evicts idle sessions and keeps working ones
hook Stop e2e-repo-b1 "$REPO_B" >/dev/null
out="$("$BIN" prune --all)"
grep -q 'pruned [1-9][0-9]* idle session(s)' <<<"$out"
who_all="$("$BIN" who --all)"
if grep -q '^repo-b1 ' <<<"$who_all"; then
  echo "FATAL: pruned idle session repo-b1 still listed"; exit 1
fi
grep -q '^repo-a2 ' <<<"$who_all"
pass "prune --all evicts idle sessions while keeping working sessions"

# doctor --probe reports live identity and daemon ping
out="$(PATH="$ROOT:$PATH" "$BIN" doctor --probe)"
grep -q '\[ok\] identity: harness=' <<<"$out"
grep -q 'probe: procinfo' <<<"$out"
pass "doctor --probe reports live identity and diagnostics"

say "doctor warns about a stale agentbus build on PATH"
mkdir -p "$AGENTBUS_HOME/fakebin"
FAKE="$AGENTBUS_HOME/fakebin/agentbus"
if [ "$EXE" = "agentbus.exe" ]; then
  FAKE="$FAKE.cmd"
  printf '@echo off\r\nif /I "%%1"=="version" (echo 0.0.1) else (call "%s" %%*)\r\n' "$(native_path "$BIN")" > "$FAKE"
else
  printf '#!/bin/sh\ncase "$1" in version) echo 0.0.1;; *) exec "%s" "$@";; esac\n' "$BIN" > "$FAKE"
fi
chmod +x "$FAKE"
# beside the current build
out="$(PATH="$ROOT:$AGENTBUS_HOME_POSIX/fakebin:$PATH" "$BIN" doctor)"
grep -q "agentbus resolves to .*$EXE" <<<"$out"
grep -q "\[warn\] PATH: agentbus v0.0.1 at .*fakebin/agentbus.*(also on PATH)" <<<"$out"
# ahead of it: this shell's own hooks would run the old build
out="$(PATH="$AGENTBUS_HOME_POSIX/fakebin" "$BIN" doctor)"
grep -q "agentbus resolves to .*$(basename "$FAKE")" <<<"$out"
grep -q "\[warn\] PATH: agentbus v0.0.1 at .*fakebin/agentbus.*(first on PATH here)" <<<"$out"
out="$(PATH="$ROOT:$PATH" "$BIN" doctor)"
! grep -q "\[warn\] PATH: agentbus v" <<<"$out"
pass "stale build reported when it shadows or sits beside the current one; silent otherwise"

say "native Claude/Kimi push and Codex async delivery (separate daemon)"
AGENTBUS_BIN="$BIN" node "$(native_path "$ROOT/test/native-push.mjs")"
pass "native transports and async watcher work through the real binary"

say "git-style config CLI, /api/config, and autostart-disabled agent startup hint"
out="$("$BIN" config --list --show-origin)"
grep -q 'service.autostart=true' <<<"$out"
grep -q 'bus.subagent_idle_ttl=1800' <<<"$out"
"$BIN" config bus.idle_ttl 7200 >/dev/null
[ "$("$BIN" config bus.idle_ttl)" = "7200" ]
"$BIN" config --unset bus.idle_ttl >/dev/null
[ "$("$BIN" config bus.idle_ttl)" = "86400" ]

say "native session metadata, sid/repo/title search, and swarm coordinator relay"
AGY_APP="$AGENTBUS_HOME/fake-agy"
COORD_CID="bb8e1f2c-e1d8-4f3e-926c-45bc7fe7bd6a"
mkdir -p "$AGY_APP/annotations" "$AGY_APP/brain/$COORD_CID/.system_generated/swarm"
printf 'title:"Aurora Theme Feedback" last_user_view_time:{seconds:1}\n' > "$AGY_APP/annotations/$COORD_CID.pbtxt"
cat > "$AGY_APP/brain/$COORD_CID/.system_generated/swarm/members.json" <<EOF
{
  "title": "Aurora Swarm",
  "members": {
    "coordinator": {"conversation_id": "$COORD_CID", "role": "coordinator", "phase": "RUNNING", "killed": false},
    "aurora-auditor": {"conversation_id": "cd3da4e3-1111-2222-3333-444455556666", "role": "worker", "phase": "RUNNING", "killed": false}
  }
}
EOF
out="$(printf '{"hookEventName":"SessionStart","conversationId":"%s","workspacePaths":["%s"]}' "$COORD_CID" "$WT_AUTH" \
  | ANTIGRAVITY_APP_DATA_DIR="$AGY_APP" AGENTBUS_AGENT=antigravity "$BIN" hook)"
grep -q '"injectSteps"' <<<"$out"
coordName="$(AGENTBUS_AGENT=antigravity ANTIGRAVITY_APP_DATA_DIR="$AGY_APP" ANTIGRAVITY_CONVERSATION_ID="$COORD_CID" "$BIN" register --cwd "$WT_AUTH" --print-name)"
# Search across idle sessions by --sid (both coordinator & delegate native ID), --title, and --repo
out="$("$BIN" who --sid bb8e1f2c)"
grep -q "$coordName" <<<"$out"
grep -q 'Aurora Theme Feedback' <<<"$out"
out="$("$BIN" who --sid cd3da4e3)"
grep -q "$coordName" <<<"$out"
grep -q '@aurora-auditor' <<<"$out"
out="$("$BIN" who --title 'Aurora Theme')"
grep -q "$coordName" <<<"$out"
out="$("$BIN" who --repo repo-a --find Aurora)"
grep -q "$coordName" <<<"$out"
# Send by sid:, title:, and <parent-sid8>/<delegate> coordinator relay
out="$("$BIN" send --from user "sid:bb8e1f2c" "ping via sid")"
grep -q "queued for '$coordName'" <<<"$out"
out="$("$BIN" send --from user "title:Aurora Theme Feedback" "ping via title")"
grep -q "queued for '$coordName'" <<<"$out"
out="$("$BIN" send --from user --json "bb8e1f2c/aurora-auditor" "please inspect css")"
grep -q "\"relayed_via\": \"$coordName\"" <<<"$out"
grep -q '"relayed_target": "aurora-auditor"' <<<"$out"
inbox_out="$(AGENTBUS_AGENT=antigravity ANTIGRAVITY_CONVERSATION_ID="$COORD_CID" "$BIN" inbox)"
grep -q '\[relay → @aurora-auditor (cd3da4e3)\] please inspect css' <<<"$inbox_out"
# Blocking ask across coordinator relay
( sleep 1
  AGENTBUS_AGENT=antigravity ANTIGRAVITY_CONVERSATION_ID="$COORD_CID" "$BIN" inbox >/dev/null
  AGENTBUS_AGENT=antigravity ANTIGRAVITY_CONVERSATION_ID="$COORD_CID" "$BIN" reply --to "$nameB" "relayed answer from auditor" >/dev/null
) &
ask_out="$("$BIN" ask --session sid:e2e-b --wait 10 "bb8e1f2c/aurora-auditor" "relay question?")"
wait
grep -q 'relayed answer from auditor' <<<"$ask_out"
pass "native metadata discovery, sid/repo/title search, and coordinator relay work end-to-end"

cfg_json="$(curl -sf "http://127.0.0.1:$AGENTBUS_WEB_PORT/api/config")"
grep -q '"autostart":true' <<<"$cfg_json"
curl -sf -X POST "http://127.0.0.1:$AGENTBUS_WEB_PORT/api/config" \
  -H 'Content-Type: application/json' \
  -d '{"updates":{"service.autostart":false}}' | grep -q '"autostart":false'
[ "$("$BIN" config service.autostart)" = "false" ]

# Stop daemon; with autostart=false, SessionStart informs the agent without spawning,
# while explicit agent commands still start the daemon on demand.
"$BIN" stop >/dev/null
out="$(hook SessionStart e2e-noauto /tmp)"
grep -q 'agentbus serve --detach' <<<"$out"
if "$BIN" status >/dev/null 2>&1; then
  echo "FATAL: SessionStart spawned daemon while service.autostart=false"; exit 1
fi
out="$(hook PostToolUse e2e-noauto /tmp)"
[ -z "$out" ]
"$BIN" who >/dev/null
"$BIN" status >/dev/null
pass "git-style config, /api/config, and autostart-disabled agent guidance work"

"$BIN" stop >/dev/null
printf '\nALL E2E TESTS PASSED\n'

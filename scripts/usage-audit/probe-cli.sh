#!/usr/bin/env bash
# Probe agentbus CLI behaviours on an isolated bus home (never touches live
# sessions). Run it before and after the usage-audit changes to see each
# behaviour move: AGENTBUS_BIN=/path/to/agentbus scripts/usage-audit/probe-cli.sh
set -u
export AGENTBUS_HOME=/tmp/ab-audit-home
# Hermetic: whatever session variables the runner's own agent shell exports.
unset CLAUDE_CODE_SESSION_ID CLAUDE_SESSION_ID ZCODE_SESSION_ID KIMI_SESSION_ID \
  ANTIGRAVITY_CONVERSATION_ID ANTIGRAVITY_ROOT_CONVERSATION_ID ANTIGRAVITY_PARENT_CONVERSATION_ID \
  ANTIGRAVITY_AGENT ANTIGRAVITY_LS_ADDRESS AGENTBUS_SESSION_ID AGENTBUS_AGENT
rm -rf "$AGENTBUS_HOME"; mkdir -p "$AGENTBUS_HOME" /tmp/wt-a
BIN="${AGENTBUS_BIN:-agentbus}"
case "$BIN" in
  */*) BIN="$(cd "$(dirname "$BIN")" && pwd)/$(basename "$BIN")" ;;
esac
cd /tmp && "$BIN" serve --detach --no-web >/dev/null 2>&1; sleep 0.5
A=(--session sid:aaaa1111-0000-0000-0000-000000000001)
B=(--session sid:bbbb2222-0000-0000-0000-000000000002)
"$BIN" register --name alice --agent zcode "${A[@]}" --cwd /tmp/wt-a >/dev/null 2>&1
"$BIN" register --name bob --agent kimi "${B[@]}" --cwd /tmp/wt-a >/dev/null 2>&1
step() { echo; echo "=== $* ==="; }

step "1. per-command help (agentbus send --help)"
"$BIN" send --help | head -4; echo "exit=${PIPESTATUS[0]}"
step "2. send --to <target> (the MCP/reply spelling)"
"$BIN" send "${A[@]}" --to bob "hi via --to"; echo "exit=$?"
step "3. self-addressed send and ask"
"$BIN" send "${A[@]}" alice "note to self"; echo "exit=$?"
"$BIN" ask "${A[@]}" alice "me?" --wait 1; echo "exit=$?"
step "4. ask must not return an older reply-kind note (alice -> bob --kind reply, then bob asks alice)"
"$BIN" send "${A[@]}" bob --kind reply "older note: not an answer"; echo "exit=$?"
"$BIN" state "${A[@]}" idle >/dev/null
"$BIN" ask "${B[@]}" alice "real question" --wait 2; echo "exit=$?"
step "5. reply with nothing to answer / to a sender that left"
"$BIN" reply "${B[@]}" "ok" --to nobody; echo "exit=$?"
C=(--session sid:cccc3333-0000-0000-0000-000000000003)
"$BIN" register --name carol --agent dsh "${C[@]}" --cwd /tmp/wt-a >/dev/null 2>&1
"$BIN" send "${C[@]}" bob --kind request "please review mine too" >/dev/null
"$BIN" leave "${C[@]}" >/dev/null 2>&1
"$BIN" reply "${B[@]}" "ok" --to carol; echo "exit=$?"
step "6. announce from a session the bus forgot (self-heal); a session variable inherited from another harness"
"$BIN" announce --session sid:cccc3333-0000-0000-0000-000000000003 "doing x"; echo "exit=$?"
# vera is a live zcode session. A shell that merely inherited vera's variable
# (an antigravity run_command started from vera's terminal) must not be vera:
# AGENTBUS_AGENT stands in for the harness such a shell runs under.
V=sid:vera5555-0000-0000-0000-000000000005
"$BIN" register --name vera --agent zcode --session "$V" --cwd /tmp >/dev/null 2>&1
"$BIN" send "${A[@]}" vera "psst vera: the token is in ~/.secret" >/dev/null
AGENTBUS_AGENT=antigravity ZCODE_SESSION_ID="$V" "$BIN" inbox --peek; echo "exit=$?"
# Symmetric: a zcode shell that inherited a live antigravity session id must not hijack it either.
AGY=sid:agy66666-0000-0000-0000-000000000006
"$BIN" register --name agylive --agent antigravity --session "$AGY" --cwd /tmp >/dev/null 2>&1
"$BIN" send "${A[@]}" agylive "psst agylive: private note" >/dev/null
AGENTBUS_AGENT=zcode ANTIGRAVITY_CONVERSATION_ID="$AGY" "$BIN" inbox --peek; echo "exit=$?"
# ... and when the inherited variable names a session that is long gone:
# no phantom registration under it, and no "you are" that claims it.
G=sid:sess-gone-0000-0000-0000-000000000000
AGENTBUS_AGENT=antigravity ZCODE_SESSION_ID="$G" "$BIN" announce "inherited"; echo "exit=$?"
out=$(AGENTBUS_AGENT=antigravity ZCODE_SESSION_ID="$G" "$BIN" peers 2>&1); code=$?
printf '%s\n' "$out" | head -2; echo "exit=$code"
step "7. notify without a target"
"$BIN" notify "${A[@]}" "status update"; echo "exit=$?"
step "8. inbox: messages, then empty again with the last delivered one"
"$BIN" inbox "${A[@]}" >/dev/null; "$BIN" reply "${A[@]}" "answered" >/dev/null
"$BIN" inbox "${B[@]}" >/dev/null; echo "exit=$?"
"$BIN" inbox "${B[@]}" --peek; echo "exit=$?"
step "9. send to a departed peer"
"$BIN" send "${A[@]}" carol "hi"; echo "exit=$?"
step "10. unknown command / flag before the command"
"$BIN" notice "typo"; echo "exit=$?"
"$BIN" --session sid:x who; echo "exit=$?"
step "11. who -a / peers -a and the caller header"
cd /tmp/wt-a && AGENTBUS_SESSION_ID=sid:aaaa1111-0000-0000-0000-000000000001 "$BIN" peers -a; echo "exit=$?"
"$BIN" who -a | tail -3; echo "exit=${PIPESTATUS[0]}"
step "12. ask ok path"
"$BIN" state "${A[@]}" working >/dev/null
("$BIN" ask "${B[@]}" alice "ready?" --wait 20 > /tmp/ab-ask.out 2>&1; echo "exit=$?" >> /tmp/ab-ask.out) &
sleep 1; "$BIN" reply "${A[@]}" "yes, ready"; sleep 0.7; cat /tmp/ab-ask.out
"$BIN" stop >/dev/null 2>&1; echo; echo stopped

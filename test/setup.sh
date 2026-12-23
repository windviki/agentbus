#!/usr/bin/env bash
# Exercise `agentbus setup` against a throwaway HOME: detection, idempotency,
# backups, JSON report, doctor and uninstall. No real agent config is touched.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
PYTHON=""
for candidate in python3 python; do
  if command -v "$candidate" >/dev/null 2>&1 && "$candidate" -c 'import sys; assert sys.version_info[0] == 3' >/dev/null 2>&1; then
    PYTHON="$(command -v "$candidate")"
    break
  fi
done
if [ -z "$PYTHON" ]; then echo "setup-test: Python 3 is required" >&2; exit 1; fi
native_path() { if command -v cygpath >/dev/null 2>&1; then cygpath -m "$1"; else echo "$1"; fi; }
TMP="$(mktemp -d)"
trap '"$BIN" stop >/dev/null 2>&1 || true; rm -rf "$TMP"' EXIT
HOME_DIR="$TMP/home"
BUS="$TMP/bus"
EXE=agentbus
if [ "$(go env GOOS)" = "windows" ]; then EXE=agentbus.exe; fi
BIN="$TMP/bin/$EXE"
mkdir -p "$HOME_DIR/.claude" "$HOME_DIR/.zcode/cli" "$HOME_DIR/.kimi-code" "$HOME_DIR/.codex" "$HOME_DIR/.gemini/antigravity-cli" "$TMP/bin"

fail() { echo "setup-test: FAIL: $*" >&2; echo "--- tree ---" >&2; find "$HOME_DIR" -maxdepth 6 -type f >&2; exit 1; }
hash_stdin() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$@"
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$@"
  else
    "$PYTHON" -c 'import hashlib,sys; print(hashlib.sha256(sys.stdin.buffer.read()).hexdigest())'
  fi
}
tree_hash() {
  (cd "$1" && find . -type f ! -name '*.agentbus-bak' | sort | while IFS= read -r f; do
    printf '%s\n' "$f"
    hash_stdin < "$f"
  done | hash_stdin)
}

echo "== build"
(cd "$ROOT" && go build -o "$BIN" .)
export PATH="$TMP/bin:$PATH"
export HOME="$(native_path "$HOME_DIR")"
export USERPROFILE="$HOME"
export AGENTBUS_HOME="$(native_path "$BUS")"
export AGENTBUS_WEB=0
export DSH_HOME="$(native_path "$TMP/dsh")"   # never touch the real ~/.dsh when uninstalling
unset CLAUDE_CONFIG_DIR KIMI_CODE_HOME CODEX_HOME

cat >"$HOME_DIR/.claude/settings.json" <<'EOF'
{
  "env": {"KEEP": "1"},
  "hooks": {
    "Stop": [
      {"hooks": [{"type": "command", "command": "echo custom"}]}
    ]
  }
}
EOF
echo '{}' >"$HOME_DIR/.zcode/cli/config.json"
cat >"$HOME_DIR/.kimi-code/config.toml" <<'EOF'
model = "k2"

# agentbus hooks (managed by agentbus; remove this block to uninstall)
[[hooks]]
event = "Stop"
command = "/old/agentbus hook"
timeout = 5
EOF

echo "== dry-run writes nothing"
"$BIN" setup --dry-run --json --agents claude,zcode,kimi,codex,antigravity >"$TMP/dry.json"
[ ! -e "$HOME_DIR/.agents/skills/agentbus/SKILL.md" ] || fail "dry-run installed the skill"
"$BIN" setup --dry-run --json --agents claude,zcode,kimi,codex,antigravity >"$TMP/dry.json"
"$PYTHON" - "$TMP/dry.json" <<'PY'
import json,sys
r=json.load(open(sys.argv[1]))
assert r["dryRun"] is True
assert {a["id"] for a in r["detected"]} == {"claude","zcode","kimi","dsh","codex","antigravity"}, r["detected"]
assert r["actions"], r
PY

echo "== install"
"$BIN" setup --yes --agents claude,zcode,kimi,codex,antigravity >"$TMP/install.log"

"$PYTHON" - "$HOME_DIR" <<'PY'
import json, os, sys
home = sys.argv[1]
claude = json.load(open(os.path.join(home, ".claude/settings.json")))
hooks = claude["hooks"]
events = ["SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "PostToolUseFailure", "PreCompact", "Stop", "StopFailure", "SessionEnd"]
for ev in events:
    cmds = [h["command"] for e in hooks.get(ev, []) for h in e.get("hooks", [])]
    assert cmds.count("agentbus hook") == 1, (ev, cmds)
assert any(h["command"] == "echo custom" for e in hooks["Stop"] for h in e.get("hooks", [])), hooks["Stop"]
assert claude["env"]["KEEP"] == "1"

z = json.load(open(os.path.join(home, ".zcode/cli/config.json")))
assert z["hooks"]["enabled"] is True
for ev in ["SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "PostToolUseFailure", "Stop"]:
    cmds = [h["command"] for e in z["hooks"]["events"][ev] for h in e.get("hooks", [])]
    assert cmds.count("agentbus hook") == 1, (ev, cmds)

codex = json.load(open(os.path.join(home, ".codex/hooks.json")))
for ev in ["SessionStart", "PreToolUse", "PostToolUse", "Stop", "Interrupt", "SessionEnd"]:
    cmds = [h["command"] for e in codex["hooks"][ev] for h in e.get("hooks", [])]
    assert cmds.count("agentbus hook") == 1, (ev, cmds)
prompt_hooks = [h for e in codex["hooks"]["UserPromptSubmit"] for h in e.get("hooks", [])]
assert any(h["command"] == "agentbus hook" for h in prompt_hooks), prompt_hooks
assert any(h["command"] == "agentbus hook --async-watch" and h.get("async") is True for h in prompt_hooks), prompt_hooks

toml = open(os.path.join(home, ".kimi-code/config.toml")).read()
assert toml.count("# >>> agentbus") == 1, toml
assert "/old/agentbus hook" not in toml, toml
assert 'model = "k2"' in toml
agents = open(os.path.join(home, ".kimi-code/AGENTS.md")).read()
assert "<!-- agentbus:begin -->" in agents and "AgentBus" in agents
for p in [".agents/skills/agentbus/SKILL.md", ".claude/skills/agentbus/SKILL.md",
          ".kimi-code/skills/agentbus/SKILL.md",
          ".gemini/config/plugins/agentbus/plugin.json",
          ".gemini/config/plugins/agentbus/hooks.json",
          ".gemini/config/plugins/agentbus/skills/agentbus/SKILL.md"]:
    assert os.path.exists(os.path.join(home, p)), p
agy_hooks = json.load(open(os.path.join(home, ".gemini/config/plugins/agentbus/hooks.json")))
for ev in ["SessionStart", "PreInvocation", "Stop"]:
    cmds = [h["command"] for h in agy_hooks["agentbus"][ev]]
    assert cmds == ["agentbus hook"], (ev, cmds)
import sys as _sys
if _sys.platform.startswith("linux"):
    assert os.path.exists(os.path.join(home, ".config/systemd/user/agentbus.service")), "missing systemd unit"
    assert os.path.islink(os.path.join(home, ".config/systemd/user/default.target.wants/agentbus.service")), "missing wants symlink"
elif _sys.platform == "darwin":
    assert os.path.exists(os.path.join(home, "Library/LaunchAgents/com.agentbus.daemon.plist")), "missing LaunchAgent plist"
elif _sys.platform == "win32":
    assert os.path.exists(os.path.join(home, "AppData/Roaming/agentbus/autostart-run.txt")), "missing sandboxed Windows autostart entry"
print("   files look correct")
PY

echo "== idempotent"
before="$(tree_hash "$HOME_DIR")"
"$BIN" setup --yes --agents claude,zcode,kimi,codex,antigravity >"$TMP/install2.log"
after="$(tree_hash "$HOME_DIR")"
[ "$before" = "$after" ] || fail "second setup changed files"
grep -q 'agentbus setup' "$TMP/install2.log" || fail "second setup produced no report"

echo "== uninstall dry-run writes nothing"
"$BIN" setup --yes --uninstall --dry-run >/dev/null
grep -q 'agentbus hook' "$HOME_DIR/.claude/settings.json" || fail "dry-run uninstall removed hooks"

echo "== doctor"
"$BIN" doctor >"$TMP/doctor.log" || fail "doctor exited non-zero"
grep -q 'integration: Claude Code  wired' "$TMP/doctor.log" || fail "doctor did not report the claude wiring"
grep -q 'PATH: agentbus resolves' "$TMP/doctor.log" || fail "doctor did not resolve agentbus"

echo "== uninstall"
"$BIN" setup --yes --uninstall >"$TMP/uninstall.log"
"$PYTHON" - "$HOME_DIR" <<'PY'
import json, os, sys
home = sys.argv[1]
claude = json.load(open(os.path.join(home, ".claude/settings.json")))
cmds = [h["command"] for e in claude["hooks"]["Stop"] for h in e.get("hooks", [])]
assert "agentbus hook" not in cmds, cmds
assert "echo custom" in cmds, cmds
assert claude["env"]["KEEP"] == "1"
z = json.load(open(os.path.join(home, ".zcode/cli/config.json")))
assert "agentbus hook" not in json.dumps(z)
codex = json.load(open(os.path.join(home, ".codex/hooks.json")))
assert "agentbus hook" not in json.dumps(codex)
toml = open(os.path.join(home, ".kimi-code/config.toml")).read()
assert "agentbus" not in toml, toml
assert 'model = "k2"' in toml, toml
assert not os.path.exists(os.path.join(home, ".kimi-code/AGENTS.md"))
assert not os.path.exists(os.path.join(home, ".agents/skills/agentbus"))
assert not os.path.exists(os.path.join(home, ".gemini/config/plugins/agentbus"))
assert not os.path.exists(os.path.join(home, ".config/systemd/user/agentbus.service"))
assert not os.path.exists(os.path.join(home, "Library/LaunchAgents/com.agentbus.daemon.plist"))
assert not os.path.exists(os.path.join(home, "AppData/Roaming/agentbus/autostart-run.txt"))
print("   wiring removed")
PY

echo "== unknown agent"
if "$BIN" setup --agents chatgpt >/dev/null 2>&1; then fail "unknown agent accepted"; fi

echo "setup-test: ok"

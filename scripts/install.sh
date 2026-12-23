#!/usr/bin/env bash
# agentbus installer for a source checkout.
#
# It builds the binary, then delegates every integration decision to
# `agentbus setup`, which detects the AI CLIs on this machine, lets you pick
# which ones to wire, and writes their hooks / plugin / skill. The npm package
# runs the same `agentbus setup` code — this script exists for `git clone`
# installs and offline machines.
#
# Usage:
#   ./scripts/install.sh                 # build + interactive agent picker
#   ./scripts/install.sh --yes           # build + wire every detected agent
#   ./scripts/install.sh --agents claude,zcode
#   ./scripts/install.sh --hooks         # alias for --agents all
#   ./scripts/install.sh --zcode-hooks   # alias for --agents zcode
#   ./scripts/install.sh --kimi-hooks    # alias for --agents kimi
#   ./scripts/install.sh --dsh-plugin    # alias for --agents dsh
#   ./scripts/install.sh --codex-hooks   # alias for --agents codex
#   ./scripts/install.sh --agy-plugin    # alias for --agents antigravity
#   ./scripts/install.sh --dry-run       # show the plan, write nothing
#   ./scripts/install.sh --uninstall     # remove the wiring
#   ./scripts/install.sh --plugin        # refresh repo plugin bundles, print paths
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BIN_DEST="${AGENTBUS_BIN_DIR:-$HOME/.local/bin}"
EXE=agentbus
if [ "$(go env GOOS 2>/dev/null || true)" = "windows" ]; then EXE=agentbus.exe; fi
LDVERSION="github.com/windviki/agentbus/internal/server.Version"
PLUGIN=0
JSON=0
DRY_RUN=0
UNINSTALL=0
SETUP_ARGS=()
log() { if [ "$JSON" = "1" ]; then echo "$@" >&2; else echo "$@"; fi; }

die() { echo "install: $*" >&2; exit 1; }

resolve_version() {
  if [ -n "${VERSION:-}" ]; then
    echo "${VERSION#v}"
    return
  fi
  if [ -f "$ROOT/npm/cli/package.json" ]; then
    local pkg=""
    pkg="$(sed -n 's/^[[:space:]]*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$ROOT/npm/cli/package.json" | head -n1)"
    if [ -n "$pkg" ]; then
      echo "$pkg"
      return
    fi
  fi
  local tag=""
  if tag="$(git -C "$ROOT" describe --tags --abbrev=0 2>/dev/null)" && [ -n "$tag" ]; then
    echo "${tag#v}"
    return
  fi
  echo "0.1.0"
}

while [ "$#" -gt 0 ]; do
  arg="$1"
  shift
  case "$arg" in
    --hooks)         SETUP_ARGS+=(--agents all) ;;
    --claude-hooks)  SETUP_ARGS+=(--agents claude) ;;
    --zcode-hooks)   SETUP_ARGS+=(--agents zcode) ;;
    --kimi-hooks)    SETUP_ARGS+=(--agents kimi) ;;
    --dsh-plugin)          SETUP_ARGS+=(--agents dsh) ;;
    --codex-hooks)         SETUP_ARGS+=(--agents codex) ;;
    --antigravity-plugin|--agy-plugin)
                           SETUP_ARGS+=(--agents antigravity) ;;
    --plugin)              PLUGIN=1 ;;
    --yes|-y)              SETUP_ARGS+=(--yes) ;;
    --dry-run)             DRY_RUN=1; SETUP_ARGS+=(--dry-run) ;;
    --uninstall)           UNINSTALL=1; SETUP_ARGS+=(--uninstall) ;;
    --no-skill)            SETUP_ARGS+=(--no-skill) ;;
    --no-autostart)        SETUP_ARGS+=(--no-autostart) ;;
    --json)                JSON=1; SETUP_ARGS+=(--json) ;;
    --agents)
      [ "$#" -gt 0 ] || die "--agents needs a value (claude,zcode,kimi,dsh,codex,antigravity,all)"
      SETUP_ARGS+=(--agents "$1"); shift ;;
    --agents=*)      SETUP_ARGS+=(--agents "${arg#--agents=}") ;;
    -h|--help)
      sed -n '/^# Usage:/,/^set -euo pipefail/p' "$0" | grep '^#' | sed 's/^# \{0,1\}//'
      exit 0 ;;
    *)
      die "unknown option: $arg (see --help)" ;;
  esac
done

if [ "$PLUGIN" = "1" ] && [ "${#SETUP_ARGS[@]}" -gt 0 ]; then
  die "--plugin prints installable bundles; it cannot be combined with hook setup flags"
fi

if [ "$PLUGIN" = "1" ]; then
  echo "== plugin bundles (hooks + skill in one package)"
  for d in "$ROOT/integrations/claude-code/plugin" "$ROOT/integrations/zcode/plugin" "$ROOT/integrations/antigravity/plugin"; do
    mkdir -p "$d/skills/agentbus"
    cp "$ROOT/skills/agentbus/SKILL.md" "$d/skills/agentbus/SKILL.md"
  done
  cat <<EOF
   claude code: add the local marketplace once, then install the plugin:
                  claude plugin marketplace add "$ROOT/integrations/claude-code"
                  claude plugin install agentbus@agentbus
                or load it for one session only:
                  claude --plugin-dir "$ROOT/integrations/claude-code/plugin"
   zcode:       Settings → Plugin Management → add the local marketplace
                "$ROOT/integrations/zcode", then install "agentbus"
   antigravity: \`agentbus setup --agents antigravity\` installs the native plugin
                to ~/.gemini/config/plugins/agentbus (or validate the bundle at
                "$ROOT/integrations/antigravity/plugin" with \`agy plugin validate\`).
   dsh:         \`agentbus setup --agents dsh\` installs and registers the native
                plugin (recommended); see docs/integrations/dsh.md for the manual row.
   The bundles carry the same hooks as \`setup\` plus the skill — use one or the other.
EOF
  exit 0
fi

[ -f "$ROOT/go.mod" ] || die "run this from an agentbus source checkout"
command -v go >/dev/null || die "Go 1.22+ is required to build from source; install Go, or use 'npm i -g @aixyzstudio/agentbus-cli'"

VERSION="$(resolve_version)"
if [ "$EXE" = "agentbus.exe" ] && [ -x "$BIN_DEST/$EXE" ]; then
  if "$BIN_DEST/$EXE" status >/dev/null 2>&1; then
    "$BIN_DEST/$EXE" stop >/dev/null 2>&1 || true
    log "   restarted: stopped running daemon (will auto-start v$VERSION on next use)"
  fi
fi
log "== building agentbus v$VERSION"
mkdir -p "$BIN_DEST"
TMP_BIN="$BIN_DEST/.$EXE.tmp.$$"
trap 'rm -f "$TMP_BIN"' EXIT
(cd "$ROOT" && CGO_ENABLED=0 go build -trimpath -ldflags "-X $LDVERSION=$VERSION" -o "$TMP_BIN" .)
mv -f "$TMP_BIN" "$BIN_DEST/$EXE"
trap - EXIT
log "   installed: $BIN_DEST/$EXE ($("$BIN_DEST/$EXE" version))"

if [ "$DRY_RUN" = "0" ] && [ "$UNINSTALL" = "0" ]; then
  if "$BIN_DEST/$EXE" status >/dev/null 2>&1; then
    "$BIN_DEST/$EXE" stop >/dev/null 2>&1 || true
    log "   restarted: stopped running daemon (will auto-start v$VERSION on next use)"
  fi
fi

echo
if [ "${#SETUP_ARGS[@]}" -gt 0 ]; then
  "$BIN_DEST/$EXE" setup "${SETUP_ARGS[@]}"
else
  "$BIN_DEST/$EXE" setup
fi

case ":$PATH:" in
  *":$BIN_DEST:"*) ;;
  *) log "NOTE: $BIN_DEST is not on PATH — hooks invoke 'agentbus' by name, so add it to your shell profile." ;;
esac

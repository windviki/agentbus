#!/usr/bin/env bash
# Smoke-test the npm distribution without publishing: build the native binary,
# pack both packages, install them into a throwaway global prefix, and run the
# CLI through the same launcher a user gets from `npm i -g @aixyzstudio/agentbus-cli`.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
ROOT_NODE="$ROOT"
if command -v cygpath >/dev/null 2>&1; then ROOT_NODE="$(cygpath -m "$ROOT")"; fi
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

native="$(go env GOOS)/$(go env GOARCH)"
case "$native" in
  linux/amd64)  key=linux-x64 ;;
  linux/arm64)  key=linux-arm64 ;;
  darwin/amd64) key=darwin-x64 ;;
  darwin/arm64) key=darwin-arm64 ;;
  windows/amd64) key=win32-x64 ;;
  windows/arm64) key=win32-arm64 ;;
  *) echo "test-npm: unsupported native platform $native" >&2; exit 1 ;;
esac

echo "== build $native"
OUT="$TMP/dist" TARGETS="$native" "$ROOT/scripts/build-release.sh" >/dev/null
version="$(node -p "require('$ROOT_NODE/npm/cli/package.json').version")"

echo "== launcher dev fallback"
node "$ROOT_NODE/npm/cli/bin/agentbus.js" version

echo "== npm pack + global install"
mkdir -p "$TMP/prefix"
npm install -g --prefix "$TMP/prefix" --no-audit --no-fund --loglevel=error \
  "$TMP/dist/aixyzstudio-agentbus-cli-$key-$version.tgz" \
  "$TMP/dist/aixyzstudio-agentbus-cli-$version.tgz"

BIN="$TMP/prefix/bin/agentbus"
if [ "${native%%/*}" = "windows" ]; then BIN="$TMP/prefix/agentbus"; fi
echo "== installed binary"
got="$("$BIN" version)"
echo "$got"
[ "$got" = "$version" ] || { echo "test-npm: version mismatch: got '$got', want '$version'" >&2; exit 1; }
SELF="$BIN"
if [ "${native%%/*}" = "windows" ]; then
  SELF="$TMP/prefix/node_modules/@aixyzstudio/agentbus-cli/bin/agentbus.js"
  if command -v cygpath >/dev/null 2>&1; then SELF="$(cygpath -m "$SELF")"; fi
fi
got_self="$(AGENTBUS_BIN="$SELF" "$BIN" version)"  # self-reference must fall through to the platform binary
echo "$got_self"
[ "$got_self" = "$version" ] || { echo "test-npm: self-ref version mismatch: got '$got_self', want '$version'" >&2; exit 1; }

echo "== setup dry-run through the installed launcher"
mkdir -p "$TMP/home/.claude"
NATIVE_HOME="$TMP/home"
if command -v cygpath >/dev/null 2>&1; then NATIVE_HOME="$(cygpath -m "$TMP/home")"; fi
HOME="$NATIVE_HOME" USERPROFILE="$NATIVE_HOME" DSH_HOME="$NATIVE_HOME/dsh" AGENTBUS_HOME="$NATIVE_HOME/bus" "$BIN" setup --dry-run --json --agents claude >"$TMP/report.json"
node -e '
const fs = require("fs");
const r = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
if (!r.detected.find(a => a.id === "claude" && a.detected)) {
  console.error("claude was not detected"); process.exit(1);
}
if (!r.actions.length) { console.error("dry-run produced no actions"); process.exit(1); }
' "$(if command -v cygpath >/dev/null 2>&1; then cygpath -m "$TMP/report.json"; else echo "$TMP/report.json"; fi)"

if [ "${native%%/*}" = "windows" ]; then
  echo "== DSH resolves the native binary behind the npm launcher"
  NPM_CMD="$(cygpath -m "$TMP/prefix/agentbus.cmd")"
  NPM_JS="$(cygpath -m "$TMP/prefix/node_modules/@aixyzstudio/agentbus-cli/bin/agentbus.js")"
  AGENTBUS_ROOT="$ROOT_NODE" node --input-type=module - "$NPM_CMD" "$NPM_JS" <<'NODE'
import { execFileSync } from 'node:child_process';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';
const { resolveCliCommand } = await import(pathToFileURL(join(
  process.env.AGENTBUS_ROOT, 'integrations/dsh/plugin/lib/index.js',
)).href);
const command = resolveCliCommand(process.argv[2]);
if (!command.file.endsWith('.exe')) throw new Error(`DSH did not resolve a native executable: ${JSON.stringify(command)}`);
const version = execFileSync(command.file, [...command.args, 'version'], { encoding: 'utf8' }).trim();
console.log(version);
const jsCmd = resolveCliCommand(process.argv[3]);
if (jsCmd.file !== process.execPath || jsCmd.args[0] !== process.argv[3]) {
  throw new Error(`DSH did not wrap .js launcher with node: ${JSON.stringify(jsCmd)}`);
}
const jsVersion = execFileSync(jsCmd.file, [...jsCmd.args, 'version'], { encoding: 'utf8' }).trim();
if (jsVersion !== version) throw new Error(`JS launcher version mismatch: ${jsVersion} != ${version}`);
NODE
fi

echo "test-npm: ok"

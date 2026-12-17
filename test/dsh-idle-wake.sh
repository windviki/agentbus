#!/usr/bin/env bash
# Verify that the DSH plugin wakes an idle agent for a direct request.
# Requires go + node; no model/API quota is used (the agent is mocked).
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
EXE=agentbus
if [ "$(go env GOOS)" = "windows" ]; then EXE=agentbus.exe; fi
(cd "$ROOT" && go build -o "$EXE" .)
SCRIPT="$ROOT/test/dsh-idle-wake.mjs"
if command -v cygpath >/dev/null 2>&1; then SCRIPT="$(cygpath -m "$SCRIPT")"; fi
node "$SCRIPT"

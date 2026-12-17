#!/usr/bin/env node
'use strict';

// Resolve the platform-specific agentbus binary and hand over argv unchanged.
// The binary is shipped by a per-platform package so `npm i -g @aixyzstudio/agentbus-cli`
// needs no network access to GitHub and no postinstall script. The Go binary
// is the real CLI; this file only locates it.

const path = require('path');
const fs = require('fs');
const { spawnSync } = require('child_process');

const platform = process.platform;
const arch = process.arch;

const key = `${platform}-${arch}`;
const exe = platform === 'win32' ? 'agentbus.exe' : 'agentbus';

function candidates() {
  const list = [];
  if (process.env.AGENTBUS_BIN) list.push(process.env.AGENTBUS_BIN);
  try {
    const pkg = require.resolve(`@aixyzstudio/agentbus-cli-${key}/package.json`);
    list.push(path.join(path.dirname(pkg), 'bin', exe));
  } catch (_) {
    // not installed as an optional dependency (local checkout or npm quirk)
  }
  // Development checkout: npm/platform/<key>/bin/agentbus
  list.push(path.join(__dirname, '..', '..', 'platform', key, 'bin', exe));
  return list;
}

const sameFile = (a, b) => (platform === 'win32' ? a.toLowerCase() === b.toLowerCase() : a === b);
const tried = [];
const launcher = fs.realpathSync(__filename);
for (const bin of candidates()) {
  let st;
  let real;
  try {
    st = fs.statSync(bin);
    real = fs.realpathSync(bin);
  } catch (_) {
    tried.push(bin);
    continue;
  }
  if (sameFile(real, launcher)) continue; // AGENTBUS_BIN may point at this JS launcher itself.
  tried.push(bin);
  if (!st.isFile()) continue;
  const result = spawnSync(bin, process.argv.slice(2), { stdio: 'inherit' });
  if (result.error) {
    console.error(`agentbus: failed to run ${bin}: ${result.error.message}`);
    process.exit(1);
  }
  if (result.signal) {
    process.kill(process.pid, result.signal);
    process.exit(1);
  }
  process.exit(result.status === null ? 1 : result.status);
}

console.error(
  `agentbus: no binary for ${key}.\n` +
  `This package ships ${['linux-x64', 'linux-arm64', 'darwin-x64', 'darwin-arm64', 'win32-x64', 'win32-arm64'].join(', ')} on npm.\n` +
  `Tried:\n  ${tried.join('\n  ')}\n` +
  `Reinstall with: npm install -g @aixyzstudio/agentbus-cli\n` +
  `Source checkout: ${platform === 'win32' ? '.\\scripts\\install.ps1' : './scripts/install.sh'}\n` +
  `Releases: https://github.com/windviki/agentbus/releases`
);
process.exit(1);

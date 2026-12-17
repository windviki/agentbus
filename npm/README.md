# npm packaging

The npm distribution is a launcher plus one prebuilt-binary package per
platform, so `npm install -g @aixyzstudio/agentbus-cli` never needs a postinstall
download from GitHub or a Go toolchain.

```
npm/
  cli/                 package @aixyzstudio/agentbus-cli (bin: agentbus, launcher JS)
  platform/<key>/      package @aixyzstudio/agentbus-cli-<key> (bin/agentbus[.exe], git-ignored)
```

Supported keys: `linux-x64`, `linux-arm64`, `darwin-x64`, `darwin-arm64`,
`win32-x64`, `win32-arm64`. Windows packages contain `bin/agentbus.exe`;
other platforms contain `bin/agentbus`.

`bin/agentbus.js` resolves the binary in this order:

1. `$AGENTBUS_BIN`;
2. the optional dependency `@aixyzstudio/agentbus-cli-<platform>-<arch>`;
3. `npm/platform/<key>/bin/agentbus[.exe]` (development checkout).

Every package version and every `optionalDependencies` entry is rewritten by
`scripts/build-release.sh` from `VERSION` (default: `npm/cli/package.json`).
Do not publish by hand without running that script first; the scoped platform
packages must be published **before** `@aixyzstudio/agentbus-cli`.

Local verification:

```bash
./scripts/test-npm.sh                                     # pack + global install
TARGETS=linux/amd64 OUT=/tmp/dist ./scripts/build-release.sh
```

Release process: [../docs/publishing.md](../docs/publishing.md).

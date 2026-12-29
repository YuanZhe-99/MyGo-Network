# Dependencies and License Boundaries

`MyGo-Network` is distributed under the **MIT License** ([LICENSE](../../LICENSE)). Full third-party copyright notices and license texts live in [THIRD_PARTY_NOTICES.md](../../THIRD_PARTY_NOTICES.md).

## Direct Go dependencies

| Module | Version | License | Role in `MyGo-Network` |
|---|---|---|---|
| `github.com/YuanZhe-99/MyGo-Helper` | `v0.1.2` | MIT | `fsutil` (`os.Root` atomic writes and bounded regular-file reads) and `localipc` (`AF_UNIX` peer-credential verification and Windows DACL/token integrity checks) |
| `golang.org/x/sys` | `v0.51.0` | BSD-3-Clause | Win32 registry/volume queries (`nodeid`) and platform socket/process syscalls |
| Go standard library | `1.27.5` | BSD-3-Clause | Cryptography (`crypto/hmac`, `crypto/sha256`), networking, JSON IPC, and archive extraction |

## Test-only tooling and maintenance guidance

- **Android bridge instrumentation (`androidbridge/instrumentation`)**: Android Gradle Plugin `9.5.3`, Gradle `9.9.4`, and AndroidX Test Runner `1.7.0` are used only to build and run `BridgeRegressionTest`. They are not linked into the Go module or shipped to consumers.
- **MyGo maintenance skill** (`.agents/skills/mygo-maintenance`, MIT): Contributor guidance for MyGo-based consumers; `github.com/egoist/mygo` is not imported by any Go package in this module.

## Process-level isolation from GPL and LGPL components

- **EasyTier MyGo (`Easytier-MyGo`, GPL-3.0)**: `MyGo-Network` never imports, links, or embeds code from `Easytier-MyGo`. Applications communicate with an installed `Easytier-MyGo` App Network Assistant strictly across OS process boundaries over the documented `mygo-netbridge/v1` local IPC protocol (`bridge.sock` or Android Binder `Os.socketpair`).
- **Official EasyTier binaries (`etcores`, LGPL-3.0)**: `MyGo-Network` ships zero embedded EasyTier binaries or source files. When a consuming desktop application explicitly invokes `etcores.EnsureInstalled` or `etcores.Install`, official release archives are fetched at runtime from `https://github.com/EasyTier/EasyTier/releases`, verified against pinned SHA-256 digests, and launched as separate child executables under EasyTier's LGPL-3.0 terms.

Whenever `go.mod` versions or `etcores.PinnedTag` change, update the version tables in [README.md](README.md) and this document (with their `doc/zh-cn/` mirrors) and the headers in [THIRD_PARTY_NOTICES.md](../../THIRD_PARTY_NOTICES.md) in the same commit.

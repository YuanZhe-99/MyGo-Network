# Dependencies and License Boundaries

`MyGo-Network` is distributed under the **MIT License** ([LICENSE](../../LICENSE)). Full third-party copyright notices and license texts live in [THIRD_PARTY_NOTICES.md](../../THIRD_PARTY_NOTICES.md).

## Direct Go dependencies

| Module | Version | License | Role in `MyGo-Network` |
|---|---|---|---|
| `github.com/YuanZhe-99/MyGo-Helper` | `v0.1.0` | MIT | `fsutil` (`os.Root` atomic writes and bounded regular-file reads) and `localipc` (`AF_UNIX` peer-credential verification and Windows DACL/token integrity checks) |
| `golang.org/x/sys` | `v0.51.0` | BSD-3-Clause | Win32 registry/volume queries (`nodeid`) and platform socket/process syscalls |
| Go standard library | `1.27.5` | BSD-3-Clause | Cryptography (`crypto/hmac`, `crypto/sha256`), networking, JSON IPC, and archive extraction |

## Process-level isolation from GPL and LGPL components

- **EasyTier MyGo (`Easytier-MyGo`, GPL-3.0)**: `MyGo-Network` never imports, links, or embeds code from `Easytier-MyGo`. Applications communicate with an installed `Easytier-MyGo` App Network Assistant strictly across OS process boundaries over the documented `mygo-netbridge/v1` local IPC protocol (`bridge.sock` or Android Binder `Os.socketpair`).
- **Official EasyTier binaries (`etcores`, LGPL-3.0)**: `MyGo-Network` ships zero embedded EasyTier binaries or source files. When a consuming desktop application explicitly invokes `etcores.EnsureInstalled` or `etcores.Install`, official release archives are fetched at runtime from `https://github.com/EasyTier/EasyTier/releases`, verified against pinned SHA-256 digests, and launched as separate child executables under EasyTier's LGPL-3.0 terms.

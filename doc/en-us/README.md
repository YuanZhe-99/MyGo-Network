# MyGo-Network Documentation

`MyGo-Network` (`github.com/YuanZhe-99/MyGo-Network`) is a headless cross-platform networking foundation module for **Windows, macOS, Linux, and Android**, providing deterministic `4x4` `NodeID` addressing, `mygo-netbridge/v1` App Network Assistant IPC, duplicate-network arbitration, on-demand verified EasyTier core caching, proxy-clean endpoint discovery, and 3-tier overlay dialing.

`doc/en-us/` is the primary English reference and `doc/zh-cn/` is its full Simplified Chinese mirror.

## Guides and Reference

| Document | Audience | Covers |
|---|---|---|
| [user-guide.md](user-guide.md) | Developers & Integrators | Installation, choosing P2P vs. client-only integration, `4x4` `NodeID` usage, connecting to App Network Assistant, core caching, 3-tier dialing, Android plugin setup, troubleshooting |
| [app-integration.md](app-integration.md) | Application Authors | Full multi-layer integration specification: 3-channel transport coordination, Android `MyGoIdentityProvider` consensus, legacy 9-digit host ID in-place promotion, standard UI contract |
| [architecture.md](architecture.md) | Developers | Module boundaries & MIT/GPL separation, package responsibilities, identity vs. auth-key separation, `mygo-netbridge/v1` protocol, endpoint filtering & SOCKS5 UDP framing invariants |
| [platform-notes.md](platform-notes.md) | Developers | OS-specific mechanisms across Windows, macOS, Linux, and Android, automated verification scope, and current platform limitations |
| [development.md](development.md) | Contributors | Toolchain prerequisites, verification command suite, cross-platform & Android vet checks, and local `go.work` workflows |
| [third-party.md](third-party.md) | Users & Developers | Direct Go dependencies, MIT/BSD-3-Clause attributions, and process-boundary separation from external GPL-3.0 / LGPL-3.0 binaries |
| [translation-guide.md](translation-guide.md) | Contributors | Structural mirror rules between `doc/en-us/` and `doc/zh-cn/`, style guidelines, and English–Chinese glossary |
| [version-history.md](version-history.md) | Users & Developers | Release notes and pinned upstream versions across tagged releases |
| [functions/INDEX.md](functions/INDEX.md) | Developers | Package-by-package directory of primary types and entry-point functions |

## Pinned Upstream Versions

| Component | Version | Source of Truth |
|---|---|---|
| Go | 1.27.5 | `go.mod` |
| MyGo-Helper | v0.1.0 | `go.mod` |
| `golang.org/x/sys` | v0.51.0 | `go.mod` |
| EasyTier (on-demand desktop archive pin) | v2.7.2 | `etcores/etcores.go` (`PinnedTag`) |

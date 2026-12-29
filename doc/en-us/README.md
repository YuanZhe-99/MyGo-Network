# MyGo-Network Documentation

`MyGo-Network` (`github.com/YuanZhe-99/MyGo-Network`) is a headless cross-platform networking foundation module for **Windows, macOS, Linux, and Android**, providing deterministic `4x4` `NodeID` addressing, `mygo-netbridge/v1` App Network Assistant IPC with per-network scoped wake, unified three-channel peer discovery, duplicate-network arbitration, on-demand verified EasyTier core caching, proxy-clean endpoint discovery, and three-tier overlay dialing.

`doc/en-us/` is the authoritative English reference and `doc/zh-cn/` is its complete Simplified Chinese mirror.

## Documentation Map

| Category | Document | Audience | Covers |
|---|---|---|---|
| Integration & Usage | [user-guide.md](user-guide.md) | Developers & Integrators | Installation, P2P vs. client-only profiles, `4x4` `NodeID` usage, App Network Assistant sessions and scoped wake, arbitration and core caching, three-tier dialing, Android plugin setup, troubleshooting |
| Integration & Usage | [app-integration.md](app-integration.md) | Application Authors | End-to-end integration contract: transport channels, Android `MyGoIdentityProvider` consensus, legacy 9-digit host ID promotion, standard network settings UI, lifecycle and path ownership |
| Architecture & Platforms | [architecture.md](architecture.md) | Developers | Module boundaries and MIT/GPL separation, package responsibilities, identity vs. authentication-key separation, three-channel transport, endpoint ranking, cross-cutting invariants |
| Architecture & Platforms | [platform-notes.md](platform-notes.md) | Developers | Per-platform OS mechanisms across Windows, macOS, Linux, and Android, CI verification coverage, and current platform limitations |
| Operations & Contributing | [development.md](development.md) | Contributors & Maintainers | Toolchain prerequisites, cache-warm and full verification gates, Android bridge instrumentation, joint module development, CI, runner routing, Linux-hosted Darwin checks, verified annotated-tag source releases |
| Operations & Contributing | [translation-guide.md](translation-guide.md) | Contributors | Structural mirror rules between `doc/en-us/` and `doc/zh-cn/`, style guidelines, and English–Chinese glossary |
| Reference & History | [functions/INDEX.md](functions/INDEX.md) | Developers | Single-row-per-package directory of responsibilities and primary exported declarations |
| Reference & History | [third-party.md](third-party.md) | Users & Developers | Direct Go dependencies, test-only Android tooling, MIT/BSD-3-Clause attributions, and process-level separation from external GPL-3.0 / LGPL-3.0 components |
| Reference & History | [version-history.md](version-history.md) | Users & Developers | Chronological release notes and checked upstream versions for tagged releases |

## Pinned Upstream Versions

| Component | Version | Source of Truth |
|---|---|---|
| Go | 1.27.5 | `go.mod` |
| MyGo-Helper | v0.1.2 | `go.mod` |
| `golang.org/x/sys` | v0.51.0 | `go.mod` |
| EasyTier (on-demand desktop archive pin) | v2.7.2 | `etcores/etcores.go` (`PinnedTag`) |
| Android Gradle Plugin (bridge instrumentation, test-only) | 9.5.3 | `androidbridge/instrumentation/build.gradle.kts` |
| AndroidX Test Runner (bridge instrumentation, test-only) | 1.7.0 | `androidbridge/instrumentation/build.gradle.kts` |
| Gradle / JDK (bridge instrumentation CI) | 9.9.4 / 21 | `.github/workflows/ci.yml` |
| Android SDK (instrumentation compile and target / CI emulator) | API 36 / API 35 | `androidbridge/instrumentation/build.gradle.kts`, `.github/workflows/ci.yml` |

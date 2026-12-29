# AGENTS.md

Operating guide for agents working on **MyGo-Network** (`github.com/YuanZhe-99/MyGo-Network`). This
file holds **only** rules about how to work in this repository. Everything describing what the
module *is* or *does* belongs in `doc/en-us/` — see [Where to read what](#where-to-read-what).

## Project Positioning & Working Scope

MyGo-Network is a headless cross-platform networking foundation module for Windows, macOS, Linux,
and Android (Go + Kotlin native plugin templates), providing deterministic `4x4` `NodeID`
addressing, `mygo-netbridge/v1` App Network Assistant IPC with per-network scoped wake, unified
three-channel peer discovery, duplicate-network arbitration, on-demand verified EasyTier core
caching, proxy-clean endpoint discovery, and 3-tier overlay dialing.

Treat the user's message as the change request: plan, implement, verify, report.

## Required Workflow

1. **Treat the user's message as the modification request.**
2. **Before any edit, run both pre-flight checks — every time, not only for releases:**
   - `git fetch` every remote (`origin` and `github`) and check whether the local branch is behind
     or diverged. Resolve any divergence before starting.
   - Check the stable Go release, `github.com/YuanZhe-99/MyGo-Helper`, `golang.org/x/sys`, and the
     pinned upstream EasyTier release (`etcores.PinnedTag`) (`GOWORK=off go list -m -u all` for Go
     modules). Follow [Upstream Dependencies & Version Management](#upstream-dependencies--version-management)
     before making the requested change if an update is required.
   - Repeat both checks right before a release commit.
3. **Read in order** per [Reading Order & Documentation Navigation](#reading-order--documentation-navigation).
   Plan when the work is non-trivial; multi-step plans go into `PLAN.md` and finished items are
   removed immediately.
4. **Keep changes scoped.** Preserve unrelated work in the tree. Add a failing regression test
   before a bug fix.
5. **Update documentation in the same change set** per
   [Documentation Authoring Standards & Long-Term Maintenance Rules](#documentation-authoring-standards--long-term-maintenance-rules).
6. **Verify** the narrow case first, then the full gate per
   [Build, Test & Verification Gates](#build-test--verification-gates).
7. **Report briefly, in English and Chinese:** what changed, what was verified (with concrete
   evidence), the current version, the configured remotes (masked per
   [Security, Privacy & Sensitive Information Handling](#security-privacy--sensitive-information-handling)),
   and anything that could not be run.
8. **Never release, tag, or push without explicit confirmation.**

## Reading Order & Documentation Navigation

When you need to understand code, read in this order and stop as soon as you have what you need:

1. **`doc/en-us/`** — start here, always: `README.md` for the documentation map, `architecture.md`
   for module boundaries and security invariants, `functions/INDEX.md` to locate the right package,
   and `user-guide.md` or `app-integration.md` for integration contracts.
2. **Comments in the source** — the Function Explanation Layer on each declaration.
3. **The implementation** — only when the docs and comments are insufficient, or when you must
   confirm actual behavior before changing it. Follow `.agents/skills/mygo-maintenance` for MyGo
   conventions.

Do not jump straight to reading function bodies. Where docs and code disagree on something you are
about to change, verify against the code, then fix the docs in the same commit.

### Where to read what

| Question | Read |
|---|---|
| Active multi-step implementation plan (only while a plan is open) | `PLAN.md` |
| Documentation map and pinned upstream and test-tooling versions | `doc/en-us/README.md` |
| Installation, package workflows, scoped wake, Android plugin setup, troubleshooting | `doc/en-us/user-guide.md` |
| Module boundaries, identity separation, 3-channel transport, invariants | `doc/en-us/architecture.md` |
| End-to-end P2P vs. client-only app integration, legacy 9-digit ID migration, lifecycle and path ownership | `doc/en-us/app-integration.md` |
| Package-by-package directory of roles and primary entry declarations | `doc/en-us/functions/INDEX.md` |
| Per-platform OS mechanisms, verification scope, known limitations | `doc/en-us/platform-notes.md` |
| Development prerequisites, verification gate, Android instrumentation, CI, runners, Darwin checks, releases | `doc/en-us/development.md` |
| Direct dependencies, license texts, and process-level GPL/LGPL boundaries | `doc/en-us/third-party.md`, `THIRD_PARTY_NOTICES.md` |
| Structural mirror rules and English→Chinese glossary | `doc/en-us/translation-guide.md` |
| Release changelog and historical upstream version pins | `doc/en-us/version-history.md` |
| Shared filesystem and peer-credential primitives (`MyGo-Helper`) | [Shared Modules & Cross-Repository Collaboration](#shared-modules--cross-repository-collaboration) |

## Documentation Authoring Standards & Long-Term Maintenance Rules

**Docs are the primary artifact. Update them first, and never let them drift.** Put module and
architecture explanations in `doc/`, never in `AGENTS.md`. Follow all 12 long-term rules:

1. **Distinct document roles.**
   - **Root `README.md`**: Public module home page for users and Go developers — positioning,
     supported platforms table, package map and capabilities, `go get` with the current published
     tag and compatibility, a minimal compilable example, network/security/privacy boundaries,
     standalone verification commands, bilingual doc links, and license. Do not paste release notes,
     patch summaries, or diary blurbs into `README.md`.
   - **`doc/*/user-guide.md` and `doc/*/app-integration.md`**: Practical, task-oriented integration
     guides with compilable Go examples. Update them whenever public APIs, wire options, or platform
     setup steps change.
   - **Concept and platform docs (`architecture.md`, `platform-notes.md`, `third-party.md`)**:
     Authoritative, timeless specifications of **current** design and behavior. `platform-notes.md`
     summarizes per-platform OS mechanisms, automated verification scope, and current known
     limitations — not dated lab-notebook logs.
   - **Contributor docs (`development.md`, `translation-guide.md`)**: Verification gates, Android
     instrumentation, joint development, CI/runner/Darwin-verification/release operations, and
     bilingual conventions.
   - **`doc/*/version-history.md`**: Add an entry for each tagged release; chronological history
     lives only here.
2. **Audience and tone.** Write for general users and external developers — never as progress
   reports to the maintainer. Avoid status-report banners, debug diaries, QA run transcripts, AI
   transcripts, or references to private machines, unreleased internal app names, or test networks
   in `README.md` or `doc/`.
3. **Platform neutrality and source-verified accuracy.** All platforms are first-class: Windows,
   macOS, Linux, and Android are supported targets. Never describe one operating system as the
   "primary development platform" or call other platforms "experimental backends". Document each
   platform's concrete OS mechanisms, verification scope (including native macOS CI vs. SDK-free
   Linux-hosted Darwin checks), and real limitations objectively, verified against source and
   workflow files.
4. **No patch accumulation, inline changelogs, or plan IDs.** Integrate edits into their proper
   sections; never prepend or append raw commit summaries to the top or bottom of a file. Do not
   narrate version history inside concept docs (avoid `"In v0.1.0..."`, `"Previously..."`). Active
   multi-step plans live **only** in `PLAN.md` — never in `doc/` or `README.md`, and `doc/` must
   never cite `PLAN.md` section or milestone IDs. Delete items from `PLAN.md` as soon as they are
   done, move long-lived contracts into `doc/`, and delete `PLAN.md` when the plan is complete.
5. **`doc/*/functions/INDEX.md` single-package rows.** Strictly **one row per package** (`nodeid`,
   `netkey`, `bridge`, `peerdisc`, `landisc`, `netaddr`, `endpoints`, `dialer`, `arbitrator`,
   `etcores`, `androidbridge`, `internal/workcache`, `orchestrator`, `tools/*`), naming the
   package's responsibility and primary entry declarations, reconciled against actual source. Never
   add multi-package rows or PR/commit-scoped rows; merge new symbols into their owning package's
   row.
6. **Bilingual parity and terminology.** Every language directory under `doc/` (currently `en-us`
   and `zh-cn`) mirrors the others file-for-file: identical file names, heading levels, table row
   counts, and byte-identical fenced code blocks. `doc/en-us/` is authoritative; translate updates
   into natural, idiomatic prose in every language directory in the same commit per
   `doc/en-us/translation-guide.md`, adding new domain terms to its glossary and keeping MyGo-series
   terminology consistent.
7. **Link, anchor, and comment-reference compatibility.** Preserve section heading anchors
   referenced by Go doc comments, `version-history.md`, or sibling docs (or update all incoming
   links in the same commit). Links inside `doc/zh-cn/` point to `doc/zh-cn/` files and Chinese
   heading anchors.
8. **Same-commit synchronization.** Any change to behavior, a wire format, a package API, a
   platform mechanism, a pinned dependency, or build/CI/release workflows updates the affected docs
   and the `functions/INDEX.md` package row in the **same commit**.
9. **Navigation synchronization.** When adding, merging, or reorganizing topic docs, update
   `doc/{en-us,zh-cn}/README.md` and the [Where to read what](#where-to-read-what) table in the
   same commit.
10. **Read full sections before editing.** Read the complete target section in both languages
    before editing and weave new content into the existing structure.
11. **Documentation quality gates.** `go run ./tools/checkdocs` and relative link/anchor
    verification must pass for every documentation change; never weaken or bypass `checkdocs`.
12. **Docs-only commits never release.** Documentation-only commits do not bump versions, create
    tags, or trigger formal releases.

## Code & Comment Conventions

**Function Explanation Layer.** Write a purpose sentence on every type, function, and method in
godoc style (`"Resolve queries …"`). For non-trivial declarations add concise lines where relevant:

- `Inputs:` important parameters only
- `Returns:` what the caller receives
- `Side effects:` state, file, network, or process effects
- `Notes:` assumptions, edge cases, invariants

Keep doc comments accurate in the same change set as the code: they are the second layer of the
reading order, and a stale comment leads to a wrong change.

## Architecture Constraints & Critical Behavior Contract

Obtain explicit confirmation from the user before changing any of these invariants:

- **Headless boundary.** Never import `MyGo-UI`, `github.com/egoist/mygo`, a GUI or windowing
  library, or consuming application repositories. Keep daemon state machines, OS VPN ownership, and
  UI views in consuming applications. Use only public import paths for consumers.
- **Identity and key separation.** Deterministic `4x4` `NodeID` (`nodeid`) is used strictly for
  device addressing and display. Consuming applications keep their own CSPRNG cryptographic
  authentication keys (`Ed25519`, `ML-DSA-65`, ECDSA, TLS 1.3 certificates) and never derive secret
  keys from `NodeID` or OS hardware fingerprints. On Android (`androidbridge`), validate all active
  `apkContentsSigners` (never rotated-away `signingCertificateHistory`) against `CertAllowlist` and
  bind `<filesDir>/mygo_node_id.json` to `self_android_id`.
- **Zero-secret bridge (`mygo-netbridge/v1`).** `bridge` never exposes `network_secret`, raw TOML
  documents, `tailscaled.state`, private keys, or raw `NetKey` HMAC bytes; publish only
  non-reversible `netkey.NetKey.PublicID()` values for duplicate-network arbitration, and never add
  administrative route, DNS, exit-node, or certificate mutations to the bridge protocol.
- **Endpoint hygiene and loopback safety (`netaddr`, `dialer`).** Exclude proxy TUNs, mobile
  cellular carrier CGNAT links (`rmnet`, `ccmni`, `pdp_ip`, `clat`, `wwan`), `198.18.0.0/15`
  Fake-IPs (`dialer.ErrFakeIPBlocked`), link-local ranges (`169.254.0.0/16`, `fe80::/10`),
  virtual VM/container/localized Hyper-V/pseudo bridges, bare overlay DNS zone suffixes (`et.net`,
  `ts.net`, `<tailnet>.ts.net`, `mygo.internal`), and Fusion or DNS sentinel addresses
  (`100.100.100.1`, `100.100.100.2`, `100.100.100.53`, `100.100.100.100`, `100.100.100.101`,
  `fd4d:7947:6f00::/48`, `169.254.53.53`, `127.0.0.153`) from advertised endpoints, and never
  treat a `127.0.0.1` remote socket address alone as proof of same-host origin.
- **On-demand verified cores (`etcores`).** Never download EasyTier binaries on package import or
  startup; fetch archives only on explicit caller request (`EnsureInstalled` / `Install`) and verify
  SHA-256 digests before atomic installation.
- **Licensing.** License is **MIT** (`LICENSE`). Record upstream notices in
  `THIRD_PARTY_NOTICES.md` and preserve clean process-level IPC boundaries with GPL/LGPL components.

## Shared Modules & Cross-Repository Collaboration

Resolve `github.com/YuanZhe-99/MyGo-Helper` through `go.mod`. Read its `doc/en-us/architecture.md`
and `doc/en-us/functions/INDEX.md` in the directory reported by `go list -m`. Import only public
packages and keep low-level filesystem, ACL, peer-credential, and bundle-signature primitives in
`MyGo-Helper`:

- **MyGo-Helper**: Use `fsutil` for `os.Root`-scoped atomic writes and bounded regular-file reads
  (such as `etcores` archive staging), and `localipc` through `bridge` for `AF_UNIX` peer-credential
  verification and Windows DACL/integrity enforcement.

Run dependency upgrades from a clean checkout with `GOWORK=off`, `go get`, and `go mod tidy`, then
verify `go mod verify` and confirm `go list -m` shows `<nil>` replacements. Use a sibling checkout
and an external `go.work` for joint development across repositories; never edit the Go module cache
or commit a `replace` directive in `go.mod`.

## Upstream Dependencies & Version Management

Keep Go (`go.mod`), `MyGo-Helper` (`go.mod`), `golang.org/x/sys` (`go.mod`), and the pinned
official EasyTier release manifest in `etcores` (`PinnedTag`) current and verified:

1. When updating `etcores.PinnedTag`, record the exact SHA-256 digests and sizes for all supported
   desktop archives (`windows`, `darwin`, `linux` across `amd64` and `arm64`) from the official
   EasyTier GitHub release.
2. Run the full [Build, Test & Verification Gates](#build-test--verification-gates), update the
   pinned version tables in `doc/*/README.md` (and `doc/*/third-party.md` and
   `THIRD_PARTY_NOTICES.md` when `go.mod` versions move), and record checked versions in
   `doc/*/version-history.md` at release time.
3. The Android instrumentation project's Gradle, AGP, and AndroidX test versions are test-only;
   update `doc/*/README.md` and `doc/*/development.md` when they change.

## Security, Privacy & Sensitive Information Handling

- **Masking rule:** Always write `origin` literally as `<local_gitea_address>` in tracked files and
  commit messages. Never write private hosts, ports, credentials, keys, user data, machine-specific
  local paths, or fetched binaries into tracked files or commit messages.
- Never commit fetched verifier checkouts (such as `.github/owngoal`) or `go.work` files.

## Build, Test & Verification Gates

Start with cacheable tests for changed packages, e.g. `go test ./arbitrator`. Keep Go
caches by default. Scope `-count=1` to tests requiring a fresh run and avoid routine
uncached `./...` sweeps. Put temporary traces in `t.TempDir()` and close handles in
cleanup. Full verification, CI and release checks remain unchanged.

```sh
gofmt -l .
go vet ./...
go test ./...
go test -race ./...
CGO_ENABLED=0 go test ./...
go run ./tools/checkdocs
go list -deps ./...
```

- Use a supported CGO target for `-race` checks when the host toolchain lacks thread-sanitizer
  support, and verify cross-platform `GOOS=android GOARCH=arm64 CGO_ENABLED=0 go vet ./...`,
  `GOOS=linux GOARCH=amd64`, and `GOOS=darwin GOARCH=arm64` compilation.
- Run `go mod tidy -diff` and `go mod verify` whenever `go.mod` or `go.sum` changes, and
  `python3 -B -m unittest discover -s .github/scripts -p 'test_*.py'` whenever `.github/workflows/`
  or `.github/scripts/` changes. Run `gradle connectedDebugAndroidTest` in
  `androidbridge/instrumentation` (or rely on the CI `android-instrumentation` job) when Kotlin
  templates change.
- Write table-driven unit tests protecting protocol invariants, security boundaries, and platform
  edge cases; every bug fix starts with a regression test.
- **Never claim "verified" without executing the check;** state clearly what ran and where.

## CI, Release & Versioning Workflow

`MyGo-Network` is versioned with annotated SemVer git tags (`vX.Y.Z`). Propose the SemVer bump based
on scope; the user confirms the version and decides when to tag and push:

- **Patch (`0.0.1`)** for bug fixes and internal refinements preserving existing public APIs.
- **Minor (`0.1.0`, resetting patch to `0`)** for new packages, new protocol capabilities, or
  behavioral additions consumers adopt.
- **Documentation-only commits** do not bump the version or create a tag.

Once confirmed by the user:

1. Re-check `git fetch` (`origin` and `github`), upstream versions, and full
   [Build, Test & Verification Gates](#build-test--verification-gates) with `GOWORK=off`.
2. Commit cleanly on `main`, including the `doc/en-us/version-history.md` entry and its
   `doc/zh-cn/` mirror.
3. Push **the commit first** to both `origin` and `github`, and wait for the full `main` push CI run
   (`Full verification`) to finish green; `.github/scripts/release.py` requires it before
   publication.
4. Create an annotated git tag `vX.Y.Z`, push the tag to both `origin` and `github`, and verify the
   `Release` workflow and GitHub Actions CI finish green.

## Git, Remotes & Commit Conventions

- `origin` → `<local_gitea_address>` (private Gitea)
- `github` → `git@github.com:YuanZhe-99/MyGo-Network.git`

- **Push confirmation:** Never release, tag, push, or force-push without explicit confirmation from
  the user.
- **Agent co-author attribution:** An agent that made a real, material contribution to a commit may
  add its own accurate `Co-authored-by:` trailer per commit using its actual documented identity —
  never invent a provider, model, name, or email, and never copy trailers automatically from
  earlier commits.
- **Licensing:** `MyGo-Network` is licensed under **MIT** (`LICENSE`), linking `MyGo-Helper` (MIT)
  and `golang.org/x/sys` (BSD-3-Clause). Keep `THIRD_PARTY_NOTICES.md` current and never copy code
  from repositories with incompatible licenses.

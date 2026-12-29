# Development

This guide covers building, testing, and contributing to `github.com/YuanZhe-99/MyGo-Network`, running the Android bridge instrumentation project, developing jointly with consuming repositories, and operating the unified module CI, Linux-hosted Darwin verification, and verified annotated-tag source release workflows.

## Prerequisites

- **Go 1.27.5+** (matched to `go.mod`). All packages build and pass tests under pure-Go `CGO_ENABLED=0`.
- **CGO compiler** (GCC or Clang, optional) on platforms supporting `go test -race` (`linux/amd64`, `linux/arm64`, `darwin/arm64`, `windows/amd64`); Go's race detector does not support native `windows/arm64` hosts.
- **Android bridge instrumentation** (optional locally): JDK 21, Gradle 9.9.4, Android SDK platform API 36 with build tools 36.0.0, and an attached device or emulator (CI uses an API 35 `google_apis` x86_64 image).
- **Python 3.11+** (optional locally) to run the `.github/scripts` delivery and verifier contract tests.
- **Isolated module mode**: Set `GOWORK=off` whenever a `go.work` file exists in a parent directory.

## Verification Gate

During iterative edits, start with cacheable tests for the changed packages and their callers (for example `go test ./arbitrator`), keep Go build, module, and test caches warm, and reserve `-count=1` for focused reproductions rather than routine `./...` sweeps.

Before committing or tagging, run the full standalone gate from the repository root with `GOWORK=off`:

```sh
gofmt -l .
go mod tidy -diff
go mod verify
go vet ./...
go test ./...
go test -race ./...
CGO_ENABLED=0 go test ./...
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go vet ./...
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go vet ./...
GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go vet ./...
go run ./tools/checkdocs
go list -deps ./...
python3 -B -m unittest discover -s .github/scripts -p 'test_*.py'
```

- Confirm that `go list -deps ./...` contains zero GUI or application packages (`github.com/egoist/mygo`, `github.com/YuanZhe-99/MyGo-UI`, `glfw`, `go-gl/`, `fyne.io`, or downstream applications).
- Run `go test -race ./...` on a supported CGO target when the local host cannot, and state clearly which checks ran where.
- CI runs the test suites with `-count=1` on clean hosted runners; local iteration keeps caches.

## Android Bridge Instrumentation

`androidbridge/instrumentation` is a test-only Gradle project that compiles the production Kotlin templates directly: its `main` and `androidTest` source sets point to `androidbridge/android` and `androidbridge/androidTest`. It uses Gradle 9.9.4 on JDK 21, Android Gradle Plugin 9.5.3 with built-in Kotlin, `compileSdk`/`targetSdk` 36, `minSdk` 30, Java 17 bytecode, and AndroidX Test Runner 1.7.0. Dependabot checks its Gradle dependencies weekly.

Run `gradle connectedDebugAndroidTest` inside `androidbridge/instrumentation` with an attached device or emulator. `BridgeRegressionTest` uses a private debug service in a second process to exercise Binder and `Os.socketpair` descriptor delivery, and controlled callbacks to cover deadlines and package changes. Go tests (`androidbridge/export_test.go`) separately verify that `KotlinSources` exports byte-identical templates.

## Joint Multi-Module Development

When testing changes simultaneously alongside `Easytier-MyGo` or another consuming repository, place an untracked `go.work` file in the parent workspace directory above both checkouts:

```sh
go work init ./MyGo-Network ./Easytier-MyGo
```

Never commit a `go.work` file or a `replace` directive in `MyGo-Network/go.mod` or a consumer's `go.mod`, and never edit the Go module cache. Before releasing, set `GOWORK=off`, verify `MyGo-Network` standalone, publish its annotated tag first, and then record the published SemVer tag in downstream consumers.

## CI and Release Workflows

Dependabot (`.github/dependabot.yml`) checks GitHub Actions (grouped minor and patch updates), Go modules, and the instrumentation project's Gradle dependencies weekly. Check the latest stable EasyTier release and the archive checksums for `etcores.PinnedTag` separately.

### Unified Module CI and Change Classification

`CI` (`.github/workflows/ci.yml`, `.github/scripts/ci.py`) runs with `GOWORK=off` on pushes to `main`, pull requests, `workflow_dispatch`, and `workflow_call`:

- **`Changes` job**: Classifies modified files against the base commit, runs the `.github/scripts` unit tests, and validates `.github/workflows/*.yml` with a SHA-256-verified `actionlint` binary. When a push or pull request edits only `README.md` or `doc/**.md` (excluding `doc/*/version-history.md`), it runs `go run ./tools/checkdocs` and skips the platform jobs. Code, script, workflow, dependency, or version-history changes, manual dispatches, tag builds, and unavailable diff bases schedule every platform job.
- **`Test` matrix**: Runs on `ubuntu-latest`, `windows-latest`, and `macos-latest`: `gofmt -l .`, `go mod tidy -diff`, `go mod verify`, `go vet ./...`, `ci.py test -count=1 ./...`, `ci.py test -race -count=1 ./...`, and `CGO_ENABLED=0 ... ci.py test -count=1 ./...` (failing a run in which no top-level test passed), `go run ./tools/checkdocs`, and `go list -deps ./...` filtering that rejects `github.com/egoist/mygo`, `github.com/YuanZhe-99/MyGo-UI`, `glfw`, `go-gl/`, and `fyne.io`.
- **`android-instrumentation` job**: On `ubuntu-24.04` with KVM, installs the API 36 SDK and an API 35 `google_apis` x86_64 system image, starts the emulator in the background while Gradle runs `assembleDebug assembleDebugAndroidTest`, waits for `sys.boot_completed` (bounded at 420 seconds), checks the emulator reports API 35, runs `connectedDebugAndroidTest` for `dev.mygo.BridgeRegressionTest`, and fails unless every `@Test` declared in `BridgeRegressionTest.kt` reports a non-skipped pass with no failures or errors.
- **`Result` job**: Verifies that each expected job matched its classified outcome (`success` when enabled, `skipped` when omitted) and records `Full verification passed.` only when the full matrix ran.

### Verified Annotated-Tag Source Releases

`Release` (`.github/workflows/release.yml`, `.github/scripts/release.py`) publishes verified source releases for Go module consumers without prebuilt binaries:

- **Preview**: A manual `workflow_dispatch` run, or a pull request that changes `.github/workflows/release.yml` or `.github/scripts/**`, runs `preflight`, calls the full `ci.yml` matrix, and uploads a `release-preview` artifact containing the rendered bilingual release notes and a versioned `go get` command. Nothing is published.
- **Publication**: Only a pushed annotated `vX.Y.Z` tag publishes. Push the commit to `main` first, wait for its full push `CI` run (including `Full verification`) to pass, and then push the annotated tag.
- **Preflight and audit**: `release.py` requires an annotated tag object pointing at the exact `main` commit certified by a full push `CI` run (pull request or documentation-only runs never qualify), extracts matching non-empty `## X.Y.Z` sections from both `doc/en-us/version-history.md` and `doc/zh-cn/version-history.md`, enforces monotonic stable SemVer, stages or resumes only a matching draft, never overwrites a public release or conflicting draft, and audits `releases/latest` after promotion.

### Runner Selection and Role Isolation

GitHub-hosted runners are the default. For trusted `main` events (never pull requests), `MYGO_MACOS_ARM64_RUNNER`, `MYGO_MACOS_X64_RUNNER`, and `MYGO_LINUX_ARM64_RUNNER` (plus `MYGO_MACOS_RELEASE_RUNNER` in shared delivery scripts) select `github` or `self-hosted`:

- A `self-hosted` request queries online idle capacity with a read-only `MYGO_RUNNER_READ_TOKEN` and accepts only workers labeled `self-hosted`, OS, architecture, and **exactly one** role label: `mygo-native` (tests), `mygo-release` (signing), or `mygo-apple-lab` (isolated Linux ARM64 lab). Workers carrying several role labels are rejected.
- Before dispatch, `MYGO_RUNNER_FALLBACK=github` (default) falls back to the matching hosted runner when no eligible worker is idle; `stop` fails instead. After dispatch GitHub queues the job; cancel and rerun it if the machine goes offline.
- Use isolated ephemeral workers restricted to trusted workflows, configure access controls before registration, and keep untrusted pull requests on hosted runners.

### Native macOS Checks vs. Linux-Hosted Darwin Verification

- **Native macOS CI (`macos-latest` in `ci.yml`)**: Runs the full live test suite on macOS against real Darwin interfaces (`LOCAL_PEERCRED`, `IOPlatformUUID` and APFS volume lookups, `net.Interfaces()`, `AF_UNIX` path limits). It remains the authoritative macOS gate.
- **SDK-free Linux-hosted Darwin verification (`.github/workflows/macos-under-linux.yml`, `.github/scripts/owngoal.py`)**: On Linux, builds all packages with `GOOS=darwin CGO_ENABLED=0` for `arm64` and `amd64` (`go build -mod=readonly ./...`), links `./netaddr` Darwin test binaries (`go test -c -mod=readonly ./netaddr`), and verifies Mach-O structure and the requested architectures (`arm64`, `x86_64`) with [owngoal-dev/xcodebuild-linux-action-arm64](https://github.com/owngoal-dev/xcodebuild-linux-action-arm64/releases).
- **Automatic latest-stable verifier**: Each run resolves the highest published stable `vX.Y.Z` release across patch, minor, and major versions — excluding drafts, pre-releases/previews, unpublished entries, and toolchain tags — fetches that tag into a temporary `.github/owngoal` checkout removed at teardown, and records the resolved tag and commit in the job summary.
- **Modes and limits**:
  - **One-off hosted runs (`target=hosted-arm64` or `hosted-x64`)** can be dispatched manually on `main` even when `MYGO_MACOS_UNDER_LINUX` is `off`. They use no Apple SDK, CGO or native macOS frameworks, guest OS, signing keys, or release uploads, and validate compilation, test-binary linking, and Mach-O architecture rather than live Darwin syscalls.
  - **Configured lab route (`target=configured`)** follows `MYGO_MACOS_UNDER_LINUX` (`off` by default; `manual` enables manual runs; `shadow` also runs on `main` pushes). Guest execution runs only on a separately authorized, disposable self-hosted Linux `aarch64` worker labeled `mygo-apple-lab` with `MYGO_APPLE_LAB_APPROVED=true`. The default `adapter` driver calls `/opt/mygo-lab/bin/macos-under-linux` with `--source`, `--output`, and `--commit`; `MYGO_APPLE_LAB_DRIVER=idroid` (`.github/scripts/idroid-smoke.sh`) checks the launcher against the digest captured at checkout, locks the guest at `/opt/mygo-lab/guest/root` with the matching `/opt/mygo-lab/guest/build-ikernel/ikernel`, and requires `TestClassifyInterfacesFiltering` to pass. Operators must verify applicable Apple authorization before provisioning and discard the worker after the job. Native macOS checks and release signing stay separate.

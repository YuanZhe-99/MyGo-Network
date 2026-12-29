# Development

## Prerequisites

- **Go 1.27.5+** (matched to `go.mod`).
- **CGO compiler** (GCC or Clang) on platforms supporting `go test -race` (`linux/amd64`, `linux/arm64`, `darwin/arm64`, `windows/amd64`). All packages also build and pass tests under pure-Go `CGO_ENABLED=0`.

## Local verification gate

The Android instrumentation project in `androidbridge/instrumentation` uses the production templates directly. Run `gradle connectedDebugAndroidTest` there with an attached device or emulator. CI runs `BridgeRegressionTest` on API 35 and requires a passing result for every declared test. A private debug service in a second process exercises Binder and socketpair descriptor delivery. Controlled callbacks cover deadline and package changes. The Go template checks cover export consistency separately.

Run the full verification suite from the repository root with `GOWORK=off` before committing or tagging:

```sh
gofmt -l .
go mod tidy -diff
go mod verify
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
CGO_ENABLED=0 go test -count=1 ./...
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go vet ./...
go run ./tools/checkdocs
go list -deps ./...
```

Confirm that `go list -deps ./...` contains zero GUI or application packages (`github.com/egoist/mygo`, `github.com/YuanZhe-99/MyGo-UI`, or downstream applications).

## Joint multi-module development

When testing changes simultaneously alongside `Easytier-MyGo` or another consuming repository, place an untracked `go.work` file in the parent workspace directory above both checkouts:

```sh
go work init ./MyGo-Network ./Easytier-MyGo
```

Never commit a `replace` directive in `MyGo-Network/go.mod` or a consumer's `go.mod`. Before releasing, set `GOWORK=off`, verify `MyGo-Network` standalone, tag and push `MyGo-Network` first, and then record the published SemVer tag in downstream consumers.

## CI and release verification

`CI` runs on pull requests, pushes to `main` and manual dispatch. The `Result` job checks the expected jobs against the change classification. Ordinary documentation edits can omit platform jobs. An unknown base, a change to the version history or a manual check runs the full matrix. `GOWORK=off` isolates the module. CI runs `python3 -B -m unittest discover -s .github/scripts` and validates the workflow syntax with a checksum-pinned actionlint binary.

Run `Release` manually for a preview without production signing keys or publication. Pull requests that change delivery scripts also get a preview. Only a pushed annotated `vX.Y.Z` tag can publish. Push the commit first, let the full `main` CI pass, then push the tag. Preflight checks the exact commit, the version and both histories. Publication verifies the remote draft and the published files. A conflicting draft or a public release is never overwritten. The `release-preview` artifact contains the bilingual page.

The tag workflow calls `ci.yml` for the module matrix and creates a source release with a versioned `go get` command.

The emulator boots while Gradle prepares the test applications. Instrumentation still has to report every expected bridge test.

### Runner selection

Hosted runners are the default. `MYGO_MACOS_ARM64_RUNNER`, `MYGO_MACOS_X64_RUNNER` and `MYGO_LINUX_ARM64_RUNNER` select `github` or `self-hosted` for existing targets. `MYGO_MACOS_RELEASE_RUNNER` selects a separate signing Mac where applicable. Provide a read-only `MYGO_RUNNER_READ_TOKEN` for the repository runner inventory. Before dispatch, `MYGO_RUNNER_FALLBACK=github` chooses the matching hosted platform if no eligible runner is available. Set `stop` to fail instead. After dispatch, GitHub queues the selected job. Cancel and rerun it if the machine goes offline.

Use isolated ephemeral workers restricted to trusted workflows. Standard self-hosted labels must include OS, architecture and `mygo-native` for tests, `mygo-release` for signing or `mygo-apple-lab` for the isolated Linux ARM64 job. Labels alone cannot restrict access. Keep untrusted pull requests on hosted runners. Configure access controls before registering a worker.

`MYGO_MACOS_UNDER_LINUX` defaults to `off`. `manual` accepts a manual experiment on `main`, and `shadow` also runs alongside pushes to `main`. The experiment cross-compiles for Darwin without an Apple SDK. Only an authorized, separately provisioned Linux worker with `MYGO_APPLE_LAB_APPROVED=true` can run the optional `/opt/mygo-lab/bin/macos-under-linux` adapter. It receives `--source`, `--output` and `--commit`. No release consumes these outputs. Native checks remain required.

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

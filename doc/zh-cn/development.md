# 开发指南

## 环境要求

- **Go 1.27.5+**（与 `go.mod` 保持一致）。
- **CGO 编译器**（GCC 或 Clang，仅在支持 `go test -race` 的平台上执行竞态检测时需要；所有代码包均完整支持 `CGO_ENABLED=0` 纯 Go 编译与测试）。

## 本地验证门禁

`androidbridge/instrumentation` 中的 Android 仪器测试工程直接引用生产模板。连接设备或模拟器后，在该目录运行 `gradle connectedDebugAndroidTest`。CI 在 API 35 模拟器上执行 `BridgeRegressionTest`，要求每个声明的用例均有通过记录。调试构建在独立进程运行不对外导出的服务，验证 Binder 与套接字对的文件描述符交付。可控回调覆盖超时和包状态变化。Go 测试另行核对模板导出一致性。

提交代码或发布版本前，在仓库根目录下设置 `GOWORK=off` 并完整运行以下检查：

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

同时确认 `go list -deps ./...` 输出中不包含任何图形界面或业务应用依赖（如 `github.com/egoist/mygo`、`github.com/YuanZhe-99/MyGo-UI` 或下游业务仓库）。

## 多仓库本地联调

当需要与 `Easytier-MyGo` 或其他消费端仓库同步联调时，在并列检出目录的上级工作区创建不纳入版本控制的 `go.work` 文件：

```sh
go work init ./MyGo-Network ./Easytier-MyGo
```

严禁在 `MyGo-Network/go.mod` 或消费端仓库的 `go.mod` 中提交本地 `replace` 指令。正式发版前，先在 `GOWORK=off` 下独立验证并推送 `MyGo-Network` 的语义化版本标签，再在下游仓库中升级引用该已发布标签。

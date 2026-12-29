# 开发指南

## 环境要求

- **Go 1.27.5+**（与 `go.mod` 保持一致）。
- **CGO 编译器**（GCC 或 Clang，仅在支持 `go test -race` 的平台上执行竞态检测时需要；所有代码包均完整支持 `CGO_ENABLED=0` 纯 Go 编译与测试）。

## 本地验证门禁

桥接测试工程使用 JDK 21 运行 Gradle 9.9.4，采用 Android Gradle Plugin 9.5.3 内置的 Kotlin 支持和 AndroidX Test Runner 1.7.0。Java 字节码目标为 17。`main` 与 `androidTest` 的 Kotlin 源目录分别指向共享的生产代码和测试代码。Dependabot 每周检查仪器测试工程的 Gradle 依赖。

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

## 持续集成与发布验证

Dependabot 每周检查 GitHub Actions 和 Go 模块。单独核对 EasyTier 稳定版及 `etcores.PinnedTag` 对应的各平台归档校验值。

`CI` 检查拉取请求、推送到 `main` 的提交和手动运行。`Result` 按变更分类检查各任务的结果。普通文档改动可跳过平台任务。基准不明、修改版本历史或手动检查时运行完整矩阵。`GOWORK=off` 隔离当前模块。CI 执行 `python3 -B -m unittest discover -s .github/scripts`，并使用经过摘要校验的 actionlint 检查工作流语法。

手动运行 `Release` 可预览发布结果，无需正式签名密钥，也不会公开版本。修改交付脚本的拉取请求同样会生成预览。仅推送附注标签 `vX.Y.Z` 才能发布。先推送提交，等待 `main` 的完整 CI 通过，再推送标签。预检核对同一提交、版本号和两种语言的版本历史。发布时检查远端草稿和公开后的文件，不覆盖有冲突的草稿或已公开版本。可在 `release-preview` 产物中查看双语页面。

标签工作流调用 `ci.yml` 执行模块测试矩阵，并创建包含指定版本 `go get` 命令的源码发布页。

模拟器启动期间，Gradle 同步准备测试应用。设备端报告仍需覆盖全部预期桥接测试。

### 运行器选择

默认使用 GitHub 托管运行器。`MYGO_MACOS_ARM64_RUNNER`、`MYGO_MACOS_X64_RUNNER` 和 `MYGO_LINUX_ARM64_RUNNER` 可为已有目标选择 `github` 或 `self-hosted`。有签名需求时，`MYGO_MACOS_RELEASE_RUNNER` 单独选择发布用 Mac。自建机清单查询需要只读的 `MYGO_RUNNER_READ_TOKEN`。派发前若找不到符合条件的空闲主机，默认的 `MYGO_RUNNER_FALLBACK=github` 会选择同平台托管机。设为 `stop` 则停止。任务派发后由 GitHub 排队，主机中途离线时需要取消并重跑。

自建机应使用隔离的一次性环境，仅对受信任的工作流开放。在系统、架构及 `self-hosted` 标签外，测试机使用 `mygo-native`，签名机使用 `mygo-release`，独立的 Linux ARM64 实验任务使用 `mygo-apple-lab`。仅靠标签无法限制访问。注册前需配置访问控制，来自外部的拉取请求继续使用托管环境。

在 `main` 手动运行 **macOS under Linux** 时，选择 `hosted-arm64` 或 `hosted-x64` 即可在 GitHub 托管机器上检查一次，无需开启常驻实验。工作流使用 `CGO_ENABLED=0` 交叉编译 Darwin ARM64 / x86_64，链接 `./netaddr`，再用固定版本的 [owngoal 验证器](https://github.com/owngoal-dev/xcodebuild-linux-action-arm64/tree/v1.3.0/actions/verify) 核对 Mach-O 架构。编译用时见任务摘要，环境准备和验证用时见对应步骤。该路径不使用 Apple SDK、客体系统或签名密钥，也不上传发布文件。

`configured` 遵循 `MYGO_MACOS_UNDER_LINUX`。默认 `off` 关闭这条路径，`manual` 允许手动运行，`shadow` 还会随 `main` 推送并行运行。只有另行授权的独立一次性 Linux ARM64 运行器设置 `MYGO_APPLE_LAB_APPROVED=true` 后才可启动客体。默认的 `adapter` 驱动向 `/opt/mygo-lab/bin/macos-under-linux` 传入 `--source`、`--output` 和 `--commit`。使用 `MYGO_APPLE_LAB_DRIVER=idroid` 时，将 v1.3.0 启动脚本置于 `/opt/mygo-lab/bin/run-xcodebuild-linux.sh`，并预置隔离的 `/opt/mygo-lab/guest/root` 和配套的 `/opt/mygo-lab/guest/build-ikernel/ikernel`。脚本校验启动文件摘要，独占客体，并要求 `TestClassifyInterfacesFiltering` 实际通过。部署前须核实适用的 Apple 授权，任务结束后销毁运行器。原生 macOS 检查和发布签名保持独立。

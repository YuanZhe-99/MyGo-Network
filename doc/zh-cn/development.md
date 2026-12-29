# 开发指南

本指南介绍如何构建、测试与维护 `github.com/YuanZhe-99/MyGo-Network`，如何运行 Android 桥接仪器测试工程、与消费端仓库联调，以及统一模块 CI、Linux 宿主 Darwin 辅助验证与经核验的附注标签源码发布工作流的运行机制。

## 环境要求

- **Go 1.27.5+**（与 `go.mod` 保持一致）。所有代码包均完整支持 `CGO_ENABLED=0` 纯 Go 编译与测试。
- **CGO 编译器**（GCC 或 Clang，可选），仅在支持 `go test -race` 的平台（`linux/amd64`、`linux/arm64`、`darwin/arm64`、`windows/amd64`）上执行竞态检测时需要；Go 竞态检测器不支持原生 `windows/arm64` 宿主机。
- **Android 桥接仪器测试**（本地可选）：JDK 21、Gradle 9.9.4、Android SDK API 36 平台与 36.0.0 构建工具，以及已连接的设备或模拟器（CI 使用 API 35 `google_apis` x86_64 镜像）。
- **Python 3.11+**（本地可选），用于运行 `.github/scripts` 交付与验证器契约测试。
- **隔离模块模式**：上级目录存在 `go.work` 文件时，请设置 `GOWORK=off`。

## 验证门禁

日常编辑迭代期间，先对改动的包及其调用方运行可命中缓存的测试（如 `go test ./arbitrator`），默认保留 Go 构建、模块与测试缓存；仅在定向复现问题时使用 `-count=1`，不在常规 `./...` 全量运行中禁用缓存。

提交代码或发布版本前，在仓库根目录下设置 `GOWORK=off` 并完整运行以下独立门禁：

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

- 确认 `go list -deps ./...` 输出中不包含任何图形界面或业务应用依赖（`github.com/egoist/mygo`、`github.com/YuanZhe-99/MyGo-UI`、`glfw`、`go-gl/`、`fyne.io` 或下游业务仓库）。
- 本机无法运行 `go test -race ./...` 时，在受支持的 CGO 目标平台上补测，并在报告中明确说明各项检查的运行环境。
- CI 在干净的托管运行器上以 `-count=1` 运行测试套件；本地迭代保留缓存。

## Android 桥接仪器测试

`androidbridge/instrumentation` 是仅用于测试的 Gradle 工程，直接编译生产 Kotlin 模板：其 `main` 与 `androidTest` 源集分别指向 `androidbridge/android` 与 `androidbridge/androidTest`。工程使用 JDK 21 运行 Gradle 9.9.4，采用 Android Gradle Plugin 9.5.3 内置的 Kotlin 支持，`compileSdk`/`targetSdk` 为 36、`minSdk` 为 30，Java 字节码目标为 17，并依赖 AndroidX Test Runner 1.7.0。Dependabot 每周检查该工程的 Gradle 依赖。

连接设备或模拟器后，在 `androidbridge/instrumentation` 目录运行 `gradle connectedDebugAndroidTest`。`BridgeRegressionTest` 借助在独立进程中运行的私有调试服务验证 Binder 与 `Os.socketpair` 文件描述符交付，并通过可控回调覆盖超时与包状态变化。Go 测试（`androidbridge/export_test.go`）另行核验 `KotlinSources` 导出的模板逐字节一致。

## 多仓库本地联调

当需要与 `Easytier-MyGo` 或其他消费端仓库同步联调时，在并列检出目录的上级工作区创建不纳入版本控制的 `go.work` 文件：

```sh
go work init ./MyGo-Network ./Easytier-MyGo
```

严禁提交 `go.work` 文件，或在 `MyGo-Network/go.mod` 与消费端仓库的 `go.mod` 中提交本地 `replace` 指令，也不要修改 Go 模块缓存。正式发版前，先在 `GOWORK=off` 下独立验证 `MyGo-Network` 并发布其附注标签，再在下游仓库中升级引用该已发布的语义化版本标签。

## 持续集成与发布工作流

Dependabot（`.github/dependabot.yml`）每周检查 GitHub Actions（合并次版本与补丁更新）、Go 模块以及仪器测试工程的 Gradle 依赖。EasyTier 最新稳定版及 `etcores.PinnedTag` 对应的各平台归档校验值需单独核对。

### 统一模块 CI 与变更分类

`CI`（`.github/workflows/ci.yml`、`.github/scripts/ci.py`）在 `main` 推送、拉取请求、`workflow_dispatch` 与 `workflow_call` 时以 `GOWORK=off` 运行：

- **`Changes` 任务**：比对基准提交对变更路径分类，运行 `.github/scripts` 单元测试，并使用经 SHA-256 摘要校验的 `actionlint` 检查 `.github/workflows/*.yml`。推送或拉取请求仅修改 `README.md` 或 `doc/**.md`（不含 `doc/*/version-history.md`）时，直接运行 `go run ./tools/checkdocs` 并跳过平台任务；涉及代码、脚本、工作流、依赖或版本历史的改动，以及手动触发、标签构建或无法获取基准提交时，调度全部平台任务。
- **`Test` 矩阵**：在 `ubuntu-latest`、`windows-latest` 与 `macos-latest` 上执行 `gofmt -l .`、`go mod tidy -diff`、`go mod verify`、`go vet ./...`、`ci.py test -count=1 ./...`、`ci.py test -race -count=1 ./...` 与 `CGO_ENABLED=0 ... ci.py test -count=1 ./...`（没有任何顶层用例通过时判定失败）、`go run ./tools/checkdocs`，以及拒绝 `github.com/egoist/mygo`、`github.com/YuanZhe-99/MyGo-UI`、`glfw`、`go-gl/` 与 `fyne.io` 的 `go list -deps ./...` 过滤检查。
- **`android-instrumentation` 任务**：在启用 KVM 的 `ubuntu-24.04` 上安装 API 36 SDK 与 API 35 `google_apis` x86_64 系统镜像，后台启动模拟器的同时由 Gradle 执行 `assembleDebug assembleDebugAndroidTest`，等待 `sys.boot_completed`（上限 420 秒）并确认模拟器报告 API 35，随后针对 `dev.mygo.BridgeRegressionTest` 运行 `connectedDebugAndroidTest`；只有 `BridgeRegressionTest.kt` 中声明的每个 `@Test` 都以非跳过状态通过且无失败或错误时任务才算成功。
- **`Result` 任务**：核对每个预期任务的结果与变更分类一致（启用时为 `success`，跳过时为 `skipped`），仅在全量矩阵完整运行时写入 `Full verification passed.`。

### 经核验的附注标签源码发布

`Release`（`.github/workflows/release.yml`、`.github/scripts/release.py`）面向 Go 模块消费方发布经核验的源码版本，不附带预编译二进制：

- **预览**：手动 `workflow_dispatch` 运行，或修改 `.github/workflows/release.yml` / `.github/scripts/**` 的拉取请求，会依次执行 `preflight` 与完整 `ci.yml` 矩阵，并上传包含双语发布说明与指定版本 `go get` 命令的 `release-preview` 产物，全程不公开任何版本。
- **正式发布**：仅推送附注标签 `vX.Y.Z` 会进入发布流程。先将提交推送到 `main`，等待该提交的完整推送 `CI`（含 `Full verification`）通过后，再推送附注标签。
- **预检与发布审计**：`release.py` 要求标签为附注标签对象且指向已通过完整推送 `CI` 认证的 `main` 提交（拉取请求或仅文档 CI 结果均不满足条件），从 `doc/en-us/version-history.md` 与 `doc/zh-cn/version-history.md` 提取对应的非空 `## X.Y.Z` 章节，强制稳定版语义化版本单调递增，仅新建或续传完全一致的草稿，绝不覆盖已公开版本或有冲突的草稿，并在公开后审计 `releases/latest`。

### 运行器选择与角色隔离

默认使用 GitHub 托管运行器。对于受信任的 `main` 事件（绝不用于拉取请求），可通过 `MYGO_MACOS_ARM64_RUNNER`、`MYGO_MACOS_X64_RUNNER` 与 `MYGO_LINUX_ARM64_RUNNER`（以及共享交付脚本中的 `MYGO_MACOS_RELEASE_RUNNER`）选择 `github` 或 `self-hosted`：

- 请求 `self-hosted` 时，使用只读令牌 `MYGO_RUNNER_READ_TOKEN` 查询在线空闲运行器，仅接受同时带有 `self-hosted`、系统、架构标签，且**仅持有一个**角色标签的节点：`mygo-native`（测试）、`mygo-release`（签名）或 `mygo-apple-lab`（隔离 Linux ARM64 实验）。混标多角色的节点会被拒绝。
- 派发前若无符合条件的空闲节点，默认的 `MYGO_RUNNER_FALLBACK=github` 回退到同平台托管运行器；设为 `stop` 则直接失败。派发后由 GitHub 排队，节点中途离线时需取消并重跑。
- 自托管节点应使用仅对受信任工作流开放的一次性隔离环境，注册前先配置访问控制，外部拉取请求始终运行在托管环境中。

### 原生 macOS 检查与 Linux 宿主 Darwin 辅助验证

- **原生 macOS CI（`ci.yml` 中的 `macos-latest`）**：在 macOS 上针对真实 Darwin 接口（`LOCAL_PEERCRED`、`IOPlatformUUID` 与 APFS 卷查询、`net.Interfaces()`、`AF_UNIX` 路径长度限制）运行完整测试套件，是权威的 macOS 门禁。
- **无 SDK 的 Linux 宿主 Darwin 辅助验证（`.github/workflows/macos-under-linux.yml`、`.github/scripts/owngoal.py`）**：在 Linux 上以 `GOOS=darwin CGO_ENABLED=0` 为 `arm64` 与 `amd64` 构建全部代码包（`go build -mod=readonly ./...`），链接 `./netaddr` Darwin 测试二进制（`go test -c -mod=readonly ./netaddr`），并通过 [owngoal-dev/xcodebuild-linux-action-arm64](https://github.com/owngoal-dev/xcodebuild-linux-action-arm64/releases) 核验 Mach-O 结构与目标架构（`arm64`、`x86_64`）。
- **自动跟踪最新稳定版验证器**：每次运行自动选取已发布的最高 `vX.Y.Z` 稳定版（跨补丁、次版本与主版本比较，排除草稿、预发布/预览、未发布条目及工具链标签），检出到任务结束时自动清理的临时目录 `.github/owngoal`，并在任务摘要中记录实际使用的标签与提交。
- **运行模式与能力边界**：
  - **单次托管检查（`target=hosted-arm64` 或 `hosted-x64`）**：即使 `MYGO_MACOS_UNDER_LINUX` 为 `off`，也可在 `main` 上手动触发。该路径不使用 Apple SDK、CGO 或原生 macOS 框架、客体系统与签名密钥，也不上传发布文件；其职责是验证编译、测试二进制链接与 Mach-O 架构，而非真实 Darwin 系统调用。
  - **受控实验路径（`target=configured`）**：遵循 `MYGO_MACOS_UNDER_LINUX`（默认 `off`；`manual` 允许手动运行；`shadow` 还会随 `main` 推送运行）。客体执行仅在另行授权、带 `mygo-apple-lab` 标签且设置 `MYGO_APPLE_LAB_APPROVED=true` 的一次性自托管 Linux `aarch64` 节点上进行。默认 `adapter` 驱动向 `/opt/mygo-lab/bin/macos-under-linux` 传入 `--source`、`--output` 与 `--commit`；`MYGO_APPLE_LAB_DRIVER=idroid`（`.github/scripts/idroid-smoke.sh`）会按检出时记录的摘要校验启动器，独占锁定 `/opt/mygo-lab/guest/root` 及配套的 `/opt/mygo-lab/guest/build-ikernel/ikernel`，并要求 `TestClassifyInterfacesFiltering` 实际通过。部署前须核实适用的 Apple 授权，任务结束后销毁节点。原生 macOS 检查与发布签名保持独立。

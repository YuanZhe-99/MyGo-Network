# 第三方依赖与许可证边界

`MyGo-Network` 采用 **MIT 许可证**（[LICENSE](../../LICENSE)）发布。完整的第三方版权声明与许可证原文汇总于 [THIRD_PARTY_NOTICES.md](../../THIRD_PARTY_NOTICES.md)。

## 直接 Go 模块依赖

| 模块路径 | 版本 | 许可证 | 在 `MyGo-Network` 中的用途 |
|---|---|---|---|
| `github.com/YuanZhe-99/MyGo-Helper` | `v0.1.2` | MIT | `fsutil`（基于 `os.Root` 的原子文件写入与有界常规文件读取）及 `localipc`（`AF_UNIX` 对端凭据核验与 Windows DACL/令牌完整性检查） |
| `golang.org/x/sys` | `v0.51.0` | BSD-3-Clause | Windows 注册表与启动卷序列号查询（`nodeid`）及各平台底层套接字/进程系统调用 |
| Go 标准库 | `1.27.5` | BSD-3-Clause | 密码学哈希（`crypto/hmac`、`crypto/sha256`）、网络传输、JSON IPC 与压缩包解析 |

## 仅用于测试的工具链与维护规范

- **Android 桥接仪器测试（`androidbridge/instrumentation`）**：Android Gradle Plugin `9.5.3`、Gradle `9.9.4` 与 AndroidX Test Runner `1.7.0` 仅用于构建和运行 `BridgeRegressionTest`，不会链接进 Go 模块，也不会随模块分发给消费方。
- **MyGo 维护技能规范**（`.agents/skills/mygo-maintenance`，MIT）：为基于 MyGo 的消费端提供维护准则参考；本模块的任何 Go 包均不导入 `github.com/egoist/mygo`。

## 与 GPL 及 LGPL 外部组件的进程级隔离

- **EasyTier MyGo（`Easytier-MyGo`，GPL-3.0）**：`MyGo-Network` 绝不导入、链接或内嵌 `Easytier-MyGo` 的任何代码。消费端应用与本机安装的 `Easytier-MyGo` App 组网助手严格跨越操作系统进程边界，仅通过公开文档化的 `mygo-netbridge/v1` 本地 IPC 协议（桌面 `bridge.sock` 或 Android Binder `Os.socketpair`）通信。
- **官方 EasyTier 二进制（`etcores`，LGPL-3.0）**：`MyGo-Network` 仓库本身不内置任何 EasyTier 二进制或源码。仅当桌面消费端应用显式调用 `etcores.EnsureInstalled` 或 `etcores.Install` 时，才在运行期按需从 `https://github.com/EasyTier/EasyTier/releases` 下载官方发布压缩包、校验锁定的 SHA-256 摘要，并作为独立外部子进程遵循 EasyTier 的 LGPL-3.0 条款运行。

每当 `go.mod` 中的版本或 `etcores.PinnedTag` 变化时，须在同一提交中同步更新 [README.md](README.md) 与本文档中的版本表（含 `doc/en-us/` 对应文件）以及 [THIRD_PARTY_NOTICES.md](../../THIRD_PARTY_NOTICES.md) 中的版本标题。

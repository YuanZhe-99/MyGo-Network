# 其他 MyGo App 与第三方应用接入完整指南

本指南详细说明其他 MyGo 应用如何集成 `github.com/YuanZhe-99/MyGo-Network`，在 Windows、macOS、Linux 与 Android 四端实现统一的 `4x4` `NodeID` 节点身份、无缝对接 **EasyTier MyGo** **“App 组网助手”**（`mygo-netbridge/v1`）、避免重复建立 P2P 虚拟网，并获得自动剔除代理虚拟网卡与拦截 Fake-IP 的三层智能直连选路能力。

## 1. 接入架构分层：对等（P2P）应用与纯客户端应用

`MyGo-Network` 以同一套包契约支持两类不同定位的业务应用：

| 应用类型 | 适用应用 | 启用的传输通道 | 是否内置独立 P2P EasyTier |
|---|---|---|---|
| **对等（P2P）应用** | 远程控制、设备间同步与跨端协同类 MyGo 应用 | 1. 可选接入 **EasyTier MyGo** App 组网助手（`bridge`）<br/>2. 自动去重的应用内置 `no_tun` EasyTier（`arbitrator` + 桌面 `etcores` / Android `libeasytier_ffi.so`）<br/>3. 零自定义端口局域网 mDNS（`landisc`，`_mygo._tcp.local.`）、剔除代理 TUN 后的局域网/mDNS 与系统外部 Tailscale/EasyTier 网卡直连（`peerdisc` + `netaddr` + `endpoints` + `dialer`） | **是** — 未安装助手或助手未连接同网络时独立运行免权限 `no_tun` EasyTier；助手在线且同网时自动休眠退让 |
| **纯客户端应用** | 自建服务端客户端与纯客户端工具类应用 | 1. 经代理 TUN 过滤与 Fake-IP 拦截净化的 IP / HTTPS URL 直连（`netaddr` + `endpoints` + `dialer`）<br/>2. 可选接入 **EasyTier MyGo** App 组网助手（通过 `bridge` 直接复用 Tailscale、EasyTier、`*.mygo.internal` DNS 与无权限用户态 SOCKS5 穿透） | **否** — 不内嵌、不下载独立 P2P `easytier-core` 或 `libeasytier_ffi.so` |

无论用户是否安装 `Easytier-MyGo`，上述两类应用均可独立完整工作；当用户安装并运行 `Easytier-MyGo` 后，无需重新配对设备，也不会改变本机 `NodeID`，即可自动升级获得多引擎组网与 Tailscale 互通能力。

## 2. 统一 `4x4` `NodeID`、Android 跨 APK 身份共识与旧版 9 位 ID 平滑迁移

### 2.1 计算本机 `NodeID` 与解析单输入框连接目标

每台设备对外统一展示唯一一个 64 位 `NodeID`，标准排版为四组 4 位小写十六进制字符（如 `e4a9 1c08 7b3d 2f10`）。卸载重装应用、清空应用配置或在桌面用户态与特权助手之间切换运行方式均不会改变 `NodeID`，仅在重装操作系统（或手机恢复出厂设置）时才会重新生成。各应用自身的密码学认证私钥（`Ed25519`、`ML-DSA-65`、ECDSA、TLS 1.3 证书）必须继续保存在各自独立的 CSPRNG 随机密钥文件中，严禁由 `NodeID` 派生私钥。

当界面提供“单输入框”同时支持输入 `4x4` `NodeID`、旧版 9 位十进制主机 ID（`nodeid.KindLegacyKyokaiID`）或直连 IP / 域名 / URL 时，统一调用 `nodeid.ParseTarget` 无歧义分类：

```go
package netsetup

import (
	"fmt"

	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

func InitIdentityAndParseInput(userInput string) error {
	selfID, err := nodeid.LocalNodeID()
	if err != nil {
		return err
	}
	// Format groups digits for display. Hex returns the compact identifier for storage and transport.
	fmt.Println("This device NodeID:", selfID.Format(), "hex:", selfID.Hex())

	target, err := nodeid.ParseTarget(userInput)
	if err != nil {
		return err
	}
	switch target.Kind {
	case nodeid.KindNodeID:
		// Dial peer by 64-bit unified NodeID (target.NodeID)
	case nodeid.KindLegacyKyokaiID:
		// 9-digit legacy host ID (target.LegacyID, e.g. "482916735")
	case nodeid.KindAddress:
		// Direct IPv4, [IPv6], host:port, .local, .ts.net, .et.net, or URL (target.Address)
	}
	return nil
}
```

### 2.2 Android `MyGoIdentityProvider`（无需更换现有 APK 签名证书的“最早时间戳胜出”共识）

Android 8.0+ 的 `Settings.Secure.ANDROID_ID` 与签名密钥相关。只要保留较早记录的可信提供方持续可访问，不同签名的应用就能收敛到同一 `4x4` `NodeID`。离线独立安装时初始结果可能不同，清除全部记录后也无法保证恢复旧共识。各宿主使用 `androidbridge/android/*.kt` 模板。

1. **发现**。导出 `${applicationId}.mygo.netid` 对应的 `MyGoIdentityProvider`，声明 `com.yuanzhe.mygo.action.IDENTITY_PROVIDER` 动作及匹配的 `<queries>`。只有动作查询成功、且定向查询证实本机已启用并导出的提供方未被索引时，才枚举可见提供方。
2. **信任**。`MyGoCertAllowlist` 逐一核对 `apkContentsSigners` 的当前签名是否在已登记的指纹中。仅可调试宿主额外接受完整相同的当前签名集合。与调用 UID 关联的其他包均须通过验证。桥接在绑定前和连接回调时比对 UID、安装及更新时间和当前签名，绑定失效时清除安装状态缓存。
3. **双向 `Earliest-Timestamp Wins`（最早时间戳胜出）收敛与跨机备份防碰撞**：
   - `<filesDir>/mygo_node_id.json` 只由一方管理。使用 `MyGoIdentityConsensus` 时，给 `RegisterNativeProvider` 传入空状态目录。仅用 Go 的宿主可将独立目录交给 `androidbridge.ResolveIdentity`，由它在进程内串行完成读取、比较和原子写入。两种实现均在接受备份记录前核对 `self_android_id` 与当前手机的 `ANDROID_ID`。请在 Android 备份规则（`android:fullBackupContent` / `dataExtractionRules`）中排除此文件。
   - 调用兄弟 Provider（`ContentProvider.call("get_node_id", null, extras)`）时，调用方会在 `extras` 中附带自身当前有效的本地记录（`caller_node_id`、`caller_created_at_ms`）。接收侧 `MyGoIdentityProvider` 读取（或即时派生并持久化）自身记录，忽略超过 `now + 5min`（`IdentityMaxFutureSkew`）的远未来时间戳；若调用方时间戳更早，则将胜出记录绑定至**接收方自身**的 `self_android_id` 原子落盘，并在本机 `NodeID` 变更时触发可选的 `MyGoIdentityConsensus.onConverged` 回调，最后在应答 `Bundle` 中返回胜出的 `(node_id, created_at_ms)`。
   - 若本应用是该手机上安装的第一个 MyGo 应用，则由 `HMAC-SHA256("mygo/node-id/v1", "android\x00" + lower(self_android_id))[:8]` 生成初始 `node_id` 与时间戳，后续安装且能与之通信的可信应用可以继承同一 `NodeID`。
   - Android 启动初始化阶段先通过 `nodeid.RegisterAndroidProvider(...)` 注入共识结果，随后业务层调用 `nodeid.LocalNodeID()` 即可与桌面端保持完全统一的代码路径。`MyGoIdentityConsensus.resolve(context, force = false)` 在内存中缓存收敛结果并施加 10 分钟冷却期（`MIN_RECONCILE_INTERVAL_MS`），避免 Binder 事务与 Activity 生命周期切换反复扫描 `PackageManager` 与 `ContentResolver`。

### 2.3 旧版 9 位数字主机 ID 隐藏兼容与控制端原地自动升级

原先使用 9 位十进制主机 ID（`nodeid.KindLegacyKyokaiID`）的应用在全面切换至 `4x4` `NodeID` 时，可通过以下机制保持对旧版控制端零失联且已保存凭据免重新输入：

1. **旧 9 位 ID 收拢至设置页**：应用主界面、连接输入框提示与设备历史卡片**仅展示 `4x4` `NodeID`**。原由 `Ed25519` 公钥派生的 9 位十进制 ID（如 `482 916 735`）仅在**设置 › 兼容性 › 旧版兼容 ID**中只读展示，并通过 `ServiceRegistration.Meta["kyokai_legacy_id"]` 登记，使旧版控制端仍可通过 `bridge.ResolveQuery{MetaKey: "kyokai_legacy_id", MetaValue: "482916735"}` 解析已升级的被控主机。
2. **旧版主机广播**。仅在旧版控制端依赖独立引擎通告时启用 `KeepLegacyHostBroadcast`。此时即使助手网络匹配，仍返回 `RunStandalone` 并标记 `LegacyBroadcastActive`。全部控制端支持新发现方式后即可关闭。
3. **控制端历史记录原地自动升级（In-Place Promotion）**：握手报文在主机 `Ed25519 + ML-DSA-65` 双重签名保护下携带 8 字节 `mygo_node_id`。当新版控制端连接（或发现）一台此前以 9 位旧 ID 保存的被控主机并验签确认其 `mygo_node_id` 后，立即在原子事务内将本地已保存主机凭据、已知主机公钥指纹、自定义别名与显示配置的主键从 9 位旧 ID 原地升级替换为 `16-hex` `NodeID`（内部保留 `legacy_id` 防重映射）。

## 3. 接入 EasyTier MyGo “App 组网助手”（`mygo-netbridge/v1`）

当本机安装并运行了开启 **App 组网助手** 的 **EasyTier MyGo** 时，支持该功能的应用通过 `github.com/YuanZhe-99/MyGo-Network/bridge` 自动挂接：

- **桌面端（`bridge.sock`）**：`bridge.NewDefaultClient()` 按序探测 `bridge.DefaultSocketPaths()`（优先连接特权助手的 `SystemSocketPath()`，未安装助手时自动回退至当前用户守护进程的 `UserSocketPath()`）。`bridge.sock` 与 `Easytier-MyGo` 的管理套接字 `ctl.sock` 严格物理隔离：由 `MyGo-Helper/localipc` 校验当前桌面用户身份，绝不暴露 `network_secret` 或 `tailscaled.state`，在**免授权**（`DataplaneUserspaceSOCKS5`）、**随界面**与**后台服务**（`DataplaneTUN` 或 `DataplaneUserspaceSOCKS5`）下体验完全一致。
- **Android 端（`BridgeService` + `Os.socketpair` 双数据面完整版）**：在 Android 初始化时通过 `bridge.RegisterPlatformDialer` 注册 Binder `Os.socketpair(AF_UNIX, SOCK_STREAM)` 拨号器。以 `BIND_AUTO_CREATE` 绑定 `com.yuanzhe.easytiermygo.BridgeService` 可在后台无界面拉起 `Easytier-MyGo`（`HostImpl.startHeadless`）、校验调用方 APK 当前全部活跃签名证书是否在官方 MyGo SHA-256 白名单内、在绑定期间自动豁免 Android 12+ 后台进程冻结器（Cached-App Freezer），并在**零本地 `127.0.0.1` 端口暴露**的前提下同时支持两种数据面：
  - **模式 A（`DataplaneAndroidVPN`）**。使用内核路由前检查 `CallerRouted`。未获路由的调用方需要代理。
  - **模式 B（`DataplaneAndroidUserspace`）**。其他 VPN 占用系统槽位或用户选择共存模式时，组网 TCP 和 UDP 通过 SOCKS5 传输。虚拟 TCP 入站能力单独协商。
- **生命周期（`bridge.Manager`）**。按实际可见性设置 `InitialForeground`，后续变化传给 `SetForeground`。初始隐藏的客户端从挂起状态启动。初始隐藏且配置了服务的被动监听端启动时不订阅拓扑。短时操作用 `EnsureAwake` 获取活跃状态，长会话期间持有 `AcquireActivity`，结束时调用返回的释放函数。
  - **`BackgroundSuspend`**。最后一个活动引用释放时立即归还唤醒租约。界面隐藏且无活动达到 `IdleGrace`（默认 15 秒）后，管理器先关闭订阅、注册和入站等待，再调用 `OnIdleSuspend`。用 `OnWake` 恢复挂起的工作。
  - **`BackgroundPassiveInbound`**。相同宽限期结束后保留服务注册，关闭拓扑订阅并清空对端列表。`watch.capabilities` 无需扫描对端即可通知路由变化。调用 `SetService(nil)` 移除服务后即可完全挂起。被动监听空闲时不持有租约。
  - **按网络唤醒**。已知目标时，支持 `wake.scoped` 的助手可接收 `service.register.scoped` 和 `lease.acquire.scoped`，请求中的 `wake_network_id` 必须从当前网络列表选取且不能为空。范围只限制待机唤醒，不改变鉴权、服务可见性和传输路径选择。缺少范围或处理程序不支持时请求失败，不会取得全局租约。关闭会话即释放需求。Android 上的 `android.trusted_wifi` 代表本机策略暂停。匹配同一网络的 EasyTier 客户端可暂停自带核心，不应假定路由器提供入站访问。
  - **入站流归属**。等待 TCP 入站需要已确认的 TCP 服务注册、`OnInbound` 和 `SupportsInboundTCP`（需要转发且声明了 `listen.accept.tcp`）。`ListenFilter` 可进一步限制接收。`ManagerSnapshot` 中的 `InboundListening` 表示正在等待接入，`InboundConfirmed` 需要实际成功接收流。交给 `OnInbound` 的流由接收方负责关闭，管理器退出后也一样。
- **操作系统动态端口与统一三通道发现（`endpoints.ListenDynamicTCP`、`landisc`、`peerdisc`）**：使用 `endpoints.ListenDynamicTCP(host, preferredPort)`（当 `preferredPort` 为 `0` 或被占用时自动回退至操作系统分配空闲端口）并启用通道 3 局域网 mDNS（`peerdisc.Config{EnableLAN: true}`，底层由 `landisc` 复用共享 `SO_REUSEADDR`/`SO_REUSEPORT` `224.0.0.251:5353` 与 `_mygo._tcp.local.` 实现），彻底告别硬编码兄弟应用 TCP 与 UDP 端口表。在 `bridge.ServiceRegistration`、32 字节紧凑通道 2 网格主机名 `peerdisc.FormatMeshHostname(service, nodeIDHex, actualPort)`（`<svc>-<16hex>-<4hexport>`）与通道 3 局域网 mDNS（`Engine.SetLocalAdvertisement(actualPort, displayName, platform, meta)`——仅活跃期被动打开 `:5353`，调用 `Engine.SetSuspended(true)` 时自动发送 `TTL=0` 离线告别报文并彻底关闭套接字）中同时通告实际动态端口。`peerdisc.Engine` 在 O(N) 纯内存 `BuildSnapshot` 中自动合并通道 1（`ChannelBridge`）、通道 2（`ChannelStandalone`）与通道 3（`ChannelLAN`，`NetworkID: "lan"`，`NetworkName: "LAN"`），而 `Refresh` 与 `ResolveNodeID` 则并行执行 `<450ms` 临时端口 `landisc.Query` 查询与通道 1/2 解析，即使完全没有 `EasyTier MyGo` 和内置 EasyTier 也能在同一局域网下将 `4x4` `NodeID` 快速解析至 `<lan_ip>:<dynamic_port>`。

```go
package netsetup

import (
	"context"
	"net"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
)

// Pass the bound listener's actual port and the current UI visibility.
func ConnectAssistant(ctx context.Context, reg bridge.ServiceRegistration, visible bool, serve func(net.Conn)) *bridge.Manager {
	mgr := bridge.NewManager(bridge.ManagerConfig{
		Service:           &reg,
		InitialForeground: visible,
		BackgroundPolicy:  bridge.BackgroundPassiveInbound,
		OnInbound: func(c net.Conn) {
			defer c.Close()
			serve(c) // Authenticate the peer before handling requests.
		},
	})
	mgr.Start(ctx)
	return mgr
}

// Run from the session owner for the duration of an active transfer.
func Transfer(mgr *bridge.Manager, send func() error) error {
	release := mgr.AcquireActivity("transfer")
	defer release()
	return send()
}
```

## 4. 避免重复建立 P2P 网络（`arbitrator` + `netkey`）与按需共享内核（`etcores`）

对等 MyGo 应用支持在应用内配置免权限 `no_tun` EasyTier 网络，以便在未安装 `Easytier-MyGo` 的机器上开箱即用。而当同一台设备上已运行 `Easytier-MyGo` 并连接了相同网络时，若两个进程同时对同一张网格建网，会白白浪费内存、电量与 NAT 端口。

- **网络匹配**。将 `netkey.EasyTierKey(name, secret).PublicID()` 与已连接网络的 `NetworkStatus.PublicNetID` 比对。仅凭 `HubMatched` 不能决定托管。匹配网络仍连接但失去必需的入站能力时，立即选择 `RunStandalone`。托管后失去匹配则按 `DefaultDisconnectDebounce` 防抖（3 秒）。
- **按需下载并共享官方 EasyTier 内核（`etcores`）**：桌面端对等应用**仅**在至少存在一个 `RunStandalone` 网络时才调用 `etcores.EnsureInstalled`（纯客户端应用绝不调用）。`etcores` 优先复用用户级共享目录 `etcores.SharedDir()` 中已校验的内核；仅在缺失时才从 GitHub Releases 按需拉取锁定的 `v2.7.2` 官方压缩包，严格核对 SHA-256 摘要后通过 `MyGo-Helper/fsutil` 原子写入 `easytier-core` 与 `easytier-cli`，使同一台电脑上的多款 MyGo 应用共享同一份官方内核，避免重复下载多份二进制。

```go
package netsetup

import (
	"context"
	"runtime"

	"github.com/YuanZhe-99/MyGo-Network/arbitrator"
	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/etcores"
)

func ReconcileStandaloneMesh(
	ctx context.Context,
	arb *arbitrator.Arbitrator,
	hubStatus *bridge.Status,
	appNets []arbitrator.NetworkConfig,
) error {
	evals := arb.Evaluate(appNets, hubStatus)

	needStandaloneCore := false
	for _, ev := range evals {
		if ev.Decision == arbitrator.DelegatedToHub {
			// Stop the local instance for ev.NetworkID.
			continue
		}
		needStandaloneCore = true
	}

	if !needStandaloneCore {
		return nil
	}

	// Download & verify official EasyTier v2.7.2 core on demand into the shared per-user MyGo cache.
	asset, ok := etcores.PinnedAsset(runtime.GOOS, runtime.GOARCH)
	if !ok {
		return etcores.ErrUnsupportedTarget
	}
	core, err := etcores.EnsureInstalled(ctx, etcores.Options{}, asset)
	if err != nil {
		return err
	}
	_ = core.CoreBinary // Launch standalone no_tun easytier-core for RunStandalone networks
	return nil
}
```

## 5. 三层地址选路、融合哨兵与代理网卡剔除、Fake-IP 拦截及智能拨号（`netaddr`、`endpoints`、`dialer`）

所有 MyGo 应用（无论是对等应用还是纯客户端应用）统一通过 `netaddr`、`endpoints` 与 `dialer` 发现和拨号对端地址：

1. **净化本机与对端候选地址（`netaddr`）**：
   - `netaddr.DetectLocalEndpoints` 接收当前助手状态或 nil，只投影可用端点，排除代理、蜂窝网、虚拟桥、Fake-IP 和内部服务地址。链路变化时调用 `InvalidateLocalCache`。显式诊断才使用 `ProbeLocalEndpoints`，它在未提供状态时可主动连接助手，还可能调用系统解析与命令行工具。挂起或禁用助手时不要调用。
   - `netaddr.FilterRemoteEndpoints` 严格清洗对端上报的地址列表，除非已通过密码学验签确认对端就是本机自身（`AllowLoopback: true`），否则**绝不**采纳 `127.0.0.1` 或 `::1`，彻底杜绝用户态 `no_tun` 引擎将远端连接改写为回环来源地址所引发的自连死锁陷阱。
   - 在 Android 11+（`targetSdk 36`）上，通过 `netaddr.RegisterInterfaceProvider` + `androidbridge.ToInterfaceSnapshots` 注入 `ConnectivityManager` 链路快照，绕过系统对普通应用直接读取 `NETLINK_ROUTE` 套接字的权限封锁。
2. **三层地址分级与并行窗口竞速（`endpoints`）**：
   - **第一层（`endpoints.TierLocalManual`）**：本机用户针对该对端显式填写的手动覆盖地址。
   - **第二层（`endpoints.TierPeerManual`）**：对端显式配置并对外公布的公网 IP / DDNS / 端口映射地址。
   - **第三层（`endpoints.TierAuto`）**：由 `bridge.Resolve` 返回的组网虚拟 IP 与 `<host>.<net>.mygo.internal` 作用域域名、自建 EasyTier 虚拟 IP、系统外部 Tailscale/EasyTier MagicDNS 域名（`*.ts.net`、`*.et.net`），以及经反向核验的局域网与 `.local` 地址。
   - `endpoints.ProbeParallel` 并行探测所有候选地址，跨层提供 `1500 ms` 优先保护窗口，同层内提供 `150 ms` 择优保护窗口。
3. **防 Fake-IP 污染与透明 SOCKS5 穿透拨号（`dialer`）**：
   - 将用户手填或自动发现的域名原样交给 `DialContext` 或 `DialUDP`，避免通过系统预解析，包括调用 `net.ResolveUDPAddr`。直连组网域名使用 `HubDNSAddr`（或桥接发现的 `Status.DNSAddr`）。没有助手 DNS 时，`*.ts.net` 使用 `TailscaleDNSAddr`，`*.et.net` 使用 `EasyTierDNSAddr`，`*.mygo.internal` 返回错误。专用解析器缺失、查询失败或没有可用结果时均禁止回退到系统 DNS。仅直连普通域名使用 `SystemLookupIP`。
   - 有代理入口时，`ForceProxy` 优先于 `ShouldProxy`，后者替换默认的组网域后缀和 CGNAT 匹配规则。显式配置代理入口并指定任一策略会跳过桥接发现，直连路径需显式提供 DNS。必须走代理的路径应设置 `ForceProxy`，缺少入口时返回 `ErrNoProxy`。SOCKS5 远端解析 TCP 和 UDP 域名。将 `DialUDP` 返回的 `net.Addr` 原样传给 `WriteTo`。下例假定网络唯一且归属明确。多网时应在拨号前对每个候选调用 `ProxyScope`。

```go
package netsetup

import (
	"context"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/dialer"
	"github.com/YuanZhe-99/MyGo-Network/endpoints"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
)

func DialBestPeerEndpoint(
	ctx context.Context,
	client *bridge.Client,
	st *bridge.Status,
	manualAddrs []string,
	remoteAddrs []netaddr.Endpoint,
) (endpoints.Candidate, error) {
	useBridgeProxy := st != nil && dialer.RequiresProxy(*st)

	var hubDNS string
	if st != nil {
		hubDNS = st.DNSAddr
	}
	var opener dialer.ProxyConnOpener
	if useBridgeProxy {
		opener = client.OpenSOCKS5
	}

	d := dialer.New(dialer.Config{
		Bridge:        client,
		OpenProxyConn: opener,
		HubDNSAddr:    hubDNS,
	})

	pe := endpoints.PeerEndpoints{
		ManualAddrs: manualAddrs,
		Remote:      remoteAddrs,
		DefaultPort: "443",
	}
	outcome, err := endpoints.ProbeParallel(ctx, pe.Ranked(), endpoints.ProbeOptions{}, func(pCtx context.Context, c endpoints.Candidate) (string, int, error) {
		t0 := time.Now()
		conn, err := d.DialContext(pCtx, "tcp", c.Addr)
		if err != nil {
			return "", 0, err
		}
		_ = conn.Close()
		return c.Addr, int(time.Since(t0).Milliseconds()), nil
	})
	if err != nil {
		return endpoints.Candidate{}, err
	}
	return outcome.Winner, nil
}
```

## 6. 兄弟应用统一网络设置界面与 Android 清单接入核对表

为保证用户在全系 MyGo 应用中获得一致、直观的网络体验，建议在应用的“网络设置”页统一呈现以下四个标准区块：

| 界面区块 | 应展示的核心信息与交互控件 |
|---|---|
| **本机节点卡片** | 标准排版的 `4x4` `NodeID`（`e4a9 1c08 7b3d 2f10`）与一键复制按钮，附带实时 **App 组网助手**状态徽标（`已连接 EasyTier MyGo · 共享 N 个网络`、`Android 无 VPN 用户态协同` 或 `独立运行模式`）。 |
| **内置 EasyTier 组网** *（仅对等应用）* | 应用内配置的 `no_tun` EasyTier 网络列表；当 `arbitrator` 判定为 `DelegatedToHub` 时自动标注 `已由 EasyTier MyGo 组网助手托管（免重复建网）`。纯客户端应用省略此区块。 |
| **本机可达与对外公布地址** | 以只读标签展示经 `netaddr` 剔除代理 TUN 后的有效局域网、`.local`、`.ts.net`、`.et.net` 与 `.mygo.internal` 地址，并提供可选的**对外公布地址（第二层 Tier 2）**输入框供配置公网 DDNS / 端口映射。 |
| **对端三层地址详情** | 按已配对设备分别展示第一层（本机手动覆盖）、第二层（对端公布地址）与第三层（组网助手 / 自建组网 / 局域网自动发现）候选端点、实时 RTT 延迟及当前生效标记。 |

## 7. 生命周期与路径归属

### 7.1 被动快照与按需发现

`ReadLocalEndpoints` 单独返回枚举错误。成功取得的空快照会撤回旧集合。暂时失败时可保留上次观察结果，但已退役的网络和监听器除外。`peerdisc.Snapshot` 只在 `ValidUntil` 之前有效，到期后按需重建被动视图。

禁用助手时设置 `Input.DisableBridge`，只读时用 `PassiveOnly`。定向解析仅在 `AllowProbeSweep` 开启时探测未知身份设备。空上下文不能发起主动发现。更换网络或服务时清除引擎缓存，空闲时用 `SetSuspended` 取消旧工作。仅覆盖网变化时使用 `Engine.InvalidateOverlay` 保留独立的局域网租期，物理链路改变时使用 `Engine.InvalidateCache`。

### 7.2 限定网络范围的代理、对端路径与回环投递

将所选本地网络的 `NetworkStatus.ID`、当前状态和对端路径传给 `bridge.ProxyScope`。范围非空时必须调用 `OpenSOCKS5ForNetwork`，确认回显的网络 ID 完全一致后才能发送目标。逐网检查 `ScopedSOCKS5`。仅在调用成功且范围为空时允许使用旧版 `OpenSOCKS5`。范围判定出错、回显缺失或不匹配时拒绝该路径，禁止改用无范围代理或直连。路由变化时调用 `Dialer.InvalidateStatus`，并重新创建保存了旧解析器或代理入口的配置。

用 `SplitPeerPaths` 保留 `PeerRecord.Paths` 各路径自己的服务。禁止跨路径借用端口或按位置拼接旧版数组。完整空快照撤回全部对端，重连后修订号重新计数。通过 `DiscoveredEndpoint.Meta` 读取特定地址和端口所附带的注册信息：同一设备可运行同名服务的多个实例，因此认证全程应保持网络、地址、端口和身份依据的对应关系。

设置 `RequireInboundTCP` 时，已连接且 `CapabilitiesKnown` 为真的网络必须在仲裁视图中具有 `InboundTCP` 能力。能力未知时，也可通过调用方已获路由或 `SupportsInboundTCP` 判定入站支持。

对于能接收 IPv4 回环流量的监听器，先核对 `ManagerSnapshot.RegisteredServicePort` 是否等于当前非零监听端口，再将原始状态和当前监听端口传给 `bridge.WithLoopbackTCP`。只有在线、提供逐网代理且 `loopback_tcp_ports` 精确包含该端口的网络才符合条件。监听器或网络变化后须丢弃派生视图。系统路由、虚拟接收能力和原始快照均保持不变。

### 7.3 独立实例、监听器与探测

每个应用身份使用一个 `orchestrator.Manager`。调用 `Apply` 时提交严格递增版本的完整快照，仅有效配置变化时调整 `Intent.Config`。向原生层原样传递仲裁结果，包括断连防抖期间的暂停决策。需要入站服务时设置 `NetworkConfig.RequireInboundTCP`，避免委托给仅支持出站的连接。`UpdatePaths` 独立更新 DNS 与路由版本，无需重启实例。

使用 `ListenStoredTCP` 持有真实监听器，在就绪后保存端口，成功后才注册。结果持有套接字时使用 `ProbeParallelWithPolicy` 并提供 `Discard`。默认最多并行两次尝试，每批最多 32 个候选。建连失败后传入失败端点，调用一次 `ResolveAfterFailure`。发现之后仍需业务认证：`Verified` 代表服务探针成功，`Evidence` 区分线索、网络证明、服务探测与业务认证。

### 7.4 内核租约与诊断

`AcquireInstalled` 持有跨进程租约，核心与 CLI 退出后再释放。缓存按标签、平台和内容分代存放，租约持有期间调用 `Remove` 会返回 `ErrInUse`。

显式诊断时，`etcores.AcquireCachedCLI` 校验本地 CLI 摘要并持有租约直至释放。它会跳过缺少 CLI 摘要的旧清单，且不会下载核心。外部 EasyTier CLI 缺失、执行失败或输出不可用时，诊断可尝试已校验的缓存副本。每次尝试最多 550 毫秒且受调用方总期限约束，失败结果缓存 30 秒，网络失效时提前清除。

### 7.5 管理器关闭

`SetEnabled(false)` 异步清理资源，之后仍可重新启用。永久关闭时，在回调内调用 `RequestClose`，仅由外部所有者调用 `WaitClosed`。后者等待工作协程、通知和一次性 `OnClose` 回调完成，父上下文取消触发的关闭也遵循此约定。

### 7.6 Android 源码导出

通过 `androidbridge.KotlinSources(namespace, identityOnly)` 离线导出 Android 源码，并在 CI 中按固定模块版本逐字节比对。宿主负责 Manifest 注入、包变化通知以及已交付描述符的关闭。自带桥接服务的宿主使用 `identityOnly`。发布版对照官方集合核验全部当前签名，调试版还可接受完全一致的签名集合。

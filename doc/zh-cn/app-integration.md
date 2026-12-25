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
	// UI display: "e4a9 1c08 7b3d 2f10"; wire/storage key: "e4a91c087b3d2f10"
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

在 Android 8.0+ 上，不同签名证书的 APK 读取到的 `Settings.Secure.ANDROID_ID` 彼此不同。为了在**不更换现有各应用 APK 签名证书**的前提下，确保同一台手机上所有支持该功能的 MyGo 应用与 `Easytier MyGo` 无论按何种先后顺序安装（哪怕半年后才加装 `Easytier MyGo`）都拥有**完全相同且中途绝不跳变的 `4x4` `NodeID`**，每款 Android 应用均在自有原生插件中合入 `androidbridge/android/*.kt` 参考模板：

1. **Manifest `ContentProvider` 与双重兄弟发现**：应用声明导出 `MyGoIdentityProvider`（authority 为 `${applicationId}.mygo.netid`），携带 `<intent-filter><action android:name="com.yuanzhe.mygo.action.IDENTITY_PROVIDER" /></intent-filter>` 与对应的 `<queries>` 声明。运行期 `MyGoIdentityConsensus` 同时结合 `PackageManager.queryIntentContentProviders(Intent(ACTION_IDENTITY_PROVIDER))` 与扫描可见导出 Provider 中以 `.mygo.netid` 结尾权威名的 `PackageManager.getInstalledPackages(GET_PROVIDERS)` 回退策略，避免在不对 `<provider>` 索引 `<intent-filter>` 的定制 OEM Android ROM 上漏发现兄弟应用。
2. **预置多签名证书 SHA-256 白名单鉴权**：`MyGoCertAllowlist` 默认预置官方发布版 APK 的当前有效签名证书 SHA-256 指纹（`DEFAULT_OFFICIAL_SHA256`，与 Go 侧 `DefaultOfficialCertFingerprints()` 及 `NewOfficialCertAllowlist()` 保持一致）。`MyGoIdentityProvider.call("get_node_id")` 与 `MyGoIdentityConsensus.resolve` 均通过 `PackageManager.GET_SIGNING_CERTIFICATES`（`apkContentsSigners`）校验对端全部当前有效签名证书是否命中白名单（非官方签名 APK 一律拒绝；Debug 或同签名构建额外允许同签名对端互访）。
3. **双向 `Earliest-Timestamp Wins`（最早时间戳胜出）收敛与跨机备份防碰撞**：
   - 应用启动时，`androidbridge.ResolveIdentity` 与 `MyGoIdentityConsensus` 读取本地 `<filesDir>/mygo_node_id.json`（记录 `{node_id, self_android_id, created_at_ms}`）。若 `self_android_id` 与当前手机的 `ANDROID_ID` 不一致（例如通过云备份恢复到了新手机上），立即自动作废旧缓存；同时应在 Android 备份规则（`android:fullBackupContent` / `dataExtractionRules`）中排除 `mygo_node_id.json`。
   - 调用兄弟 Provider（`ContentProvider.call("get_node_id", null, extras)`）时，调用方会在 `extras` 中附带自身当前有效的本地记录（`caller_node_id`、`caller_created_at_ms`）。接收侧 `MyGoIdentityProvider` 读取（或即时派生并持久化）自身记录，忽略超过 `now + 5min`（`IdentityMaxFutureSkew`）的远未来时间戳；若调用方时间戳更早，则将胜出记录绑定至**接收方自身**的 `self_android_id` 原子落盘，并在本机 `NodeID` 变更时触发可选的 `MyGoIdentityConsensus.onConverged` 回调，最后在应答 `Bundle` 中返回胜出的 `(node_id, created_at_ms)`。
   - 若本应用是该手机上安装的第一个 MyGo 应用，则由 `HMAC-SHA256("mygo/node-id/v1", "android\x00" + lower(self_android_id))[:8]` 生成初始 `node_id` 与时间戳，后续安装的任何兄弟应用都会自动继承同一 `NodeID`。
   - Android 启动初始化阶段先通过 `nodeid.RegisterAndroidProvider(...)` 注入共识结果，随后业务层调用 `nodeid.LocalNodeID()` 即可与桌面端保持完全统一的代码路径。`MyGoIdentityConsensus.resolve(context, force = false)` 在内存中缓存收敛结果并施加 10 分钟冷却期（`MIN_RECONCILE_INTERVAL_MS`），避免 Binder 事务与 Activity 生命周期切换反复扫描 `PackageManager` 与 `ContentResolver`。

### 2.3 旧版 9 位数字主机 ID 隐藏兼容与控制端原地自动升级

原先使用 9 位十进制主机 ID（`nodeid.KindLegacyKyokaiID`）的应用在全面切换至 `4x4` `NodeID` 时，可通过以下机制保持对旧版控制端零失联且已保存凭据免重新输入：

1. **旧 9 位 ID 收拢至设置页**：应用主界面、连接输入框提示与设备历史卡片**仅展示 `4x4` `NodeID`**。原由 `Ed25519` 公钥派生的 9 位十进制 ID（如 `482 916 735`）仅在**设置 › 兼容性 › 旧版兼容 ID**中只读展示，并通过 `ServiceRegistration.Meta["kyokai_legacy_id"]` 登记，使旧版控制端仍可通过 `bridge.ResolveQuery{MetaKey: "kyokai_legacy_id", MetaValue: "482916735"}` 解析已升级的被控主机。
2. **智能按需保留旧版主机名广播（`KeepLegacyHostBroadcast`）**：纯控制端构建（如移动端控制端）以及未开启远程被控的桌面端将 `KeepLegacyHostBroadcast` 设为 `false`，检测到 `Easytier-MyGo` 已连接相同网络时立即 100% 停用内置 EasyTier。开启了远程被控的桌面端默认设置 `KeepLegacyHostBroadcast: true`，保留轻量被控实例继续向未升级的旧控制端广播旧版网格主机名，同时外出连接优先走 App 组网助手；当所有已授权受信任设备均使用新协议连接过后，设置页提示用户可一键关闭该兼容广播。
3. **控制端历史记录原地自动升级（In-Place Promotion）**：握手报文在主机 `Ed25519 + ML-DSA-65` 双重签名保护下携带 8 字节 `mygo_node_id`。当新版控制端连接（或发现）一台此前以 9 位旧 ID 保存的被控主机并验签确认其 `mygo_node_id` 后，立即在原子事务内将本地已保存主机凭据、已知主机公钥指纹、自定义别名与显示配置的主键从 9 位旧 ID 原地升级替换为 `16-hex` `NodeID`（内部保留 `legacy_id` 防重映射）。

## 3. 接入 EasyTier MyGo “App 组网助手”（`mygo-netbridge/v1`）

当本机安装并运行了开启 **App 组网助手** 的 **EasyTier MyGo** 时，支持该功能的应用通过 `github.com/YuanZhe-99/MyGo-Network/bridge` 自动挂接：

- **桌面端（`bridge.sock`）**：`bridge.NewDefaultClient()` 按序探测 `bridge.DefaultSocketPaths()`（优先连接特权助手的 `SystemSocketPath()`，未安装助手时自动回退至当前用户守护进程的 `UserSocketPath()`）。`bridge.sock` 与 `Easytier-MyGo` 的管理套接字 `ctl.sock` 严格物理隔离：由 `MyGo-Helper/localipc` 校验当前桌面用户身份，绝不暴露 `network_secret` 或 `tailscaled.state`，在**免授权**（`DataplaneUserspaceSOCKS5`）、**随界面**与**后台服务**（`DataplaneTUN` 或 `DataplaneUserspaceSOCKS5`）下体验完全一致。
- **Android 端（`BridgeService` + `Os.socketpair` 双数据面完整版）**：在 Android 初始化时通过 `bridge.RegisterPlatformDialer` 注册 Binder `Os.socketpair(AF_UNIX, SOCK_STREAM)` 拨号器。以 `BIND_AUTO_CREATE` 绑定 `com.yuanzhe.easytiermygo.BridgeService` 可在后台无界面拉起 `Easytier-MyGo`（`HostImpl.startHeadless`）、校验调用方 APK 当前全部活跃签名证书是否在官方 MyGo SHA-256 白名单内、在绑定期间自动豁免 Android 12+ 后台进程冻结器（Cached-App Freezer），并在**零本地 `127.0.0.1` 端口暴露**的前提下同时支持两种数据面：
  - **模式 A（`DataplaneAndroidVPN`）**：`MyGoVpnService` 持有系统 `tun0`（默认将官方同系列应用纳入路由并上报 `Status.CallerRouted = true`），外出连接可直接通过系统内核路由或 `OpenSOCKS5` 访问虚拟网。
  - **模式 B（`DataplaneAndroidUserspace`，与 Clash 等第三方 VPN 100% 共存）**：当 Clash、Sing-box 等应用抢占系统唯一 `VpnService` 触发 `onRevoke()`，或用户在 `Easytier-MyGo` 中开启**无系统 VPN 协同模式**时，`Easytier-MyGo` 保持 `libeasytier_ffi.so`、`tsnet` 与 `netmux` 在纯用户态内存 gVisor `UserspaceStack` 上持续运行。业务应用的外出 TCP（`CONNECT`）与 UDP（`UDP ASSOCIATE` 流内长度前缀 RFC 1928 帧）全部经由 `client.OpenSOCKS5` 穿透，而通过 `RegisterServiceSession` 登记的本机监听端口则直接通过 `client.ListenInbound` 接收远端入站虚拟连接。
- **角色感知零轮询生命周期管理（`bridge.Manager`）与极致省电**：避免周期轮询 `Status`/`Peers` 或常驻 24/7 唤醒租约，按应用角色选用 `bridge.NewManager` 的两种 `BackgroundPolicy` 策略：
  - **`bridge.BackgroundSuspend`** *（客户端角色应用默认）*：仅在前台或持有活跃活动租约（`AcquireActivity`）期间维持单条 `OpWatch` 流。退至后台且活跃活动计数为 0 满 `IdleGrace`（`15s`）后，自动关闭 `OpWatch`、`ServiceRegistration` 与 `ListenInbound`，触发 `Arbitrate(nil)` 并调用 `OnIdleSuspend`（Android 上调用 `androidbridge.IdleSuspendHook()` / `MyGoBridgeClient.close()` 执行 `unbindService`），使 `Easytier-MyGo` 顺利进入零功耗 `StateStandby` 且 Android 缓存应用冻结器以 0% CPU 冻结闲置应用。
  - **`bridge.BackgroundPassiveInbound`** *（需要在后台响应远端主动拨入的服务端角色应用）*：退至后台且无活跃活动满 `IdleGrace`（`15s`）后**关闭 `OpWatch`**（界面隐藏期间停止助手推送节点/详情快照）且**不持有空闲 `AcquireLease`**，仅以零定时器 `epoll_wait` 保留 `ServiceRegistration`（以及仅在用户态数据面如 `DataplaneAndroidUserspace` 才需要的 `ListenInbound`）。
  - **严格按需活动租约（`AcquireActivity`）**：仅在活跃会话或传输进行期间申请引用计数活动租约；`bridge.Manager` 严格仅在 `activeRefs > 0` 期间向助手持有 `Client.AcquireLease`，归零时立即释放。
- **操作系统动态端口与统一三通道发现（`endpoints.ListenDynamicTCP`、`landisc`、`peerdisc`）**：使用 `endpoints.ListenDynamicTCP(host, preferredPort)`（当 `preferredPort` 为 `0` 或被占用时自动回退至操作系统分配空闲端口）并启用通道 3 局域网 mDNS（`peerdisc.Config{EnableLAN: true}`，底层由 `landisc` 复用共享 `SO_REUSEADDR`/`SO_REUSEPORT` `224.0.0.251:5353` 与 `_mygo._tcp.local.` 实现），彻底告别硬编码兄弟应用 TCP 与 UDP 端口表。在 `bridge.ServiceRegistration`、32 字节紧凑通道 2 网格主机名 `peerdisc.FormatMeshHostname(service, nodeIDHex, actualPort)`（`<svc>-<16hex>-<4hexport>`）与通道 3 局域网 mDNS（`Engine.SetLocalAdvertisement(actualPort, displayName, platform, meta)`——仅活跃期被动打开 `:5353`，调用 `Engine.SetSuspended(true)` 时自动发送 `TTL=0` 离线告别报文并彻底关闭套接字）中同时通告实际动态端口。`peerdisc.Engine` 在 O(N) 纯内存 `BuildSnapshot` 中自动合并通道 1（`ChannelBridge`）、通道 2（`ChannelStandalone`）与通道 3（`ChannelLAN`，`NetworkID: "lan"`，`NetworkName: "LAN"`），而 `Refresh` 与 `ResolveNodeID` 则并行执行 `<450ms` 临时端口 `landisc.Query` 查询与通道 1/2 解析，即使完全没有 `EasyTier MyGo` 和内置 EasyTier 也能在同一局域网下将 `4x4` `NodeID` 快速解析至 `<lan_ip>:<dynamic_port>`。

```go
package netsetup

import (
	"context"
	"io"
	"net"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

func ConnectAssistant(ctx context.Context) error {
	client := bridge.NewDefaultClient()

	st, err := client.Status(ctx)
	if err != nil {
		// Assistant not installed or disabled: continue seamlessly in standalone/direct mode.
		return nil
	}

	// Register this app's local service so verified MyGo peers discover it over TCP 25880
	// and Android userspace mode forwards inbound virtual streams to ListenInbound.
	reg := bridge.ServiceRegistration{
		AppID:   "com.example.mygoapp",
		AppName: "MyGo Companion",
		Service: "companion-rpc",
		Port:    41820,
		Protos:  []string{"tcp"},
		Meta:    map[string]string{"version": "2"},
	}
	svcSession, err := client.RegisterServiceSession(ctx, reg)
	if err != nil {
		return err
	}
	defer svcSession.Close()

	// Acquire a keep-awake lease only while background inbound readiness is required.
	leaseSession, err := client.AcquireLease(ctx, bridge.LeaseRequest{
		AppID:   "com.example.mygoapp",
		AppName: "MyGo Companion",
		Reason:  "background-inbound-standby",
	})
	if err != nil {
		return err
	}
	defer leaseSession.Close()

	// In Android non-VPN userspace mode (Clash coexistence), accept inbound virtual TCP streams:
	if st.Dataplane == bridge.DataplaneAndroidUserspace {
		ln := client.ListenInbound(ctx, bridge.ListenRequest{
			AppID:   reg.AppID,
			Service: reg.Service,
			Port:    reg.Port,
			Proto:   "tcp",
		})
		go func() {
			defer ln.Close()
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go handleInboundPeer(conn)
			}
		}()
	}

	// Resolve a target NodeID across all connected EasyTier and Tailscale networks
	// (Refresh: true triggers an immediate bounded hub sweep if not yet cached):
	targetID, err := nodeid.Parse("e4a9 1c08 7b3d 2f10")
	if err != nil {
		return err
	}
	peers, err := client.Resolve(ctx, bridge.ResolveQuery{
		NodeID:  targetID,
		Service: "companion-rpc",
		Refresh: true,
	})
	if err == nil && len(peers) > 0 {
		_ = peers[0].ScopedDomain // e.g. "desktop.office.mygo.internal"
	}

	// Subscribe to coalesced status & peer updates:
	return client.Watch(ctx, func(ev bridge.WatchEvent) {
		_ = ev.Status
	})
}

func handleInboundPeer(c net.Conn) {
	defer c.Close()
	_, _ = io.Copy(io.Discard, c)
}
```

## 4. 避免重复建立 P2P 网络（`arbitrator` + `netkey`）与按需共享内核（`etcores`）

对等 MyGo 应用支持在应用内配置免权限 `no_tun` EasyTier 网络，以便在未安装 `Easytier-MyGo` 的机器上开箱即用。而当同一台设备上已运行 `Easytier-MyGo` 并连接了相同网络时，若两个进程同时对同一张网格建网，会白白浪费内存、电量与 NAT 端口。

- **零密钥泄露的同网匹配**：`Easytier-MyGo` 在 `bridge.NetworkStatus.PublicNetID` 中公布不可逆摘要 `netkey.EasyTierKey(name, secret).PublicID()`。应用侧 `arbitrator.Arbitrator` 对自身配置计算相同的 `PublicID()`，一旦命中在线助手网络即返回 `arbitrator.DelegatedToHub` 自动停用应用自带引擎；当助手断开该网或退出时，经 3 秒防抖（`arbitrator.DefaultDisconnectDebounce`）后返回 `arbitrator.RunStandalone` 由应用内置引擎平滑接管。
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
			// Stop local no_tun EasyTier instance for ev.NetworkID (unless ev.LegacyBroadcastActive is true)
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
   - `netaddr.DetectLocalEndpoints` + `netaddr.MergeBridgeStatus` 自动汇总真实局域网、`.local` mDNS、自建组网与 App 组网助手地址（需要时自动探测 `bridge.Status` 并直查 EasyTier MyGo 统一 DNS `100.100.100.53:53` / `127.0.0.153:53` / `hubStatus.DNSAddr`），同时硬编码剔除各类代理 TUN 网卡（Clash、Mihomo、Sing-box、Surge、Hiddify、V2Ray、Xray、Karing、FlClash）、移动蜂窝运营商 CGNAT 网卡（`rmnet`、`ccmni`、`pdp_ip`、`clat`、`wwan`）、`198.18.0.0/15` Fake-IP、链路本地地址（`169.254.0.0/16`、`fe80::/10`）、Docker/WSL/Hyper-V/VM/Waydroid/伪隧道网桥、EasyTier MyGo 融合与 DNS 占位哨兵地址（`100.100.100.1`、`100.100.100.2`、`100.100.100.53`、`100.100.100.100`、`100.100.100.101`、`fd4d:7947:6f00::/48`、`169.254.53.53`、`127.0.0.153`），以及裸覆盖网 DNS 区域后缀（`et.net`、`ts.net`、`<tailnet>.ts.net`、`mygo.internal`）。
   - `netaddr.FilterRemoteEndpoints` 严格清洗对端上报的地址列表，除非已通过密码学验签确认对端就是本机自身（`AllowLoopback: true`），否则**绝不**采纳 `127.0.0.1` 或 `::1`，彻底杜绝用户态 `no_tun` 引擎将远端连接改写为回环来源地址所引发的自连死锁陷阱。
   - 在 Android 11+（`targetSdk 36`）上，通过 `netaddr.RegisterInterfaceProvider` + `androidbridge.ToInterfaceSnapshots` 注入 `ConnectivityManager` 链路快照，绕过系统对普通应用直接读取 `NETLINK_ROUTE` 套接字的权限封锁。
2. **三层地址分级与并行窗口竞速（`endpoints`）**：
   - **第一层（`endpoints.TierLocalManual`）**：本机用户针对该对端显式填写的手动覆盖地址。
   - **第二层（`endpoints.TierPeerManual`）**：对端显式配置并对外公布的公网 IP / DDNS / 端口映射地址。
   - **第三层（`endpoints.TierAuto`）**：由 `bridge.Resolve` 返回的组网虚拟 IP 与 `<host>.<net>.mygo.internal` 作用域域名、自建 EasyTier 虚拟 IP、系统外部 Tailscale/EasyTier MagicDNS 域名（`*.ts.net`、`*.et.net`），以及经反向核验的局域网与 `.local` 地址。
   - `endpoints.ProbeParallel` 并行探测所有候选地址，跨层提供 `1500 ms` 优先保护窗口，同层内提供 `150 ms` 择优保护窗口。
3. **防 Fake-IP 污染与透明 SOCKS5 穿透拨号（`dialer`）**：
   - 当系统 DNS 被代理劫持返回 `198.18.0.0/15` Fake-IP 时，`dialer.Dialer` 立即拦截（`dialer.ErrFakeIPBlocked`），避免连入本地代理劫持器触发错误的 TLS 证书校验失败与节点永久隔离，并自动直连 `bridge.Status.DNSAddr`、`100.100.100.100:53`（`*.ts.net`）或 `100.100.100.101:53`（`*.et.net`）查询真实虚拟 IP。
   - 当 App 组网助手运行在用户态数据面（`DataplaneUserspaceSOCKS5` 或 `DataplaneAndroidUserspace`，或 Android 分应用 VPN 将当前应用排除在外导致 `!st.CallerRouted`）时，`dialer.Dialer` 自动将 TCP（`DialContext`）与 UDP（`DialUDP`，支撑 QUIC/KCP 音视频串流与远程桌面）透明封装至 `client.OpenSOCKS5` 通道。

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
	// Configure an overlay-aware dialer that automatically uses bridge.proxy.socks5
	// whenever the assistant runs in No-privileges or Android non-VPN userspace mode.
	useBridgeProxy := st != nil && (st.Dataplane == bridge.DataplaneUserspaceSOCKS5 ||
		st.Dataplane == bridge.DataplaneAndroidUserspace ||
		(st.Dataplane == bridge.DataplaneAndroidVPN && !st.CallerRouted))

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

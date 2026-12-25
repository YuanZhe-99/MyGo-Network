# 其他 MyGo App 与第三方应用接入完整指南

本指南详细说明其他 MyGo 应用如何集成 `github.com/YuanZhe-99/MyGo-Network`，在 Windows、macOS、Linux 与 Android 四端实现统一的 `4x4` `NodeID` 节点身份、无缝对接 **EasyTier MyGo** **“App 组网助手”**（`mygo-netbridge/v1`）、避免重复建立 P2P 虚拟网，并获得自动剔除代理虚拟网卡与拦截 Fake-IP 的三层智能直连选路能力。

## 1. 接入架构分层：对等（P2P）应用与纯客户端应用

`MyGo-Network` 以同一套包契约支持两类不同定位的业务应用：

| 应用类型 | 适用应用 | 启用的传输通道 | 是否内置独立 P2P EasyTier |
|---|---|---|---|
| **对等（P2P）应用** | 远程控制、设备间同步与跨端协同类 MyGo 应用 | 1. 可选接入 **EasyTier MyGo** App 组网助手（`bridge`）<br/>2. 自动去重的应用内置 `no_tun` EasyTier（`arbitrator` + 桌面 `etcores` / Android `libeasytier_ffi.so`）<br/>3. 剔除代理 TUN 后的局域网、`.local` mDNS 与系统外部 Tailscale/EasyTier 网卡直连（`netaddr` + `endpoints` + `dialer`） | **是** — 未安装助手或助手未连接同网络时独立运行免权限 `no_tun` EasyTier；助手在线且同网时自动休眠退让 |
| **纯客户端应用** | 自建服务端客户端与纯客户端工具类应用 | 1. 经代理 TUN 过滤与 Fake-IP 拦截净化的 IP / HTTPS URL 直连（`netaddr` + `endpoints` + `dialer`）<br/>2. 可选接入 **EasyTier MyGo** App 组网助手（通过 `bridge` 直接复用 Tailscale、EasyTier、`*.mygo.internal` DNS 与无权限用户态 SOCKS5 穿透） | **否** — 不内嵌、不下载独立 P2P `easytier-core` 或 `libeasytier_ffi.so` |

无论用户是否安装 `Easytier-MyGo`，上述两类应用均可独立完整工作；当用户安装并运行 `Easytier-MyGo` 后，无需重新配对设备，也不会改变本机 `NodeID`，即可自动升级获得多引擎组网与 Tailscale 互通能力。

## 2. 统一 `4x4` `NodeID`、Android 跨 APK 身份共识与 `Kyokai` 旧 ID 平滑升级

### 2.1 计算本机 `NodeID` 与解析单输入框连接目标

每台设备对外统一展示唯一一个 64 位 `NodeID`，标准排版为四组 4 位小写十六进制字符（如 `e4a9 1c08 7b3d 2f10`）。卸载重装应用、清空应用配置或在桌面用户态与特权助手之间切换运行方式均不会改变 `NodeID`，仅在重装操作系统（或手机恢复出厂设置）时才会重新生成。各应用自身的密码学认证私钥（`Ed25519`、`ML-DSA-65`、ECDSA、TLS 1.3 证书）必须继续保存在各自独立的 CSPRNG 随机密钥文件中，严禁由 `NodeID` 派生私钥。

当界面提供“单输入框”同时支持输入 `4x4` `NodeID`、`Kyokai` 旧版 9 位数字 ID 或直连 IP / 域名 / URL 时，统一调用 `nodeid.ParseTarget` 无歧义分类：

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
		// 9-digit legacy Kyokai ID (target.LegacyID, e.g. "482916735")
	case nodeid.KindAddress:
		// Direct IPv4, [IPv6], host:port, .local, .ts.net, .et.net, or URL (target.Address)
	}
	return nil
}
```

### 2.2 Android `MyGoIdentityProvider`（无需更换现有 APK 签名证书的“最早时间戳胜出”共识）

在 Android 8.0+ 上，不同签名证书的 APK 读取到的 `Settings.Secure.ANDROID_ID` 彼此不同。为了在**不更换现有各应用 APK 签名证书**的前提下，确保同一台手机上所有支持该功能的 MyGo 应用与 `Easytier MyGo` 无论按何种先后顺序安装（哪怕半年后才加装 `Easytier MyGo`）都拥有**完全相同且中途绝不跳变的 `4x4` `NodeID`**，每款 Android 应用均通过 `androidbridge` 原生插件合并以下机制：

1. **Manifest `ContentProvider` 与 Intent `<queries>` 声明**：应用自动合并只读 `ContentProvider`（authority 为 `${applicationId}.mygo.netid`，实现类 `MyGoIdentityProvider`），携带 `<intent-filter><action android:name="com.yuanzhe.mygo.action.IDENTITY_PROVIDER" /></intent-filter>` 与对应的 `<queries><intent>` 声明，使同系列应用可通过 `queryIntentContentProviders` 动态互相发现而无需硬编码私有包名列表。
2. **多签名证书 SHA-256 白名单鉴权**：`MyGoIdentityProvider.call("get_node_id")` 通过 `Binder.getCallingUid()` + `PackageManager.GET_SIGNING_CERTIFICATES`（`apkContentsSigners`）校验调用方当前全部有效签名证书是否均属于 `androidbridge.CertAllowlist` 官方白名单（非官方签名 APK 一律拒绝；Debug 构建额外允许同签名调试包互访）。
3. **`Earliest-Timestamp Wins`（最早时间戳胜出）与跨机备份防碰撞**：
   - 应用启动时，`androidbridge.ResolveIdentity` 读取本地 `<filesDir>/mygo_node_id.json`（记录 `{node_id, self_android_id, created_at_ms}`）。若 `self_android_id` 与当前手机的 `ANDROID_ID` 不一致（例如通过云备份恢复到了新手机上），立即自动作废旧缓存；同时应在 Android 备份规则（`android:fullBackupContent` / `dataExtractionRules`）中排除 `mygo_node_id.json`。
   - 并行向手机上已安装的其他官方兄弟 Provider 查询有效身份记录，始终采纳 **`created_at_ms` 最小（最早生成）** 的那份 `node_id` 并持久化落盘。
   - 若本应用是该手机上安装的第一个 MyGo 应用，则由 `HMAC-SHA256("mygo/node-id/v1", "android\x00" + lower(self_android_id))[:8]` 生成初始 `node_id` 与时间戳，后续安装的任何兄弟应用都会自动继承同一 `NodeID`。
   - Android 启动初始化阶段先通过 `nodeid.RegisterAndroidProvider(...)` 注入共识结果，随后业务层调用 `nodeid.LocalNodeID()` 即可与桌面端保持完全统一的代码路径。

### 2.3 `Kyokai` 旧版 9 位数字 ID 隐藏兼容与控制端原地自动升级

`Kyokai` 在全面切换至 `4x4` `NodeID` 的同时，确保旧版 `<= v1.5.4` 客户端零失联且已保存密码免重新输入：

1. **旧 9 位 ID 收拢至设置页**：`Kyokai` 主界面、连接输入框提示与设备历史卡片**仅展示 `4x4` `NodeID`**。原由 `Ed25519` 公钥派生的 9 位十进制 ID（如 `482 916 735`）仅在**设置 › 兼容性 › 旧版兼容 ID**中只读展示，并通过 `ServiceRegistration.Meta["kyokai_legacy_id"]` 登记，供未升级的旧控制端继续按 9 位 ID 拨入。
2. **智能按需保留旧版 1.5 主机名广播**：Android 端 `Kyokai`（纯控制端）以及未开启“允许被控”的桌面端 `Kyokai` 将 `KeepLegacyHostBroadcast` 设为 `false`，检测到 `Easytier-MyGo` 已连接相同网络时立即 100% 停用内置 EasyTier。开启了“允许被控”的桌面端默认设置 `KeepLegacyHostBroadcast: true`，保留轻量被控实例继续广播 `hostname = "Kyokai-<9位旧ID>"` 以防远端无人值守主机升级后与旧版 1.5 控制端失联，同时外出连接优先走 App 组网助手；当所有已授权 `trusted_devices` 均使用新协议连接过后，设置页提示用户可一键关闭该兼容广播。
3. **控制端历史记录原地自动升级（In-Place Promotion）**：新版 `HostHello` / `ClientHello` 在 `Ed25519 + ML-DSA-65` 双重签名保护下携带 8 字节 `mygo_node_id`。当新版控制端连接（或发现）一台此前以 9 位旧 ID 保存的被控端并验签确认其 `mygo_node_id` 后，立即在原子事务内将 `secrets.bin`（`known_hosts`、`saved.<id>`、`saved_password.<id>`）与 `gui.json`（`Viewers`、`ServiceViewers`、`Aliases`、`Uses`、`Terminals`、`DisplayProfiles`）的主键从 9 位旧 ID 原地升级替换为 `16-hex` `NodeID`（内部保留 `legacy_id` 防重映射），所有已保存密码、SSH/RDP 凭据与多屏配置无缝继承。

## 3. 接入 EasyTier MyGo “App 组网助手”（`mygo-netbridge/v1`）

当本机安装并运行了开启 **App 组网助手** 的 **EasyTier MyGo** 时，兄弟应用通过 `github.com/YuanZhe-99/MyGo-Network/bridge` 自动挂接：

- **桌面端（`bridge.sock`）**：`bridge.NewDefaultClient()` 按序探测 `bridge.DefaultSocketPaths()`（优先连接特权助手的 `SystemSocketPath()`，未安装助手时自动回退至当前用户守护进程的 `UserSocketPath()`）。`bridge.sock` 与 `Easytier-MyGo` 的管理套接字 `ctl.sock` 严格物理隔离：由 `MyGo-Helper/localipc` 校验当前桌面用户身份，绝不暴露 `network_secret` 或 `tailscaled.state`，在**免授权**（`DataplaneUserspaceSOCKS5`）、**随界面**与**后台服务**（`DataplaneTUN` 或 `DataplaneUserspaceSOCKS5`）下体验完全一致。
- **Android 端（`BridgeService` + `Os.socketpair` 双数据面完整版）**：在 Android 初始化时通过 `bridge.RegisterPlatformDialer` 注册 Binder `Os.socketpair(AF_UNIX, SOCK_STREAM)` 拨号器。以 `BIND_AUTO_CREATE` 绑定 `com.yuanzhe.easytiermygo.BridgeService` 可在后台无界面拉起 `Easytier-MyGo`（`HostImpl.startHeadless`）、校验调用方官方多证书 SHA-256 白名单、在绑定期间自动豁免 Android 12+ 后台进程冻结器（Cached-App Freezer），并在**零本地 `127.0.0.1` 端口暴露**的前提下同时支持两种数据面：
  - **模式 A（`DataplaneAndroidVPN`）**：`MyGoVpnService` 持有系统 `tun0`（默认将 `com.yuanzhe.*` 官方兄弟应用纳入路由并上报 `Status.CallerRouted = true`），外出连接可直接通过系统内核路由或 `OpenSOCKS5` 访问虚拟网。
  - **模式 B（`DataplaneAndroidUserspace`，与 Clash 等第三方 VPN 100% 共存）**：当 Clash、Sing-box 等应用抢占系统唯一 `VpnService` 触发 `onRevoke()`，或用户在 `Easytier-MyGo` 中开启**“仅作为 App 组网助手运行（不占系统 VPN）”**时，`Easytier-MyGo` 保持 `libeasytier_ffi.so`、`tsnet` 与 `netmux` 在纯用户态内存 gVisor `UserspaceStack` 上持续运行。业务应用的外出 TCP（`CONNECT`）与 UDP（`UDP ASSOCIATE` 流内长度前缀 RFC 1928 帧）全部经由 `client.OpenSOCKS5` 穿透，而通过 `RegisterServiceSession` 登记的本机监听端口则直接通过 `client.ListenInbound` 接收远端入站虚拟连接！
- **按需待机唤醒保活租约（`AcquireLease`）**：仅当应用退入后台仍需随时响应远端主动入站连接时（如无线设备唤醒待命或正在维持远程桌面会话），才调用 `AcquireLease` 阻止手机进入 `StateStandby` 休眠；连接关闭或应用进程意外退出时，套接字 EOF / Binder `linkToDeath` 会立即自动释放租约，绝不额外漏电。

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

	// Resolve a target NodeID across all connected EasyTier and Tailscale networks:
	targetID, err := nodeid.Parse("e4a9 1c08 7b3d 2f10")
	if err != nil {
		return err
	}
	peers, err := client.Resolve(ctx, bridge.ResolveQuery{
		NodeID:  targetID,
		Service: "companion-rpc",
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
   - `netaddr.DetectLocalEndpoints` + `netaddr.MergeBridgeStatus` 自动汇总真实局域网、`.local` mDNS、自建组网与 App 组网助手地址，同时硬编码剔除各类代理 TUN 网卡（Clash、Mihomo、Sing-box、Surge、Hiddify、V2Ray、Xray、Karing、FlClash）、`198.18.0.0/15` Fake-IP、Docker/WSL/VM/Waydroid 虚拟网桥，以及 EasyTier MyGo 融合与 DNS 占位哨兵地址（`100.100.100.2`、`100.100.100.53`、`100.100.100.100`、`100.100.100.101`、`fd4d:7947:6f00::1`、`169.254.53.53`、`127.0.0.153`）。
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

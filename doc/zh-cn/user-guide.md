# 用户指南

本指南介绍如何安装 `MyGo-Network`、为应用选择合适的接入架构、计算统一的 `4x4` `NodeID`、对接 **EasyTier MyGo** 的 **App 组网助手**、对自建无虚拟网卡（`no_tun`）EasyTier 网络执行自动去重，以及跨局域网、虚拟覆盖网与用户态 SOCKS5 通道安全拨号。

## 1. 安装与接入形态选择

在基于 **Go 1.27.5+** 的模块中引入 `MyGo-Network`：

```sh
go get github.com/YuanZhe-99/MyGo-Network@v0.4.0
```

根据应用的通信定位选择对应的接入形态：

| 接入形态 | 使用的代码包 | 适用场景 |
|---|---|---|
| **对等（P2P）应用** | `nodeid`、`bridge`、`peerdisc`、`landisc`、`netkey`、`arbitrator`、`etcores`（桌面端）、`netaddr`、`endpoints`、`dialer`、`androidbridge`（Android） | 设备之间需要双向发起和接收对等连接，且在未安装 App 组网助手的机器上提供应用内置或按需下载的免权限 `no_tun` EasyTier 组网能力 |
| **纯客户端应用** | `nodeid`（可选）、`bridge`、`peerdisc`（可选）、`landisc`（可选）、`netaddr`、`endpoints`、`dialer`、`androidbridge`（Android） | 主要通过 IP 或 HTTPS URL 连接用户自建服务器或 NAS，同时可选获得零配置的局域网 mDNS、Tailscale 与 EasyTier 内网直达能力 |

## 2. 节点身份与单输入框目标解析（`nodeid`）

调用 `nodeid.LocalNodeID()` 获取本机确定性的 64 位 `NodeID`。界面展示统一调用 `id.Format()`（如 `"e4a9 1c08 7b3d 2f10"`），网络传输或持久化存储统一使用 `id.Hex()`（如 `"e4a91c087b3d2f10"`）。

当界面通过同一个文本输入框接收用户的连接目标时，调用 `nodeid.ParseTarget` 无歧义识别 `4x4` `NodeID`、旧版 9 位十进制主机 ID（`KindLegacyKyokaiID`）以及直连 IP、域名或 URL（`KindAddress`）：

```go
package guide

import (
	"fmt"

	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

func InspectLocalAndRemoteTarget(rawInput string) error {
	localID, err := nodeid.LocalNodeID()
	if err != nil {
		return err
	}
	fmt.Printf("This device: %s (wire: %s)\n", localID.Format(), localID.Hex())

	t, err := nodeid.ParseTarget(rawInput)
	if err != nil {
		return err
	}
	switch t.Kind {
	case nodeid.KindNodeID:
		fmt.Println("Unified NodeID target:", t.NodeID.Format())
	case nodeid.KindLegacyKyokaiID:
		fmt.Println("Legacy 9-digit host ID:", t.LegacyID)
	case nodeid.KindAddress:
		fmt.Println("Direct address or URL:", t.Address)
	}
	return nil
}
```

> **安全准则**：严禁由 `NodeID` 派生 TLS 证书、`Ed25519` 私钥或会话认证令牌。所有密码学认证私钥必须使用 `crypto/rand` 独立随机生成并持久化。

## 3. 连接 App 组网助手（`bridge`）

`bridge.NewDefaultClient()` 会优先使用已注册的平台专属拨号器（Android Binder `Os.socketpair`），随后按序尝试桌面端 Unix 套接字（先连接特权助手的 `bridge.SystemSocketPath()`，再回退当前用户守护进程的 `bridge.UserSocketPath()`）。若本机未安装 EasyTier MyGo 或已关闭 App 组网助手，`client.Status(ctx)` 会立即返回 `bridge.ErrUnavailable`，应用可零延迟继续使用独立组网或直连模式。

- **生命周期**。按界面可见性设置 `bridge.ManagerConfig.InitialForeground`，变化时调用 `SetForeground`。`BackgroundSuspend` 默认在后台空闲 15 秒后关闭托管连接。`BackgroundPassiveInbound` 保留已配置的服务并关闭拓扑订阅，可订阅能力变化并按协商结果接收 TCP 流。每次会话结束时释放对应的 `AcquireActivity` 引用。
- **按网络唤醒**：当 `Status.Capabilities` 包含 `bridge.CapabilityScopedWake`（`wake.scoped`）时，向 `Client.RegisterServiceSessionForNetwork` 或 `Client.AcquireLeaseForNetwork` 传入所选网络 ID，使待机唤醒需求只唤醒该网络。服务或传输结束前保持返回的会话打开。指定范围被拒绝时应向调用方报告：改用不限定范围的操作重试可能唤醒无关网络。从不请求范围的客户端保持原有的不限定范围行为。
- **动态端口与统一三通道节点发现（`endpoints.ListenDynamicTCP`、`landisc`、`peerdisc`）**：使用 `endpoints.ListenDynamicTCP(host, preferredPort)` 分配无冲突操作系统 TCP 端口，通过 `peerdisc.FormatMeshHostname(service, nodeIDHex, port)` 编码进 32 字节通道 2 网格主机名，经由 `peerdisc.Config{EnableLAN: true}` 与 `Engine.SetLocalAdvertisement` 开启零自定义端口的通道 3 局域网 mDNS（`_mygo._tcp.local.`，`SetSuspended(true)` 时发送 `TTL=0` 离线告别报文并自动销毁 `:5353` 套接字），并借助 `peerdisc.Engine`（`BuildSnapshot`、`Refresh`、`ResolveNodeID`）获得按网络分组的去重节点列表（含 `"lan"`）与并行 `<450ms` 按需解析。
- **底层会话原语**：需要自定义编排时仍可直接调用 `client.Status`、`client.Watch`、`client.Resolve`、`client.RegisterServiceSession` 与 `client.AcquireLease`；关闭返回的 `*bridge.Session` 或进程退出时均会在套接字 EOF 自动回收资源。

仅在助手声明支持按网络唤醒时，才为单个网络注册服务：

```go
package guide

import (
	"context"
	"errors"
	"slices"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
)

func RegisterForNetwork(ctx context.Context, client *bridge.Client, reg bridge.ServiceRegistration, networkID string) (*bridge.Session, error) {
	st, err := client.Status(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(st.Capabilities, bridge.CapabilityScopedWake) {
		return nil, errors.New("assistant does not support scoped wake")
	}
	// Keep the session open while the service runs; never retry unscoped after a rejection.
	return client.RegisterServiceSessionForNetwork(ctx, reg, networkID)
}
```

## 4. 自建 EasyTier 去重仲裁与按需内核缓存（`arbitrator` 与 `etcores`）

若你的对等应用允许用户在应用内配置 `no_tun` EasyTier 网络：

1. 在后台控制层创建常驻实例 `arb := arbitrator.New(arbitrator.Options{})`。
2. 每次本地网络配置变化或收到 `bridge.Watch` 推送时，将应用配置列表（`[]arbitrator.NetworkConfig`）与最新 `*bridge.Status`（未连接助手时传 `nil`）传入 `arb.Evaluate(configs, hubStatus)`。
3. 逐网执行仲裁结果。必须接收入站 TCP 的服务端设置 `NetworkConfig.RequireInboundTCP`。`CapabilitiesKnown` 为真时，只有已连接且声明 `InboundTCP` 的匹配网络满足该要求。收到 `DelegatedToHub` 时停止独立引擎，收到 `RunStandalone` 时运行，并遵循断连防抖（默认 3 秒）。
4. 桌面端**仅**在至少有一个网络需要 `RunStandalone` 时，才调用 `etcores.PinnedAsset(runtime.GOOS, runtime.GOARCH)` 与 `etcores.EnsureInstalled`。通过 SHA-256 校验的 `easytier-core` 与 `easytier-cli` 会原子解包至 `etcores.SharedDir()`，使同一用户账户下的所有 MyGo 应用共享同一份官方内核缓存。

## 5. 网卡地址净化、三层并行竞速与覆盖网拨号（`netaddr`、`endpoints`、`dialer`）

日常被动读取本机端点使用 `netaddr.DetectLocalEndpoints`，用户主动发起的诊断详见[生命周期与路径归属](app-integration.md#7-生命周期与路径归属)。TCP 和 UDP 拨号时，将手填或自动发现的域名原样交给拨号器。直连组网域名只使用助手 DNS 或对应的 MagicDNS，禁止回退到系统 DNS。走代理时由 SOCKS5 解析目标，调用 `WriteTo` 时直接使用 `DialUDP` 返回的地址。下例假定网络唯一且归属明确。限定网络范围的代理详见[生命周期与路径归属](app-integration.md#7-生命周期与路径归属)。

```go
package guide

import (
	"context"
	"net"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/dialer"
	"github.com/YuanZhe-99/MyGo-Network/endpoints"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
)

func AdvertiseAndConnect(
	ctx context.Context,
	listenPort string,
	manualOverrides []string,
	peerAdvertised []netaddr.AdvertisedEndpoint,
) (net.Conn, []netaddr.AdvertisedEndpoint, error) {
	client := bridge.NewDefaultClient()
	var hubPtr *bridge.Status
	if st, err := client.Status(ctx); err == nil {
		hubPtr = &st
	}

	// 1. Collect filtered local endpoints.
	myEndpoints := netaddr.DetectLocalEndpoints(ctx, listenPort, hubPtr)

	// 2. Sanitize peer-advertised endpoints (blocks loopback self-dial traps unless SameHostVerified).
	cleanRemote := netaddr.FilterRemoteEndpoints(peerAdvertised, netaddr.FilterOptions{
		DefaultPort: listenPort,
	})

	// 3. Build an overlay-aware dialer supporting both direct sockets and bridge SOCKS5 (TCP + UDP).
	dCfg := dialer.Config{Bridge: client}
	if hubPtr != nil {
		dCfg.HubDNSAddr = hubPtr.DNSAddr
		if dialer.RequiresProxy(*hubPtr) {
			dCfg.OpenProxyConn = client.OpenSOCKS5
		}
	}
	d := dialer.New(dCfg)

	// 4. Rank Tier 1 (LocalManual) > Tier 2 (PeerManual) > Tier 3 (Auto) and probe concurrently.
	pe := endpoints.PeerEndpoints{
		ManualAddrs: manualOverrides,
		Remote:      cleanRemote,
		DefaultPort: listenPort,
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
		return nil, myEndpoints, err
	}

	conn, err := d.DialContext(ctx, "tcp", outcome.Winner.Addr)
	return conn, myEndpoints, err
}

func OpenOverlayUDP(ctx context.Context, d *dialer.Dialer, target string) (net.PacketConn, net.Addr, error) {
	return d.DialUDP(ctx, target)
}
```

## 6. Android 原生插件接入（`androidbridge`）

在 Android（`minSdk 29`、`targetSdk 36`）构建中，请将 `androidbridge/android/*.kt` 参考 Kotlin 模板合入应用自有的 Android 原生插件与清单中（`androidbridge` Go 包本身不携带传递式 `mygo-plugin.json`）：

1. **清单声明**：在应用的 `AndroidManifest.xml` 中声明 `MyGoIdentityProvider`（authority 为 `${applicationId}.mygo.netid`、`android:exported="true"`，携带 `<intent-filter>` 动作 `com.yuanzhe.mygo.action.IDENTITY_PROVIDER`）、`ACCESS_NETWORK_STATE` 权限，以及针对 `com.yuanzhe.mygo.action.IDENTITY_PROVIDER` 与 `com.yuanzhe.easytiermygo` 的 `<queries>` 声明，确保在 Android 11+ 包可见性限制下正常完成兄弟应用身份共识与 `com.yuanzhe.easytiermygo.BridgeService` 绑定。
2. **预置证书白名单与冷却缓存收敛**：`MyGoCertAllowlist` 初始化时即自动载入 `DEFAULT_OFFICIAL_SHA256`（与 Go 侧 `DefaultOfficialCertFingerprints()` / `NewOfficialCertAllowlist()` 保持一致）。`MyGoIdentityConsensus` 联合使用 `queryIntentContentProviders` 与扫描 `*.mygo.netid` 权威名的 `getInstalledPackages(GET_PROVIDERS)` 双重发现机制（兼容不索引 `<provider>` Intent 过滤器的定制 OEM ROM），在 `resolve(context, force = false)` 中提供 10 分钟内存冷却缓存（`MIN_RECONCILE_INTERVAL_MS`），并在本地 `NodeID` 变更时触发可选的 `MyGoIdentityConsensus.onConverged` 回调。
3. **云备份排除规则**：在应用的 Android 自动备份规则中排除 `<filesDir>/mygo_node_id.json`，避免跨手机恢复备份时带入旧手机记录（`ResolveIdentity` 与 `MyGoIdentityConsensus` 均会将记录绑定至本应用自身的 `self_android_id`，不一致时立即作废重算）。
4. **生命周期**。启动时调用 `androidbridge.RegisterNativeProvider(provider, filesDir, packageName)`。`MyGoBridgeClient.attachLifecycle` 默认从隐藏状态开始。将 `initiallyForeground` 与 `ManagerConfig.InitialForeground` 设为相同的实际可见状态，并把后续变化传给 `SetForeground`。接入回调后保持 `autoIdleUnbind` 关闭。注册完成后将 `androidbridge.IdleSuspendHook()` 同时接到 `OnIdleSuspend` 和 `OnClose`。回调只对本次注册有效。替换提供者前先关闭旧管理器并释放原生绑定。

## 7. 常见问题与故障排查

| 现象 | 原因与解决办法 |
|---|---|
| `dialer.ErrFakeIPBlocked` | 检查是否直接填入 Fake-IP，或普通域名的系统解析结果含 Fake-IP 且没有可用地址。直连组网域名解析出错时检查专用解析器。`*.mygo.internal` 需要 `HubDNSAddr` 或桥接发现的 `Status.DNSAddr`。 |
| Android VPN 未路由当前应用 | 检查 `dialer.RequiresProxy`，按目标网络选择 SOCKS5 入口。强制代理路径设置 `ForceProxy`。另用 `bridge.SupportsInboundTCP` 检查入站转发能力。 |
| `no_tun` 用户态模式下远端连接来源显示为 `127.0.0.1` | 用户态 EasyTier 与 Tailscale 会通过本机回环转发入站虚拟连接。切勿凭 `RemoteAddr == 127.0.0.1` 授予本机管理权限；请始终通过业务层公钥/证书验签识别对端，并在 `FilterRemoteEndpoints` 中保持默认 `AllowLoopback: false`。 |
| Android 后台无法被动接入 | 检查服务注册、`OnInbound` 和 `ManagerSnapshot.InboundError`。`InboundListening` 仅表示正在等待，不能证明已经接入。由管理器统一控制空闲计时。 |

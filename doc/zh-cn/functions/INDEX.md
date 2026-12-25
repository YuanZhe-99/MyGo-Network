# 包与函数索引

每个代码包对应一行：说明该包的核心职责以及阅读代码时应首先查看的关键类型与函数。源码中每个导出声明与重要内部声明均附有函数说明层（Function Explanation Layer）Go 文档注释（首句概括用途，复杂函数依次注明 `Inputs:`、`Returns:`、`Side effects:` 与 `Notes:`）。

| 包路径 | 职责 | 建议首先阅读 |
|---|---|---|
| `nodeid` | 确定性 64 位 `4x4` `NodeID` 系统指纹派生、格式化、Android 共识钩子与单框连接目标分类 | `NodeID`, `NodeID.Format`, `NodeID.Hex`, `Parse`, `FormatHex`, `Derive`, `LocalNodeID`, `RegisterAndroidProvider`, `Target`, `TargetKind`, `ParseTarget` |
| `netkey` | 带域分隔符的网络成员密钥派生（`mygo-same-net`）与不可逆公开仲裁摘要 `PublicID` | `NetKey`, `NetKey.PublicID`, `NetKey.Equal`, `EasyTierKey`, `TailscaleKey` |
| `bridge` | `mygo-netbridge/v1` App 组网助手 NDJSON IPC 客户端、对端凭据鉴权服务端、会话管理、SOCKS5 流劫持与入站转发 | `Protocol`, `Dataplane`, `Op`, `Status`, `NetworkStatus`, `PeerRecord`, `ResolveQuery`, `ServiceRegistration`, `LeaseRequest`, `Handler`, `Listen`, `NewServer`, `Server.Serve`, `Server.ServeConn`, `Client`, `NewDefaultClient`, `RegisterPlatformDialer`, `Client.RegisterServiceSession`, `Client.AcquireLease`, `Client.OpenSOCKS5`, `Client.ListenInbound` |
| `netaddr` | 代理 TUN、蜂窝 CGNAT、Fake-IP、虚拟网桥与融合哨兵地址剔除、MagicDNS 直查及候选地址清洗 | `InterfaceSnapshot`, `AdvertisedEndpoint`, `Endpoint`, `FilterOptions`, `IsFakeIP`, `IsCellularInterfaceName`, `IsEasyTierSentinelIP`, `IsInvalidProxyOrReservedIP`, `IsProxyTUNName`, `ClassifyInterfaces`, `DetectLocalEndpoints`, `MergeBridgeStatus`, `LookupPTRAt`, `LookupHostAt`, `EnrichEndpointsByLocalPTR`, `FilterRemoteEndpoints`, `RegisterInterfaceProvider` |
| `endpoints` | 三层候选地址优先级排序（`TierLocalManual`、`TierPeerManual`、`TierAuto`）与带保护窗口的并行 RTT 探测 | `Candidate`, `PeerEndpoints`, `PeerEndpoints.Tier`, `PeerEndpoints.Ranked`, `PeerEndpoints.Effective`, `ProbeOptions`, `ProbeOutcome`, `ProbeParallel` |
| `dialer` | 支持 Fake-IP 拦截、MagicDNS 直查回退及透明 SOCKS5 `CONNECT` + 流式/数据报 `UDP ASSOCIATE` 的覆盖网 TCP/UDP 拨号器 | `Config`, `Dialer`, `New`, `Dialer.DialContext`, `Dialer.DialUDP`, `ProxyConnOpener`, `TCPProxyOpener`, `SOCKS5UDPConn`, `DialSOCKS5TCP`, `DialSOCKS5UDP`, `EncodeSOCKS5UDPFrame`, `ParseSOCKS5UDPFrame`, `ErrFakeIPBlocked` |
| `arbitrator` | 应用自建 EasyTier 实例与在线 EasyTier MyGo App 组网助手之间的防抖去重仲裁器（支持本地哈希 `Name`/`Secret` 或直接使用预计算的 `PublicNetID`） | `Arbitrator`, `New`, `Arbitrator.Evaluate`, `NetworkConfig`, `NetworkConfig.PublicNetID`, `Decision`, `Evaluation`, `Options`, `DefaultDisconnectDebounce` |
| `etcores` | 按需下载官方 EasyTier `v2.7.2` 压缩包、SHA-256 摘要校验与用户级原子共享内核缓存 | `PinnedTag`, `Asset`, `InstalledCore`, `Options`, `Progress`, `SharedDir`, `PinnedAsset`, `AllPinnedAssets`, `AssetName`, `Installed`, `FindInstalled`, `EnsureInstalled`, `Install`, `Remove` |
| `androidbridge` | 官方 MyGo 当前有效签名 SHA-256 白名单、`MyGoIdentityProvider` 最早时间戳胜出共识、`BridgeService` Binder `Os.socketpair` 与 `ConnectivityManager` 网卡快照 | `IdentityProviderAction`, `BridgeServiceAction`, `CertAllowlist`, `NewCertAllowlist`, `CertAllowlist.IsAuthorized`, `IdentityRecord`, `PeerIdentity`, `ResolveIdentity`, `ConnFromFD`, `LinkSnapshot`, `ToInterfaceSnapshots`, `NativeProvider`, `RegisterNativeProvider`, `CurrentProvider` |
| `tools/checkdocs` | `doc/en-us` 与 `doc/zh-cn` 双语文档镜像结构一致性检查工具 | `main`, `read` |

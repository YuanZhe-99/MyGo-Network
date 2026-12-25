# 包与函数索引

严格保持每个代码包一行：说明该包的核心职责及首选阅读入口声明。

| 包路径 | 核心职责与入口声明 |
|---|---|
| `tools/checkdocs` | 校验 `doc/en-us` 与 `doc/zh-cn` 的文件集合、标题层级、表格行数及围栏代码块逐字节一致性 · `main`, `read` |
| `nodeid` | 确定性 64 位 `4x4` `NodeID` 系统指纹派生、格式化、Android 共识钩子与单框连接目标解析 · `NodeID`, `NodeID.Format`, `Parse`, `FormatHex`, `Derive`, `LocalNodeID`, `RegisterAndroidProvider`, `Target`, `ParseTarget` |
| `netkey` | 网络成员密钥派生（`mygo-same-net`）与用于重复组网仲裁的不可逆公开网络标识 · `NetKey`, `NetKey.PublicID`, `EasyTierKey`, `TailscaleKey` |
| `bridge` | `mygo-netbridge/v1` App 组网助手 NDJSON IPC 客户端、对端凭据鉴权服务端、SOCKS5 流劫持、待机保活租约与入站虚拟流转发 · `Protocol`, `Dataplane`, `Status`, `PeerRecord`, `ResolveQuery`, `ServiceRegistration`, `Handler`, `Listen`, `NewServer`, `Server.ServeConn`, `Client`, `NewDefaultClient`, `RegisterPlatformDialer` |
| `netaddr` | 代理 TUN、蜂窝 CGNAT、`198.18.0.0/15` Fake-IP、虚拟网桥与融合哨兵地址剔除、MagicDNS 直查及候选地址清洗 · `InterfaceSnapshot`, `AdvertisedEndpoint`, `Endpoint`, `IsFakeIP`, `IsCellularInterfaceName`, `IsEasyTierSentinelIP`, `IsInvalidProxyOrReservedIP`, `ClassifyInterfaces`, `DetectLocalEndpoints`, `MergeBridgeStatus`, `LookupPTRAt`, `LookupHostAt`, `EnrichEndpointsByLocalPTR`, `FilterRemoteEndpoints`, `RegisterInterfaceProvider` |
| `endpoints` | 三层地址优先级排序（`TierLocalManual`、`TierPeerManual`、`TierAuto`）与带保护窗口的并行 RTT 探测 · `Candidate`, `PeerEndpoints`, `PeerEndpoints.Ranked`, `ProbeOptions`, `ProbeOutcome`, `ProbeParallel` |
| `dialer` | 支持 Fake-IP 拦截、MagicDNS 直查回退及透明 SOCKS5 `CONNECT` + 流式/数据报 `UDP ASSOCIATE` 的覆盖网 TCP/UDP 拨号器 · `Config`, `Dialer`, `New`, `Dialer.DialContext`, `Dialer.DialUDP`, `ProxyConnOpener`, `SOCKS5UDPConn`, `DialSOCKS5TCP`, `DialSOCKS5UDP` |
| `arbitrator` | 应用自建 EasyTier 实例与在线 EasyTier MyGo App 组网助手之间的防抖去重仲裁器 · `Arbitrator`, `New`, `Arbitrator.Evaluate`, `NetworkConfig`, `Decision`, `Evaluation`, `DefaultDisconnectDebounce` |
| `etcores` | 按需下载官方 EasyTier `v2.7.2` 发布包、SHA-256 摘要校验与用户级共享内核缓存 · `PinnedTag`, `Asset`, `InstalledCore`, `Options`, `SharedDir`, `PinnedAsset`, `Installed`, `FindInstalled`, `EnsureInstalled`, `Install`, `Remove` |
| `androidbridge` | 官方 MyGo 多证书 SHA-256 白名单、`MyGoIdentityProvider` 最早时间戳胜出共识、`BridgeService` Binder `Os.socketpair` 桥接与 `ConnectivityManager` 网卡快照 · `IdentityProviderAction`, `CertAllowlist`, `NewCertAllowlist`, `IdentityRecord`, `ResolveIdentity`, `ConnFromFD`, `LinkSnapshot`, `ToInterfaceSnapshots`, `NativeProvider`, `RegisterNativeProvider` |

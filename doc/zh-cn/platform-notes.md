# 各平台实现说明

## Windows

- `nodeid.LocalNodeID` 将注册表 `HKLM\SOFTWARE\Microsoft\Cryptography\MachineGuid` 与系统启动盘卷序列号（`GetVolumeInformationW`）组合派生，确保非特权用户进程与 `LocalSystem` 系统服务算出完全相同的 `4x4` `NodeID`，同时区分克隆到不同启动盘上的系统镜像。
- `bridge.SystemSocketPath` 与 `bridge.UserSocketPath` 基于 `AF_UNIX` 本地套接字，通过 `MyGo-Helper/localipc` 施加 Win32 DACL 与进程令牌完整性校验（`SIO_AF_UNIX_GETPEERPID`）。
- `etcores` 将通过 SHA-256 校验的 `easytier-core.exe` 与 `easytier-cli.exe` 以原子重命名方式缓存于 `%LOCALAPPDATA%\MyGo\cores\<tag>\`。

## macOS

- `nodeid.LocalNodeID` 组合 `IOPlatformUUID` 与 `/System/Volumes/Data` APFS 数据卷 UUID，系统 OTA 升级保持 `NodeID` 不变，抹盘重装系统后自动生成新标识。
- `bridge` 通过内核 `LOCAL_PEERCRED` 校验本地 Unix 套接字调用方凭据。
- `etcores` 将通过校验的官方内核缓存于 `~/Library/Application Support/MyGo/cores/<tag>/`。

## Linux

- `nodeid.LocalNodeID` 读取 `/etc/machine-id`（缺失时回退 `/var/lib/dbus/machine-id`）。
- `bridge` 通过内核 `SO_PEERCRED` 与 `SO_PEERGROUPS`（`MyGo-Helper/localipc`）核验本地对端身份。
- `etcores` 将通过校验的官方内核缓存于 `$XDG_DATA_HOME/mygo/cores/<tag>/`（或 `~/.local/share/mygo/cores/<tag>/`）。

## Android

- `androidbridge` 通过 `MyGoIdentityProvider`（`${applicationId}.mygo.netid`）在官方 MyGo 兄弟 APK 之间达成 `NodeID` 共识：调用方经 `PackageManager.GET_SIGNING_CERTIFICATES` 多证书 SHA-256 白名单鉴权，采用**最早时间戳胜出**（`Earliest-Timestamp Wins`）策略并将 `<filesDir>/mygo_node_id.json` 绑定至当前手机 `self_android_id`（排除出云端自动备份）。
- `BridgeService` 通过 Android Binder 传递 `Os.socketpair(AF_UNIX, SOCK_STREAM)` 文件描述符（`net.FileConn`），零本地 TCP 端口同时支持 `VpnService` `tun0`（`android_vpn`）与无系统 VPN 用户态 SOCKS5 TCP/UDP + 入站虚拟流转发（`android_userspace`）。
- `ConnectivityManager` 网卡链路快照接入 `netaddr.RegisterInterfaceProvider`，解决 Android 11+（`targetSdk 36`）限制普通应用直接访问 `NETLINK_ROUTE` 套接字的问题。

# 翻译指南

`doc/en-us/` 为英文权威源文档，`doc/zh-cn/` 为结构完全对应的简体中文镜像文档。所有语言目录必须保持完全一致的 Markdown 文件集合、标题层级序列、表格总行数以及逐字节一致的围栏代码块（由 `go run ./tools/checkdocs` 自动校验）。Go 标识符、协议字面量（`mygo-netbridge/v1`、`android_userspace`、`userspace_socks5`）、套接字文件名与命令行指令一律保持原文不翻译。

| English | 简体中文 |
|---|---|
| Node ID (`4x4` `NodeID`) | 节点 ID（`4x4` `NodeID`） |
| App Network Assistant | App 组网助手 |
| sibling app | 兄弟应用 |
| earliest-timestamp wins | 最早时间戳胜出 |
| duplicate-network arbitration | 重复组网仲裁 |
| delegated to hub (`DelegatedToHub`) | 由组网助手托管（`DelegatedToHub`） |
| standalone mode (`RunStandalone`) | 独立组网模式（`RunStandalone`） |
| non-VPN userspace hub mode | 无系统 VPN 用户态协同模式 |
| standby wake lease | 待机唤醒保活租约 |
| proxy TUN exclusion | 代理虚拟网卡剔除 |
| Fusion sentinel address | 融合占位哨兵地址 |
| Fake-IP blocking | Fake-IP 拦截 |
| in-place promotion (legacy ID) | 原地自动升级（旧版兼容 ID） |
| three-tier endpoint selection | 三层地址选路 |

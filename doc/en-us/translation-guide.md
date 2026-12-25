# Translation guide

`doc/en-us/` is the authoritative English reference and `doc/zh-cn/` is its structural Simplified Chinese mirror. Every language tree must contain the exact same Markdown files, heading levels, table row counts, and byte-identical fenced code blocks (`go run ./tools/checkdocs`). Keep Go identifiers, wire literals (`mygo-netbridge/v1`, `android_userspace`, `userspace_socks5`), socket names, and CLI commands untranslated.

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

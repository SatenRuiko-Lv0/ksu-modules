# KSU Modules Collection

面向 **KernelSU / APatch / Magisk**（推荐配合元模块 `magic_mount_rs`）的一组极简、跨机型、零冗余 Root 模块合集。  
所有原生二进制均由 **GitHub Actions 从源码自动编译**，零黑盒、零隐私配置，全模块内置 KernelSU `updateJson` 在线更新支持。

## 模块一览

| 模块目录 | 模块 ID | 语言 / 架构 | 简介 |
| --- | --- | --- | --- |
| [`sys-tweaks`](./sys-tweaks) | `sys_tweaks` | Shell / AWK（零后台进程） | 跨机型通用静态系统优化：内核网络调优（`BBR` / `fq` / `TFO=3` / `tcp_notsent_lowat=16384` / `16M` TCP 窗口上限）+ 全品牌国行 GMS 解锁（`magic_mount_rs` 只读托管 / 老环境两步真只读回退）+ 高通显示层温控防降刷（动态拉平 `thermallevel_to_fps.xml`）+ OPlus/ColorOS 动态温控放宽（不写死机型代号，强制保留 `68℃` 硬件关机红线）。 |
| [`lite-battery-sim`](./lite-battery-sim) | `lite_battery_sim` | 原生 C（~19 KB arm64） | 跨机型极简低功耗解容守护进程（v1.1）：默认 `uniform` 模式（100%↔10% 精准库仑计对称重映射保证每 1% 体感均匀 + 10%↔2% 硅碳 OCV/IR 补偿接力 + 隐藏区间真实电流积分充电），可选 `ondemand` 按需直通模式（>15% 及正常充电原厂直通保留闪充动画）；零杂音定时休眠、真实端电压连续 10 秒 2.85V 安全关机（含开机 180 秒保护）、RAM 状态快照零闪存磨损，支持 `SIGHUP` 热重载。 |
| [`coreproxy`](./coreproxy) | `coreproxy` | Shell（脚本引擎 + 场景自动化） | 纯 TUN 透明代理启动器（支持 `mihomo` / `sing-box` / `xray`）与 YAML 场景自动化（按 Wi-Fi / 移动网络 / 国家 / 漫游自动启停与切换策略组），采用 `device_config override` 防 GMS 云同步覆写热点 BPF、内存盘状态去重缓存防重启状态丢失。*(发布包仅含脚本与模板，需自备核心二进制与配置文件)* |
| [`tg-guard`](./tg-guard) | `tg_guard` | Go + Android DEX | 零轮询原生 Root 无人值守热点机/备用机总控：Telegram 仪表盘卡片、短信转发去重、40%~80% 自动旁路充电滞回、射频/网络守护与公网 ADB 隔离。 |
| [`v6punch`](./v6punch) | `v6punch` | Go | 双栈 IPv6 直连打洞与低延迟 TCP/UDP 转发桥接：Netlink 监听 IPv6 地址变动、1-RTT 建连、DoH 解析防 FakeIP 污染、SO_MARK 绕过本地 TUN。 |
| [`eth-tether`](./eth-tether) | `eth_tether` | Shell + Android DEX | USB 网卡 / 以太网原生共享自动化监听守护模块。 |
| [`lannas`](./lannas) | `lannas` | Go | 原生 Root 零冻结内网轻量 NAS（FTP / HTTP / WebDAV / DLNA / mDNS + 内置 WebUI）。 |
| [`ddnsgo`](./ddnsgo) | `ddnsgo` | Shell + `ddns-go` | Android Root 环境 `ddns-go` 自动守护与移动网 WAN IPv6 精准获取。 |

## 安装与在线更新

1. 前往本仓库 [Releases](https://github.com/SatenRuiko-Lv0/ksu-modules/releases/latest) 下载所需模块的 `.zip` 包，在 KernelSU / APatch / Magisk 管理器中刷入并重启即可。
2. 所有模块均在 `module.prop` 中配置了 `updateJson`，可在 KernelSU 管理器内直接检测更新。
3. 使用 `sys-tweaks` 的国行 `/my_product` 挂载功能时，建议搭配 `magic_mount_rs` 元模块（安装脚本会自动添加所需 `partitions`）。

## 安全与免责声明

- **`sys-tweaks`**：动态温控放宽已保留 `68℃` 硬件过温关机与高通芯片底层结温保护，但高负载/高温下使用仍请注意设备散热。
- **`lite-battery-sim`**：默认针对硅碳电池设 `MIN_V=2900` / `AUTO_SHUTDOWN_V=2850`，如使用传统石墨电池或更注重电芯寿命，请在 `/data/adb/modules/lite_battery_sim/config.conf` 中调高至 `3050` / `3020` 后点 KSU Action 热重载。
- 本仓库所有示例配置文件均已完全脱敏，不含任何个人域名、Wi-Fi 名称、密钥或设备信息。

## 致谢（Credits）

- 国行 GMS 路径扫描与精准裁剪思路参考 [fei-ke/Unlock-CN-GMS](https://github.com/fei-ke/Unlock-CN-GMS)
- 电压模拟解容与低压保护思路受开源 `battery-simulator` 社区项目启发
- `ddnsgo` 模块集成官方 [jeessy2/ddns-go](https://github.com/jeessy2/ddns-go)
- `coreproxy` 兼容 [MetaCubeX/mihomo](https://github.com/MetaCubeX/mihomo)、[SagerNet/sing-box](https://github.com/SagerNet/sing-box)、[XTLS/Xray-core](https://github.com/XTLS/Xray-core)

## License

[MIT License](./LICENSE)

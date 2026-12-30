# CoreProxy v1.0（纯 TUN 极简省电模块）

全新独立的 Android Root **纯裸核 TUN 代理启动器**（支持 `mihomo` / `sing-box` / `xray` 三核心），数据目录为 `/data/adb/coreproxy`。

## 核心特性

- **极致精简、零多余防火墙操作**
  - 无 TPROXY / REDIRECT、无 `net.inotify`、无自带 WebUI、无私人 DNS / 防火墙清链 / Fake-IP ping 等冗余补丁。
  - 仅在启用时写入必要的 TUN 策略路由（`6999/7000-7003`，默认 `inbound_bypass_mark="0x10000000/0x10000000"` 避开 Android `netd` 与上游 `sing-tun` 默认 mark）与 `FORWARD` 热点转发规则，停止时幂等彻底清理。
- **后台零轮询省电 & 防狂点竞态**
  - 常驻仅 3 个内核态阻塞 `inotifyd`（无事件时 0% CPU）：监听模块开关（`disable`）、配置文件热重载（`scene.yaml` / `coreproxy.conf`）、网络路由表变动（`/data/misc/net/rt_tables`）。
  - `coreproxy.inotify` 采用独立 `--worker` 进程 + 防抖按 `disable` 最终状态对齐，`coreproxy.service` 内置原子互斥锁与启动后二次核验，反复快速点击 KSU 开关绝不会出现状态错乱。
  - 纯网络状态指纹不包含热点 AP 状态与核心运行态；开关本机热点、USB 共享或路由表抖动不会误触发。
  - 默认切网防抖 `1` 秒（`scene_debounce_sec=1`），保存 `scene.yaml` / `coreproxy.conf` 热重载**零等待立即生效**。
- **两段式 `scene.yaml` 智能场景引擎**
  - 与 Mihomo 一致的 YAML 语法（零外部依赖，纯 BusyBox `awk` 解析），保存即热重载；若格式/缩进有误，仅在卡片提示行号错误，绝不误停核心。
  - 唯一总开关：顶部 `# manual: true` 一键注释切换——**有 `#` 注释 = 自动模式**（默认），**去掉 `#` = 纯手动模式**（亦支持简写 `manual` / `manual:` 及旧版 `manual: false`）。
  - **第一段 `proxy`**：只管开关（`mobile` / `wifi` / `airplane` / `wifi-off` 黑名单 / `wifi-on` 白名单 / 可选 `foreign`、`roaming`、`country-*`、`sim-*`），短暂断网 `offline` 自动保持现状。
  - **第二段 `groups`**：只管策略组出站（`default` + 从上往下覆盖的 `overrides`，支持多 Wi-Fi `[A, B*]`、`close-conns: true` 按需断连，切回默认网络自动恢复 `default`）。
  - 国家判断仅读取蜂窝基站/SIM 属性，不受 OpenWrt Wi-Fi 地区码影响，且不会把空值误判为国外。
- **智能暂停与切网自动恢复**
  - 在自动模式（`# manual: true` 已注释）下点 KSU 模块开关「关闭」会记住当前网络状态并暂停；开关本机热点等无关变化不会把它拉起。
  - 当真正发生智能模式关心的网络变化（如切到流量、换 Wi-Fi、进出飞行模式）且新网络按规则应开启时，自动拉起核心并同步删除 `disable` 恢复开启状态。
  - 若想彻底锁死为手动模式，只需在 MT 管理器中对 `scene.yaml` 顶部 `# manual: true` 一键取消注释即可（恢复自动模式时再一键加上 `#`）。
- **跨机型通用网络探测**
  - 默认 `wifi_interface="auto"`，优先通过 `cmd wifi status` 识别**真正连接上的 Wi-Fi**（不会把“飞行模式开着 Wi-Fi 开关但未连接”或“手机开热点”误判为已连 Wi-Fi）。
  - 移动网络结合 `mobile_data` 开关与系统默认路由（兼容高通/联发科/三星/Pixel/展锐及 464XLAT，避免 VoLTE/IMS 假在线误判）。
- **KSU 模块卡片单行精简状态 + Action 按钮**
  - 优先使用 `ksud module config set --temp override.description` 动态展示精简状态（不修改 `module.prop`，重启自动清空）：
    - `🟢 mihomo · 国内策略=DIRECT`（多组时显示 `+N`；TUN 异常时追加 `· TUN未就绪`）
    - `⏸ mihomo · WiFi暂停` / `⏸ mihomo · 飞行模式暂停`
    - `⚪ mihomo · 暂关（切网恢复）` / `⚪ mihomo · 已停止`
    - `🛠 mihomo · 手动运行中` / `🛠 mihomo · 手动已停止`
    - `⚠️ mihomo · scene.yaml 第2行有误` / `🔴 mihomo · 启动失败`
  - 点击 Action 按钮可立即查看核心状态、PID、内存、TUN、规则数与完整分组详情，并强制重新评估 `scene.yaml`。
- **干净的按需目录与备份升级逻辑**
  - 首次安装仅创建 `bin/`、`run/`、`mihomo/log/`、`scripts/`；覆盖升级才创建 `backup/` 并按时间戳备份现有 `coreproxy.conf`、`scene.yaml`（仅保留最近 3 份），保留用户配置。
  - 原子替换二进制避免 `ETXTBSY`，且**绝不覆盖已有的非空 `config.yaml` 与 `proxy_providers/`**。
- **自动日志分目录与 Go 内存软上限**
  - 核心日志统一输出到 `/data/adb/coreproxy/<核心>/log/`，启动时自动创建目录并按 `log_keep_days` / `log_keep_count` 自动轮转清理。
  - `coreproxy.conf` 默认配置 `go_memlimit="80MiB"`（保持 Go 默认 `GOGC=100` 平时零额外 GC，配合默认 `GODEBUG=madvdontneed=1` 立即向内核归还已释放页消除 `LazyFree` 虚高，防止长期高吞吐/重载后内存飙高；留空 `""` 可禁用）。

## 常用调试命令

```sh
# 查看实时环境与规则命中情况
/data/adb/coreproxy/scripts/scene.sh --test

# 离线模拟场景规则（不会启停核心或调用 API）
/data/adb/coreproxy/scripts/scene.sh --test wifi=true ssid="Home_5G"
/data/adb/coreproxy/scripts/scene.sh --test net=mobile country=jp roaming=true

# 强制重新评估并应用当前场景规则
/data/adb/coreproxy/scripts/scene.sh --force

# 手动启停核心
/data/adb/coreproxy/scripts/coreproxy.service start
/data/adb/coreproxy/scripts/coreproxy.service stop
/data/adb/coreproxy/scripts/coreproxy.service status
```

## 电脑端维护与重新打包

```sh
# 打包完整个人版（包含 mihomo 核心、Geo 文件、规则、清理后的 ui）
python scripts/build_zip.py

# 仅打包轻量脚本版（不含核心与 Geo/UI 资源）
python scripts/build_zip.py --scripts-only
```

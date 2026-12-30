#!/system/bin/sh
# KernelSU / Magisk / APatch module Action button handler (zero background cost)

export PATH="/data/adb/magisk:/data/adb/ksu/bin:/data/adb/ap/bin:$PATH:/data/data/com.termux/files/usr/bin"

scripts_dir="/data/adb/coreproxy/scripts"
if [ ! -f "${scripts_dir}/coreproxy.conf" ]; then
    echo "错误: 未找到 ${scripts_dir}/coreproxy.conf"
    exit 1
fi

. "${scripts_dir}/coreproxy.conf"
base_dir="${base_dir:-/data/adb/coreproxy}"
run_path="${run_path:-${base_dir}/run}"
core_name="${core_name:-mihomo}"
pid_file="${pid_file:-${run_path}/${core_name}.pid}"
tun_device="${tun_device:-meta}"

echo "========================================"
echo "  CoreProxy v1.0 状态检查与规则同步"
echo "========================================"
echo "当前核心: ${core_name}"

pid=""
if [ -f "${pid_file}" ]; then
    p="$(cat "${pid_file}" 2>/dev/null | tr -d ' \r\n')"
    if [ -n "$p" ] && kill -0 "$p" 2>/dev/null; then
        pid="$p"
    fi
fi
if [ -z "$pid" ]; then
    pid="$(pidof "${core_name}" 2>/dev/null | awk '{print $1}')"
fi

if [ -n "$pid" ]; then
    mem="$(awk '/^VmRSS:/{print $2$3}' "/proc/${pid}/status" 2>/dev/null)"
    echo "运行状态: 运行中 (PID: ${pid}, 内存: ${mem:-未知})"
else
    echo "运行状态: 未运行"
fi

if [ -n "${tun_device}" ]; then
    if ip link show "${tun_device}" >/dev/null 2>&1; then
        echo "TUN 网卡: ${tun_device} (已就绪)"
    else
        echo "TUN 网卡: ${tun_device} (未检测到)"
    fi
fi

v4_cnt="$(ip rule show 2>/dev/null | grep -cE '^(6999|7000|7001|7002|7003):')"
v6_cnt="$(ip -6 rule show 2>/dev/null | grep -cE '^(6999|7000|7001|7002|7003):')"
echo "模块路由: IPv4=${v4_cnt} 条, IPv6=${v6_cnt} 条 (6999/7000-7003)"
tbl="${tun_table_id:-2022}"
gpref="${tun_goto_pref:-9010}"
ar4_cnt="$(ip rule show 2>/dev/null | awk -v tbl="$tbl" -v gpref="$gpref" '$1==(gpref ":") || ($1!="7002:" && index($0,"lookup " tbl)>0){c++} END{print c+0}')"
ar6_cnt="$(ip -6 rule show 2>/dev/null | awk -v tbl="$tbl" -v gpref="$gpref" '$1==(gpref ":") || ($1!="7002:" && index($0,"lookup " tbl)>0){c++} END{print c+0}')"
echo "核心路由: IPv4=${ar4_cnt} 条, IPv6=${ar6_cnt} 条 (${gpref}/table ${tbl})"

if [ "${enable_tun_forward:-true}" = "true" ]; then
    settings_bin="$(command -v settings 2>/dev/null || true)"
    [ -z "$settings_bin" ] && [ -x /system/bin/settings ] && settings_bin="/system/bin/settings"
    if [ -n "$settings_bin" ]; then
        to_val="$("$settings_bin" get global tether_offload_disabled 2>/dev/null | tr -d ' \r\n')"
        if [ "$to_val" = "1" ]; then
            echo "热点 HAL: 已关闭 (tether_offload_disabled=1)"
        else
            echo "热点 HAL: 未关闭 (值=${to_val:-null})"
        fi
    fi

    dc_bin="$(command -v device_config 2>/dev/null || true)"
    [ -z "$dc_bin" ] && [ -x /system/bin/device_config ] && dc_bin="/system/bin/device_config"
    if [ -n "$dc_bin" ]; then
        bpf_cfg="$("$dc_bin" get connectivity override_tether_enable_bpf_offload 2>/dev/null | tr -d ' \r\n')"
        bpf_live="$(dumpsys tethering 2>/dev/null | awk '/mIsBpfEnabled:/{print $2; exit}' | tr -d '\r\n')"
        if [ "$bpf_live" = "false" ]; then
            echo "热点 BPF: 已关闭 (mIsBpfEnabled=false，IPv6 无绕过)"
        elif [ "$bpf_cfg" = "false" ]; then
            echo "热点 BPF: 开关已写入(false)，当前仍活跃(mIsBpfEnabled=${bpf_live:-true})，请重启一次手机生效"
        else
            echo "热点 BPF: 未关闭 (cfg=${bpf_cfg:-null}, live=${bpf_live:-unknown}，警告: 热点下挂 IPv6 可能绕过 TUN!)"
        fi
    fi
fi

echo "----------------------------------------"
if [ -x "${scripts_dir}/scene.sh" ]; then
    echo "正在强制重新评估 scene.yaml ..."
    "${scripts_dir}/scene.sh" --force
    echo "--- 当前实时规则详情 ---"
    "${scripts_dir}/scene.sh" --test
else
    echo "未找到 scene.sh"
fi

if [ -s "${run_path}/check.log" ]; then
    echo "----------------------------------------"
    echo "最近 check.log (最多 10 行):"
    tail -n 10 "${run_path}/check.log"
fi

if [ -s "${run_path}/error_${core_name}.log" ]; then
    echo "----------------------------------------"
    echo "最近 error_${core_name}.log (最多 10 行):"
    tail -n 10 "${run_path}/error_${core_name}.log"
fi

echo "========================================"

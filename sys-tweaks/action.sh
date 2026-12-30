#!/system/bin/sh
# KSU Action: re-apply config.conf and display real-time read-back status

MODDIR="$(cd "$(dirname "$0")" 2>/dev/null && pwd)"
[ -n "$MODDIR" ] || MODDIR="${0%/*}"

sh "${MODDIR}/apply.sh" action >/dev/null 2>&1
read_val() { [ -r "$1" ] && cat "$1" 2>/dev/null || true; }

echo "========================================"
echo "  System Tweaks (KSU) 实时状态"
echo "========================================"
echo "[网络优化]"
echo "  拥塞/队列: $(read_val /proc/sys/net/ipv4/tcp_congestion_control) / $(read_val /proc/sys/net/core/default_qdisc)"
echo "  TFO/黑洞:  $(read_val /proc/sys/net/ipv4/tcp_fastopen) / $(read_val /proc/sys/net/ipv4/tcp_fastopen_blackhole_timeout_sec)s | SSAI=$(read_val /proc/sys/net/ipv4/tcp_slow_start_after_idle) | lowat=$(read_val /proc/sys/net/ipv4/tcp_notsent_lowat)"
echo "  TCP 窗口:  rmem=$(read_val /proc/sys/net/ipv4/tcp_rmem)"
echo "             wmem=$(read_val /proc/sys/net/ipv4/tcp_wmem)"

echo ""
echo "[CN GMS 解锁]"
if pm list features 2>/dev/null | grep -qiE 'cn\.google|services_updater'; then
    echo "  状态: 仍检测到国行 GMS 限制 feature"
else
    echo "  状态: 已解锁 (无 cn.google.services 限制)"
fi

echo ""
echo "[温控与防降刷]"
if [ -f /vendor/etc/display/thermallevel_to_fps.xml ]; then
    FPS_SET="$(awk '/<Device[[:space:]]+version="1"/,/<\/Device>/{if(match($0,/fps="[0-9]+"/)) print substr($0,RSTART+5,RLENGTH-6)}' /vendor/etc/display/thermallevel_to_fps.xml 2>/dev/null | sort -nu | tr '\n' ' ')"
    echo "  显示层温控 FPS 档位: ${FPS_SET:-未知}Hz"
fi
if [ -n "$(getprop persist.sys.oiface.enable 2>/dev/null)" ]; then
    echo "  horae 服务: $(getprop init.svc.horae 2>/dev/null) (enable=$(getprop persist.sys.horae.enable 2>/dev/null))"
    echo "  shell-temp: $(read_val /proc/shell-temp) | cool_down=$(read_val /sys/class/oplus_chg/battery/cool_down)"
    for HTP in /odm/etc/temperature_profile/sys_high_temp_protect*.xml; do
        [ -f "$HTP" ] || continue
        echo "  高温保护: $(grep -oE 'DisableFlashChargeLimit>[0-9]+|HighTemperatureProtectShutDown>[0-9]+' "$HTP" 2>/dev/null | tr '\n' ' ')"
    done
fi
echo "========================================"

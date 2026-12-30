#!/system/bin/sh
# KSU / Magisk / APatch Action button: live DDNS-Go & WAN IPv6 check + start/refresh

unset ASH_STANDALONE
export PATH="/system/bin:/system/xbin:/data/adb/magisk:/data/adb/ksu/bin:/data/adb/ap/bin:$PATH"
case "$0" in
    /*)  MODDIR="${0%/*}" ;;
    */*) MODDIR="$(cd "${0%/*}" 2>/dev/null && pwd)" ;;
    *)   MODDIR="$(pwd)" ;;
esac
cd / 2>/dev/null || true

echo "========================================"
echo "  DDNS-Go 实时状态与公网 IPv6 检查"
echo "========================================"

if [ -f "${MODDIR}/disable" ]; then
    echo "模块状态: 已停用 (disable 标志存在)"
else
    /system/bin/sh "${MODDIR}/ddnsgo.sh" start >/dev/null 2>&1
fi

pid="$(busybox pidof ddns-go 2>/dev/null | awk '{print $1}')"
[ -n "$pid" ] || pid="$(pidof ddns-go 2>/dev/null | awk '{print $1}')"
if [ -n "$pid" ]; then
    mem="$(awk '/^VmRSS:/{print $2$3}' "/proc/${pid}/status" 2>/dev/null)"
    echo "运行状态: 运行中 (PID: ${pid}, 内存: ${mem:-?})"
    echo "管理面板: http://127.0.0.1:9876"
else
    echo "运行状态: 未运行"
fi

wan_info="$("/system/bin/sh" "${MODDIR}/get_wan_ipv6.sh" --with-iface 2>/dev/null || true)"
if [ -n "$wan_info" ]; then
    echo "当前出口公网 IPv6: ${wan_info}"
else
    echo "当前出口公网 IPv6: 未获取到 (当前默认网络无公网 IPv6)"
fi

echo "配置文件: /data/media/0/.ddns_go_config.yaml"

if [ -f "${MODDIR}/ddns-go.log" ]; then
    echo "----------------------------------------"
    echo "最近日志 (最多 12 行):"
    tail -n 12 "${MODDIR}/ddns-go.log"
fi
echo "========================================"

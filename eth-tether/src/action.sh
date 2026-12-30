#!/system/bin/sh
# KSU / Magisk / APatch Action button: inspect eth* & tethering status and ensure active

export PATH="/data/adb/magisk:/data/adb/ksu/bin:/data/adb/ap/bin:$PATH:/system/bin"
case "$0" in
    /*)  MODDIR="${0%/*}" ;;
    */*) MODDIR="$(cd "${0%/*}" 2>/dev/null && pwd)" ;;
    *)   MODDIR="$(pwd)" ;;
esac

echo "========================================"
echo "  Ethernet Tethering 状态检查与拉起"
echo "========================================"

if [ -f "${MODDIR}/disable" ]; then
    echo "模块状态: 已停用 (disable 标志存在)"
else
    echo "正在检查并同步以太网共享状态..."
    sh "${MODDIR}/eth_tether.sh" ensure
fi

echo "----------------------------------------"
echo "以太网网卡:"
found=0
for d in /sys/class/net/eth[0-9]*; do
    [ -d "$d" ] || continue
    found=1
    name="${d##*/}"
    st="$(cat "${d}/operstate" 2>/dev/null)"
    car="$(cat "${d}/carrier" 2>/dev/null)"
    ip4="$(ip -4 -o addr show dev "$name" 2>/dev/null | awk '{print $4; exit}')"
    echo "  ${name}: state=${st:-?} carrier=${car:-?} ipv4=${ip4:-无}"
done
[ "$found" -eq 0 ] && echo "  未检测到 eth* 网口"

echo "----------------------------------------"
echo "系统 Tethering 状态:"
dumpsys tethering 2>/dev/null | awk '
    /^  Tether state:/ { p=1; print; next }
    p && /^  [A-Z]/ { exit }
    p { print }
'

if [ -f "${MODDIR}/status.log" ]; then
    echo "----------------------------------------"
    echo "最近日志 (最多 8 行):"
    tail -n 8 "${MODDIR}/status.log"
fi
echo "========================================"

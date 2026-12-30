#!/system/bin/sh
unset ASH_STANDALONE
cd /

MODDIR="${0%/*}"
DATA_DIR="/data/adb/lannas"
BIN="${MODDIR}/bin/lannas"

echo "========================================"
echo "  LanNAS v1.0 运行状态"
echo "========================================"
/system/bin/sh "${MODDIR}/lannas_ctl.sh" status || true
"$BIN" -config "${DATA_DIR}/config.yaml" -check 2>&1 || true

WLAN_IP="$(/system/bin/ip -4 -o addr show dev wlan2 2>/dev/null | awk '{print $4}' | cut -d/ -f1 | head -n1)"
ETH_IP="$(/system/bin/ip -4 -o addr show dev eth0 2>/dev/null | awk '{print $4}' | cut -d/ -f1 | head -n1)"
echo "----------------------------------------"
[ -n "$WLAN_IP" ] && echo "热点地址: http://${WLAN_IP}:1112  |  WebDAV: /dav/  |  FTP: ${WLAN_IP}:1111"
[ -n "$ETH_IP" ] && echo "有线地址: http://${ETH_IP}:1112  |  WebDAV: /dav/  |  FTP: ${ETH_IP}:1111"
echo "mDNS 地址: http://8t.local:1112  |  M3U: /playlist.m3u"
echo "----------------------------------------"
echo "最近日志 (最多 8 行):"
tail -n 8 "${DATA_DIR}/run.log" 2>/dev/null || echo "(暂无日志)"
echo "========================================"

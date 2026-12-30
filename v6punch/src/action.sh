#!/system/bin/sh
unset ASH_STANDALONE
cd /

MODDIR="${0%/*}"
DATA_DIR="/data/adb/v6punch"
BIN="${MODDIR}/bin/v6punch"
CTL="${MODDIR}/v6punch_ctl.sh"

echo "========================================"
echo "  V6Punch v1.6 状态与双向打洞实测"
echo "========================================"

WAS_RUNNING=0
if /system/bin/sh "$CTL" status; then
    WAS_RUNNING=1
fi

"$BIN" -config "${DATA_DIR}/config.yaml" -check 2>&1 || true
echo ""
echo "提示：两端同时点「操作」即可实时互测 UDP + TCP 同时打开！"
echo "临时释放端口进行独占实测..."

if [ "$WAS_RUNNING" -eq 1 ]; then
    /system/bin/sh "$CTL" stop >/dev/null 2>&1
fi

"$BIN" -config "${DATA_DIR}/config.yaml" -probe 2>&1 || true

if [ ! -f "${MODDIR}/disable" ]; then
    /system/bin/sh "$CTL" start >/dev/null 2>&1
    echo "守护进程已恢复运行。"
fi

if [ -s "${DATA_DIR}/run.log" ]; then
    echo "----------------------------------------"
    echo "最近日志 (最多 8 行):"
    tail -n 8 "${DATA_DIR}/run.log"
fi
echo "========================================"

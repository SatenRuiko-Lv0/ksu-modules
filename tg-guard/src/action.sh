#!/system/bin/sh
unset ASH_STANDALONE
cd /

MODDIR="${0%/*}"
DATA_DIR="/data/adb/tg_guard"
BIN="${MODDIR}/bin/tg_guard"
CTL="${MODDIR}/tg_guard_ctl.sh"

echo "========================================"
echo "  TG Guard v1.0 状态体检"
echo "========================================"

if /system/bin/sh "$CTL" status; then
    p="$(cat "${DATA_DIR}/tg_guard.pid" 2>/dev/null | tr -d ' \r\n')"
    if [ -n "$p" ] && [ -f "/proc/${p}/status" ]; then
        mem="$(awk '/^VmRSS:/{print $2$3}' "/proc/${p}/status" 2>/dev/null)"
        echo "内存占用: ${mem:-未知}"
    fi
else
    echo "服务未运行，尝试拉起..."
    /system/bin/sh "$CTL" start
fi

echo "----------------------------------------"
"$BIN" -config "${DATA_DIR}/config.yaml" -check 2>&1 || true
echo "----------------------------------------"
"$BIN" -config "${DATA_DIR}/config.yaml" -status 2>&1 || true

if [ -s "${DATA_DIR}/run.log" ]; then
    echo "----------------------------------------"
    echo "最近日志 (最多 12 行):"
    tail -n 12 "${DATA_DIR}/run.log"
fi
echo "========================================"

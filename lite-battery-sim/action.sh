#!/system/bin/sh
# KSU Action: hot-reload config.conf (SIGHUP) & print real-time telemetry + resource metrics

MODDIR="$(cd "$(dirname "$0")" 2>/dev/null && pwd)"
[ -n "$MODDIR" ] || MODDIR="${0%/*}"

PID=""
[ -r /dev/lite_batt.lock ] && PID="$(cat /dev/lite_batt.lock 2>/dev/null)"

if [ -n "$PID" ] && kill -0 "$PID" 2>/dev/null; then
    kill -HUP "$PID" 2>/dev/null || true
    sleep 1
    STATE="运行中 (PID=${PID}, 已热重载配置)"
else
    STATE="未运行，正在启动..."
    "$MODDIR/bin/batt_sim" "$MODDIR" >/dev/null 2>&1 &
    sleep 1
    [ -r /dev/lite_batt.lock ] && PID="$(cat /dev/lite_batt.lock 2>/dev/null)"
fi

ANON_KB="?"
CPU_MS="?"
CTXT="?"
if [ -n "$PID" ] && [ -r "/proc/${PID}/status" ]; then
    ANON_KB="$(awk '/^RssAnon:/{print $2}' "/proc/${PID}/status" 2>/dev/null)"
    CTXT="$(awk '/^voluntary_ctxt_switches:/{v=$2} /^nonvoluntary_ctxt_switches:/{n=$2} END{print v+n}' "/proc/${PID}/status" 2>/dev/null)"
    CPU_MS="$(awk '{print ($14+$15)*10}' "/proc/${PID}/stat" 2>/dev/null)"
fi

echo "========================================"
echo "  Lite Battery Sim v1.1 实时状态"
echo "========================================"
echo "进程状态: ${STATE}"
echo "资源开销: 私有内存=${ANON_KB:-?} KB | 累计CPU=${CPU_MS:-?} ms | 切换=${CTXT:-?}"

if [ -r /dev/lite_batt.status ]; then
    . /dev/lite_batt.status
    T_INT=$((temp_dc / 10))
    T_DEC=$((temp_dc % 10))
    [ "$T_DEC" -lt 0 ] && T_DEC=$((-T_DEC))
    SCR="灭屏"
    [ "$screen_on" = "1" ] && SCR="亮屏"
    MODE_TXT="均匀重映射 (uniform)"
    [ "$mode" = "ondemand" ] && MODE_TXT="按需直通 (ondemand)"
    OUT_TXT="模拟接管"
    [ "$passthrough_reset" = "1" ] && OUT_TXT="原厂直通"
    echo "----------------------------------------"
    echo "运行模式: ${MODE_TXT} | 当前输出: ${OUT_TXT}"
    echo "硬件识别: ${cells}电芯 | 满电标定=${eff_max_v} mV | 极简休眠 (${poll_sec}s)"
    echo "模拟电量: ${sim_percent}%  (内核: ${kernel_percent}% | 重映射: ${mapped_kcap}% | OCV曲线: ${voltage_percent}%)"
    echo "电池电压: ${voltage_mv} mV (IR 估算 OCV: ${ocv_est_mv} mV) | 电流: ${current_ma} mA | 温度: ${T_INT}.${T_DEC}°C"
    echo "充放状态: ${status} | 屏幕: ${SCR} | 累计采样: ${ticks} 次"
    echo "容量健康: ${rm_mah} / ${fcc_mah} mAh | SOH: ${soh}% | 循环: ${cycles} 次"
else
    echo "状态快照尚未生成，请稍后再点一次查看。"
fi
echo "========================================"

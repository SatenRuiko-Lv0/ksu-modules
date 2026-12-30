#!/system/bin/sh
unset ASH_STANDALONE
cd /

MODDIR="${0%/*}"
DATA_DIR="/data/adb/tg_guard"
BIN="${MODDIR}/bin/tg_guard"
DEX="${MODDIR}/sms_ctl.dex"
PID_FILE="${DATA_DIR}/tg_guard.pid"
PROP_FILE="${MODDIR}/module.prop"
BASE_DESC="零轮询原生 Root 无人值守总控：短信转发/回信、4G/5G三指标切换、实时定位地图、40-80%自动旁路、无线自愈、自动熄屏与ADB5555"

update_desc() {
    local status="$1"
    [ -f "$PROP_FILE" ] || return 0
    sed -i "s|^description=.*|description=[${status}] ${BASE_DESC}|" "$PROP_FILE" 2>/dev/null || true
}

escape_cgroup() {
    local p="$1"
    [ -n "$p" ] || return 0
    for cg in /sys/fs/cgroup/cgroup.procs /dev/freezer/cgroup.procs /dev/cpuset/cgroup.procs /dev/cpuctl/cgroup.procs /dev/stune/cgroup.procs /dev/memcg/cgroup.procs /dev/blkio/cgroup.procs; do
        [ -w "$cg" ] && printf '%s\n' "$p" > "$cg" 2>/dev/null || true
    done
    [ -w "/proc/${p}/oom_score_adj" ] && printf '%s\n' "-900" > "/proc/${p}/oom_score_adj" 2>/dev/null || true
}

get_pid() {
    local p=""
    if [ -f "$PID_FILE" ]; then
        p="$(cat "$PID_FILE" 2>/dev/null | tr -d ' \r\n')"
        if [ -n "$p" ] && kill -0 "$p" 2>/dev/null; then
            echo "$p"
            return 0
        fi
    fi
    p="$(/system/bin/pidof tg_guard 2>/dev/null | awk '{print $1}')"
    if [ -n "$p" ] && kill -0 "$p" 2>/dev/null; then
        echo "$p"
        return 0
    fi
    return 1
}

stop_daemon() {
    local p i=0
    if p="$(get_pid)"; then
        escape_cgroup "$p"
        kill "$p" 2>/dev/null || true
        while kill -0 "$p" 2>/dev/null && [ "$i" -lt 10 ]; do
            sleep 0.3 2>/dev/null || sleep 1
            i=$((i + 1))
        done
        kill -0 "$p" 2>/dev/null && kill -9 "$p" 2>/dev/null || true
    fi
    rm -f "$PID_FILE" 2>/dev/null || true
}

start_daemon() {
    mkdir -p "$DATA_DIR" 2>/dev/null || true
    if [ ! -f "${DATA_DIR}/config.yaml" ] && [ -f "${MODDIR}/config.yaml.example" ]; then
        cp "${MODDIR}/config.yaml.example" "${DATA_DIR}/config.yaml"
        chmod 0600 "${DATA_DIR}/config.yaml" 2>/dev/null || true
    fi
    if [ -f "${MODDIR}/disable" ]; then
        stop_daemon
        update_desc "已禁用"
        return 0
    fi
    if get_pid >/dev/null 2>&1; then
        update_desc "运行中"
        return 0
    fi
    chmod 0755 "$BIN" 2>/dev/null || true
    chmod 0644 "$DEX" 2>/dev/null || true
    if command -v setsid >/dev/null 2>&1; then
        setsid "$BIN" \
            -config "${DATA_DIR}/config.yaml" \
            -state "${DATA_DIR}/state.json" \
            -log "${DATA_DIR}/run.log" \
            -dex "$DEX" \
            >/dev/null 2>&1 < /dev/null &
    else
        nohup "$BIN" \
            -config "${DATA_DIR}/config.yaml" \
            -state "${DATA_DIR}/state.json" \
            -log "${DATA_DIR}/run.log" \
            -dex "$DEX" \
            >/dev/null 2>&1 < /dev/null &
    fi
    local newpid="$!"
    printf '%s' "$newpid" > "$PID_FILE"
    escape_cgroup "$newpid"
    sleep 1
    if p="$(get_pid)"; then
        escape_cgroup "$p"
        if "$BIN" -config "${DATA_DIR}/config.yaml" -check >/dev/null 2>&1; then
            update_desc "运行中"
        else
            update_desc "待配置 bot_token"
        fi
    else
        update_desc "启动失败"
    fi
}

case "$1" in
    start)
        start_daemon
        ;;
    stop)
        stop_daemon
        update_desc "已停止"
        ;;
    restart)
        stop_daemon
        start_daemon
        ;;
    status)
        if p="$(get_pid)"; then
            echo "tg_guard running (PID: $p)"
            exit 0
        else
            echo "tg_guard stopped"
            exit 1
        fi
        ;;
    *)
        echo "Usage: $0 {start|stop|restart|status}"
        exit 1
        ;;
esac

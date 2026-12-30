#!/system/bin/sh
unset ASH_STANDALONE
cd /

MODDIR="${0%/*}"
DATA_DIR="/data/adb/v6punch"
BIN="${MODDIR}/bin/v6punch"
PID_FILE="${DATA_DIR}/v6punch.pid"
PROP_FILE="${MODDIR}/module.prop"
BASE_DESC="零套壳 IPv6 双向打洞直连 Mihomo：支持两端自定义端口(443↔443)、UDP(ShadowQUIC) 与 TCP同时打开(Reality) 双模式"

update_desc() {
    local status="$1"
    [ -f "$PROP_FILE" ] || return 0
    sed -i "s|^description=.*|description=[${status}] ${BASE_DESC}|" "$PROP_FILE" 2>/dev/null || true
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
    p="$(/system/bin/pidof v6punch 2>/dev/null | awk '{print $1}')"
    if [ -n "$p" ] && kill -0 "$p" 2>/dev/null; then
        echo "$p"
        return 0
    fi
    return 1
}

stop_daemon() {
    local p i=0
    if p="$(get_pid)"; then
        kill "$p" 2>/dev/null || true
        while kill -0 "$p" 2>/dev/null && [ "$i" -lt 10 ]; do
            sleep 0.3 2>/dev/null || sleep 1
            i=$((i + 1))
        done
        kill -0 "$p" 2>/dev/null && kill -9 "$p" 2>/dev/null || true
    fi
    rm -f "$PID_FILE" 2>/dev/null || true
}

escape_cgroup() {
    local p="$1"
    [ -n "$p" ] || return 0
    for cg in /sys/fs/cgroup/cgroup.procs /dev/freezer/cgroup.procs /dev/cpuset/cgroup.procs /dev/cpuctl/cgroup.procs /dev/stune/cgroup.procs /dev/memcg/cgroup.procs /dev/blkio/cgroup.procs; do
        [ -w "$cg" ] && printf '%s' "$p" > "$cg" 2>/dev/null || true
    done
    [ -w "/proc/${p}/oom_score_adj" ] && printf '%s' "-900" > "/proc/${p}/oom_score_adj" 2>/dev/null || true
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
    if p="$(get_pid)"; then
        escape_cgroup "$p"
        update_desc "运行中"
        return 0
    fi
    chmod 0755 "$BIN" 2>/dev/null || true
    # Escape caller app cgroup (KSU Manager / MT Terminal) BEFORE spawning so ColorOS Hans cannot freeze it!
    escape_cgroup "$$"
    if command -v setsid >/dev/null 2>&1; then
        setsid nohup "$BIN" -config "${DATA_DIR}/config.yaml" -log "${DATA_DIR}/run.log" >/dev/null 2>&1 < /dev/null &
    else
        nohup "$BIN" -config "${DATA_DIR}/config.yaml" -log "${DATA_DIR}/run.log" >/dev/null 2>&1 < /dev/null &
    fi
    local newpid="$!"
    printf '%s' "$newpid" > "$PID_FILE"
    escape_cgroup "$newpid"
    sleep 1
    if p="$(get_pid)"; then
        escape_cgroup "$p"
        role="$(sed -n 's/^role:[[:space:]]*//p' "${DATA_DIR}/config.yaml" | head -n1 | awk '{print $1}')"
        proto="$(sed -n 's/^protocol:[[:space:]]*//p' "${DATA_DIR}/config.yaml" | head -n1 | awk '{print $1}')"
        wp="$(sed -n 's/^wan_port:[[:space:]]*//p' "${DATA_DIR}/config.yaml" | head -n1 | awk '{print $1}')"
        pp="$(sed -n 's/^peer_port:[[:space:]]*//p' "${DATA_DIR}/config.yaml" | head -n1 | awk '{print $1}')"
        update_desc "运行中 · ${role:-client} ${proto:-udp} ${wp:-443}↔${pp:-443}"
    else
        update_desc "启动失败"
    fi
}

case "$1" in
    start) start_daemon ;;
    stop) stop_daemon; update_desc "已停止" ;;
    restart) stop_daemon; start_daemon ;;
    status)
        if p="$(get_pid)"; then
            echo "v6punch running (PID: $p)"
            exit 0
        else
            echo "v6punch stopped"
            exit 1
        fi
        ;;
    *) echo "Usage: $0 {start|stop|restart|status}"; exit 1 ;;
esac

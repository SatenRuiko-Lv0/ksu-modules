#!/system/bin/sh
# DDNS-Go clean lifecycle controller (zero polling, kill -0 safe, KSU dynamic status)

unset ASH_STANDALONE
export PATH="/system/bin:/system/xbin:/data/adb/magisk:/data/adb/ksu/bin:/data/adb/ap/bin:$PATH"
export TZ=Asia/Shanghai

case "$0" in
    /*)  MODDIR="${0%/*}" ;;
    */*) MODDIR="$(cd "${0%/*}" 2>/dev/null && pwd)" ;;
    *)   MODDIR="$(pwd)" ;;
esac
[ -n "$MODDIR" ] || MODDIR="${0%/*}"
cd / 2>/dev/null || true

CONFIG_FILE="${DDNSGO_CONFIG:-/data/media/0/.ddns_go_config.yaml}"
PID_FILE="${MODDIR}/.ddnsgo.pid"
LOG_FILE="${MODDIR}/ddns-go.log"
LOCK_DIR="${MODDIR}/.lock"
LISTEN_ADDR="${DDNSGO_LISTEN:-:9876}"
CHECK_INTERVAL="${DDNSGO_INTERVAL:-300}"
LOG_MAX_BYTES=102400
LOG_KEEP_LINES=150

resolve_bin() {
    if [ -x "${MODDIR}/system/bin/ddns-go" ]; then
        printf '%s' "${MODDIR}/system/bin/ddns-go"
        return 0
    fi
    if [ -x "/system/bin/ddns-go" ]; then
        printf '%s' "/system/bin/ddns-go"
        return 0
    fi
    return 1
}

acquire_lock() {
    local tries=0 owner=""
    while [ "$tries" -lt 20 ]; do
        if [ -d "$LOCK_DIR" ] && [ -r "${LOCK_DIR}/pid" ]; then
            IFS=" 	" read -r owner < "${LOCK_DIR}/pid" 2>/dev/null || true
            owner="${owner%%[!0-9]*}"
            if [ -n "$owner" ] && ! kill -0 "$owner" 2>/dev/null; then
                rm -rf "$LOCK_DIR" 2>/dev/null || true
            fi
        fi
        if mkdir "$LOCK_DIR" 2>/dev/null; then
            printf '%s\n' "$$" > "${LOCK_DIR}/pid" 2>/dev/null || true
            trap 'rm -rf "$LOCK_DIR" 2>/dev/null || true' EXIT INT TERM
            return 0
        fi
        sleep 1
        tries=$((tries + 1))
    done
    return 1
}

get_running_pid() {
    local pid=""
    if [ -r "$PID_FILE" ]; then
        IFS=" 	" read -r pid < "$PID_FILE" 2>/dev/null || true
        pid="${pid%%[!0-9]*}"
        if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
            printf '%s' "$pid"
            return 0
        fi
    fi
    if command -v busybox >/dev/null 2>&1; then
        pid="$(busybox pidof ddns-go 2>/dev/null | awk '{print $1}')"
    elif command -v pidof >/dev/null 2>&1; then
        pid="$(pidof ddns-go 2>/dev/null | awk '{print $1}')"
    fi
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
        printf '%s' "$pid"
        return 0
    fi
    return 1
}

trim_log() {
    [ -f "$LOG_FILE" ] || return 0
    local sz tmp
    sz="$(wc -c < "$LOG_FILE" 2>/dev/null)"
    sz="${sz#"${sz%%[! 	]*}"}"
    sz="${sz%%[!0-9]*}"
    case "$sz" in
        ''|*[!0-9]*) return 0 ;;
    esac
    if [ "$sz" -gt "$LOG_MAX_BYTES" ]; then
        tmp="${MODDIR}/.log.trim.$$"
        if tail -n "$LOG_KEEP_LINES" "$LOG_FILE" > "$tmp" 2>/dev/null; then
            cat "$tmp" > "$LOG_FILE" 2>/dev/null || true
        fi
        rm -f "$tmp" 2>/dev/null || true
    fi
}

update_prop_desc() {
    local desc="$1"
    local prop="${MODDIR}/module.prop"
    [ -f "$prop" ] || return 0
    local cur=""
    cur="$(awk -F '=' '/^description=/{sub(/^description=/, ""); print; exit}' "$prop" 2>/dev/null)"
    [ "$cur" = "$desc" ] && return 0

    local tmp="${MODDIR}/.module.prop.tmp.$$"
    if awk -v d="$desc" '
        /^description=/ { print "description=" d; found=1; next }
        { print }
        END { if (!found) print "description=" d }
    ' "$prop" > "$tmp" 2>/dev/null; then
        cat "$tmp" > "$prop" 2>/dev/null || mv -f "$tmp" "$prop" 2>/dev/null || true
    fi
    rm -f "$tmp" 2>/dev/null || true
}

refresh_status() {
    if [ -f "${MODDIR}/disable" ]; then
        update_prop_desc "[已停用] DDNS-Go 已停止"
        return 0
    fi
    if get_running_pid >/dev/null 2>&1; then
        local wan_info wan_if wan_ip
        wan_info="$("/system/bin/sh" "${MODDIR}/get_wan_ipv6.sh" --with-iface 2>/dev/null || true)"
        if [ -n "$wan_info" ]; then
            set -- $wan_info
            wan_if="$1"
            wan_ip="$2"
            update_prop_desc "[运行中] ${LISTEN_ADDR} | ${wan_if} (${wan_ip})"
        else
            update_prop_desc "[运行中] ${LISTEN_ADDR} | 等待公网 IPv6"
        fi
    else
        update_prop_desc "[已停止] DDNS-Go 未运行"
    fi
}

stop_ddnsgo() {
    local p pids steps=0
    pids=""
    if command -v busybox >/dev/null 2>&1; then
        pids="$(busybox pidof ddns-go 2>/dev/null || true)"
    elif command -v pidof >/dev/null 2>&1; then
        pids="$(pidof ddns-go 2>/dev/null || true)"
    fi
    if [ -r "$PID_FILE" ]; then
        IFS=" 	" read -r p < "$PID_FILE" 2>/dev/null || true
        p="${p%%[!0-9]*}"
        [ -n "$p" ] && pids="${pids} ${p}"
    fi
    for p in $pids; do
        kill "$p" 2>/dev/null || true
    done
    while [ "$steps" -lt 6 ]; do
        get_running_pid >/dev/null 2>&1 || break
        sleep 1
        steps=$((steps + 1))
    done
    if get_running_pid >/dev/null 2>&1; then
        for p in $pids; do
            kill -9 "$p" 2>/dev/null || true
        done
    fi
    rm -f "$PID_FILE" 2>/dev/null || true
    refresh_status
}

start_ddnsgo() {
    if [ -f "${MODDIR}/disable" ]; then
        update_prop_desc "[已停用] DDNS-Go 已停止"
        return 0
    fi

    local pid bin
    if pid="$(get_running_pid)"; then
        printf '%s\n' "$pid" > "$PID_FILE" 2>/dev/null || true
        trim_log
        refresh_status
        return 0
    fi

    if ! bin="$(resolve_bin)"; then
        update_prop_desc "[异常] 缺少 ddns-go 二进制文件"
        return 1
    fi

    # Fresh header per start (keep log clean & bounded)
    trim_log
    printf '===== %s starting ddns-go =====\n' "$(date '+%Y-%m-%d %H:%M:%S' 2>/dev/null || date)" >> "$LOG_FILE" 2>/dev/null || true

    # Explicit -c config path + clean /system/bin PATH so cmd-based IPv6 script works reliably
    nohup "$bin" -c "$CONFIG_FILE" -l "$LISTEN_ADDR" -f "$CHECK_INTERVAL" >> "$LOG_FILE" 2>&1 < /dev/null &
    pid=$!
    printf '%s\n' "$pid" > "$PID_FILE" 2>/dev/null || true
    sleep 1

    if kill -0 "$pid" 2>/dev/null; then
        refresh_status
        return 0
    fi

    rm -f "$PID_FILE" 2>/dev/null || true
    update_prop_desc "[异常] DDNS-Go 启动失败，请查看日志"
    return 1
}

case "${1:-start}" in
    start)
        acquire_lock || exit 1
        start_ddnsgo
        ;;
    stop)
        acquire_lock || exit 1
        stop_ddnsgo
        ;;
    restart)
        acquire_lock || exit 1
        stop_ddnsgo
        start_ddnsgo
        ;;
    status)
        refresh_status
        if pid="$(get_running_pid)"; then
            printf 'ddns-go running (PID: %s)\n' "$pid"
            exit 0
        else
            printf 'ddns-go stopped\n'
            exit 1
        fi
        ;;
    *)
        printf 'Usage: %s {start|stop|restart|status}\n' "$0"
        exit 1
        ;;
esac

#!/system/bin/sh
# Native zero-APK event-driven Android Ethernet Tethering controller (POSIX sh / Android mksh)

# Avoid BusyBox standalone mode intercepting `/system/bin/ip monitor link`
unset ASH_STANDALONE
export PATH="/system/bin:/system/xbin:/data/adb/magisk:/data/adb/ksu/bin:/data/adb/ap/bin:$PATH"

IP_BIN="/system/bin/ip"
[ -x "$IP_BIN" ] || IP_BIN="$(command -v ip 2>/dev/null || echo ip)"
SH_BIN="/system/bin/sh"
[ -x "$SH_BIN" ] || SH_BIN="sh"

case "$0" in
    /*)  MODDIR="${0%/*}" ;;
    */*) MODDIR="$(cd "${0%/*}" 2>/dev/null && pwd)" ;;
    *)   MODDIR="$(pwd)" ;;
esac
[ -n "$MODDIR" ] || MODDIR="${0%/*}"

# Always switch to "/" so background daemons never inherit a deleted temp CWD from ksud
# (otherwise getcwd() returns NULL and Android ART libopenjdk crashes in app_process!)
cd / 2>/dev/null || true

DEX_PATH="${MODDIR}/eth_tether.dex"
LOCK_DIR="${MODDIR}/.lock"
PENDING_FILE="${MODDIR}/.pending"
MON_PID_FILE="${MODDIR}/.monitor.pid"
LOG_FILE="${MODDIR}/status.log"
LOG_MAX_BYTES=32768
LOG_KEEP_LINES=80

log_msg() {
    local ts line sz tmp
    ts="$(TZ=Asia/Shanghai date +"%Y-%m-%d %H:%M:%S" 2>/dev/null || date)"
    line="${ts} [EthTether]: $1"
    printf '%s\n' "$line" >> "$LOG_FILE" 2>/dev/null || true
    sz="$(wc -c < "$LOG_FILE" 2>/dev/null)"
    sz="${sz#"${sz%%[! 	]*}"}"
    sz="${sz%%[!0-9]*}"
    case "$sz" in
        ''|*[!0-9]*) ;;
        *)
            if [ "$sz" -gt "$LOG_MAX_BYTES" ]; then
                tmp="${MODDIR}/.log.trim.$$"
                if tail -n "$LOG_KEEP_LINES" "$LOG_FILE" > "$tmp" 2>/dev/null; then
                    cat "$tmp" > "$LOG_FILE" 2>/dev/null || true
                fi
                rm -f "$tmp" 2>/dev/null || true
            fi
            ;;
    esac
    [ -t 1 ] && printf '%s\n' "$line"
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

acquire_lock() {
    if [ -d "$LOCK_DIR" ] && [ -r "${LOCK_DIR}/pid" ]; then
        local owner=""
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
    return 1
}

has_any_eth_iface() {
    local d
    for d in /sys/class/net/eth[0-9]*; do
        [ -d "$d" ] && return 0
    done
    return 1
}

get_linked_eth_iface() {
    local d name st car
    for d in /sys/class/net/eth[0-9]*; do
        [ -d "$d" ] || continue
        name="${d##*/}"
        st=""; car=""
        [ -r "${d}/operstate" ] && { IFS= read -r st < "${d}/operstate" 2>/dev/null || true; }
        if [ "$st" = "up" ]; then
            printf '%s' "$name"
            return 0
        fi
        [ -r "${d}/carrier" ] && { IFS= read -r car < "${d}/carrier" 2>/dev/null || true; }
        if [ "$car" = "1" ]; then
            printf '%s' "$name"
            return 0
        fi
        if [ "$st" != "down" ]; then
            if "$IP_BIN" link show "$name" 2>/dev/null | grep -q "LOWER_UP"; then
                printf '%s' "$name"
                return 0
            fi
        fi
    done
    return 1
}

# Zero-Binder fast check: Android installs tethered eth* subnet route in table local_network (97)
get_tethered_eth_iface() {
    local out
    out="$("$IP_BIN" route show table local_network 2>/dev/null)"
    [ -n "$out" ] || out="$("$IP_BIN" route show table 97 2>/dev/null)"
    [ -n "$out" ] || return 1
    printf '%s\n' "$out" | awk '
        {
            for (i = 1; i < NF; i++) {
                if ($i == "dev" && $(i + 1) ~ /^eth[0-9]+$/) {
                    print $(i + 1)
                    found = 1
                    exit
                }
            }
        }
        END { exit (found ? 0 : 1) }
    '
}

get_iface_ipv4() {
    local dev="$1"
    [ -n "$dev" ] || return 0
    "$IP_BIN" -4 -o addr show dev "$dev" 2>/dev/null | awk '{sub(/\/.*/, "", $4); print $4; exit}'
}

run_ctl() {
    local action="$1"
    [ -f "$DEX_PATH" ] || {
        log_msg "ERROR: missing ${DEX_PATH}"
        return 127
    }
    ( cd / && CLASSPATH="$DEX_PATH" /system/bin/app_process /system/bin EthTetherCtl "$action" com.android.shell ) 2>&1
}

ensure_once() {
    if [ -f "${MODDIR}/disable" ]; then
        update_prop_desc "[已停用] 以太网共享已关闭"
        return 0
    fi

    local linked tethered ip4 out rc
    if ! linked="$(get_linked_eth_iface)"; then
        if has_any_eth_iface; then
            update_prop_desc "[待机] eth0 未插网线"
        else
            update_prop_desc "[待机] 等待网口连接"
        fi
        return 0
    fi

    if tethered="$(get_tethered_eth_iface)"; then
        ip4="$(get_iface_ipv4 "$tethered")"
        if [ -n "$ip4" ]; then
            update_prop_desc "[已共享] ${tethered} (${ip4})"
        else
            update_prop_desc "[已共享] ${tethered}"
        fi
        return 0
    fi

    local attempt=1 max_attempts=3
    while [ "$attempt" -le "$max_attempts" ]; do
        if [ "$attempt" -gt 1 ]; then
            sleep $((attempt))
            if [ -f "${MODDIR}/disable" ]; then
                update_prop_desc "[已停用] 以太网共享已关闭"
                return 0
            fi
            if ! linked="$(get_linked_eth_iface)"; then
                if has_any_eth_iface; then
                    update_prop_desc "[待机] eth0 未插网线"
                else
                    update_prop_desc "[待机] 等待网口连接"
                fi
                return 0
            fi
            if tethered="$(get_tethered_eth_iface)"; then
                ip4="$(get_iface_ipv4 "$tethered")"
                update_prop_desc "[已共享] ${tethered}${ip4:+ (${ip4})}"
                return 0
            fi
        fi

        log_msg "detected linked ${linked}, starting native Ethernet tethering (try ${attempt}/${max_attempts})..."
        out="$(run_ctl start)"
        rc=$?

        # Self-recover stale/stuck TetheringService request (DUPLICATE_REQUEST=18 or TETHER_IFACE_ERROR=6)
        case "$out" in
            *TETHER_START_RESULT=18*|*TETHER_START_RESULT=6*)
                log_msg "stale/error request ($(printf '%s' "$out" | tr '\n' ' ')), resetting and retrying..."
                run_ctl stop >/dev/null 2>&1 || true
                sleep 1
                out="$(run_ctl start)"
                rc=$?
                ;;
        esac

        if [ "$rc" -eq 0 ]; then
            local i=0
            while [ "$i" -lt 4 ]; do
                if tethered="$(get_tethered_eth_iface)"; then
                    ip4="$(get_iface_ipv4 "$tethered")"
                    log_msg "Ethernet tethering active on ${tethered} (${ip4:-no-ip4})"
                    update_prop_desc "[已共享] ${tethered}${ip4:+ (${ip4})}"
                    return 0
                fi
                sleep 1
                i=$((i + 1))
            done
            # Binder returned 0 but interface not yet tethered; retry cleanly on next attempt
            log_msg "WARN: start returned 0 but ${linked} not yet in local_network (try ${attempt}/${max_attempts})"
        else
            log_msg "WARN: start failed (rc=${rc}, try ${attempt}/${max_attempts}): $(printf '%s' "$out" | tr '\n' ' ')"
        fi

        attempt=$((attempt + 1))
    done

    update_prop_desc "[异常] ${linked} 开启失败 (rc=${rc:-?})"
    return 1
}

stop_tethering_now() {
    local out rc
    if get_tethered_eth_iface >/dev/null 2>&1; then
        log_msg "stopping native Ethernet tethering..."
        out="$(run_ctl stop)"
        rc=$?
        log_msg "stop finished (rc=${rc}): $(printf '%s' "$out" | tr '\n' ' ')"
    fi
    if [ -f "${MODDIR}/disable" ]; then
        update_prop_desc "[已停用] 以太网共享已关闭"
    else
        update_prop_desc "[已停止] 以太网共享已关闭"
    fi
}

stop_monitor() {
    local mpid="" cpid sub
    if [ -r "$MON_PID_FILE" ]; then
        IFS=" 	" read -r mpid < "$MON_PID_FILE" 2>/dev/null || true
        mpid="${mpid%%[!0-9]*}"
        if [ -n "$mpid" ] && [ "$mpid" != "$$" ]; then
            for cpid in $(/system/bin/ps -ef 2>/dev/null | awk -v p="$mpid" '$3==p{print $2}'); do
                kill "$cpid" 2>/dev/null || true
            done
            kill "$mpid" 2>/dev/null || true
        fi
        rm -f "$MON_PID_FILE" 2>/dev/null || true
    fi
    # Also clean any stray ip monitor link started from this module path
    for cpid in $(/system/bin/ps -ef 2>/dev/null | awk -v self="$$" '$2!=self && /eth_tether\.sh monitor/{print $2}'); do
        for sub in $(/system/bin/ps -ef 2>/dev/null | awk -v p="$cpid" '$3==p{print $2}'); do
            kill "$sub" 2>/dev/null || true
        done
        kill "$cpid" 2>/dev/null || true
    done
}

run_monitor() {
    stop_monitor
    printf '%s\n' "$$" > "$MON_PID_FILE" 2>/dev/null || true
    trap 'rm -f "$MON_PID_FILE" 2>/dev/null || true; exit 0' INT TERM

    while true; do
        [ -f "${MODDIR}/remove" ] && break
        "$IP_BIN" monitor link addr 2>/dev/null | while IFS= read -r line; do
            case "$line" in
                *" eth"[0-9]*":"*|*" eth"[0-9]*"@"*|*" eth"[0-9]*" "*"inet "*)
                    ( cd / && sleep 1 && "$SH_BIN" "${MODDIR}/eth_tether.sh" ensure ) >/dev/null 2>&1 < /dev/null &
                    ;;
            esac
        done
        [ -f "${MODDIR}/remove" ] && break
        sleep 5
    done
    rm -f "$MON_PID_FILE" 2>/dev/null || true
}

case "${1:-ensure}" in
    ensure)
        if ! acquire_lock; then
            : > "$PENDING_FILE" 2>/dev/null || true
            exit 0
        fi
        loops=0
        while [ "$loops" -lt 3 ]; do
            rm -f "$PENDING_FILE" 2>/dev/null || true
            ensure_once
            [ -f "$PENDING_FILE" ] || break
            sleep 1
            loops=$((loops + 1))
        done
        ;;
    stop)
        if ! acquire_lock; then
            sleep 1
            acquire_lock || exit 1
        fi
        stop_tethering_now
        ;;
    monitor)
        run_monitor
        ;;
    stop-monitor)
        stop_monitor
        ;;
    *)
        printf 'Usage: %s {ensure|stop|monitor|stop-monitor}\n' "$0"
        exit 1
        ;;
esac

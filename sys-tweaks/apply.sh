#!/system/bin/sh
# System Tweaks core engine (early | boot | install | action)

case "$0" in
    /*)  MODDIR="${0%/*}" ;;
    */*) MODDIR="$(cd "${0%/*}" 2>/dev/null && pwd)" ;;
    *)   MODDIR="$(pwd)" ;;
esac
[ -n "$MODDIR" ] || MODDIR="${0%/*}"

MODE="${1:-boot}"
STATUS_LOG="${MODDIR}/status.log"

ENABLE_NET_OPT=1
ENABLE_HORAE_STOP=1
TCP_MAX_BUF=16777216
TCP_NOTSENT_LOWAT=16384
SHELL_TEMP_MC=28000
[ -f "${MODDIR}/config.conf" ] && . "${MODDIR}/config.conf"

P_QDISC="/proc/sys/net/core/default_qdisc"
P_CC="/proc/sys/net/ipv4/tcp_congestion_control"
P_AVAIL="/proc/sys/net/ipv4/tcp_available_congestion_control"
P_TFO="/proc/sys/net/ipv4/tcp_fastopen"
P_BH="/proc/sys/net/ipv4/tcp_fastopen_blackhole_timeout_sec"
P_SSAI="/proc/sys/net/ipv4/tcp_slow_start_after_idle"
P_LOWAT="/proc/sys/net/ipv4/tcp_notsent_lowat"
P_RMEM_MAX="/proc/sys/net/core/rmem_max"
P_WMEM_MAX="/proc/sys/net/core/wmem_max"
P_TCP_RMEM="/proc/sys/net/ipv4/tcp_rmem"
P_TCP_WMEM="/proc/sys/net/ipv4/tcp_wmem"

read_val() { [ -r "$1" ] && cat "$1" 2>/dev/null || true; }

raise_single_max() {
    local path="$1" target="$2" cur
    [ -w "$path" ] || return 0
    cur="$(read_val "$path")"
    case "$cur" in ''|*[!0-9]*) return 0 ;; esac
    [ "$cur" -lt "$target" ] && printf '%s\n' "$target" > "$path" 2>/dev/null || true
}

raise_triplet_max() {
    local path="$1" target="$2" cur a b c
    [ -w "$path" ] || return 0
    cur="$(read_val "$path")"
    [ -n "$cur" ] || return 0
    set -- $cur
    a="$1"; b="$2"; c="$3"
    case "$a$b$c" in ''|*[!0-9]*) return 0 ;; esac
    [ -n "$a" ] && [ -n "$b" ] && [ -n "$c" ] || return 0
    [ "$c" -lt "$target" ] && printf '%s %s %s\n' "$a" "$b" "$target" > "$path" 2>/dev/null || true
}

format_mb() {
    local v="$1"
    case "$v" in ''|*[!0-9]*) printf '?'; return 0 ;; esac
    printf '%dM' $(( (v + 524288) / 1048576 ))
}

# --- 1. Cross-device kernel network tuning ---
if [ "$ENABLE_NET_OPT" = "1" ]; then
    if [ -w "$P_QDISC" ]; then
        [ "$(read_val "$P_QDISC")" != "fq" ] && printf 'fq\n' > "$P_QDISC" 2>/dev/null || true
        if [ "$(read_val "$P_QDISC")" != "fq" ] && [ "$(read_val "$P_QDISC")" != "fq_codel" ]; then
            printf 'fq_codel\n' > "$P_QDISC" 2>/dev/null || true
        fi
    fi

    AVAIL_CC="$(read_val "$P_AVAIL")"
    case " ${AVAIL_CC} " in
        *" bbr "*)
            [ "$(read_val "$P_CC")" != "bbr" ] && [ -w "$P_CC" ] && printf 'bbr\n' > "$P_CC" 2>/dev/null || true
            ;;
    esac

    [ -w "$P_TFO" ] && printf '3\n' > "$P_TFO" 2>/dev/null || true
    [ -w "$P_BH" ] && printf '0\n' > "$P_BH" 2>/dev/null || true
    [ -w "$P_SSAI" ] && printf '0\n' > "$P_SSAI" 2>/dev/null || true
    [ -w "$P_LOWAT" ] && [ -n "$TCP_NOTSENT_LOWAT" ] && printf '%s\n' "$TCP_NOTSENT_LOWAT" > "$P_LOWAT" 2>/dev/null || true
    raise_single_max "$P_RMEM_MAX" "$TCP_MAX_BUF"
    raise_single_max "$P_WMEM_MAX" "$TCP_MAX_BUF"
    raise_triplet_max "$P_TCP_RMEM" "$TCP_MAX_BUF"
    raise_triplet_max "$P_TCP_WMEM" "$TCP_MAX_BUF"
fi

[ "$MODE" = "early" ] && exit 0

# --- 2. ColorOS / OPlus horae thermal daemon (auto-skipped on non-OPlus ROMs) ---
if [ -n "$(getprop persist.sys.oiface.enable 2>/dev/null)" ]; then
    if [ "$ENABLE_HORAE_STOP" = "1" ]; then
        setprop persist.sys.horae.enable 0
        stop horae 2>/dev/null || true
        if [ -w /proc/shell-temp ]; then
            z=0
            while [ "$z" -le 9 ]; do
                echo "$z ${SHELL_TEMP_MC}" > /proc/shell-temp 2>/dev/null || true
                z=$((z + 1))
            done
        fi
    else
        setprop persist.sys.horae.enable 1
        start horae 2>/dev/null || true
    fi
fi

# --- 3. Update module.prop with real read-back state ---
CC_NOW="$(read_val "$P_CC")"
QDISC_NOW="$(read_val "$P_QDISC")"
TFO_NOW="$(read_val "$P_TFO")"
LOWAT_NOW="$(read_val "$P_LOWAT")"
TCP_RMEM_NOW="$(read_val "$P_TCP_RMEM")"
set -- $TCP_RMEM_NOW
WIN_MB="$(format_mb "${3:-}")"

NET_STR="${CC_NOW:-?}/${QDISC_NOW:-?}/TFO=${TFO_NOW:-?}/${WIN_MB}"
[ "$CC_NOW" = "bbr" ] && NET_STR="BBR/${QDISC_NOW:-?}/TFO=${TFO_NOW:-?}/${WIN_MB}"

GMS_STR="GMS原厂"
if [ -d "${MODDIR}/system/my_product" ] || [ -d "${MODDIR}/system/product" ] || [ -d "${MODDIR}/system/vendor" ] || [ -d "${MODDIR}/system/etc" ] || [ -d "${MODDIR}/bind" ]; then
    GMS_STR="CN-GMS已解"
fi

TH_STR=""
HORAE_SVC="$(getprop init.svc.horae 2>/dev/null)"
if [ "$HORAE_SVC" = "stopped" ]; then
    TH_STR=" | 温控放宽(68℃兜底)"
elif [ -f "${MODDIR}/system/vendor/etc/display/thermallevel_to_fps.xml" ]; then
    TH_STR=" | 防降刷"
fi

DESC="[已生效] ${NET_STR} | ${GMS_STR}${TH_STR}"
PROP="${MODDIR}/module.prop"
if [ -f "$PROP" ]; then
    TMP="${MODDIR}/.module.prop.tmp.$$"
    if awk -v d="$DESC" '
        /^description=/ { print "description=" d; found=1; next }
        { print }
        END { if (!found) print "description=" d }
    ' "$PROP" > "$TMP" 2>/dev/null; then
        cat "$TMP" > "$PROP" 2>/dev/null || mv -f "$TMP" "$PROP" 2>/dev/null || true
    fi
    rm -f "$TMP" 2>/dev/null || true
fi

TS="$(TZ=Asia/Shanghai date +"%Y-%m-%d %H:%M:%S" 2>/dev/null || date)"
{
    printf 'time=%s mode=%s kernel=%s\n' "$TS" "$MODE" "$(uname -r 2>/dev/null)"
    printf 'net=%s lowat=%s bh=%s ssai=%s\n' "$NET_STR" "${LOWAT_NOW:-?}" "$(read_val "$P_BH")" "$(read_val "$P_SSAI")"
    printf 'gms=%s horae=%s shell_temp=%s\n' "$GMS_STR" "${HORAE_SVC:-N/A}" "$(read_val /proc/shell-temp)"
} > "$STATUS_LOG" 2>/dev/null || true

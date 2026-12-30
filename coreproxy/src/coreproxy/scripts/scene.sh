#!/system/bin/sh
# CoreProxy two-section YAML scene automation engine (POSIX sh / Android mksh / BusyBox ash)

export PATH="/data/adb/magisk:/data/adb/ksu/bin:/data/adb/ap/bin:$PATH:/data/data/com.termux/files/usr/bin"

scripts=$(realpath "$0" 2>/dev/null || echo "$0")
scripts_dir=$(dirname "${scripts}")

module_dir="/data/adb/modules/coreproxy"
[ -d "/data/adb/lite_modules/coreproxy" ] && magisk -v 2>/dev/null | grep -q "lite" && module_dir="/data/adb/lite_modules/coreproxy"

[ -f "${scripts_dir}/coreproxy.conf" ] && . "${scripts_dir}/coreproxy.conf"
base_dir="${base_dir:-/data/adb/coreproxy}"
run_path="${run_path:-${base_dir}/run}"
core_name="${core_name:-mihomo}"
pid_file="${pid_file:-${run_path}/${core_name}.pid}"
scene_debounce_sec="${scene_debounce_sec:-1}"
wifi_interface="${wifi_interface:-auto}"

[ -f "${scripts_dir}/status.sh" ] && . "${scripts_dir}/status.sh"

SCENE_YAML="${SCENE_YAML:-${scripts_dir}/scene.yaml}"
RUN_DIR="${run_path}"
LOCK_DIR="${RUN_DIR}/.scene.lock"
PENDING_FILE="${RUN_DIR}/.scene.pending"
FP_FILE="${RUN_DIR}/.scene_fingerprint"
PAUSED_FILE="${RUN_DIR}/.scene_paused"
AUTO_RESUME_FILE="${RUN_DIR}/.auto_resuming"
WIFI_IF="${wifi_interface}"
TAB="$(printf '\t')"
SCENE_LOG_TO_FILE="${SCENE_LOG_TO_FILE:-1}"
RUN_LOG_MAX_BYTES=102400
RUN_LOG_KEEP_LINES=200

trim_run_log() {
    local logf="${RUN_DIR}/run.log"
    [ -f "$logf" ] || return 0
    local sz=""
    sz="$(wc -c < "$logf" 2>/dev/null)"
    sz="${sz#"${sz%%[! 	]*}"}"
    sz="${sz%%[!0-9]*}"
    case "$sz" in
        ''|*[!0-9]*) return 0 ;;
    esac
    if [ "$sz" -gt "${RUN_LOG_MAX_BYTES}" ]; then
        local tmp="${RUN_DIR}/.run.log.trim.$$"
        if tail -n "${RUN_LOG_KEEP_LINES}" "$logf" > "$tmp" 2>/dev/null; then
            cat "$tmp" > "$logf" 2>/dev/null || true
        fi
        rm -f "$tmp" 2>/dev/null || true
    fi
}

log_scene() {
    local ts line
    ts="$(TZ=Asia/Shanghai date +"%Y-%m-%d %H:%M:%S" 2>/dev/null || date)"
    line="${ts} [Scene]: $1"
    if [ "${SCENE_LOG_TO_FILE:-1}" = "1" ]; then
        mkdir -p "${RUN_DIR}" 2>/dev/null || true
        printf '%s\n' "$line" >> "${RUN_DIR}/run.log" 2>/dev/null || true
        trim_run_log
        if [ -t 1 ]; then
            printf '%s\n' "$line"
        fi
    else
        printf '%s\n' "$line"
    fi
}

run_core_service() {
    if [ "${INOTIFY_MODE:-0}" -eq 1 ]; then
        mkdir -p "${RUN_DIR}" 2>/dev/null || true
        "${scripts_dir}/coreproxy.service" "$@" >> "${RUN_DIR}/run.log" 2>&1
    else
        "${scripts_dir}/coreproxy.service" "$@"
    fi
}

trim() {
    printf '%s' "$1" | sed 's/^[[:space:]]*//;s/[[:space:]]*$//'
}

strip_quotes() {
    local v="$1"
    case "$v" in
        \"*\") v="${v#\"}"; v="${v%\"}" ;;
        \'*\') v="${v#\'}"; v="${v%\'}" ;;
    esac
    printf '%s' "$v"
}

to_lower() {
    printf '%s' "$1" | tr 'A-Z' 'a-z'
}

json_escape() {
    printf '%s' "$1" | awk '
        BEGIN { ORS = "" }
        {
            if (NR > 1) print "\\n"
            gsub(/\\/, "\\\\")
            gsub(/"/, "\\\"")
            gsub(/\t/, "\\t")
            gsub(/\r/, "\\r")
            print
        }
    '
}

url_encode() {
    # Byte-exact UTF-8 percent encoding using od -An -tx1 (works in BusyBox/Toybox/GNU)
    printf '%s' "$1" | od -An -tx1 -v 2>/dev/null | tr -d ' \r\n' | awk '
        BEGIN {
            hex = "0123456789abcdef"
            for (i = 0; i < 256; i++) {
                h = substr(hex, int(i / 16) + 1, 1) substr(hex, (i % 16) + 1, 1)
                c = sprintf("%c", i)
                val[h] = c
            }
        }
        {
            s = tolower($0)
            n = length(s)
            out = ""
            for (i = 1; i <= n; i += 2) {
                pair = substr(s, i, 2)
                c = val[pair]
                if (c ~ /^[A-Za-z0-9._~-]$/) {
                    out = out c
                } else {
                    out = out "%" toupper(pair)
                }
            }
            printf "%s", out
        }
    '
}

# Safe glob matcher using POSIX awk (escapes regex metacharacters except * and ?)
glob_match() {
    G_STR="$1" G_PAT="$2" G_CI="${3:-0}" awk '
        BEGIN {
            s = ENVIRON["G_STR"]
            p = ENVIRON["G_PAT"]
            if (ENVIRON["G_CI"] == "1") {
                s = tolower(s)
                p = tolower(p)
            }
            re = "^"
            n = length(p)
            for (i = 1; i <= n; i++) {
                c = substr(p, i, 1)
                if (c == "*") {
                    re = re ".*"
                } else if (c == "?") {
                    re = re "."
                } else if (index(".+^$()[]{}|\\", c) > 0) {
                    re = re "\\" c
                } else {
                    re = re c
                }
            }
            re = re "$"
            exit (s ~ re ? 0 : 1)
        }
    '
}

is_core_running() {
    local pfile="${pid_file}"
    local pid=""
    if [ -r "$pfile" ]; then
        IFS=" 	" read -r pid < "$pfile" 2>/dev/null || true
        pid="${pid%%[!0-9]*}"
        if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
            return 0
        fi
    fi
    if command -v busybox >/dev/null 2>&1; then
        busybox pidof "${core_name}" >/dev/null 2>&1 && return 0
    elif command -v pidof >/dev/null 2>&1; then
        pidof "${core_name}" >/dev/null 2>&1 && return 0
    fi
    return 1
}

supports_clash_api() {
    case "${core_name}" in
        mihomo|sing-box) return 0 ;;
        *) return 1 ;;
    esac
}

api_url() {
    printf 'http://%s:%s%s' "${clash_api_host:-127.0.0.1}" "${clash_api_port:-9090}" "$1"
}

api_http_nc() {
    local method="$1"
    local path="$2"
    local data="$3"
    local host="${clash_api_host:-127.0.0.1}"
    local port="${clash_api_port:-9090}"
    local clen=0 resp="" status_line=""

    if [ -n "$data" ]; then
        clen="$(printf '%s' "$data" | wc -c | tr -d ' \r\n')"
    fi

    if command -v busybox >/dev/null 2>&1; then
        resp="$({
            printf '%s %s HTTP/1.1\r\n' "$method" "$path"
            printf 'Host: %s:%s\r\n' "$host" "$port"
            [ -n "${clash_api_secret}" ] && printf 'Authorization: Bearer %s\r\n' "${clash_api_secret}"
            if [ -n "$data" ]; then
                printf 'Content-Type: application/json\r\n'
                printf 'Content-Length: %s\r\n' "$clen"
            else
                printf 'Content-Length: 0\r\n'
            fi
            printf 'Connection: close\r\n\r\n'
            [ -n "$data" ] && printf '%s' "$data"
        } | busybox nc -w 3 "$host" "$port" 2>/dev/null)"
    elif command -v nc >/dev/null 2>&1; then
        resp="$({
            printf '%s %s HTTP/1.1\r\n' "$method" "$path"
            printf 'Host: %s:%s\r\n' "$host" "$port"
            [ -n "${clash_api_secret}" ] && printf 'Authorization: Bearer %s\r\n' "${clash_api_secret}"
            if [ -n "$data" ]; then
                printf 'Content-Type: application/json\r\n'
                printf 'Content-Length: %s\r\n' "$clen"
            else
                printf 'Content-Length: 0\r\n'
            fi
            printf 'Connection: close\r\n\r\n'
            [ -n "$data" ] && printf '%s' "$data"
        } | nc -w 3 "$host" "$port" 2>/dev/null)"
    else
        return 127
    fi

    status_line="$(printf '%s\n' "$resp" | head -n 1 | tr -d '\r')"
    case "$status_line" in
        HTTP/1.*\ 2[0-9][0-9]*) return 0 ;;
        *) return 1 ;;
    esac
}

api_curl() {
    local method="$1"
    local path="$2"
    local data="$3"
    local url
    url="$(api_url "$path")"

    if ! command -v curl >/dev/null 2>&1; then
        api_http_nc "$method" "$path" "$data"
        return $?
    fi

    if [ -n "${clash_api_secret}" ]; then
        if [ -n "$data" ]; then
            curl -fsS --connect-timeout 2 --max-time 3 -X "$method" "$url" \
                -H "Authorization: Bearer ${clash_api_secret}" \
                -H "Content-Type: application/json" \
                -d "$data" >/dev/null 2>&1
        else
            curl -fsS --connect-timeout 2 --max-time 3 -X "$method" "$url" \
                -H "Authorization: Bearer ${clash_api_secret}" >/dev/null 2>&1
        fi
    else
        if [ -n "$data" ]; then
            curl -fsS --connect-timeout 2 --max-time 3 -X "$method" "$url" \
                -H "Content-Type: application/json" \
                -d "$data" >/dev/null 2>&1
        else
            curl -fsS --connect-timeout 2 --max-time 3 -X "$method" "$url" >/dev/null 2>&1
        fi
    fi
}

wait_api_ready() {
    local i=0
    while [ "$i" -lt 8 ]; do
        if api_curl GET "/version" ""; then
            return 0
        fi
        sleep 1
        i=$((i + 1))
    done
    return 1
}

# ==================== Cross-Device Network Collector ====================
# NOTE: Never reads Wi-Fi 802.11d country code (OpenWrt regulatory setting safe).
#       Never mistakes Hotspot AP or "Wi-Fi switch ON without connection" for connected Wi-Fi.

probe_wifi_status_cmd() {
    # Sets ENV_WIFI and ENV_SSID.
    # Returns: 0 = definitively determined via `cmd wifi status`, 1 = unavailable/unknown
    command -v cmd >/dev/null 2>&1 || return 1

    local out s
    out="$(cmd wifi status 2>/dev/null || true)"
    [ -n "$out" ] || return 1

    case "$out" in
        *"Wifi is connected to \""*)
            s="$(printf '%s\n' "$out" | sed -n 's/.*Wifi is connected to "\([^"]*\)".*/\1/p' | head -n 1)"
            if [ -n "$s" ] && [ "$s" != "<unknown ssid>" ]; then
                ENV_WIFI="true"
                ENV_SSID="$s"
                return 0
            fi
            ENV_WIFI="true"
            ENV_SSID=""
            return 0
            ;;
        *"Wifi is connected"*)
            s="$(printf '%s\n' "$out" | sed -n 's/.*SSID: "\([^"]*\)".*/\1/p' | head -n 1)"
            ENV_WIFI="true"
            [ -n "$s" ] && [ "$s" != "<unknown ssid>" ] && ENV_SSID="$s" || ENV_SSID=""
            return 0
            ;;
        *"Wifi is not connected"*|*"Wifi is disabled"*)
            ENV_WIFI="false"
            ENV_SSID=""
            return 0
            ;;
    esac
    return 1
}

find_wifi_ifaces_auto() {
    local d name
    if [ "${WIFI_IF}" != "auto" ] && [ -n "${WIFI_IF}" ]; then
        printf '%s\n' "${WIFI_IF}"
        return 0
    fi
    for d in /sys/class/net/*; do
        [ -d "$d" ] || continue
        if [ -d "${d}/phy80211" ] || [ -d "${d}/wireless" ]; then
            name="$(basename "$d")"
            case "$name" in
                ap*|swlan*|p2p*|softap*) continue ;;
            esac
            printf '%s\n' "$name"
        fi
    done
}

probe_wifi_fallback() {
    local iface st s info
    for iface in $(find_wifi_ifaces_auto); do
        if command -v iw >/dev/null 2>&1; then
            info="$(iw dev "$iface" info 2>/dev/null || true)"
            case "$info" in
                *"type AP"*|*"type P2P"*) continue ;;
            esac
        fi
        st=""
        [ -r "/sys/class/net/${iface}/operstate" ] && st="$(cat "/sys/class/net/${iface}/operstate" 2>/dev/null)"
        if [ "$st" = "up" ] || ip link show "$iface" 2>/dev/null | grep -q "LOWER_UP"; then
            ENV_WIFI="true"
            if command -v iw >/dev/null 2>&1; then
                s="$(iw dev "$iface" link 2>/dev/null | sed -n 's/^[[:space:]]*SSID:[[:space:]]*//p' | head -n 1)"
                [ -n "$s" ] && [ "$s" != "<unknown ssid>" ] && ENV_SSID="$s"
            fi
            if [ -z "$ENV_SSID" ] && command -v dumpsys >/dev/null 2>&1; then
                s="$(dumpsys wifi 2>/dev/null | grep 'mWifiInfo' | head -n 1 | cut -d '"' -f 2)"
                [ -n "$s" ] && [ "$s" != "<unknown ssid>" ] && ENV_SSID="$s"
            fi
            return 0
        fi
    done
    ENV_WIFI="false"
    ENV_SSID=""
    return 1
}

probe_mobile_up() {
    # Pure airplane mode has no active cellular data
    [ "$ENV_AIRPLANE" = "true" ] && return 1

    # Respect Android mobile_data toggle when explicitly disabled
    if command -v settings >/dev/null 2>&1; then
        local md
        md="$(settings get global mobile_data 2>/dev/null | tr -d ' \r\n')"
        [ "$md" = "0" ] && return 1
    fi

    # Primary: require a default route on a cellular interface (avoids VoLTE/IMS-only IPv6 false positive)
    local routes
    routes="$(ip route show table all 2>/dev/null; ip -6 route show table all 2>/dev/null)"
    if [ -n "$routes" ]; then
        if printf '%s\n' "$routes" | awk '
            /^default / {
                for (i = 1; i < NF; i++) {
                    if ($i == "dev") {
                        d = $(i + 1)
                        if (d ~ /^(rmnet|ccmni|sipa_eth|v4-rmnet|v4-ccmni|v4-sipa|wwan|hinet|clat)/) {
                            found = 1
                            exit
                        }
                    }
                }
            }
            END { exit (found ? 0 : 1) }
        '; then
            return 0
        fi
        return 1
    fi

    # Fallback: interface global IP check when route table query yields nothing
    ip addr show 2>/dev/null | awk '
        /^[0-9]+: (rmnet|ccmni|sipa_eth|v4-rmnet|v4-ccmni|v4-sipa|wwan|hinet|clat)/ { iface=1; next }
        /^[0-9]+: / { iface=0; next }
        iface && /inet / { found=1; exit }
        iface && /inet6 / && !/fe80:/ && !/::1/ { found=1; exit }
        END { exit(found ? 0 : 1) }
    '
}

has_wifi_sta_candidate() {
    local d name st local_out="" local_devs="" loaded_local=0 saw_wifi_sysfs=0

    if [ "${WIFI_IF}" != "auto" ] && [ -n "${WIFI_IF}" ]; then
        if [ -r "/sys/class/net/${WIFI_IF}/operstate" ]; then
            st=""
            read -r st < "/sys/class/net/${WIFI_IF}/operstate" 2>/dev/null || true
            [ "$st" = "up" ] && return 0
            [ "$st" = "down" ] && return 1
        fi
        ip link show "${WIFI_IF}" 2>/dev/null | grep -q "LOWER_UP" && return 0
        return 1
    fi

    for d in /sys/class/net/*; do
        [ -d "$d" ] || continue
        if [ -d "${d}/phy80211" ] || [ -d "${d}/wireless" ]; then
            saw_wifi_sysfs=1
            name="${d##*/}"
            case "$name" in
                ap*|swlan*|p2p*|softap*|wifi-aware*) continue ;;
            esac
            st=""
            if [ -r "${d}/operstate" ]; then
                read -r st < "${d}/operstate" 2>/dev/null || true
            fi
            if [ "$st" != "up" ]; then
                [ "$st" = "down" ] && continue
                ip link show "$name" 2>/dev/null | grep -q "LOWER_UP" || continue
            fi

            # Filter out Hotspot AP interfaces (living in Android table local_network / 97 with no default route)
            if [ "$loaded_local" -eq 0 ]; then
                local_out="$(ip route show table local_network 2>/dev/null)"
                [ -n "$local_out" ] || local_out="$(ip route show table 97 2>/dev/null)"
                if [ -n "$local_out" ]; then
                    local_devs="$(printf '%s\n' "$local_out" | awk '{for(i=1;i<NF;i++) if($i=="dev") printf "%s ", $(i+1)}')"
                fi
                loaded_local=1
            fi
            case " ${local_devs} " in
                *" ${name} "*)
                    if ! ip route show table all 2>/dev/null | awk -v dev="$name" '
                        $1=="default" {
                            for (i = 1; i < NF; i++) {
                                if ($i == "dev" && $(i + 1) == dev) { f = 1; exit }
                            }
                        }
                        END { exit (f ? 0 : 1) }
                    '; then
                        continue
                    fi
                    ;;
            esac
            return 0
        fi
    done

    # Conservative fallback if sysfs exposes no Wi-Fi metadata at all
    [ "$saw_wifi_sysfs" -eq 0 ] && return 0
    return 1
}

probe_mobile_default_rule() {
    # Fast zero-Binder check: Android ConnectivityService installs pref 31000 pointing to the
    # active default network table only when mobile data is ON and airplane mode is OFF
    # (VoLTE/IMS interfaces like rmnet_data0 only use pref 11000/16000, never 31000).
    local rules
    rules="$({ ip rule show 2>/dev/null; ip -6 rule show 2>/dev/null; })"
    [ -n "$rules" ] || return 1

    printf '%s\n' "$rules" | awk '
        BEGIN {
            while ((getline line < "/data/misc/net/rt_tables") > 0) {
                if (split(line, a) >= 2 && a[1] ~ /^[0-9]+$/) {
                    tbl[a[1]] = a[2]
                }
            }
            close("/data/misc/net/rt_tables")
        }
        /^31000:/ {
            for (i = 1; i < NF; i++) {
                if ($i == "lookup") {
                    t = $(i + 1)
                    if (t in tbl) t = tbl[t]
                    if (t ~ /^(rmnet|ccmni|sipa_eth|v4-rmnet|v4-ccmni|v4-sipa|wwan|hinet|clat)/) {
                        found = 1
                        exit
                    }
                }
            }
        }
        END { exit (found ? 0 : 1) }
    '
}

prop_has_divergent_slots() {
    local rest="$1" first="" part=""
    case "$rest" in
        *,*) ;;
        *) return 1 ;;
    esac
    while :; do
        case "$rest" in
            *,*)
                part="${rest%%,*}"
                rest="${rest#*,}"
                ;;
            *)
                part="$rest"
                rest=""
                ;;
        esac
        part="${part#"${part%%[! 	]*}"}"
        part="${part%"${part##*[! 	]}"}"
        if [ -n "$part" ]; then
            if [ -z "$first" ]; then
                first="$part"
            elif [ "$part" != "$first" ]; then
                return 0
            fi
        fi
        [ -n "$rest" ] || break
    done
    return 1
}

parse_slot_value() {
    local rest="$1" target_idx="$2" allow_fb="${3:-1}"
    local idx=0 part="" first_nonempty="" chosen=""
    PARSED_VAL=""
    [ -n "$rest" ] || return 0
    while :; do
        case "$rest" in
            *,*)
                part="${rest%%,*}"
                rest="${rest#*,}"
                ;;
            *)
                part="$rest"
                rest=""
                ;;
        esac
        part="${part#"${part%%[! 	]*}"}"
        part="${part%"${part##*[! 	]}"}"
        if [ -n "$part" ] && [ -z "$first_nonempty" ]; then
            first_nonempty="$part"
        fi
        if [ -n "$target_idx" ] && [ "$idx" -eq "$target_idx" ]; then
            chosen="$part"
        fi
        idx=$((idx + 1))
        [ -n "$rest" ] || break
    done
    if [ -n "$chosen" ]; then
        PARSED_VAL="$chosen"
    elif [ "$allow_fb" -eq 1 ]; then
        PARSED_VAL="$first_nonempty"
    fi
    case "$PARSED_VAL" in
        *[A-Z]*) PARSED_VAL="$(printf '%s' "$PARSED_VAL" | tr 'A-Z' 'a-z')" ;;
    esac
}

parse_data_slot_from_isub() {
    local fallback_sub="$1"
    awk -v fallback_sub="$fallback_sub" '
        BEGIN { dsub = fallback_sub; dslot = "" }
        /defaultDataPhoneId[[:space:]]*[:=][[:space:]]*[0-9]+/ {
            s = $0; sub(/.*defaultDataPhoneId[[:space:]]*[:=][[:space:]]*/, "", s); sub(/[^0-9].*/, "", s)
            if (s != "") dslot = s
        }
        /[Dd]efault[[:space:]]*[Dd]ata[[:space:]]*[Ss]ub[Ii]d[[:space:]]*[:=][[:space:]]*[0-9]+/ {
            s = $0; sub(/.*[Dd]efault[[:space:]]*[Dd]ata[[:space:]]*[Ss]ub[Ii]d[[:space:]]*[:=][[:space:]]*/, "", s); sub(/[^0-9].*/, "", s)
            if (s != "" && s != "0") dsub = s
        }
        /Logical SIM slot [0-9]+:[[:space:]]*subId=[0-9]+/ {
            sl = $0; sub(/.*Logical SIM slot /, "", sl); sub(/[^0-9].*/, "", sl)
            sb = $0; sub(/.*subId=/, "", sb); sub(/[^0-9].*/, "", sb)
            if (sl != "" && sb != "") slot_of[sb] = sl
        }
        /(^|[^A-Za-z0-9_])id=[0-9]+/ && /simSlotIndex=[0-9]+/ {
            sb = $0; sub(/.*[^A-Za-z0-9_]id=/, "", sb); sub(/[^0-9].*/, "", sb)
            sl = $0; sub(/.*simSlotIndex=/, "", sl); sub(/[^0-9].*/, "", sl)
            if (sl != "" && sb != "" && !(sb in slot_of)) slot_of[sb] = sl
        }
        END {
            if (dsub != "" && (dsub in slot_of)) { print slot_of[dsub]; exit 0 }
            if (dslot != "") { print dslot; exit 0 }
            exit 1
        }
    '
}

resolve_data_slot_idx() {
    command -v dumpsys >/dev/null 2>&1 || return 1
    local fsub="" slot=""
    if command -v settings >/dev/null 2>&1; then
        fsub="$(settings get global multi_sim_data_call 2>/dev/null | tr -d ' \r\n')"
        case "$fsub" in ''|*[!0-9]*) fsub="" ;; esac
    fi
    slot="$(dumpsys isub 2>/dev/null | parse_data_slot_from_isub "$fsub")"
    case "$slot" in
        ''|*[!0-9]*) return 1 ;;
        *) printf '%s' "$slot"; return 0 ;;
    esac
}

collect_env() {
    ENV_WIFI="false"
    ENV_MOBILE="false"
    ENV_AIRPLANE="false"
    ENV_ROAMING="false"
    ENV_SSID=""
    ENV_COUNTRY=""
    ENV_SIM=""
    ENV_NET="offline"

    # 1. Shared-memory system properties (<1ms, zero Binder IPC for single-SIM or identical dual-SIM)
    if command -v getprop >/dev/null 2>&1; then
        local raw_country raw_sim raw_roam data_slot=""
        raw_country="$(getprop gsm.operator.iso-country 2>/dev/null)"
        raw_sim="$(getprop gsm.sim.operator.iso-country 2>/dev/null)"
        raw_roam="$(getprop gsm.operator.isroaming 2>/dev/null)"

        # Only query default data SIM slot when dual-SIM slots actually disagree (e.g. CN SIM + foreign eSIM)
        if prop_has_divergent_slots "$raw_country" || prop_has_divergent_slots "$raw_sim" || prop_has_divergent_slots "$raw_roam"; then
            data_slot="$(resolve_data_slot_idx 2>/dev/null || true)"
        fi

        parse_slot_value "$raw_country" "$data_slot" 1
        ENV_COUNTRY="$PARSED_VAL"
        parse_slot_value "$raw_sim" "$data_slot" 1
        ENV_SIM="$PARSED_VAL"
        if [ -n "$data_slot" ]; then
            parse_slot_value "$raw_roam" "$data_slot" 0
            [ "$PARSED_VAL" = "true" ] && ENV_ROAMING="true"
        else
            parse_slot_value "$raw_roam" "" 1
            [ "$PARSED_VAL" = "true" ] && ENV_ROAMING="true"
        fi
    fi

    # 2. Wi-Fi first, gated by sysfs + local_network filter (0 Binder IPC when no STA is up)
    if has_wifi_sta_candidate; then
        if probe_wifi_status_cmd; then
            if [ "$ENV_WIFI" = "true" ] && [ -z "$ENV_SSID" ]; then
                local attempt=0
                while [ "$attempt" -lt 2 ]; do
                    sleep 1
                    probe_wifi_status_cmd >/dev/null 2>&1 || true
                    [ -n "$ENV_SSID" ] && break
                    attempt=$((attempt + 1))
                done
            fi
        else
            probe_wifi_fallback >/dev/null 2>&1 || true
        fi

        if [ "$ENV_WIFI" = "true" ]; then
            ENV_NET="wifi"
            return 0
        fi
    fi

    # 3. Fast zero-Binder mobile check via Android default network rule (pref 31000)
    if probe_mobile_default_rule; then
        ENV_MOBILE="true"
        ENV_NET="mobile"
        return 0
    fi

    # 4. Only call Binder `settings get` when neither Wi-Fi STA nor cellular default rule is active
    if command -v settings >/dev/null 2>&1; then
        if [ "$(settings get global airplane_mode_on 2>/dev/null | tr -d ' \r\n')" = "1" ]; then
            ENV_AIRPLANE="true"
            ENV_NET="airplane"
            return 0
        fi
    fi

    # 5. Fallback mobile probe (older Android without pref 31000 or custom routing)
    if probe_mobile_up; then
        ENV_MOBILE="true"
        ENV_NET="mobile"
    fi
}

apply_test_overrides() {
    local kv key val
    local saw_net=0 saw_wifi=0 saw_mobile=0 saw_airplane=0

    ENV_WIFI="false"
    ENV_MOBILE="false"
    ENV_AIRPLANE="false"
    ENV_ROAMING="false"
    ENV_SSID=""
    ENV_COUNTRY=""
    ENV_SIM=""
    ENV_NET="offline"

    for kv in "$@"; do
        case "$kv" in
            *=*)
                key="$(to_lower "$(trim "${kv%%=*}")")"
                val="$(strip_quotes "$(trim "${kv#*=}")")"
                case "$key" in
                    wifi)     ENV_WIFI="$(to_lower "$val")"; saw_wifi=1 ;;
                    mobile)   ENV_MOBILE="$(to_lower "$val")"; saw_mobile=1 ;;
                    airplane) ENV_AIRPLANE="$(to_lower "$val")"; saw_airplane=1 ;;
                    roaming)  ENV_ROAMING="$(to_lower "$val")" ;;
                    ssid)     ENV_SSID="$val" ;;
                    country)  ENV_COUNTRY="$(to_lower "$val")" ;;
                    sim)      ENV_SIM="$(to_lower "$val")" ;;
                    net)      ENV_NET="$(to_lower "$val")"; saw_net=1 ;;
                esac
                ;;
        esac
    done

    [ "$ENV_WIFI" = "1" ] && ENV_WIFI="true"
    [ "$ENV_WIFI" = "0" ] && ENV_WIFI="false"
    [ "$ENV_MOBILE" = "1" ] && ENV_MOBILE="true"
    [ "$ENV_MOBILE" = "0" ] && ENV_MOBILE="false"
    [ "$ENV_AIRPLANE" = "1" ] && ENV_AIRPLANE="true"
    [ "$ENV_AIRPLANE" = "0" ] && ENV_AIRPLANE="false"
    [ "$ENV_ROAMING" = "1" ] && ENV_ROAMING="true"
    [ "$ENV_ROAMING" = "0" ] && ENV_ROAMING="false"

    if [ "$saw_net" -eq 1 ]; then
        case "$ENV_NET" in
            wifi)     [ "$saw_wifi" -eq 0 ] && ENV_WIFI="true" ;;
            mobile)   [ "$saw_mobile" -eq 0 ] && ENV_MOBILE="true" ;;
            airplane) [ "$saw_airplane" -eq 0 ] && ENV_AIRPLANE="true" ;;
            none)     ENV_NET="offline" ;;
        esac
    fi

    if [ "$ENV_WIFI" = "true" ]; then
        ENV_NET="wifi"
    elif [ "$ENV_AIRPLANE" = "true" ]; then
        ENV_NET="airplane"
    elif [ "$ENV_MOBILE" = "true" ]; then
        ENV_NET="mobile"
    else
        ENV_NET="offline"
    fi
}

# ==================== Pure-AWK Two-Section YAML Parser ====================

parse_scene_yaml() {
    local yaml_file="$1"
    [ -f "$yaml_file" ] || {
        printf 'ERR\t0\t未找到配置文件 %s\n' "$yaml_file"
        return 1
    }

    awk '
        function trim(s) {
            gsub(/^[ ]+|[ ]+$/, "", s)
            return s
        }
        function strip_comment(s,    i, n, c, prev, q, esc, out) {
            n = length(s); q = ""; esc = 0; out = ""
            for (i = 1; i <= n; i++) {
                c = substr(s, i, 1)
                if (q != "") {
                    out = out c
                    if (esc) { esc = 0; continue }
                    if (q == "\"" && c == "\\") { esc = 1; continue }
                    if (c == q) q = ""
                    continue
                }
                if (c == "\"" || c == SQ) {
                    q = c; out = out c; continue
                }
                if (c == "#") {
                    if (i == 1) break
                    prev = substr(s, i - 1, 1)
                    if (prev == " " || prev == "\t") break
                }
                out = out c
            }
            return out
        }
        function unquote(s,    n, first, last) {
            s = trim(s)
            n = length(s)
            if (n >= 2) {
                first = substr(s, 1, 1)
                last = substr(s, n, 1)
                if ((first == "\"" && last == "\"") || (first == SQ && last == SQ)) {
                    return substr(s, 2, n - 2)
                }
            }
            return s
        }
        function norm_bool(s,    l) {
            l = tolower(trim(unquote(s)))
            if (l == "on" || l == "true" || l == "yes") return "1"
            if (l == "off" || l == "false" || l == "no") return "0"
            return "BAD"
        }
        function emit_inline_list(prefix, key, val, ln,    inner, n, i, c, q, buf, item) {
            val = trim(val)
            if (substr(val, length(val), 1) != "]") {
                print "ERR\t" ln "\t列表缺少右括号 ]"
                err = 1
                exit 1
            }
            inner = trim(substr(val, 2, length(val) - 2))
            if (inner == "") return
            n = length(inner); q = ""; buf = ""
            for (i = 1; i <= n; i++) {
                c = substr(inner, i, 1)
                if (q != "") {
                    buf = buf c
                    if (c == q) q = ""
                    continue
                }
                if (c == "\"" || c == SQ) { q = c; buf = buf c; continue }
                if (c == ",") {
                    item = unquote(buf)
                    if (item != "") print prefix "\t" key "\t" item
                    buf = ""
                    continue
                }
                buf = buf c
            }
            item = unquote(buf)
            if (item != "") print prefix "\t" key "\t" item
        }
        function fail(ln, msg) {
            print "ERR\t" ln "\t" msg
            err = 1
            exit 1
        }
        function split_kv(text, arr,    p) {
            p = index(text, ":")
            if (p == 0) return 0
            arr[1] = trim(substr(text, 1, p - 1))
            arr[2] = trim(substr(text, p + 1))
            return 1
        }
        function handle_ov_kv(k, v, ln,    b) {
            if (k == "when") {
                if (v == "") {
                    ov_in_when_list = 1
                } else {
                    ov_in_when_list = 0
                    print "OV_WHEN\t" ov_id "\t" v
                }
            } else if (k == "enabled") {
                b = norm_bool(v)
                if (b == "BAD") fail(ln, "enabled 值无效（请填 true 或 false）")
                print "OV_ENABLED\t" ov_id "\t" b
            } else if (k == "close-conns") {
                b = norm_bool(v)
                if (b == "BAD") fail(ln, "close-conns 值无效（请填 true 或 false）")
                print "OV_CLOSE\t" ov_id "\t" b
            } else {
                print "OV_SEL\t" ov_id "\t" unquote(k) "\t" unquote(v)
            }
        }
        BEGIN {
            SQ = sprintf("%c", 39)
            section = ""
            subsec = ""
            proxy_list_key = ""
            proxy_list_ind = -1
            ov_id = 0
            ov_ind = -1
            ov_in_when_list = 0
            err = 0
        }
        {
            raw = $0
            sub(/\r$/, "", raw)
            # Check leading indentation for tabs before stripping comments
            lead = raw
            sub(/[^ \t].*$/, "", lead)
            stripped = strip_comment(raw)
            content = trim(stripped)
            if (content == "") next

            if (index(lead, "\t") > 0) {
                fail(NR, "禁止使用 Tab 缩进，请改用空格")
            }
            ind = length(lead)

            if (ind == 0) {
                subsec = ""
                proxy_list_key = ""
                ov_in_when_list = 0
                if (tolower(unquote(content)) == "manual") {
                    print "MANUAL\t1"
                    section = ""
                    next
                }
                if (!split_kv(content, kv)) fail(NR, "顶层配置缺少冒号 (:)")
                k = tolower(unquote(kv[1]))
                v = kv[2]
                if (k == "manual") {
                    if (v ~ /^[ \t]*$/) {
                        b = "1"
                    } else {
                        b = norm_bool(v)
                        if (b == "BAD") fail(NR, "manual 值无效（取消注释即手动模式，或填 true / false）")
                    }
                    print "MANUAL\t" b
                    section = ""
                } else if (k == "proxy") {
                    if (v != "") fail(NR, "proxy 下方请换行缩进填写")
                    section = "proxy"
                } else if (k == "groups") {
                    if (v != "") fail(NR, "groups 下方请换行缩进填写")
                    section = "groups"
                } else {
                    fail(NR, "未知顶层配置项: " kv[1])
                }
                next
            }

            if (section == "proxy") {
                if (proxy_list_key != "" && substr(content, 1, 2) == "- " && ind >= proxy_list_ind) {
                    item = unquote(substr(content, 3))
                    if (item != "") print "PROXY_LIST\t" proxy_list_key "\t" item
                    next
                }
                if (proxy_list_key != "" && content == "-") {
                    next
                }
                proxy_list_key = ""
                proxy_list_ind = -1
                if (!split_kv(content, kv)) fail(NR, "proxy 配置项格式错误: " content)
                k = tolower(unquote(kv[1]))
                v = kv[2]
                if (k == "mobile" || k == "wifi" || k == "airplane" || k == "foreign" || k == "roaming") {
                    b = norm_bool(v)
                    if (b == "BAD") fail(NR, k " 值无效（请填 on 或 off）")
                    print "PROXY_BOOL\t" k "\t" b
                } else if (k == "wifi-off" || k == "wifi-on" || k == "country-off" || k == "country-on" || k == "sim-off" || k == "sim-on") {
                    if (v == "") {
                        proxy_list_key = k
                        proxy_list_ind = ind
                    } else if (substr(v, 1, 1) == "[") {
                        emit_inline_list("PROXY_LIST", k, v, NR)
                    } else {
                        item = unquote(v)
                        if (item != "") print "PROXY_LIST\t" k "\t" item
                    }
                } else {
                    fail(NR, "proxy 下未知配置项: " kv[1])
                }
                next
            }

            if (section == "groups") {
                if (subsec == "default" && ind > subsec_ind) {
                    if (!split_kv(content, kv)) fail(NR, "groups.default 格式错误: " content)
                    if (kv[1] == "" || kv[2] == "") fail(NR, "groups.default 分组或节点为空")
                    print "GDEF\t" unquote(kv[1]) "\t" unquote(kv[2])
                    next
                }
                if (subsec == "overrides" && ind > subsec_ind) {
                    if (ov_in_when_list && substr(content, 1, 2) == "- " && ind > ov_prop_ind) {
                        witem = trim(substr(content, 3))
                        if (witem != "") print "OV_WHEN\t" ov_id "\t" witem
                        next
                    }
                    if (substr(content, 1, 2) == "- " && (ov_ind == -1 || ind <= ov_ind)) {
                        ov_id++
                        ov_ind = ind
                        ov_in_when_list = 0
                        print "OV_START\t" ov_id
                        rest = trim(substr(content, 3))
                        if (rest != "") {
                            if (!split_kv(rest, kv)) fail(NR, "overrides 条目格式错误: " rest)
                            ov_prop_ind = ind + 2
                            handle_ov_kv(tolower(unquote(kv[1])) == kv[1] ? kv[1] : kv[1], kv[2], NR)
                        }
                        next
                    }
                    if (content == "-" && (ov_ind == -1 || ind <= ov_ind)) {
                        ov_id++
                        ov_ind = ind
                        ov_in_when_list = 0
                        print "OV_START\t" ov_id
                        next
                    }
                    if (ov_id == 0) fail(NR, "overrides 条目必须以 \"- \" 开头")
                    if (!split_kv(content, kv)) fail(NR, "overrides 属性格式错误: " content)
                    ov_in_when_list = 0
                    ov_prop_ind = ind
                    handle_ov_kv(kv[1], kv[2], NR)
                    next
                }

                # New subsection header under groups:
                if (!split_kv(content, kv)) fail(NR, "groups 配置项格式错误: " content)
                k = tolower(unquote(kv[1]))
                if (k == "default") {
                    if (kv[2] != "") fail(NR, "groups.default 下方请换行缩进填写")
                    subsec = "default"
                    subsec_ind = ind
                } else if (k == "overrides") {
                    if (kv[2] != "") fail(NR, "groups.overrides 下方请换行缩进填写")
                    subsec = "overrides"
                    subsec_ind = ind
                    ov_ind = -1
                    ov_in_when_list = 0
                } else {
                    fail(NR, "groups 下未知配置项: " kv[1])
                }
                next
            }

            fail(NR, "缩进位置无效: " content)
        }
    ' "$yaml_file"
}

# ==================== Rule Evaluation ====================

list_append_line() {
    local current="$1"
    local item="$2"
    if [ -n "$current" ]; then
        printf '%s\n%s' "$current" "$item"
    else
        printf '%s' "$item"
    fi
}

list_matches_any() {
    local actual="$1"
    local list_data="$2"
    local ci="${3:-0}"
    local item old_ifs="$IFS"

    [ -n "$actual" ] || return 1
    [ -n "$list_data" ] || return 1

    IFS='
'
    for item in $list_data; do
        [ -n "$item" ] || continue
        if glob_match "$actual" "$item" "$ci"; then
            IFS="$old_ifs"
            return 0
        fi
    done
    IFS="$old_ifs"
    return 1
}

split_csv_outside_brackets() {
    # Splits on commas outside [...] and quotes
    printf '%s\n' "$1" | awk '
        BEGIN { SQ = sprintf("%c", 39) }
        {
            s = $0; n = length(s); depth = 0; q = ""; buf = ""
            for (i = 1; i <= n; i++) {
                c = substr(s, i, 1)
                if (q != "") {
                    buf = buf c
                    if (c == q) q = ""
                    continue
                }
                if (c == "\"" || c == SQ) { q = c; buf = buf c; continue }
                if (c == "[") { depth++; buf = buf c; continue }
                if (c == "]") { if (depth > 0) depth--; buf = buf c; continue }
                if (depth == 0 && c == ",") {
                    gsub(/^[ ]+|[ ]+$/, "", buf)
                    if (buf != "") print buf
                    buf = ""
                    continue
                }
                buf = buf c
            }
            gsub(/^[ ]+|[ ]+$/, "", buf)
            if (buf != "") print buf
        }
    '
}

parse_rhs_list() {
    # Converts `[A, B*]` or `"A"` into newline-separated items
    local rhs="$1"
    rhs="$(trim "$rhs")"
    case "$rhs" in
        \[*\])
            rhs="${rhs#\[}"
            rhs="${rhs%\]}"
            printf '%s\n' "$rhs" | awk '
                BEGIN { SQ = sprintf("%c", 39) }
                {
                    s = $0; n = length(s); q = ""; buf = ""
                    for (i = 1; i <= n; i++) {
                        c = substr(s, i, 1)
                        if (q != "") { buf = buf c; if (c == q) q = ""; continue }
                        if (c == "\"" || c == SQ) { q = c; buf = buf c; continue }
                        if (c == ",") {
                            gsub(/^[ ]+|[ ]+$/, "", buf)
                            if (length(buf) >= 2 && ((substr(buf,1,1)=="\"" && substr(buf,length(buf),1)=="\"") || (substr(buf,1,1)==SQ && substr(buf,length(buf),1)==SQ))) buf = substr(buf, 2, length(buf)-2)
                            if (buf != "") print buf
                            buf = ""
                            continue
                        }
                        buf = buf c
                    }
                    gsub(/^[ ]+|[ ]+$/, "", buf)
                    if (length(buf) >= 2 && ((substr(buf,1,1)=="\"" && substr(buf,length(buf),1)=="\"") || (substr(buf,1,1)==SQ && substr(buf,length(buf),1)==SQ))) buf = substr(buf, 2, length(buf)-2)
                    if (buf != "") print buf
                }
            '
            ;;
        *)
            strip_quotes "$rhs"
            printf '\n'
            ;;
    esac
}

eval_when_atom() {
    local atom="$(trim "$1")"
    [ -n "$atom" ] || return 0
    local atom_l="$(to_lower "$atom")"

    case "$atom_l" in
        any|default|\*) return 0 ;;
        wifi)           [ "$ENV_NET" = "wifi" ]; return $? ;;
        !wifi)          [ "$ENV_NET" != "wifi" ]; return $? ;;
        mobile)         [ "$ENV_NET" = "mobile" ]; return $? ;;
        !mobile)        [ "$ENV_NET" != "mobile" ]; return $? ;;
        airplane)       [ "$ENV_NET" = "airplane" ]; return $? ;;
        !airplane)      [ "$ENV_NET" != "airplane" ]; return $? ;;
        foreign)        [ -n "$ENV_COUNTRY" ] && [ "$ENV_COUNTRY" != "cn" ]; return $? ;;
        domestic)       [ "$ENV_COUNTRY" = "cn" ]; return $? ;;
        roaming)        [ "$ENV_ROAMING" = "true" ]; return $? ;;
        !roaming)       [ "$ENV_ROAMING" != "true" ]; return $? ;;
    esac

    local field op rhs items actual ci=0
    case "$atom" in
        *!=*)
            field="$(to_lower "$(trim "${atom%%!=*}")")"
            op="!="
            rhs="$(trim "${atom#*!=}")"
            ;;
        *=*)
            field="$(to_lower "$(trim "${atom%%=*}")")"
            op="="
            rhs="$(trim "${atom#*=}")"
            ;;
        *)
            return 1
            ;;
    esac

    case "$field" in
        ssid)
            [ "$ENV_NET" = "wifi" ] && [ -n "$ENV_SSID" ] || return 1
            actual="$ENV_SSID"
            ci=0
            ;;
        country)
            [ -n "$ENV_COUNTRY" ] || return 1
            actual="$ENV_COUNTRY"
            ci=1
            ;;
        sim)
            [ -n "$ENV_SIM" ] || return 1
            actual="$ENV_SIM"
            ci=1
            ;;
        *)
            return 1
            ;;
    esac

    items="$(parse_rhs_list "$rhs")"
    if [ "$op" = "=" ]; then
        list_matches_any "$actual" "$items" "$ci"
        return $?
    else
        if list_matches_any "$actual" "$items" "$ci"; then
            return 1
        fi
        return 0
    fi
}

eval_when_expr() {
    local expr="$1"
    [ -n "$expr" ] || return 1
    local parts atom old_ifs="$IFS"
    parts="$(split_csv_outside_brackets "$expr")"
    IFS='
'
    for atom in $parts; do
        if ! eval_when_atom "$atom"; then
            IFS="$old_ifs"
            return 1
        fi
    done
    IFS="$old_ifs"
    return 0
}

set_select_action() {
    local grp="$1"
    local prx="$2"
    local updated="" old_g old_p found=0

    if [ -n "$FINAL_SELECTS" ]; then
        while IFS="$TAB" read -r old_g old_p; do
            [ -n "$old_g" ] || continue
            if [ "$old_g" = "$grp" ]; then
                updated="${updated}${grp}${TAB}${prx}
"
                found=1
            else
                updated="${updated}${old_g}${TAB}${old_p}
"
            fi
        done <<EOF
$FINAL_SELECTS
EOF
    fi

    if [ "$found" -eq 0 ]; then
        updated="${updated}${grp}${TAB}${prx}
"
    fi
    FINAL_SELECTS="$updated"
}

flush_override() {
    local test_mode="$1"
    local ok=0 sel_g sel_p
    [ "$cur_ov" -gt 0 ] || return 0

    if [ "$ov_enabled" = "0" ]; then
        [ "$test_mode" -eq 1 ] && printf '  [跳过 #%d] enabled: false (%s)\n' "$cur_ov" "${ov_when:-any}"
        return 0
    fi

    if [ -n "$ov_when" ] && eval_when_expr "$ov_when"; then
        ok=1
    elif [ -z "$ov_when" ]; then
        ok=1
    fi

    if [ "$ok" -eq 1 ]; then
        [ "$test_mode" -eq 1 ] && printf '  [命中 #%d] when: %s\n' "$cur_ov" "${ov_when:-any}"
        if [ -n "$ov_sels" ]; then
            while IFS="$TAB" read -r sel_g sel_p; do
                [ -n "$sel_g" ] || continue
                set_select_action "$sel_g" "$sel_p"
            done <<EOF
$ov_sels
EOF
        fi
        [ "$ov_close" = "1" ] && FINAL_CLOSE_CONNS=1
    fi
}

eval_scene_yaml() {
    local test_mode="${1:-0}"
    FINAL_MANUAL=0
    FINAL_CORE="keep"
    FINAL_SELECTS=""
    FINAL_CLOSE_CONNS=0
    YAML_ERROR=""
    YAML_ERROR_SHORT=""
    MATCH_REASON=""

    local parsed
    if ! parsed="$(parse_scene_yaml "${SCENE_YAML}")"; then
        local eline emsg
        eline="$(printf '%s\n' "$parsed" | awk -F '\t' '$1=="ERR"{print $2; exit}')"
        emsg="$(printf '%s\n' "$parsed" | awk -F '\t' '$1=="ERR"{print $3; exit}')"
        [ -n "$eline" ] || eline="?"
        [ -n "$emsg" ] || emsg="YAML 格式错误"
        YAML_ERROR="scene.yaml 第${eline}行: ${emsg}"
        YAML_ERROR_SHORT="scene.yaml 第${eline}行有误"
        return 1
    fi

    local p_mobile="" p_wifi="" p_airplane="" p_foreign="" p_roaming=""
    local l_wifi_off="" l_wifi_on="" l_country_off="" l_country_on="" l_sim_off="" l_sim_on=""
    local has_overrides=0
    local tag a b c

    if [ -n "$parsed" ]; then
        while IFS="$TAB" read -r tag a b c; do
            [ -n "$tag" ] || continue
            case "$tag" in
                MANUAL)
                    if [ "$a" = "1" ]; then
                        FINAL_MANUAL=1
                    else
                        FINAL_MANUAL=0
                    fi
                    ;;
                PROXY_BOOL)
                    case "$a" in
                        mobile)   p_mobile="$b" ;;
                        wifi)     p_wifi="$b" ;;
                        airplane) p_airplane="$b" ;;
                        foreign)  p_foreign="$b" ;;
                        roaming)  p_roaming="$b" ;;
                    esac
                    ;;
                PROXY_LIST)
                    case "$a" in
                        wifi-off)    l_wifi_off="$(list_append_line "$l_wifi_off" "$b")" ;;
                        wifi-on)     l_wifi_on="$(list_append_line "$l_wifi_on" "$b")" ;;
                        country-off) l_country_off="$(list_append_line "$l_country_off" "$b")" ;;
                        country-on)  l_country_on="$(list_append_line "$l_country_on" "$b")" ;;
                        sim-off)     l_sim_off="$(list_append_line "$l_sim_off" "$b")" ;;
                        sim-on)      l_sim_on="$(list_append_line "$l_sim_on" "$b")" ;;
                    esac
                    ;;
                GDEF)
                    set_select_action "$a" "$b"
                    ;;
                OV_START)
                    has_overrides=1
                    ;;
            esac
        done <<EOF
$parsed
EOF
    fi

    # Stage 0: manual lock
    if [ "$FINAL_MANUAL" -eq 1 ]; then
        FINAL_CORE="keep"
        FINAL_SELECTS=""
        MATCH_REASON="manual"
        [ "$test_mode" -eq 1 ] && printf '  [手动] 已启用手动模式（未注释 manual），跳过自动启停与分组切换\n'
        return 0
    fi

    # Stage 1: proxy switch (strict precedence)
    if [ "$ENV_NET" = "offline" ]; then
        FINAL_CORE="keep"
        MATCH_REASON="offline 保持现状"
    elif [ "$ENV_NET" = "wifi" ] && [ -n "$ENV_SSID" ] && list_matches_any "$ENV_SSID" "$l_wifi_off" 0; then
        FINAL_CORE="stop"
        MATCH_REASON="wifi-off 命中 ${ENV_SSID}"
    elif [ "$ENV_NET" = "wifi" ] && [ -n "$ENV_SSID" ] && list_matches_any "$ENV_SSID" "$l_wifi_on" 0; then
        FINAL_CORE="start"
        MATCH_REASON="wifi-on 命中 ${ENV_SSID}"
    elif [ -n "$ENV_COUNTRY" ] && list_matches_any "$ENV_COUNTRY" "$l_country_off" 1; then
        FINAL_CORE="stop"
        MATCH_REASON="country-off 命中 ${ENV_COUNTRY}"
    elif [ -n "$ENV_COUNTRY" ] && list_matches_any "$ENV_COUNTRY" "$l_country_on" 1; then
        FINAL_CORE="start"
        MATCH_REASON="country-on 命中 ${ENV_COUNTRY}"
    elif [ -n "$ENV_SIM" ] && list_matches_any "$ENV_SIM" "$l_sim_off" 1; then
        FINAL_CORE="stop"
        MATCH_REASON="sim-off 命中 ${ENV_SIM}"
    elif [ -n "$ENV_SIM" ] && list_matches_any "$ENV_SIM" "$l_sim_on" 1; then
        FINAL_CORE="start"
        MATCH_REASON="sim-on 命中 ${ENV_SIM}"
    elif [ -n "$p_roaming" ] && [ "$ENV_ROAMING" = "true" ]; then
        [ "$p_roaming" = "1" ] && FINAL_CORE="start" || FINAL_CORE="stop"
        MATCH_REASON="roaming=${p_roaming}"
    elif [ -n "$p_foreign" ] && [ -n "$ENV_COUNTRY" ] && [ "$ENV_COUNTRY" != "cn" ]; then
        [ "$p_foreign" = "1" ] && FINAL_CORE="start" || FINAL_CORE="stop"
        MATCH_REASON="foreign=${p_foreign}"
    else
        case "$ENV_NET" in
            wifi)
                if [ -n "$p_wifi" ]; then
                    [ "$p_wifi" = "1" ] && FINAL_CORE="start" || FINAL_CORE="stop"
                    MATCH_REASON="proxy.wifi=$([ "$p_wifi" = "1" ] && echo on || echo off)"
                fi
                ;;
            mobile)
                if [ -n "$p_mobile" ]; then
                    [ "$p_mobile" = "1" ] && FINAL_CORE="start" || FINAL_CORE="stop"
                    MATCH_REASON="proxy.mobile=$([ "$p_mobile" = "1" ] && echo on || echo off)"
                fi
                ;;
            airplane)
                if [ -n "$p_airplane" ]; then
                    [ "$p_airplane" = "1" ] && FINAL_CORE="start" || FINAL_CORE="stop"
                    MATCH_REASON="proxy.airplane=$([ "$p_airplane" = "1" ] && echo on || echo off)"
                fi
                ;;
        esac
    fi

    [ "$test_mode" -eq 1 ] && printf '  [开关] core=%s (%s)\n' "$FINAL_CORE" "${MATCH_REASON:-默认保持}"

    # Stage 2: single-pass linear O(N) groups overrides (only when proxy is starting/kept)
    if [ "$FINAL_CORE" = "stop" ] || [ "$ENV_NET" = "offline" ]; then
        FINAL_SELECTS=""
        return 0
    fi
    [ "$has_overrides" -eq 1 ] || return 0

    local cur_ov=0 ov_enabled="1" ov_when="" ov_close="0" ov_sels=""
    while IFS="$TAB" read -r tag a b c; do
        case "$tag" in
            OV_START)
                [ "$cur_ov" -gt 0 ] && flush_override "$test_mode"
                cur_ov="$a"
                ov_enabled="1"
                ov_when=""
                ov_close="0"
                ov_sels=""
                ;;
            OV_ENABLED) ov_enabled="$b" ;;
            OV_CLOSE)   ov_close="$b" ;;
            OV_WHEN)
                if [ -n "$ov_when" ]; then
                    ov_when="${ov_when}, ${b}"
                else
                    ov_when="$b"
                fi
                ;;
            OV_SEL)
                ov_sels="${ov_sels}${b}${TAB}${c}
"
                ;;
        esac
    done <<EOF
$parsed
EOF
    [ "$cur_ov" -gt 0 ] && flush_override "$test_mode"

    return 0
}

build_status_detail() {
    if [ "$FINAL_MANUAL" -eq 1 ]; then
        return 0
    fi

    if [ "$FINAL_CORE" = "stop" ]; then
        case "$ENV_NET" in
            wifi)     printf 'WiFi暂停' ;;
            airplane) printf '飞行模式暂停' ;;
            *)
                case "$MATCH_REASON" in
                    roaming*)                         printf '漫游暂停' ;;
                    foreign*|country-off*|sim-off*)   printf '国外暂停' ;;
                    *)                                printf '场景暂停' ;;
                esac
                ;;
        esac
        return 0
    fi

    local first_sel="" sel_count=0 g p
    if [ -n "$FINAL_SELECTS" ]; then
        while IFS="$TAB" read -r g p; do
            [ -n "$g" ] || continue
            if [ "$sel_count" -eq 0 ]; then
                first_sel="${g}=${p}"
            fi
            sel_count=$((sel_count + 1))
        done <<EOF
$FINAL_SELECTS
EOF
    fi

    if [ "$sel_count" -eq 1 ]; then
        printf '%s' "$first_sel"
    elif [ "$sel_count" -gt 1 ]; then
        printf '%s +%d' "$first_sel" "$((sel_count - 1))"
    fi
}

print_test_report() {
    printf '=== 环境快照 ===\n'
    printf 'net=%s wifi=%s mobile=%s airplane=%s roaming=%s ssid="%s" country="%s" sim="%s"\n' \
        "$ENV_NET" "$ENV_WIFI" "$ENV_MOBILE" "$ENV_AIRPLANE" "$ENV_ROAMING" \
        "$ENV_SSID" "$ENV_COUNTRY" "$ENV_SIM"
    printf '=== 规则匹配 ===\n'
    if ! eval_scene_yaml 1; then
        printf 'yaml_error=%s\n' "$YAML_ERROR"
        return 1
    fi
    printf '=== 最终合并动作 ===\n'
    printf 'manual=%s\n' "$FINAL_MANUAL"
    printf 'core=%s\n' "$FINAL_CORE"
    printf 'close_conns=%s\n' "$FINAL_CLOSE_CONNS"
    if [ -n "$FINAL_SELECTS" ]; then
        local g p enc
        while IFS="$TAB" read -r g p; do
            [ -n "$g" ] || continue
            enc="$(url_encode "$g")"
            printf 'select:%s=%s (url=/proxies/%s, body={"name":"%s"})\n' "$g" "$p" "$enc" "$(json_escape "$p")"
        done <<EOF
$FINAL_SELECTS
EOF
    fi
    printf 'status_detail=%s\n' "$(build_status_detail)"
    return 0
}

# ==================== Fingerprint & State Application ====================

is_yaml_manual_fast() {
    [ -f "${SCENE_YAML}" ] || return 1
    awk '
        BEGIN { SQ = sprintf("%c", 39) }
        {
            s = $0
            sub(/\r$/, "", s)
            if (s ~ /^[[:space:]]*#/) next
            sub(/[[:space:]]+#.*$/, "", s)
            if (s ~ /^[[:space:]]*$/) next
            if (s ~ /^[[:space:]]/) next
            ls = tolower(s)
            sub(/[[:space:]]+$/, "", ls)
            gsub("\"", "", ls)
            gsub(SQ, "", ls)
            if (ls ~ /^manual$/ || ls ~ /^manual[[:space:]]*:$/ || ls ~ /^manual[[:space:]]*:[[:space:]]*(true|on|yes)$/) {
                found = 1
            } else if (ls ~ /^manual[[:space:]]*:[[:space:]]*(false|off|no)$/) {
                found = 0
            }
        }
        END { exit (found ? 0 : 1) }
    ' "${SCENE_YAML}" 2>/dev/null
}

get_net_fp() {
    printf '%s|%s|%s|%s|%s' "$ENV_NET" "$ENV_SSID" "$ENV_COUNTRY" "$ENV_SIM" "$ENV_ROAMING"
}

get_conf_sig() {
    local files=""
    [ -f "${SCENE_YAML}" ] && files="y"
    [ -f "${scripts_dir}/coreproxy.conf" ] && files="${files}c"
    [ -n "$files" ] || return 0
    if command -v cksum >/dev/null 2>&1; then
        case "$files" in
            yc) cksum "${SCENE_YAML}" "${scripts_dir}/coreproxy.conf" 2>/dev/null | awk 'NR==1{a=$1":"$2} NR==2{b=$1":"$2} END{printf "%s|%s", a, b}' ;;
            y)  cksum "${SCENE_YAML}" 2>/dev/null | awk '{printf "%s:%s", $1, $2}' ;;
            c)  cksum "${scripts_dir}/coreproxy.conf" 2>/dev/null | awk '{printf "|%s:%s", $1, $2}' ;;
        esac
    else
        local sig=""
        [ -f "${SCENE_YAML}" ] && sig="${sig}$(ls -l "${SCENE_YAML}" 2>/dev/null)"
        [ -f "${scripts_dir}/coreproxy.conf" ] && sig="${sig}|$(ls -l "${scripts_dir}/coreproxy.conf" 2>/dev/null)"
        printf '%s' "$sig"
    fi
}

read_saved_fp() {
    SAVED_NET_FP=""
    SAVED_CONF_SIG=""
    if [ -r "$FP_FILE" ]; then
        {
            IFS= read -r SAVED_NET_FP || true
            IFS= read -r SAVED_CONF_SIG || true
        } < "$FP_FILE" 2>/dev/null || true
    fi
}

write_fp() {
    local nfp="$1"
    local csig="$2"
    mkdir -p "${RUN_DIR}" 2>/dev/null || true
    printf '%s\n%s\n' "$nfp" "$csig" > "$FP_FILE" 2>/dev/null || true
}

apply_groups_via_api() {
    local need_api=0
    { [ -n "$FINAL_SELECTS" ] || [ "$FINAL_CLOSE_CONNS" -eq 1 ]; } && need_api=1
    [ "$need_api" -eq 1 ] || return 0
    is_core_running && supports_clash_api || return 0

    if wait_api_ready; then
        if [ -n "$FINAL_SELECTS" ]; then
            local grp prx enc
            while IFS="$TAB" read -r grp prx; do
                [ -n "$grp" ] || continue
                enc="$(url_encode "$grp")"
                log_scene "selecting ${grp} -> ${prx}"
                api_curl PUT "/proxies/${enc}" "{\"name\":\"$(json_escape "$prx")\"}" \
                    || log_scene "WARN: failed to select ${grp}=${prx}"
            done <<EOF
$FINAL_SELECTS
EOF
        fi

        if [ "$FINAL_CLOSE_CONNS" -eq 1 ]; then
            log_scene "closing active connections"
            api_curl DELETE "/connections" "" \
                || log_scene "WARN: failed to close connections"
        fi
    else
        log_scene "WARN: Clash API not ready at ${clash_api_host:-127.0.0.1}:${clash_api_port:-9090}"
    fi
}

is_netd_pid_same() {
    local p="$1" comm=""
    [ -n "$p" ] || return 1
    kill -0 "$p" 2>/dev/null || return 1
    if [ -r "/proc/${p}/comm" ]; then
        IFS= read -r comm < "/proc/${p}/comm" 2>/dev/null || true
        [ "$comm" = "netd" ] || return 1
    fi
    return 0
}

is_tun_routing_broken() {
    command -v ip >/dev/null 2>&1 || return 1
    local tdev="${tun_device:-meta}"
    local en_rules="${enable_tun_rules:-true}"
    local en_fwd="${enable_tun_forward:-true}"
    local tbl="${tun_table_id:-2022}"
    local gpref="${tun_goto_pref:-9010}"
    local saved_npid="" has_ar="0" need_v6="0" flags=""

    # 1. Zero-fork netd restart detection via saved PID + /proc/<pid>/comm
    if [ -r "${RUN_DIR}/.netd.pid" ]; then
        IFS=" 	" read -r saved_npid < "${RUN_DIR}/.netd.pid" 2>/dev/null || true
        saved_npid="${saved_npid%%[!0-9]*}"
        if [ -n "$saved_npid" ] && ! is_netd_pid_same "$saved_npid"; then
            return 0
        fi
    fi

    # 2. Zero-fork TUN interface presence + IFF_UP check via sysfs (fallback to ip link)
    if { [ "$en_rules" = "true" ] || [ "$en_fwd" = "true" ]; } && [ -n "$tdev" ]; then
        if [ -d /sys/class/net ]; then
            [ -d "/sys/class/net/${tdev}" ] || return 0
            if [ -r "/sys/class/net/${tdev}/flags" ]; then
                IFS= read -r flags < "/sys/class/net/${tdev}/flags" 2>/dev/null || true
                case "$flags" in
                    0x[0-9a-fA-F]*)
                        [ $(( flags & 1 )) -eq 1 ] || return 0
                        ;;
                esac
            fi
        else
            ip link show "$tdev" >/dev/null 2>&1 || return 0
        fi
    fi

    # 3. Single-pass awk check for IPv4/IPv6 7002 + core auto-route (9010 / table 2022)
    if [ "$en_rules" = "true" ]; then
        [ -r /proc/net/if_inet6 ] && need_v6="1"
        if [ -r "${RUN_DIR}/.core_has_autoroute" ]; then
            IFS=" 	" read -r has_ar < "${RUN_DIR}/.core_has_autoroute" 2>/dev/null || true
            [ "$has_ar" = "1" ] || has_ar="0"
        fi
        {
            printf '===V4===\n'
            ip rule show 2>/dev/null
            if [ "$need_v6" = "1" ]; then
                printf '===V6===\n'
                ip -6 rule show 2>/dev/null
            fi
            if [ "$has_ar" = "1" ] && [ -n "$tbl" ]; then
                printf '===RT===\n'
                ip route show table "$tbl" 2>/dev/null
            fi
        } | awk -v tbl="$tbl" -v gpref="$gpref" -v need_v6="$need_v6" -v need_ar="$has_ar" '
            $0 == "===V4===" { sec = "v4"; next }
            $0 == "===V6===" { sec = "v6"; next }
            $0 == "===RT===" { sec = "rt"; next }
            sec == "v4" {
                if ($1 == "7002:") v4_7002 = 1
                if ($1 == (gpref ":") || ($1 != "7002:" && index($0, "lookup " tbl) > 0)) v4_ar = 1
            }
            sec == "v6" {
                if ($1 == "7002:") v6_7002 = 1
            }
            sec == "rt" && NF > 0 { has_rt = 1 }
            END {
                ok = v4_7002
                if (need_v6 == "1" && !v6_7002) ok = 0
                if (need_ar == "1" && (!v4_ar || !has_rt)) ok = 0
                exit (ok ? 0 : 1)
            }
        ' || return 0
    fi

    return 1
}

apply_final_state() {
    local is_boot="$1"
    local respect_disable="${2:-1}"
    local detail
    detail="$(build_status_detail)"

    if [ "$FINAL_MANUAL" -eq 1 ]; then
        log_scene "manual mode active, skipping automatic control."
        type format_and_update_status >/dev/null 2>&1 && format_and_update_status "manual" "$detail"
        return 0
    fi

    if [ "$FINAL_CORE" = "stop" ]; then
        mkdir -p "${RUN_DIR}" 2>/dev/null || true
        : > "${PAUSED_FILE}" 2>/dev/null || true
        if is_core_running; then
            log_scene "pausing core (${detail})"
            run_core_service stop --reason paused --detail "${detail}"
        else
            log_scene "core already stopped, marking scene paused (${detail})"
            type format_and_update_status >/dev/null 2>&1 && format_and_update_status "paused" "${detail}"
        fi
        return 0
    fi

    if [ "$FINAL_CORE" = "start" ]; then
        rm -f "${PAUSED_FILE}" 2>/dev/null || true
        if ! is_core_running; then
            log_scene "starting core (${detail})"
            if [ "$respect_disable" -eq 1 ]; then
                run_core_service start --respect-disable --detail "${detail}" || return 1
            else
                run_core_service start --detail "${detail}" || return 1
            fi
        elif is_tun_routing_broken; then
            log_scene "TUN/netd routing reset detected while core alive, repairing (${detail})"
            if [ "$respect_disable" -eq 1 ]; then
                run_core_service start --respect-disable --detail "${detail}" || return 1
            else
                run_core_service start --detail "${detail}" || return 1
            fi
        fi
    elif [ "$FINAL_CORE" = "keep" ] && [ "$ENV_NET" != "offline" ] && is_core_running && is_tun_routing_broken; then
        log_scene "TUN/netd routing reset detected while core alive, repairing (${detail})"
        if [ "$respect_disable" -eq 1 ]; then
            run_core_service start --respect-disable --detail "${detail}" || return 1
        else
            run_core_service start --detail "${detail}" || return 1
        fi
    fi

    if [ "$respect_disable" -eq 1 ] && [ -f "${module_dir}/disable" ]; then
        return 0
    fi

    apply_groups_via_api

    if is_core_running; then
        type format_and_update_status >/dev/null 2>&1 && format_and_update_status "running" "${detail}"
    elif [ "$is_boot" -eq 1 ] && [ "$FINAL_CORE" = "keep" ]; then
        type format_and_update_status >/dev/null 2>&1 && format_and_update_status "stopped" "${detail}"
    fi
    return 0
}

acquire_lock() {
    mkdir -p "${RUN_DIR}" 2>/dev/null || true

    if [ -d "${LOCK_DIR}" ] && [ -r "${LOCK_DIR}/pid" ]; then
        local owner=""
        IFS=" 	" read -r owner < "${LOCK_DIR}/pid" 2>/dev/null || true
        owner="${owner%%[!0-9]*}"
        if [ -n "$owner" ] && ! kill -0 "$owner" 2>/dev/null; then
            rm -rf "${LOCK_DIR}" 2>/dev/null || true
        fi
    fi

    if mkdir "${LOCK_DIR}" 2>/dev/null; then
        printf '%s' "$$" > "${LOCK_DIR}/pid" 2>/dev/null || true
        trap 'rm -rf "${LOCK_DIR}" 2>/dev/null || true' EXIT INT TERM
        return 0
    fi
    return 1
}

run_once() {
    local force_mode="$1"
    local is_boot="$2"
    local trigger_source="$3"

    [ -f "${scripts_dir}/coreproxy.conf" ] && . "${scripts_dir}/coreproxy.conf"
    WIFI_IF="${wifi_interface:-auto}"

    if [ ! -f "${SCENE_YAML}" ]; then
        if [ -f "${module_dir}/disable" ]; then
            return 0
        fi
        if [ "$is_boot" -eq 1 ] && ! is_core_running; then
            run_core_service start --respect-disable
        elif is_core_running; then
            type format_and_update_status >/dev/null 2>&1 && format_and_update_status "running" ""
        fi
        return 0
    fi

    collect_env

    local net_fp conf_sig
    net_fp="$(get_net_fp)"
    conf_sig="$(get_conf_sig)"
    read_saved_fp

    # Fast path when neither network fingerprint nor config changed (Hotspot toggles, rt_tables jitter)
    # Also checks core liveness and TUN/netd routing health to auto-heal OOM kills or soft-reboot rule wipes.
    if [ "$force_mode" -eq 0 ] && [ "$is_boot" -eq 0 ] && [ "$net_fp" = "$SAVED_NET_FP" ] && [ "$conf_sig" = "$SAVED_CONF_SIG" ]; then
        if [ ! -f "${module_dir}/disable" ] && [ ! -f "${PAUSED_FILE}" ]; then
            if ! is_core_running; then
                log_scene "core process missing unexpectedly, re-evaluating scene"
            elif is_tun_routing_broken; then
                log_scene "TUN/netd routing reset detected, re-evaluating scene"
            else
                return 0
            fi
        else
            return 0
        fi
    fi

    # Offline transient guard: keep current state and never overwrite saved fingerprint
    if [ "$ENV_NET" = "offline" ] && [ "$is_boot" -eq 0 ]; then
        return 0
    fi

    if ! eval_scene_yaml 0; then
        log_scene "ERROR: ${YAML_ERROR}"
        type format_and_update_status >/dev/null 2>&1 && format_and_update_status "yaml_error" "${YAML_ERROR_SHORT}"
        # Do NOT stop or restart core on YAML syntax error
        return 0
    fi

    # Special handling when KSU module switch is currently OFF (`disable` exists)
    if [ -f "${module_dir}/disable" ]; then
        # Never auto-resume on boot, config edit, manual mode, or explicit --force
        if [ "$is_boot" -eq 1 ] || [ "$force_mode" -eq 1 ] || [ "$trigger_source" = "config" ] || [ "$FINAL_MANUAL" -eq 1 ]; then
            if [ "$trigger_source" = "config" ]; then
                if [ "$FINAL_MANUAL" -eq 1 ]; then
                    type format_and_update_status >/dev/null 2>&1 && format_and_update_status "manual" ""
                    [ -n "$SAVED_NET_FP" ] && write_fp "$SAVED_NET_FP" "$conf_sig"
                else
                    type format_and_update_status >/dev/null 2>&1 && format_and_update_status "disabled_smart" ""
                    if [ -n "$SAVED_NET_FP" ]; then
                        write_fp "$SAVED_NET_FP" "$conf_sig"
                    elif [ "$ENV_NET" != "offline" ]; then
                        write_fp "$net_fp" "$conf_sig"
                    fi
                fi
            fi
            return 0
        fi

        # If saved fingerprint is empty, just record current state and stay disabled
        if [ -z "$SAVED_NET_FP" ]; then
            [ "$ENV_NET" != "offline" ] && write_fp "$net_fp" "$conf_sig"
            return 0
        fi

        # Real tracked network change while temporarily disabled in smart mode
        if [ "$net_fp" != "$SAVED_NET_FP" ]; then
            local detail
            detail="$(build_status_detail)"
            if [ "$FINAL_CORE" = "start" ]; then
                log_scene "network changed (${SAVED_NET_FP} -> ${net_fp}), auto-resuming from KSU disable"
                mkdir -p "${RUN_DIR}" 2>/dev/null || true
                : > "${AUTO_RESUME_FILE}" 2>/dev/null || true
                rm -f "${module_dir}/disable" "${PAUSED_FILE}" 2>/dev/null || true
                run_core_service start --detail "${detail}" || {
                    rm -f "${AUTO_RESUME_FILE}" 2>/dev/null || true
                    return 1
                }
                apply_groups_via_api
                is_core_running && type format_and_update_status >/dev/null 2>&1 && format_and_update_status "running" "${detail}"
                write_fp "$net_fp" "$conf_sig"
                (sleep 2; rm -f "${AUTO_RESUME_FILE}" 2>/dev/null || true) >/dev/null 2>&1 < /dev/null &
            else
                log_scene "network changed to paused target (${detail}), staying disabled"
                type format_and_update_status >/dev/null 2>&1 && format_and_update_status "disabled_smart" "${detail}"
                write_fp "$net_fp" "$conf_sig"
            fi
        fi
        return 0
    fi

    apply_final_state "$is_boot" 1
    [ "$ENV_NET" != "offline" ] && write_fp "$net_fp" "$conf_sig"
}

# ==================== Entry Point ====================

FORCE=0
IS_BOOT=0
INOTIFY_MODE=0
TRIGGER_SOURCE="manual"

case "$1" in
    --is-manual)
        SCENE_LOG_TO_FILE=0
        if eval_scene_yaml 0 && [ "$FINAL_MANUAL" -eq 1 ]; then
            exit 0
        fi
        exit 1
        ;;
    --snapshot-fp)
        SCENE_LOG_TO_FILE=0
        collect_env
        if [ "$ENV_NET" != "offline" ]; then
            write_fp "$(get_net_fp)" "$(get_conf_sig)"
        fi
        exit 0
        ;;
    --test)
        SCENE_LOG_TO_FILE=0
        shift
        if [ "$#" -gt 0 ]; then
            apply_test_overrides "$@"
        else
            collect_env
        fi
        print_test_report
        exit $?
        ;;
    --force)
        FORCE=1
        TRIGGER_SOURCE="force"
        ;;
    --boot)
        FORCE=1
        IS_BOOT=1
        TRIGGER_SOURCE="boot"
        ;;
    *)
        events="$1"
        monitor_dir="$2"
        monitor_file="$3"
        [ -n "$events" ] && [ -n "$monitor_dir" ] || exit 0
        INOTIFY_MODE=1

        if [ "$monitor_dir" = "${scripts_dir}" ]; then
            case "$monitor_file" in
                scene.yaml|coreproxy.conf)
                    case "$events" in
                        *w*|*y*)
                            FORCE=1
                            TRIGGER_SOURCE="config"
                            ;;
                        *) exit 0 ;;
                    esac
                    ;;
                *)
                    exit 0
                    ;;
            esac
        else
            case "$events" in
                *w*)
                    TRIGGER_SOURCE="net"
                    ;;
                *) exit 0 ;;
            esac
        fi
        ;;
esac

if [ "$TRIGGER_SOURCE" = "net" ] && is_yaml_manual_fast; then
    exit 0
fi

if ! acquire_lock; then
    : > "${PENDING_FILE}" 2>/dev/null || true
    exit 0
fi

if [ "$INOTIFY_MODE" -eq 1 ] && [ "$TRIGGER_SOURCE" = "net" ]; then
    debounce="${scene_debounce_sec:-1}"
    case "$debounce" in ''|*[!0-9]*) debounce=1 ;; esac
    [ "$debounce" -gt 0 ] && sleep "$debounce"
fi

loops=0
while [ "$loops" -lt 3 ]; do
    rm -f "${PENDING_FILE}" 2>/dev/null || true
    run_once "$FORCE" "$IS_BOOT" "$TRIGGER_SOURCE"
    [ -f "${PENDING_FILE}" ] || break
    FORCE=0
    IS_BOOT=0
    TRIGGER_SOURCE="net"
    sleep 1
    loops=$((loops + 1))
done

#!/system/bin/sh
# Return the best public global IPv6 address of Android's currently active default WAN interface:
# - On broadband Wi-Fi -> wlan0 public IPv6 (preferring stable non-temporary address)
# - On mobile 5G/4G    -> active cellular public IPv6 (e.g. rmnet_data2/rmnet_data3/ccmni0, never IMS rmnet_data0)
# - Always excludes TUN (meta), Hotspot AP (wlan2/softap), loopback, fe80::, ULA (fc/fd), deprecated/tentative

unset ASH_STANDALONE
IP_BIN="/system/bin/ip"
[ -x "$IP_BIN" ] || IP_BIN="$(command -v ip 2>/dev/null || echo ip)"

resolve_default_wan() {
    { "$IP_BIN" -6 rule show 2>/dev/null; "$IP_BIN" rule show 2>/dev/null; } | awk '
        BEGIN {
            while ((getline line < "/data/misc/net/rt_tables") > 0) {
                if (split(line, a) >= 2 && a[1] ~ /^[0-9]+$/) tbl[a[1]] = a[2]
            }
            close("/data/misc/net/rt_tables")
        }
        /^31000:/ {
            for (i = 1; i < NF; i++) {
                if ($i == "lookup") {
                    t = $(i + 1)
                    if (t in tbl) t = tbl[t]
                    if (t != "" && t != "dummy0" && t != "local" && t != "main" && t != "default") {
                        print t
                        exit
                    }
                }
            }
        }
    '
}

pick_best_ipv6() {
    local iface="$1"
    [ -n "$iface" ] || return 1
    "$IP_BIN" -6 addr show dev "$iface" scope global 2>/dev/null | awk '
        /inet6 / {
            if ($0 ~ /tentative|dadfailed|deprecated/) next
            addr = $2
            sub(/\/.*/, "", addr)
            low = tolower(addr)
            if (low !~ /^[23][0-9a-f]{0,3}:/) next
            if ($0 ~ /temporary/) {
                if (tmp_addr == "") tmp_addr = addr
            } else {
                if (stable_addr == "") stable_addr = addr
            }
        }
        END {
            if (stable_addr != "") { print stable_addr; exit 0 }
            if (tmp_addr != "")    { print tmp_addr; exit 0 }
            exit 1
        }
    '
}

wan_if="$(resolve_default_wan)"
if [ -n "$wan_if" ] && [ -d "/sys/class/net/${wan_if}" ]; then
    ip6="$(pick_best_ipv6 "$wan_if")"
    if [ -n "$ip6" ]; then
        if [ "${1:-}" = "--with-iface" ]; then
            printf '%s %s\n' "$wan_if" "$ip6"
        else
            printf '%s\n' "$ip6"
        fi
        exit 0
    fi
    exit 1
fi

# Fallback for older Android without pref 31000: inspect IPv6 default routes excluding TUN/IMS/Hotspot AP
local_devs="$("$IP_BIN" route show table local_network 2>/dev/null | awk '{for(i=1;i<NF;i++) if($i=="dev") printf "%s ", $(i+1)}')"
for cand in $("$IP_BIN" -6 route show table all 2>/dev/null | awk '
    /^default / {
        for (i = 1; i < NF; i++) {
            if ($i == "dev") {
                d = $(i + 1)
                if (d !~ /^(meta|tun|utun|dummy|lo|rmnet_data0|ap|swlan|softap|p2p)/ && !seen[d]++) print d
            }
        }
    }
'); do
    case " ${local_devs} " in
        *" ${cand} "*) continue ;;
    esac
    ip6="$(pick_best_ipv6 "$cand")"
    if [ -n "$ip6" ]; then
        if [ "${1:-}" = "--with-iface" ]; then
            printf '%s %s\n' "$cand" "$ip6"
        else
            printf '%s\n' "$ip6"
        fi
        exit 0
    fi
done
exit 1

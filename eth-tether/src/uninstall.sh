#!/system/bin/sh
# Stop Netlink monitor, inotifyd, and native Ethernet tethering cleanly on uninstall

export PATH="/data/adb/magisk:/data/adb/ksu/bin:/data/adb/ap/bin:$PATH:/system/bin"
MODDIR="${0%/*}"

[ -x "${MODDIR}/eth_tether.sh" ] && sh "${MODDIR}/eth_tether.sh" stop-monitor >/dev/null 2>&1 || true

for pid in $(pidof inotifyd 2>/dev/null); do
    if [ -r "/proc/${pid}/cmdline" ]; then
        cmdline="$(tr '\0' ' ' < "/proc/${pid}/cmdline" 2>/dev/null)"
        case "$cmdline" in
            *eth_tether/inotify.sh*) kill "$pid" 2>/dev/null || true ;;
        esac
    fi
done

[ -x "${MODDIR}/eth_tether.sh" ] && sh "${MODDIR}/eth_tether.sh" stop >/dev/null 2>&1 || true

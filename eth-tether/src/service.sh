#!/system/bin/sh
# Boot startup for native Ethernet Tethering (zero polling, pure Netlink + inotifyd)

export PATH="/data/adb/magisk:/data/adb/ksu/bin:/data/adb/ap/bin:$PATH:/system/bin"
MODDIR="${0%/*}"

# Clean any stale inotifyd for this module
for pid in $(pidof inotifyd 2>/dev/null); do
    if [ -r "/proc/${pid}/cmdline" ]; then
        cmdline="$(tr '\0' ' ' < "/proc/${pid}/cmdline" 2>/dev/null)"
        case "$cmdline" in
            *"${MODDIR}/inotify.sh"*) kill "$pid" 2>/dev/null || true ;;
        esac
    fi
done

# Watch KSU/Magisk disable toggle
inotifyd "${MODDIR}/inotify.sh" "${MODDIR}:dn" >/dev/null 2>&1 &

# Wait for boot + tethering binder service, then start Netlink monitor & initial check
(
    tries=0
    while [ "$(getprop sys.boot_completed 2>/dev/null)" != "1" ] && [ "$tries" -lt 120 ]; do
        sleep 1
        tries=$((tries + 1))
    done

    tries=0
    while [ "$tries" -lt 30 ]; do
        case "$(service check tethering 2>/dev/null)" in
            *found*) break ;;
        esac
        sleep 1
        tries=$((tries + 1))
    done

    unset ASH_STANDALONE
    /system/bin/sh "${MODDIR}/eth_tether.sh" monitor >/dev/null 2>&1 < /dev/null &
    sleep 1
    /system/bin/sh "${MODDIR}/eth_tether.sh" ensure >/dev/null 2>&1
) >/dev/null 2>&1 < /dev/null &

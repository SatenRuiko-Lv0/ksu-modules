#!/system/bin/sh
# Boot startup for DDNS-Go (FBE-safe wait, zero polling, clean inotifyd :dn)

unset ASH_STANDALONE
export PATH="/system/bin:/system/xbin:/data/adb/magisk:/data/adb/ksu/bin:/data/adb/ap/bin:$PATH"
MODDIR="${0%/*}"
cd / 2>/dev/null || true

# Clean any stale inotifyd for this module
for pid in $(pidof inotifyd 2>/dev/null); do
    if [ -r "/proc/${pid}/cmdline" ]; then
        cmdline="$(tr '\0' ' ' < "/proc/${pid}/cmdline" 2>/dev/null)"
        case "$cmdline" in
            *ddnsgo/inotify.sh*) kill "$pid" 2>/dev/null || true ;;
        esac
    fi
done

inotifyd "${MODDIR}/inotify.sh" "${MODDIR}:dn" >/dev/null 2>&1 &

(
    cd / 2>/dev/null || true
    tries=0
    while [ "$(getprop sys.boot_completed 2>/dev/null)" != "1" ] && [ "$tries" -lt 120 ]; do
        sleep 2
        tries=$((tries + 1))
    done

    # Wait for /data/media/0 (FBE user storage) to become readable so ddns-go loads user's real config
    tries=0
    while [ ! -d "/data/media/0/Android" ] && [ "$tries" -lt 60 ]; do
        sleep 2
        tries=$((tries + 1))
    done

    sleep 3
    /system/bin/sh "${MODDIR}/ddnsgo.sh" start >/dev/null 2>&1
) >/dev/null 2>&1 < /dev/null &

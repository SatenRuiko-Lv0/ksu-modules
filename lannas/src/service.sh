#!/system/bin/sh
unset ASH_STANDALONE
cd /

export PATH="/data/adb/magisk:/data/adb/ksu/bin:/data/adb/ap/bin:$PATH:/system/bin"
MODDIR="${0%/*}"

for pid in $(/system/bin/pidof inotifyd 2>/dev/null); do
    if [ -r "/proc/${pid}/cmdline" ]; then
        cmdline="$(tr '\0' ' ' < "/proc/${pid}/cmdline" 2>/dev/null)"
        case "$cmdline" in
            *"${MODDIR}/inotify.sh"*) kill "$pid" 2>/dev/null || true ;;
        esac
    fi
done

inotifyd "${MODDIR}/inotify.sh" "${MODDIR}:dn" >/dev/null 2>&1 &

(
    tries=0
    while [ "$(getprop sys.boot_completed 2>/dev/null)" != "1" ] && [ "$tries" -lt 120 ]; do
        sleep 1
        tries=$((tries + 1))
    done
    # Wait briefly for /storage/emulated/0 FUSE/sdcardfs mount
    tries=0
    while [ ! -d "/storage/emulated/0" ] && [ "$tries" -lt 30 ]; do
        sleep 1
        tries=$((tries + 1))
    done
    /system/bin/sh "${MODDIR}/lannas_ctl.sh" start
) >/dev/null 2>&1 &

#!/system/bin/sh
unset ASH_STANDALONE
cd /

MODDIR="${0%/*}"
/system/bin/sh "${MODDIR}/lannas_ctl.sh" stop 2>/dev/null || true
pkill -x lannas 2>/dev/null || true
for pid in $(/system/bin/pidof inotifyd 2>/dev/null); do
    if [ -r "/proc/${pid}/cmdline" ]; then
        cmdline="$(tr '\0' ' ' < "/proc/${pid}/cmdline" 2>/dev/null)"
        case "$cmdline" in
            *"${MODDIR}/inotify.sh"*) kill "$pid" 2>/dev/null || true ;;
        esac
    fi
done
rm -rf /data/adb/lannas 2>/dev/null || true

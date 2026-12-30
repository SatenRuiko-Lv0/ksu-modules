#!/system/bin/sh
# Cleanly stop DDNS-Go & inotifyd on uninstall (user config /data/media/0/.ddns_go_config.yaml is preserved)

unset ASH_STANDALONE
export PATH="/system/bin:/system/xbin:/data/adb/magisk:/data/adb/ksu/bin:/data/adb/ap/bin:$PATH"
MODDIR="${0%/*}"

for pid in $(pidof inotifyd 2>/dev/null); do
    if [ -r "/proc/${pid}/cmdline" ]; then
        cmdline="$(tr '\0' ' ' < "/proc/${pid}/cmdline" 2>/dev/null)"
        case "$cmdline" in
            *ddnsgo/inotify.sh*) kill "$pid" 2>/dev/null || true ;;
        esac
    fi
done

[ -x "${MODDIR}/ddnsgo.sh" ] && /system/bin/sh "${MODDIR}/ddnsgo.sh" stop >/dev/null 2>&1 || true
rm -f /data/ddns-go.log /data/ddns-go.pid 2>/dev/null || true

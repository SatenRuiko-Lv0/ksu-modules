#!/system/bin/sh
# Live KSU/Magisk module enable/disable handler (inotifyd :dn)

unset ASH_STANDALONE
MODDIR="${0%/*}"
events="$1"
monitor_dir="$2"
monitor_file="$3"

[ "$monitor_file" = "disable" ] || exit 0
case "$events" in
    *d*|*n*) ;;
    *) exit 0 ;;
esac

if [ -f "${MODDIR}/disable" ]; then
    /system/bin/sh "${MODDIR}/ddnsgo.sh" stop >/dev/null 2>&1 < /dev/null &
else
    /system/bin/sh "${MODDIR}/ddnsgo.sh" start >/dev/null 2>&1 < /dev/null &
fi

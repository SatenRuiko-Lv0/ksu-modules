#!/system/bin/sh
unset ASH_STANDALONE
cd /

MODDIR="${0%/*}"
CTL="${MODDIR}/tg_guard_ctl.sh"
EVENTS="$1"
FILE="$3"

[ "$FILE" = "disable" ] || exit 0

case "$EVENTS" in
    *n*)
        /system/bin/sh "$CTL" stop
        ;;
    *d*)
        /system/bin/sh "$CTL" start
        ;;
esac

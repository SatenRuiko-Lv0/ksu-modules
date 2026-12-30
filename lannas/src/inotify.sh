#!/system/bin/sh
unset ASH_STANDALONE
cd /

MODDIR="${0%/*}"
EVENT="$1"
FILE="$3"

[ "$FILE" = "disable" ] || exit 0
case "$EVENT" in
    n) /system/bin/sh "${MODDIR}/lannas_ctl.sh" stop ;;
    d) /system/bin/sh "${MODDIR}/lannas_ctl.sh" start ;;
esac

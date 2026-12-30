#!/system/bin/sh
if [ -r /dev/lite_batt.lock ]; then
    PID="$(cat /dev/lite_batt.lock 2>/dev/null)"
    [ -n "$PID" ] && kill -TERM "$PID" 2>/dev/null || true
    sleep 1
fi
dumpsys battery reset >/dev/null 2>&1 || true
rm -f /dev/lite_batt.lock /dev/lite_batt.status /dev/lite_batt.status.tmp

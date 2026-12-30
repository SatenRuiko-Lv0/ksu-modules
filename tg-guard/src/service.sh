#!/system/bin/sh
unset ASH_STANDALONE
cd /

export PATH="/data/adb/magisk:/data/adb/ksu/bin:/data/adb/ap/bin:$PATH:/system/bin"
MODDIR="${0%/*}"
CTL="${MODDIR}/tg_guard_ctl.sh"

# Ensure single inotifyd watching module disable toggle (zero polling)
if ! /system/bin/ps -ef 2>/dev/null | grep -F "inotifyd ${MODDIR}/inotify.sh" | grep -qv grep; then
    INOTIFY_BIN="$(command -v inotifyd 2>/dev/null || true)"
    [ -z "$INOTIFY_BIN" ] && [ -x /data/adb/ksu/bin/busybox ] && INOTIFY_BIN="/data/adb/ksu/bin/busybox inotifyd"
    [ -z "$INOTIFY_BIN" ] && [ -x /data/adb/magisk/busybox ] && INOTIFY_BIN="/data/adb/magisk/busybox inotifyd"
    if [ -n "$INOTIFY_BIN" ]; then
        nohup $INOTIFY_BIN "${MODDIR}/inotify.sh" "${MODDIR}:dn" >/dev/null 2>&1 < /dev/null &
    fi
fi

# Non-blocking boot wait so KernelSU never stalls other module service.sh scripts
(
    i=0
    while [ "$(getprop sys.boot_completed 2>/dev/null)" != "1" ] && [ "$i" -lt 90 ]; do
        sleep 2
        i=$((i + 1))
    done
    sleep 3
    /system/bin/sh "$CTL" start
) >/dev/null 2>&1 < /dev/null &

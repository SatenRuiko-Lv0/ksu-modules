#!/system/bin/sh
unset ASH_STANDALONE
cd /

DATA_DIR="/data/adb/v6punch"
for p in $(/system/bin/pidof v6punch 2>/dev/null); do
    kill "$p" 2>/dev/null || true
done
for p in $(/system/bin/ps -ef 2>/dev/null | grep -F "v6punch/inotify.sh" | grep -v grep | awk '{print $2}'); do
    kill "$p" 2>/dev/null || true
done
rm -f "${DATA_DIR}/v6punch.pid" 2>/dev/null || true

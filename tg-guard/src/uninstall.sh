#!/system/bin/sh
unset ASH_STANDALONE
cd /

DATA_DIR="/data/adb/tg_guard"
for p in $(/system/bin/pidof tg_guard 2>/dev/null); do
    kill "$p" 2>/dev/null || true
done
for p in $(/system/bin/ps -ef 2>/dev/null | grep -F "tg_guard/inotify.sh" | grep -v grep | awk '{print $2}'); do
    kill "$p" 2>/dev/null || true
done
rm -f "${DATA_DIR}/tg_guard.pid" 2>/dev/null || true
for bin in /system/bin/iptables /system/bin/ip6tables; do
    [ -x "$bin" ] || continue
    "$bin" -w 3 -S INPUT 2>/dev/null | grep -F " -j TG_GUARD_ADB" | while read -r rule; do
        "$bin" -w 3 -D ${rule#-A } 2>/dev/null || true
    done
    "$bin" -w 3 -F TG_GUARD_ADB 2>/dev/null || true
    "$bin" -w 3 -X TG_GUARD_ADB 2>/dev/null || true
done
# Keep /data/adb/tg_guard/config.yaml intact unless user manually removes it

#!/system/bin/sh

export PATH="/data/adb/magisk:/data/adb/ksu/bin:/data/adb/ap/bin:$PATH:/data/data/com.termux/files/usr/bin"

module_dir="/data/adb/modules/coreproxy"
[ -d "/data/adb/lite_modules/coreproxy" ] && magisk -v 2>/dev/null | grep -q "lite" && module_dir="/data/adb/lite_modules/coreproxy"

scripts_dir="/data/adb/coreproxy/scripts"
run_dir="/data/adb/coreproxy/run"

mkdir -p "${run_dir}" 2>/dev/null || true

# Clean any stale coreproxy inotifyd listeners before starting fresh ones
for pid in $(pidof inotifyd 2>/dev/null); do
    if [ -r "/proc/${pid}/cmdline" ]; then
        cmdline="$(tr '\0' ' ' < "/proc/${pid}/cmdline" 2>/dev/null)"
        case "${cmdline}" in
            *coreproxy.inotify*|*coreproxy/scripts/scene.sh*)
                kill "${pid}" 2>/dev/null || true
                ;;
        esac
    fi
done

# 1. Watch module enable/disable (create/delete `disable` only — zero CPU when idle)
inotifyd "${scripts_dir}/coreproxy.inotify" "${module_dir}:dn" >/dev/null 2>&1 &

# 2. Watch scene.yaml / coreproxy.conf edits for immediate live reload
inotifyd "${scripts_dir}/scene.sh" "${scripts_dir}:wy" >/dev/null 2>&1 &

# 3. Boot / soft-reboot startup first, then arm network routing table listener (avoid startup race)
(
    until [ "$(getprop sys.boot_completed 2>/dev/null)" = "1" ]; do
        sleep 2
    done
    "${scripts_dir}/start.sh"
    while [ ! -f /data/misc/net/rt_tables ]; do
        sleep 3
    done
    inotifyd "${scripts_dir}/scene.sh" /data/misc/net/rt_tables:w >/dev/null 2>&1 &
) >/dev/null 2>&1 &

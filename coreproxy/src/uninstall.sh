#!/system/bin/sh

export PATH="/data/adb/magisk:/data/adb/ksu/bin:/data/adb/ap/bin:$PATH:/data/data/com.termux/files/usr/bin"

# Stop coreproxy inotifyd listeners first so no event fires during teardown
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

# Stop running core and clean up TUN rules cleanly
if [ -x /data/adb/coreproxy/scripts/coreproxy.service ]; then
    /data/adb/coreproxy/scripts/coreproxy.service stop --reason disabled >/dev/null 2>&1 || true
fi

# Clear KernelSU dynamic description override if supported
if [ -x /data/adb/ksud ]; then
    KSU_MODULE="coreproxy" /data/adb/ksud module config delete --temp override.description >/dev/null 2>&1 || true
fi

# Restore Android tethering hardware offload & kernel BPF offload back to factory default (enabled)
settings_bin="$(command -v settings 2>/dev/null || true)"
[ -z "$settings_bin" ] && [ -x /system/bin/settings ] && settings_bin="/system/bin/settings"
if [ -n "$settings_bin" ]; then
    "$settings_bin" delete global tether_offload_disabled >/dev/null 2>&1 || true
fi

dc_bin="$(command -v device_config 2>/dev/null || true)"
[ -z "$dc_bin" ] && [ -x /system/bin/device_config ] && dc_bin="/system/bin/device_config"
if [ -n "$dc_bin" ]; then
    "$dc_bin" clear_override connectivity override_tether_enable_bpf_offload >/dev/null 2>&1 || true
    "$dc_bin" delete connectivity override_tether_enable_bpf_offload >/dev/null 2>&1 || true
fi

rm -f /dev/.coreproxy_last_desc /data/adb/coreproxy/run/.last_desc /data/adb/coreproxy/run/.tether_offload_orig /data/adb/coreproxy/run/.bpf_offload_orig 2>/dev/null || true
rm -f /data/adb/service.d/coreproxy_service.sh /data/adb/ksu/service.d/coreproxy_service.sh

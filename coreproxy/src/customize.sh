#!/sbin/sh

SKIPUNZIP=1
ASH_STANDALONE=1

if [ "$BOOTMODE" != true ]; then
    abort "Error: Please install in Magisk Manager, KernelSU Manager or APatch"
fi

if [ "$KSU" = true ] && [ "$KSU_VER_CODE" -lt 10670 ]; then
    abort "Error: Please update your KernelSU"
fi

if [ "$KSU" = true ] && [ "$KSU_VER_CODE" -lt 10683 ]; then
    service_dir="/data/adb/ksu/service.d"
else
    service_dir="/data/adb/service.d"
fi

mkdir -p "$service_dir"

unzip -qo "${ZIPFILE}" -x 'META-INF/*' -d "$MODPATH"

DATA_DIR="/data/adb/coreproxy"

if [ -d "$DATA_DIR" ]; then
    ui_print "- Existing ${DATA_DIR} detected, upgrading CoreProxy..."
    mkdir -p "${DATA_DIR}/scripts" "${DATA_DIR}/backup"

    # Timestamped backup of user configs (keep latest 3), including legacy scene.conf if present
    if [ -f "${DATA_DIR}/scripts/coreproxy.conf" ] || [ -f "${DATA_DIR}/scripts/scene.yaml" ] || [ -f "${DATA_DIR}/scripts/scene.conf" ]; then
        bak_dir="${DATA_DIR}/backup/$(date +%Y%m%d_%H%M%S)"
        mkdir -p "$bak_dir"
        [ -f "${DATA_DIR}/scripts/coreproxy.conf" ] && cp -f "${DATA_DIR}/scripts/coreproxy.conf" "$bak_dir/"
        [ -f "${DATA_DIR}/scripts/scene.yaml" ] && cp -f "${DATA_DIR}/scripts/scene.yaml" "$bak_dir/"
        [ -f "${DATA_DIR}/scripts/scene.conf" ] && cp -f "${DATA_DIR}/scripts/scene.conf" "$bak_dir/"
        ui_print "- Backed up configs to ${bak_dir}"

        bak_count=0
        for old_bak in $(ls -1dt "${DATA_DIR}/backup/"*/ 2>/dev/null); do
            [ -d "$old_bak" ] || continue
            bak_count=$((bak_count + 1))
            if [ "$bak_count" -gt 3 ]; then
                rm -rf "$old_bak"
            fi
        done
    fi

    # Keep user configs (no *.example clutter); clean up any stale *.example files
    rm -f "${DATA_DIR}/scripts/coreproxy.conf.example" "${DATA_DIR}/scripts/scene.yaml.example"
    if [ -f "${DATA_DIR}/scripts/coreproxy.conf" ]; then
        if ! grep -q '^disable_tether_offload=' "${DATA_DIR}/scripts/coreproxy.conf" 2>/dev/null; then
            printf '\n# 启用热点转发时，自动关闭安卓热点硬件加速 (HAL) 与内核 BPF 卸载（防止下挂设备 IPv6 绕过 TUN；卸载模块自动还原）\ndisable_tether_offload="true"\n' >> "${DATA_DIR}/scripts/coreproxy.conf"
        fi
        if ! grep -q '^go_memlimit=' "${DATA_DIR}/scripts/coreproxy.conf" 2>/dev/null; then
            printf '\n# Go 核心软内存上限（保持默认 GOGC=100 平时零额外 GC，仅在堆逼近红线时收紧回收防飙高；留空 "" 禁用）\ngo_memlimit="80MiB"\n' >> "${DATA_DIR}/scripts/coreproxy.conf"
        fi
        ui_print "- Kept coreproxy.conf"
    else
        cp -f "$MODPATH/coreproxy/scripts/coreproxy.conf" "${DATA_DIR}/scripts/coreproxy.conf"
    fi

    if [ -f "${DATA_DIR}/scripts/scene.yaml" ]; then
        ui_print "- Kept scene.yaml"
    else
        cp -f "$MODPATH/coreproxy/scripts/scene.yaml" "${DATA_DIR}/scripts/scene.yaml"
        if [ -f "${DATA_DIR}/scripts/scene.conf" ]; then
            ui_print "- Installed new scene.yaml (legacy scene.conf backed up in backup/)"
        fi
    fi

    # Update executable runtime scripts
    for s in coreproxy.service coreproxy.inotify scene.sh status.sh start.sh; do
        if [ -f "$MODPATH/coreproxy/scripts/${s}" ]; then
            cp -f "$MODPATH/coreproxy/scripts/${s}" "${DATA_DIR}/scripts/${s}"
        fi
    done

    # Atomically update bundled core binaries (avoid ETXTBSY while running)
    if [ -d "$MODPATH/coreproxy/bin" ]; then
        mkdir -p "${DATA_DIR}/bin"
        for b in "$MODPATH/coreproxy/bin/"*; do
            [ -f "$b" ] || continue
            bname="$(basename "$b")"
            cp -f "$b" "${DATA_DIR}/bin/${bname}.new"
            chmod 0700 "${DATA_DIR}/bin/${bname}.new"
            mv -f "${DATA_DIR}/bin/${bname}.new" "${DATA_DIR}/bin/${bname}"
            ui_print "- Updated core binary: ${bname}"
        done
    fi

    # Preserve existing core root directories untouched on upgrade (mihomo / sing-box / xray)
    # Only install a bundled core directory if it does not yet exist on the device.
    for core_dir in mihomo sing-box xray; do
        if [ -d "$MODPATH/coreproxy/${core_dir}" ]; then
            if [ -d "${DATA_DIR}/${core_dir}" ]; then
                ui_print "- Preserving existing ${core_dir}/ directory (untouched)"
            else
                cp -rf "$MODPATH/coreproxy/${core_dir}" "${DATA_DIR}/${core_dir}"
                [ -f "${DATA_DIR}/${core_dir}/ip.sh" ] && set_perm "${DATA_DIR}/${core_dir}/ip.sh" 0 0 0700
                ui_print "- Installed ${core_dir}/ directory"
            fi
        fi
    done

    rm -rf "$MODPATH/coreproxy"
else
    mv "$MODPATH/coreproxy" "$DATA_DIR"
    [ -f "${DATA_DIR}/mihomo/ip.sh" ] && set_perm "${DATA_DIR}/mihomo/ip.sh" 0 0 0700
    ui_print "- Fresh installed ${DATA_DIR}"
fi

# Adjust display name per manager
if [ "$KSU" = true ]; then
    sed -i 's/^name=CoreProxy$/name=CoreProxy (KSU)/' "$MODPATH/module.prop"
elif [ "$APATCH" = true ]; then
    sed -i 's/^name=CoreProxy$/name=CoreProxy (APatch)/' "$MODPATH/module.prop"
fi

# Ensure runtime directories and log subdirectories exist (on-demand for backup / unused cores)
mkdir -p "${DATA_DIR}/bin" "${DATA_DIR}/run"
for core_dir in mihomo sing-box xray; do
    [ -d "${DATA_DIR}/${core_dir}" ] && mkdir -p "${DATA_DIR}/${core_dir}/log"
done

mv -f "$MODPATH/coreproxy_service.sh" "$service_dir/coreproxy_service.sh"
rm -f "$MODPATH/customize.sh"

# Clean permissions
set_perm_recursive "$MODPATH" 0 0 0755 0644
set_perm "$MODPATH/action.sh" 0 0 0755
set_perm "$MODPATH/uninstall.sh" 0 0 0755
set_perm "$service_dir/coreproxy_service.sh" 0 0 0700

set_perm_recursive "${DATA_DIR}/scripts" 0 0 0755 0700
set_perm "${DATA_DIR}/scripts/coreproxy.conf" 0 0 0644
set_perm "${DATA_DIR}/scripts/scene.yaml" 0 0 0644
set_perm_recursive "${DATA_DIR}/bin" 0 0 0755 0700

# Seed netd/auto-route baseline when upgrading while core is already running (detects subsequent soft reboot)
[ -x "${DATA_DIR}/scripts/coreproxy.service" ] && "${DATA_DIR}/scripts/coreproxy.service" seed-baseline >/dev/null 2>&1 || true

# Restart coreproxy inotifyd listeners immediately (no reboot required)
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

live_mod_dir="/data/adb/modules/coreproxy"
[ -d "/data/adb/lite_modules/coreproxy" ] && magisk -v 2>/dev/null | grep -q "lite" && live_mod_dir="/data/adb/lite_modules/coreproxy"
[ -d "$live_mod_dir" ] || live_mod_dir="$MODPATH"

inotifyd "${DATA_DIR}/scripts/coreproxy.inotify" "$live_mod_dir:dn" >/dev/null 2>&1 &
inotifyd "${DATA_DIR}/scripts/scene.sh" "${DATA_DIR}/scripts:wy" >/dev/null 2>&1 &
if [ -f /data/misc/net/rt_tables ]; then
    inotifyd "${DATA_DIR}/scripts/scene.sh" "/data/misc/net/rt_tables:w" >/dev/null 2>&1 &
fi

rm -f "${DATA_DIR}/run/.tether_offload_orig" "${DATA_DIR}/run/.bpf_offload_orig" 2>/dev/null || true

(
    [ -f "${DATA_DIR}/scripts/coreproxy.conf" ] && . "${DATA_DIR}/scripts/coreproxy.conf"
    if [ "${enable_tun_forward:-true}" = "true" ] && [ "${disable_tether_offload:-true}" = "true" ]; then
        settings_bin="$(command -v settings 2>/dev/null || true)"
        [ -z "$settings_bin" ] && [ -x /system/bin/settings ] && settings_bin="/system/bin/settings"
        if [ -n "$settings_bin" ]; then
            cur="$("$settings_bin" get global tether_offload_disabled 2>/dev/null | tr -d ' \r\n')"
            if [ "$cur" != "1" ]; then
                if "$settings_bin" put global tether_offload_disabled 1 >/dev/null 2>&1; then
                    ui_print "- Disabled tethering HAL offload (tether_offload_disabled=1)"
                fi
            fi
        fi

        dc_bin="$(command -v device_config 2>/dev/null || true)"
        [ -z "$dc_bin" ] && [ -x /system/bin/device_config ] && dc_bin="/system/bin/device_config"
        if [ -n "$dc_bin" ]; then
            bpf_changed=0
            cur="$("$dc_bin" get connectivity override_tether_enable_bpf_offload 2>/dev/null | tr -d ' \r\n')"
            if [ "$cur" != "false" ]; then
                if "$dc_bin" put connectivity override_tether_enable_bpf_offload false >/dev/null 2>&1; then
                    bpf_changed=1
                    ui_print "- Disabled kernel BPF tethering offload (connectivity override)"
                fi
            fi
            bpf_live="$(dumpsys tethering 2>/dev/null | awk '/mIsBpfEnabled:/{print $2; exit}' | tr -d '\r\n')"
            if [ "$bpf_live" = "true" ] || { [ "$bpf_changed" -eq 1 ] && [ "$bpf_live" != "false" ]; }; then
                ui_print "- Note: reboot once to fully deactivate hotspot BPF offload"
            fi
        fi
    fi
)

ui_print "- CoreProxy v1.0 installed successfully!"
ui_print "- Data dir: ${DATA_DIR}"
ui_print "- Tip: edit ${DATA_DIR}/scripts/scene.yaml (live reload on save)"

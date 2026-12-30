#!/system/bin/sh

export PATH="/data/adb/magisk:/data/adb/ksu/bin:/data/adb/ap/bin:$PATH:/data/data/com.termux/files/usr/bin"

module_dir="/data/adb/modules/coreproxy"
[ -d "/data/adb/lite_modules/coreproxy" ] && magisk -v 2>/dev/null | grep -q "lite" && module_dir="/data/adb/lite_modules/coreproxy"

scripts=$(realpath "$0")
scripts_dir=$(dirname "${scripts}")

[ -f "${scripts_dir}/coreproxy.conf" ] && . "${scripts_dir}/coreproxy.conf"
base_dir="${base_dir:-/data/adb/coreproxy}"
run_path="${run_path:-${base_dir}/run}"
core_name="${core_name:-mihomo}"
pid_file="${pid_file:-${run_path}/${core_name}.pid}"

[ -f "${scripts_dir}/status.sh" ] && . "${scripts_dir}/status.sh"

wait_until_login() {
    local test_file="/sdcard/Android/.COREPROXY_TEST"
    local tries=0
    while [ "$tries" -lt 120 ]; do
        if ( : > "$test_file" ) 2>/dev/null && [ -f "$test_file" ]; then
            rm -f "$test_file" 2>/dev/null || true
            break
        fi
        tries=$((tries + 1))
        sleep 1
    done

    tries=0
    while [ ! -f "/data/system/packages.xml" ] && [ "$tries" -lt 60 ]; do
        tries=$((tries + 1))
        sleep 1
    done
}

wait_for_netd_ready() {
    local tries=0
    local npid="" svc_out="" conn_ok=0 boot_ok=0 rules_ok=0
    local has_getprop=0 has_service=0

    command -v getprop >/dev/null 2>&1 && has_getprop=1
    command -v service >/dev/null 2>&1 && has_service=1

    # On soft reboot (userspace reboot), /sdcard is already decrypted so wait_until_login
    # returns instantly while netd & ConnectivityService are still restarting and flushing ip rules.
    while [ "$tries" -lt 45 ]; do
        boot_ok=1
        if [ "$has_getprop" -eq 1 ]; then
            [ "$(getprop sys.boot_completed 2>/dev/null | tr -d '\r\n')" = "1" ] || boot_ok=0
        fi

        npid="$(pidof netd 2>/dev/null | awk '{print $1}')"
        [ -z "$npid" ] && command -v busybox >/dev/null 2>&1 && npid="$(busybox pidof netd 2>/dev/null | awk '{print $1}')"

        rules_ok=0
        if [ -n "$npid" ] && ip rule show 2>/dev/null | grep -qE '^1[0-9]{4}:.*local_network|^32000:'; then
            rules_ok=1
        fi

        conn_ok=1
        if [ "$has_service" -eq 1 ]; then
            svc_out="$(service check connectivity 2>/dev/null || true)"
            case "$svc_out" in
                *"not found"*) conn_ok=0 ;;
                *"found"*)     conn_ok=1 ;;
                *)             conn_ok=0 ;;
            esac
        fi

        if [ "$boot_ok" -eq 1 ] && [ "$rules_ok" -eq 1 ] && [ "$conn_ok" -eq 1 ]; then
            sleep 1
            break
        fi
        tries=$((tries + 1))
        sleep 1
    done
}

wait_until_login
wait_for_netd_ready

mkdir -p "${run_path}" 2>/dev/null || true
[ -f "${run_path}/run.log" ] && mv -f "${run_path}/run.log" "${run_path}/run.log.bak" 2>/dev/null || true

# On soft reboot, a pre-reboot core process can survive while netd restarts and wipes all ip rules
# (including the core's own auto-route rules 9000/9001/9010). Stop any surviving core before fresh start.
if [ -x "${scripts_dir}/coreproxy.service" ] && "${scripts_dir}/coreproxy.service" status >/dev/null 2>&1; then
    printf '%s [Boot]: surviving %s detected after soft reboot, stopping stale instance to rebuild routing.\n' \
        "$(TZ=Asia/Shanghai date '+%Y-%m-%d %H:%M:%S' 2>/dev/null || date)" "${core_name}" >> "${run_path}/run.log" 2>&1
    "${scripts_dir}/coreproxy.service" stop --reason stopped >> "${run_path}/run.log" 2>&1
    sleep 1
fi

rm -f "${pid_file}" "${run_path}/.scene_fingerprint" "${run_path}/.scene_paused" "${run_path}/.auto_resuming" \
    "${run_path}/.netd.pid" "${run_path}/.core_has_autoroute" "${run_path}/.last_desc" "/dev/.coreproxy_last_desc" 2>/dev/null || true

# Ensure tether offload / BPF sticky override is always set on boot even if scene starts paused
if [ -x "${scripts_dir}/coreproxy.service" ]; then
    "${scripts_dir}/coreproxy.service" ensure-offload >> "${run_path}/run.log" 2>&1 || true
fi

is_manual=0
if [ -f "${scripts_dir}/scene.yaml" ] && [ -x "${scripts_dir}/scene.sh" ]; then
    "${scripts_dir}/scene.sh" --is-manual >/dev/null 2>&1 && is_manual=1
fi

if [ -f "${module_dir}/disable" ]; then
    if [ "$is_manual" -eq 1 ]; then
        type format_and_update_status >/dev/null 2>&1 && format_and_update_status "manual" ""
    elif [ -f "${scripts_dir}/scene.yaml" ] && [ -x "${scripts_dir}/scene.sh" ]; then
        "${scripts_dir}/scene.sh" --snapshot-fp >/dev/null 2>&1 || true
        type format_and_update_status >/dev/null 2>&1 && format_and_update_status "disabled_smart" ""
    else
        type format_and_update_status >/dev/null 2>&1 && format_and_update_status "disabled" ""
    fi
    exit 0
fi

if [ "$is_manual" -eq 1 ]; then
    "${scripts_dir}/coreproxy.service" start --respect-disable >> "${run_path}/run.log" 2>&1
    type format_and_update_status >/dev/null 2>&1 && format_and_update_status "manual" ""
elif [ -f "${scripts_dir}/scene.yaml" ] && [ -x "${scripts_dir}/scene.sh" ]; then
    "${scripts_dir}/scene.sh" --boot >> "${run_path}/run.log" 2>&1
else
    "${scripts_dir}/coreproxy.service" start --respect-disable >> "${run_path}/run.log" 2>&1
fi

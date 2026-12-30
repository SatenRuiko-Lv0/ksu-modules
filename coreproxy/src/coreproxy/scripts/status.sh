#!/system/bin/sh
# CoreProxy dynamic module card status updater (KSU override.description / Magisk fallback)

export PATH="/data/adb/magisk:/data/adb/ksu/bin:/data/adb/ap/bin:$PATH:/data/data/com.termux/files/usr/bin"

resolve_module_dir() {
    if [ -d "/data/adb/lite_modules/coreproxy" ] && magisk -v 2>/dev/null | grep -q "lite"; then
        printf '%s' "/data/adb/lite_modules/coreproxy"
    else
        printf '%s' "/data/adb/modules/coreproxy"
    fi
}

find_ksud() {
    if [ -x "/data/adb/ksud" ]; then
        printf '%s' "/data/adb/ksud"
        return 0
    fi
    if command -v ksud >/dev/null 2>&1; then
        command -v ksud
        return 0
    fi
    return 1
}

update_module_desc() {
    local desc="$1"
    local run_dir="${run_path:-/data/adb/coreproxy/run}"
    local mod_dir
    local last_file="/dev/.coreproxy_last_desc"
    local ksud_bin=""
    local tmp_prop="${run_dir}/.module.prop.tmp"

    [ -n "$desc" ] || return 0
    mkdir -p "$run_dir" 2>/dev/null || true

    # Avoid unnecessary writes / ksud invocations when description is unchanged in this boot
    if [ -f "$last_file" ] && [ "$(cat "$last_file" 2>/dev/null)" = "$desc" ]; then
        return 0
    fi

    # Prefer KernelSU native temporary override (zero mutation to module.prop, auto-clears on reboot)
    if ksud_bin="$(find_ksud)"; then
        if KSU_MODULE="coreproxy" "$ksud_bin" module config set --temp override.description "$desc" >/dev/null 2>&1; then
            printf '%s' "$desc" > "$last_file" 2>/dev/null || true
            return 0
        fi
    fi

    # Fallback for older KSU / Magisk / APatch: in-place write to module.prop
    # Using `cat tmp > module.prop` keeps inode intact and never emits d/n events to coreproxy.inotify
    mod_dir="$(resolve_module_dir)"
    if [ -f "${mod_dir}/module.prop" ]; then
        if NEW_DESC="$desc" awk '
            BEGIN { d = ENVIRON["NEW_DESC"]; done = 0 }
            /^description=/ { print "description=" d; done = 1; next }
            { print }
            END { if (!done) print "description=" d }
        ' "${mod_dir}/module.prop" > "$tmp_prop" 2>/dev/null \
            && cat "$tmp_prop" > "${mod_dir}/module.prop" 2>/dev/null; then
            printf '%s' "$desc" > "$last_file" 2>/dev/null || true
        fi
        rm -f "$tmp_prop" 2>/dev/null || true
    fi
}

get_core_pid_for_status() {
    local name="${core_name:-mihomo}"
    local rdir="${run_path:-/data/adb/coreproxy/run}"
    local pfile="${pid_file:-${rdir}/${name}.pid}"
    local pid=""

    if [ -f "$pfile" ]; then
        pid="$(cat "$pfile" 2>/dev/null | tr -d ' \r\n')"
        if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
            printf '%s' "$pid"
            return 0
        fi
    fi

    if command -v pidof >/dev/null 2>&1; then
        pid="$(pidof "$name" 2>/dev/null | awk '{print $1}')"
    elif command -v busybox >/dev/null 2>&1; then
        pid="$(busybox pidof "$name" 2>/dev/null | awk '{print $1}')"
    fi

    if [ -n "$pid" ]; then
        printf '%s' "$pid"
        return 0
    fi
    return 1
}

format_and_update_status() {
    local state="$1"
    local detail="$2"
    local name="${core_name:-mihomo}"
    local tdev="${tun_device:-meta}"
    local tun_warn=""
    local desc=""

    case "$state" in
        running)
            if [ -n "$tdev" ] && { [ "${enable_tun_rules:-false}" = "true" ] || [ "${enable_tun_forward:-false}" = "true" ]; }; then
                ip link show "$tdev" >/dev/null 2>&1 || tun_warn=" · TUN未就绪"
            fi
            if [ -n "$detail" ]; then
                desc="🟢 ${name} · ${detail}${tun_warn}"
            else
                desc="🟢 ${name} · 运行中${tun_warn}"
            fi
            ;;
        paused)
            desc="⏸ ${name} · ${detail:-场景暂停}"
            ;;
        manual)
            if get_core_pid_for_status >/dev/null 2>&1; then
                desc="🛠 ${name} · 手动运行中"
            else
                desc="🛠 ${name} · 手动已停止"
            fi
            ;;
        disabled_smart)
            desc="⚪ ${name} · 暂关（切网恢复）"
            ;;
        disabled|stopped)
            desc="⚪ ${name} · 已停止"
            ;;
        yaml_error)
            desc="⚠️ ${name} · ${detail:-配置有误}"
            ;;
        failed)
            if [ -n "$detail" ]; then
                desc="🔴 ${name} · 启动失败（${detail}）"
            else
                desc="🔴 ${name} · 启动失败"
            fi
            ;;
        *)
            desc="${state}"
            [ -n "$detail" ] && desc="${desc} · ${detail}"
            ;;
    esac

    update_module_desc "$desc"
}

# Support direct CLI invocation: status.sh <state> [detail]  or  status.sh --raw <text>
case "$0" in
    *status.sh)
        _status_self="$(realpath "$0" 2>/dev/null || echo "$0")"
        _status_dir="$(dirname "$_status_self")"
        if [ -f "${_status_dir}/coreproxy.conf" ] && [ -z "${core_name:-}" ]; then
            . "${_status_dir}/coreproxy.conf"
        fi
        if [ "$1" = "--raw" ]; then
            shift
            update_module_desc "$*"
        elif [ -n "$1" ]; then
            _st="$1"
            shift
            format_and_update_status "$_st" "$*"
        else
            if get_core_pid_for_status >/dev/null 2>&1; then
                format_and_update_status "running" ""
            else
                format_and_update_status "stopped" ""
            fi
        fi
        ;;
esac

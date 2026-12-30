#!/system/bin/sh
# System Tweaks cross-device installer (KSU magic_mount_rs / APatch / Magisk)
SKIPUNZIP=0

ui_print "========================================"
ui_print "  System Tweaks (KSU Cross-Device)"
ui_print "========================================"

# 1. Preserve existing user config on upgrade
OLD_CFG="/data/adb/modules/sys_tweaks/config.conf"
if [ -f "$OLD_CFG" ]; then
    cp -f "$OLD_CFG" "$MODPATH/config.conf"
    ui_print "- Preserved existing config.conf"
fi

USE_MMRS=false
MM_CFG="/data/adb/magic_mount/config.toml"
[ -f "$MM_CFG" ] && USE_MMRS=true

add_mmrs_partition() {
    local part="$1"
    [ -f "$MM_CFG" ] || return 0
    grep -qE "^partitions[[:space:]]*=.*\"${part}\"" "$MM_CFG" && return 0
    if grep -qE '^partitions[[:space:]]*=[[:space:]]*\[\]' "$MM_CFG"; then
        sed -i "s|^partitions[[:space:]]*=[[:space:]]*\[\]|partitions = [\"${part}\"]|" "$MM_CFG"
    elif grep -qE '^partitions[[:space:]]*=.*\]' "$MM_CFG"; then
        sed -i "s|^\(partitions[[:space:]]*=.*\)\]|\1, \"${part}\"]|" "$MM_CFG"
    else
        printf 'partitions = ["%s"]\n' "$part" >> "$MM_CFG"
    fi
    ui_print "- Added '${part}' to magic_mount_rs partitions"
}

NEED_FALLBACK_BIND=false
FALLBACK_BINDS=""

stage_mount_file() {
    local origin="$1"
    local src_tmp="$2"
    local selinux_ctx="$3"
    local target=""

    case "$origin" in
        /my_product/*|/my_bigball/*|/my_heytap/*|/my_region/*|/my_stock/*)
            local part
            part="$(echo "$origin" | cut -d/ -f2)"
            if $USE_MMRS; then
                target="$MODPATH/system$origin"
                add_mmrs_partition "$part"
            else
                local rel_name
                rel_name="bind_${part}_$(basename "$origin")"
                target="$MODPATH/bind/$rel_name"
                FALLBACK_BINDS="${FALLBACK_BINDS}${rel_name}|${origin}
"
                NEED_FALLBACK_BIND=true
            fi
            ;;
        /odm/*)
            if $USE_MMRS || [ -L /system/odm ] || [ -d /system/odm ]; then
                target="$MODPATH/system$origin"
            else
                local rel_name
                rel_name="bind_odm_$(basename "$origin")"
                target="$MODPATH/bind/$rel_name"
                FALLBACK_BINDS="${FALLBACK_BINDS}${rel_name}|${origin}
"
                NEED_FALLBACK_BIND=true
            fi
            ;;
        /system/*)
            target="$MODPATH$origin"
            ;;
        *)
            target="$MODPATH/system$origin"
            ;;
    esac

    mkdir -p "$(dirname "$target")"
    cp -f "$src_tmp" "$target"
    chmod 0644 "$target"
    [ -n "$selinux_ctx" ] && chcon "$selinux_ctx" "$target" 2>/dev/null || true
}

TMP_WORK="$MODPATH/.work_tmp"
mkdir -p "$TMP_WORK"

# ---------------------------------------------------------
# 2. Cross-brand CN GMS Unlock (dynamic scan across 11 paths)
# ---------------------------------------------------------
CN_GMS_FILES="\
/system/etc/permissions/services.cn.google.xml
/system/etc/permissions/com.oppo.features.cn_google.xml
/vendor/etc/permissions/services.cn.google.xml
/vendor/etc/permissions/cn.google.services.xml
/product/etc/permissions/services.cn.google.xml
/product/etc/permissions/cn.google.services.xml
/product/etc/sysconfig/cn_feature.xml
/odm/etc/permissions/com.gnss.bds_preference.xml
/my_bigball/etc/permissions/oplus_google_cn_gms_features.xml
/my_product/etc/permissions/oplus_google_cn_gms_features.xml
/my_heytap/etc/permissions/my_heytap_cn_gms_features.xml"

GMS_CNT=0
for origin in $CN_GMS_FILES; do
    [ -f "$origin" ] || continue
    cp -f "$origin" "$TMP_WORK/gms.xml"
    sed -i '/cn.google.services/d' "$TMP_WORK/gms.xml"
    sed -i '/services_updater/d' "$TMP_WORK/gms.xml"
    stage_mount_file "$origin" "$TMP_WORK/gms.xml" "u:object_r:system_file:s0"
    GMS_CNT=$((GMS_CNT + 1))
    ui_print "- [CN-GMS] Patched $origin"
done
[ "$GMS_CNT" -eq 0 ] && ui_print "- [CN-GMS] No CN GMS restriction XML found (skipped)"

# ---------------------------------------------------------
# 3. Qualcomm Display Thermal-Level-to-FPS Unlock (cross-device)
# ---------------------------------------------------------
FPS_XML="/vendor/etc/display/thermallevel_to_fps.xml"
if [ -f "$FPS_XML" ]; then
    awk '
        BEGIN { in_d1 = 0; max_fps = 120 }
        /<Device[[:space:]]+version="1"/ { in_d1 = 1 }
        /<\/Device>/ { in_d1 = 0 }
        {
            lines[NR] = $0
            if (in_d1 && match($0, /fps="[0-9]+"/)) {
                v = substr($0, RSTART + 5, RLENGTH - 6) + 0
                if (v > max_fps) max_fps = v
            }
        }
        END {
            in_d1 = 0
            for (i = 1; i <= NR; i++) {
                line = lines[i]
                if (line ~ /<Device[[:space:]]+version="1"/) in_d1 = 1
                if (line ~ /<\/Device>/) in_d1 = 0
                if (in_d1 && line ~ /ThermalLevelMap/) {
                    sub(/fps="[0-9]+"/, "fps=\"" max_fps "\"", line)
                }
                print line
            }
        }
    ' "$FPS_XML" > "$TMP_WORK/thermallevel_to_fps.xml"
    if [ -s "$TMP_WORK/thermallevel_to_fps.xml" ]; then
        stage_mount_file "$FPS_XML" "$TMP_WORK/thermallevel_to_fps.xml" "u:object_r:vendor_configs_file:s0"
        ui_print "- [Display] Flattened $FPS_XML to max refresh rate"
    fi
fi

# ---------------------------------------------------------
# 4. OPlus / ColorOS / OxygenOS / RealmeUI Dynamic Thermal Patch
#    (Idempotent floors, auto-matches any project ID, keeps 68C shutdown)
# ---------------------------------------------------------
TH_CFG="/odm/etc/ThermalServiceConfig/sys_thermal_config.xml"
if [ -f "$TH_CFG" ]; then
    awk '
        function set_tag(line, tag, val,   pat) {
            pat = "<" tag ">[^<]*</" tag ">"
            if (line ~ pat) sub(pat, "<" tag ">" val "</" tag ">", line)
            return line
        }
        {
            l = $0
            l = set_tag(l, "isOpen", "0")
            l = set_tag(l, "is_feature_on", "0")
            l = set_tag(l, "is_upload_dcs", "0")
            l = set_tag(l, "is_upload_log", "0")
            l = set_tag(l, "is_upload_errlog", "0")
            l = set_tag(l, "preheat_threshold", "500")
            l = set_tag(l, "less_heat_threshold", "520")
            l = set_tag(l, "heat_threshold", "550")
            l = set_tag(l, "more_heat_threshold", "580")
            l = set_tag(l, "preheat_dex_oat_threshold", "480")
            print l
        }
    ' "$TH_CFG" > "$TMP_WORK/sys_thermal_config.xml"
    stage_mount_file "$TH_CFG" "$TMP_WORK/sys_thermal_config.xml" "u:object_r:vendor_configs_file:s0"
    ui_print "- [Thermal] Patched $TH_CFG"
fi

for HTP in /odm/etc/temperature_profile/sys_high_temp_protect*.xml; do
    [ -f "$HTP" ] || continue
    awk '
        function raise_floor(line, tag, target,   pat, pre, mid, v) {
            pat = "<" tag ">[0-9]+</" tag ">"
            if (match(line, pat)) {
                mid = substr(line, RSTART, RLENGTH)
                gsub("<" tag ">|</" tag ">", "", mid)
                v = mid + 0
                if (v < target) v = target
                sub(pat, "<" tag ">" v "</" tag ">", line)
            }
            return line
        }
        function cap_ceil(line, tag, ceil_v,   pat, mid, v) {
            pat = "<" tag ">[0-9]+</" tag ">"
            if (match(line, pat)) {
                mid = substr(line, RSTART, RLENGTH)
                gsub("<" tag ">|</" tag ">", "", mid)
                v = mid + 0
                if (v > ceil_v) v = ceil_v
                sub(pat, "<" tag ">" v "</" tag ">", line)
            }
            return line
        }
        {
            l = $0
            l = raise_floor(l, "HighTemperatureProtectFirstStepIn", 520)
            l = raise_floor(l, "HighTemperatureProtectFirstStepOut", 500)
            l = raise_floor(l, "HighTemperatureProtectThresholdIn", 550)
            l = raise_floor(l, "HighTemperatureProtectThresholdOut", 530)
            l = cap_ceil(l, "HighTemperatureProtectShutDown", 680)
            l = raise_floor(l, "HighTemperatureDisableFlashLimit", 500)
            l = raise_floor(l, "HighTemperatureEnableFlashLimit", 480)
            l = raise_floor(l, "HighTemperatureDisableFlashChargeLimit", 500)
            l = raise_floor(l, "HighTemperatureEnableFlashChargeLimit", 480)
            l = raise_floor(l, "camera_temperature_limit", 520)
            l = raise_floor(l, "HighTemperatureDisableVideoRecordLimit", 520)
            l = raise_floor(l, "HighTemperatureEnableVideoRecordLimit", 500)
            l = raise_floor(l, "ToleranceFirstStepIn", 550)
            l = raise_floor(l, "ToleranceFirstStepOut", 530)
            l = raise_floor(l, "ToleranceSecondStepIn", 580)
            l = raise_floor(l, "ToleranceSecondStepOut", 560)
            l = raise_floor(l, "ToleranceStart", 500)
            l = raise_floor(l, "ToleranceStop", 480)
            print l
        }
    ' "$HTP" > "$TMP_WORK/htp.xml"
    stage_mount_file "$HTP" "$TMP_WORK/htp.xml" "u:object_r:vendor_configs_file:s0"
    ui_print "- [Thermal] Patched $HTP (68C safety shutdown preserved)"
done

ZOOM_XML="/odm/etc/temperature_profile/sys_thermal_zoom_window_restrict_list.xml"
if [ -f "$ZOOM_XML" ]; then
    cat <<'EOF' > "$TMP_WORK/zoom.xml"
<?xml version="1.0" encoding="utf-8"?>
<sys_thermal_zoom_window_restrict_list>
    <version>2026123002</version>
    <array name="restrict_packages">
    </array>
    <array name="restrict_activities">
    </array>
    <array name="restrict_windows">
    </array>
</sys_thermal_zoom_window_restrict_list>
EOF
    stage_mount_file "$ZOOM_XML" "$TMP_WORK/zoom.xml" "u:object_r:vendor_configs_file:s0"
    ui_print "- [Thermal] Cleared $ZOOM_XML"
fi

CTRL_XML="/odm/etc/temperature_profile/sys_thermal_control_config.xml"
if [ -f "$CTRL_XML" ]; then
    : > "$TMP_WORK/ctrl.xml"
    stage_mount_file "$CTRL_XML" "$TMP_WORK/ctrl.xml" "u:object_r:vendor_configs_file:s0"
    ui_print "- [Thermal] Neutralized $CTRL_XML"
fi

# Generate fallback bind list ONLY if running without magic_mount_rs
if $NEED_FALLBACK_BIND; then
    printf '%s' "$FALLBACK_BINDS" > "$MODPATH/bind/mount.map"
    ui_print "- [Mount] Non-mmrs environment detected; saved 2-step ro bind map"
fi

rm -rf "$TMP_WORK"

set_perm_recursive "$MODPATH" 0 0 0755 0644
for s in post-fs-data.sh service.sh apply.sh action.sh uninstall.sh; do
    [ -f "$MODPATH/$s" ] && set_perm "$MODPATH/$s" 0 0 0755
done

# Re-apply SELinux contexts after set_perm_recursive
[ -d "$MODPATH/system/my_product" ] && chcon -R u:object_r:system_file:s0 "$MODPATH/system/my_product" 2>/dev/null || true
[ -d "$MODPATH/system/odm" ] && chcon -R u:object_r:vendor_configs_file:s0 "$MODPATH/system/odm" 2>/dev/null || true
[ -d "$MODPATH/system/vendor" ] && chcon -R u:object_r:vendor_configs_file:s0 "$MODPATH/system/vendor" 2>/dev/null || true

sh "$MODPATH/apply.sh" install
ui_print "- Done! Reboot to activate all read-only mounts."

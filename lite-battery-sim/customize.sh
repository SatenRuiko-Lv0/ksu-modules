#!/system/bin/sh
# Lite Battery Sim installer
SKIPUNZIP=0

ui_print "- Installing Lite Battery Sim v1.1 (Cross-Device Ultra-Low-Power C)"

OLD_CFG="/data/adb/modules/lite_battery_sim/config.conf"
if [ -f "$OLD_CFG" ]; then
    cp -f "$OLD_CFG" "$MODPATH/config.conf"
    if ! grep -q '^MODE=' "$MODPATH/config.conf" 2>/dev/null; then
        printf '\n# v1.1 新增模式 (uniform=全程均匀重映射 / ondemand=低电按需接管)\nMODE=uniform\nONDEMAND_CAP=15\n' >> "$MODPATH/config.conf"
        sed -i 's/^SCREEN_ON_INTERVAL=3\b/SCREEN_ON_INTERVAL=5/' "$MODPATH/config.conf" 2>/dev/null || true
        sed -i 's/^SCREEN_OFF_INTERVAL=30\b/SCREEN_OFF_INTERVAL=60/' "$MODPATH/config.conf" 2>/dev/null || true
    fi
    ui_print "- Preserved & migrated existing config.conf"
fi

set_perm_recursive "$MODPATH" 0 0 0755 0644
set_perm "$MODPATH/bin/batt_sim" 0 0 0755
set_perm "$MODPATH/service.sh" 0 0 0755
set_perm "$MODPATH/action.sh" 0 0 0755
set_perm "$MODPATH/uninstall.sh" 0 0 0755

ui_print "- Done! Reboot (or click Action) to apply lite_battery_sim v1.1."

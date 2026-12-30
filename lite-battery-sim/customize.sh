#!/system/bin/sh
# Lite Battery Sim installer
SKIPUNZIP=0

ui_print "- Installing Lite Battery Sim (Cross-Device Event-Driven C)"

OLD_CFG="/data/adb/modules/lite_battery_sim/config.conf"
if [ -f "$OLD_CFG" ]; then
    cp -f "$OLD_CFG" "$MODPATH/config.conf"
    ui_print "- Preserved existing config.conf"
fi

set_perm_recursive "$MODPATH" 0 0 0755 0644
set_perm "$MODPATH/bin/batt_sim" 0 0 0755
set_perm "$MODPATH/service.sh" 0 0 0755
set_perm "$MODPATH/action.sh" 0 0 0755
set_perm "$MODPATH/uninstall.sh" 0 0 0755

ui_print "- Done! Reboot to start lite_battery_sim."

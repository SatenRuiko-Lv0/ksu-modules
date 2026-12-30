#!/sbin/sh

SKIPUNZIP=1
ASH_STANDALONE=1

if [ "$BOOTMODE" != true ]; then
    abort "Error: Please install in Magisk Manager, KernelSU Manager or APatch"
fi

unzip -qo "${ZIPFILE}" -x 'META-INF/*' -d "$MODPATH"
rm -f "$MODPATH/customize.sh"

# Adjust display name per manager
if [ "$KSU" = true ]; then
    sed -i 's/^name=DDNS-Go$/name=DDNS-Go (KSU)/' "$MODPATH/module.prop"
elif [ "$APATCH" = true ]; then
    sed -i 's/^name=DDNS-Go$/name=DDNS-Go (APatch)/' "$MODPATH/module.prop"
fi

set_perm_recursive "$MODPATH" 0 0 0755 0644
set_perm "$MODPATH/ddnsgo.sh" 0 0 0755
set_perm "$MODPATH/get_wan_ipv6.sh" 0 0 0755
set_perm "$MODPATH/inotify.sh" 0 0 0755
set_perm "$MODPATH/service.sh" 0 0 0755
set_perm "$MODPATH/action.sh" 0 0 0755
set_perm "$MODPATH/uninstall.sh" 0 0 0755
[ -f "$MODPATH/system/bin/ddns-go" ] && set_perm "$MODPATH/system/bin/ddns-go" 0 0 0755

# Clean up legacy ddnsgo watchdog loop, stale /data/ddns-go.{log,pid}, and old inotifyd
# Explicitly use /system/bin/ps (NOT BusyBox ps under ASH_STANDALONE=1!)
for pid in $(/system/bin/ps -ef 2>/dev/null | awk '/ddnsgo\/service\.sh|ddnsgo\/inotify\.sh/{print $2}'); do
    [ "$pid" != "$$" ] && kill "$pid" 2>/dev/null || true
done
rm -f /data/ddns-go.log /data/ddns-go.pid 2>/dev/null || true

# Ensure /data/adb/modules/ddnsgo/get_wan_ipv6.sh exists immediately on upgrade (before reboot)
LIVE_MOD="/data/adb/modules/ddnsgo"
[ -d "/data/adb/lite_modules/ddnsgo" ] && magisk -v 2>/dev/null | grep -q "lite" && LIVE_MOD="/data/adb/lite_modules/ddnsgo"
if [ -d "$LIVE_MOD" ]; then
    cp -f "$MODPATH/get_wan_ipv6.sh" "${LIVE_MOD}/get_wan_ipv6.sh" 2>/dev/null || true
    chmod 0755 "${LIVE_MOD}/get_wan_ipv6.sh" 2>/dev/null || true
fi

# Restart ddns-go cleanly with new launcher right away (no reboot needed)
(
    cd / 2>/dev/null || true
    unset ASH_STANDALONE
    /system/bin/sh "$MODPATH/ddnsgo.sh" restart >/dev/null 2>&1 || true
)

if [ -d "$LIVE_MOD" ]; then
    inotifyd "$MODPATH/inotify.sh" "${LIVE_MOD}:dn" >/dev/null 2>&1 &
fi

desc="$(awk -F '=' '/^description=/{sub(/^description=/, ""); print; exit}' "$MODPATH/module.prop" 2>/dev/null)"
[ -n "$desc" ] && ui_print "- Status: ${desc}"
ui_print "- DDNS-Go v1.0 installed successfully!"
ui_print "- Tip: IPv6 auto-detect script -> /data/adb/modules/ddnsgo/get_wan_ipv6.sh"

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
    sed -i 's/^name=Ethernet Tethering$/name=Ethernet Tethering (KSU)/' "$MODPATH/module.prop"
elif [ "$APATCH" = true ]; then
    sed -i 's/^name=Ethernet Tethering$/name=Ethernet Tethering (APatch)/' "$MODPATH/module.prop"
fi

set_perm_recursive "$MODPATH" 0 0 0755 0644
set_perm "$MODPATH/eth_tether.sh" 0 0 0755
set_perm "$MODPATH/inotify.sh" 0 0 0755
set_perm "$MODPATH/service.sh" 0 0 0755
set_perm "$MODPATH/action.sh" 0 0 0755
set_perm "$MODPATH/uninstall.sh" 0 0 0755
set_perm "$MODPATH/eth_tether.dex" 0 0 0644

# Immediately check/enable Ethernet tethering on install (no reboot needed)
LIVE_MOD="/data/adb/modules/eth_tether"
[ -d "/data/adb/lite_modules/eth_tether" ] && magisk -v 2>/dev/null | grep -q "lite" && LIVE_MOD="/data/adb/lite_modules/eth_tether"

if [ -d "$LIVE_MOD" ]; then
    # Upgrade: stop old monitor cleanly; keep live status refreshed
    [ -x "${LIVE_MOD}/eth_tether.sh" ] && sh "${LIVE_MOD}/eth_tether.sh" stop-monitor >/dev/null 2>&1 || true
    for pid in $(pidof inotifyd 2>/dev/null); do
        if [ -r "/proc/${pid}/cmdline" ]; then
            cmdline="$(tr '\0' ' ' < "/proc/${pid}/cmdline" 2>/dev/null)"
            case "$cmdline" in
                *eth_tether/inotify.sh*) kill "$pid" 2>/dev/null || true ;;
            esac
        fi
    done
fi

# Launch via /system/bin/sh (NOT BusyBox ASH_STANDALONE!) so /system/bin/ip monitor link works
(
    unset ASH_STANDALONE
    /system/bin/sh "$MODPATH/eth_tether.sh" ensure >/dev/null 2>&1 || true
)
desc="$(awk -F '=' '/^description=/{sub(/^description=/, ""); print; exit}' "$MODPATH/module.prop" 2>/dev/null)"
[ -n "$desc" ] && ui_print "- Status: ${desc}"

# Start Netlink monitor right away via /system/bin/sh from "/" (never inherit ksud temp CWD)
(
    cd / 2>/dev/null || true
    unset ASH_STANDALONE
    /system/bin/sh "$MODPATH/eth_tether.sh" monitor
) >/dev/null 2>&1 < /dev/null &
if [ -d "$LIVE_MOD" ]; then
    inotifyd "$MODPATH/inotify.sh" "${LIVE_MOD}:dn" >/dev/null 2>&1 &
fi

ui_print "- Ethernet Tethering v1.0 installed successfully!"
ui_print "- Zero-APK native mode (no VPNHotspot required)"

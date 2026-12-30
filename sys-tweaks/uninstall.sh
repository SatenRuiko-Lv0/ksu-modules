#!/system/bin/sh
if [ -n "$(getprop persist.sys.oiface.enable 2>/dev/null)" ]; then
    setprop persist.sys.horae.enable 1
    start horae 2>/dev/null || true
fi

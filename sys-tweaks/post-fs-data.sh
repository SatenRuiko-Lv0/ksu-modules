#!/system/bin/sh
# Early boot hook:
# 1) Apply network sysctl before netd brings up NICs (so NICs inherit fq directly)
# 2) Fallback 2-step true-ro bind mount ONLY if non-mmrs mount.map exists
MODDIR="${0%/*}"

[ -x "${MODDIR}/apply.sh" ] && /system/bin/sh "${MODDIR}/apply.sh" early >/dev/null 2>&1

if [ -f "${MODDIR}/bind/mount.map" ]; then
    while IFS='|' read -r rel target; do
        [ -n "$rel" ] && [ -n "$target" ] || continue
        src="${MODDIR}/bind/${rel}"
        if [ -f "$src" ] && [ -e "$target" ]; then
            chcon --reference="$target" "$src" 2>/dev/null || true
            mount --bind "$src" "$target" 2>/dev/null || continue
            mount -o remount,ro,bind "$target" 2>/dev/null || true
        fi
    done < "${MODDIR}/bind/mount.map"
fi

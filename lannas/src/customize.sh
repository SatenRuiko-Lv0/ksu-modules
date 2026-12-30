#!/system/bin/sh
unset ASH_STANDALONE
cd /

DATA_DIR="/data/adb/lannas"
MOD_RUNTIME="/data/adb/modules/lannas"

ui_print "========================================"
ui_print "  LanNAS v1.1 (家庭影院与高速内网云盘)"
ui_print "========================================"

mkdir -p "$DATA_DIR" 2>/dev/null || true
chmod 0700 "$DATA_DIR" 2>/dev/null || true

set_perm_recursive "$MODPATH" 0 0 0755 0644
set_perm "${MODPATH}/bin/lannas" 0 0 0755
set_perm "${MODPATH}/lannas_ctl.sh" 0 0 0755
set_perm "${MODPATH}/service.sh" 0 0 0755
set_perm "${MODPATH}/inotify.sh" 0 0 0755
set_perm "${MODPATH}/action.sh" 0 0 0755
set_perm "${MODPATH}/uninstall.sh" 0 0 0755

if [ ! -f "${DATA_DIR}/config.yaml" ]; then
    INIT_OUT="$("${MODPATH}/bin/lannas" -config "${DATA_DIR}/config.yaml" -init-config 2>&1 || true)"
    case "$INIT_OUT" in
        *MIGRATED_XPLORE_CREDS=true*)
            ui_print "- 已初始化配置并无感迁移原有 FTP 账号密码: ${DATA_DIR}/config.yaml"
            ;;
        *)
            ui_print "- 已初始化默认配置: ${DATA_DIR}/config.yaml"
            ;;
    esac
else
    ui_print "- 保留已有配置: ${DATA_DIR}/config.yaml"
fi

# Release port 1111 if X-plore FTP is currently holding it
if /system/bin/pidof com.lonelycatgames.Xplore >/dev/null 2>&1; then
    ui_print "- 释放旧 X-plore FTP 端口 1111..."
    /system/bin/am force-stop com.lonelycatgames.Xplore 2>/dev/null || true
    sleep 1
fi

# Hot-deploy live runtime immediately without requiring reboot
mkdir -p "${MOD_RUNTIME}/bin" 2>/dev/null || true
for f in lannas_ctl.sh service.sh inotify.sh action.sh uninstall.sh module.prop; do
    [ -f "${MODPATH}/${f}" ] && cp -f "${MODPATH}/${f}" "${MOD_RUNTIME}/${f}" 2>/dev/null || true
done
/system/bin/sh "${MOD_RUNTIME}/lannas_ctl.sh" stop 2>/dev/null || true
cp -f "${MODPATH}/bin/lannas" "${MOD_RUNTIME}/bin/lannas" 2>/dev/null || true
chmod 0755 "${MOD_RUNTIME}/bin/lannas" "${MOD_RUNTIME}/lannas_ctl.sh" "${MOD_RUNTIME}/service.sh" "${MOD_RUNTIME}/inotify.sh" "${MOD_RUNTIME}/action.sh" 2>/dev/null || true
/system/bin/sh "${MOD_RUNTIME}/lannas_ctl.sh" start 2>/dev/null || true

ui_print "- 安装完成！FTP :1111 | WebDAV / 网页端 :1112 | DLNA 影院 | 8t.local"
ui_print "========================================"

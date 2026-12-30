#!/system/bin/sh
unset ASH_STANDALONE
cd /

DATA_DIR="/data/adb/tg_guard"
MOD_RUNTIME="/data/adb/modules/tg_guard"

ui_print "========================================"
ui_print "  TG Guard v2.5 (短信/射频/无人值守总控)"
ui_print "========================================"

mkdir -p "$DATA_DIR" 2>/dev/null || true
chmod 0700 "$DATA_DIR" 2>/dev/null || true

# Never overwrite existing user config.yaml or state.json on upgrade
if [ ! -f "${DATA_DIR}/config.yaml" ]; then
    cp "${MODPATH}/config.yaml.example" "${DATA_DIR}/config.yaml"
    chmod 0600 "${DATA_DIR}/config.yaml"
    ui_print "- 已初始化配置模板: ${DATA_DIR}/config.yaml"
else
    ui_print "- 保留已有配置: ${DATA_DIR}/config.yaml"
fi

set_perm_recursive "$MODPATH" 0 0 0755 0644
set_perm "${MODPATH}/bin/tg_guard" 0 0 0755
set_perm "${MODPATH}/tg_guard_ctl.sh" 0 0 0755
set_perm "${MODPATH}/service.sh" 0 0 0755
set_perm "${MODPATH}/inotify.sh" 0 0 0755
set_perm "${MODPATH}/action.sh" 0 0 0755
set_perm "${MODPATH}/uninstall.sh" 0 0 0755

# Hot-deploy live runtime if already running so changes apply immediately without reboot
if [ -d "$MOD_RUNTIME" ]; then
    ui_print "- 检测到运行中实例，执行热更新重启..."
    for f in tg_guard_ctl.sh service.sh inotify.sh action.sh uninstall.sh sms_ctl.dex config.yaml.example; do
        [ -f "${MODPATH}/${f}" ] && cp -f "${MODPATH}/${f}" "${MOD_RUNTIME}/${f}" 2>/dev/null || true
    done
    mkdir -p "${MOD_RUNTIME}/bin" 2>/dev/null || true
    /system/bin/sh "${MOD_RUNTIME}/tg_guard_ctl.sh" stop 2>/dev/null || true
    cp -f "${MODPATH}/bin/tg_guard" "${MOD_RUNTIME}/bin/tg_guard" 2>/dev/null || true
    chmod 0755 "${MOD_RUNTIME}/bin/tg_guard" "${MOD_RUNTIME}/tg_guard_ctl.sh" "${MOD_RUNTIME}/service.sh" "${MOD_RUNTIME}/inotify.sh" "${MOD_RUNTIME}/action.sh" 2>/dev/null || true
    /system/bin/sh "${MOD_RUNTIME}/tg_guard_ctl.sh" start 2>/dev/null || true
else
    for p in $(/system/bin/pidof tg_guard 2>/dev/null); do
        kill "$p" 2>/dev/null || true
    done
fi

ui_print "- 安装完成！v2.5 已升级全新清爽卡片仪表盘 + 单条消息就地切换，并内置短信重传去重、4G/5G 重启保持与 ADB 5555 防火墙"
ui_print "========================================"

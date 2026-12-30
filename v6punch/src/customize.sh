#!/system/bin/sh
unset ASH_STANDALONE
cd /

DATA_DIR="/data/adb/v6punch"
MOD_RUNTIME="/data/adb/modules/v6punch"

ui_print "========================================"
ui_print "  V6Punch v1.6 (IPv6 双向打洞直连桥)"
ui_print "========================================"

mkdir -p "$DATA_DIR" 2>/dev/null || true
chmod 0700 "$DATA_DIR" 2>/dev/null || true

if [ ! -f "${DATA_DIR}/config.yaml" ]; then
    cp "${MODPATH}/config.yaml.example" "${DATA_DIR}/config.yaml"
    chmod 0600 "${DATA_DIR}/config.yaml"
    ui_print "- 已初始化默认配置 (client both 443↔443): ${DATA_DIR}/config.yaml"
else
    # Upgrade v1.0 udp-only config smoothly to both (UDP SQ + UDP-triggered TCP Reality XHTTP)
    if grep -Eq '^protocol:[[:space:]]*udp([[:space:]]|#|$)' "${DATA_DIR}/config.yaml" 2>/dev/null; then
        sed -i 's/^protocol:[[:space:]]*udp/protocol: both/' "${DATA_DIR}/config.yaml" 2>/dev/null || true
        ui_print "- 已自动升级已有配置为 protocol: both (UDP SQ + TCP Reality XHTTP 双栈)"
    else
        ui_print "- 保留已有配置: ${DATA_DIR}/config.yaml"
    fi
    if ! grep -q '^tcp_local_target:' "${DATA_DIR}/config.yaml" 2>/dev/null; then
        printf '\ntcp_local_target: 127.0.0.1:443\n' >> "${DATA_DIR}/config.yaml"
    fi
fi

set_perm_recursive "$MODPATH" 0 0 0755 0644
set_perm "${MODPATH}/bin/v6punch" 0 0 0755
set_perm "${MODPATH}/v6punch_ctl.sh" 0 0 0755
set_perm "${MODPATH}/service.sh" 0 0 0755
set_perm "${MODPATH}/inotify.sh" 0 0 0755
set_perm "${MODPATH}/action.sh" 0 0 0755
set_perm "${MODPATH}/uninstall.sh" 0 0 0755

if [ -d "$MOD_RUNTIME" ]; then
    ui_print "- 检测到运行中实例，执行热更新重启..."
    for f in v6punch_ctl.sh service.sh inotify.sh action.sh uninstall.sh config.yaml.example; do
        [ -f "${MODPATH}/${f}" ] && cp -f "${MODPATH}/${f}" "${MOD_RUNTIME}/${f}" 2>/dev/null || true
    done
    mkdir -p "${MOD_RUNTIME}/bin" 2>/dev/null || true
    /system/bin/sh "${MOD_RUNTIME}/v6punch_ctl.sh" stop 2>/dev/null || true
    cp -f "${MODPATH}/bin/v6punch" "${MOD_RUNTIME}/bin/v6punch" 2>/dev/null || true
    chmod 0755 "${MOD_RUNTIME}/bin/v6punch" "${MOD_RUNTIME}/v6punch_ctl.sh" "${MOD_RUNTIME}/service.sh" "${MOD_RUNTIME}/inotify.sh" "${MOD_RUNTIME}/action.sh" 2>/dev/null || true
    /system/bin/sh "${MOD_RUNTIME}/v6punch_ctl.sh" start 2>/dev/null || true
else
    for p in $(/system/bin/pidof v6punch 2>/dev/null); do
        kill "$p" 2>/dev/null || true
    done
    sleep 1
    /system/bin/sh "${MODPATH}/v6punch_ctl.sh" start 2>/dev/null || true
    ui_print "- 已从暂存目录免重启启动 V6Punch v1.6"
fi

ui_print "- 安装完成！点模块「操作(Action)」按钮即可一键实测 UDP + TCP 打洞"
ui_print "========================================"

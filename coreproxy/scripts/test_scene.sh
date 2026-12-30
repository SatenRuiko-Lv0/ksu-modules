#!/bin/sh
# Automated test suite for CoreProxy two-section scene.yaml engine (POSIX sh / Android mksh)

set -u

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
SCENE_SH="${SCRIPT_DIR}/../src/coreproxy/scripts/scene.sh"
DEFAULT_YAML="${SCRIPT_DIR}/../src/coreproxy/scripts/scene.yaml"

PASS=0
FAIL=0

assert_contains() {
    local name="$1"
    local output="$2"
    local expected="$3"
    case "$output" in
        *"$expected"*) ;;
        *)
            printf 'FAIL [%s]: expected substring "%s"\n  output:\n%s\n' "$name" "$expected" "$output"
            FAIL=$((FAIL + 1))
            return 1
            ;;
    esac
    return 0
}

run_case() {
    local name="$1"
    local conf="$2"
    shift 2
    local out
    out="$(SCENE_YAML="$conf" sh "$SCENE_SH" --test "$@" 2>&1)"
    LAST_RC=$?
    LAST_OUT="$out"
}

expect_ok() {
    local name="$1"
    if [ "$LAST_RC" -ne 0 ]; then
        printf 'FAIL [%s]: unexpected rc=%d\n%s\n' "$name" "$LAST_RC" "$LAST_OUT"
        FAIL=$((FAIL + 1))
        return 1
    fi
    return 0
}

expect_err() {
    local name="$1"
    if [ "$LAST_RC" -eq 0 ]; then
        printf 'FAIL [%s]: expected error rc!=0, got 0\n%s\n' "$name" "$LAST_OUT"
        FAIL=$((FAIL + 1))
        return 1
    fi
    return 0
}

pass_case() {
    printf 'PASS [%s]\n' "$1"
    PASS=$((PASS + 1))
}

# 1. manual: true locks manual mode
TMP_YAML="$(mktemp)"
cat > "$TMP_YAML" << 'EOF'
manual: true
proxy:
  mobile: on
  wifi: off
EOF
run_case "1_manual_true" "$TMP_YAML" net=wifi ssid="Home"
before=$FAIL
expect_ok "1_manual_true"
assert_contains "1_manual_true" "$LAST_OUT" "manual=1"
assert_contains "1_manual_true" "$LAST_OUT" "core=keep"
rm -f "$TMP_YAML"
[ "$FAIL" -eq "$before" ] && pass_case "1_manual_true"

# 2. Domestic mobile -> default start + 国内自动选择
run_case "2_domestic_mobile" "$DEFAULT_YAML" net=mobile country=cn
before=$FAIL
expect_ok "2_domestic_mobile"
assert_contains "2_domestic_mobile" "$LAST_OUT" "manual=0"
assert_contains "2_domestic_mobile" "$LAST_OUT" "core=start"
assert_contains "2_domestic_mobile" "$LAST_OUT" "select:国内策略=国内自动选择"
[ "$FAIL" -eq "$before" ] && pass_case "2_domestic_mobile"

# 3. Foreign mobile -> start + DIRECT
run_case "3_foreign_mobile" "$DEFAULT_YAML" net=mobile country=jp roaming=true
before=$FAIL
expect_ok "3_foreign_mobile"
assert_contains "3_foreign_mobile" "$LAST_OUT" "core=start"
assert_contains "3_foreign_mobile" "$LAST_OUT" "select:国内策略=DIRECT"
[ "$FAIL" -eq "$before" ] && pass_case "3_foreign_mobile"

# 4. Empty country MUST NOT trigger foreign (OpenWrt / no-SIM safe)
run_case "4_empty_country_not_foreign" "$DEFAULT_YAML" net=mobile country=""
before=$FAIL
expect_ok "4_empty_country_not_foreign"
assert_contains "4_empty_country_not_foreign" "$LAST_OUT" "core=start"
assert_contains "4_empty_country_not_foreign" "$LAST_OUT" "select:国内策略=国内自动选择"
[ "$FAIL" -eq "$before" ] && pass_case "4_empty_country_not_foreign"

# 5. Ordinary Wi-Fi -> start + DIRECT
run_case "5_ordinary_wifi" "$DEFAULT_YAML" net=wifi ssid="Starbucks"
before=$FAIL
expect_ok "5_ordinary_wifi"
assert_contains "5_ordinary_wifi" "$LAST_OUT" "core=start"
assert_contains "5_ordinary_wifi" "$LAST_OUT" "select:国内策略=DIRECT"
assert_contains "5_ordinary_wifi" "$LAST_OUT" "status_detail=国内策略=DIRECT"
[ "$FAIL" -eq "$before" ] && pass_case "5_ordinary_wifi"

# 6a. wifi-off glob 5G (CJK + space + *)
WIFI_OFF_YAML="$(mktemp)"
cat > "$WIFI_OFF_YAML" << 'EOF'
proxy:
  mobile: on
  wifi: on
  airplane: off
  foreign: on
  wifi-off:
    - 示例办公*
    - guest*
groups:
  default:
    国内策略: 国内自动选择
  overrides:
    - when: wifi
      国内策略: DIRECT
EOF
run_case "6a_wifi_off_glob_5g" "$WIFI_OFF_YAML" net=wifi ssid="示例办公 5G"
before=$FAIL
expect_ok "6a_wifi_off_glob_5g"
assert_contains "6a_wifi_off_glob_5g" "$LAST_OUT" "core=stop"
assert_contains "6a_wifi_off_glob_5g" "$LAST_OUT" "wifi-off"
assert_contains "6a_wifi_off_glob_5g" "$LAST_OUT" "status_detail=WiFi暂停"
[ "$FAIL" -eq "$before" ] && pass_case "6a_wifi_off_glob_5g"

# 6b. wifi-off glob 2.4G
run_case "6b_wifi_off_glob_24g" "$WIFI_OFF_YAML" net=wifi ssid="示例办公 2.4G"
before=$FAIL
expect_ok "6b_wifi_off_glob_24g"
assert_contains "6b_wifi_off_glob_24g" "$LAST_OUT" "core=stop"
[ "$FAIL" -eq "$before" ] && pass_case "6b_wifi_off_glob_24g"

# 7. wifi-off guest* glob match (guestplus and guest5g stop, my_guest stays on)
run_case "7a_wifi_off_prefix_glob_plus" "$WIFI_OFF_YAML" net=wifi ssid="guestplus"
before=$FAIL
expect_ok "7a_wifi_off_prefix_glob_plus"
assert_contains "7a_wifi_off_prefix_glob_plus" "$LAST_OUT" "core=stop"
[ "$FAIL" -eq "$before" ] && pass_case "7a_wifi_off_prefix_glob_plus"

run_case "7b_wifi_off_prefix_glob_5g" "$WIFI_OFF_YAML" net=wifi ssid="guest5g"
before=$FAIL
expect_ok "7b_wifi_off_prefix_glob_5g"
assert_contains "7b_wifi_off_prefix_glob_5g" "$LAST_OUT" "core=stop"
[ "$FAIL" -eq "$before" ] && pass_case "7b_wifi_off_prefix_glob_5g"

run_case "7c_wifi_off_prefix_glob_safety" "$WIFI_OFF_YAML" net=wifi ssid="my_guest"
before=$FAIL
expect_ok "7c_wifi_off_prefix_glob_safety"
assert_contains "7c_wifi_off_prefix_glob_safety" "$LAST_OUT" "core=start"
assert_contains "7c_wifi_off_prefix_glob_safety" "$LAST_OUT" "select:国内策略=DIRECT"
[ "$FAIL" -eq "$before" ] && pass_case "7c_wifi_off_prefix_glob_safety"
rm -f "$WIFI_OFF_YAML"

# 8. Pure airplane mode -> stop
run_case "8_pure_airplane" "$DEFAULT_YAML" airplane=true wifi=false
before=$FAIL
expect_ok "8_pure_airplane"
assert_contains "8_pure_airplane" "$LAST_OUT" "core=stop"
assert_contains "8_pure_airplane" "$LAST_OUT" "status_detail=飞行模式暂停"
[ "$FAIL" -eq "$before" ] && pass_case "8_pure_airplane"

# 9. Airplane mode + real connected Wi-Fi -> classified as wifi, start + DIRECT
run_case "9_airplane_with_wifi" "$DEFAULT_YAML" airplane=true wifi=true ssid="HotelWiFi"
before=$FAIL
expect_ok "9_airplane_with_wifi"
assert_contains "9_airplane_with_wifi" "$LAST_OUT" "net=wifi"
assert_contains "9_airplane_with_wifi" "$LAST_OUT" "core=start"
assert_contains "9_airplane_with_wifi" "$LAST_OUT" "select:国内策略=DIRECT"
[ "$FAIL" -eq "$before" ] && pass_case "9_airplane_with_wifi"

# 10. Offline transient state -> keep
run_case "10_offline_keep" "$DEFAULT_YAML" net=offline
before=$FAIL
expect_ok "10_offline_keep"
assert_contains "10_offline_keep" "$LAST_OUT" "net=offline"
assert_contains "10_offline_keep" "$LAST_OUT" "core=keep"
[ "$FAIL" -eq "$before" ] && pass_case "10_offline_keep"

# 11. wifi: off + wifi-on whitelist + foreign: off precedence (wifi-on wins!)
TMP_YAML="$(mktemp)"
cat > "$TMP_YAML" << 'EOF'
manual: false
proxy:
  mobile: on
  wifi: off
  airplane: off
  foreign: off
  wifi-on:
    - Hotel_5G
    - 朋友家*
EOF
run_case "11a_wifi_on_beats_foreign_off" "$TMP_YAML" net=wifi ssid="Hotel_5G" country=jp
before=$FAIL
expect_ok "11a_wifi_on_beats_foreign_off"
assert_contains "11a_wifi_on_beats_foreign_off" "$LAST_OUT" "core=start"
[ "$FAIL" -eq "$before" ] && pass_case "11a_wifi_on_beats_foreign_off"

run_case "11b_wifi_default_off" "$TMP_YAML" net=wifi ssid="OtherWiFi" country=cn
before=$FAIL
expect_ok "11b_wifi_default_off"
assert_contains "11b_wifi_default_off" "$LAST_OUT" "core=stop"
[ "$FAIL" -eq "$before" ] && pass_case "11b_wifi_default_off"

run_case "11c_foreign_mobile_off" "$TMP_YAML" net=mobile country=us
before=$FAIL
expect_ok "11c_foreign_mobile_off"
assert_contains "11c_foreign_mobile_off" "$LAST_OUT" "core=stop"
[ "$FAIL" -eq "$before" ] && pass_case "11c_foreign_mobile_off"
rm -f "$TMP_YAML"

# 12. Multi-WiFi group overrides, comma-AND, enabled: false, close-conns, empty SIM guard
TMP_YAML="$(mktemp)"
cat > "$TMP_YAML" << 'EOF'
manual: false
proxy:
  mobile: on
  wifi: on
groups:
  default:
    国内策略: 国内自动选择
    工作分组: 代理
  overrides:
    - when: ssid=[公司5G, 公司2.4G, 分公司*]
      工作分组: DIRECT
    - when: roaming, country=[jp, us]
      enabled: false
      国内策略: 禁用规则不应生效
      close-conns: true
    - when: sim!=cn
      国内策略: 国外卡直连
    - when: ssid="Home (5G)+", wifi
      工作分组: 家庭节点
      close-conns: true
EOF
run_case "12a_multi_wifi_override" "$TMP_YAML" net=wifi ssid="分公司3楼" sim=cn
before=$FAIL
expect_ok "12a_multi_wifi_override"
assert_contains "12a_multi_wifi_override" "$LAST_OUT" "select:工作分组=DIRECT"
assert_contains "12a_multi_wifi_override" "$LAST_OUT" "select:国内策略=国内自动选择"
assert_contains "12a_multi_wifi_override" "$LAST_OUT" "close_conns=0"
assert_contains "12a_multi_wifi_override" "$LAST_OUT" "status_detail=国内策略=国内自动选择 +1"
[ "$FAIL" -eq "$before" ] && pass_case "12a_multi_wifi_override"

run_case "12b_disabled_and_empty_sim_guard" "$TMP_YAML" net=mobile country=jp roaming=true sim=""
before=$FAIL
expect_ok "12b_disabled_and_empty_sim_guard"
assert_contains "12b_disabled_and_empty_sim_guard" "$LAST_OUT" "select:国内策略=国内自动选择"
assert_contains "12b_disabled_and_empty_sim_guard" "$LAST_OUT" "close_conns=0"
[ "$FAIL" -eq "$before" ] && pass_case "12b_disabled_and_empty_sim_guard"

run_case "12c_regex_meta_ssid_and_close_conns" "$TMP_YAML" net=wifi ssid="Home (5G)+" sim=jp
before=$FAIL
expect_ok "12c_regex_meta_ssid_and_close_conns"
assert_contains "12c_regex_meta_ssid_and_close_conns" "$LAST_OUT" "select:工作分组=家庭节点"
assert_contains "12c_regex_meta_ssid_and_close_conns" "$LAST_OUT" "select:国内策略=国外卡直连"
assert_contains "12c_regex_meta_ssid_and_close_conns" "$LAST_OUT" "close_conns=1"
[ "$FAIL" -eq "$before" ] && pass_case "12c_regex_meta_ssid_and_close_conns"
rm -f "$TMP_YAML"

# 13. UTF-8 URL encoding & JSON escaping
TMP_YAML="$(mktemp)"
cat > "$TMP_YAML" << 'EOF'
groups:
  default:
    国内策略: 'A"B\C'
EOF
run_case "13_urlencode_json_escape" "$TMP_YAML" net=mobile country=cn
before=$FAIL
expect_ok "13_urlencode_json_escape"
assert_contains "13_urlencode_json_escape" "$LAST_OUT" "url=/proxies/%E5%9B%BD%E5%86%85%E7%AD%96%E7%95%A5"
assert_contains "13_urlencode_json_escape" "$LAST_OUT" 'body={"name":"A\"B\\C"}'
[ "$FAIL" -eq "$before" ] && pass_case "13_urlencode_json_escape"
rm -f "$TMP_YAML"

# 14. YAML syntax error detection: Tab indent
TMP_YAML="$(mktemp)"
printf 'proxy:\n\twifi: on\n' > "$TMP_YAML"
run_case "14_yaml_tab_error" "$TMP_YAML" net=mobile
before=$FAIL
expect_err "14_yaml_tab_error"
assert_contains "14_yaml_tab_error" "$LAST_OUT" "第2行"
assert_contains "14_yaml_tab_error" "$LAST_OUT" "Tab"
rm -f "$TMP_YAML"
[ "$FAIL" -eq "$before" ] && pass_case "14_yaml_tab_error"

# 15. YAML syntax error detection: bad boolean
TMP_YAML="$(mktemp)"
cat > "$TMP_YAML" << 'EOF'
proxy:
  wifi: maybe
EOF
run_case "15_yaml_bad_bool" "$TMP_YAML" net=mobile
before=$FAIL
expect_err "15_yaml_bad_bool"
assert_contains "15_yaml_bad_bool" "$LAST_OUT" "第2行"
rm -f "$TMP_YAML"
[ "$FAIL" -eq "$before" ] && pass_case "15_yaml_bad_bool"

# 16. YAML syntax error detection: unknown top-level key
TMP_YAML="$(mktemp)"
cat > "$TMP_YAML" << 'EOF'
unknown_key: 123
EOF
run_case "16_yaml_unknown_key" "$TMP_YAML" net=mobile
before=$FAIL
expect_err "16_yaml_unknown_key"
assert_contains "16_yaml_unknown_key" "$LAST_OUT" "第1行"
rm -f "$TMP_YAML"
[ "$FAIL" -eq "$before" ] && pass_case "16_yaml_unknown_key"

# 17. Single-pass multi-override precedence (last-match-wins + spaces in proxy names + multi-line when)
TMP_YAML="$(mktemp)"
cat > "$TMP_YAML" << 'EOF'
# manual: true
proxy:
  mobile: on
  wifi: on
groups:
  default:
    国内策略: 默认节点
    出口分组: 测试节点 01 | tls
  overrides:
    - when: wifi
      国内策略: WiFi初选
      出口分组: 测试节点 02 | tls
    - when:
        - wifi
        - ssid="Office 5G*"
      国内策略: 办公室直连 03 | final
      close-conns: true
    - when: wifi
      enabled: false
      国内策略: 禁用不应覆盖
EOF
run_case "17_multi_override_last_match_spaces" "$TMP_YAML" net=wifi ssid="Office 5G Guest"
before=$FAIL
expect_ok "17_multi_override_last_match_spaces"
assert_contains "17_multi_override_last_match_spaces" "$LAST_OUT" "select:国内策略=办公室直连 03 | final"
assert_contains "17_multi_override_last_match_spaces" "$LAST_OUT" "select:出口分组=测试节点 02 | tls"
assert_contains "17_multi_override_last_match_spaces" "$LAST_OUT" "close_conns=1"
rm -f "$TMP_YAML"
[ "$FAIL" -eq "$before" ] && pass_case "17_multi_override_last_match_spaces"

# 18. Comment-toggle manual switch (MT Manager 1-tap # toggle) + bare manual + --is-manual & fast-path parity
check_manual_mode() {
    local name="$1"
    local line="$2"
    local expect_m="$3" # 1=manual, 0=auto
    local f before_c rc_is rc_fast
    f="$(mktemp)"
    printf '%s\nproxy:\n  mobile: on\n  wifi: off\n' "$line" > "$f"
    before_c=$FAIL

    run_case "$name" "$f" net=wifi ssid="Home"
    expect_ok "$name"
    assert_contains "$name" "$LAST_OUT" "manual=${expect_m}"
    if [ "$expect_m" -eq 1 ]; then
        assert_contains "$name" "$LAST_OUT" "core=keep"
    else
        assert_contains "$name" "$LAST_OUT" "core=stop"
    fi

    SCENE_YAML="$f" sh "$SCENE_SH" --is-manual >/dev/null 2>&1
    rc_is=$?
    if [ "$expect_m" -eq 1 ] && [ "$rc_is" -ne 0 ]; then
        printf 'FAIL [%s]: --is-manual expected rc=0, got %d\n' "$name" "$rc_is"
        FAIL=$((FAIL + 1))
    elif [ "$expect_m" -eq 0 ] && [ "$rc_is" -eq 0 ]; then
        printf 'FAIL [%s]: --is-manual expected rc!=0, got 0\n' "$name"
        FAIL=$((FAIL + 1))
    fi

    # Verify is_yaml_manual_fast agrees with --is-manual
    SCENE_YAML="$f" sh -c '
        eval "$(sed -n "/^is_yaml_manual_fast()/,/^}/p" "$1")"
        is_yaml_manual_fast
    ' _ "$SCENE_SH" >/dev/null 2>&1
    rc_fast=$?
    if [ "$expect_m" -eq 1 ] && [ "$rc_fast" -ne 0 ]; then
        printf 'FAIL [%s]: is_yaml_manual_fast expected rc=0, got %d\n' "$name" "$rc_fast"
        FAIL=$((FAIL + 1))
    elif [ "$expect_m" -eq 0 ] && [ "$rc_fast" -eq 0 ]; then
        printf 'FAIL [%s]: is_yaml_manual_fast expected rc!=0, got 0\n' "$name"
        FAIL=$((FAIL + 1))
    fi

    rm -f "$f"
    [ "$FAIL" -eq "$before_c" ] && pass_case "$name"
}

check_manual_mode "18a_commented_manual_true_space" "# manual: true" 0
check_manual_mode "18b_commented_manual_true_nospace" "#manual: true" 0
check_manual_mode "18c_uncommented_manual_true" "manual: true" 1
check_manual_mode "18d_uncommented_bare_manual" "manual" 1
check_manual_mode "18e_commented_bare_manual" "# manual" 0
check_manual_mode "18f_commented_bare_manual_nospace" "#manual" 0
check_manual_mode "18g_uncommented_manual_colon" "manual:" 1
check_manual_mode "18h_manual_inline_comment" "manual: true # 手动模式" 1
check_manual_mode "18i_legacy_manual_false" "manual: false" 0

# 19. Invalid manual value still triggers clear syntax error
TMP_YAML="$(mktemp)"
cat > "$TMP_YAML" << 'EOF'
manual: maybe
proxy:
  wifi: on
EOF
run_case "19_manual_bad_value" "$TMP_YAML" net=wifi
before=$FAIL
expect_err "19_manual_bad_value"
assert_contains "19_manual_bad_value" "$LAST_OUT" "第1行"
rm -f "$TMP_YAML"
[ "$FAIL" -eq "$before" ] && pass_case "19_manual_bad_value"

# 20. Dual-SIM active data slot selection (CN SIM + foreign roaming eSIM)
before=$FAIL
DUAL_OUT="$(sh -c '
    eval "$(sed -n "/^prop_has_divergent_slots()/,/^resolve_data_slot_idx()/p" "$1" | sed "\$d")"

    # a) Single-SIM and identical dual-SIM must NOT diverge
    prop_has_divergent_slots "cn" && echo "ERR_SINGLE"
    prop_has_divergent_slots "cn,cn" && echo "ERR_SAME"
    prop_has_divergent_slots "cn," && echo "ERR_EMPTY2"

    # b) Differing dual-SIM MUST diverge
    prop_has_divergent_slots "cn,gb" || echo "ERR_DIV_SIM"
    prop_has_divergent_slots "false,true" || echo "ERR_DIV_ROAM"

    # c) Parse slot 0 (CN SIM) vs slot 1 (foreign roaming eSIM)
    parse_slot_value "cn,gb" 0 1; echo "s0_sim=$PARSED_VAL"
    parse_slot_value "false,true" 0 0; echo "s0_roam=$PARSED_VAL"
    parse_slot_value "cn,gb" 1 1; echo "s1_sim=$PARSED_VAL"
    parse_slot_value "false,true" 1 0; echo "s1_roam=$PARSED_VAL"
    parse_slot_value "cn," 1 1; echo "s1_country_fb=$PARSED_VAL"
    parse_slot_value ",true" 0 0; echo "s0_empty_roam=$PARSED_VAL"

    # d) Parse Android 14-17 dumpsys isub output (slot 0 active vs slot 1 active)
    ISUB_S0="  defaultDataSubId=2
  Logical SIM slot 0: subId=2
  Logical SIM slot 1: subId=4"
    echo "isub_s0=$(printf "%s\n" "$ISUB_S0" | parse_data_slot_from_isub "")"

    ISUB_S1="  [SubscriptionInfoInternal: id=2 simSlotIndex=0]
  [SubscriptionInfoInternal: id=4 simSlotIndex=1]"
    echo "isub_s1=$(printf "%s\n" "$ISUB_S1" | parse_data_slot_from_isub "4")"
' _ "$SCENE_SH" 2>&1)"
assert_contains "20_dual_sim_slot" "$DUAL_OUT" "s0_sim=cn"
assert_contains "20_dual_sim_slot" "$DUAL_OUT" "s0_roam=false"
assert_contains "20_dual_sim_slot" "$DUAL_OUT" "s1_sim=gb"
assert_contains "20_dual_sim_slot" "$DUAL_OUT" "s1_roam=true"
assert_contains "20_dual_sim_slot" "$DUAL_OUT" "s1_country_fb=cn"
assert_contains "20_dual_sim_slot" "$DUAL_OUT" "s0_empty_roam="
assert_contains "20_dual_sim_slot" "$DUAL_OUT" "isub_s0=0"
assert_contains "20_dual_sim_slot" "$DUAL_OUT" "isub_s1=1"
case "$DUAL_OUT" in
    *ERR_*)
        printf 'FAIL [20_dual_sim_slot]: unexpected ERR marker\n%s\n' "$DUAL_OUT"
        FAIL=$((FAIL + 1))
        ;;
esac
[ "$FAIL" -eq "$before" ] && pass_case "20_dual_sim_slot"

printf '\nSummary: %d passed, %d failed\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ]

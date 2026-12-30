/*
 * lite-battery-sim v1.1: Cross-device, ultra-low-power C battery capacity simulator
 *
 * Dual operating modes (hot-reloadable via SIGHUP / KSU Action):
 * - MODE=uniform (default): Symmetric coulomb-counter linear remap [100% <-> break%]
 *   for uniform per-1% mAh pacing, seamlessly handing off to 8-point silicon-carbon OCV
 *   + IR compensation [break% <-> min%] when kernel hits bottom, with physics-based
 *   coulomb-integration charging in the hidden reserve zone and full-charge reset.
 * - MODE=ondemand (optional): 100% native hardware passthrough (dumpsys battery reset)
 *   above ONDEMAND_CAP and during normal charging (preserves native SuperVOOC UI);
 *   engages only in the low-battery unlock zone when vpct > kcap.
 *
 * Ultra-low-power architecture:
 * - Pure poll() sleep without noisy system-wide netlink uevent storms
 *   (5s screen ON, 60s screen OFF, 1s only during final critical-voltage countdown)
 * - Zero shell forks; direct execv("/system/bin/dumpsys") only when overridden value changes
 * - Zero flash wear: atomic RAM snapshot in /dev/lite_batt.status (tmpfs)
 * - Sustained low-voltage safety shutdown on REAL terminal voltage (10s <= 2.85V, 180s boot guard)
 */

#define _GNU_SOURCE
#include <dirent.h>
#include <errno.h>
#include <fcntl.h>
#include <poll.h>
#include <signal.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/file.h>
#include <sys/stat.h>
#include <sys/types.h>
#include <sys/wait.h>
#include <time.h>
#include <unistd.h>

#define LOCK_PATH       "/dev/lite_batt.lock"
#define STATUS_TMP_PATH "/dev/lite_batt.status.tmp"
#define STATUS_PATH     "/dev/lite_batt.status"

#define SYS_VOLT        "/sys/class/power_supply/battery/voltage_now"
#define SYS_VOLT_OCV    "/sys/class/power_supply/battery/voltage_ocv"
#define SYS_VOLT_MAXD   "/sys/class/power_supply/battery/voltage_max_design"
#define SYS_VOLT_CCMAX  "/sys/class/power_supply/battery/constant_charge_voltage_max"
#define SYS_STATUS      "/sys/class/power_supply/battery/status"
#define SYS_CAP         "/sys/class/power_supply/battery/capacity"
#define SYS_TEMP        "/sys/class/power_supply/battery/temp"
#define SYS_CURR        "/sys/class/power_supply/battery/current_now"
#define SYS_RM_GEN      "/sys/class/power_supply/battery/charge_counter"
#define SYS_FCC_GEN     "/sys/class/power_supply/battery/charge_full"
#define SYS_DESIGN_GEN  "/sys/class/power_supply/battery/charge_full_design"
#define SYS_CYC_GEN     "/sys/class/power_supply/battery/cycle_count"

#define SYS_RM_OPLUS    "/sys/class/oplus_chg/battery/battery_rm"
#define SYS_FCC_OPLUS   "/sys/class/oplus_chg/battery/battery_fcc"
#define SYS_SOH_OPLUS   "/sys/class/oplus_chg/battery/battery_soh"
#define SYS_CYC_OPLUS   "/sys/class/oplus_chg/battery/battery_cc"
#define SYS_FFC_AGING   "/sys/class/oplus_chg/battery/aging_ffc_data"

enum {
    MODE_UNIFORM  = 0,  /* Route B (default): symmetric coulomb remap + low-V OCV handoff */
    MODE_ONDEMAND = 1   /* Route A (optional): native passthrough above ONDEMAND_CAP */
};

typedef struct {
    int mode;                  /* MODE_UNIFORM (0) or MODE_ONDEMAND (1) */
    int ondemand_cap;          /* kcap threshold for ondemand takeover (default 15) */
    int cells;                 /* 0=auto (1 or 2) */
    int min_v;                 /* per-cell mV at min_percent (default 2900) */
    int low_max_v;             /* per-cell mV at break_percent (default 3350) */
    int max_v;                 /* per-cell mV at 100%, 0=auto from hardware */
    int break_percent;         /* % at low_max_v & uniform reserve anchor (default 10) */
    int min_percent;           /* floor display % (default 2) */
    int ir_mohm;               /* discharge IR compensation in mOhm (default 35, 0=off) */
    int smooth_step;           /* max % change per update (default 1) */
    int stable_count;          /* consecutive lower voltage readings before step-down (default 3) */
    int init_period_sec;       /* initial convergence window (default 15) */
    int screen_on_interval;    /* poll interval sec when screen ON (default 5) */
    int screen_off_interval;   /* poll interval sec when screen OFF (default 60) */
    int auto_shutdown_v;       /* sustained per-cell low voltage cutoff in mV (default 2850) */
    int auto_shutdown_count;   /* consecutive 1s samples below cutoff (default 10) */
    int shutdown_max_cap;      /* only arm shutdown when kernel cap <= this (default 10) */
    int boot_guard_sec;        /* never auto-shutdown within boot uptime < this (default 180) */
    int notify_low_v;          /* low-voltage warning threshold in mV (default 3150) */
    int notify_enable;         /* 1=cmd notification, 0=off */
} Config;

typedef struct {
    int smooth_pct;
    int prev_chg;
    long long last_chg_switch_ms;
    int charge_start_kcap;
    int charge_last_delta;
    long long reserve_chg_uah;
    int full_ticks;
    int passthrough_reset;
    int stable_target;
    int stable_cnt;
} SimState;

#ifndef UNIT_TEST
static volatile sig_atomic_t g_running = 1;
static volatile sig_atomic_t g_reload = 0;

static char g_moddir[256] = "/data/adb/modules/lite_battery_sim";
static char g_cfg_path[300];
static char g_log_path[300];
static char g_backlight_path[256] = "";

static void handle_sig(int sig) {
    if (sig == SIGHUP) {
        g_reload = 1;
    } else {
        g_running = 0;
    }
}

static long long mono_ms(void) {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (long long)ts.tv_sec * 1000LL + ts.tv_nsec / 1000000LL;
}

static long boot_uptime_sec(void) {
    struct timespec ts;
    clock_gettime(CLOCK_BOOTTIME, &ts);
    return (long)ts.tv_sec;
}

static void log_msg(const char *fmt, ...) {
    struct stat st;
    if (stat(g_log_path, &st) == 0 && st.st_size > 32768) {
        if (truncate(g_log_path, 0) != 0) {
            /* best effort */
        }
    }
    FILE *f = fopen(g_log_path, "a");
    if (!f) return;
    time_t now = time(NULL);
    struct tm tm_buf;
    localtime_r(&now, &tm_buf);
    char tbuf[32];
    strftime(tbuf, sizeof(tbuf), "%Y-%m-%d %H:%M:%S", &tm_buf);
    fprintf(f, "[%s] ", tbuf);
    va_list ap;
    va_start(ap, fmt);
    vfprintf(f, fmt, ap);
    va_end(ap);
    fputc('\n', f);
    fclose(f);
}

static int read_int_file(const char *path, int fallback) {
    if (!path || path[0] == '\0') return fallback;
    int fd = open(path, O_RDONLY | O_CLOEXEC);
    if (fd < 0) return fallback;
    char buf[64];
    ssize_t n = read(fd, buf, sizeof(buf) - 1);
    close(fd);
    if (n <= 0) return fallback;
    buf[n] = '\0';
    char *end = NULL;
    long v = strtol(buf, &end, 10);
    if (end == buf) return fallback;
    return (int)v;
}

static int read_str_file(const char *path, char *out, size_t out_sz) {
    int fd = open(path, O_RDONLY | O_CLOEXEC);
    if (fd < 0) return -1;
    ssize_t n = read(fd, out, out_sz - 1);
    close(fd);
    if (n <= 0) return -1;
    out[n] = '\0';
    while (n > 0 && (out[n - 1] == '\n' || out[n - 1] == '\r' || out[n - 1] == ' ')) {
        out[--n] = '\0';
    }
    return 0;
}

static void detect_backlight_path(void) {
    const char *candidates[] = {
        "/sys/class/backlight/panel0-backlight/brightness",
        "/sys/class/leds/lcd-backlight/brightness",
        NULL
    };
    for (int i = 0; candidates[i]; i++) {
        if (access(candidates[i], R_OK) == 0) {
            snprintf(g_backlight_path, sizeof(g_backlight_path), "%s", candidates[i]);
            return;
        }
    }
    DIR *d = opendir("/sys/class/backlight");
    if (d) {
        struct dirent *de;
        while ((de = readdir(d)) != NULL) {
            if (de->d_name[0] == '.') continue;
            char p[256];
            snprintf(p, sizeof(p), "/sys/class/backlight/%s/brightness", de->d_name);
            if (access(p, R_OK) == 0) {
                snprintf(g_backlight_path, sizeof(g_backlight_path), "%s", p);
                break;
            }
        }
        closedir(d);
    }
}

static int to_mv(int raw) {
    if (raw <= 0) return 0;
    return (raw >= 100000) ? (raw / 1000) : raw;
}

static int to_ma(int raw) {
    if (raw > 25000 || raw < -25000) return raw / 1000;
    return raw;
}

static int detect_cells(const Config *c) {
    if (c->cells == 1 || c->cells == 2) return c->cells;
    int mv = to_mv(read_int_file(SYS_VOLT, 0));
    return (mv > 5200) ? 2 : 1;
}

static int detect_max_v(const Config *c, int cells) {
    if (c->max_v >= 4000 && c->max_v <= 4600) return c->max_v;

    const char *std_paths[] = {SYS_VOLT_CCMAX, SYS_VOLT_MAXD, NULL};
    for (int i = 0; std_paths[i]; i++) {
        int mv = to_mv(read_int_file(std_paths[i], 0));
        if (mv > 5200 && cells == 2) mv /= 2;
        if (mv >= 4250 && mv <= 4600) {
            int margin = (mv >= 4480) ? 40 : 20;
            int adj = mv - margin;
            if (adj < 4320) adj = 4320;
            if (adj > 4520) adj = 4520;
            return adj;
        }
    }

    char ffc_buf[128];
    if (read_str_file(SYS_FFC_AGING, ffc_buf, sizeof(ffc_buf)) == 0) {
        int vals[8] = {0}, cnt = 0;
        char *p = ffc_buf;
        while (*p && cnt < 8) {
            vals[cnt++] = atoi(p);
            char *comma = strchr(p, ',');
            if (!comma) break;
            p = comma + 1;
        }
        if (cnt >= 6 && vals[5] >= 4250 && vals[5] <= 4600) {
            int adj = vals[5] - 40;
            if (adj < 4320) adj = 4320;
            if (adj > 4520) adj = 4520;
            return adj;
        }
    }

    if (access(SYS_SOH_OPLUS, R_OK) == 0) {
        int mv = to_mv(read_int_file(SYS_VOLT_OCV, 0));
        if (mv > 5200 && cells == 2) mv /= 2;
        if (mv >= 4350 && mv <= 4600) {
            int adj = mv - 40;
            if (adj < 4320) adj = 4320;
            if (adj > 4520) adj = 4520;
            return adj;
        }
    }
    return 4450;
}

static int run_cmd(const char *exe, char *const argv[]) {
    pid_t pid = fork();
    if (pid < 0) return -1;
    if (pid == 0) {
        int devnull = open("/dev/null", O_RDWR);
        if (devnull >= 0) {
            dup2(devnull, STDIN_FILENO);
            dup2(devnull, STDOUT_FILENO);
            dup2(devnull, STDERR_FILENO);
            if (devnull > 2) close(devnull);
        }
        execv(exe, argv);
        _exit(127);
    }
    int status = 0;
    while (waitpid(pid, &status, 0) < 0) {
        if (errno != EINTR) return -1;
    }
    return WIFEXITED(status) ? WEXITSTATUS(status) : -1;
}

static void dumpsys_battery_reset(void) {
    char *argv[] = {"dumpsys", "battery", "reset", NULL};
    run_cmd("/system/bin/dumpsys", argv);
}

static int dumpsys_battery_set(const char *key, int val) {
    char vbuf[32];
    snprintf(vbuf, sizeof(vbuf), "%d", val);
    char *argv[] = {"dumpsys", "battery", "set", (char *)key, vbuf, NULL};
    return run_cmd("/system/bin/dumpsys", argv);
}

static void post_notify(const char *tag, const char *title, const char *text) {
    char *argv[] = {
        "cmd", "notification", "post",
        "-t", (char *)title,
        (char *)tag, (char *)text, NULL
    };
    run_cmd("/system/bin/cmd", argv);
}
#endif /* !UNIT_TEST */

static void load_defaults(Config *c) {
    c->mode = MODE_UNIFORM;
    c->ondemand_cap = 15;
    c->cells = 0;               /* auto */
    c->min_v = 2900;
    c->low_max_v = 3350;
    c->max_v = 0;               /* auto from hardware */
    c->break_percent = 10;
    c->min_percent = 2;
    c->ir_mohm = 35;
    c->smooth_step = 1;
    c->stable_count = 3;
    c->init_period_sec = 15;
    c->screen_on_interval = 5;
    c->screen_off_interval = 60;
    c->auto_shutdown_v = 2850;
    c->auto_shutdown_count = 10;
    c->shutdown_max_cap = 10;
    c->boot_guard_sec = 180;
    c->notify_low_v = 3150;
    c->notify_enable = 1;
}

#ifndef UNIT_TEST
static void trim_ws(char *s) {
    char *p = s;
    while (*p == ' ' || *p == '\t') p++;
    if (p != s) memmove(s, p, strlen(p) + 1);
    size_t len = strlen(s);
    while (len > 0 && (s[len - 1] == ' ' || s[len - 1] == '\t' || s[len - 1] == '\r' || s[len - 1] == '\n')) {
        s[--len] = '\0';
    }
}

static void load_config(Config *c) {
    load_defaults(c);
    FILE *f = fopen(g_cfg_path, "r");
    if (!f) return;
    char line[256];
    while (fgets(line, sizeof(line), f)) {
        char *p = line;
        while (*p == ' ' || *p == '\t') p++;
        if (*p == '#' || *p == '\n' || *p == '\r' || *p == '\0') continue;
        char *eq = strchr(p, '=');
        if (!eq) continue;
        *eq = '\0';
        char *k = p;
        char *v = eq + 1;
        char *hash = strchr(v, '#');
        if (hash) *hash = '\0';
        trim_ws(k);
        trim_ws(v);
        int iv = atoi(v);

        if (strcmp(k, "MODE") == 0) {
            if (strcmp(v, "ondemand") == 0 || strcmp(v, "1") == 0) c->mode = MODE_ONDEMAND;
            else c->mode = MODE_UNIFORM;
        } else if (strcmp(k, "ONDEMAND_CAP") == 0) {
            c->ondemand_cap = (iv >= 5 && iv <= 50) ? iv : 15;
        } else if (strcmp(k, "CELLS") == 0) c->cells = iv;
        else if (strcmp(k, "MIN_V") == 0) c->min_v = iv;
        else if (strcmp(k, "LOW_MAX_V") == 0) c->low_max_v = iv;
        else if (strcmp(k, "MAX_V") == 0) c->max_v = iv;
        else if (strcmp(k, "BREAK_PERCENT") == 0) c->break_percent = (iv >= 5 && iv <= 25) ? iv : 10;
        else if (strcmp(k, "MIN_PERCENT") == 0) c->min_percent = iv;
        else if (strcmp(k, "IR_MOHM") == 0) c->ir_mohm = (iv >= 0 && iv <= 150) ? iv : 35;
        else if (strcmp(k, "SMOOTH_STEP") == 0) c->smooth_step = iv > 0 ? iv : 1;
        else if (strcmp(k, "STABLE_COUNT") == 0) c->stable_count = iv > 0 ? iv : 1;
        else if (strcmp(k, "INIT_PERIOD_SEC") == 0) c->init_period_sec = iv >= 0 ? iv : 15;
        else if (strcmp(k, "SCREEN_ON_INTERVAL") == 0) c->screen_on_interval = iv >= 1 ? iv : 5;
        else if (strcmp(k, "SCREEN_OFF_INTERVAL") == 0) c->screen_off_interval = iv >= 5 ? iv : 60;
        else if (strcmp(k, "AUTO_SHUTDOWN_V") == 0) c->auto_shutdown_v = iv;
        else if (strcmp(k, "AUTO_SHUTDOWN_COUNT") == 0) c->auto_shutdown_count = iv >= 3 ? iv : 10;
        else if (strcmp(k, "SHUTDOWN_MAX_CAP") == 0) c->shutdown_max_cap = iv;
        else if (strcmp(k, "BOOT_GUARD_SEC") == 0) c->boot_guard_sec = iv >= 60 ? iv : 180;
        else if (strcmp(k, "NOTIFY_LOW_V") == 0) c->notify_low_v = iv;
        else if (strcmp(k, "NOTIFY_ENABLE") == 0) c->notify_enable = iv ? 1 : 0;
    }
    fclose(f);
    if (c->min_percent < 1) c->min_percent = 1;
    if (c->min_percent >= c->break_percent) c->min_percent = c->break_percent - 1;
    if (c->low_max_v <= c->min_v) c->low_max_v = c->min_v + 100;
}
#endif /* !UNIT_TEST */

static int clamp_pct(const Config *c, int p) {
    if (p < c->min_percent) return c->min_percent;
    if (p > 100) return 100;
    return p;
}

/* Symmetric coulomb-counter linear remap: kernel [0..100] -> [break_percent..100] */
static int map_coulomb_uniform(const Config *c, int kcap) {
    if (kcap <= 0) return c->break_percent;
    if (kcap >= 100) return 100;
    int p = c->break_percent + ((100 - c->break_percent) * kcap + 50) / 100;
    if (p < c->break_percent) p = c->break_percent;
    if (p > 100) p = 100;
    return p;
}

/* 8-point silicon-carbon / Li-ion discharge OCV curve normalized to [min_v, low_max_v, eff_max_v] */
static int calc_ocv_percent(const Config *c, int eff_max_v, int ocv_mv) {
    if (ocv_mv <= c->min_v) return c->min_percent;
    if (ocv_mv >= eff_max_v) return 100;

    if (ocv_mv <= c->low_max_v) {
        int span = c->low_max_v - c->min_v;
        int pspan = c->break_percent - c->min_percent;
        int mid_v = c->min_v + (span * 55) / 100;
        int mid_p = c->min_percent + (pspan * 50) / 100;
        int p;
        if (ocv_mv <= mid_v) {
            p = c->min_percent + (ocv_mv - c->min_v) * (mid_p - c->min_percent) / (mid_v - c->min_v);
        } else {
            p = mid_p + (ocv_mv - mid_v) * (c->break_percent - mid_p) / (c->low_max_v - mid_v);
        }
        if (p < c->min_percent) p = c->min_percent;
        if (p > c->break_percent) p = c->break_percent;
        return p;
    }

    static const int vf[7] = {0, 200, 320, 430, 590, 780, 1000};
    static const int pf[7] = {0, 111, 278, 500, 722, 889, 1000};
    int span = eff_max_v - c->low_max_v;
    int pos = (int)((long long)(ocv_mv - c->low_max_v) * 1000LL / span);
    if (pos < 0) pos = 0;
    if (pos > 1000) pos = 1000;

    int p_permille = 1000;
    for (int i = 0; i < 6; i++) {
        if (pos <= vf[i + 1]) {
            p_permille = pf[i] + (pos - vf[i]) * (pf[i + 1] - pf[i]) / (vf[i + 1] - vf[i]);
            break;
        }
    }
    int p = c->break_percent + ((100 - c->break_percent) * p_permille + 500) / 1000;
    if (p < c->break_percent) p = c->break_percent;
    if (p > 100) p = 100;
    return p;
}

/* Pure simulation step (side-effect free; returns 1 if passthrough reset should be active). */
static int sim_step(const Config *cfg, SimState *st, int eff_max_v,
                    int ocv_mv, int kcap, int curr_ma, int is_chg, int is_full,
                    int fcc_mah, long long now_ms, long long dt_ms, int in_init) {
    int vpct = calc_ocv_percent(cfg, eff_max_v, ocv_mv);
    int mc = map_coulomb_uniform(cfg, kcap);

    /* 1. Initial percentage selection */
    if (st->smooth_pct < 0) {
        int init_p;
        if (cfg->mode == MODE_ONDEMAND) {
            if (is_chg || kcap > cfg->ondemand_cap) {
                init_p = kcap;
            } else {
                init_p = (vpct > kcap) ? vpct : kcap;
            }
        } else {
            /* MODE_UNIFORM */
            if (is_full || kcap >= 100) {
                init_p = 100;
            } else if (is_chg) {
                init_p = (kcap >= 2) ? mc : (vpct > cfg->break_percent ? cfg->break_percent : vpct);
            } else {
                if (kcap >= 2) {
                    init_p = (ocv_mv <= cfg->low_max_v && vpct < mc) ? vpct : mc;
                } else {
                    init_p = (vpct > cfg->break_percent + 1) ? (cfg->break_percent + 1) : vpct;
                }
            }
        }
        st->smooth_pct = clamp_pct(cfg, init_p);
        st->prev_chg = is_chg;
        st->last_chg_switch_ms = now_ms;
        st->charge_start_kcap = kcap;
        st->charge_last_delta = 0;
        st->reserve_chg_uah = 0;
        st->full_ticks = 0;
        st->stable_cnt = 0;
        st->stable_target = -1;
        if (cfg->mode == MODE_ONDEMAND && st->smooth_pct == kcap && (is_chg || kcap > cfg->ondemand_cap)) {
            st->passthrough_reset = 1;
        } else if ((is_full || kcap >= 100) && st->smooth_pct >= 100) {
            st->passthrough_reset = 1;
        } else {
            st->passthrough_reset = 0;
        }
        return st->passthrough_reset;
    }

    /* 2. Debounced charge/discharge transition (1000ms) */
    if (is_chg != st->prev_chg && (now_ms - st->last_chg_switch_ms) >= 1000) {
        st->prev_chg = is_chg;
        st->last_chg_switch_ms = now_ms;
        st->stable_cnt = 0;
        st->stable_target = -1;
        st->full_ticks = 0;
        st->reserve_chg_uah = 0;
        if (is_chg) {
            st->charge_start_kcap = kcap;
            st->charge_last_delta = 0;
        }
    }

    /* 3. Mode-specific charge & discharge update */
    if (cfg->mode == MODE_ONDEMAND) {
        if (st->prev_chg) {
            if (st->smooth_pct <= kcap) {
                st->smooth_pct = clamp_pct(cfg, kcap);
                st->passthrough_reset = 1;
            } else {
                st->passthrough_reset = 0;
                int delta = kcap - st->charge_start_kcap;
                if (delta > st->charge_last_delta) {
                    int offset = st->smooth_pct - kcap;
                    int ratio = 1 + (offset / 15);
                    int inc = delta - st->charge_last_delta;
                    if (inc >= ratio) {
                        int add = inc / ratio;
                        if (add > cfg->smooth_step) add = cfg->smooth_step;
                        st->smooth_pct = clamp_pct(cfg, st->smooth_pct + add);
                        st->charge_last_delta += add * ratio;
                    }
                }
                if (st->smooth_pct <= kcap) {
                    st->smooth_pct = clamp_pct(cfg, kcap);
                    st->passthrough_reset = 1;
                }
            }
        } else {
            /* ONDEMAND discharge */
            if (kcap > cfg->ondemand_cap && st->smooth_pct == kcap) {
                st->stable_cnt = 0;
                st->stable_target = -1;
                st->passthrough_reset = 1;
            } else {
                int target = (kcap > cfg->ondemand_cap) ? kcap : (vpct > kcap ? vpct : kcap);
                target = clamp_pct(cfg, target);
                if (target == kcap && st->smooth_pct == kcap) {
                    st->passthrough_reset = 1;
                } else {
                    st->passthrough_reset = 0;
                    int need_stable = (kcap > cfg->ondemand_cap) ? 1 : cfg->stable_count;
                    if (in_init) need_stable = 2;
                    if (target < st->smooth_pct) {
                        if (target <= st->stable_target || st->stable_target < 0) {
                            st->stable_cnt++;
                            st->stable_target = target;
                        } else {
                            st->stable_target = target;
                            st->stable_cnt = 1;
                        }
                        if (st->stable_cnt >= need_stable) {
                            int drop = st->smooth_pct - target;
                            if (drop > cfg->smooth_step) drop = cfg->smooth_step;
                            st->smooth_pct = clamp_pct(cfg, st->smooth_pct - drop);
                            st->stable_cnt = 0;
                            st->stable_target = -1;
                        }
                    } else {
                        st->stable_cnt = 0;
                        st->stable_target = -1;
                    }
                    if (st->smooth_pct == kcap && (kcap > cfg->ondemand_cap || target == kcap)) {
                        st->passthrough_reset = 1;
                    }
                }
            }
        }
        return st->passthrough_reset;
    }

    /* MODE_UNIFORM (Route B, default) */
    if (st->prev_chg) {
        if ((is_full || kcap >= 100) && st->smooth_pct >= 100) {
            st->full_ticks++;
            if (st->full_ticks >= 2) {
                st->passthrough_reset = 1;
            }
        } else {
            st->full_ticks = 0;
            st->passthrough_reset = 0;
            if (kcap >= 2) {
                st->reserve_chg_uah = 0;
                int chg_target = mc;
                if (st->smooth_pct < chg_target) {
                    int diff = chg_target - st->smooth_pct;
                    int step = diff < cfg->smooth_step ? diff : cfg->smooth_step;
                    st->smooth_pct = clamp_pct(cfg, st->smooth_pct + step);
                } else if (st->smooth_pct > chg_target) {
                    int delta = kcap - st->charge_start_kcap;
                    if (delta > st->charge_last_delta) {
                        int offset = st->smooth_pct - chg_target;
                        int ratio = 1 + (offset / 15);
                        int inc = delta - st->charge_last_delta;
                        if (inc >= ratio) {
                            int add = inc / ratio;
                            if (add > cfg->smooth_step) add = cfg->smooth_step;
                            st->smooth_pct = clamp_pct(cfg, st->smooth_pct + add);
                            st->charge_last_delta += add * ratio;
                        }
                    }
                }
            } else {
                /* kcap <= 1: refilling hidden reserve [min_percent .. break_percent] via coulomb integration */
                if (st->smooth_pct < cfg->break_percent && dt_ms > 0) {
                    int abs_ma = curr_ma < 0 ? -curr_ma : curr_ma;
                    if (abs_ma > 100) {
                        int eff_fcc = (fcc_mah >= 1500 && fcc_mah <= 15000) ? fcc_mah : 5000;
                        long long one_pct_uah = (long long)eff_fcc * 10LL; /* fcc/100 mAh = fcc*10 uAh */
                        st->reserve_chg_uah += ((long long)abs_ma * dt_ms) / 3600LL;
                        if (st->reserve_chg_uah >= one_pct_uah) {
                            int steps = (int)(st->reserve_chg_uah / one_pct_uah);
                            if (steps > cfg->smooth_step) steps = cfg->smooth_step;
                            st->reserve_chg_uah -= (long long)steps * one_pct_uah;
                            int next_p = st->smooth_pct + steps;
                            if (next_p > cfg->break_percent) next_p = cfg->break_percent;
                            st->smooth_pct = clamp_pct(cfg, next_p);
                        }
                    }
                }
            }
        }
    } else {
        /* MODE_UNIFORM discharge */
        st->full_ticks = 0;
        st->reserve_chg_uah = 0;
        int target;
        int voltage_driven = 0;
        if (kcap >= 2) {
            if (ocv_mv <= cfg->low_max_v && vpct < mc) {
                target = vpct;
                voltage_driven = 1;
            } else {
                target = mc;
            }
        } else {
            /* kcap <= 1: coulomb counter bottomed out -> hand off to silicon-carbon OCV curve */
            target = vpct;
            voltage_driven = 1;
        }
        target = clamp_pct(cfg, target);

        /* At 100% matching kernel 100%, stay passthrough until kcap actually drops */
        if (st->smooth_pct >= 100 && kcap >= 100 && target >= 100) {
            st->passthrough_reset = 1;
            return st->passthrough_reset;
        }
        st->passthrough_reset = 0;

        int need_stable = voltage_driven ? cfg->stable_count : 1;
        if (in_init && target != st->smooth_pct) {
            if (target == st->stable_target) st->stable_cnt++;
            else { st->stable_target = target; st->stable_cnt = 1; }
            if (st->stable_cnt >= 2) {
                int diff = target - st->smooth_pct;
                if (diff > cfg->smooth_step) diff = cfg->smooth_step;
                if (diff < -cfg->smooth_step) diff = -cfg->smooth_step;
                st->smooth_pct = clamp_pct(cfg, st->smooth_pct + diff);
                st->stable_cnt = 0;
            }
        } else if (target < st->smooth_pct) {
            if (target <= st->stable_target || st->stable_target < 0) {
                st->stable_cnt++;
                st->stable_target = target;
            } else {
                st->stable_target = target;
                st->stable_cnt = 1;
            }
            if (st->stable_cnt >= need_stable) {
                int drop = st->smooth_pct - target;
                if (drop > cfg->smooth_step) drop = cfg->smooth_step;
                st->smooth_pct = clamp_pct(cfg, st->smooth_pct - drop);
                st->stable_cnt = 0;
                st->stable_target = -1;
            }
        } else {
            st->stable_cnt = 0;
            st->stable_target = -1;
        }
    }

    return st->passthrough_reset;
}

#ifndef UNIT_TEST

static int g_cached_fcc = 0;

static void write_status_snapshot(int mode, int cells, int eff_max_v, int mv, int ocv_mv,
                                  int curr_ma, int temp_dc, const char *status_str,
                                  int sim_pct, int kcap, int vpct, int mapped_kcap,
                                  int screen_on, int interval, unsigned long ticks,
                                  int is_reset, int low_v_cnt, int force_slow_refresh) {
    static long long last_slow_ms = 0;
    static int c_rm = 0, c_fcc = 0, c_soh = -1, c_cyc = -1;
    long long now = mono_ms();
    if (force_slow_refresh || last_slow_ms == 0 || (now - last_slow_ms) >= 300000LL) {
        c_fcc = read_int_file(SYS_FCC_OPLUS, -1);
        if (c_fcc < 0) c_fcc = read_int_file(SYS_FCC_GEN, 0) / 1000;
        g_cached_fcc = c_fcc;
        int design = read_int_file(SYS_DESIGN_GEN, 0) / 1000;
        c_soh = read_int_file(SYS_SOH_OPLUS, -1);
        if (c_soh < 0 && design > 0 && c_fcc > 0) c_soh = (c_fcc * 100) / design;
        c_cyc = read_int_file(SYS_CYC_GEN, -1);
        if (c_cyc < 0) c_cyc = read_int_file(SYS_CYC_OPLUS, -1);
        last_slow_ms = now;
    }
    if (screen_on || force_slow_refresh || c_rm == 0) {
        int rm = read_int_file(SYS_RM_OPLUS, -1);
        if (rm < 0) rm = read_int_file(SYS_RM_GEN, 0) / 1000;
        c_rm = rm;
    }

    FILE *f = fopen(STATUS_TMP_PATH, "w");
    if (!f) return;
    fprintf(f,
            "pid=%d\n"
            "mode='%s'\n"
            "cells=%d\n"
            "eff_max_v=%d\n"
            "status='%s'\n"
            "voltage_mv=%d\n"
            "ocv_est_mv=%d\n"
            "current_ma=%d\n"
            "temp_dc=%d\n"
            "sim_percent=%d\n"
            "kernel_percent=%d\n"
            "mapped_kcap=%d\n"
            "voltage_percent=%d\n"
            "rm_mah=%d\n"
            "fcc_mah=%d\n"
            "soh=%d\n"
            "cycles=%d\n"
            "screen_on=%d\n"
            "poll_sec=%d\n"
            "ticks=%lu\n"
            "passthrough_reset=%d\n"
            "low_v_cnt=%d\n",
            (int)getpid(), (mode == MODE_ONDEMAND ? "ondemand" : "uniform"),
            cells, eff_max_v, status_str, mv, ocv_mv, curr_ma, temp_dc,
            sim_pct, kcap, mapped_kcap, vpct, c_rm, c_fcc, c_soh, c_cyc,
            screen_on, interval, ticks, is_reset, low_v_cnt);
    fclose(f);
    rename(STATUS_TMP_PATH, STATUS_PATH);
}

int main(int argc, char **argv) {
    if (argc > 1 && argv[1][0] != '\0') {
        snprintf(g_moddir, sizeof(g_moddir), "%s", argv[1]);
    }
    snprintf(g_cfg_path, sizeof(g_cfg_path), "%s/config.conf", g_moddir);
    snprintf(g_log_path, sizeof(g_log_path), "%s/service.log", g_moddir);

    int lock_fd = open(LOCK_PATH, O_CREAT | O_RDWR | O_CLOEXEC, 0644);
    if (lock_fd < 0 || flock(lock_fd, LOCK_EX | LOCK_NB) != 0) {
        return 0;
    }
    if (ftruncate(lock_fd, 0) != 0) { /* ignore */ }
    dprintf(lock_fd, "%d\n", (int)getpid());

    struct sigaction sa;
    memset(&sa, 0, sizeof(sa));
    sa.sa_handler = handle_sig;
    sigaction(SIGTERM, &sa, NULL);
    sigaction(SIGINT, &sa, NULL);
    sigaction(SIGHUP, &sa, NULL);

    detect_backlight_path();

    Config cfg;
    load_config(&cfg);
    int cells = detect_cells(&cfg);
    int eff_max_v = detect_max_v(&cfg, cells);
    if (eff_max_v <= cfg.low_max_v + 200) eff_max_v = cfg.low_max_v + 500;

    long long start_ms = mono_ms();
    log_msg("started v1.1 pid=%d mode=%s cells=%d min_v=%d low_max=%d max_v=%d(%s) ir=%dmOhm sd=%d on=%ds off=%ds",
            (int)getpid(), cfg.mode == MODE_ONDEMAND ? "ondemand" : "uniform",
            cells, cfg.min_v, cfg.low_max_v, eff_max_v,
            cfg.max_v ? "cfg" : "auto", cfg.ir_mohm, cfg.auto_shutdown_v,
            cfg.screen_on_interval, cfg.screen_off_interval);

    SimState st;
    memset(&st, 0, sizeof(st));
    st.smooth_pct = -1;
    st.prev_chg = -1;
    st.stable_target = -1;

    int applied_reset = -1;
    int last_reported_pct = -1;
    int last_reported_chg = -1;
    int last_reported_temp = -9999;

    int low_v_cnt = 0;
    int low_v_notified = 0;
    unsigned long ticks = 0;
    long long last_sample_ms = 0;

    while (g_running) {
        int did_reload = 0;
        if (g_reload) {
            g_reload = 0;
            did_reload = 1;
            int old_mode = cfg.mode;
            load_config(&cfg);
            cells = detect_cells(&cfg);
            eff_max_v = detect_max_v(&cfg, cells);
            if (eff_max_v <= cfg.low_max_v + 200) eff_max_v = cfg.low_max_v + 500;
            if (old_mode != cfg.mode) {
                /* Re-anchor cleanly on mode switch */
                st.smooth_pct = -1;
                applied_reset = -1;
                last_reported_pct = -1;
                last_reported_chg = -1;
            }
            log_msg("reloaded cfg mode=%s cells=%d min_v=%d max_v=%d ir=%dmOhm sd=%d on=%ds off=%ds",
                    cfg.mode == MODE_ONDEMAND ? "ondemand" : "uniform",
                    cells, cfg.min_v, eff_max_v, cfg.ir_mohm, cfg.auto_shutdown_v,
                    cfg.screen_on_interval, cfg.screen_off_interval);
        }

        long long now_ms = mono_ms();
        long long dt_ms = (last_sample_ms > 0) ? (now_ms - last_sample_ms) : 0;
        last_sample_ms = now_ms;
        ticks++;

        int mv_raw = to_mv(read_int_file(SYS_VOLT, 0));
        int mv = (cells == 2 && mv_raw > 5200) ? (mv_raw / 2) : mv_raw;
        int kcap = read_int_file(SYS_CAP, 0);
        int temp_dc = read_int_file(SYS_TEMP, 250);
        int curr_ma = to_ma(read_int_file(SYS_CURR, 0));
        int screen_on = g_backlight_path[0] ? (read_int_file(g_backlight_path, 1) > 0 ? 1 : 0) : 1;

        char status_str[32] = "Unknown";
        read_str_file(SYS_STATUS, status_str, sizeof(status_str));
        int is_full = (strcmp(status_str, "Full") == 0);
        int is_chg = (strcmp(status_str, "Charging") == 0 || is_full) ? 1 : 0;

        int ocv_mv = mv;
        if (!is_chg && cfg.ir_mohm > 0 && mv > 1000) {
            int abs_ma = curr_ma < 0 ? -curr_ma : curr_ma;
            int ir_comp = (abs_ma * cfg.ir_mohm) / 1000;
            if (ir_comp > 180) ir_comp = 180;
            ocv_mv = mv + ir_comp;
        }
        int vpct = calc_ocv_percent(&cfg, eff_max_v, ocv_mv);
        int mapped_kcap = map_coulomb_uniform(&cfg, kcap);
        int was_init = (st.smooth_pct < 0);
        int old_chg = st.prev_chg;
        int in_init = ((now_ms - start_ms) < (long long)cfg.init_period_sec * 1000LL);

        int want_reset = sim_step(&cfg, &st, eff_max_v, ocv_mv, kcap, curr_ma,
                                  is_chg, is_full, g_cached_fcc, now_ms, dt_ms, in_init);

        if (was_init) {
            log_msg("init mode=%s sim=%d%% (v=%dmV ocv=%dmV->%d%% kcap=%d%% mapped=%d%% status=%s reset=%d)",
                    cfg.mode == MODE_ONDEMAND ? "ondemand" : "uniform",
                    st.smooth_pct, mv, ocv_mv, vpct, kcap, mapped_kcap, status_str, want_reset);
        } else if (st.prev_chg != old_chg) {
            log_msg("state switch: %s -> %s (sim=%d%% kcap=%d%% v=%dmV reset=%d)",
                    old_chg ? "CHG" : "DISCHG", st.prev_chg ? "CHG" : "DISCHG",
                    st.smooth_pct, kcap, mv, want_reset);
        }

        if (st.prev_chg && mv > cfg.notify_low_v + 150) {
            low_v_notified = 0;
        }

        /* Sync to Android BatteryService ONLY on real state transitions */
        if (want_reset) {
            if (applied_reset != 1) {
                dumpsys_battery_reset();
                applied_reset = 1;
                last_reported_pct = -1;
                last_reported_chg = -1;
                last_reported_temp = -9999;
                log_msg("passthrough -> dumpsys battery reset (sim=%d%% kcap=%d%% status=%s)",
                        st.smooth_pct, kcap, status_str);
            }
        } else {
            applied_reset = 0;
            if (st.prev_chg != last_reported_chg) {
                int ok;
                if (st.prev_chg) {
                    ok = (dumpsys_battery_set("status", 2) == 0);
                    dumpsys_battery_set("ac", 1);
                    dumpsys_battery_set("usb", 0);
                } else {
                    ok = (dumpsys_battery_set("status", 3) == 0);
                    dumpsys_battery_set("ac", 0);
                    dumpsys_battery_set("usb", 0);
                }
                if (ok) last_reported_chg = st.prev_chg;
            }
            if (st.smooth_pct != last_reported_pct) {
                if (dumpsys_battery_set("level", st.smooth_pct) == 0) {
                    last_reported_pct = st.smooth_pct;
                }
            }
            if (abs(temp_dc - last_reported_temp) >= 10) {
                if (dumpsys_battery_set("temp", temp_dc) == 0) {
                    last_reported_temp = temp_dc;
                }
            }
        }

        /* Low-voltage warning & sustained safety shutdown (uses REAL terminal mv, never IR-inflated) */
        int urgent_1s = 0;
        if (!st.prev_chg && mv > 1000 && kcap <= cfg.shutdown_max_cap) {
            if (cfg.notify_enable && !low_v_notified && mv <= cfg.notify_low_v) {
                char msg[96];
                snprintf(msg, sizeof(msg), "当前电压 %.2fV，请及时充电", mv / 1000.0);
                post_notify("lite_batt_low", "电池电压偏低", msg);
                low_v_notified = 1;
                log_msg("low voltage warning: %dmV (kcap=%d%%)", mv, kcap);
            }
            if (mv <= cfg.auto_shutdown_v && boot_uptime_sec() >= cfg.boot_guard_sec) {
                urgent_1s = 1;
                low_v_cnt++;
                log_msg("critical voltage %dmV <= %dmV (%d/%d)",
                        mv, cfg.auto_shutdown_v, low_v_cnt, cfg.auto_shutdown_count);
                if (low_v_cnt >= cfg.auto_shutdown_count) {
                    if (cfg.notify_enable) {
                        post_notify("lite_batt_sd", "电池电压过低", "即将安全关机以保护电池");
                    }
                    log_msg("triggering safe shutdown at %dmV", mv);
                    dumpsys_battery_reset();
                    char *sd_argv[] = {"svc", "power", "shutdown", NULL};
                    run_cmd("/system/bin/svc", sd_argv);
                    sleep(3);
                    char *rb_argv[] = {"reboot", "-p", NULL};
                    run_cmd("/system/bin/reboot", rb_argv);
                    break;
                }
            } else if (mv > cfg.auto_shutdown_v + 30) {
                low_v_cnt = 0;
            }
        } else {
            low_v_cnt = 0;
        }

        int interval = urgent_1s ? 1 : (screen_on ? cfg.screen_on_interval : cfg.screen_off_interval);
        write_status_snapshot(cfg.mode, cells, eff_max_v, mv, ocv_mv, curr_ma, temp_dc, status_str,
                              st.smooth_pct, kcap, vpct, mapped_kcap, screen_on, interval,
                              ticks, st.passthrough_reset, low_v_cnt, did_reload);

        if (g_running && !g_reload) {
            poll(NULL, 0, interval * 1000);
        }
    }

    log_msg("stopping -> dumpsys battery reset");
    dumpsys_battery_reset();
    unlink(STATUS_PATH);
    close(lock_fd);
    return 0;
}

#else /* UNIT_TEST */
#include <assert.h>

static void test_uniform_full_cycle(void) {
    Config cfg;
    load_defaults(&cfg);
    cfg.mode = MODE_UNIFORM;
    SimState st;
    memset(&st, 0, sizeof(st));
    st.smooth_pct = -1;
    st.prev_chg = -1;
    st.stable_target = -1;

    long long t = 100000;
    /* 1. Start discharging at kcap=100, v=4450 -> passthrough 100% */
    int r = sim_step(&cfg, &st, 4490, 4450, 100, 400, 0, 0, 5370, t, 5000, 0);
    assert(st.smooth_pct == 100 && r == 1);

    /* 2. Uniform coulomb discharge 100 -> 2 (ignores mid-range voltage wobble!) */
    int prev = 100;
    for (int k = 99; k >= 2; k--) {
        t += 5000;
        r = sim_step(&cfg, &st, 4490, 3800, k, 800, 0, 0, 5370, t, 5000, 0);
        assert(r == 0);
        assert(st.smooth_pct <= prev);
        assert(prev - st.smooth_pct <= 1);
        prev = st.smooth_pct;
    }
    assert(st.smooth_pct == 12); /* 10 + 0.9*2 = 12% */

    /* 3. kcap hits 1% while cell is still at 3400mV -> smoothly hands off to OCV curve down to 2900mV (2%) */
    int volts[] = {3350, 3250, 3150, 3050, 2950, 2900};
    for (int i = 0; i < 6; i++) {
        for (int rep = 0; rep < 12; rep++) {
            t += 5000;
            r = sim_step(&cfg, &st, 4490, volts[i], 1, 600, 0, 0, 5370, t, 5000, 0);
            assert(r == 0);
            assert(st.smooth_pct <= prev);
            prev = st.smooth_pct;
        }
    }
    assert(st.smooth_pct == 2);

    /* 4. Plug in charger at 2% (kcap=1%, 5000mA fast charge) -> coulomb integrates reserve up to 10% */
    t += 5000;
    sim_step(&cfg, &st, 4490, 3200, 1, -5000, 1, 0, 5370, t, 5000, 0);
    for (int step = 0; step < 80; step++) {
        t += 5000;
        sim_step(&cfg, &st, 4490, 3500, 1, -5000, 1, 0, 5370, t, 5000, 0);
    }
    assert(st.smooth_pct == 10); /* capped cleanly at break_percent while kcap<=1 */

    /* 5. kcap wakes up 2 -> 100 -> symmetric uniform climb to 100% + reset on Full */
    for (int k = 2; k <= 100; k++) {
        t += 5000;
        sim_step(&cfg, &st, 4490, 4100, k, -4000, 1, (k == 100), 5370, t, 5000, 0);
    }
    t += 5000;
    r = sim_step(&cfg, &st, 4490, 4460, 100, -200, 1, 1, 5370, t, 5000, 0);
    t += 5000;
    r = sim_step(&cfg, &st, 4490, 4460, 100, -100, 1, 1, 5370, t, 5000, 0);
    assert(st.smooth_pct == 100 && r == 1);
    printf("PASS test_uniform_full_cycle\n");
}

static void test_ondemand_cycle(void) {
    Config cfg;
    load_defaults(&cfg);
    cfg.mode = MODE_ONDEMAND;
    SimState st;
    memset(&st, 0, sizeof(st));
    st.smooth_pct = -1;
    st.prev_chg = -1;
    st.stable_target = -1;

    long long t = 100000;
    /* 1. Above 15%: ALWAYS native passthrough */
    for (int k = 80; k >= 16; k--) {
        t += 5000;
        int r = sim_step(&cfg, &st, 4490, 4100, k, 500, 0, 0, 5370, t, 5000, 0);
        assert(r == 1);
        assert(st.smooth_pct == k);
    }

    /* 2. Drop to kcap=5% with v=3550mV (vpct ~18% > kcap) -> engages takeover */
    t += 5000;
    int r = sim_step(&cfg, &st, 4490, 3550, 5, 500, 0, 0, 5370, t, 5000, 0);
    assert(r == 0);
    assert(st.smooth_pct == 16);

    /* 3. Voltage falls to 2900mV -> steps smoothly down to 2% */
    for (int rep = 0; rep < 60; rep++) {
        t += 5000;
        r = sim_step(&cfg, &st, 4490, 2900, 1, 500, 0, 0, 5370, t, 5000, 0);
    }
    assert(st.smooth_pct == 2 && r == 0);

    /* 4. Plug in charger: once kcap catches up to sim, immediately returns to native passthrough! */
    t += 5000;
    sim_step(&cfg, &st, 4490, 3400, 1, -4000, 1, 0, 5370, t, 5000, 0);
    t += 5000;
    r = sim_step(&cfg, &st, 4490, 3600, 3, -4000, 1, 0, 5370, t, 5000, 0);
    assert(st.smooth_pct == 3 && r == 1);
    printf("PASS test_ondemand_cycle\n");
}

int main(void) {
    test_uniform_full_cycle();
    test_ondemand_cycle();
    printf("ALL_BATT_SIM_TESTS_PASSED\n");
    return 0;
}
#endif

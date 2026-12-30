/*
 * lite-battery-sim: Cross-device, Netlink event-driven C battery capacity simulator
 *
 * Engineering highlights:
 * - Zero busy-polling: Linux NETLINK_KOBJECT_UEVENT + poll() wakes instantly on
 *   power_supply events and sleeps deeply (30s fallback when screen OFF, 3s when ON)
 * - Zero shell forks: direct fork()+execv("/system/bin/dumpsys") only on value change
 * - Zero flash wear: atomic RAM snapshot in /dev/lite_batt.status (tmpfs)
 * - Cross-device auto-detection: single/dual cell, hardware OCV max voltage ceiling,
 *   backlight node discovery, mA/uA current normalization, OPlus/generic sysfs fallback
 * - 8-point silicon-carbon / Li-ion discharge OCV curve + IR internal resistance compensation
 * - Sustained low-voltage safety shutdown (10s continuous below cutoff, 180s boot guard)
 * - SIGHUP hot config reload; SIGTERM/SIGINT automatic `dumpsys battery reset`
 */

#define _GNU_SOURCE
#include <dirent.h>
#include <errno.h>
#include <fcntl.h>
#include <linux/netlink.h>
#include <poll.h>
#include <signal.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/file.h>
#include <sys/socket.h>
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

typedef struct {
    int cells;                 /* 0=auto (1 or 2) */
    int min_v;                 /* per-cell mV at min_percent (default 2900) */
    int low_max_v;             /* per-cell mV at break_percent (default 3350) */
    int max_v;                 /* per-cell mV at 100%, 0=auto from hardware OCV/max */
    int break_percent;         /* % at low_max_v (default 10) */
    int min_percent;           /* floor display % (default 2) */
    int ir_mohm;               /* internal resistance in mOhm for discharge IR comp (default 35, 0=off) */
    int smooth_step;           /* max % change per update (default 1) */
    int stable_count;          /* consecutive lower readings before stepping down (default 3) */
    int init_period_sec;       /* initial convergence window (default 15) */
    int screen_on_interval;    /* max fallback poll sec when screen ON (default 3) */
    int screen_off_interval;   /* max fallback poll sec when screen OFF (default 30) */
    int auto_shutdown_v;       /* sustained per-cell low voltage cutoff in mV (default 2850) */
    int auto_shutdown_count;   /* consecutive 1s samples below cutoff (default 10) */
    int shutdown_max_cap;      /* only arm shutdown when kernel cap <= this (default 10) */
    int boot_guard_sec;        /* never auto-shutdown within boot uptime < this (default 180) */
    int notify_low_v;          /* low-voltage warning notification threshold in mV (default 3150) */
    int notify_enable;         /* 1=cmd notification, 0=off */
} Config;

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
        truncate(g_log_path, 0);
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

    /* 1. Standard Linux power_supply max design voltage (never live OCV) */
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

    /* 2. OPlus / OnePlus / Realme FFC aging ceiling (field 6 in aging_ffc_data, e.g. 4530) */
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

    /* 3. OPlus voltage_ocv fallback (only on OPlus devices where it holds full OCV spec) */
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

static int open_uevent_socket(void) {
    int fd = socket(PF_NETLINK, SOCK_DGRAM | SOCK_CLOEXEC | SOCK_NONBLOCK, NETLINK_KOBJECT_UEVENT);
    if (fd < 0) return -1;
    int rcvbuf = 65536;
    setsockopt(fd, SOL_SOCKET, SO_RCVBUF, &rcvbuf, sizeof(rcvbuf));
    struct sockaddr_nl sa;
    memset(&sa, 0, sizeof(sa));
    sa.nl_family = AF_NETLINK;
    sa.nl_pid = (uint32_t)getpid();
    sa.nl_groups = 1; /* kernel uevent multicast group */
    if (bind(fd, (struct sockaddr *)&sa, sizeof(sa)) < 0) {
        close(fd);
        return -1;
    }
    return fd;
}

/* Wait up to timeout_ms, waking early ONLY on power_supply uevents or signals.
 * Returns 1 if woken by power_supply uevent, 0 on timeout/signal. */
static int wait_for_event(int nl_fd, int timeout_ms) {
    if (timeout_ms <= 0) return 0;
    long long deadline = mono_ms() + timeout_ms;

    while (g_running && !g_reload) {
        long long rem = deadline - mono_ms();
        if (rem <= 0) return 0;

        if (nl_fd < 0) {
            poll(NULL, 0, (int)rem);
            return 0;
        }

        struct pollfd pfd;
        pfd.fd = nl_fd;
        pfd.events = POLLIN;
        pfd.revents = 0;

        int r = poll(&pfd, 1, (int)rem);
        if (r <= 0) {
            if (r < 0 && errno == EINTR) return 0;
            return 0;
        }

        if (pfd.revents & POLLIN) {
            char buf[2048];
            int ps_event = 0;
            for (;;) {
                ssize_t n = recv(nl_fd, buf, sizeof(buf) - 1, MSG_DONTWAIT);
                if (n <= 0) break;
                buf[n] = '\0';
                /* Netlink uevent uses NUL-separated KEY=VAL pairs */
                for (ssize_t i = 0; i < n; ) {
                    if (strncmp(buf + i, "SUBSYSTEM=power_supply", 22) == 0) {
                        ps_event = 1;
                    }
                    i += (ssize_t)strlen(buf + i) + 1;
                }
            }
            if (ps_event) return 1;
        }
    }
    return 0;
}

static void load_defaults(Config *c) {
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
    c->screen_on_interval = 3;
    c->screen_off_interval = 30;
    c->auto_shutdown_v = 2850;
    c->auto_shutdown_count = 10;
    c->shutdown_max_cap = 10;
    c->boot_guard_sec = 180;
    c->notify_low_v = 3150;
    c->notify_enable = 1;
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
        char *ke = eq - 1;
        while (ke >= k && (*ke == ' ' || *ke == '\t')) *ke-- = '\0';
        char *hash = strchr(v, '#');
        if (hash) *hash = '\0';
        int iv = atoi(v);

        if (strcmp(k, "CELLS") == 0) c->cells = iv;
        else if (strcmp(k, "MIN_V") == 0) c->min_v = iv;
        else if (strcmp(k, "LOW_MAX_V") == 0) c->low_max_v = iv;
        else if (strcmp(k, "MAX_V") == 0) c->max_v = iv;
        else if (strcmp(k, "BREAK_PERCENT") == 0) c->break_percent = iv;
        else if (strcmp(k, "MIN_PERCENT") == 0) c->min_percent = iv;
        else if (strcmp(k, "IR_MOHM") == 0) c->ir_mohm = (iv >= 0 && iv <= 150) ? iv : 35;
        else if (strcmp(k, "SMOOTH_STEP") == 0) c->smooth_step = iv > 0 ? iv : 1;
        else if (strcmp(k, "STABLE_COUNT") == 0) c->stable_count = iv > 0 ? iv : 1;
        else if (strcmp(k, "INIT_PERIOD_SEC") == 0) c->init_period_sec = iv >= 0 ? iv : 15;
        else if (strcmp(k, "SCREEN_ON_INTERVAL") == 0) c->screen_on_interval = iv >= 1 ? iv : 3;
        else if (strcmp(k, "SCREEN_OFF_INTERVAL") == 0) c->screen_off_interval = iv >= 5 ? iv : 30;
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

/* 8-point silicon-carbon / Li-ion discharge OCV curve normalized to [min_v, low_max_v, eff_max_v] */
static int calc_ocv_percent(const Config *c, int eff_max_v, int ocv_mv) {
    if (ocv_mv <= c->min_v) return c->min_percent;
    if (ocv_mv >= eff_max_v) return 100;

    if (ocv_mv <= c->low_max_v) {
        /* 2-segment low silicon-carbon tail */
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

    /* 6-segment nonlinear high-region Li-ion/silicon-carbon OCV plateau curve (per-mille scaled) */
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

static int clamp_pct(const Config *c, int p) {
    if (p < c->min_percent) return c->min_percent;
    if (p > 100) return 100;
    return p;
}

static void write_status_snapshot(int cells, int eff_max_v, int mv, int ocv_mv,
                                  int curr_ma, int temp_dc, const char *status_str,
                                  int sim_pct, int kcap, int vpct, int screen_on,
                                  int interval, int nl_active, unsigned long nl_wakes,
                                  int is_reset, int low_v_cnt, int force_slow_refresh) {
    static long long last_slow_ms = 0;
    static int c_rm = 0, c_fcc = 0, c_soh = -1, c_cyc = -1;
    long long now = mono_ms();
    if (force_slow_refresh || last_slow_ms == 0 || (now - last_slow_ms) >= 300000LL) {
        c_fcc = read_int_file(SYS_FCC_OPLUS, -1);
        if (c_fcc < 0) c_fcc = read_int_file(SYS_FCC_GEN, 0) / 1000;
        int design = read_int_file(SYS_DESIGN_GEN, 0) / 1000;
        c_soh = read_int_file(SYS_SOH_OPLUS, -1);
        if (c_soh < 0 && design > 0 && c_fcc > 0) c_soh = (c_fcc * 100) / design;
        c_cyc = read_int_file(SYS_CYC_GEN, -1);
        if (c_cyc < 0) c_cyc = read_int_file(SYS_CYC_OPLUS, -1);
        last_slow_ms = now;
    }
    /* Refresh rm_mah when screen is ON or on forced reload */
    if (screen_on || force_slow_refresh || c_rm == 0) {
        int rm = read_int_file(SYS_RM_OPLUS, -1);
        if (rm < 0) rm = read_int_file(SYS_RM_GEN, 0) / 1000;
        c_rm = rm;
    }

    FILE *f = fopen(STATUS_TMP_PATH, "w");
    if (!f) return;
    fprintf(f,
            "pid=%d\n"
            "cells=%d\n"
            "eff_max_v=%d\n"
            "status='%s'\n"
            "voltage_mv=%d\n"
            "ocv_est_mv=%d\n"
            "current_ma=%d\n"
            "temp_dc=%d\n"
            "sim_percent=%d\n"
            "kernel_percent=%d\n"
            "voltage_percent=%d\n"
            "rm_mah=%d\n"
            "fcc_mah=%d\n"
            "soh=%d\n"
            "cycles=%d\n"
            "screen_on=%d\n"
            "poll_sec=%d\n"
            "netlink_active=%d\n"
            "netlink_wakes=%lu\n"
            "passthrough_reset=%d\n"
            "low_v_cnt=%d\n",
            (int)getpid(), cells, eff_max_v, status_str, mv, ocv_mv, curr_ma, temp_dc,
            sim_pct, kcap, vpct, c_rm, c_fcc, c_soh, c_cyc,
            screen_on, interval, nl_active, nl_wakes, is_reset, low_v_cnt);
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
    ftruncate(lock_fd, 0);
    dprintf(lock_fd, "%d\n", (int)getpid());

    struct sigaction sa;
    memset(&sa, 0, sizeof(sa));
    sa.sa_handler = handle_sig;
    sigaction(SIGTERM, &sa, NULL);
    sigaction(SIGINT, &sa, NULL);
    sigaction(SIGHUP, &sa, NULL);

    detect_backlight_path();
    int nl_fd = open_uevent_socket();

    Config cfg;
    load_config(&cfg);
    int cells = detect_cells(&cfg);
    int eff_max_v = detect_max_v(&cfg, cells);
    if (eff_max_v <= cfg.low_max_v + 200) eff_max_v = cfg.low_max_v + 500;

    long long start_ms = mono_ms();
    log_msg("started pid=%d cells=%d min_v=%d low_max=%d max_v=%d(%s) ir=%dmOhm sd=%d nl=%d bl=%s",
            (int)getpid(), cells, cfg.min_v, cfg.low_max_v, eff_max_v,
            cfg.max_v ? "cfg" : "auto", cfg.ir_mohm, cfg.auto_shutdown_v,
            nl_fd >= 0 ? 1 : 0, g_backlight_path[0] ? g_backlight_path : "none");

    int smooth_pct = -1;
    int last_reported_pct = -1;
    int last_reported_chg = -1;
    int last_reported_temp = -9999;
    int prev_chg = -1;
    long long last_chg_switch_ms = 0;

    int charge_start_kcap = 0;
    int charge_last_delta = 0;
    int full_ticks = 0;
    int passthrough_reset = 0;

    int stable_target = -1;
    int stable_cnt = 0;
    int low_v_cnt = 0;
    int low_v_notified = 0;
    unsigned long nl_wakes = 0;
    long long last_sample_ms = 0;

    while (g_running) {
        int did_reload = 0;
        if (g_reload) {
            g_reload = 0;
            did_reload = 1;
            load_config(&cfg);
            cells = detect_cells(&cfg);
            eff_max_v = detect_max_v(&cfg, cells);
            if (eff_max_v <= cfg.low_max_v + 200) eff_max_v = cfg.low_max_v + 500;
            log_msg("reloaded cfg cells=%d min_v=%d max_v=%d ir=%dmOhm sd=%d on=%ds off=%ds",
                    cells, cfg.min_v, eff_max_v, cfg.ir_mohm, cfg.auto_shutdown_v,
                    cfg.screen_on_interval, cfg.screen_off_interval);
        }

        long long now_ms = mono_ms();
        /* Rate-limit bursts of rapid power_supply uevents to >= 500ms */
        if (last_sample_ms > 0 && (now_ms - last_sample_ms) < 500) {
            poll(NULL, 0, (int)(500 - (now_ms - last_sample_ms)));
            now_ms = mono_ms();
        }
        last_sample_ms = now_ms;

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

        /* IR internal resistance compensation during discharge only */
        int ocv_mv = mv;
        if (!is_chg && cfg.ir_mohm > 0 && mv > 1000) {
            int abs_ma = curr_ma < 0 ? -curr_ma : curr_ma;
            int ir_comp = (abs_ma * cfg.ir_mohm) / 1000;
            if (ir_comp > 180) ir_comp = 180;
            ocv_mv = mv + ir_comp;
        }
        int vpct = calc_ocv_percent(&cfg, eff_max_v, ocv_mv);

        /* Initial percentage: trust kernel while charging (avoid elevated V_term), max(vpct,kcap) while discharging */
        if (smooth_pct < 0) {
            int init_p = (is_chg && kcap > 0) ? kcap : (vpct > kcap ? vpct : kcap);
            smooth_pct = clamp_pct(&cfg, init_p);
            prev_chg = is_chg;
            last_chg_switch_ms = now_ms;
            charge_start_kcap = kcap;
            charge_last_delta = 0;
            log_msg("init sim=%d%% (v=%dmV ocv=%dmV->%d%% kcap=%d%% status=%s)",
                    smooth_pct, mv, ocv_mv, vpct, kcap, status_str);
        }

        /* Debounced charge/discharge transition (1000ms) */
        if (is_chg != prev_chg && (now_ms - last_chg_switch_ms) >= 1000) {
            log_msg("state switch: %s -> %s (sim=%d%% kcap=%d%% v=%dmV)",
                    prev_chg ? "CHG" : "DISCHG", is_chg ? "CHG" : "DISCHG",
                    smooth_pct, kcap, mv);
            prev_chg = is_chg;
            last_chg_switch_ms = now_ms;
            stable_cnt = 0;
            stable_target = -1;
            full_ticks = 0;
            low_v_cnt = 0;
            if (is_chg) {
                charge_start_kcap = kcap;
                charge_last_delta = 0;
            } else {
                passthrough_reset = 0;
                last_reported_pct = -1;
                last_reported_chg = -1;
            }
        }

        int in_init = ((now_ms - start_ms) < (long long)cfg.init_period_sec * 1000LL);

        if (prev_chg) {
            if (mv > cfg.notify_low_v + 150) low_v_notified = 0;

            if ((is_full || (kcap >= 100 && vpct >= 98)) && smooth_pct >= 100) {
                full_ticks++;
                if (full_ticks >= 2 && !passthrough_reset) {
                    dumpsys_battery_reset();
                    passthrough_reset = 1;
                    last_reported_pct = -1;
                    last_reported_chg = -1;
                    last_reported_temp = -9999;
                    log_msg("full charge reached -> dumpsys battery reset");
                }
            } else {
                full_ticks = 0;
                passthrough_reset = 0;
                if (smooth_pct < kcap) {
                    int diff = kcap - smooth_pct;
                    int step = diff < cfg.smooth_step ? diff : cfg.smooth_step;
                    smooth_pct = clamp_pct(&cfg, smooth_pct + step);
                } else if (smooth_pct > kcap) {
                    int delta = kcap - charge_start_kcap;
                    if (delta > charge_last_delta) {
                        int offset = smooth_pct - kcap;
                        int ratio = 1 + (offset / 15);
                        int inc = delta - charge_last_delta;
                        if (inc >= ratio) {
                            int add = inc / ratio;
                            if (add > cfg.smooth_step) add = cfg.smooth_step;
                            smooth_pct = clamp_pct(&cfg, smooth_pct + add);
                            charge_last_delta += add * ratio;
                        }
                    }
                }
            }
        } else {
            int target = vpct > kcap ? vpct : kcap;
            target = clamp_pct(&cfg, target);

            if (in_init) {
                if (target != smooth_pct) {
                    if (target == stable_target) stable_cnt++;
                    else { stable_target = target; stable_cnt = 1; }
                    if (stable_cnt >= 2) {
                        int diff = target - smooth_pct;
                        if (diff > cfg.smooth_step) diff = cfg.smooth_step;
                        if (diff < -cfg.smooth_step) diff = -cfg.smooth_step;
                        smooth_pct = clamp_pct(&cfg, smooth_pct + diff);
                        stable_cnt = 0;
                    }
                }
            } else if (target < smooth_pct) {
                if (target <= stable_target || stable_target < 0) {
                    stable_cnt++;
                    stable_target = target;
                } else {
                    stable_target = target;
                    stable_cnt = 1;
                }
                if (stable_cnt >= cfg.stable_count) {
                    int drop = smooth_pct - target;
                    if (drop > cfg.smooth_step) drop = cfg.smooth_step;
                    smooth_pct = clamp_pct(&cfg, smooth_pct - drop);
                    stable_cnt = 0;
                    stable_target = -1;
                }
            } else {
                stable_cnt = 0;
                stable_target = -1;
            }
        }

        /* Sync to Android BatteryService ONLY when values actually change */
        if (!passthrough_reset) {
            if (prev_chg != last_reported_chg) {
                int ok;
                if (prev_chg) {
                    ok = (dumpsys_battery_set("status", 2) == 0);
                    dumpsys_battery_set("ac", 1);
                    dumpsys_battery_set("usb", 1);
                } else {
                    ok = (dumpsys_battery_set("status", 3) == 0);
                    dumpsys_battery_set("ac", 0);
                    dumpsys_battery_set("usb", 0);
                }
                if (ok) last_reported_chg = prev_chg;
            }
            if (smooth_pct != last_reported_pct) {
                if (dumpsys_battery_set("level", smooth_pct) == 0) {
                    last_reported_pct = smooth_pct;
                }
            }
            if (abs(temp_dc - last_reported_temp) >= 5) {
                if (dumpsys_battery_set("temp", temp_dc) == 0) {
                    last_reported_temp = temp_dc;
                }
            }
        }

        /* Low-voltage warning & sustained safety shutdown (uses real terminal mv, NOT IR-inflated) */
        int urgent_1s = 0;
        if (!prev_chg && mv > 1000 && kcap <= cfg.shutdown_max_cap) {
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
        write_status_snapshot(cells, eff_max_v, mv, ocv_mv, curr_ma, temp_dc, status_str,
                              smooth_pct, kcap, vpct, screen_on, interval,
                              nl_fd >= 0 ? 1 : 0, nl_wakes, passthrough_reset, low_v_cnt, did_reload);

        if (g_running && !g_reload) {
            if (wait_for_event(nl_fd, interval * 1000)) {
                nl_wakes++;
            }
        }
    }

    log_msg("stopping -> dumpsys battery reset");
    dumpsys_battery_reset();
    if (nl_fd >= 0) close(nl_fd);
    unlink(STATUS_PATH);
    close(lock_fd);
    unlink(LOCK_PATH);
    return 0;
}

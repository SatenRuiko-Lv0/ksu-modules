//go:build linux

package main

import (
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// EscapeAppCgroup moves this daemon out of any caller app's frozen cgroup (e.g. ColorOS Hans / KSU Manager)
// into root cgroups and sets oom_score_adj=-900 so Android never freezes or kills it.
func EscapeAppCgroup() {
	pidStr := strconv.Itoa(os.Getpid())
	targets := []string{
		"/sys/fs/cgroup/cgroup.procs",
		"/dev/freezer/cgroup.procs",
		"/dev/cpuset/cgroup.procs",
		"/dev/cpuctl/cgroup.procs",
		"/dev/stune/cgroup.procs",
		"/dev/memcg/cgroup.procs",
		"/dev/blkio/cgroup.procs",
	}
	for _, p := range targets {
		_ = os.WriteFile(p, []byte(pidStr), 0644)
	}
	_ = os.WriteFile("/proc/self/oom_score_adj", []byte("-900"), 0644)
}

// RunDexAsSystem runs sms_ctl.dex under uid/gid 1000 (Android system / "android" package)
// after staging a world-readable copy in /data/local/tmp so ILocationManager Binder checks pass
// and return full unredacted 6-decimal-place coordinates without needing `su`.
func RunDexAsSystem(ctx context.Context, dexPath string, args ...string) string {
	srcInfo, err := os.Stat(dexPath)
	if err != nil {
		return ""
	}
	staged := "/data/local/tmp/tg_guard_helper.dex"
	needCopy := true
	if dstInfo, err := os.Stat(staged); err == nil && dstInfo.Size() == srcInfo.Size() && !dstInfo.ModTime().Before(srcInfo.ModTime()) {
		needCopy = false
	}
	if needCopy {
		if data, err := os.ReadFile(dexPath); err == nil {
			_ = os.WriteFile(staged, data, 0644)
			_ = os.Chmod(staged, 0644)
		}
	}

	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	fullArgs := append([]string{"/system/bin", "SmsCtl"}, args...)
	cmd := exec.CommandContext(cctx, "/system/bin/app_process", fullArgs...)
	cmd.Dir = "/"
	cmd.Env = append(os.Environ(), "CLASSPATH="+staged)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{
			Uid: 1000,
			Gid: 1000,
		},
	}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// WatchDirFiles uses Linux inotify to emit notifications when files in dirs are modified/created/moved.
// Zero polling, 0% idle CPU.
func WatchDirFiles(ctx context.Context, dirs []string, matchFn func(dir, name string) bool, notify chan<- string) {
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		logf("WARN", "inotify_init1 failed: %v", err)
		return
	}
	defer syscall.Close(fd)

	wdToDir := make(map[int32]string)
	const mask = syscall.IN_MODIFY | syscall.IN_CLOSE_WRITE | syscall.IN_MOVED_TO | syscall.IN_CREATE

	addWatches := func() {
		for _, d := range dirs {
			if _, err := os.Stat(d); err != nil {
				continue
			}
			exists := false
			for _, cur := range wdToDir {
				if cur == d {
					exists = true
					break
				}
			}
			if exists {
				continue
			}
			wd, err := syscall.InotifyAddWatch(fd, d, mask)
			if err == nil {
				wdToDir[int32(wd)] = d
				logf("INFO", "inotify watching %s", d)
			}
		}
	}
	addWatches()

	epfd, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		logf("WARN", "epoll_create1 failed: %v", err)
		return
	}
	defer syscall.Close(epfd)

	ev := syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(fd)}
	if err := syscall.EpollCtl(epfd, syscall.EPOLL_CTL_ADD, fd, &ev); err != nil {
		logf("WARN", "epoll_ctl failed: %v", err)
		return
	}

	buf := make([]byte, 8192)
	events := make([]syscall.EpollEvent, 4)

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		if len(wdToDir) < len(dirs) {
			addWatches()
		}
		n, err := syscall.EpollWait(epfd, events, 5000)
		if err != nil {
			if err == syscall.EINTR {
				continue
			}
			time.Sleep(1 * time.Second)
			continue
		}
		if n <= 0 {
			continue
		}
		for {
			rn, rerr := syscall.Read(fd, buf)
			if rn <= 0 || rerr != nil {
				break
			}
			offset := 0
			for offset+syscall.SizeofInotifyEvent <= rn {
				raw := (*syscall.InotifyEvent)(unsafe.Pointer(&buf[offset]))
				wd := raw.Wd
				nameLen := int(raw.Len)
				offset += syscall.SizeofInotifyEvent
				name := ""
				if nameLen > 0 && offset+nameLen <= rn {
					rawName := buf[offset : offset+nameLen]
					for i, b := range rawName {
						if b == 0 {
							rawName = rawName[:i]
							break
						}
					}
					name = string(rawName)
				}
				offset += nameLen
				dir := wdToDir[wd]
				if dir != "" && (matchFn == nil || matchFn(dir, name)) {
					full := filepath.Join(dir, name)
					select {
					case notify <- full:
					default:
					}
				}
			}
		}
	}
}

// WatchPowerSupplyUevents listens to Linux NETLINK_KOBJECT_UEVENT for SUBSYSTEM=power_supply.
// Zero polling, 0% idle CPU.
func WatchPowerSupplyUevents(ctx context.Context, notify chan<- struct{}) {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC|syscall.SOCK_NONBLOCK, syscall.NETLINK_KOBJECT_UEVENT)
	if err != nil {
		logf("WARN", "netlink uevent socket failed: %v", err)
		return
	}
	defer syscall.Close(fd)

	sa := &syscall.SockaddrNetlink{
		Family: syscall.AF_NETLINK,
		Groups: 1, // Kernel uevent broadcast group
	}
	if err := syscall.Bind(fd, sa); err != nil {
		logf("WARN", "netlink uevent bind failed: %v", err)
		return
	}

	epfd, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		logf("WARN", "epoll_create1 (netlink) failed: %v", err)
		return
	}
	defer syscall.Close(epfd)

	ev := syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(fd)}
	if err := syscall.EpollCtl(epfd, syscall.EPOLL_CTL_ADD, fd, &ev); err != nil {
		logf("WARN", "epoll_ctl (netlink) failed: %v", err)
		return
	}

	logf("INFO", "netlink power_supply uevent listener active")
	buf := make([]byte, 8192)
	events := make([]syscall.EpollEvent, 4)

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		n, err := syscall.EpollWait(epfd, events, 5000)
		if err != nil {
			if err == syscall.EINTR {
				continue
			}
			time.Sleep(1 * time.Second)
			continue
		}
		if n <= 0 {
			continue
		}
		for {
			rn, _, rerr := syscall.Recvfrom(fd, buf, 0)
			if rn <= 0 || rerr != nil {
				break
			}
			if containsPowerSupplyUevent(buf[:rn]) {
				select {
				case notify <- struct{}{}:
				default:
				}
			}
		}
	}
}

func containsPowerSupplyUevent(data []byte) bool {
	if len(data) >= 8 && binary.BigEndian.Uint32(data[:4]) == 0x6c696275 {
		return false
	}
	needle := []byte("SUBSYSTEM=power_supply")
	if len(data) < len(needle) {
		return false
	}
	for i := 0; i <= len(data)-len(needle); i++ {
		if data[i] == 'S' && string(data[i:i+len(needle)]) == "SUBSYSTEM=power_supply" {
			return true
		}
	}
	return false
}

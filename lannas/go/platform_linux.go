//go:build linux

package main

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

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

func WatchDirFiles(ctx context.Context, dirs []string, matchFn func(dir, name string) bool, notify chan<- string) {
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		return
	}
	defer syscall.Close(fd)

	wdToDir := make(map[int32]string)
	const mask = syscall.IN_MODIFY | syscall.IN_CLOSE_WRITE | syscall.IN_MOVED_TO | syscall.IN_CREATE
	for _, d := range dirs {
		if wd, err := syscall.InotifyAddWatch(fd, d, mask); err == nil {
			wdToDir[int32(wd)] = d
		}
	}

	epfd, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		return
	}
	defer syscall.Close(epfd)

	ev := syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(fd)}
	if err := syscall.EpollCtl(epfd, syscall.EPOLL_CTL_ADD, fd, &ev); err != nil {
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
		n, err := syscall.EpollWait(epfd, events, 5000)
		if err != nil {
			if err == syscall.EINTR {
				continue
			}
			time.Sleep(time.Second)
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
					select {
					case notify <- filepath.Join(dir, name):
					default:
					}
				}
			}
		}
	}
}

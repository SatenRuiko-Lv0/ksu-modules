//go:build linux

package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

const (
	soReusePort      = 15    // Linux SO_REUSEPORT
	soMark           = 36    // Linux SO_MARK
	tcpUserTimeout   = 18    // Linux TCP_USER_TIMEOUT
	rtmGrpIPv6IfAddr = 0x100 // Linux RTMGRP_IPV6_IFADDR
)

// escapeAppCgroup moves this daemon out of any caller app's cgroup (e.g. KernelSU Manager
// or MT Terminal) into the root cgroup so ColorOS Hans / Android Cached App Freezer never
// freezes v6punch when the user switches away from the installer/terminal app.
func escapeAppCgroup() {
	pidStr := strconv.Itoa(os.Getpid())
	for _, p := range []string{
		"/sys/fs/cgroup/cgroup.procs",
		"/dev/freezer/cgroup.procs",
		"/dev/freezer/thaw/cgroup.procs",
		"/dev/cpuset/cgroup.procs",
		"/dev/cpuctl/cgroup.procs",
		"/dev/stune/cgroup.procs",
		"/dev/memcg/cgroup.procs",
		"/dev/blkio/cgroup.procs",
	} {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			_ = os.WriteFile(p, []byte(pidStr), 0644)
		}
	}
	_ = os.WriteFile("/proc/self/oom_score_adj", []byte("-900"), 0644)
}

func setTCPUserTimeout(c net.Conn, ms int) {
	tc, ok := c.(*net.TCPConn)
	if !ok || ms <= 0 {
		return
	}
	raw, err := tc.SyscallConn()
	if err != nil {
		return
	}
	_ = raw.Control(func(fd uintptr) {
		_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, tcpUserTimeout, ms)
	})
}

func makeSockControl(mark int, v6Only bool, reusePort bool) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, c syscall.RawConn) error {
		var sockErr error
		if err := c.Control(func(fd uintptr) {
			_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
			if reusePort {
				_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, soReusePort, 1)
			}
			if v6Only {
				_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IPV6, syscall.IPV6_V6ONLY, 1)
			}
			if mark > 0 {
				if err := syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, soMark, mark); err != nil {
					sockErr = err
				}
			}
		}); err != nil {
			return err
		}
		return sockErr
	}
}

// WatchIPv6AddrChanges uses NETLINK_ROUTE (RTMGRP_IPV6_IFADDR) with epoll for 0% idle CPU/battery
// detection of Wi-Fi <-> 4G/5G switches or IPv6 prefix renewals.
func WatchIPv6AddrChanges(ctx context.Context, notify chan<- struct{}) {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC|syscall.SOCK_NONBLOCK, syscall.NETLINK_ROUTE)
	if err != nil {
		return
	}
	defer syscall.Close(fd)

	sa := &syscall.SockaddrNetlink{
		Family: syscall.AF_NETLINK,
		Groups: rtmGrpIPv6IfAddr,
	}
	if err := syscall.Bind(fd, sa); err != nil {
		return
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
		gotAddrEvent := false
		for {
			rn, _, rerr := syscall.Recvfrom(fd, buf, syscall.MSG_DONTWAIT)
			if rn <= 0 || rerr != nil {
				break
			}
			msgs, perr := syscall.ParseNetlinkMessage(buf[:rn])
			if perr != nil {
				gotAddrEvent = true
				continue
			}
			for _, m := range msgs {
				if m.Header.Type == syscall.RTM_NEWADDR || m.Header.Type == syscall.RTM_DELADDR {
					gotAddrEvent = true
				}
			}
		}
		if gotAddrEvent {
			select {
			case notify <- struct{}{}:
			default:
			}
		}
	}
}

func WatchConfigFile(ctx context.Context, path string, notify chan<- struct{}) {
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		return
	}
	defer syscall.Close(fd)

	dir := filepath.Dir(path)
	base := filepath.Base(path)
	if _, err := os.Stat(dir); err != nil {
		return
	}
	const mask = syscall.IN_MODIFY | syscall.IN_CLOSE_WRITE | syscall.IN_MOVED_TO | syscall.IN_CREATE
	if _, err := syscall.InotifyAddWatch(fd, dir, mask); err != nil {
		return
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

	buf := make([]byte, 4096)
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
				nameLen := int(raw.Len)
				offset += syscall.SizeofInotifyEvent
				name := ""
				if nameLen > 0 && offset+nameLen <= rn {
					b := buf[offset : offset+nameLen]
					for i, ch := range b {
						if ch == 0 {
							b = b[:i]
							break
						}
					}
					name = string(b)
				}
				offset += nameLen
				if name == base {
					select {
					case notify <- struct{}{}:
					default:
					}
				}
			}
		}
	}
}

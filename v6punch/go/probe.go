package main

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"time"
)

// RunDualProbe executes a live test of BOTH:
//  1) UDP wan_port <-> peer_port hole punching
//  2) TCP wan_port <-> peer_port RFC 793 Simultaneous Open (UDP-triggered first, then even-second sync fallback)
func RunDualProbe(ctx context.Context, cfg Config) {
	iface, localIP6 := DetectLocalWANIPv6(ctx)
	resolver := NewPeerResolver(cfg.PeerHost, cfg.DoHURL, cfg.RoutingMark)
	peerIP6, err := resolver.Resolve(ctx, 0)

	fmt.Println("========================================")
	fmt.Printf("  V6Punch v1.6 双向实测 (%s)\n", cfg.Role)
	fmt.Println("========================================")
	fmt.Printf("本机 WAN: %s (%s)\n", iface, localIP6)
	if err != nil {
		fmt.Printf("对端解析失败 (%s): %v\n", cfg.PeerHost, err)
		return
	}
	fmt.Printf("对端目标: %s -> [%s]:%d\n", cfg.PeerHost, peerIP6.String(), cfg.PeerPort)
	fmt.Printf("测试端口: 本机 :%d <-> 对端 :%d (mark=0x%x)\n", cfg.WANPort, cfg.PeerPort, cfg.RoutingMark)
	fmt.Println("----------------------------------------")

	// Test 1: UDP hole punching (6s window)
	fmt.Printf("[1/2] 正在测试 UDP :%d <-> :%d 双向打洞 (6秒)...\n", cfg.WANPort, cfg.PeerPort)
	udpOK, udpRTT, udpMsg := probeUDP(ctx, localIP6, cfg.WANPort, peerIP6, cfg.PeerPort, cfg.RoutingMark, 6*time.Second)
	if udpOK {
		fmt.Printf("  => ✅ UDP %d<->%d 打洞成功！RTT ≈ %dms (%s)\n", cfg.WANPort, cfg.PeerPort, udpRTT.Milliseconds(), udpMsg)
	} else {
		fmt.Printf("  => ❌ UDP %d<->%d 未打通 (%s)\n", cfg.WANPort, cfg.PeerPort, udpMsg)
	}

	// Test 2: TCP Simultaneous Open (instant UDP-triggered if server is running protocol=both, else 3-round even-sec)
	fmt.Printf("[2/2] 正在测试 TCP :%d <-> :%d 同时打开 (UDP触发 / 3轮同步)...\n", cfg.WANPort, cfg.PeerPort)
	tcpOK, tcpRTT, tcpMsg := probeTCP(ctx, localIP6, cfg.WANPort, peerIP6, cfg.PeerPort, cfg.RoutingMark)
	if tcpOK {
		fmt.Printf("  => ✅ TCP %d<->%d 同时打开成功！RTT ≈ %dms (%s)\n", cfg.WANPort, cfg.PeerPort, tcpRTT.Milliseconds(), tcpMsg)
	} else {
		fmt.Printf("  => ❌ TCP %d<->%d 未打通 (%s)\n", cfg.WANPort, cfg.PeerPort, tcpMsg)
	}
	fmt.Println("========================================")
}

func probeUDP(ctx context.Context, localIP6 string, wanPort int, peerIP6 net.IP, peerPort, routingMark int, dur time.Duration) (bool, time.Duration, string) {
	conn, err := bindWANUDP(localIP6, wanPort, routingMark)
	if err != nil {
		return false, 0, fmt.Sprintf("绑定本地 UDP :%d 失败: %v", wanPort, err)
	}
	defer conn.Close()

	dst := &net.UDPAddr{IP: peerIP6, Port: peerPort}
	deadline := time.Now().Add(dur)
	_ = conn.SetReadDeadline(deadline)

	done := make(chan struct{})
	defer close(done)

	var lastSend time.Time
	go func() {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			lastSend = time.Now()
			_, _ = conn.WriteToUDP(udpKnockMagic, dst)
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				if time.Now().After(deadline) {
					return
				}
			}
		}
	}()

	buf := make([]byte, 512)
	gotFromPeer := false
	for time.Now().Before(deadline) {
		n, raddr, err := conn.ReadFromUDP(buf)
		if err != nil {
			break
		}
		if !raddr.IP.Equal(peerIP6) {
			continue
		}
		isKnock, isAck := isControlPacket(buf[:n])
		if isKnock {
			_, _ = conn.WriteToUDP(udpAckMagic, raddr)
			gotFromPeer = true
			continue
		}
		if isAck {
			rtt := time.Since(lastSend)
			if rtt < 0 || rtt > 5*time.Second {
				rtt = 0
			}
			_, _ = conn.WriteToUDP(udpAckMagic, raddr)
			return true, rtt, fmt.Sprintf("双向收发确认 [%s]:%d", raddr.IP, raddr.Port)
		}
	}
	if gotFromPeer {
		return true, 0, "已收到对端敲门包"
	}
	return false, 0, "超时未收到对端回包（请确认对端在线且 IPv6 正确）"
}

func probeTCP(ctx context.Context, localIP6 string, wanPort int, peerIP6 net.IP, peerPort, routingMark int) (bool, time.Duration, string) {
	if localIP6 == "" {
		return false, 0, "未检测到本机 WAN IPv6"
	}

	// Fast path: v1.6 zero-wait ephemeral client port -> peer :443 via UDP trigger!
	if ln, clientPort, err := prepareClientPunchSocket(ctx, localIP6, routingMark); err == nil {
		if udpConn, uerr := bindWANUDP(localIP6, wanPort, routingMark); uerr == nil {
			var c atomic.Uint32
			reqID := nextReqID(&c)
			pkt := makeTCPPortTrigger(reqID, uint16(clientPort))
			dst := &net.UDPAddr{IP: peerIP6, Port: peerPort}
			readyCh := make(chan struct{}, 1)
			stopRead := make(chan struct{})
			go func() {
				buf := make([]byte, 128)
				for {
					_ = udpConn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
					n, raddr, rerr := udpConn.ReadFromUDP(buf)
					if rerr == nil && raddr.IP.Equal(peerIP6) {
						if id, ok := parseTCPReady(buf[:n]); ok && id == reqID {
							select {
							case readyCh <- struct{}{}:
							default:
							}
							return
						}
					}
					select {
					case <-stopRead:
						return
					default:
					}
				}
			}()
			t0 := time.Now()
			conn, cerr := punchClientZeroWait(
				ctx, ln, localIP6, clientPort, peerIP6, peerPort, routingMark,
				readyCh,
				func() error { _, e := udpConn.WriteToUDP(pkt, dst); return e },
				3*time.Second,
			)
			close(stopRead)
			_ = udpConn.Close()
			if cerr == nil {
				_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
				_, _ = conn.Write([]byte("V6PUNCH-TCP-OK\n"))
				buf := make([]byte, 128)
				n, rerr := conn.Read(buf)
				rtt := time.Since(t0)
				_ = conn.Close()
				if rerr == nil && n > 0 {
					firstLine := strings.SplitN(strings.TrimSpace(string(buf[:n])), "\n", 2)[0]
					return true, rtt, fmt.Sprintf("零等待秒开(:%d->:%d)+双向数据通过 (%s)", clientPort, peerPort, firstLine)
				}
				return true, rtt, fmt.Sprintf("零等待秒开(:%d->:%d)+三次握手成功", clientPort, peerPort)
			}
		} else {
			_ = ln.Close()
		}
	}

	var lastErr string
	for round := 1; round <= 3; round++ {
		if !waitNextEvenSecond(ctx) {
			return false, 0, "已取消"
		}
		t0 := time.Now()
		conn, err := punchTCPOnce(ctx, localIP6, wanPort, peerIP6, peerPort, routingMark, 3*time.Second)
		if err != nil {
			lastErr = err.Error()
			if strings.Contains(lastErr, "address already in use") {
				return false, 0, fmt.Sprintf("本机 TCP :%d 已被占用（请把 Mihomo 改为监听 127.0.0.1 或换其他 wan_port）", wanPort)
			}
			continue
		}
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		_, _ = conn.Write([]byte("V6PUNCH-TCP-OK\n"))
		buf := make([]byte, 128)
		n, rerr := conn.Read(buf)
		rtt := time.Since(t0)
		closeTCPFast(conn)
		if rerr == nil && n > 0 {
			firstLine := strings.SplitN(strings.TrimSpace(string(buf[:n])), "\n", 2)[0]
			return true, rtt, fmt.Sprintf("第%d轮握手+双向数据通过 (%s)", round, firstLine)
		}
		return true, rtt, fmt.Sprintf("第%d轮三次握手成功", round)
	}
	return false, 0, fmt.Sprintf("3轮均超时/失败 (%s)", lastErr)
}

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

var (
	udpKnockMagic    = []byte("V6PUNCHK")
	udpAckMagic      = []byte("V6PUNCHA")
	udpTCPTrigMagic  = []byte("V6PUNCHT") // Legacy 12-byte trigger (fixed peer_port)
	udpTCPPortMagic  = []byte("V6PUNCHP") // 14-byte trigger with ephemeral client TCP port -> unlimited concurrency!
	udpTCPReadyMagic = []byte("V6PUNCHR") // 12-byte server ACK
)

func isControlPacket(b []byte) (isKnock, isAck bool) {
	if len(b) == 8 {
		if bytes.Equal(b, udpKnockMagic) {
			return true, false
		}
		if bytes.Equal(b, udpAckMagic) {
			return false, true
		}
	}
	return false, false
}

func makeTCPTrigger(reqID uint32) []byte {
	pkt := make([]byte, 12)
	copy(pkt[:8], udpTCPTrigMagic)
	binary.BigEndian.PutUint32(pkt[8:12], reqID)
	return pkt
}

func makeTCPPortTrigger(reqID uint32, clientPort uint16) []byte {
	pkt := make([]byte, 14)
	copy(pkt[:8], udpTCPPortMagic)
	binary.BigEndian.PutUint32(pkt[8:12], reqID)
	binary.BigEndian.PutUint16(pkt[12:14], clientPort)
	return pkt
}

func makeTCPReady(reqID uint32) []byte {
	pkt := make([]byte, 12)
	copy(pkt[:8], udpTCPReadyMagic)
	binary.BigEndian.PutUint32(pkt[8:12], reqID)
	return pkt
}

func parseTCPTrigger(b []byte) (reqID uint32, clientPort int, ok bool) {
	if len(b) == 14 && bytes.Equal(b[:8], udpTCPPortMagic) {
		return binary.BigEndian.Uint32(b[8:12]), int(binary.BigEndian.Uint16(b[12:14])), true
	}
	if len(b) == 12 && bytes.Equal(b[:8], udpTCPTrigMagic) {
		return binary.BigEndian.Uint32(b[8:12]), 0, true
	}
	return 0, 0, false
}

func parseTCPReady(b []byte) (uint32, bool) {
	if len(b) == 12 && bytes.Equal(b[:8], udpTCPReadyMagic) {
		return binary.BigEndian.Uint32(b[8:12]), true
	}
	return 0, false
}

func nextReqID(counter *atomic.Uint32) uint32 {
	if counter.Load() == 0 {
		var seed [4]byte
		_, _ = rand.Read(seed[:])
		v := binary.BigEndian.Uint32(seed[:])
		if v == 0 {
			v = 1
		}
		counter.CompareAndSwap(0, v)
	}
	id := counter.Add(1)
	if id == 0 {
		id = counter.Add(1)
	}
	return id
}

func isFatalAddrErr(err error) bool {
	return errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.ENETUNREACH)
}

func bindWANUDP(localIP6 string, wanPort, routingMark int) (*net.UDPConn, error) {
	lc := net.ListenConfig{
		Control: makeSockControl(routingMark, true, true),
	}
	bindAddr := fmt.Sprintf("[::]:%d", wanPort)
	if localIP6 != "" {
		bindAddr = fmt.Sprintf("[%s]:%d", localIP6, wanPort)
	}
	pc, err := lc.ListenPacket(context.Background(), "udp6", bindAddr)
	if err != nil && localIP6 != "" {
		pc, err = lc.ListenPacket(context.Background(), "udp6", fmt.Sprintf("[::]:%d", wanPort))
	}
	if err != nil {
		return nil, err
	}
	uc, ok := pc.(*net.UDPConn)
	if !ok {
		_ = pc.Close()
		return nil, fmt.Errorf("expected *net.UDPConn")
	}
	_ = uc.SetReadBuffer(4 << 20)
	_ = uc.SetWriteBuffer(4 << 20)
	return uc, nil
}

// RunUDPServer runs on 8T: punches 8T's cellular firewall toward peer on wan_port -> peer_port,
// forwards raw unwrapped UDP datagrams to local_target, and when enableTCP=true also handles
// unlimited concurrent 0ms-wait TCP tunnels on [8T]:wan_port (443) -> tcp_local_target.
func RunUDPServer(ctx context.Context, cfg Config, resolver *PeerResolver, localIP6 string, enableTCP bool) error {
	if localIP6 == "" {
		_, localIP6 = DetectLocalWANIPv6(ctx)
	}
	wanConn, err := bindWANUDP(localIP6, cfg.WANPort, cfg.RoutingMark)
	if err != nil {
		return fmt.Errorf("bind WAN udp6 [%s]:%d failed: %w", localIP6, cfg.WANPort, err)
	}
	defer wanConn.Close()

	targetAddr, err := net.ResolveUDPAddr("udp", cfg.LocalTarget)
	if err != nil {
		return fmt.Errorf("invalid local_target %q: %w", cfg.LocalTarget, err)
	}
	localConn, err := net.DialUDP("udp", nil, targetAddr)
	if err != nil {
		return fmt.Errorf("dial local_target %s failed: %w", cfg.LocalTarget, err)
	}
	defer localConn.Close()
	_ = localConn.SetReadBuffer(4 << 20)
	_ = localConn.SetWriteBuffer(4 << 20)

	var (
		peerMu        sync.RWMutex
		activePeer    *net.UDPAddr
		lastRealRxSec atomic.Int64
		lastPunchOK   atomic.Int64
		writeErrCount atomic.Int32
		tcpPool       = newTCPServerPool()
	)
	defer tcpPool.CloseAll()

	setPeer := func(addr *net.UDPAddr) {
		peerMu.Lock()
		activePeer = &net.UDPAddr{IP: append(net.IP(nil), addr.IP...), Port: addr.Port, Zone: addr.Zone}
		peerMu.Unlock()
	}
	getPeer := func() *net.UDPAddr {
		peerMu.RLock()
		defer peerMu.RUnlock()
		return activePeer
	}

	if enableTCP {
		logf("INFO", "Dual server ready (UDP + 0ms multi-TCP on :%d): WAN %s (mark=0x%x) <-> UDP %s / TCP %s (peer=%s:%d)",
			cfg.WANPort, wanConn.LocalAddr(), cfg.RoutingMark, cfg.LocalTarget, cfg.TCPLocalTarget, cfg.PeerHost, cfg.PeerPort)
	} else {
		logf("INFO", "UDP server ready: WAN %s (mark=0x%x) <-> local %s (peer=%s:%d)",
			wanConn.LocalAddr(), cfg.RoutingMark, cfg.LocalTarget, cfg.PeerHost, cfg.PeerPort)
	}

	netErrCh := make(chan error, 1)
	reportWriteErr := func(werr error) {
		if werr == nil {
			writeErrCount.Store(0)
			return
		}
		if isFatalAddrErr(werr) || writeErrCount.Add(1) >= 3 {
			select {
			case netErrCh <- werr:
			default:
			}
		}
	}

	go func() {
		select {
		case <-ctx.Done():
		case <-netErrCh:
		}
		_ = wanConn.Close()
		_ = localConn.Close()
	}()

	// Goroutine 1: Server periodic knock to keep 8T's cellular firewall door open for peer
	go func() {
		knockInt := time.Duration(cfg.ServerKnockSec) * time.Second
		if knockInt < 3*time.Second {
			knockInt = 15 * time.Second
		}
		dnsAge := time.Duration(cfg.DNSRefreshSec) * time.Second
		ticker := time.NewTicker(knockInt)
		defer ticker.Stop()

		doKnock := func() {
			if time.Now().Unix()-lastRealRxSec.Load() < int64(cfg.ServerKnockSec)-2 {
				return
			}
			ip, err := resolver.Resolve(ctx, dnsAge)
			if err != nil {
				logf("WARN", "resolve peer %s failed: %v", cfg.PeerHost, err)
				return
			}
			dst := &net.UDPAddr{IP: ip, Port: cfg.PeerPort}
			_, werr := wanConn.WriteToUDP(udpKnockMagic, dst)
			if werr != nil && ctx.Err() == nil {
				logf("WARN", "UDP knock to [%s]:%d failed: %v", ip, cfg.PeerPort, werr)
				reportWriteErr(werr)
			} else {
				reportWriteErr(nil)
			}
		}

		doKnock()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				doKnock()
			}
		}
	}()

	// Goroutine 2: Local Mihomo -> WAN peer (raw unwrapped datagrams)
	go func() {
		buf := make([]byte, 65535)
		for {
			n, err := localConn.Read(buf)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				time.Sleep(50 * time.Millisecond)
				continue
			}
			peer := getPeer()
			if peer == nil {
				continue
			}
			_, _ = wanConn.WriteToUDP(buf[:n], peer)
		}
	}()

	// Main loop: WAN peer -> Local Mihomo (+ 0ms concurrent TCP triggers)
	buf := make([]byte, 65535)
	for {
		n, raddr, err := wanConn.ReadFromUDP(buf)
		if err != nil {
			select {
			case nerr := <-netErrCh:
				return fmt.Errorf("WAN IPv6 write failed (rebind needed): %w", nerr)
			default:
			}
			if ctx.Err() != nil {
				return nil
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		pkt := buf[:n]
		if reqID, clientPort, ok := parseTCPTrigger(pkt); ok {
			setPeer(raddr)
			_, _ = wanConn.WriteToUDP(makeTCPReady(reqID), raddr)
			if enableTCP {
				if clientPort <= 0 {
					clientPort = raddr.Port
				}
				peerIPCopy := append(net.IP(nil), raddr.IP...)
				tcpPool.TriggerConcurrentPunch(ctx, reqID, localIP6, cfg.WANPort, peerIPCopy, clientPort, cfg.RoutingMark, cfg.TCPLocalTarget)
			}
			continue
		}
		isKnock, isAck := isControlPacket(pkt)
		if isKnock {
			setPeer(raddr)
			_, _ = wanConn.WriteToUDP(udpAckMagic, raddr)
			now := time.Now().Unix()
			if now-lastPunchOK.Swap(now) > 300 {
				logf("INFO", "UDP hole punched by peer [%s]:%d", raddr.IP, raddr.Port)
			}
			continue
		}
		if isAck {
			setPeer(raddr)
			now := time.Now().Unix()
			if now-lastPunchOK.Swap(now) > 300 {
				logf("INFO", "UDP punch ACK from peer [%s]:%d", raddr.IP, raddr.Port)
			}
			continue
		}
		setPeer(raddr)
		lastRealRxSec.Store(time.Now().Unix())
		_, _ = localConn.Write(pkt)
	}
}

// RunUDPClient runs on 13T: 0% idle battery, zero-wait 1-RTT concurrent TCP punching,
// and silent flash-friendly logging.
func RunUDPClient(ctx context.Context, cfg Config, resolver *PeerResolver, localIP6 string, enableTCP bool) error {
	if localIP6 == "" {
		_, localIP6 = DetectLocalWANIPv6(ctx)
	}
	wanConn, err := bindWANUDP(localIP6, cfg.WANPort, cfg.RoutingMark)
	if err != nil {
		return fmt.Errorf("bind WAN udp6 [%s]:%d failed: %w", localIP6, cfg.WANPort, err)
	}
	defer wanConn.Close()

	laddr, err := net.ResolveUDPAddr("udp", cfg.LocalListen)
	if err != nil {
		return fmt.Errorf("invalid local_listen %q: %w", cfg.LocalListen, err)
	}
	localConn, err := net.ListenUDP("udp", laddr)
	if err != nil {
		return fmt.Errorf("listen local UDP %s failed: %w", cfg.LocalListen, err)
	}
	defer localConn.Close()
	_ = localConn.SetReadBuffer(4 << 20)
	_ = localConn.SetWriteBuffer(4 << 20)

	var (
		localMu       sync.RWMutex
		localClient   *net.UDPAddr
		lastActiveAt  atomic.Int64
		writeErrCount atomic.Int32
		readyMu       sync.Mutex
		readyWaiters  = make(map[uint32]chan struct{})
		reqCounter    atomic.Uint32
		activeTCP     atomic.Int32
		totalTCP      atomic.Uint64
		lastInfoLog   atomic.Int64
		lastCapWarn   atomic.Int64
	)

	setLocalClient := func(a *net.UDPAddr) {
		localMu.Lock()
		localClient = &net.UDPAddr{IP: append(net.IP(nil), a.IP...), Port: a.Port, Zone: a.Zone}
		localMu.Unlock()
	}
	getLocalClient := func() *net.UDPAddr {
		localMu.RLock()
		defer localMu.RUnlock()
		return localClient
	}

	registerReady := func(id uint32) chan struct{} {
		ch := make(chan struct{}, 1)
		readyMu.Lock()
		readyWaiters[id] = ch
		readyMu.Unlock()
		return ch
	}
	unregisterReady := func(id uint32) {
		readyMu.Lock()
		delete(readyWaiters, id)
		readyMu.Unlock()
	}
	notifyReady := func(id uint32) {
		readyMu.Lock()
		if ch, ok := readyWaiters[id]; ok {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
		readyMu.Unlock()
	}

	netErrCh := make(chan error, 1)
	reportWriteErr := func(werr error) {
		if werr == nil {
			writeErrCount.Store(0)
			return
		}
		if isFatalAddrErr(werr) || writeErrCount.Add(1) >= 3 {
			select {
			case netErrCh <- werr:
			default:
			}
		}
	}

	var tcpLn net.Listener
	if enableTCP {
		tcpLn, err = net.Listen("tcp", cfg.LocalListen)
		if err != nil {
			return fmt.Errorf("listen local TCP %s failed: %w", cfg.LocalListen, err)
		}
		defer tcpLn.Close()
		logf("INFO", "Dual client ready (UDP + 0ms multi-TCP -> :%d, 0%% idle battery): local %s <-> WAN %s -> %s:%d",
			cfg.PeerPort, cfg.LocalListen, wanConn.LocalAddr(), cfg.PeerHost, cfg.PeerPort)
	} else {
		logf("INFO", "UDP client ready (demand-driven, 0%% idle battery): local %s <-> WAN %s -> %s:%d",
			cfg.LocalListen, wanConn.LocalAddr(), cfg.PeerHost, cfg.PeerPort)
	}

	go func() {
		select {
		case <-ctx.Done():
		case <-netErrCh:
		}
		_ = wanConn.Close()
		_ = localConn.Close()
		if tcpLn != nil {
			_ = tcpLn.Close()
		}
	}()

	// Active-only UDP keepalive: sends ZERO packets when idle > ClientIdleTimeout!
	go func() {
		kaInt := time.Duration(cfg.ClientKeepalive) * time.Second
		if kaInt < 5*time.Second {
			kaInt = 20 * time.Second
		}
		dnsAge := time.Duration(cfg.DNSRefreshSec) * time.Second
		ticker := time.NewTicker(kaInt)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				last := lastActiveAt.Load()
				if last == 0 || time.Now().Unix()-last > int64(cfg.ClientIdleTimeout) {
					continue
				}
				ip, err := resolver.Resolve(ctx, dnsAge)
				if err != nil {
					continue
				}
				_, _ = wanConn.WriteToUDP(udpKnockMagic, &net.UDPAddr{IP: ip, Port: cfg.PeerPort})
			}
		}
	}()

	// Goroutine: Unlimited concurrent 0ms-wait TCP client!
	if enableTCP && tcpLn != nil {
		go func() {
			dnsAge := time.Duration(cfg.DNSRefreshSec) * time.Second
			for {
				lc, err := tcpLn.Accept()
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					select {
					case <-netErrCh:
						return
					default:
					}
					time.Sleep(50 * time.Millisecond)
					continue
				}
				if activeTCP.Load() >= maxConcurrentTCP {
					ts := time.Now().Unix()
					if ts-lastCapWarn.Swap(ts) > 30 {
						logf("WARN", "TCP client cap reached (%d active), rejecting excess local conn", maxConcurrentTCP)
					}
					_ = lc.Close()
					continue
				}
				go func(localTCP net.Conn) {
					curLocalIP6 := localIP6
					if curLocalIP6 == "" {
						_, curLocalIP6 = DetectLocalWANIPv6(ctx)
					}
					peerIP6, err := resolver.Resolve(ctx, dnsAge)
					if err != nil || curLocalIP6 == "" {
						logf("WARN", "TCP client cannot resolve local/peer IPv6: %v", err)
						_ = localTCP.Close()
						return
					}

					punchLn, clientPort, err := prepareClientPunchSocket(ctx, curLocalIP6, cfg.RoutingMark)
					if err != nil {
						if _, freshIP := DetectLocalWANIPv6(ctx); freshIP != "" && freshIP != curLocalIP6 {
							curLocalIP6 = freshIP
							punchLn, clientPort, err = prepareClientPunchSocket(ctx, curLocalIP6, cfg.RoutingMark)
						}
					}
					if err != nil {
						logf("WARN", "TCP client bind ephemeral port failed: %v", err)
						_ = localTCP.Close()
						return
					}

					reqID := nextReqID(&reqCounter)
					readyCh := registerReady(reqID)
					defer unregisterReady(reqID)

					trigPkt := makeTCPPortTrigger(reqID, uint16(clientPort))
					dst := &net.UDPAddr{IP: peerIP6, Port: cfg.PeerPort}
					sendTrig := func() error {
						_, werr := wanConn.WriteToUDP(trigPkt, dst)
						reportWriteErr(werr)
						return werr
					}

					// Zero-wait: starts Accept() immediately at t=0ms + sends UDP trigger (0ms + 80ms double-tap)!
					wanTCP, perr := punchClientZeroWait(
						ctx, punchLn, curLocalIP6, clientPort, peerIP6, cfg.PeerPort, cfg.RoutingMark,
						readyCh, sendTrig, 5*time.Second,
					)
					if perr != nil {
						logf("WARN", "TCP punch (id=%d :%d->[%s]:%d) failed: %v", reqID, clientPort, peerIP6, cfg.PeerPort, perr)
						_ = localTCP.Close()
						return
					}

					n := activeTCP.Add(1)
					tot := totalTCP.Add(1)
					ts := time.Now().Unix()
					if tot == 1 || ts-lastInfoLog.Load() >= 300 {
						lastInfoLog.Store(ts)
						logf("INFO", "TCP client active=%d total=%d (latest %s <-> %s)", n, tot, wanTCP.LocalAddr(), wanTCP.RemoteAddr())
					}
					pipeRawTCP(wanTCP, localTCP, false)
					activeTCP.Add(-1)
				}(lc)
			}
		}()
	}

	// Goroutine: WAN peer -> Local Mihomo UDP (+ TCP ready signaling)
	go func() {
		buf := make([]byte, 65535)
		for {
			n, raddr, err := wanConn.ReadFromUDP(buf)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				time.Sleep(50 * time.Millisecond)
				continue
			}
			pkt := buf[:n]
			if reqID, ok := parseTCPReady(pkt); ok {
				notifyReady(reqID)
				continue
			}
			isKnock, isAck := isControlPacket(pkt)
			if isKnock {
				if last := lastActiveAt.Load(); last > 0 && time.Now().Unix()-last <= int64(cfg.ClientIdleTimeout) {
					_, _ = wanConn.WriteToUDP(udpAckMagic, raddr)
				}
				continue
			}
			if isAck {
				continue
			}
			if lc := getLocalClient(); lc != nil {
				_, _ = localConn.WriteToUDP(pkt, lc)
			}
		}
	}()

	// Main loop: Local Mihomo UDP -> WAN peer
	buf := make([]byte, 65535)
	dnsAge := time.Duration(cfg.DNSRefreshSec) * time.Second
	for {
		n, from, err := localConn.ReadFromUDP(buf)
		if err != nil {
			select {
			case nerr := <-netErrCh:
				return fmt.Errorf("WAN IPv6 write failed (rebind needed): %w", nerr)
			default:
			}
			if ctx.Err() != nil {
				return nil
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		setLocalClient(from)
		now := time.Now().Unix()
		wasIdle := now-lastActiveAt.Swap(now) > int64(cfg.ClientKeepalive)

		ip, err := resolver.Resolve(ctx, dnsAge)
		if err != nil {
			logf("WARN", "resolve peer %s failed: %v", cfg.PeerHost, err)
			continue
		}
		dst := &net.UDPAddr{IP: ip, Port: cfg.PeerPort}
		if wasIdle {
			_, _ = wanConn.WriteToUDP(udpKnockMagic, dst)
		}
		_, werr := wanConn.WriteToUDP(buf[:n], dst)
		reportWriteErr(werr)
	}
}

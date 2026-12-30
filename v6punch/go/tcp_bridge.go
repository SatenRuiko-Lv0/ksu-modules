package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxConcurrentTCP  = 256
	wanTCPUserTimeout = 20000 // 20s TCP_USER_TIMEOUT so dead mobile links clear cleanly
	halfCloseGrace    = 5 * time.Second
)

func waitNextEvenSecond(ctx context.Context) bool {
	now := time.Now()
	nextSec := now.Unix() + 1
	if nextSec%2 != 0 {
		nextSec++
	}
	target := time.Unix(nextSec, 0)
	timer := time.NewTimer(time.Until(target))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// closeTCPFast sends RST (SO_LINGER=0) on WAN TCP teardown only when needed (fixed-port mode).
func closeTCPFast(c net.Conn) {
	if c == nil {
		return
	}
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.SetLinger(0)
	}
	_ = c.Close()
}

// tcpServerPool manages unlimited (capped at maxConcurrentTCP) concurrent TCP tunnels on a single
// server port (e.g. [8T]:443) paired with distinct ephemeral client ports ([13T]:52341, 52342, ...).
type tcpServerPool struct {
	mu           sync.Mutex
	seenReq      map[uint32]time.Time
	conns        map[uint32]net.Conn
	activeN      atomic.Int32
	totalServed  atomic.Uint64
	lastInfoLog  atomic.Int64
	lastCapWarn  atomic.Int64
}

func newTCPServerPool() *tcpServerPool {
	return &tcpServerPool{
		seenReq: make(map[uint32]time.Time),
		conns:   make(map[uint32]net.Conn),
	}
}

func (p *tcpServerPool) CloseAll() {
	p.mu.Lock()
	for id, c := range p.conns {
		_ = c.Close()
		delete(p.conns, id)
	}
	p.mu.Unlock()
}

func (p *tcpServerPool) TriggerConcurrentPunch(parentCtx context.Context, reqID uint32, localIP6 string, wanPort int, peerIP6 net.IP, clientPort, routingMark int, localTarget string) {
	now := time.Now()
	p.mu.Lock()
	if _, dup := p.seenReq[reqID]; dup {
		p.mu.Unlock()
		return // Duplicate UDP retry for an already-launched punch
	}
	p.seenReq[reqID] = now
	if len(p.seenReq) > 256 {
		for k, ts := range p.seenReq {
			if now.Sub(ts) > 30*time.Second {
				delete(p.seenReq, k)
			}
		}
	}
	p.mu.Unlock()

	if p.activeN.Load() >= maxConcurrentTCP {
		ts := now.Unix()
		if ts-p.lastCapWarn.Swap(ts) > 30 {
			logf("WARN", "TCP server cap reached (%d active), dropping trigger id=%d", maxConcurrentTCP, reqID)
		}
		return
	}

	// 0ms delay: dial immediately so SYN reaches 13T's pre-bound Accept() in 1 RTT (~50ms)!
	go func() {
		curIP6 := localIP6
		if curIP6 == "" {
			_, curIP6 = DetectLocalWANIPv6(parentCtx)
		}
		wanConn, err := dialTCPFromPort(parentCtx, curIP6, wanPort, peerIP6, clientPort, routingMark, 5*time.Second)
		if err != nil {
			if parentCtx.Err() == nil {
				logf("WARN", "TCP server punch (id=%d :%d->[%s]:%d) failed: %v", reqID, wanPort, peerIP6, clientPort, err)
			}
			return
		}
		localConn, err := net.DialTimeout("tcp", localTarget, 5*time.Second)
		if err != nil {
			logf("WARN", "dial tcp_local_target %s failed: %v", localTarget, err)
			_ = wanConn.Close()
			return
		}

		p.mu.Lock()
		p.conns[reqID] = wanConn
		p.mu.Unlock()
		n := p.activeN.Add(1)
		tot := p.totalServed.Add(1)

		// Quiet flash-friendly logging: log first tunnel + periodic 5-min heartbeat summary only!
		ts := time.Now().Unix()
		if tot == 1 || ts-p.lastInfoLog.Load() >= 300 {
			p.lastInfoLog.Store(ts)
			logf("INFO", "TCP server active=%d total=%d (latest %s <-> %s -> %s)", n, tot, wanConn.LocalAddr(), wanConn.RemoteAddr(), localTarget)
		}

		pipeRawTCP(wanConn, localConn, false)

		p.mu.Lock()
		delete(p.conns, reqID)
		p.mu.Unlock()
		p.activeN.Add(-1)
	}()
}

// dialTCPFromPort binds exact [localIP6]:localPort (SO_REUSEADDR|SO_REUSEPORT|SO_MARK) and dials [peerIP6]:peerPort.
func dialTCPFromPort(ctx context.Context, localIP6 string, localPort int, peerIP6 net.IP, peerPort, routingMark int, timeout time.Duration) (net.Conn, error) {
	if localIP6 == "" {
		return nil, fmt.Errorf("local WAN IPv6 unavailable")
	}
	la, err := net.ResolveTCPAddr("tcp6", fmt.Sprintf("[%s]:%d", localIP6, localPort))
	if err != nil {
		return nil, err
	}
	d := net.Dialer{
		LocalAddr: la,
		Timeout:   timeout,
		Control:   makeSockControl(routingMark, true, true),
	}
	return d.DialContext(ctx, "tcp6", fmt.Sprintf("[%s]:%d", peerIP6.String(), peerPort))
}

// prepareClientPunchSocket binds a fresh ephemeral local IPv6 TCP port (e.g. [13T]:52341)
// with SO_REUSEADDR|SO_REUSEPORT|SO_MARK and begins listening BEFORE signaling the server!
func prepareClientPunchSocket(ctx context.Context, localIP6 string, routingMark int) (ln net.Listener, port int, err error) {
	if localIP6 == "" {
		return nil, 0, fmt.Errorf("local WAN IPv6 unavailable")
	}
	lc := net.ListenConfig{Control: makeSockControl(routingMark, true, true)}
	ln, err = lc.Listen(ctx, "tcp6", fmt.Sprintf("[%s]:0", localIP6))
	if err != nil {
		return nil, 0, err
	}
	ta, ok := ln.Addr().(*net.TCPAddr)
	if !ok || ta.Port <= 0 {
		_ = ln.Close()
		return nil, 0, fmt.Errorf("failed to allocate ephemeral tcp6 port")
	}
	return ln, ta.Port, nil
}

// punchClientZeroWait executes zero-wait TCP punching:
//  1) Immediately begins Accept() on the already-bound ephemeral listener at t=0ms
//  2) Sends UDP trigger immediately (t=0ms) + fast 80ms double-tap + 200ms retries until Accept() or readyCh
//  3) Launches active simultaneous-open Dial() as soon as readyCh arrives (or after 120ms if return UDP was dropped)
//
// On broadband Wi-Fi -> 4G/5G: completes in 1 RTT (~50ms) even if return UDP V6PUNCHR is lost!
// On strict firewall/5G -> 4G/5G: completes via RFC 793 Simultaneous Open in ~90ms!
func punchClientZeroWait(
	ctx context.Context,
	ln net.Listener,
	localIP6 string,
	clientPort int,
	peerIP6 net.IP,
	peerPort, routingMark int,
	readyCh <-chan struct{},
	sendTrigger func() error,
	timeout time.Duration,
) (net.Conn, error) {
	attemptCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	defer ln.Close()

	type res struct {
		conn net.Conn
		err  error
	}
	ch := make(chan res, 2)
	var won atomic.Bool

	go func() {
		<-attemptCtx.Done()
		_ = ln.Close()
	}()

	// 1. Immediate Passive Accept at t=0ms (only accept from peerIP6!)
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				ch <- res{err: aerr}
				return
			}
			ra, ok := c.RemoteAddr().(*net.TCPAddr)
			if !ok || !ra.IP.Equal(peerIP6) {
				_ = c.Close()
				continue
			}
			if won.CompareAndSwap(false, true) {
				ch <- res{conn: c}
			} else {
				_ = c.Close()
			}
			return
		}
	}()

	// 2. UDP trigger sender (0ms + 80ms fast double-tap + 200ms retries until connected or V6PUNCHR)
	//    + 3. Active Simultaneous-Open Dial triggered by V6PUNCHR (or 120ms fallback if return UDP lost)
	go func() {
		if sendTrigger != nil {
			_ = sendTrigger()
		}
		gotReady := false
		// Wait up to 80ms for V6PUNCHR; if not received (and Accept hasn't won), double-tap UDP trigger!
		t80 := time.NewTimer(80 * time.Millisecond)
		select {
		case <-attemptCtx.Done():
			t80.Stop()
			ch <- res{err: attemptCtx.Err()}
			return
		case <-readyCh:
			t80.Stop()
			gotReady = true
		case <-t80.C:
			if won.Load() {
				ch <- res{err: context.Canceled}
				return
			}
			if sendTrigger != nil {
				_ = sendTrigger()
			}
		}

		// Keep retrying UDP trigger in background until connected or V6PUNCHR received
		if !gotReady && sendTrigger != nil {
			go func() {
				ticker := time.NewTicker(200 * time.Millisecond)
				defer ticker.Stop()
				stopAt := time.Now().Add(2200 * time.Millisecond)
				for time.Now().Before(stopAt) {
					select {
					case <-attemptCtx.Done():
						return
					case <-readyCh:
						return
					case <-ticker.C:
						if won.Load() {
							return
						}
						_ = sendTrigger()
					}
				}
			}()
		}

		// Brief 10ms grace on broadband so direct Accept() finishes cleanly; on strict NAT/5G,
		// launch active simultaneous-open SYN immediately!
		if gotReady {
			select {
			case <-attemptCtx.Done():
				ch <- res{err: attemptCtx.Err()}
				return
			case <-time.After(10 * time.Millisecond):
			}
		} else {
			// Wait another 40ms (total 120ms) for V6PUNCHR before launching fallback active SYN
			select {
			case <-attemptCtx.Done():
				ch <- res{err: attemptCtx.Err()}
				return
			case <-readyCh:
			case <-time.After(40 * time.Millisecond):
			}
		}

		if won.Load() {
			ch <- res{err: context.Canceled}
			return
		}
		c, derr := dialTCPFromPort(attemptCtx, localIP6, clientPort, peerIP6, peerPort, routingMark, timeout)
		if derr == nil && c != nil {
			if won.CompareAndSwap(false, true) {
				ch <- res{conn: c}
			} else {
				_ = c.Close()
			}
			return
		}
		ch <- res{err: derr}
	}()

	var firstErr error
	for i := 0; i < 2; i++ {
		select {
		case <-attemptCtx.Done():
			if firstErr != nil {
				return nil, firstErr
			}
			return nil, attemptCtx.Err()
		case r := <-ch:
			if r.conn != nil {
				cancel()
				_ = ln.Close()
				return r.conn, nil
			}
			if firstErr == nil {
				firstErr = r.err
			}
		}
	}
	return nil, firstErr
}

// punchTCPOnce attempts RFC 793 TCP Simultaneous Open (plus passive accept fallback) on exact wanPort <-> peerPort.
func punchTCPOnce(ctx context.Context, localIP6 string, wanPort int, peerIP6 net.IP, peerPort int, routingMark int, timeout time.Duration) (net.Conn, error) {
	if localIP6 == "" {
		return nil, fmt.Errorf("local WAN IPv6 unavailable")
	}
	laddrStr := fmt.Sprintf("[%s]:%d", localIP6, wanPort)
	attemptCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	type res struct {
		conn net.Conn
		err  error
	}
	ch := make(chan res, 2)
	var won atomic.Bool

	var ln net.Listener
	lc := net.ListenConfig{Control: makeSockControl(routingMark, true, true)}
	if l, lerr := lc.Listen(attemptCtx, "tcp6", laddrStr); lerr == nil {
		ln = l
		go func() {
			<-attemptCtx.Done()
			_ = l.Close()
		}()
		go func() {
			c, aerr := l.Accept()
			if aerr == nil {
				if won.CompareAndSwap(false, true) {
					ch <- res{conn: c}
				} else {
					closeTCPFast(c)
				}
			}
		}()
	}

	go func() {
		c, derr := dialTCPFromPort(attemptCtx, localIP6, wanPort, peerIP6, peerPort, routingMark, timeout)
		if derr == nil && c != nil {
			if won.CompareAndSwap(false, true) {
				ch <- res{conn: c}
			} else {
				closeTCPFast(c)
			}
			return
		}
		ch <- res{err: derr}
	}()

	var firstErr error
	for i := 0; i < 2; i++ {
		select {
		case <-attemptCtx.Done():
			if ln != nil {
				_ = ln.Close()
			}
			if firstErr != nil {
				return nil, firstErr
			}
			return nil, attemptCtx.Err()
		case r := <-ch:
			if r.conn != nil {
				cancel()
				if ln != nil {
					_ = ln.Close()
				}
				return r.conn, nil
			}
			if firstErr == nil {
				firstErr = r.err
			}
			if ln == nil {
				return nil, firstErr
			}
		}
	}
	return nil, firstErr
}

// pipeRawTCP bridges two TCP connections using Linux zero-copy splice(2),
// sets TCP_USER_TIMEOUT=20s on WAN, and enforces a 5s half-close read deadline
// so dead mobile sockets never leak goroutines or file descriptors.
func pipeRawTCP(wanConn, localConn net.Conn, fastReset bool) (wanToLocal, localToWan int64, wanReadErr, localReadErr error) {
	if tc, ok := wanConn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(30 * time.Second)
	}
	setTCPUserTimeout(wanConn, wanTCPUserTimeout)
	if tc, ok := localConn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		localToWan, localReadErr = io.Copy(wanConn, localConn)
		if tc, ok := wanConn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		_ = wanConn.SetReadDeadline(time.Now().Add(halfCloseGrace))
	}()
	go func() {
		defer wg.Done()
		wanToLocal, wanReadErr = io.Copy(localConn, wanConn)
		if tc, ok := localConn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		_ = localConn.SetReadDeadline(time.Now().Add(halfCloseGrace))
	}()
	wg.Wait()
	if fastReset {
		time.Sleep(40 * time.Millisecond)
		closeTCPFast(wanConn)
	} else {
		_ = wanConn.Close()
	}
	_ = localConn.Close()
	return wanToLocal, localToWan, wanReadErr, localReadErr
}

// RunTCPServer runs on 8T when protocol=tcp (standalone mode without UDP signaling).
func RunTCPServer(ctx context.Context, cfg Config, resolver *PeerResolver) error {
	target := cfg.TCPLocalTarget
	if target == "" {
		target = cfg.LocalTarget
	}
	logf("INFO", "TCP server ready (simultaneous-open + passive): WAN :%d <-> local %s (peer=%s:%d)",
		cfg.WANPort, target, cfg.PeerHost, cfg.PeerPort)

	dnsAge := time.Duration(cfg.DNSRefreshSec) * time.Second
	for {
		select {
		case <-ctx.Done():
			return nil
		default:
		}
		_, localIP6 := DetectLocalWANIPv6(ctx)
		peerIP6, err := resolver.Resolve(ctx, dnsAge)
		if err != nil || localIP6 == "" {
			time.Sleep(3 * time.Second)
			continue
		}
		if !waitNextEvenSecond(ctx) {
			return nil
		}
		wanConn, err := punchTCPOnce(ctx, localIP6, cfg.WANPort, peerIP6, cfg.PeerPort, cfg.RoutingMark, 5*time.Second)
		if err != nil {
			continue
		}
		localConn, err := net.DialTimeout("tcp", target, 5*time.Second)
		if err != nil {
			logf("WARN", "dial local_target %s failed: %v", target, err)
			closeTCPFast(wanConn)
			time.Sleep(time.Second)
			continue
		}
		pipeRawTCP(wanConn, localConn, true)
	}
}

// RunTCPClient runs on 13T when protocol=tcp (standalone mode without UDP signaling).
func RunTCPClient(ctx context.Context, cfg Config, resolver *PeerResolver) error {
	ln, err := net.Listen("tcp", cfg.LocalListen)
	if err != nil {
		return fmt.Errorf("listen local TCP %s failed: %w", cfg.LocalListen, err)
	}
	defer ln.Close()
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	logf("INFO", "TCP client ready (demand-driven): local %s <-> WAN :%d -> %s:%d",
		cfg.LocalListen, cfg.WANPort, cfg.PeerHost, cfg.PeerPort)

	dnsAge := time.Duration(cfg.DNSRefreshSec) * time.Second
	for {
		localConn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			continue
		}
		go func(lc net.Conn) {
			_, localIP6 := DetectLocalWANIPv6(ctx)
			peerIP6, err := resolver.Resolve(ctx, dnsAge)
			if err != nil || localIP6 == "" {
				logf("WARN", "TCP client cannot resolve local/peer IPv6: %v", err)
				_ = lc.Close()
				return
			}
			var wanConn net.Conn
			for attempt := 0; attempt < 3; attempt++ {
				if !waitNextEvenSecond(ctx) {
					_ = lc.Close()
					return
				}
				c, perr := punchTCPOnce(ctx, localIP6, cfg.WANPort, peerIP6, cfg.PeerPort, cfg.RoutingMark, 4*time.Second)
				if perr == nil {
					wanConn = c
					break
				}
				logf("WARN", "TCP simultaneous-open attempt %d failed: %v", attempt+1, perr)
			}
			if wanConn == nil {
				_ = lc.Close()
				return
			}
			pipeRawTCP(wanConn, lc, true)
		}(localConn)
	}
}

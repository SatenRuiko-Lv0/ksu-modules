package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadV6PunchConfig(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.yaml")
	raw := `# V6Punch config
role: server
protocol: both
wan_port: 443
peer_host: 2001:db8:1::1
peer_port: 443
local_target: 127.0.0.1:10822
tcp_local_target: 127.0.0.1:443
routing_mark: 0x10000000
server_knock_sec: 15
`
	if err := os.WriteFile(p, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Role != "server" || cfg.Protocol != "both" || cfg.WANPort != 443 || cfg.PeerPort != 443 {
		t.Fatalf("unexpected cfg: %+v", cfg)
	}
	if cfg.LocalTarget != "127.0.0.1:10822" || cfg.TCPLocalTarget != "127.0.0.1:443" {
		t.Fatalf("unexpected targets: udp=%s tcp=%s", cfg.LocalTarget, cfg.TCPLocalTarget)
	}
	if cfg.RoutingMark != 0x10000000 || cfg.ServerKnockSec != 15 {
		t.Fatalf("unexpected mark/knock: %+v", cfg)
	}
}

func TestControlPacketDetection(t *testing.T) {
	k, a := isControlPacket(udpKnockMagic)
	if !k || a {
		t.Fatal("expected knock=true ack=false")
	}
	k, a = isControlPacket(udpAckMagic)
	if k || !a {
		t.Fatal("expected knock=false ack=true")
	}
	trig := makeTCPTrigger(0x12345678)
	if id, port, ok := parseTCPTrigger(trig); !ok || id != 0x12345678 || port != 0 {
		t.Fatalf("expected legacy trigger id 0x12345678 port 0, got ok=%v id=0x%x port=%d", ok, id, port)
	}
	ptrig := makeTCPPortTrigger(0xdeadbeef, 52341)
	if id, port, ok := parseTCPTrigger(ptrig); !ok || id != 0xdeadbeef || port != 52341 {
		t.Fatalf("expected port trigger id 0xdeadbeef port 52341, got ok=%v id=0x%x port=%d", ok, id, port)
	}
	rdy := makeTCPReady(0x87654321)
	if id, ok := parseTCPReady(rdy); !ok || id != 0x87654321 {
		t.Fatalf("expected ready id 0x87654321, got ok=%v id=0x%x", ok, id)
	}
	quicPkt := []byte{0xc3, 0x00, 0x00, 0x00, 0x01, 0x08, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff, 0x11, 0x22}
	k, a = isControlPacket(quicPkt)
	if k || a {
		t.Fatal("real QUIC packet must NOT match control magic")
	}
	if _, _, ok := parseTCPTrigger(quicPkt); ok {
		t.Fatal("real QUIC packet must NOT match TCP trigger")
	}
	if _, ok := parseTCPReady(quicPkt); ok {
		t.Fatal("real QUIC packet must NOT match TCP ready")
	}
}

func TestPipeRawTCPCleanClose(t *testing.T) {
	a1, a2 := net.Pipe()
	b1, b2 := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		w2l, l2w, _, _ := pipeRawTCP(a1, b1, false)
		if w2l != 5 || l2w != 4 {
			t.Errorf("expected 5/4 bytes, got %d/%d", w2l, l2w)
		}
	}()
	go func() {
		_, _ = a2.Write([]byte("hello"))
		buf := make([]byte, 16)
		_, _ = a2.Read(buf)
		_ = a2.Close()
	}()
	go func() {
		buf := make([]byte, 16)
		_, _ = b2.Read(buf)
		_, _ = b2.Write([]byte("pong"))
		_ = b2.Close()
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("pipeRawTCP timed out")
	}
}

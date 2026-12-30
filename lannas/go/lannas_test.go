package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestIsLANAddr(t *testing.T) {
	allow := []string{"127.0.0.1:5000", "192.168.43.198:1234", "192.168.45.24:5555", "10.0.0.5:80", "172.16.1.2:80", "[::1]:1112", "[fe80::1]:1112", "[fd00::1]:1112"}
	for _, a := range allow {
		if !IsLANAddr(a) {
			t.Fatalf("expected LAN allow for %s", a)
		}
	}
	deny := []string{"2001:db8:1::1", "[2001:db8:2::1]:443", "198.51.100.1:1111", "8.8.8.8:53", "100.64.1.1:80"}
	for _, d := range deny {
		if IsLANAddr(d) {
			t.Fatalf("expected WAN block for %s", d)
		}
	}
}

func TestVFSContainmentAndList(t *testing.T) {
	tmp := t.TempDir()
	d1 := filepath.Join(tmp, "cloud")
	d2 := filepath.Join(tmp, "box")
	_ = os.MkdirAll(d1, 0755)
	_ = os.MkdirAll(d2, 0755)
	_ = os.WriteFile(filepath.Join(d1, "movie.mp4"), []byte("0123456789abcdef"), 0644)

	vfs := NewVFS([]ShareMount{
		{Name: "内网云盘", Path: d1},
		{Name: "box", Path: d2},
	})

	roots, err := vfs.ListDir("/")
	if err != nil || len(roots) != 2 {
		t.Fatalf("expected 2 roots, got %d err=%v", len(roots), err)
	}
	// Traversal attempt must resolve safely inside root or fail cleanly
	if _, _, _, err := vfs.Resolve("/内网云盘/../../etc/passwd"); err == nil {
		t.Fatalf("expected traversal outside mount to fail")
	}
	realP, mount, _, err := vfs.Resolve("/内网云盘/movie.mp4")
	if err != nil || mount != "内网云盘" || filepath.Base(realP) != "movie.mp4" {
		t.Fatalf("unexpected resolve: %s %s %v", realP, mount, err)
	}
}

func TestWebDAVRangeWebUIAndDLNA(t *testing.T) {
	tmp := t.TempDir()
	cloud := filepath.Join(tmp, "cloud")
	box := filepath.Join(tmp, "box")
	_ = os.MkdirAll(cloud, 0755)
	_ = os.MkdirAll(box, 0755)
	_ = os.WriteFile(filepath.Join(cloud, "demo.mp4"), []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"), 0644)
	_ = os.WriteFile(filepath.Join(box, "secret.yaml"), []byte("key: secret"), 0644)

	cfg := DefaultConfig()
	cfg.Username = "u1"
	cfg.Password = "p1"
	cfg.Shares = []ShareMount{
		{Name: "内网云盘", Path: cloud},
		{Name: "box", Path: box},
	}
	app := &App{cfg: cfg, vfs: NewVFS(cfg.Shares)}
	dlna := NewDLNAServer(app)
	hs := NewHTTPServer(app, dlna, filepath.Join(tmp, "clip.txt"))
	ts := httptest.NewServer(hs)
	defer ts.Close()

	// 1. Unauthenticated WebDAV must return 401
	resp, err := http.Get(ts.URL + "/dav/")
	if err != nil || resp.StatusCode != 401 {
		t.Fatalf("expected 401, got %v %v", resp, err)
	}
	resp.Body.Close()

	// 2. Authenticated PROPFIND
	req, _ := http.NewRequest("PROPFIND", ts.URL+"/dav/", nil)
	req.SetBasicAuth("u1", "p1")
	req.Header.Set("Depth", "1")
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 207 {
		t.Fatalf("expected 207 PROPFIND, got %v %v", resp, err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "box") {
		t.Fatalf("expected mount in PROPFIND body: %s", string(body))
	}

	// 3. Multi-thread HTTP Range (206 Partial Content) on WebDAV
	req, _ = http.NewRequest("GET", ts.URL+"/dav/%E5%86%85%E7%BD%91%E4%BA%91%E7%9B%98/demo.mp4", nil)
	req.SetBasicAuth("u1", "p1")
	req.Header.Set("Range", "bytes=10-19")
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 206 {
		t.Fatalf("expected 206 Range, got %v %v", resp, err)
	}
	chunk, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(chunk) != "ABCDEFGHIJ" {
		t.Fatalf("unexpected Range chunk: %q", string(chunk))
	}

	// 4. WebDAV PUT + Text Editor API + Clipboard API + M3U
	req, _ = http.NewRequest("PUT", ts.URL+"/dav/box/test.txt", strings.NewReader("hello-webdav"))
	req.SetBasicAuth("u1", "p1")
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 201 {
		t.Fatalf("expected 201 PUT, got %v %v", resp, err)
	}
	resp.Body.Close()

	req, _ = http.NewRequest("POST", ts.URL+"/api/clipboard", strings.NewReader(`{"text":"lan-clip-123"}`))
	req.SetBasicAuth("u1", "p1")
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	req, _ = http.NewRequest("GET", ts.URL+"/api/clipboard", nil)
	req.SetBasicAuth("u1", "p1")
	resp, _ = http.DefaultClient.Do(req)
	cb, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(cb), "lan-clip-123") {
		t.Fatalf("clipboard mismatch: %s", string(cb))
	}

	req, _ = http.NewRequest("GET", ts.URL+"/playlist.m3u", nil)
	req.SetBasicAuth("u1", "p1")
	resp, _ = http.DefaultClient.Do(req)
	m3u, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(m3u), "demo.mp4") || strings.Contains(string(m3u), "secret.yaml") {
		t.Fatalf("unexpected M3U: %s", string(m3u))
	}

	// 5. DLNA SOAP Browse (must include demo.mp4, MUST NOT leak box/secret.yaml!)
	soap := `<Browse><ObjectID>0</ObjectID><BrowseFlag>BrowseDirectChildren</BrowseFlag><StartingIndex>0</StartingIndex><RequestedCount>20</RequestedCount></Browse>`
	resp, err = http.Post(ts.URL+"/dlna/control", "text/xml", strings.NewReader(soap))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("DLNA browse failed: %v %v", resp, err)
	}
	sb, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(sb), "demo") || strings.Contains(string(sb), "secret") {
		t.Fatalf("DLNA browse leaked or missed items: %s", string(sb))
	}
}

func TestFTPFullCycleWithREST(t *testing.T) {
	tmp := t.TempDir()
	cloud := filepath.Join(tmp, "cloud")
	_ = os.MkdirAll(cloud, 0755)
	_ = os.WriteFile(filepath.Join(cloud, "中文视频.mp4"), []byte("0123456789abcdefghij"), 0644)

	cfg := DefaultConfig()
	cfg.Username = "u1"
	cfg.Password = "p1"
	cfg.FTPPort = 0
	cfg.FTPPasvMin = 51000
	cfg.FTPPasvMax = 51020
	cfg.Shares = []ShareMount{{Name: "内网云盘", Path: cloud}}

	app := &App{cfg: cfg, vfs: NewVFS(cfg.Shares)}
	ftpSrv := NewFTPServer(app)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go ftpSrv.handleClient(ctx, c)
		}
	}()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	r := bufio.NewReader(conn)
	cmd := func(line string) string {
		if line != "" {
			_, _ = fmt.Fprintf(conn, "%s\r\n", line)
		}
		resp, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("ftp read err on %q: %v", line, err)
		}
		return resp
	}

	if !strings.HasPrefix(cmd(""), "220") {
		t.Fatal("missing 220 banner")
	}
	if !strings.HasPrefix(cmd("USER u1"), "331") {
		t.Fatal("USER failed")
	}
	if !strings.HasPrefix(cmd("PASS p1"), "230") {
		t.Fatal("PASS failed")
	}
	if !strings.HasPrefix(cmd("CWD /内网云盘"), "250") {
		t.Fatal("CWD UTF-8 failed")
	}

	rePasv := regexp.MustCompile(`\((\d+),(\d+),(\d+),(\d+),(\d+),(\d+)\)`)
	openPasv := func() net.Conn {
		pResp := cmd("PASV")
		m := rePasv.FindStringSubmatch(pResp)
		if len(m) != 7 {
			t.Fatalf("bad PASV: %s", pResp)
		}
		p1, _ := strconv.Atoi(m[5])
		p2, _ := strconv.Atoi(m[6])
		dc, err := net.Dial("tcp", fmt.Sprintf("%s.%s.%s.%s:%d", m[1], m[2], m[3], m[4], p1*256+p2))
		if err != nil {
			t.Fatalf("pasv dial err: %v", err)
		}
		return dc
	}

	// Test REST 10 + RETR (resume / multi-thread chunk!)
	if !strings.HasPrefix(cmd("REST 10"), "350") {
		t.Fatal("REST failed")
	}
	dc := openPasv()
	if !strings.HasPrefix(cmd("RETR 中文视频.mp4"), "150") {
		t.Fatal("RETR 150 failed")
	}
	data, _ := io.ReadAll(dc)
	dc.Close()
	if !strings.HasPrefix(cmd(""), "226") {
		t.Fatal("RETR 226 failed")
	}
	if string(data) != "abcdefghij" {
		t.Fatalf("expected resumed chunk 'abcdefghij', got %q", string(data))
	}

	// Test STOR upload + DELE
	dc2 := openPasv()
	if !strings.HasPrefix(cmd("STOR up.txt"), "150") {
		t.Fatal("STOR 150 failed")
	}
	_, _ = io.Copy(dc2, bytes.NewReader([]byte("uploaded-ok")))
	dc2.Close()
	if !strings.HasPrefix(cmd(""), "226") {
		t.Fatal("STOR 226 failed")
	}
	if got, _ := os.ReadFile(filepath.Join(cloud, "up.txt")); string(got) != "uploaded-ok" {
		t.Fatalf("uploaded mismatch: %q", string(got))
	}
	if !strings.HasPrefix(cmd("DELE up.txt"), "250") {
		t.Fatal("DELE failed")
	}
}

package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type FTPServer struct {
	app      *App
	listener net.Listener
	pasvSeq  atomic.Uint32
}

func NewFTPServer(app *App) *FTPServer {
	return &FTPServer{app: app}
}

func (s *FTPServer) Run(ctx context.Context) error {
	cfg := s.app.GetConfig()
	if !cfg.FTPEnabled {
		return nil
	}
	addr := fmt.Sprintf(":%d", cfg.FTPPort)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("ftp listen %s: %w", addr, err)
	}
	s.listener = ln
	defer ln.Close()
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	logf("INFO", "FTP server listening on %s (lan_only=%v pasv=%d-%d)", addr, cfg.LANOnly, cfg.FTPPasvMin, cfg.FTPPasvMax)

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			continue
		}
		if s.app.GetConfig().LANOnly && !IsLANAddr(conn.RemoteAddr().String()) {
			_ = conn.Close()
			continue
		}
		go s.handleClient(ctx, conn)
	}
}

type ftpSession struct {
	srv      *FTPServer
	ctrl     net.Conn
	r        *bufio.Reader
	w        *bufio.Writer
	mu       sync.Mutex
	user     string
	authed   bool
	cwd      string
	restPos  int64
	renameFr string
	pasvLn   net.Listener
	portAddr string
}

func (s *FTPServer) handleClient(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(30 * time.Second)
		_ = tc.SetNoDelay(true)
	}
	sess := &ftpSession{
		srv:  s,
		ctrl: conn,
		r:    bufio.NewReaderSize(conn, 8192),
		w:    bufio.NewWriterSize(conn, 8192),
		cwd:  "/",
	}
	defer sess.closePasv()

	sess.reply(220, "LanNAS FTP Server Ready (UTF-8, Multi-Thread, Zero-Copy)")

	for {
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Minute))
		line, err := sess.r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			continue
		}
		cmd, arg := line, ""
		if sp := strings.IndexByte(line, ' '); sp > 0 {
			cmd = line[:sp]
			arg = strings.TrimSpace(line[sp+1:])
		}
		cmd = strings.ToUpper(cmd)

		if cmd == "QUIT" {
			sess.reply(221, "Goodbye.")
			return
		}
		sess.dispatch(cmd, arg)
	}
}

func (sess *ftpSession) reply(code int, msg string) {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	_, _ = fmt.Fprintf(sess.w, "%d %s\r\n", code, msg)
	_ = sess.w.Flush()
}

func (sess *ftpSession) writeRaw(s string) {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	_, _ = sess.w.WriteString(s)
	_ = sess.w.Flush()
}

func (sess *ftpSession) closePasv() {
	if sess.pasvLn != nil {
		_ = sess.pasvLn.Close()
		sess.pasvLn = nil
	}
}

func (sess *ftpSession) resolvePath(arg string) string {
	arg = strings.ReplaceAll(arg, "\\", "/")
	if arg == "" || arg == "." {
		return sess.cwd
	}
	if strings.HasPrefix(arg, "/") {
		return cleanVPath(arg)
	}
	return cleanVPath(path.Join(sess.cwd, arg))
}

func (sess *ftpSession) openDataConn() (net.Conn, error) {
	if sess.pasvLn != nil {
		ln := sess.pasvLn
		sess.pasvLn = nil
		defer ln.Close()
		if tl, ok := ln.(*net.TCPListener); ok {
			_ = tl.SetDeadline(time.Now().Add(20 * time.Second))
		}
		c, err := ln.Accept()
		if err != nil {
			return nil, err
		}
		if sess.srv.app.GetConfig().LANOnly && !IsLANAddr(c.RemoteAddr().String()) {
			_ = c.Close()
			return nil, fmt.Errorf("non-LAN data peer rejected")
		}
		return c, nil
	}
	if sess.portAddr != "" {
		addr := sess.portAddr
		sess.portAddr = ""
		if sess.srv.app.GetConfig().LANOnly && !IsLANAddr(addr) {
			return nil, fmt.Errorf("non-LAN PORT target rejected")
		}
		return net.DialTimeout("tcp", addr, 10*time.Second)
	}
	return nil, fmt.Errorf("no PASV/EPSV/PORT configured")
}

func (sess *ftpSession) openPasvListener() (net.IP, int, error) {
	sess.closePasv()
	sess.portAddr = ""

	// Match exact local IPv4 interface that accepted the control connection (e.g. 192.168.43.1 or 192.168.45.1)
	var localIP net.IP
	if ta, ok := sess.ctrl.LocalAddr().(*net.TCPAddr); ok {
		if ip4 := ta.IP.To4(); ip4 != nil && !ip4.IsUnspecified() {
			localIP = ip4
		}
	}
	if localIP == nil {
		localIP = net.IPv4(127, 0, 0, 1)
	}

	cfg := sess.srv.app.GetConfig()
	span := cfg.FTPPasvMax - cfg.FTPPasvMin + 1
	if span < 1 {
		span = 1
	}
	start := int(sess.srv.pasvSeq.Add(1)-1) % span
	for i := 0; i < span; i++ {
		port := cfg.FTPPasvMin + (start+i)%span
		ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
		if err == nil {
			sess.pasvLn = ln
			return localIP, port, nil
		}
	}
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		return nil, 0, err
	}
	sess.pasvLn = ln
	return localIP, ln.Addr().(*net.TCPAddr).Port, nil
}

func (sess *ftpSession) dispatch(cmd, arg string) {
	cfg := sess.srv.app.GetConfig()

	switch cmd {
	case "USER":
		sess.user = arg
		if cfg.Username == "" && cfg.Password == "" {
			sess.authed = true
			sess.reply(230, "Login successful.")
		} else {
			sess.reply(331, "Please specify the password.")
		}
		return
	case "PASS":
		if cfg.CheckAuth(sess.user, arg) {
			sess.authed = true
			sess.reply(230, "Login successful.")
		} else {
			sess.authed = false
			sess.reply(530, "Login incorrect.")
		}
		return
	case "SYST":
		sess.reply(215, "UNIX Type: L8")
		return
	case "FEAT":
		sess.writeRaw("211-Features:\r\n UTF8\r\n SIZE\r\n MDTM\r\n REST STREAM\r\n PASV\r\n EPSV\r\n MLST type*;size*;modify*;perm*;\r\n MLSD\r\n211 End\r\n")
		return
	case "OPTS":
		if strings.HasPrefix(strings.ToUpper(arg), "UTF8") {
			sess.reply(200, "UTF8 mode enabled.")
		} else {
			sess.reply(200, "OK")
		}
		return
	case "NOOP":
		sess.reply(200, "NOOP ok.")
		return
	case "AUTH":
		sess.reply(502, "Plain LAN FTP; use WebDAV/FTP inside trusted LAN.")
		return
	}

	if !sess.authed {
		sess.reply(530, "Please login with USER and PASS.")
		return
	}

	vfs := sess.srv.app.vfs

	switch cmd {
	case "PWD", "XPWD":
		sess.reply(257, fmt.Sprintf("%q is the current directory", sess.cwd))
	case "TYPE":
		sess.reply(200, "Switching to Binary mode.")
	case "MODE":
		sess.reply(200, "Mode set to Stream.")
	case "STRU":
		sess.reply(200, "Structure set to File.")
	case "CWD":
		target := sess.resolvePath(arg)
		st, err := vfs.Stat(target)
		if err != nil || !st.IsDir {
			sess.reply(550, "Failed to change directory.")
			return
		}
		sess.cwd = st.VPath
		sess.reply(250, "Directory successfully changed.")
	case "CDUP", "XCUP":
		if sess.cwd != "/" {
			sess.cwd = cleanVPath(path.Dir(sess.cwd))
		}
		sess.reply(250, "Directory successfully changed.")
	case "PASV":
		ip, port, err := sess.openPasvListener()
		if err != nil {
			sess.reply(425, "Cannot open passive connection.")
			return
		}
		ip4 := ip.To4()
		sess.reply(227, fmt.Sprintf("Entering Passive Mode (%d,%d,%d,%d,%d,%d).",
			ip4[0], ip4[1], ip4[2], ip4[3], port>>8, port&0xff))
	case "EPSV":
		_, port, err := sess.openPasvListener()
		if err != nil {
			sess.reply(425, "Cannot open extended passive connection.")
			return
		}
		sess.reply(229, fmt.Sprintf("Entering Extended Passive Mode (|||%d|)", port))
	case "PORT":
		parts := strings.Split(arg, ",")
		if len(parts) != 6 {
			sess.reply(501, "Invalid PORT arguments.")
			return
		}
		var nums [6]int
		for i, p := range parts {
			v, err := strconv.Atoi(strings.TrimSpace(p))
			if err != nil || v < 0 || v > 255 {
				sess.reply(501, "Invalid PORT value.")
				return
			}
			nums[i] = v
		}
		sess.closePasv()
		sess.portAddr = fmt.Sprintf("%d.%d.%d.%d:%d", nums[0], nums[1], nums[2], nums[3], nums[4]*256+nums[5])
		sess.reply(200, "PORT command successful.")
	case "SIZE":
		target := sess.resolvePath(arg)
		st, err := vfs.Stat(target)
		if err != nil || st.IsDir {
			sess.reply(550, "Could not get file size.")
			return
		}
		sess.reply(213, strconv.FormatInt(st.Size, 10))
	case "MDTM":
		target := sess.resolvePath(arg)
		st, err := vfs.Stat(target)
		if err != nil {
			sess.reply(550, "Could not get modification time.")
			return
		}
		sess.reply(213, st.ModTime.UTC().Format("20060102150405"))
	case "REST":
		pos, err := strconv.ParseInt(strings.TrimSpace(arg), 10, 64)
		if err != nil || pos < 0 {
			sess.reply(501, "Invalid REST offset.")
			return
		}
		sess.restPos = pos
		sess.reply(350, fmt.Sprintf("Restart position accepted (%d).", pos))
	case "MLST":
		target := sess.resolvePath(arg)
		st, err := vfs.Stat(target)
		if err != nil {
			sess.reply(550, "File not found.")
			return
		}
		sess.writeRaw(fmt.Sprintf("250-Listing %s\r\n %s\r\n250 End\r\n", target, formatMLSEntry(st)))
	case "LIST", "NLST", "MLSD":
		// Strip optional LIST flags like "-la" or "-a"
		targetArg := arg
		if cmd == "LIST" && strings.HasPrefix(targetArg, "-") {
			if sp := strings.IndexByte(targetArg, ' '); sp > 0 {
				targetArg = strings.TrimSpace(targetArg[sp+1:])
			} else {
				targetArg = ""
			}
		}
		target := sess.resolvePath(targetArg)
		entries, err := vfs.ListDir(target)
		if err != nil {
			if st, serr := vfs.Stat(target); serr == nil && !st.IsDir {
				entries = []VFSEntry{st}
			} else {
				sess.reply(550, "Failed to list directory.")
				return
			}
		}
		sess.reply(150, "Opening data connection for directory list.")
		dc, err := sess.openDataConn()
		if err != nil {
			sess.reply(425, "Failed to open data connection.")
			return
		}
		bw := bufio.NewWriter(dc)
		for _, e := range entries {
			switch cmd {
			case "NLST":
				_, _ = fmt.Fprintf(bw, "%s\r\n", e.Name)
			case "MLSD":
				_, _ = fmt.Fprintf(bw, "%s\r\n", formatMLSEntry(e))
			default:
				_, _ = fmt.Fprintf(bw, "%s\r\n", formatUnixListEntry(e))
			}
		}
		_ = bw.Flush()
		_ = dc.Close()
		sess.reply(226, "Directory send OK.")
	case "RETR":
		target := sess.resolvePath(arg)
		realPath, _, isRoot, err := vfs.Resolve(target)
		if err != nil || isRoot {
			sess.reply(550, "File not found.")
			return
		}
		f, err := os.Open(realPath)
		if err != nil {
			sess.reply(550, "Failed to open file.")
			return
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil || fi.IsDir() {
			sess.reply(550, "Cannot retrieve directory.")
			return
		}
		if sess.restPos > 0 {
			if _, err := f.Seek(sess.restPos, io.SeekStart); err != nil {
				sess.restPos = 0
				sess.reply(550, "Seek failed.")
				return
			}
			sess.restPos = 0
		}
		sess.reply(150, fmt.Sprintf("Opening BINARY mode data connection for %s (%d bytes).", path.Base(target), fi.Size()))
		dc, err := sess.openDataConn()
		if err != nil {
			sess.reply(425, "Failed to open data connection.")
			return
		}
		// io.Copy(*net.TCPConn, *os.File) uses Linux zero-copy sendfile(2)!
		_, copyErr := io.Copy(dc, f)
		_ = dc.Close()
		if copyErr != nil {
			sess.reply(426, "Transfer aborted.")
			return
		}
		sess.reply(226, "Transfer complete.")
	case "STOR", "APPE":
		if cfg.ReadOnly {
			sess.reply(550, "Server is read-only.")
			return
		}
		target := sess.resolvePath(arg)
		if vfs.IsMountRoot(target) {
			sess.reply(550, "Cannot write directly to virtual root.")
			return
		}
		realPath, _, _, err := vfs.Resolve(target)
		if err != nil {
			sess.reply(550, "Invalid path.")
			return
		}
		flags := os.O_CREATE | os.O_WRONLY
		if cmd == "APPE" {
			flags |= os.O_APPEND
		} else if sess.restPos > 0 {
			// resume write without truncating
		} else {
			flags |= os.O_TRUNC
		}
		f, err := os.OpenFile(realPath, flags, 0644)
		if err != nil {
			sess.reply(550, "Failed to create file.")
			return
		}
		if cmd == "STOR" && sess.restPos > 0 {
			_, _ = f.Seek(sess.restPos, io.SeekStart)
			sess.restPos = 0
		}
		sess.reply(150, "Ok to send data.")
		dc, err := sess.openDataConn()
		if err != nil {
			_ = f.Close()
			sess.reply(425, "Failed to open data connection.")
			return
		}
		_, copyErr := io.Copy(f, dc)
		_ = dc.Close()
		closeErr := f.Close()
		if copyErr != nil || closeErr != nil {
			sess.reply(426, "Upload failed.")
			return
		}
		sess.reply(226, "Transfer complete.")
	case "DELE":
		if cfg.ReadOnly {
			sess.reply(550, "Read-only.")
			return
		}
		target := sess.resolvePath(arg)
		if vfs.IsMountRoot(target) {
			sess.reply(550, "Cannot delete mount root.")
			return
		}
		realPath, _, _, err := vfs.Resolve(target)
		if err != nil || os.Remove(realPath) != nil {
			sess.reply(550, "Delete failed.")
			return
		}
		sess.reply(250, "Delete operation successful.")
	case "MKD", "XMKD":
		if cfg.ReadOnly {
			sess.reply(550, "Read-only.")
			return
		}
		target := sess.resolvePath(arg)
		if vfs.IsMountRoot(target) {
			sess.reply(550, "Cannot create virtual root.")
			return
		}
		realPath, _, _, err := vfs.Resolve(target)
		if err != nil || os.MkdirAll(realPath, 0755) != nil {
			sess.reply(550, "Create directory failed.")
			return
		}
		sess.reply(257, fmt.Sprintf("%q created", target))
	case "RMD", "XRMD":
		if cfg.ReadOnly {
			sess.reply(550, "Read-only.")
			return
		}
		target := sess.resolvePath(arg)
		if vfs.IsMountRoot(target) {
			sess.reply(550, "Cannot remove mount root.")
			return
		}
		realPath, _, _, err := vfs.Resolve(target)
		if err != nil || os.Remove(realPath) != nil {
			sess.reply(550, "Remove directory failed (ensure directory is empty).")
			return
		}
		sess.reply(250, "Remove directory successful.")
	case "RNFR":
		if cfg.ReadOnly {
			sess.reply(550, "Read-only.")
			return
		}
		target := sess.resolvePath(arg)
		if vfs.IsMountRoot(target) {
			sess.reply(550, "Cannot rename mount root.")
			return
		}
		if _, err := vfs.Stat(target); err != nil {
			sess.reply(550, "Source not found.")
			return
		}
		sess.renameFr = target
		sess.reply(350, "Ready for RNTO.")
	case "RNTO":
		if cfg.ReadOnly || sess.renameFr == "" {
			sess.reply(503, "Bad sequence of commands.")
			return
		}
		fromV := sess.renameFr
		sess.renameFr = ""
		toV := sess.resolvePath(arg)
		if vfs.IsMountRoot(toV) {
			sess.reply(550, "Cannot overwrite mount root.")
			return
		}
		fromR, _, _, err1 := vfs.Resolve(fromV)
		toR, _, _, err2 := vfs.Resolve(toV)
		if err1 != nil || err2 != nil || movePathSafe(fromR, toR) != nil {
			sess.reply(550, "Rename failed.")
			return
		}
		sess.reply(250, "Rename successful.")
	case "ABOR":
		sess.closePasv()
		sess.reply(226, "Aborted.")
	default:
		sess.reply(502, "Command not implemented.")
	}
}

func formatMLSEntry(e VFSEntry) string {
	typ := "file"
	perm := "rw"
	if e.IsDir {
		typ = "dir"
		perm = "elcpm"
	}
	return fmt.Sprintf("type=%s;size=%d;modify=%s;perm=%s; %s",
		typ, e.Size, e.ModTime.UTC().Format("20060102150405"), perm, e.Name)
}

func formatUnixListEntry(e VFSEntry) string {
	perms := "-rw-r--r--"
	links := 1
	if e.IsDir {
		perms = "drwxr-xr-x"
		links = 2
	}
	t := e.ModTime
	var ts string
	if time.Since(t) > 180*24*time.Hour || time.Until(t) > 24*time.Hour {
		ts = t.Format("Jan _2  2006")
	} else {
		ts = t.Format("Jan _2 15:04")
	}
	return fmt.Sprintf("%s %3d root root %12d %s %s", perms, links, e.Size, ts, e.Name)
}

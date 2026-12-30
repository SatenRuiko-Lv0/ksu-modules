package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type HTTPServer struct {
	app      *App
	dlna     *DLNAServer
	clipMu   sync.RWMutex
	clipText string
	clipPath string
}

func NewHTTPServer(app *App, dlna *DLNAServer, clipPath string) *HTTPServer {
	s := &HTTPServer{
		app:      app,
		dlna:     dlna,
		clipPath: clipPath,
	}
	if b, err := os.ReadFile(clipPath); err == nil {
		s.clipText = string(b)
	}
	return s
}

func (s *HTTPServer) Run(ctx context.Context) error {
	cfg := s.app.GetConfig()
	if !cfg.WebDAVEnabled && !cfg.DLNAEnabled {
		return nil
	}
	addr := fmt.Sprintf(":%d", cfg.HTTPPort)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("http listen %s: %w", addr, err)
	}
	srv := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		<-ctx.Done()
		cctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(cctx)
	}()
	logf("INFO", "HTTP/WebDAV/WebUI/DLNA listening on %s (lan_only=%v webdav=%v dlna=%v)",
		addr, cfg.LANOnly, cfg.WebDAVEnabled, cfg.DLNAEnabled)
	err = srv.Serve(ln)
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

func (s *HTTPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	cfg := s.app.GetConfig()
	if cfg.LANOnly && !IsLANAddr(r.RemoteAddr) {
		http.Error(w, "LAN access only", http.StatusForbidden)
		return
	}

	// DLNA endpoints (LAN-only, no Basic Auth because TVs/projectors do not send HTTP auth;
	// strictly scoped ONLY to cfg.DLNAShare, never box or sdcard!)
	if strings.HasPrefix(r.URL.Path, "/dlna/") {
		if !cfg.DLNAEnabled || s.dlna == nil {
			http.NotFound(w, r)
			return
		}
		s.dlna.ServeHTTP(w, r)
		return
	}

	if !cfg.WebDAVEnabled {
		http.NotFound(w, r)
		return
	}

	// Require HTTP Basic Auth for WebDAV, WebUI, API, and M3U
	if cfg.Username != "" || cfg.Password != "" {
		u, p, ok := r.BasicAuth()
		if !ok || !cfg.CheckAuth(u, p) {
			w.Header().Set("WWW-Authenticate", `Basic realm="LanNAS"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
	}

	switch {
	case r.URL.Path == "/dav" || strings.HasPrefix(r.URL.Path, "/dav/"):
		s.handleWebDAV(w, r)
	case r.URL.Path == "/playlist.m3u":
		s.handleM3U(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/"):
		s.handleAPI(w, r)
	case strings.HasPrefix(r.URL.Path, "/raw/"):
		s.handleRawFile(w, r)
	default:
		s.handleWebUI(w, r)
	}
}

// --- RFC 4918 WebDAV (/dav/) ---

func (s *HTTPServer) handleWebDAV(w http.ResponseWriter, r *http.Request) {
	cfg := s.app.GetConfig()
	vfs := s.app.vfs

	sub := strings.TrimPrefix(r.URL.Path, "/dav")
	if sub == "" {
		sub = "/"
	}
	vpath := cleanVPath(sub)

	w.Header().Set("DAV", "1, 2")
	w.Header().Set("MS-Author-Via", "DAV")

	switch r.Method {
	case http.MethodOptions:
		w.Header().Set("Allow", "OPTIONS, GET, HEAD, PUT, DELETE, PROPFIND, PROPPATCH, MKCOL, MOVE, COPY, LOCK, UNLOCK")
		w.WriteHeader(http.StatusOK)

	case http.MethodGet, http.MethodHead:
		s.serveVFSFile(w, r, vpath, false)

	case "PROPFIND":
		depth := r.Header.Get("Depth")
		if depth == "" {
			depth = "1"
		}
		st, err := vfs.Stat(vpath)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		items := []VFSEntry{st}
		if st.IsDir && depth != "0" {
			if children, lerr := vfs.ListDir(vpath); lerr == nil {
				items = append(items, children...)
			}
		}
		var b strings.Builder
		b.WriteString(`<?xml version="1.0" encoding="utf-8"?>`)
		b.WriteString(`<D:multistatus xmlns:D="DAV:">`)
		for _, it := range items {
			href := encodeDAVHref("/dav", it.VPath, it.IsDir)
			b.WriteString(`<D:response><D:href>`)
			_ = xml.EscapeText(&b, []byte(href))
			b.WriteString(`</D:href><D:propstat><D:prop>`)
			b.WriteString(`<D:displayname>`)
			_ = xml.EscapeText(&b, []byte(it.Name))
			b.WriteString(`</D:displayname>`)
			b.WriteString(`<D:getlastmodified>` + it.ModTime.UTC().Format(http.TimeFormat) + `</D:getlastmodified>`)
			etag := fmt.Sprintf(`"%x-%x"`, it.ModTime.UnixNano(), it.Size)
			b.WriteString(`<D:getetag>` + etag + `</D:getetag>`)
			if it.IsDir {
				b.WriteString(`<D:resourcetype><D:collection/></D:resourcetype>`)
			} else {
				b.WriteString(`<D:resourcetype/>`)
				fmt.Fprintf(&b, `<D:getcontentlength>%d</D:getcontentlength>`, it.Size)
				b.WriteString(`<D:getcontenttype>`)
				_ = xml.EscapeText(&b, []byte(it.Mime))
				b.WriteString(`</D:getcontenttype>`)
			}
			b.WriteString(`</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>`)
		}
		b.WriteString(`</D:multistatus>`)
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, b.String())

	case http.MethodPut:
		if cfg.ReadOnly {
			http.Error(w, "Read-only", http.StatusForbidden)
			return
		}
		if vfs.IsMountRoot(vpath) {
			http.Error(w, "Cannot PUT on virtual root", http.StatusForbidden)
			return
		}
		realPath, _, _, err := vfs.Resolve(vpath)
		if err != nil {
			http.Error(w, "Invalid path", http.StatusForbidden)
			return
		}
		if err := os.MkdirAll(filepath.Dir(realPath), 0755); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		existed := false
		if _, serr := os.Stat(realPath); serr == nil {
			existed = true
		}
		f, err := os.OpenFile(realPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, copyErr := io.Copy(f, r.Body)
		closeErr := f.Close()
		if copyErr != nil || closeErr != nil {
			http.Error(w, "Write failed", http.StatusInternalServerError)
			return
		}
		if existed {
			w.WriteHeader(http.StatusNoContent)
		} else {
			w.WriteHeader(http.StatusCreated)
		}

	case "MKCOL":
		if cfg.ReadOnly || vfs.IsMountRoot(vpath) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		realPath, _, _, err := vfs.Resolve(vpath)
		if err != nil {
			http.Error(w, "Invalid path", http.StatusForbidden)
			return
		}
		if _, serr := os.Stat(realPath); serr == nil {
			http.Error(w, "Already exists", http.StatusMethodNotAllowed)
			return
		}
		if err := os.Mkdir(realPath, 0755); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusCreated)

	case http.MethodDelete:
		if cfg.ReadOnly || vfs.IsMountRoot(vpath) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		realPath, _, _, err := vfs.Resolve(vpath)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if err := os.RemoveAll(realPath); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)

	case "MOVE", "COPY":
		if cfg.ReadOnly || vfs.IsMountRoot(vpath) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		destHdr := r.Header.Get("Destination")
		if destHdr == "" {
			http.Error(w, "Missing Destination", http.StatusBadRequest)
			return
		}
		u, err := url.Parse(destHdr)
		if err != nil {
			http.Error(w, "Bad Destination", http.StatusBadRequest)
			return
		}
		destSub := strings.TrimPrefix(u.Path, "/dav")
		destV := cleanVPath(destSub)
		if vfs.IsMountRoot(destV) {
			http.Error(w, "Cannot overwrite mount root", http.StatusForbidden)
			return
		}
		srcReal, _, _, err1 := vfs.Resolve(vpath)
		dstReal, _, _, err2 := vfs.Resolve(destV)
		if err1 != nil || err2 != nil {
			http.Error(w, "Invalid path", http.StatusForbidden)
			return
		}
		if r.Method == "MOVE" {
			if err := movePathSafe(srcReal, dstReal); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusCreated)
			return
		}
		if err := copyPathRecursive(srcReal, dstReal); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)

	case "LOCK":
		token := fmt.Sprintf("opaquelocktoken:lannas-%d", time.Now().UnixNano())
		w.Header().Set("Lock-Token", "<"+token+">")
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?><D:prop xmlns:D="DAV:"><D:lockdiscovery><D:activelock><D:locktype><D:write/></D:locktype><D:lockscope><D:exclusive/></D:lockscope><D:depth>0</D:depth><D:timeout>Second-600</D:timeout><D:locktoken><D:href>%s</D:href></D:locktoken></D:activelock></D:lockdiscovery></D:prop>`, token)

	case "UNLOCK":
		w.WriteHeader(http.StatusNoContent)

	case "PROPPATCH":
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusMultiStatus)
		fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?><D:multistatus xmlns:D="DAV:"><D:response><D:href>%s</D:href><D:propstat><D:prop/><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response></D:multistatus>`, encodeDAVHref("/dav", vpath, false))

	default:
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}

func encodeDAVHref(prefix, vpath string, isDir bool) string {
	vpath = cleanVPath(vpath)
	if vpath == "/" {
		return prefix + "/"
	}
	parts := strings.Split(strings.TrimPrefix(vpath, "/"), "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	out := prefix + "/" + strings.Join(parts, "/")
	if isDir && !strings.HasSuffix(out, "/") {
		out += "/"
	}
	return out
}

func movePathSafe(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// Cross-filesystem move fallback (e.g. /sdcard <-> /data/adb/coreproxy EXDEV)
	if err := copyPathRecursive(src, dst); err != nil {
		return err
	}
	return os.RemoveAll(src)
}

func copyPathRecursive(src, dst string) error {
	fi, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fi.Mode())
		if err != nil {
			return err
		}
		_, cerr := io.Copy(out, in)
		if err := out.Close(); err != nil {
			return err
		}
		return cerr
	}
	if err := os.MkdirAll(dst, fi.Mode()); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := copyPathRecursive(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// serveVFSFile uses http.ServeContent -> full HTTP Range multi-thread + Linux sendfile(2) zero-copy!
func (s *HTTPServer) serveVFSFile(w http.ResponseWriter, r *http.Request, vpath string, download bool) {
	realPath, _, isRoot, err := s.app.vfs.Resolve(vpath)
	if err != nil || isRoot {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(realPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", guessMime(fi.Name(), false))
	w.Header().Set("Accept-Ranges", "bytes")
	if download {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`,
			strings.ReplaceAll(fi.Name(), `"`, "_"), url.PathEscape(fi.Name())))
	}
	http.ServeContent(w, r, fi.Name(), fi.ModTime(), f)
}

func (s *HTTPServer) handleRawFile(w http.ResponseWriter, r *http.Request) {
	sub := strings.TrimPrefix(r.URL.Path, "/raw")
	vpath := cleanVPath(sub)
	download := r.URL.Query().Get("dl") == "1"
	s.serveVFSFile(w, r, vpath, download)
}

func (s *HTTPServer) handleM3U(w http.ResponseWriter, r *http.Request) {
	cfg := s.app.GetConfig()
	share := r.URL.Query().Get("share")
	if share == "" {
		share = cfg.DLNAShare
	}
	media := s.app.vfs.ScanMediaFiles(share, false)
	scheme := "http"
	host := r.Host
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	for _, m := range media {
		href := encodeDAVHref("/dav", m.VPath, false)
		fmt.Fprintf(&b, "#EXTINF:-1,%s\n%s://%s%s\n", m.Name, scheme, host, href)
	}
	w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="lannas_playlist.m3u"`)
	_, _ = io.WriteString(w, b.String())
}

// --- WebUI JSON API (/api/*) ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *HTTPServer) handleAPI(w http.ResponseWriter, r *http.Request) {
	cfg := s.app.GetConfig()
	vfs := s.app.vfs

	switch r.URL.Path {
	case "/api/list":
		vpath := cleanVPath(r.URL.Query().Get("path"))
		entries, err := vfs.ListDir(vpath)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"path":       vpath,
			"read_only":  cfg.ReadOnly,
			"ftp_port":   cfg.FTPPort,
			"http_port":  cfg.HTTPPort,
			"dlna_name":  cfg.DLNAName,
			"dlna_on":    cfg.DLNAEnabled,
			"mdns_host":  cfg.MDNSHostname + ".local",
			"entries":    entries,
		})

	case "/api/upload":
		if r.Method != http.MethodPost || cfg.ReadOnly {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		dirV := cleanVPath(r.URL.Query().Get("dir"))
		name := path.Base(strings.ReplaceAll(r.URL.Query().Get("name"), "\\", "/"))
		if dirV == "/" || name == "" || name == "." || name == "/" {
			http.Error(w, "Invalid destination", http.StatusBadRequest)
			return
		}
		targetV := cleanVPath(path.Join(dirV, name))
		realPath, _, _, err := vfs.Resolve(targetV)
		if err != nil {
			http.Error(w, "Invalid path", http.StatusForbidden)
			return
		}
		f, err := os.OpenFile(realPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		n, cerr := io.Copy(f, r.Body)
		closeErr := f.Close()
		if cerr != nil || closeErr != nil {
			http.Error(w, "Upload failed", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bytes": n, "vpath": targetV})

	case "/api/mkdir":
		if r.Method != http.MethodPost || cfg.ReadOnly {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		var req struct {
			Path string `json:"path"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "Bad JSON", http.StatusBadRequest)
			return
		}
		vpath := cleanVPath(req.Path)
		if vfs.IsMountRoot(vpath) {
			http.Error(w, "Cannot create virtual root", http.StatusForbidden)
			return
		}
		realPath, _, _, err := vfs.Resolve(vpath)
		if err != nil || os.MkdirAll(realPath, 0755) != nil {
			http.Error(w, "mkdir failed", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "/api/delete":
		if r.Method != http.MethodPost || cfg.ReadOnly {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		var req struct {
			Path string `json:"path"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "Bad JSON", http.StatusBadRequest)
			return
		}
		vpath := cleanVPath(req.Path)
		if vfs.IsMountRoot(vpath) {
			http.Error(w, "Cannot delete virtual root", http.StatusForbidden)
			return
		}
		realPath, _, _, err := vfs.Resolve(vpath)
		if err != nil || os.RemoveAll(realPath) != nil {
			http.Error(w, "delete failed", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "/api/rename":
		if r.Method != http.MethodPost || cfg.ReadOnly {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		var req struct {
			From string `json:"from"`
			To   string `json:"to"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "Bad JSON", http.StatusBadRequest)
			return
		}
		fromV, toV := cleanVPath(req.From), cleanVPath(req.To)
		if vfs.IsMountRoot(fromV) || vfs.IsMountRoot(toV) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		fromR, _, _, e1 := vfs.Resolve(fromV)
		toR, _, _, e2 := vfs.Resolve(toV)
		if e1 != nil || e2 != nil || movePathSafe(fromR, toR) != nil {
			http.Error(w, "rename failed", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "/api/text":
		vpath := cleanVPath(r.URL.Query().Get("path"))
		if vfs.IsMountRoot(vpath) {
			http.Error(w, "Invalid file", http.StatusBadRequest)
			return
		}
		realPath, _, _, err := vfs.Resolve(vpath)
		if err != nil {
			http.Error(w, "Invalid path", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodGet {
			fi, serr := os.Stat(realPath)
			if serr != nil || fi.IsDir() {
				http.NotFound(w, r)
				return
			}
			if fi.Size() > 2*1024*1024 {
				http.Error(w, "File too large for text editor (>2MB)", http.StatusRequestEntityTooLarge)
				return
			}
			data, rerr := os.ReadFile(realPath)
			if rerr != nil {
				http.Error(w, rerr.Error(), http.StatusInternalServerError)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"path": vpath, "content": string(data)})
			return
		}
		if r.Method == http.MethodPost {
			if cfg.ReadOnly {
				http.Error(w, "Read-only", http.StatusForbidden)
				return
			}
			var req struct {
				Content string `json:"content"`
			}
			if json.NewDecoder(io.LimitReader(r.Body, 3*1024*1024)).Decode(&req) != nil {
				http.Error(w, "Bad JSON", http.StatusBadRequest)
				return
			}
			if err := os.WriteFile(realPath, []byte(req.Content), 0644); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bytes": len(req.Content)})
			return
		}
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)

	case "/api/clipboard":
		if r.Method == http.MethodGet {
			s.clipMu.RLock()
			txt := s.clipText
			s.clipMu.RUnlock()
			writeJSON(w, http.StatusOK, map[string]any{"text": txt})
			return
		}
		if r.Method == http.MethodPost {
			var req struct {
				Text string `json:"text"`
			}
			if json.NewDecoder(io.LimitReader(r.Body, 512*1024)).Decode(&req) != nil {
				http.Error(w, "Bad JSON", http.StatusBadRequest)
				return
			}
			s.clipMu.Lock()
			s.clipText = req.Text
			s.clipMu.Unlock()
			if s.clipPath != "" {
				_ = os.WriteFile(s.clipPath, []byte(req.Text), 0600)
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)

	default:
		http.NotFound(w, r)
	}
}

//go:embed webui.html
var webUIHTML string

func (s *HTTPServer) handleWebUI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, webUIHTML)
}

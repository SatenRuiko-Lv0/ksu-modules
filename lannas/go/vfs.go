package main

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type VFSEntry struct {
	Name    string    `json:"name"`
	VPath   string    `json:"vpath"`
	IsDir   bool      `json:"is_dir"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
	Mime    string    `json:"mime,omitempty"`
}

type VFS struct {
	mu     sync.RWMutex
	mounts []ShareMount
	byName map[string]ShareMount
}

func NewVFS(mounts []ShareMount) *VFS {
	v := &VFS{}
	v.Update(mounts)
	return v
}

func (v *VFS) Update(mounts []ShareMount) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.mounts = make([]ShareMount, 0, len(mounts))
	v.byName = make(map[string]ShareMount, len(mounts))
	for _, m := range mounts {
		clean := ShareMount{Name: m.Name, Path: filepath.Clean(m.Path)}
		v.mounts = append(v.mounts, clean)
		v.byName[clean.Name] = clean
	}
}

func (v *VFS) Mounts() []ShareMount {
	v.mu.RLock()
	defer v.mu.RUnlock()
	out := make([]ShareMount, len(v.mounts))
	copy(out, v.mounts)
	return out
}

func cleanVPath(vpath string) string {
	vpath = strings.ReplaceAll(vpath, "\\", "/")
	if !strings.HasPrefix(vpath, "/") {
		vpath = "/" + vpath
	}
	c := path.Clean(vpath)
	if !strings.HasPrefix(c, "/") {
		c = "/" + c
	}
	return c
}

// Resolve maps a virtual path ("/", "/内网云盘/a.mp4", "/box/mihomo/config.yaml")
// to its real host filesystem path with strict traversal containment.
func (v *VFS) Resolve(vpath string) (realPath string, mountName string, isVirtualRoot bool, err error) {
	c := cleanVPath(vpath)
	if c == "/" {
		return "", "", true, nil
	}
	trimmed := strings.TrimPrefix(c, "/")
	parts := strings.SplitN(trimmed, "/", 2)
	shareName := parts[0]
	rel := ""
	if len(parts) == 2 {
		rel = parts[1]
	}

	v.mu.RLock()
	m, ok := v.byName[shareName]
	v.mu.RUnlock()
	if !ok {
		return "", "", false, os.ErrNotExist
	}

	base := filepath.Clean(m.Path)
	if rel == "" {
		return base, shareName, false, nil
	}
	joined := filepath.Clean(filepath.Join(base, filepath.FromSlash(rel)))
	// Strict boundary containment: prevent ../../ escaping base mount!
	if joined != base && !strings.HasPrefix(joined, base+string(filepath.Separator)) {
		return "", "", false, fmt.Errorf("path traversal blocked")
	}
	return joined, shareName, false, nil
}

func (v *VFS) IsMountRoot(vpath string) bool {
	c := cleanVPath(vpath)
	if c == "/" {
		return true
	}
	trimmed := strings.TrimPrefix(c, "/")
	if strings.Contains(trimmed, "/") {
		return false
	}
	v.mu.RLock()
	_, ok := v.byName[trimmed]
	v.mu.RUnlock()
	return ok
}

func (v *VFS) Stat(vpath string) (VFSEntry, error) {
	c := cleanVPath(vpath)
	realPath, _, isRoot, err := v.Resolve(c)
	if err != nil {
		return VFSEntry{}, err
	}
	if isRoot {
		return VFSEntry{
			Name:    "/",
			VPath:   "/",
			IsDir:   true,
			ModTime: time.Now(),
		}, nil
	}
	fi, err := os.Stat(realPath)
	if err != nil {
		return VFSEntry{}, err
	}
	return VFSEntry{
		Name:    path.Base(c),
		VPath:   c,
		IsDir:   fi.IsDir(),
		Size:    fi.Size(),
		ModTime: fi.ModTime(),
		Mime:    guessMime(c, fi.IsDir()),
	}, nil
}

func (v *VFS) ListDir(vpath string) ([]VFSEntry, error) {
	c := cleanVPath(vpath)
	realPath, _, isRoot, err := v.Resolve(c)
	if err != nil {
		return nil, err
	}
	if isRoot {
		mounts := v.Mounts()
		out := make([]VFSEntry, 0, len(mounts))
		for _, m := range mounts {
			mt := time.Now()
			if fi, serr := os.Stat(m.Path); serr == nil {
				mt = fi.ModTime()
			}
			out = append(out, VFSEntry{
				Name:    m.Name,
				VPath:   "/" + m.Name,
				IsDir:   true,
				ModTime: mt,
			})
		}
		return out, nil
	}
	entries, err := os.ReadDir(realPath)
	if err != nil {
		return nil, err
	}
	out := make([]VFSEntry, 0, len(entries))
	for _, de := range entries {
		info, ierr := de.Info()
		if ierr != nil {
			continue
		}
		childV := path.Join(c, de.Name())
		// Follow symlinks for IsDir/Size if pointing inside real target
		isDir := de.IsDir()
		size := info.Size()
		modTime := info.ModTime()
		if info.Mode()&os.ModeSymlink != 0 {
			if st, serr := os.Stat(filepath.Join(realPath, de.Name())); serr == nil {
				isDir = st.IsDir()
				size = st.Size()
				modTime = st.ModTime()
			}
		}
		out = append(out, VFSEntry{
			Name:    de.Name(),
			VPath:   childV,
			IsDir:   isDir,
			Size:    size,
			ModTime: modTime,
			Mime:    guessMime(de.Name(), isDir),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func guessMime(name string, isDir bool) string {
	if isDir {
		return "httpd/unix-directory"
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".mp4", ".m4v":
		return "video/mp4"
	case ".mkv":
		return "video/x-matroska"
	case ".webm":
		return "video/webm"
	case ".mov":
		return "video/quicktime"
	case ".ts", ".m2ts":
		return "video/mp2t"
	case ".avi":
		return "video/x-msvideo"
	case ".flv":
		return "video/x-flv"
	case ".mp3":
		return "audio/mpeg"
	case ".flac":
		return "audio/flac"
	case ".wav":
		return "audio/wav"
	case ".m4a", ".aac":
		return "audio/mp4"
	case ".ogg", ".opus":
		return "audio/ogg"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".svg":
		return "image/svg+xml"
	case ".srt":
		return "application/x-subrip"
	case ".ass", ".ssa", ".vtt":
		return "text/plain; charset=utf-8"
	case ".txt", ".log", ".yaml", ".yml", ".json", ".conf", ".sh", ".prop", ".md", ".xml", ".ini":
		return "text/plain; charset=utf-8"
	case ".pdf":
		return "application/pdf"
	case ".apk":
		return "application/vnd.android.package-archive"
	case ".zip":
		return "application/zip"
	default:
		return "application/octet-stream"
	}
}

func isMediaFile(name string) (kind string, ok bool) {
	switch strings.ToLower(path.Ext(name)) {
	case ".mp4", ".mkv", ".mov", ".webm", ".ts", ".m2ts", ".avi", ".m4v", ".flv":
		return "video", true
	case ".mp3", ".flac", ".wav", ".m4a", ".aac", ".ogg", ".opus":
		return "audio", true
	case ".jpg", ".jpeg", ".png", ".webp", ".gif":
		return "image", true
	default:
		return "", false
	}
}

// ScanMediaFiles recursively collects video/audio files under a single named share (e.g. "内网云盘").
func (v *VFS) ScanMediaFiles(shareName string, includeImages bool) []VFSEntry {
	realRoot, _, _, err := v.Resolve("/" + shareName)
	if err != nil || realRoot == "" {
		return nil
	}
	var res []VFSEntry
	_ = filepath.WalkDir(realRoot, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && p != realRoot {
				return filepath.SkipDir
			}
			return nil
		}
		kind, ok := isMediaFile(d.Name())
		if !ok || (kind == "image" && !includeImages) {
			return nil
		}
		rel, rerr := filepath.Rel(realRoot, p)
		if rerr != nil {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		vp := "/" + shareName + "/" + filepath.ToSlash(rel)
		res = append(res, VFSEntry{
			Name:    d.Name(),
			VPath:   vp,
			IsDir:   false,
			Size:    info.Size(),
			ModTime: info.ModTime(),
			Mime:    guessMime(d.Name(), false),
		})
		return nil
	})
	sort.Slice(res, func(i, j int) bool {
		return strings.ToLower(res[i].VPath) < strings.ToLower(res[j].VPath)
	})
	return res
}

package main

import (
	"encoding/json"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var subExt = map[string]bool{".srt": true, ".vtt": true}

var videoExt = map[string]bool{".mp4": true, ".mkv": true, ".avi": true, ".ts": true, ".m4v": true, ".mov": true, ".webm": true, ".mpg": true, ".mpeg": true, ".wmv": true, ".flv": true, ".3gp": true}

type scanFile struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	Mtime   int64  `json:"mtime"`
	Writing bool   `json:"writing,omitempty"`
}

// a file changed in the last 30 s is still being copied or downloaded (XC_VM waits the same)
const fileStable = 30 * time.Second

// a file dated in the future (wrong date kept by a copy, e.g. 2098) is not being written: it would wait for ever
func writing(mt time.Time) bool {
	age := time.Since(mt)
	return age > -time.Minute && age < fileStable
}

// handleScan lists video files under a folder of this server (watch folders); exts = the folder's allowed extensions (empty = all)
func handleScan(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string   `json:"path"`
		Exts []string `json:"exts"`
		Flat bool     `json:"flat"` // only the folder itself, not its sub folders (XC VM "scan recursively" off)
	}
	json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req)
	allow := videoExt
	if len(req.Exts) > 0 {
		allow = map[string]bool{}
		for _, e := range req.Exts {
			allow["."+strings.ToLower(strings.TrimPrefix(e, "."))] = true
		}
	}
	root := filepath.Clean(req.Path)
	if !filepath.IsAbs(root) {
		jsonErr(w, 400, "path must be absolute")
		return
	}
	st, err := os.Stat(root)
	if err != nil || !st.IsDir() {
		jsonErr(w, 404, "folder not found or not readable on this server")
		return
	}
	files, subs := []scanFile{}, []scanFile{}
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && (req.Flat || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if subExt[strings.ToLower(filepath.Ext(p))] && !strings.HasPrefix(d.Name(), ".") {
			if info, err := d.Info(); err == nil && info.Size() > 0 && len(subs) < 200000 {
				subs = append(subs, scanFile{p, info.Size(), info.ModTime().Unix(), false})
			}
			return nil
		}
		if !allow[strings.ToLower(filepath.Ext(p))] || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		if info, err := d.Info(); err == nil && info.Size() > 0 {
			files = append(files, scanFile{p, info.Size(), info.ModTime().Unix(), writing(info.ModTime())})
		}
		if len(files) >= 200000 {
			return filepath.SkipAll
		}
		return nil
	})
	json.NewEncoder(w).Encode(map[string]any{"files": files, "subtitles": subs})
}

// handleFolderItems: what a created channel's folder plays on this server, in order (shown in the panel)
func handleFolderItems(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req)
	dir := filepath.Clean(req.Path)
	if !filepath.IsAbs(dir) {
		jsonErr(w, 400, "path must be absolute")
		return
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		jsonErr(w, 404, "folder not found or not readable on this server")
		return
	}
	fs := folderFiles(dir, maxPlayItems)
	json.NewEncoder(w).Encode(map[string]any{"path": dir, "total": len(fs), "files": fs[:min(len(fs), 300)]})
}

type lsEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Size int64  `json:"size,omitempty"`
	Kind string `json:"kind,omitempty"`
}

// handleLs lists one folder of this server for the panel's file browser: sub folders, video and subtitle files (hidden ones skipped)
func handleLs(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req)
	dir := filepath.Clean(req.Path)
	if !filepath.IsAbs(dir) {
		jsonErr(w, 400, "path must be absolute")
		return
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		jsonErr(w, 404, "folder not found or not readable on this server")
		return
	}
	dirs, files := []lsEntry{}, []lsEntry{}
	for _, e := range ents {
		n := e.Name()
		if strings.HasPrefix(n, ".") {
			continue
		}
		p := filepath.Join(dir, n)
		info, err := os.Stat(p) // follows symlinks
		if err != nil {
			continue
		}
		if info.IsDir() {
			if len(dirs) < 5000 {
				dirs = append(dirs, lsEntry{Name: n, Path: p})
			}
			continue
		}
		ext := strings.ToLower(filepath.Ext(n))
		kind := ""
		if videoExt[ext] {
			kind = "video"
		} else if subExt[ext] {
			kind = "sub"
		}
		if kind != "" && len(files) < 5000 {
			files = append(files, lsEntry{Name: n, Path: p, Size: info.Size(), Kind: kind})
		}
	}
	parent := filepath.Dir(dir)
	if parent == dir {
		parent = ""
	}
	json.NewEncoder(w).Encode(map[string]any{"path": dir, "parent": parent, "dirs": dirs, "files": files,
		"truncated": len(dirs) >= 5000 || len(files) >= 5000})
}

// handleFetch downloads a provider URL through the engine (same proxy / user agent logic as sources)
func handleFetch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL   string `json:"url"`
		Proxy string `json:"proxy"`
		UA    string `json:"ua"`
	}
	json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req)
	if !strings.HasPrefix(req.URL, "http://") && !strings.HasPrefix(req.URL, "https://") {
		jsonErr(w, 400, "bad url")
		return
	}
	c := &Content{UserAgent: req.UA, Proxy: req.Proxy}
	up, err := newUpstreamReq("GET", req.URL, c)
	if err != nil {
		jsonErr(w, 400, "bad url")
		return
	}
	cl := *client(req.Proxy)
	cl.Timeout = 120 * time.Second
	resp, err := cl.Do(up)
	if err != nil {
		jsonErr(w, 502, "provider unreachable: "+err.Error())
		return
	}
	defer resp.Body.Close()
	w.Header().Set("X-Upstream-Status", resp.Status)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, io.LimitReader(resp.Body, 256<<20))
}

func jsonErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

var netPrev struct {
	rx, tx uint64
	t      time.Time
}

// sysExtra: disk, network rates, uptime and load for the dashboard
func sysExtra(st map[string]any) {
	diskStats(st)
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		var up float64
		if f := strings.Fields(string(b)); len(f) > 0 {
			up, _ = parseFloat(f[0])
		}
		st["uptime_s"] = int64(up)
	}
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		if f := strings.Fields(string(b)); len(f) > 2 {
			st["load"] = strings.Join(f[:3], " ")
		}
	}
	if b, err := os.ReadFile("/proc/net/dev"); err == nil {
		var rx, tx uint64
		for _, l := range strings.Split(string(b), "\n")[2:] {
			name, rest, ok := strings.Cut(l, ":")
			name = strings.TrimSpace(name)
			if !ok || name == "lo" || strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "br-") || strings.HasPrefix(name, "wg") {
				continue
			}
			f := strings.Fields(rest)
			if len(f) > 8 {
				a, _ := parseUint(f[0])
				b, _ := parseUint(f[8])
				rx, tx = rx+a, tx+b
			}
		}
		now := time.Now()
		if !netPrev.t.IsZero() && rx >= netPrev.rx && tx >= netPrev.tx {
			sec := now.Sub(netPrev.t).Seconds()
			st["net_in_mbps"] = round1(float64(rx-netPrev.rx) * 8 / sec / 1e6)
			st["net_out_mbps"] = round1(float64(tx-netPrev.tx) * 8 / sec / 1e6)
		}
		netPrev.rx, netPrev.tx, netPrev.t = rx, tx, now
	}
}

func parseFloat(s string) (float64, error) { return strconv.ParseFloat(s, 64) }
func parseUint(s string) (uint64, error)   { return strconv.ParseUint(s, 10, 64) }
func round1(f float64) float64             { return math.Round(f*10) / 10 }

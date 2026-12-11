package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

/* ---------- EPG recordings: the channel's TS is written to a file between start and end ---------- */

var recDir = envOr("NP_REC_DIR", "/var/lib/nexpanel/recordings")

type recJob struct {
	ID       int64 `json:"id"`
	StreamID int64 `json:"stream_id"`
	Start    int64 `json:"start"`
	End      int64 `json:"end"`
}

type recorder struct {
	job   recJob
	h     *Hub
	mu    sync.Mutex
	f     *os.File
	path  string
	bytes int64
	err   string
}

var (
	recMu   sync.Mutex
	running = map[int64]*recorder{}
)

func (h *Hub) recSeg(d []byte, t time.Time) {
	h.recMu.Lock()
	rs := append([]*recorder{}, h.recs...)
	h.recMu.Unlock()
	for _, r := range rs {
		if u := t.Unix(); u >= r.job.Start-10 && u < r.job.End {
			r.write(d)
		}
	}
}

func (h *Hub) recCount() int {
	h.recMu.Lock()
	defer h.recMu.Unlock()
	return len(h.recs)
}

func (r *recorder) write(d []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return
	}
	if n, err := r.f.Write(d); err != nil {
		r.err = "disk write failed: " + err.Error()
		r.f.Close()
		r.f = nil
	} else {
		r.bytes += int64(n)
	}
}

func recordLoop() {
	os.MkdirAll(recDir, 0o755)
	for !draining.Load() {
		var jobs []recJob
		if err := panelGet("/internal/recordings", &jobs); err == nil {
			now := time.Now().Unix()
			want := map[int64]bool{}
			for _, j := range jobs {
				want[j.ID] = true
				recMu.Lock()
				_, on := running[j.ID]
				recMu.Unlock()
				if !on && j.Start <= now+20 && j.End > now {
					startRec(j)
				} else if !on && j.End <= now {
					// ended while the engine was restarting: report what was written before
					r := &recorder{job: j, path: filepath.Join(recDir, fmt.Sprintf("rec_%d.ts", j.ID))}
					if st, err := os.Stat(r.path); err == nil {
						r.bytes = st.Size()
					}
					finishRec(r, false)
				}
			}
			recMu.Lock()
			var stop, live []*recorder
			for id, r := range running {
				if !want[id] || now >= r.job.End {
					stop = append(stop, r)
				} else if r.f != nil {
					live = append(live, r)
				}
			}
			recMu.Unlock()
			for _, r := range stop {
				finishRec(r, !want[r.job.ID])
			}
			for _, r := range live {
				reattach(r)
			}
		}
		time.Sleep(10 * time.Second)
	}
}

func startRec(j recJob) {
	c, err := streamCfg(j.StreamID)
	r := &recorder{job: j, path: filepath.Join(recDir, fmt.Sprintf("rec_%d.ts", j.ID))}
	recMu.Lock()
	running[j.ID] = r
	recMu.Unlock()
	if err != nil {
		r.err = "channel not found"
		return
	}
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		r.err = "cannot create file: " + err.Error()
		return
	}
	r.f = f
	h := getHub(j.StreamID, c)
	r.h = h
	h.recMu.Lock()
	h.recs = append(h.recs, r)
	h.recMu.Unlock()
	h.lastUse.Store(time.Now().Unix())
	log.Printf("recording %d of stream %d started", j.ID, j.StreamID)
}

// the channel's hub may have been restarted (new sources, servers): keep writing from the current one
func reattach(r *recorder) {
	c, err := streamCfg(r.job.StreamID)
	if err != nil {
		return
	}
	h := getHub(r.job.StreamID, c)
	if h == r.h {
		return
	}
	if old := r.h; old != nil {
		old.recMu.Lock()
		for i, x := range old.recs {
			if x == r {
				old.recs = append(old.recs[:i], old.recs[i+1:]...)
				break
			}
		}
		old.recMu.Unlock()
	}
	h.recMu.Lock()
	h.recs = append(h.recs, r)
	h.recMu.Unlock()
	r.h = h
}

func finishRec(r *recorder, cancelled bool) {
	recMu.Lock()
	delete(running, r.job.ID)
	recMu.Unlock()
	if h := r.h; h != nil {
		h.recMu.Lock()
		for i, x := range h.recs {
			if x == r {
				h.recs = append(h.recs[:i], h.recs[i+1:]...)
				break
			}
		}
		h.recMu.Unlock()
	}
	r.mu.Lock()
	if r.f != nil {
		r.f.Close()
		r.f = nil
	}
	ok := r.err == "" && r.bytes > 0 && !cancelled
	msg := r.err
	if msg == "" && r.bytes == 0 {
		msg = "the channel sent no data"
	}
	if cancelled {
		msg = "cancelled"
	}
	r.mu.Unlock()
	if !ok {
		os.Remove(r.path)
	}
	panelPost("/internal/recording_done", map[string]any{"id": r.job.ID, "ok": ok, "path": r.path, "bytes": r.bytes, "error": msg}, nil)
}

/* ---------- VOD subtitles: SRT / WebVTT files served as WebVTT (UTF-8) ---------- */

var srtTime = regexp.MustCompile(`(\d{1,2}:\d{2}:\d{2}),(\d{3})`)

// /subtitle/{user}/{pass}/{movie|series}/{id}/{n}.vtt
func serveSubtitle(w http.ResponseWriter, r *http.Request, user, pass, kind, id, file string) {
	vid, err1 := strconv.ParseInt(id, 10, 64)
	n, err2 := strconv.Atoi(strings.TrimSuffix(file, ".vtt"))
	if err1 != nil || err2 != nil || (kind != "movie" && kind != "series") {
		http.NotFound(w, r)
		return
	}
	res, err := authorize(user, pass, kind, vid, clientIP(r), r.UserAgent(), "sub", viaOf(r))
	if err != nil {
		authFail(w, r, authWho{user, pass, kind, vid}, err, "")
		return
	}
	if res.Redirect != "" {
		http.Redirect(w, r, strings.TrimRight(redirectTo(r, res), "/")+r.URL.RequestURI(), http.StatusFound)
		return
	}
	subs := res.Content.Subtitles
	if n < 0 || n >= len(subs) {
		http.NotFound(w, r)
		return
	}
	src := subs[n]
	var raw []byte
	if strings.HasPrefix(src, "/") || strings.HasPrefix(src, "file://") {
		p := filepath.Clean(strings.TrimPrefix(src, "file://"))
		if ext := strings.ToLower(filepath.Ext(p)); ext != ".srt" && ext != ".vtt" {
			http.NotFound(w, r)
			return
		}
		raw, err = os.ReadFile(p)
	} else {
		var req *http.Request
		if req, err = newUpstreamReq("GET", src, &res.Content); err == nil {
			var resp *http.Response
			if resp, err = client(res.Content.Proxy).Do(req.WithContext(r.Context())); err == nil {
				raw, err = io.ReadAll(io.LimitReader(resp.Body, 8<<20))
				resp.Body.Close()
			}
		}
	}
	if err != nil || len(raw) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Write(toVTT(raw))
}

func toVTT(b []byte) []byte {
	b = []byte(strings.TrimPrefix(string(b), "\ufeff"))
	if len(b) >= 2 && (b[0] == 0xFF && b[1] == 0xFE || b[0] == 0xFE && b[1] == 0xFF) {
		b = utf16ToUTF8(b)
	}
	if !utf8.Valid(b) {
		b = cp1252ToUTF8(b)
	}
	s := strings.ReplaceAll(strings.ReplaceAll(string(b), "\r\n", "\n"), "\r", "\n")
	if strings.HasPrefix(s, "WEBVTT") {
		return []byte(s)
	}
	var out strings.Builder
	out.WriteString("WEBVTT\n\n")
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, "-->") {
			line = srtTime.ReplaceAllString(line, "$1.$2")
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return []byte(out.String())
}

func utf16ToUTF8(b []byte) []byte {
	le := b[0] == 0xFF
	var out []rune
	for i := 2; i+1 < len(b); i += 2 {
		v := uint16(b[i])<<8 | uint16(b[i+1])
		if le {
			v = uint16(b[i+1])<<8 | uint16(b[i])
		}
		out = append(out, rune(v))
	}
	return []byte(string(out))
}

var cp1252 = map[byte]rune{0x80: '€', 0x82: '‚', 0x83: 'ƒ', 0x84: '„', 0x85: '…', 0x86: '†', 0x87: '‡', 0x88: 'ˆ', 0x89: '‰', 0x8A: 'Š', 0x8B: '‹',
	0x8C: 'Œ', 0x8E: 'Ž', 0x91: '‘', 0x92: '’', 0x93: '“', 0x94: '”', 0x95: '•', 0x96: '–', 0x97: '—', 0x98: '˜', 0x99: '™', 0x9A: 'š',
	0x9B: '›', 0x9C: 'œ', 0x9E: 'ž', 0x9F: 'Ÿ'}

func cp1252ToUTF8(b []byte) []byte {
	out := make([]rune, 0, len(b))
	for _, c := range b {
		if r, ok := cp1252[c]; ok {
			out = append(out, r)
		} else {
			out = append(out, rune(c))
		}
	}
	return []byte(string(out))
}

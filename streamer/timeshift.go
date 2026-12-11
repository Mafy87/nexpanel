package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"
)

// Xtream catch-up: /timeshift/{user}/{pass}/{minutes}/{YYYY-MM-DD:HH-MM}/{id}.ts|.m3u8
// and /streaming/timeshift.php?username=&password=&stream=&start=&duration=
func serveTimeshift(w http.ResponseWriter, r *http.Request, user, pass, durS, start, idext string) {
	isHLS := strings.HasSuffix(idext, ".m3u8")
	id, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimSuffix(idext, ".m3u8"), ".ts"), 10, 64)
	dur, err2 := strconv.Atoi(durS)
	t0, err3 := parseStart(start)
	if err != nil || err2 != nil || err3 != nil || dur <= 0 {
		http.Error(w, "bad timeshift request", http.StatusBadRequest)
		return
	}
	dur = min(dur, 3*24*60)
	fmtx := "ts"
	if isHLS {
		fmtx = "m3u8"
	}
	res, err := authorize(user, pass, "timeshift", id, clientIP(r), r.UserAgent(), fmtx, viaOf(r))
	if err != nil {
		authFail(w, r, authWho{user, pass, "timeshift", id}, err, fmtx)
		return
	}
	if res.Redirect != "" {
		http.Redirect(w, r, redirectTo(r, res)+r.URL.RequestURI(), http.StatusFound)
		return
	}
	m0 := t0.Unix() / 60
	mEnd := m0 + int64(dur)
	if !anyRecording(id, m0, mEnd) {
		http.Error(w, "no recording for this time", http.StatusNotFound)
		return
	}
	if isHLS {
		serveArchivePlaylist(w, r, res, id, m0, mEnd)
		return
	}
	c := acquire(res, 3*time.Second)
	defer c.release()
	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "close")
	w.WriteHeader(200)
	pumpArchive(w, r, id, m0, mEnd, c.kill)
}

func tzLoc() *time.Location {
	if tz := cfg().Timezone; tz != "" {
		if l, err := time.LoadLocation(tz); err == nil {
			return l
		}
	}
	return time.UTC
}

// start is in the panel timezone (same as the guide sent to apps), or a unix timestamp
func parseStart(s string) (time.Time, error) {
	loc := tzLoc()
	for _, l := range []string{"2006-01-02:15-04", "2006-01-02:15-04-05", "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02:15:04", "2006-01-02-15-04"} {
		if t, err := time.ParseInLocation(l, s, loc); err == nil {
			return t, nil
		}
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 1e9 {
		return time.Unix(n, 0), nil
	}
	return time.Time{}, fmt.Errorf("bad start")
}

func anyRecording(id, m0, mEnd int64) bool {
	last := min(mEnd, time.Now().Unix()/60+1)
	for m := m0; m < last; m++ {
		if _, err := os.Stat(arcPath(id, m)); err == nil {
			return true
		}
	}
	return false
}

func sleepKill(ctx context.Context, kill <-chan struct{}, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-kill:
		return false
	case <-time.After(d):
		return true
	}
}

// pumpArchive sends the minute files in order; a minute still being recorded is followed until it is complete,
// so a programme that is still on air can be watched from its start up to live
func pumpArchive(w http.ResponseWriter, r *http.Request, id, m0, mEnd int64, kill <-chan struct{}) {
	ow := out(w, liveIdle, kill)
	buf := getBuf(188 * 1400)
	defer putBuf(buf)
	ctx := r.Context()
	for m := m0; m < mEnd; m++ {
		done := func() bool { return time.Now().Unix() >= (m+1)*60+8 }
		var f *os.File
		for {
			if fh, err := os.Open(arcPath(id, m)); err == nil {
				f = fh
				break
			}
			if done() {
				break
			}
			if !sleepKill(ctx, kill, 500*time.Millisecond) {
				return
			}
		}
		if f == nil {
			continue
		}
		for {
			n, err := f.Read(buf)
			if n > 0 {
				if _, werr := ow.Write(buf[:n]); werr != nil {
					f.Close()
					return
				}
			}
			if err == io.EOF {
				if done() {
					break
				}
				if !sleepKill(ctx, kill, 500*time.Millisecond) {
					f.Close()
					return
				}
				continue
			}
			if err != nil {
				break
			}
		}
		f.Close()
	}
}

// HLS catch-up: one 60 s segment per recorded minute
type arcSess struct {
	id   int64
	c    *conn
	last time.Time
}

var (
	arcMu    sync.Mutex
	arcByTok = map[string]*arcSess{}
)

func serveArchivePlaylist(w http.ResponseWriter, r *http.Request, res *AuthResult, id, m0, mEnd int64) {
	c := acquire(res, 90*time.Second)
	c.release()
	tok := newToken()
	arcMu.Lock()
	arcByTok[tok] = &arcSess{id: id, c: c, last: time.Now()}
	arcMu.Unlock()
	now := time.Now().Unix()
	var b strings.Builder
	complete := true
	for m := m0; m < mEnd; m++ {
		if now < (m+1)*60+8 {
			complete = false
			break
		}
		if _, err := os.Stat(arcPath(id, m)); err == nil {
			fmt.Fprintf(&b, "#EXTINF:60.000,\n/tsarc/%s/%d.ts\n", tok, m)
		}
	}
	head := "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:70\n#EXT-X-MEDIA-SEQUENCE:0\n"
	if complete {
		head += "#EXT-X-PLAYLIST-TYPE:VOD\n"
		b.WriteString("#EXT-X-ENDLIST\n")
	} else {
		head += "#EXT-X-PLAYLIST-TYPE:EVENT\n"
	}
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Write([]byte(head + b.String()))
}

func serveArcSegment(w http.ResponseWriter, r *http.Request, tok, file string) {
	m, err := strconv.ParseInt(strings.TrimSuffix(file, ".ts"), 10, 64)
	arcMu.Lock()
	s := arcByTok[tok]
	if s != nil {
		s.last = time.Now()
	}
	arcMu.Unlock()
	if s == nil || err != nil {
		http.NotFound(w, r)
		return
	}
	if connKilled(s.c.id) {
		http.Error(w, "connection closed", http.StatusForbidden)
		return
	}
	s.c.touch()
	f, err := os.Open(arcPath(s.id, m))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if fi, err := f.Stat(); err == nil {
		w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	}
	out(w, liveIdle, s.c.kill).ReadFrom(f)
}

func arcSessJanitor() {
	arcMu.Lock()
	defer arcMu.Unlock()
	for t, s := range arcByTok {
		if s.c.killed || time.Since(s.last) > 3*time.Minute {
			delete(arcByTok, t)
		}
	}
}

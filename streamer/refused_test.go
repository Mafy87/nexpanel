package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// waitRefused: the channel's stats show the refusal code (0: none) within d
func waitRefused(t *testing.T, h *Hub, code int64, d time.Duration) map[string]int64 {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		r, _ := h.stats(0)["refused"].(map[string]int64)
		if r["code"] == code {
			return r
		}
	}
	t.Fatalf("refused %v, want code %d", h.stats(0)["refused"], code)
	return nil
}

// an HLS source whose token expired (401 on playlist and segments) is shown refused with since when, cleared once it plays
func TestHLSRefusedShown(t *testing.T) {
	testSettings(t, func(s *Settings) { s.StallTimeout = 15 })
	var refuse atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refuse.Load() {
			http.Error(w, "token expired", http.StatusUnauthorized)
			return
		}
		if strings.HasSuffix(r.URL.Path, ".m3u8") {
			io.WriteString(w, liveTS("v", ""))
			return
		}
		w.Write(liveSeg(strings.TrimPrefix(r.URL.Path, "/"), false))
	}))
	defer srv.Close()
	const id = 994951
	h := getHub(id, Content{ID: id, Sources: []string{srv.URL + "/live.m3u8"}, Enabled: true})
	t.Cleanup(func() { stopHub(id, true) })
	waitOnline(t, h, 15*time.Second)
	waitRefused(t, h, 0, time.Second)
	t0 := time.Now().Unix()
	refuse.Store(true)
	if r := waitRefused(t, h, 401, 10*time.Second); r["since"] < t0 || r["since"] > time.Now().Unix() {
		t.Fatalf("since %d, refused from %d", r["since"], t0)
	}
	refuse.Store(false)
	waitRefused(t, h, 0, 20*time.Second)
}

// an MPEG-TS source answering 403 is shown refused; cleared once it gives the stream
func TestTSRefusedShown(t *testing.T) {
	testSettings(t, func(s *Settings) { s.StallTimeout = 15 })
	var refuse atomic.Bool
	refuse.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refuse.Load() {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "video/mp2t")
		for n := int64(0); n < 20 && r.Context().Err() == nil; n++ {
			w.Write(videoSeg(0x100, 0x101, n*90000, 30))
			w.(http.Flusher).Flush()
			time.Sleep(time.Second)
		}
	}))
	defer srv.Close()
	const id = 994952
	h := getHub(id, Content{ID: id, Sources: []string{srv.URL + "/live.ts"}, Enabled: true})
	t.Cleanup(func() { stopHub(id, true) })
	waitRefused(t, h, 403, 10*time.Second)
	refuse.Store(false)
	waitRefused(t, h, 0, 20*time.Second)
}

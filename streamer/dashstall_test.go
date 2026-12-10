package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// the tunnel to the source freezes for longer than the read-ahead and the pull reconnects meanwhile: like a player
// after a rebuffer, the output goes on where it stopped and the margin to live is kept (the old engine skipped to
// catch its clock up and came out of such stalls at the live edge, where every hiccup reaches the viewers)
func TestDashStallResume(t *testing.T) {
	if testing.Short() {
		t.Skip("real time")
	}
	s := &ssaiSrc{ast: time.Now().Truncate(time.Second).Add(-56 * time.Second), adFrom: 1e9, adTo: 1e9, hits: map[string]int{}, stallFrom: 66, stallTo: 80}
	srv := httptest.NewServer(s)
	defer srv.Close()
	h := testHub()
	testSettings(t, func(st *Settings) { st.DashDelay, st.Prebuffer, st.StallTimeout = 12, 4, 5 })
	c := Content{ID: 1, Sources: []string{srv.URL + "/live.mpd"}, Enabled: true}
	ctx, cancel := context.WithCancel(context.Background())
	var pulls atomic.Int32
	done := make(chan struct{})
	go func() { // the hub loop: a pull that gives up is opened again at once
		defer close(done)
		for ctx.Err() == nil {
			pulls.Add(1)
			if err := h.pullDASH(ctx, c.Sources[0], "", &c, func() {}); err != nil {
				t.Logf("%.1f s: pull ended: %v", s.now(), err)
			}
			sleepCtx(ctx, 500*time.Millisecond)
		}
	}()
	margin := func() float64 { return s.now() - float64(h.dashPos.Load())/90000 }
	var before, minAfter, maxStep float64
	minAfter = 1e9
	last := int64(0)
	for s.now() < 104 {
		time.Sleep(250 * time.Millisecond)
		pos := h.dashPos.Load()
		if pos == 0 {
			continue
		}
		if last > 0 {
			maxStep = max(maxStep, float64(pos-last)/90000)
		}
		last = pos
		switch now := s.now(); {
		case now > 62 && now < 66:
			before = margin()
		case now > 96:
			minAfter = min(minAfter, margin())
		}
	}
	var stats map[string]any
	if ds := h.dash.Load(); ds != nil {
		stats = ds.stats()
	}
	cancel()
	<-done
	t.Logf("margin to live %.1f s before the stall, %.1f s after; largest step of the programme in 250 ms %.1f s; %d connections; stats %v",
		before, minAfter, maxStep, pulls.Load(), stats)
	if before < 6 {
		t.Fatalf("margin %.1f s before the stall, want ~8 (delay - prebuffer)", before)
	}
	if minAfter < before-1.5 {
		t.Errorf("the stall ate the margin to live: %.1f s -> %.1f s", before, minAfter)
	}
	if minAfter > float64(maxBehind(12*time.Second)/time.Second) {
		t.Errorf("margin %.1f s after the stall, past maxBehind", minAfter)
	}
	if maxStep > 4+2.5 { // a fresh prebuffer + one piece, no race through the programme
		t.Errorf("the programme moved %.1f s in 250 ms (skipped to catch up)", maxStep)
	}
	out := readTS(hubBytes(h))
	for i := 1; i < len(out.vDTS); i++ {
		if d := out.vDTS[i] - out.vDTS[i-1]; d <= 0 {
			t.Fatalf("video DTS goes back at %.3f s", float64(out.vDTS[i])/90000)
		}
	}
}

// a channel that came out of an outage at the live edge (margin lost) rebuilds its margin the next time its output
// runs dry: the picture holds (frozen, with silence) instead of the stream cutting, then the programme goes on
func TestDashRegain(t *testing.T) {
	if testing.Short() {
		t.Skip("real time")
	}
	s := &ssaiSrc{ast: time.Now().Truncate(time.Second).Add(-56 * time.Second), adFrom: 1e9, adTo: 1e9, hits: map[string]int{}, stallFrom: 70, stallTo: 76}
	srv := httptest.NewServer(s)
	defer srv.Close()
	h := testHub()
	testSettings(t, func(st *Settings) { st.DashDelay, st.Prebuffer, st.StallTimeout = 12, 4, 8 })
	c := Content{ID: 1, Sources: []string{srv.URL + "/live.mpd"}, Enabled: true}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			h.pullDASH(ctx, c.Sources[0], "", &c, func() {})
			sleepCtx(ctx, 500*time.Millisecond)
		}
	}()
	margin := func() float64 { return s.now() - float64(h.dashPos.Load())/90000 }
	// the margin lost: the output moved to the live edge (what the old engine left after an outage)
	for s.now() < 62 {
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	<-done
	if o := h.dout; o != nil {
		o.pos = int64(s.now()+1) * 90000 // further than a short hole: the output does not wait for it
		h.dashPos.Store(o.pos)
	}
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	done = make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			h.pullDASH(ctx, c.Sources[0], "", &c, func() {})
			sleepCtx(ctx, 500*time.Millisecond)
		}
	}()
	atEdge, after := 1e9, 0.0
	for s.now() < 100 {
		time.Sleep(250 * time.Millisecond)
		if now := s.now(); now > 62.5 && now < 64 && h.dashPos.Load() > 0 {
			atEdge = min(atEdge, margin())
		}
		after = margin()
	}
	stats := h.dash.Load().stats()
	cancel()
	<-done
	t.Logf("margin at the edge %.1f s, after the stall %.1f s, stats %v", atEdge, after, stats)
	if atEdge > 4 {
		t.Fatalf("margin %.1f s, want the channel at the live edge before the stall", atEdge)
	}
	if after < 6 {
		t.Errorf("margin %.1f s after the stall, want ~8 again (delay - prebuffer, as before)", after)
	}
	if stats["rebuffered"].(int64) == 0 {
		t.Errorf("no rebuffer counted: %v", stats)
	}
	out := readTS(hubBytes(h))
	for i := 1; i < len(out.vDTS); i++ {
		if d := out.vDTS[i] - out.vDTS[i-1]; d <= 0 || d > 90000*11/10 {
			t.Fatalf("video step %.3f s at %.3f s (the held picture must go once a second)", float64(d)/90000, float64(out.vDTS[i-1])/90000)
		}
	}
}

// a NexPanel source showing its status clip (the channel is down there) is a failed source, not a playing one
func TestNpStatusSource(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !serveVideoUntil(w, r, "offline", "ts", func() bool { return true }) {
			w.Header().Set(npStatusHeader, "offline")
			w.Write(make([]byte, 188*10))
		}
	}))
	defer srv.Close()
	h := testHub()
	c := Content{ID: 1, Sources: []string{srv.URL + "/live/u/p/1.ts"}, Enabled: true}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := h.pull(ctx, c.Sources[0], &c, func() { t.Error("the status clip counted as the channel playing") })
	if err == nil || !hardErr(err) {
		t.Fatalf("pull: %v, want a hard failure (next source at once)", err)
	}
	if sourceAlive(ctx, c.Sources[0], &c) {
		t.Error("a status clip seen as the primary source being back")
	}
}

// the user's report: a panel pulling our channel kept "connecting" it for minutes while it was down here instead of
// trying its backup sources (it relayed our offline clip as if the channel played). Now the clip is marked, so the
// panel downstream goes to its next source at once
func TestBackupWhenSourceShowsClip(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "expired", 401) }))
	defer down.Close()
	up := getHub(990301, Content{Sources: []string{down.URL + "/a.ts"}, Enabled: true})
	defer stopHub(990301, true)
	upEdge := liveEdge(up)
	defer upEdge.Close()
	good := httptest.NewServer(tsSource(t))
	defer good.Close()
	h := getHub(990302, Content{Sources: []string{upEdge.URL + "/live/u/p/1.ts", good.URL + "/c.ts"}, Enabled: true})
	defer stopHub(990302, true)
	edge := liveEdge(h)
	defer edge.Close()
	resp, d := edgeFirst(t, edge.URL)
	resp.Body.Close()
	h.mu.Lock()
	idx := h.srcIdx
	h.mu.Unlock()
	if resp.Header.Get("X-Live") != "live" || idx != 1 || d > 3*time.Second {
		t.Fatalf("got %q on source %d after %s, want the backup source playing within 3 s", resp.Header.Get("X-Live"), idx+1, d)
	}
	t.Logf("backup source playing after %s", d)
}

// a new tunnel: new requests of the channel get a fresh client, at most once per tunnelRenew; the other channels of
// the proxy keep theirs (each channel has its own connections)
func TestRenewTunnel(t *testing.T) {
	p := "http://127.0.0.1:9/"
	c1, other, shared := chanClient(p, 7), chanClient(p, 8), client(p)
	if c1 == other || c1 == shared || chanClient(p, 7) != c1 {
		t.Fatal("a channel's client must be its own, and kept")
	}
	if !renewTunnel(p, 7) {
		t.Fatal("first renewal refused")
	}
	c2 := chanClient(p, 7)
	if c1 == c2 || chanClient(p, 8) != other || client(p) != shared {
		t.Fatal("the renewal must give channel 7 a new client and only it")
	}
	if renewTunnel(p, 7) || chanClient(p, 7) != c2 {
		t.Fatal("renewed twice within tunnelRenew")
	}
	dropClients(7)
	if chanClient(p, 7) == c2 || chanClient(p, 8) != other {
		t.Fatal("a stopped channel's clients must go, only its own")
	}
}

// a source that plays a few seconds then stalls, again and again: after the reconnect attempts the backup source
// plays (before, each short play counted as the channel being fine and the same source was asked forever)
func TestBackupWhenSourceKeepsStalling(t *testing.T) {
	if testing.Short() {
		t.Skip("real time")
	}
	testSettings(t, func(st *Settings) { st.StallTimeout, st.ReconnTries, st.ReconnDelay = 4, 2, 1 })
	gen := &tsGen{}
	var conns atomic.Int32
	quit := make(chan struct{})
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conns.Add(1)
		w.Header().Set("Content-Type", "video/mp2t")
		for t0 := time.Now(); time.Since(t0) < 6*time.Second && r.Context().Err() == nil; {
			w.Write(gen.second(250000))
			w.(http.Flusher).Flush()
			time.Sleep(time.Second)
		}
		select { // then nothing: the tunnel froze
		case <-r.Context().Done():
		case <-quit:
		}
	}))
	defer flaky.Close()
	defer close(quit)
	good := httptest.NewServer(tsSource(t))
	defer good.Close()
	h := getHub(990303, Content{Sources: []string{flaky.URL + "/a.ts", good.URL + "/b.ts"}, Enabled: true})
	defer stopHub(990303, true)
	edge := liveEdge(h)
	defer edge.Close()
	vctx, vcancel := context.WithCancel(context.Background())
	defer vcancel() // the viewer leaves before the servers close
	go func() {
		req, _ := http.NewRequestWithContext(vctx, "GET", edge.URL, nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	t0 := time.Now()
	for time.Since(t0) < 45*time.Second {
		time.Sleep(500 * time.Millisecond)
		h.mu.Lock()
		idx := h.srcIdx
		h.mu.Unlock()
		if idx == 1 && h.status() == "online" {
			t.Logf("backup source playing after %s (%d connections to the stalling one)", time.Since(t0).Round(time.Second), conns.Load())
			return
		}
	}
	t.Fatalf("still on the stalling source after 45 s (%d connections to it)", conns.Load())
}

// like dash.js: a manifest refresh that failed is asked again a second later (3 times), not at the next update time
func TestDashManifestRetrySoon(t *testing.T) {
	if testing.Short() {
		t.Skip("real time")
	}
	s := &ssaiSrc{ast: time.Now().Truncate(time.Second).Add(-56 * time.Second), adFrom: 1e9, adTo: 1e9, hits: map[string]int{}}
	var mu sync.Mutex
	var at []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/live.mpd" {
			mu.Lock()
			at = append(at, time.Now())
			n := len(at)
			mu.Unlock()
			if n == 2 || n == 3 {
				http.Error(w, "busy", 503)
				return
			}
		}
		s.ServeHTTP(w, r)
	}))
	defer srv.Close()
	h := testHub()
	testSettings(t, func(st *Settings) { st.DashDelay, st.Prebuffer = 24, 4 }) // a refresh every 4 s
	c := Content{ID: 1, Sources: []string{srv.URL + "/live.mpd"}, Enabled: true}
	ctx, cancel := context.WithTimeout(context.Background(), 14*time.Second)
	defer cancel()
	h.pullDASH(ctx, c.Sources[0], "", &c, func() {})
	mu.Lock()
	defer mu.Unlock()
	if len(at) < 5 {
		t.Fatalf("%d manifest requests", len(at))
	}
	t.Logf("refresh failed at +%.1f s, asked again at +%.1f s and +%.1f s", at[1].Sub(at[0]).Seconds(), at[2].Sub(at[0]).Seconds(), at[3].Sub(at[0]).Seconds())
	if d := at[3].Sub(at[1]); d > 3*time.Second {
		t.Errorf("after a failed refresh the manifest came back %.1f s later, want ~2 s (two retries a second apart)", d.Seconds())
	}
}

// a tunnel that resets every request for longer than the read-ahead (network trouble, not a refusal): the late
// pieces are waited for (asked again on fresh downloads) instead of being skipped once their downloads failed twice
func TestDashResetsWaited(t *testing.T) {
	if testing.Short() {
		t.Skip("real time")
	}
	s := &ssaiSrc{ast: time.Now().Truncate(time.Second).Add(-56 * time.Second), adFrom: 1e9, adTo: 1e9, hits: map[string]int{}, resetFrom: 66, resetTo: 80}
	srv := httptest.NewServer(s)
	defer srv.Close()
	h := testHub()
	testSettings(t, func(st *Settings) { st.DashDelay, st.Prebuffer, st.StallTimeout = 12, 4, 20 })
	c := Content{ID: 1, Sources: []string{srv.URL + "/live.mpd"}, Enabled: true}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			if err := h.pullDASH(ctx, c.Sources[0], "", &c, func() {}); err != nil {
				t.Logf("%.1f s: pull ended: %v", s.now(), err)
			}
			sleepCtx(ctx, 500*time.Millisecond)
		}
	}()
	margin := func() float64 { return s.now() - float64(h.dashPos.Load())/90000 }
	var before float64
	for s.now() < 96 {
		time.Sleep(250 * time.Millisecond)
		if now := s.now(); now > 62 && now < 66 {
			before = margin()
		}
	}
	after := margin()
	stats := h.dash.Load().stats()
	cancel()
	<-done
	t.Logf("margin %.1f s before, %.1f s after; stats %v", before, after, stats)
	if stats["skipped"].(int64) != 0 {
		t.Errorf("%d pieces skipped: a connection trouble must be waited out", stats["skipped"])
	}
	if after < before-1.5 {
		t.Errorf("margin %.1f s -> %.1f s", before, after)
	}
}

// a DASH channel reconnecting (its connection dropped, then a wait before the next attempt longer than its prebuffer)
// keeps its viewers on the last picture: the data goes on, it stays online, the programme goes on where it stopped
func TestDashReconnectBridged(t *testing.T) {
	if testing.Short() {
		t.Skip("real time")
	}
	s := &ssaiSrc{ast: time.Now().Truncate(time.Second).Add(-56 * time.Second), adFrom: 1e9, adTo: 1e9, hits: map[string]int{}}
	srv := httptest.NewServer(s)
	defer srv.Close()
	h := testHub()
	testSettings(t, func(st *Settings) { st.DashDelay, st.Prebuffer, st.StallTimeout = 12, 4, 30 })
	c := Content{ID: 1, Sources: []string{srv.URL + "/live.mpd"}, Enabled: true}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var drop atomic.Pointer[context.CancelFunc]
	done := make(chan struct{})
	go func() { // the hub loop, with its wait before the next attempt
		defer close(done)
		for n := 0; ctx.Err() == nil; n++ {
			pctx, pcancel := context.WithCancel(ctx)
			drop.Store(&pcancel)
			h.pullDASH(pctx, c.Sources[0], "", &c, func() {})
			pcancel()
			if n == 0 {
				h.nap(ctx, 14*time.Second)
			}
		}
	}()
	for s.now() < 70 {
		time.Sleep(250 * time.Millisecond)
	}
	pos0 := h.dashPos.Load()
	if pos0 == 0 {
		t.Fatal("never played")
	}
	(*drop.Load())() // the connection drops
	var worst int64
	offline := 0
	for s.now() < 90 {
		time.Sleep(250 * time.Millisecond)
		worst = max(worst, time.Now().Unix()-h.lastData.Load())
		if h.status() != "online" {
			offline++
		}
	}
	pos1 := h.dashPos.Load()
	ds := h.dash.Load()
	cancel()
	<-done
	t.Logf("source position %.1f s at the drop, %.1f s 20 s later; data gap at most %d s", float64(pos0)/90000, float64(pos1)/90000, worst)
	if offline > 0 || worst > 2 {
		t.Fatalf("while reconnecting: %d samples not online, no data up to %d s", offline, worst)
	}
	if pos1 <= pos0 {
		t.Fatal("the programme did not go on after the reconnect")
	}
	if ds != nil && ds.st.skipped.Load() > 0 {
		t.Fatalf("%d pieces skipped", ds.st.skipped.Load())
	}
}

// the source refusing its segments (an expired address: 401 / 403) shows in the channel's stats with since when, for
// the scripts that renew the address (xaapi source_error); the next segment it gives clears it
func TestDashRefusedShown(t *testing.T) {
	if testing.Short() {
		t.Skip("real time")
	}
	s := &ssaiSrc{ast: time.Now().Truncate(time.Second).Add(-56 * time.Second), adFrom: 1e9, adTo: 1e9, hits: map[string]int{}}
	var refuse atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refuse.Load() && r.URL.Path != "/live.mpd" {
			http.Error(w, "expired", 401)
			return
		}
		s.ServeHTTP(w, r)
	}))
	defer srv.Close()
	h := testHub()
	testSettings(t, func(st *Settings) { st.DashDelay, st.Prebuffer, st.StallTimeout = 12, 4, 60 })
	c := Content{ID: 1, Sources: []string{srv.URL + "/live.mpd"}, Enabled: true}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	go h.pullDASH(ctx, c.Sources[0], "", &c, func() {})
	refused := func() map[string]int64 { m, _ := h.stats(0)["refused"].(map[string]int64); return m }
	wait := func(what string, ok func() bool) {
		for end := time.Now().Add(15 * time.Second); !ok(); time.Sleep(200 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: stats %v", what, h.stats(0)["refused"])
			}
		}
	}
	time.Sleep(6 * time.Second)
	if refused() != nil {
		t.Fatalf("refused while the source gives: %v", refused())
	}
	t0 := time.Now().Unix()
	refuse.Store(true)
	wait("refusal not shown", func() bool { r := refused(); return r != nil && r["code"] == 401 && r["since"] >= t0 })
	refuse.Store(false)
	wait("still shown once the source gives again", func() bool { return refused() == nil })
}

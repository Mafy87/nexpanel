package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Status videos: each status (offline channel, banned, expired, expiring soon, too many connections) shows the admin's
// card or the video. A new installation starts with the cards (their default words), an update keeps the videos until
// the admin chooses the cards. Like the video, one card for everybody: made ahead once per text where viewers are
// (renewTick; the main of a cluster makes none, its refused viewers are sent to a load balancer), a 10 s still clip
// with silent sound played like the video (TS loop, HLS, movies once).

type cardDef struct {
	On    bool   `json:"on"`
	Title string `json:"title"`
	Body  string `json:"body"`
	Style string `json:"style"`
}

const connCardSecs = 10

var (
	statusCardMu sync.Mutex
	statusCards  = map[string]keyedClip{}
)

type keyedClip struct {
	key string
	c   *clip
}

// cardTextOf: the admin's card for a status, false when that status shows the video
func cardTextOf(kind string) (cardText, bool) {
	s := cfg()
	d := s.Cards[kind]
	if !d.On {
		return cardText{}, false
	}
	return cardText{Title: d.Title, Body: d.Body, Style: d.Style, Brand: s.Brand}, true
}

func textKey(t cardText) string {
	b, _ := json.Marshal(t)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// statusCard: the card of a status in the admin's current words, made once (now if it was not made ahead); nil: the video
func statusCard(kind string) (*clip, string) {
	t, on := cardTextOf(kind)
	if !on {
		return nil, ""
	}
	key := textKey(t)
	statusCardMu.Lock()
	defer statusCardMu.Unlock()
	if k := statusCards[kind]; k.c != nil && k.key == key {
		return k.c, key
	}
	c, err := cardClip(t)
	if err != nil {
		return nil, ""
	}
	statusCards[kind] = keyedClip{key, c}
	return c, key
}

// statusCardsTick (each minute, and when the settings change): made ahead on a server with viewers, dropped elsewhere
func statusCardsTick() {
	tpl := connCardTpl()
	if connCount() == 0 || tpl == nil {
		connTplMu.Lock()
		connTplKey, connTpl = "", nil
		connTplMu.Unlock()
	}
	for _, k := range videoKinds {
		if _, on := cardTextOf(k); on && connCount() > 0 && statusVideo(k) != nil {
			statusCard(k)
			continue
		}
		statusCardMu.Lock()
		delete(statusCards, k)
		statusCardMu.Unlock()
	}
	if connCount() == 0 || tpl == nil {
		return
	}
	// the card on a replaced viewer's own picture: encoded ahead for the sizes in use (on screen at once when needed)
	for _, z := range cardSizesInUse() {
		tpl.mu.Lock()
		p := tpl.encoded(z[0], z[1], z[2], z[3])
		tpl.mu.Unlock()
		<-p.ready
	}
}

// cardClip: the card as a 1280x720 H.264 still (a keyframe every 0.2 s) with silent AAC, connCardSecs long
func cardClip(t cardText) (*clip, error) {
	aus, err := encodeCard(renderCard(t), cardW, cardH, 1, 1, 31)
	if err != nil {
		return nil, err
	}
	m := newTSMux([]*mp4Track{{kind: "vide", codec: "avc", raw: true}, {kind: "soun", codec: "aac", raw: true, asc: []byte{0x11, 0x90}}})
	v, a := m.streams[0], m.streams[1]
	const t0 = 90000 // the PCR runs pcrDelay behind: never below 0
	var ss []muxSample
	for i := 0; i < connCardSecs*90000/cardFrameStep; i++ {
		ts := t0 + int64(i)*cardFrameStep
		ss = append(ss, muxSample{st: v, pts: ts, dts: ts, data: aus[i%len(aus)], key: true})
	}
	sil, _ := silence(a, t0, t0+connCardSecs*90000)
	m.write(append(ss, sil...))
	data := m.take()
	return &clip{data: data, dur: tsDuration(data)}, nil
}

const connCardHold = 10 * time.Second // the card on a replaced viewer's picture before its connection closes

var (
	connTplMu  sync.Mutex
	connTplKey string
	connTpl    *cardJob // the admin's card, its pictures encoded once per channel size
)

// connCardTpl: the admin's card for viewers replaced on their full line, its pictures encoded once per channel size
// (nil when off)
func connCardTpl() *cardJob {
	t, on := cardTextOf("connections")
	if !on {
		return nil
	}
	key := textKey(t)
	connTplMu.Lock()
	defer connTplMu.Unlock()
	if connTpl == nil || connTplKey != key {
		connTplKey = key
		connTpl = &cardJob{img: renderCard(t), added: time.Now(), pics: map[string]*cardPic{}, stat: map[string]int{}}
	}
	return connTpl
}

// connCardJob: the card for one replaced viewer (Settings > Too many connections card), nil when off
func connCardJob() *cardJob {
	tpl := connCardTpl()
	if tpl == nil {
		return nil
	}
	now := time.Now()
	return &cardJob{id: renewSeq.Add(-1), secs: int((connCardHold + 5*time.Second) / time.Second), added: now, start: now, cache: tpl, stat: map[string]int{}}
}

// replaceConns: viewers closed for another device of their full line: their picture turns into the card, then the
// connection closes, so a player that does not come back stays on the card. Without the card (or a restreamer, a
// viewer served by the other engine since an update) closed at once.
func replaceConns(ids []string) {
	if len(ids) == 0 {
		return
	}
	jobs := make([]*cardJob, len(ids)) // drawn outside the lock (the first one draws the card)
	for i := range ids {
		jobs[i] = connCardJob()
	}
	var now []string
	connMu.Lock()
	for i, id := range ids {
		c, j := conns[id], jobs[i]
		switch {
		case c != nil && c.leaving:
		case j != nil && c != nil && !c.killed && !c.moved && !c.rs:
			c.leaving = true
			c.card.Store(j)
			go leaveAfterCard(c, j)
		default:
			now = append(now, id)
		}
	}
	connMu.Unlock()
	authForget(ids)
	closeConns(now)
}

// leaveAfterCard: closed connCardHold after its card came on screen, sooner when it cannot show (not H.264, ...)
func leaveAfterCard(c *conn, j *cardJob) {
	start, shown := time.Now(), time.Time{}
	for {
		time.Sleep(250 * time.Millisecond)
		if shown.IsZero() && j.counted("shown") > 0 {
			shown = time.Now()
		}
		el := time.Since(start)
		if (!shown.IsZero() && time.Since(shown) >= connCardHold) || (shown.IsZero() && el > connCardHold) || el > connCardHold+8*time.Second {
			break
		}
	}
	if shown.IsZero() {
		j.mu.Lock()
		log.Printf("too many connections: the card could not show on %.8s (%v), closed", c.id, j.stat)
		j.mu.Unlock()
	}
	connMu.Lock()
	c.leaving = false
	connMu.Unlock()
	closeConns([]string{c.id})
}

// GET /nexstatus/<payload>.<mac>.<ts|m3u8|vod>: a viewer the main refused for too many connections, sent here by it (the
// main never plays status videos or cards when it has load balancers); signed by the main with this server's key
func serveNexStatus(w http.ResponseWriter, r *http.Request, name string) {
	parts := strings.Split(name, ".")
	if len(parts) != 3 {
		http.NotFound(w, r)
		return
	}
	mac := hmac.New(sha256.New, []byte(curKey()))
	mac.Write([]byte(parts[0]))
	want, err := hex.DecodeString(parts[1])
	raw, err2 := base64.RawURLEncoding.DecodeString(parts[0])
	var p struct {
		K string `json:"k"`
		E int64  `json:"e"`
	}
	if err != nil || err2 != nil || curKey() == "" || !hmac.Equal(mac.Sum(nil), want) || json.Unmarshal(raw, &p) != nil ||
		p.K != "connections" || p.E < time.Now().Unix() {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	fmtx := parts[2]
	if fmtx != "ts" && fmtx != "m3u8" && fmtx != "vod" {
		http.NotFound(w, r)
		return
	}
	if !serveVideo(w, r, p.K, fmtx) {
		http.Error(w, "line already in use from another IP", http.StatusForbidden)
	}
}

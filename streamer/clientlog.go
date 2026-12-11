package main

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Logs > Client logs (panel, like XC VM): each refused stream request of a line (wrong login, disabled or expired line, a
// lock, too many connections...) with what was tried; the same one repeated is counted together, sent every 3 s
type clientEvent struct {
	User    string `json:"user"`
	Pass    string `json:"pass"`
	Kind    string `json:"kind"`
	ID      int64  `json:"id"`
	URL     string `json:"url"`
	IP      string `json:"ip"`
	Country string `json:"country"`
	UA      string `json:"ua"`
	Msg     string `json:"msg"`
	Hits    int    `json:"hits"`
}

// authWho: the line and content a request asked for
type authWho struct {
	user, pass, kind string
	id               int64
}

var (
	clMu  sync.Mutex
	clAgg = map[string]*clientEvent{}
)

// clientRefused: the line was refused (4xx, by the panel or this server's copy); a failure on the servers' side (5xx) or
// the once-a-day expiring video is not a refusal
func clientRefused(r *http.Request, who authWho, err error) {
	var he *httpErr
	if !errors.As(err, &he) || he.code >= 500 || he.msg == "line expiring soon" || cfg().ClientLogsDays <= 0 {
		return
	}
	ip, u := clientIP(r), requestURL(r)
	cc, _ := geo(ip)
	k := strings.Join([]string{ip, who.user, who.pass, he.msg, u}, "\x00")
	clMu.Lock()
	defer clMu.Unlock()
	if e := clAgg[k]; e != nil {
		e.Hits++
		return
	}
	if len(clAgg) >= 5000 {
		return
	}
	clAgg[k] = &clientEvent{User: secClip(who.user, 200), Pass: secClip(who.pass, 200), Kind: who.kind, ID: who.id, URL: secClip(u, 1000),
		IP: ip, Country: cc, UA: secClip(r.UserAgent(), 300), Msg: he.msg, Hits: 1}
}

func requestURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host + r.URL.RequestURI()
}

func clientTake() []*clientEvent {
	clMu.Lock()
	defer clMu.Unlock()
	batch := make([]*clientEvent, 0, len(clAgg))
	for _, e := range clAgg {
		batch = append(batch, e)
	}
	clAgg = map[string]*clientEvent{}
	return batch
}

func clientFlusher() {
	for range time.Tick(3 * time.Second) {
		if batch := clientTake(); len(batch) > 0 {
			panelPost("/internal/client_logs", map[string]any{"events": batch}, nil)
		}
	}
}

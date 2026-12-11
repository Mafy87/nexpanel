package main

import (
	"net/http/httptest"
	"testing"
)

// a refused stream request is kept for Logs > Client logs with what was tried; repeats are counted together; failures of
// the servers (5xx), the expiring video and a panel that keeps no client logs send nothing
func TestClientRefusedReported(t *testing.T) {
	testSettings(t, func(s *Settings) { s.ClientLogsDays = 30 })
	clientTake()
	r := httptest.NewRequest("GET", "http://tv.example:8080/live/bob/pw1/123.ts?x=1", nil)
	r.RemoteAddr = "203.0.113.9:5000"
	r.Header.Set("User-Agent", "TiviMate/5")
	who := authWho{"bob", "pw1", "live", 123}
	clientRefused(r, who, deny(403, "line expired"))
	clientRefused(r, who, deny(403, "line expired"))
	clientRefused(r, who, deny(401, "invalid credentials"))
	clientRefused(r, who, deny(503, "panel unavailable"))
	clientRefused(r, who, deny(403, "line expiring soon"))
	b := clientTake()
	if len(b) != 2 {
		t.Fatalf("%d events, want 2: %+v", len(b), b)
	}
	var exp *clientEvent
	for _, e := range b {
		if e.Msg == "line expired" {
			exp = e
		}
	}
	if exp == nil || exp.Hits != 2 || exp.User != "bob" || exp.Pass != "pw1" || exp.Kind != "live" || exp.ID != 123 ||
		exp.URL != "http://tv.example:8080/live/bob/pw1/123.ts?x=1" || exp.IP != "203.0.113.9" || exp.UA != "TiviMate/5" {
		t.Fatalf("event %+v", exp)
	}
	testSettings(t, func(s *Settings) { s.ClientLogsDays = 0 })
	clientRefused(r, who, deny(403, "line expired"))
	if b := clientTake(); len(b) != 0 {
		t.Fatalf("client logs off: %d events sent", len(b))
	}
}

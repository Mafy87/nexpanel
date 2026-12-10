package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// the card clip: MPEG-TS with H.264 + AAC tables, keyframes and about connCardSecs long
func TestConnCardClip(t *testing.T) {
	c, err := cardClip(cardText{Title: "This account is already in use", Body: "demo: 1 screen", Style: "alert", Brand: "QA"})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.data) == 0 || len(c.data)%188 != 0 || c.data[0] != 0x47 {
		t.Fatalf("not MPEG-TS: %d bytes", len(c.data))
	}
	if d := c.dur.Seconds(); d < connCardSecs-1 || d > connCardSecs+1 {
		t.Fatalf("clip lasts %.1f s", d)
	}
	pmt, _ := tsLayout(c.data)
	if typ, vpid := pmtVideo(pmt); pmt == nil || typ != 0x1B || vpid != 0x100 {
		t.Fatalf("no H.264 track in the tables: %x %v", typ, vpid)
	}
	audio := false
	for i := 0; i+188 <= len(c.data); i += 188 {
		if pid := int(c.data[i+1]&0x1f)<<8 | int(c.data[i+2]); pid == 0x101 {
			audio = true
			break
		}
	}
	if !audio {
		t.Fatal("no sound track: some boxes wait for it")
	}
}

func nexStatusTok(key string, p map[string]any) string {
	b, _ := json.Marshal(p)
	pl := base64.RawURLEncoding.EncodeToString(b)
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(pl))
	return pl + "." + hex.EncodeToString(m.Sum(nil))
}

// a load balancer plays the card / video of a viewer its main refused only with the main's signature for it
func TestNexStatusSigned(t *testing.T) {
	old := curKey()
	setKey("qa-lb-key")
	defer setKey(old)
	setMu.Lock()
	keep := set
	set.Cards = map[string]cardDef{"connections": {On: true, Title: "In use", Body: "Already playing on another device", Style: "night"}}
	setMu.Unlock()
	defer func() { setMu.Lock(); set = keep; setMu.Unlock() }()
	ok := nexStatusTok("qa-lb-key", map[string]any{"k": "connections", "e": time.Now().Unix() + 60})
	for name, want := range map[string]int{
		ok + ".m3u8": 200,
		nexStatusTok("other", map[string]any{"k": "connections", "e": time.Now().Unix() + 60}) + ".m3u8":    403,
		nexStatusTok("qa-lb-key", map[string]any{"k": "connections", "e": time.Now().Unix() - 1}) + ".m3u8": 403,
		ok + ".mp4":    404,
		"garbage.m3u8": 404,
	} {
		w := httptest.NewRecorder()
		serveNexStatus(w, httptest.NewRequest("GET", "/nexstatus/"+name, nil), name)
		if w.Code != want {
			t.Fatalf("%s: %d, want %d", name[:12], w.Code, want)
		}
		if want == 200 {
			body := w.Body.String()
			i := strings.Index(body, "/nexvideo/connections.ts?c=")
			if i < 0 {
				t.Fatalf("playlist without the card: %s", body)
			}
			key := strings.Fields(body[i+len("/nexvideo/connections.ts?c="):])[0]
			fw := httptest.NewRecorder()
			serveVideoFile(fw, httptest.NewRequest("GET", "/nexvideo/connections.ts?c="+key, nil), "connections.ts")
			if fw.Code != 200 || fw.Body.Len() == 0 || fmt.Sprint(fw.Body.Bytes()[0]) != "71" {
				t.Fatalf("card segment: %d %d bytes", fw.Code, fw.Body.Len())
			}
		}
	}
	// one card for everybody, made once per text; a server without viewers (the main of a cluster) keeps none
	a, ka := statusCard("connections")
	b, kb := statusCard("connections")
	if a == nil || a != b || ka != kb {
		t.Fatal("the card is made again for the next viewer")
	}
	statusCardsTick()
	statusCardMu.Lock()
	kept := statusCards["connections"].c != nil
	statusCardMu.Unlock()
	if kept != (connCount() > 0) {
		t.Fatalf("card kept %v with %d viewers", kept, connCount())
	}
}

// every status can show the admin's card instead of the video: the playlist points at the card, its segment is the card,
// a status left on the video keeps the video
func TestStatusCards(t *testing.T) {
	setMu.Lock()
	keep := set
	set.Videos = map[string]bool{}
	set.Cards = map[string]cardDef{"offline": {On: true, Title: "This channel is unavailable", Body: "Back soon", Style: "night"},
		"expired": {On: true, Title: "Your subscription has expired", Body: "Renew it", Style: "alert"}}
	setMu.Unlock()
	defer func() { setMu.Lock(); set = keep; setMu.Unlock() }()
	for _, k := range videoKinds {
		w := httptest.NewRecorder()
		if !serveVideo(w, httptest.NewRequest("GET", "/live/a/b/1.m3u8", nil), k, "m3u8") {
			t.Fatalf("%s: nothing played", k)
		}
		card := strings.Contains(w.Body.String(), "/nexvideo/"+k+".ts?c=")
		if want := k == "offline" || k == "expired"; card != want {
			t.Fatalf("%s: card %v, want %v", k, card, want)
		}
		seg := strings.Fields(w.Body.String()[strings.Index(w.Body.String(), "/nexvideo/"):])[0]
		fw := httptest.NewRecorder()
		serveVideoFile(fw, httptest.NewRequest("GET", seg, nil), k+".ts")
		c, _ := statusCard(k)
		if fw.Code != 200 || (card && fw.Body.Len() != len(c.data)) || (!card && fw.Body.Len() != len(statusVideo(k).data)) {
			t.Fatalf("%s segment: %d, %d bytes", k, fw.Code, fw.Body.Len())
		}
	}
	// a status the admin turned off: nothing, card or not
	setMu.Lock()
	set.Videos = map[string]bool{"offline": false}
	setMu.Unlock()
	if serveVideo(httptest.NewRecorder(), httptest.NewRequest("GET", "/live/a/b/1.ts", nil), "offline", "ts") {
		t.Fatal("offline turned off but played")
	}
}

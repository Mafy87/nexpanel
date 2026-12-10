package main

import (
	"testing"
	"time"
)

func screenConn(id, ip string, line int64, ago time.Duration) { screenConnUA(id, ip, "", line, ago) }

func screenConnUA(id, ip, ua string, line int64, ago time.Duration) {
	connMu.Lock()
	conns[id] = &conn{id: id, line: line, kill: make(chan struct{}), started: time.Now().Add(-ago)}
	localOpen[id] = map[string]any{"ip": ip, "ua": ua}
	connMu.Unlock()
}

func screenClean(ids ...string) {
	connMu.Lock()
	for _, id := range ids {
		delete(conns, id)
		delete(localOpen, id)
	}
	connMu.Unlock()
}

// a viewer replaced by a newer connection of its line asks the panel again when it comes back (its cached answer is
// forgotten), else both places keep playing on a one-screen line
func TestReplacedViewerAsksAgain(t *testing.T) {
	authMu.Lock()
	authCache["u|p|live|5|198.51.100.1|ts|0"] = authEntry{&AuthResult{ConnID: "scr-old"}, time.Now().Add(20 * time.Second)}
	authCache["u|p|live|5|198.51.100.2|ts|0"] = authEntry{&AuthResult{ConnID: "scr-new"}, time.Now().Add(20 * time.Second)}
	authMu.Unlock()
	closeConnsLocal([]string{"scr-old"})
	authMu.Lock()
	_, old := authCache["u|p|live|5|198.51.100.1|ts|0"]
	_, cur := authCache["u|p|live|5|198.51.100.2|ts|0"]
	delete(authCache, "u|p|live|5|198.51.100.2|ts|0")
	authMu.Unlock()
	if old || !cur {
		t.Fatalf("closed viewer's answer kept %v, other viewer's dropped %v", old, !cur)
	}
}

// One IP per line, like XC VM: the IP of the line's oldest connection is the accepted one
func TestOneIPKeepsOldest(t *testing.T) {
	l := &rLine{ID: 91, Max: 3}
	screenConn("scr-a", "198.51.100.10", 91, 10*time.Minute)
	screenConn("scr-b", "203.0.113.20", 91, time.Minute)
	defer screenClean("scr-a", "scr-b", "scr-c", "scr-d")
	if e := admitLocal(l, "scr-c", "198.51.100.10", "qa", "live", 6, "ts", "QA", true); e != nil {
		t.Fatalf("the oldest connection's IP is refused: %v", e)
	}
	if e := admitLocal(l, "scr-d", "203.0.113.20", "qa", "live", 7, "ts", "QA", true); e == nil || e.msg != "line already in use from another IP" {
		t.Fatalf("another IP than the oldest connection's is let in: %v", e)
	}
}

// one viewer = line + address + app + content (+ the slot of a second TS stream), the same id as the panel's (np_lines:conn_id)
func TestConnIDByDevice(t *testing.T) {
	if got := connID(91, "198.51.100.1", "live", 5, "VLC/3", 0); got != "bcd0cb9d2ac87678b91de0915a3141a54dd2fbc5" {
		t.Fatalf("id differs from the panel's: %s", got)
	}
	if got := connID(91, "198.51.100.1", "live", 5, "VLC/3", 1); got != "ac2cc74f8bdb3f5dbd6aab371a56bef37e8cae27" {
		t.Fatalf("slot id differs from the panel's: %s", got)
	}
	if connID(91, "198.51.100.1", "live", 5, "VLC/3", 0) == connID(91, "198.51.100.1", "live", 5, "Smarters", 0) {
		t.Fatal("two apps at one address share a connection")
	}
}

// a second TS stream of the same device and channel gets the next free slot, freed slots are taken again
func TestTSSlots(t *testing.T) {
	k := "qa-slot"
	a, b := tsSlotTake(k), tsSlotTake(k)
	if a != 0 || b != 1 {
		t.Fatalf("slots %d %d", a, b)
	}
	tsSlotFree(k, a)
	if c := tsSlotTake(k); c != 0 {
		t.Fatalf("freed slot not reused: %d", c)
	}
	tsSlotFree(k, 0)
	tsSlotFree(k, 1)
	if _, ok := tsSlots[k]; ok {
		t.Fatal("slots kept after the last stream")
	}
}

// one-screen line, two devices at one address: the newest plays, the other is closed (no card set: at once); the same
// device changing channel closes its old channel
func TestNewestDeviceWins(t *testing.T) {
	l := &rLine{ID: 92, Max: 1}
	screenConnUA("rep-a", "198.51.100.30", "TV", 92, time.Minute)
	defer screenClean("rep-a", "rep-b", "rep-c")
	if e := admitLocal(l, "rep-b", "198.51.100.30", "Phone", "live", 6, "ts", "QA", false); e != nil {
		t.Fatalf("the new device is refused: %v", e)
	}
	if !connKilled("rep-a") {
		t.Fatal("the old device keeps playing on a one-screen line")
	}
	screenConnUA("rep-b", "198.51.100.30", "Phone", 92, 0) // playing
	if e := admitLocal(l, "rep-c", "198.51.100.30", "Phone", "live", 7, "ts", "QA", false); e != nil {
		t.Fatalf("channel change refused: %v", e)
	}
	if !connKilled("rep-b") {
		t.Fatal("channel change: the old channel kept")
	}
}

// a viewer replaced by another device: its picture turns into the card first (not counted any more, a plain kill
// waits for it), then it is closed; one whose card cannot show (no picture here) goes after connCardHold
func TestReplacedViewerGetsCardFirst(t *testing.T) {
	setMu.Lock()
	old := set.Cards
	set.Cards = map[string]cardDef{"connections": {On: true, Title: "In use", Body: "Already playing on another device", Style: "night"}}
	setMu.Unlock()
	defer func() {
		setMu.Lock()
		set.Cards = old
		setMu.Unlock()
	}()
	screenConnUA("card-a", "198.51.100.40", "TV", 93, time.Minute)
	defer screenClean("card-a", "card-b")
	if e := admitLocal(&rLine{ID: 93, Max: 1}, "card-b", "198.51.100.40", "Phone", "live", 6, "ts", "QA", false); e != nil {
		t.Fatalf("the new device is refused: %v", e)
	}
	connMu.Lock()
	c := conns["card-a"]
	leaving, j := c.leaving, c.card.Load()
	connMu.Unlock()
	if !leaving || j == nil || connKilled("card-a") {
		t.Fatalf("no card first: leaving %v card %v", leaving, j != nil)
	}
	closeConns([]string{"card-a"}) // the heartbeat's kill: waits for the card
	if connKilled("card-a") {
		t.Fatal("closed before its card")
	}
	if c2 := connCardJob(); c2 == nil || c2.cache != j.cache || c2.id == j.id {
		t.Fatal("the card's pictures are not shared, or two viewers share one card")
	}
	time.Sleep(11 * time.Second)
	if !connKilled("card-a") {
		t.Fatal("never closed")
	}
}

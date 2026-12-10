package main

import (
	"os"
	"testing"

	"github.com/oschwald/maxminddb-golang/v2"
)

// Lines > Edit > Forced country and "Override country with first connection" (XC VM) on a load balancer's local copy
func TestLocalForcedCountry(t *testing.T) {
	db := os.Getenv("NP_TEST_GEO")
	if db == "" {
		db = "/tmp/nptest/main/geo/country.mmdb"
	}
	r, err := maxminddb.Open(db)
	if err != nil {
		t.Skip("no country database:", err)
	}
	oldGeo := geoCC.Swap(r)
	gb, fr, unknown := "81.2.69.160", "90.1.2.3", "10.20.30.40"
	if viewerCC(gb) != "GB" || viewerCC(fr) != "FR" {
		t.Skipf("test addresses resolve to %q / %q", viewerCC(gb), viewerCC(fr))
	}
	rp := newReplica()
	rp.Streams[7] = &Content{ID: 7, Name: "QA", Enabled: true}
	rp.Bouquets[1] = &rBouquet{ID: 1, Live: []int64{7}}
	line := &rLine{ID: 1, U: "cc1", P: "pw", En: true, Max: 1, Bq: []int64{1}}
	rp.Lines[1] = line
	rp.index(line)
	repMu.Lock()
	oldRep := rep
	rep = rp
	repMu.Unlock()
	setMu.Lock()
	oldSet := set
	set = Settings{}
	setMu.Unlock()
	oldWs := wsUp.Load()
	defer func() {
		geoCC.Store(oldGeo)
		repMu.Lock()
		rep = oldRep
		repMu.Unlock()
		setMu.Lock()
		set = oldSet
		setMu.Unlock()
		wsUp.Store(oldWs)
	}()
	conf := func(f func(*Settings)) { setMu.Lock(); f(&set); setMu.Unlock() }
	try := func(name, fc string, max int, ip, want string) {
		t.Helper()
		repMu.Lock()
		line.FC, line.Max = fc, max
		repMu.Unlock()
		res, err, decided := localAuthorize("cc1", "pw", "live", 7, ip, "VLC/3", "sub", 0)
		got := "allowed"
		if err != nil {
			got = err.Error()
			if !decided {
				got = "ask panel: " + got
			}
		} else if res == nil || !decided {
			got = "not decided"
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
	msg := func(e string) string { return deny(403, e).Error() }
	try("same country", "GB", 1, gb, "allowed")
	try("other country", "GB", 1, fr, "ask panel: "+msg("country locked"))
	try("unknown country", "GB", 1, unknown, "allowed")
	try("ALL", "ALL", 1, fr, "allowed")
	try("no lock", "", 1, fr, "allowed")
	conf(func(s *Settings) { s.AllowCC = "FR" })
	try("forced country passes the allowed countries", "GB", 1, gb, "allowed")
	try("no forced country follows them", "", 1, gb, "ask panel: "+msg("country not allowed"))
	conf(func(s *Settings) { s.AllowCC, s.CountryFirst = "", true })
	wsUp.Store(true)
	try("first connection asks the panel", "", 1, fr, "ask panel: "+msg("country locked"))
	try("several connections: no first-connection lock", "", 2, fr, "allowed")
	try("first connection, country unknown", "", 1, unknown, "allowed")
	try("already locked", "FR", 1, fr, "allowed")
	wsUp.Store(false)
	try("panel unreachable: first connection served", "", 1, fr, "allowed")
	try("panel unreachable: other country", "GB", 1, fr, "ask panel: "+msg("country locked"))
}

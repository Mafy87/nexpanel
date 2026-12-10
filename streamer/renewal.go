package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg"
	"image/png"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"rsc.io/qr"
)

// Renewal cards (reseller > Renewal Card): a reseller's own card for his clients whose subscription ends soon
// (Settings > Status videos > Subscription expiring soon: same days, once a day per line). It shows over the channel
// like an announcement card (card.go, TS and HLS) instead of the server's clip, drawn here with the days left, the
// reseller's logo, his contacts and a QR code to one of them.

type renewContact struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Value string `json:"value"`
}

type renewDef struct {
	Ver      int64          `json:"ver"`
	Title    string         `json:"title"`
	Body     string         `json:"body"`
	Contacts []renewContact `json:"contacts"`
	QR       int            `json:"qr"`
	Style    string         `json:"style"`
	Secs     int            `json:"secs"`
	DaysLang string         `json:"days_lang"` // the days left: en, fr, es, pt, de; off
	Logo     string         `json:"logo"`      // PNG / JPG, base64
	Days     int            `json:"days"`      // the panel's preview
	logo     *image.NRGBA
}

// what the panel (or this server's copy of the lines) decides at the connection
type renewReq struct {
	Owner int64 `json:"owner"`
	Days  int   `json:"days"`
	Ver   int64 `json:"ver"`
}

const (
	renewLogoW, renewLogoH = 320, 110
	renewLogoMaxPx         = 2000
	renewDelay             = 3 * time.Second // of the channel on the viewer's screen before the card (its clock: the prebuffer counts)
	renewSeenAfter         = 4 * time.Second // the card on his screen this long (still watching): the day's card counts
)

type renewKey struct {
	owner, ver int64
	days       int
}

var (
	renewMu   sync.Mutex
	renewDefs = map[int64]*renewDef{}   // reseller -> his card (its version)
	renewTpl  = map[renewKey]*cardJob{} // reseller, version, days left -> its pictures encoded per size
	renewSeen = map[int64]time.Time{}   // line -> last renewal card seen on this server (renewMark)
	renewSeq  atomic.Int64
	renewKick = make(chan struct{}, 1)
)

// renewalCard: the reseller's card for this viewer, once a day per line: counted once he had it on his screen (renewMark)
func renewalCard(c *conn, res *AuthResult) {
	rq := res.Renew
	if rq == nil || rq.Owner < 0 {
		return
	}
	ver := rq.Ver
	if ver <= 0 {
		ver = cfg().RenewVer[strconv.FormatInt(rq.Owner, 10)]
	}
	if o := c.card.Load(); ver <= 0 || renewSeenToday(res.LineID) || (o != nil && o.id < 0 && time.Since(o.added) < cardPendTTL) {
		return // (a player asking again for the same channel: its card is already on the way)
	}
	t := renewTemplate(rq.Owner, ver, max(1, rq.Days))
	if t == nil {
		return
	}
	// the channel first (renewDelay of its picture, on its own clock), then the card
	now := time.Now()
	j := &cardJob{id: renewSeq.Add(-1), secs: t.secs, added: now, start: now, lead: renewDelay, cache: t, stat: map[string]int{}}
	c.card.Store(j)
	go renewMark(c, j, res.LineID, renewSeenAfter, time.Second)
}

func renewSeenToday(line int64) bool {
	renewMu.Lock()
	defer renewMu.Unlock()
	t, ok := renewSeen[line]
	return ok && time.Since(t) < 23*time.Hour
}

// renewMark: the day's card counts once its viewer still watches renewSeenAfter after it began; a viewer gone before
// (zapping, a channel that cannot show it) gets it on his next channel. The panel is told (a viewer it authorizes).
func renewMark(c *conn, j *cardJob, line int64, after, every time.Duration) {
	tk := time.NewTicker(every)
	defer tk.Stop()
	for range tk.C {
		age := time.Since(j.added)
		connMu.Lock()
		gone := c.killed || (c.id != "" && conns[c.id] != c)
		watching := c.refs > 0 || c.last.After(j.added.Add(j.lead+after-every))
		connMu.Unlock()
		switch {
		case gone || age > cardPendTTL+time.Duration(j.secs)*time.Second:
			return
		case age < j.lead+after || j.counted("shown") == 0 || !watching:
			continue
		}
		renewMu.Lock()
		renewSeen[line] = time.Now()
		renewMu.Unlock()
		if line > 0 {
			go panelPost("/internal/renewal_seen", map[string]int64{"line": line}, nil)
		}
		return
	}
}

// renewTemplate: the card of this reseller with these days left, made ahead (renewPrepare) or now; no picture is kept,
// only its encodings: one per channel size
func renewTemplate(owner, ver int64, days int) *cardJob {
	d := renewCardDef(owner, ver)
	if d == nil {
		return nil
	}
	k := renewKey{owner, d.Ver, days}
	renewMu.Lock()
	defer renewMu.Unlock()
	if j := renewTpl[k]; j != nil {
		return j
	}
	j := &cardJob{secs: d.Secs, added: time.Now(), draw: func() *image.NRGBA { return renderRenewal(d, days) }, pics: map[string]*cardPic{}, stat: map[string]int{}}
	renewTpl[k] = j
	return j
}

func renewWake() {
	select {
	case renewKick <- struct{}{}:
	default:
	}
}

// renewalLoop: every card shown is made ahead, one per day left (1 to the days of Subscription expiring soon), and
// encoded for the channel sizes in use, so a viewer gets a picture already made; one at a time (one core at most), as
// soon as a card is published (renewWake) and each minute; what is no longer shown leaves the memory
func renewalLoop() {
	t := time.NewTicker(time.Minute)
	for {
		select {
		case <-renewKick:
		case <-t.C:
		}
		renewTick()
	}
}

// renewTick: a server without viewers (the main of a cluster) makes and keeps no card; a viewer arriving there still
// gets his card, drawn for him
func renewTick() {
	statusCardsTick()
	renewSweep()
	if connCount() == 0 {
		renewMu.Lock()
		clear(renewTpl)
		renewMu.Unlock()
		return
	}
	renewPrepare()
}

func renewPrepare() {
	s := cfg()
	n := min(max(s.ExpDays, 1), 30)
	sizes := cardSizesInUse()
	for o, v := range s.RenewVer {
		owner, err := strconv.ParseInt(o, 10, 64)
		if err != nil || v <= 0 {
			continue
		}
		for days := 1; days <= n; days++ {
			j := renewTemplate(owner, v, days)
			if j == nil {
				break
			}
			for _, z := range sizes {
				j.mu.Lock()
				p := j.encoded(z[0], z[1], z[2], z[3])
				j.mu.Unlock()
				<-p.ready
			}
		}
	}
}

// renewSweep: a card turned off or changed, days beyond the setting, once-a-day marks older than a day
func renewSweep() {
	s := cfg()
	n := min(max(s.ExpDays, 1), 30)
	renewMu.Lock()
	defer renewMu.Unlock()
	for k := range renewTpl {
		if s.RenewVer[strconv.FormatInt(k.owner, 10)] != k.ver || k.days > n {
			delete(renewTpl, k)
		}
	}
	for o, d := range renewDefs {
		if s.RenewVer[strconv.FormatInt(o, 10)] != d.Ver {
			delete(renewDefs, o)
		}
	}
	for l, t := range renewSeen {
		if time.Since(t) > 24*time.Hour {
			delete(renewSeen, l)
		}
	}
}

// renewCardDef: the reseller's card at this version (asked to the panel once per version)
func renewCardDef(owner, ver int64) *renewDef {
	renewMu.Lock()
	d := renewDefs[owner]
	renewMu.Unlock()
	if d != nil && d.Ver >= ver {
		return d
	}
	d = &renewDef{}
	if err := panelGet("/internal/renewal_card/"+strconv.FormatInt(owner, 10), d); err != nil {
		log.Printf("renewal card of reseller %d: %v", owner, err)
		return nil
	}
	if err := d.prepare(); err != nil {
		log.Printf("renewal card of reseller %d: %v", owner, err)
	}
	renewMu.Lock()
	renewDefs[owner] = d
	for k := range renewTpl {
		if k.owner == owner && k.ver != d.Ver {
			delete(renewTpl, k)
		}
	}
	renewMu.Unlock()
	return d
}

// prepare: the logo decoded and made small (a bad logo leaves the card without one)
func (d *renewDef) prepare() error {
	if d.Secs < 5 || d.Secs > 60 {
		d.Secs = 15
	}
	b64 := d.Logo
	d.Logo = ""
	if b64 == "" {
		return nil
	}
	b, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return errors.New("the logo cannot be read")
	}
	cf, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return errors.New("the logo must be a PNG or JPG picture")
	}
	if cf.Width < 8 || cf.Height < 8 || cf.Width > renewLogoMaxPx || cf.Height > renewLogoMaxPx {
		return fmt.Errorf("the logo must be 8 to %d pixels wide and high", renewLogoMaxPx)
	}
	src, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return errors.New("the logo must be a PNG or JPG picture")
	}
	sb := src.Bounds()
	sc := min(float64(renewLogoW)/float64(sb.Dx()), float64(renewLogoH)/float64(sb.Dy()), 1)
	w, h := max(1, int(float64(sb.Dx())*sc+0.5)), max(1, int(float64(sb.Dy())*sc+0.5))
	d.logo = image.NewNRGBA(image.Rect(0, 0, w, h))
	xdraw.CatmullRom.Scale(d.logo, d.logo.Bounds(), src, sb, draw.Src, nil)
	return nil
}

var contactNames = map[string]string{"website": "Website", "phone": "Phone", "whatsapp": "WhatsApp", "telegram": "Telegram", "facebook": "Facebook",
	"messenger": "Messenger", "instagram": "Instagram", "tiktok": "TikTok", "email": "Email"}

// contactName: the name the reseller wrote, else the kind's
func contactName(c renewContact) string {
	if l := strings.TrimSpace(c.Label); l != "" {
		return l
	}
	if n := contactNames[c.Kind]; n != "" {
		return n
	}
	return "Contact"
}

// contactLink: what the QR code opens on the client's phone
func contactLink(c renewContact) string {
	v := strings.TrimSpace(c.Value)
	low := strings.ToLower(v)
	isURL := strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://")
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, v)
	handle := strings.TrimPrefix(v, "@")
	if isURL && c.Kind != "phone" && c.Kind != "email" {
		return v
	}
	switch c.Kind {
	case "website":
		return "https://" + v
	case "phone":
		if strings.HasPrefix(v, "+") {
			return "tel:+" + digits
		}
		return "tel:" + digits
	case "whatsapp":
		return "https://wa.me/" + digits
	case "telegram":
		return "https://t.me/" + handle
	case "facebook":
		return "https://facebook.com/" + handle
	case "messenger":
		return "https://m.me/" + handle
	case "instagram":
		return "https://instagram.com/" + handle
	case "tiktok":
		return "https://www.tiktok.com/@" + handle
	case "email":
		return "mailto:" + v
	}
	return v
}

var (
	renewFaceMu sync.Mutex
	renewFaces  = map[string]font.Face{}
)

func renewFace(bold bool, size float64) font.Face {
	k := fmt.Sprint(bold, size)
	renewFaceMu.Lock()
	defer renewFaceMu.Unlock()
	if f := renewFaces[k]; f != nil {
		return f
	}
	ttf := goregular.TTF
	if bold {
		ttf = gobold.TTF
	}
	ft, err := opentype.Parse(ttf)
	if err != nil {
		return nil
	}
	f, _ := opentype.NewFace(ft, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull})
	renewFaces[k] = f
	return f
}

func drawText(img *image.NRGBA, f font.Face, c color.NRGBA, x, y int, s string) {
	if f == nil {
		return
	}
	d := &font.Drawer{Dst: img, Src: &image.Uniform{c}, Face: f, Dot: fixed.P(x, y+f.Metrics().Ascent.Ceil())}
	d.DrawString(s)
}

// fitText: the text cut with "…" to fit max pixels
func fitText(f font.Face, s string, max int) string {
	if f == nil || font.MeasureString(f, s) <= fixed.I(max) {
		return s
	}
	r := []rune(s)
	for len(r) > 1 && font.MeasureString(f, string(r)+"…") > fixed.I(max) {
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}

// the days left and the QR code's caption in the language the reseller chose
var renewWords = map[string][3]string{
	"en": {"Your subscription ends in 1 day", "Your subscription ends in %d days", "Scan: %s"},
	"fr": {"Votre abonnement se termine dans 1 jour", "Votre abonnement se termine dans %d jours", "Scannez : %s"},
	"es": {"Su suscripción termina en 1 día", "Su suscripción termina en %d días", "Escanee: %s"},
	"pt": {"Sua assinatura termina em 1 dia", "Sua assinatura termina em %d dias", "Escaneie: %s"},
	"de": {"Ihr Abonnement endet in 1 Tag", "Ihr Abonnement endet in %d Tagen", "Scannen: %s"},
}

func daysLeftText(lang string, days int) string {
	w, ok := renewWords[lang]
	if !ok {
		return ""
	}
	if days == 1 {
		return w[0]
	}
	return fmt.Sprintf(w[1], days)
}

func scanText(lang, name string) string {
	if w, ok := renewWords[lang]; ok {
		return fmt.Sprintf(w[2], name)
	}
	return name
}

// renderRenewal: 1280x720, logo, days left, title, message, contacts (two columns when many) and the QR code on the right
func renderRenewal(d *renewDef, days int) *image.NRGBA {
	cardDrawMu.Lock()
	defer cardDrawMu.Unlock()
	s, ok := cardStyles[d.Style]
	if !ok {
		s = cardStyles["night"]
	}
	img := image.NewNRGBA(image.Rect(0, 0, cardW, cardH))
	draw.Draw(img, img.Bounds(), &image.Uniform{s.bg}, image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(0, 0, cardW, 10), &image.Uniform{s.band}, image.Point{}, draw.Src)
	const x0 = 96
	right := cardW - 90
	var code *qr.Code
	if d.QR >= 0 && d.QR < len(d.Contacts) {
		code, _ = qr.Encode(contactLink(d.Contacts[d.QR]), qr.M)
	}
	if code != nil {
		const box = 330
		bx, by := cardW-90-box, 150
		right = bx - 56
		m := max(1, (box-24)/(code.Size+4))
		side := (code.Size + 4) * m
		ox, oy := bx+(box-side)/2, by+(box-side)/2
		draw.Draw(img, image.Rect(ox, oy, ox+side, oy+side), &image.Uniform{rgb(0xffffff)}, image.Point{}, draw.Src)
		for y := 0; y < code.Size; y++ {
			for x := 0; x < code.Size; x++ {
				if code.Black(x, y) {
					px, py := ox+(x+2)*m, oy+(y+2)*m
					draw.Draw(img, image.Rect(px, py, px+m, py+m), &image.Uniform{rgb(0x000000)}, image.Point{}, draw.Src)
				}
			}
		}
		cf := renewFace(true, 26)
		t := fitText(cf, scanText(d.DaysLang, contactName(d.Contacts[d.QR])), box)
		w := font.MeasureString(cf, t).Ceil()
		drawText(img, cf, s.body, bx+(box-w)/2, oy+side+18, t)
	}
	width := right - x0
	y := 64
	if d.logo != nil {
		b := d.logo.Bounds()
		draw.Draw(img, image.Rect(x0, y, x0+b.Dx(), y+b.Dy()), d.logo, image.Point{}, draw.Over)
		y += b.Dy() + 28
	} else {
		y = 96
	}
	if dt := daysLeftText(d.DaysLang, days); dt != "" && days > 0 {
		f := renewFace(true, 30)
		t := fitText(f, dt, width-40)
		w := font.MeasureString(f, t).Ceil()
		draw.Draw(img, image.Rect(x0, y, x0+w+40, y+52), &image.Uniform{s.band}, image.Point{}, draw.Src)
		drawText(img, f, s.pill, x0+20, y+10, t)
		y += 52 + 26
	}
	if tf := renewFace(true, 52); strings.TrimSpace(d.Title) != "" {
		tl := cardWrap(tf, strings.TrimSpace(d.Title), width)
		if len(tl) > 2 {
			tl = tl[:2]
		}
		for _, l := range tl {
			drawText(img, tf, s.title, x0, y, l)
			y += 62
		}
		y += 10
	}
	if bf := renewFace(false, 32); strings.TrimSpace(d.Body) != "" {
		bl := cardWrap(bf, strings.TrimSpace(d.Body), width)
		if len(bl) > 3 {
			bl = bl[:3]
		}
		for _, l := range bl {
			drawText(img, bf, s.body, x0, y, l)
			y += 42
		}
	}
	renderContacts(img, s, d.Contacts, x0, y+24, right, code == nil)
	return img
}

// renderContacts: "NAME  value" rows, smaller when they do not fit, in two columns when there is room (no QR code)
func renderContacts(img *image.NRGBA, s cardStyle, cs []renewContact, x0, y, right int, wide bool) {
	if len(cs) == 0 {
		return
	}
	type size struct {
		row      int
		name, vl float64
	}
	var sz size
	rows, cols := 0, 1
	for _, z := range []size{{46, 24, 30}, {38, 20, 26}, {32, 18, 22}} {
		sz, rows = z, max(1, (cardH-40-y)/z.row)
		if rows >= len(cs) {
			break
		}
	}
	if rows < len(cs) && (wide || right-x0 >= 640) {
		cols = 2
	}
	colW := (right - x0) / cols
	nf, vf := renewFace(true, sz.name), renewFace(false, sz.vl)
	nameW := 0
	for _, c := range cs {
		nameW = max(nameW, font.MeasureString(nf, strings.ToUpper(contactName(c))).Ceil())
	}
	nameW = min(nameW+18, colW/2)
	for i, c := range cs {
		col, r := i/rows, i%rows
		if col >= cols {
			break
		}
		x, yy := x0+col*colW, y+r*sz.row
		drawText(img, nf, s.accent, x, yy+int(sz.vl-sz.name)/2+2, fitText(nf, strings.ToUpper(contactName(c)), nameW-12))
		drawText(img, vf, s.title, x+nameW, yy, fitText(vf, strings.TrimSpace(c.Value), colW-nameW-24))
	}
}

// POST /renewal_render {renewDef, logo, days} -> PNG (the panel's preview): 400 {"error"} when the logo is not usable
func handleRenewalRender(w http.ResponseWriter, r *http.Request) {
	var d renewDef
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&d); err != nil {
		http.Error(w, `{"error":"bad request"}`, 400)
		return
	}
	if err := d.prepare(); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		json.NewEncoder(w).Encode(map[string]string{"error": "The logo is not usable: " + err.Error()})
		return
	}
	var b bytes.Buffer
	png.Encode(&b, renderRenewal(&d, max(1, d.Days)))
	w.Header().Set("Content-Type", "image/png")
	w.Write(b.Bytes())
}

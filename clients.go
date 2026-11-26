package main

// Client desk: an ops panel for an agent who helps many applicants. Each client has a
// date window and preferred cities. Confirmed slots from the crowd (extension, Telegram,
// app) are matched to every client; the agent then tells the client, and the client books
// in their own account. This never stores visa logins and never books on anyone's behalf.

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

type Match struct {
	City string `json:"city"`
	Date string `json:"date"`
	Cat  string `json:"cat"`
	At   int64  `json:"at"`
}

type Client struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Phone     string   `json:"phone,omitempty"` // for the WhatsApp alert link
	Ref       string   `json:"ref,omitempty"`   // the agent's own file number
	CC        string   `json:"cc"`
	Visa      string   `json:"visa"`
	Cat       string   `json:"cat"` // Regular or Dropbox
	Start     string   `json:"start"`
	End       string   `json:"end"`
	Cities    []string `json:"cities"` // in order of preference
	People    int      `json:"people"` // applicants travelling together
	SubAgent  string   `json:"sub,omitempty"`
	Urgent    bool     `json:"urgent,omitempty"`
	Note      string   `json:"note,omitempty"`
	Fee       int      `json:"fee,omitempty"` // rupees
	Status    string   `json:"status"`        // watching, alerted, booked, paused
	Paid      bool     `json:"paid,omitempty"`
	Matches   []Match  `json:"matches,omitempty"` // newest first, capped
	Told      int64    `json:"told,omitempty"`    // when the agent last sent the alert
	BookCity  string   `json:"bookCity,omitempty"`
	BookDate  string   `json:"bookDate,omitempty"`
	BookedAt  int64    `json:"bookedAt,omitempty"`
	CreatedAt int64    `json:"created"`
	UpdatedAt int64    `json:"updated"`
}

var clientStatuses = []string{"watching", "alerted", "booked", "paused"}

const maxMatches = 12

type Clients struct {
	mu      sync.Mutex
	kv      KV
	list    map[string]*Client
	open    map[string]Row // current confirmed open rows, from the agent's change feed
	dirty   map[string]bool
	in      chan []Row
	key     string // ADMIN_KEY; empty means localhost only
	Demo    bool   // only with -mock: allow made-up demo clients
	version int64
}

func NewClients(kv KV) *Clients {
	c := &Clients{kv: kv, list: map[string]*Client{}, open: map[string]Row{}, dirty: map[string]bool{},
		in: make(chan []Row, 256), key: os.Getenv("ADMIN_KEY")}
	saved, err := kv.LoadAll("clients")
	if err != nil {
		log.Fatalf("clients: can't load: %v", err)
	}
	for id, b := range saved {
		var x Client
		if json.Unmarshal(b, &x) == nil {
			x.ID = id
			c.list[id] = &x
		}
	}
	log.Printf("clients: %d loaded", len(c.list))
	return c
}

func (c *Clients) OnChange(rows []Row) {
	select {
	case c.in <- rows:
	default:
	}
}

func (c *Clients) Run(stop <-chan struct{}, saveEvery time.Duration) {
	t := time.NewTicker(saveEvery)
	defer t.Stop()
	for {
		select {
		case <-stop:
			c.save()
			return
		case rows := <-c.in:
			c.mu.Lock()
			for _, r := range rows {
				if r.Open > 0 && r.Confirmed && len(r.Dates) > 0 {
					c.open[r.Key] = r
				} else {
					delete(c.open, r.Key)
				}
			}
			for _, x := range c.list {
				c.matchOne(x, rows)
			}
			c.mu.Unlock()
		case <-t.C:
			c.save()
		}
	}
}

// bestDate is the first open date of the row inside the client's window.
func (x *Client) bestDate(r Row) string {
	if r.CC != x.CC || r.Visa != x.Visa || r.Category != x.Cat || !contains(x.Cities, r.City) {
		return ""
	}
	for _, d := range r.Dates {
		if d >= x.Start && d <= x.End {
			return d
		}
	}
	return ""
}

// matchOne records new in-window slots for one client. Caller holds c.mu.
func (c *Clients) matchOne(x *Client, rows []Row) {
	if x.Status != "watching" && x.Status != "alerted" {
		return
	}
	now := time.Now().UnixMilli()
	changed := false
	for _, r := range rows {
		if r.Open <= 0 || !r.Confirmed {
			continue
		}
		d := x.bestDate(r)
		if d == "" {
			continue
		}
		dup := false
		for _, m := range x.Matches {
			if m.City == r.City && m.Date == d {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		x.Matches = append([]Match{{City: r.City, Date: d, Cat: r.Category, At: now}}, x.Matches...)
		if len(x.Matches) > maxMatches {
			x.Matches = x.Matches[:maxMatches]
		}
		changed = true
	}
	if changed {
		x.Status = "alerted"
		x.UpdatedAt = now
		c.dirty[x.ID] = true
		c.version++
	}
}

// liveSlots are the slots open right now inside the client's window, best city first.
func (c *Clients) liveSlots(x *Client) []Match {
	out := []Match{}
	for _, r := range c.open {
		if d := x.bestDate(r); d != "" {
			out = append(out, Match{City: r.City, Date: d, Cat: r.Category, At: r.ChangedAt})
		}
	}
	rank := func(city string) int {
		for i, v := range x.Cities {
			if v == city {
				return i
			}
		}
		return 99
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Date != out[j].Date {
			return out[i].Date < out[j].Date
		}
		return rank(out[i].City) < rank(out[j].City)
	})
	return out
}

func (c *Clients) save() {
	c.mu.Lock()
	if len(c.dirty) == 0 {
		c.mu.Unlock()
		return
	}
	put, del := map[string][]byte{}, []string{}
	for id := range c.dirty {
		if x := c.list[id]; x != nil {
			put[id], _ = json.Marshal(x)
		} else {
			del = append(del, id)
		}
	}
	pending := c.dirty
	c.dirty = map[string]bool{}
	c.mu.Unlock()
	if err := c.kv.Save("clients", put, del); err != nil {
		log.Printf("clients: save failed, will retry: %v", err)
		c.mu.Lock()
		for id := range pending {
			c.dirty[id] = true
		}
		c.mu.Unlock()
	}
}

func newID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// clean checks and normalises a client sent by the panel.
func cleanClient(x *Client) string {
	clip := func(s string, n int) string {
		s = strings.TrimSpace(s)
		if len(s) > n {
			s = s[:n]
		}
		return s
	}
	x.Name, x.Phone, x.Ref = clip(x.Name, 80), clip(x.Phone, 20), clip(x.Ref, 40)
	x.SubAgent, x.Note = clip(x.SubAgent, 40), clip(x.Note, 300)
	x.CC = strings.ToUpper(clip(x.CC, 2))
	if x.CC == "" {
		x.CC = "IN"
	}
	if x.Name == "" {
		return "name is required"
	}
	if countryName(x.CC) == "" {
		return "unknown country"
	}
	if !contains(VisaTypes, x.Visa) {
		return "pick a visa type"
	}
	if x.Cat == "" {
		x.Cat = "Regular"
	}
	if !contains(Categories, x.Cat) {
		return "pick Regular or Dropbox"
	}
	if _, err := time.Parse("2006-01-02", x.Start); err != nil {
		return "window start is not a date"
	}
	if _, err := time.Parse("2006-01-02", x.End); err != nil || x.End < x.Start {
		return "window end must be after the start"
	}
	var cities []string
	for _, city := range x.Cities {
		for _, p := range postsByCC[x.CC] {
			if p.City == city && !contains(cities, city) {
				cities = append(cities, city)
			}
		}
	}
	if len(cities) == 0 {
		return "pick at least one city"
	}
	x.Cities = cities
	if x.People < 1 {
		x.People = 1
	}
	if x.People > 9 {
		x.People = 9
	}
	if x.Fee < 0 {
		x.Fee = 0
	}
	if x.Status == "" {
		x.Status = "watching"
	}
	if !contains(clientStatuses, x.Status) {
		return "bad status"
	}
	return ""
}

// allowed: with ADMIN_KEY set, the panel must send it; without it, only this machine may use the desk.
func (c *Clients) allowed(r *http.Request) bool {
	if c.key != "" {
		got := r.Header.Get("X-Admin-Key")
		if ck, err := r.Cookie("desk_key"); got == "" && err == nil {
			got = ck.Value
		}
		return subtle.ConstantTimeCompare([]byte(got), []byte(c.key)) == 1
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return (host == "127.0.0.1" || host == "::1") && r.Header.Get("X-Forwarded-For") == "" && r.Header.Get("Cf-Connecting-Ip") == ""
}

type clientView struct {
	*Client
	Live []Match `json:"live"`
}

func (c *Clients) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !c.allowed(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":"locked","needKey":` + map[bool]string{true: "true", false: "false"}[c.key != ""] + `}`))
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/desk")
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	fail := func(code int, msg string) { reply(code, map[string]string{"error": msg}) }
	now := time.Now().UnixMilli()

	switch {
	case r.Method == http.MethodGet && path == "/clients":
		c.mu.Lock()
		out := make([]clientView, 0, len(c.list))
		for _, x := range c.list {
			cp := *x
			out = append(out, clientView{&cp, c.liveSlots(x)})
		}
		v := c.version
		c.mu.Unlock()
		reply(200, map[string]any{"version": v, "clients": out, "now": now,
			"cities": postIndex(), "visas": VisaTypes, "cats": Categories, "demo": c.Demo, "openSlots": len(c.open)})

	case r.Method == http.MethodPost && path == "/clients":
		var x Client
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&x) != nil {
			fail(400, "bad request")
			return
		}
		if msg := cleanClient(&x); msg != "" {
			fail(400, msg)
			return
		}
		c.mu.Lock()
		if old := c.list[x.ID]; x.ID != "" && old != nil {
			// Edits keep the history the server owns.
			x.Matches, x.CreatedAt, x.Told = old.Matches, old.CreatedAt, old.Told
			x.BookCity, x.BookDate, x.BookedAt, x.Paid = old.BookCity, old.BookDate, old.BookedAt, old.Paid
			x.Status = old.Status
			// A changed window or city list may make old matches irrelevant.
			kept := x.Matches[:0:0]
			for _, m := range old.Matches {
				if m.Date >= x.Start && m.Date <= x.End && contains(x.Cities, m.City) {
					kept = append(kept, m)
				}
			}
			x.Matches = kept
		} else {
			x.ID, x.CreatedAt, x.Status = newID(), now, "watching"
		}
		x.UpdatedAt = now
		c.list[x.ID] = &x
		c.matchOne(&x, c.openRows())
		c.dirty[x.ID] = true
		c.version++
		cp := x
		c.mu.Unlock()
		reply(200, cp)

	case r.Method == http.MethodPost && strings.HasPrefix(path, "/clients/") && strings.HasSuffix(path, "/action"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/clients/"), "/action")
		var a struct {
			Do   string `json:"do"` // pause, resume, told, booked, unbook, paid, unpaid, clear
			City string `json:"city"`
			Date string `json:"date"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&a) != nil {
			fail(400, "bad request")
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		x := c.list[id]
		if x == nil {
			fail(404, "not found")
			return
		}
		switch a.Do {
		case "pause":
			x.Status = "paused"
		case "resume":
			x.Status = "watching"
			if len(x.Matches) > 0 {
				x.Status = "alerted"
			}
			c.matchOne(x, c.openRows())
		case "told":
			x.Told = now
		case "clear":
			x.Matches, x.Told = nil, 0
			if x.Status == "alerted" {
				x.Status = "watching"
			}
		case "booked":
			if _, err := time.Parse("2006-01-02", a.Date); err != nil || !contains(x.Cities, a.City) {
				fail(400, "pick the city and date they booked")
				return
			}
			x.Status, x.BookCity, x.BookDate, x.BookedAt = "booked", a.City, a.Date, now
		case "unbook":
			x.Status, x.BookCity, x.BookDate, x.BookedAt, x.Paid = "watching", "", "", 0, false
			c.matchOne(x, c.openRows())
		case "paid", "unpaid":
			if x.Status != "booked" {
				fail(400, "mark it booked first")
				return
			}
			x.Paid = a.Do == "paid"
		default:
			fail(400, "unknown action")
			return
		}
		x.UpdatedAt = now
		c.dirty[id] = true
		c.version++
		reply(200, x)

	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/clients/"):
		id := strings.TrimPrefix(path, "/clients/")
		c.mu.Lock()
		_, ok := c.list[id]
		delete(c.list, id)
		c.dirty[id] = true
		c.version++
		c.mu.Unlock()
		if !ok {
			fail(404, "not found")
			return
		}
		reply(200, map[string]bool{"ok": true})

	case r.Method == http.MethodPost && path == "/demo":
		if !c.Demo {
			fail(403, "demo clients only work in test mode")
			return
		}
		c.mu.Lock()
		n := c.seedDemo(now)
		c.mu.Unlock()
		reply(200, map[string]int{"added": n})

	default:
		fail(404, "not found")
	}
}

// openRows lists the current open rows. Caller holds c.mu.
func (c *Clients) openRows() []Row {
	rows := make([]Row, 0, len(c.open))
	for _, r := range c.open {
		rows = append(rows, r)
	}
	return rows
}

// seedDemo adds made-up clients so the panel can be tried. Caller holds c.mu.
func (c *Clients) seedDemo(now int64) int {
	names := []string{"Aarav Mehta", "Diya Kapoor", "Kabir Sethi", "Ananya Rao", "Vihaan Gill", "Ishita Bose",
		"Reyansh Iyer", "Meera Joshi", "Arjun Nair", "Saanvi Kulkarni", "Rohan Das", "Tara Menon",
		"Neil Bhatia", "Kiara Malhotra", "Dev Chauhan", "Riya Saxena", "Aditya Pillai", "Zoya Qureshi"}
	subs := []string{"", "", "Ravi (Pune)", "Ravi (Pune)", "Sana (Hyderabad)", "Imran (Delhi)"}
	visas := []string{"B1/B2", "B1/B2", "B1/B2", "F1/M1", "F1/M1", "H1B", "J1"}
	all := []string{"New Delhi", "Mumbai", "Chennai", "Hyderabad", "Kolkata"}
	today := time.Now().UTC()
	pick := func(i, n int) []string {
		out := []string{}
		for j := 0; j < n; j++ {
			out = append(out, all[(i*3+j*2)%len(all)])
		}
		seen := map[string]bool{}
		uniq := out[:0]
		for _, v := range out {
			if !seen[v] {
				seen[v] = true
				uniq = append(uniq, v)
			}
		}
		return uniq
	}
	n := 0
	for i, name := range names {
		start := today.AddDate(0, 0, 4+(i*7)%60)
		end := start.AddDate(0, 0, 14+(i*11)%40)
		x := &Client{ID: newID(), Name: name, Ref: fmt.Sprintf("VS-%03d", 101+i), CC: "IN", Visa: visas[i%len(visas)], Cat: "Regular",
			Start: start.Format("2006-01-02"), End: end.Format("2006-01-02"),
			Cities: pick(i, 2+i%4), People: 1 + (i*5)%4%3, SubAgent: subs[i%len(subs)],
			Urgent: i%7 == 3, Fee: []int{2500, 3000, 4000, 5000}[i%4], Status: "watching",
			CreatedAt: now - int64(i)*int64(9*time.Hour/time.Millisecond), UpdatedAt: now}
		if i%9 == 5 {
			x.Cat = "Dropbox"
		}
		switch i % 8 {
		case 6:
			x.Status, x.BookCity, x.BookDate, x.BookedAt = "booked", x.Cities[0], x.Start, now-3600_000
			x.Paid = i%16 == 6
		case 7:
			x.Status = "paused"
		}
		c.list[x.ID] = x
		c.matchOne(x, c.openRows())
		c.dirty[x.ID] = true
		n++
	}
	c.version++
	return n
}

package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Sharing is the admin's choice of who can use the page and how many
// streams each person may play at once. It lives in the plugin's state on
// the Silo server. Silo doesn't tell plugins who its users are, so the list
// fills in as people open the page; someone without access who opens it
// shows up as asking, ready to be ticked.
type Sharing struct {
	// Mode is "admins", "everyone" or "chosen"; empty follows the plugin's
	// "Who can use it" setting.
	Mode string `json:"mode,omitempty"`
	// Limit is how many streams each person can play at once; 0 is no limit.
	// Admins aren't limited unless their own entry says so.
	Limit int `json:"limit,omitempty"`
	// Total is how many streams everyone together can play; 0 is no limit.
	Total int `json:"total,omitempty"`
	// Users are the people who have opened the page, by Silo user ID.
	Users map[string]*ShareUser `json:"users,omitempty"`
}

// ShareUser is one person who has opened the page.
type ShareUser struct {
	Name    string `json:"name,omitempty"`
	Profile string `json:"profile,omitempty"`
	Admin   bool   `json:"admin,omitempty"`
	// Allowed is whether they can watch when Mode is "chosen".
	Allowed bool `json:"allowed,omitempty"`
	// Limit is 0 for the default, -1 for no limit, or a number of streams.
	Limit int `json:"limit,omitempty"`
	// Asked is set when they opened the page without access.
	Asked bool  `json:"asked,omitempty"`
	Seen  int64 `json:"seen,omitempty"`
	// Expires is when their access ends (Unix seconds); 0 is never. Admins
	// are never cut off.
	Expires int64 `json:"expires,omitempty"`
	// Note is the admin's own note, e.g. a phone number or what they paid.
	Note string `json:"note,omitempty"`
	// Watched is their total watching time in seconds.
	Watched int64 `json:"watched,omitempty"`
	// Last is the last thing they watched, and when it ended.
	Last   string `json:"last,omitempty"`
	LastAt int64  `json:"last_at,omitempty"`
}

const (
	shareKey      = "sharing"
	maxShareBytes = 128 << 10
	maxShareUsers = 500
	maxLimit      = 50
)

var shareStore struct {
	mu     sync.Mutex
	loaded bool
	data   Sharing
	saving bool
	saved  time.Time
}

// tracker follows the streams being played through the proxy.
var tracker streams

// policy is what one request may do.
type policy struct {
	mode    string
	allowed bool
	perUser int
	total   int
	// expires is when the person's access ends (0: never); expired is set
	// once it has.
	expires int64
	expired bool
}

func (p policy) limited() bool { return p.perUser > 0 || p.total > 0 }

func validMode(m string) bool { return m == "admins" || m == "everyone" || m == "chosen" }

// loadSharing reads the saved sharing once. Callers hold shareStore.mu.
func (h *Handler) loadSharing(ctx context.Context) {
	if shareStore.loaded {
		return
	}
	if h.Store == nil {
		shareStore.loaded = true
		return
	}
	raw, ok, err := h.Store.Read(ctx, shareKey)
	if err != nil {
		return // try again next time
	}
	shareStore.loaded = true
	if ok && len(raw) > 0 {
		var s Sharing
		if json.Unmarshal(raw, &s) == nil {
			shareStore.data = s
		}
	}
}

// policyFor works out the request's access and limits, and notes the person
// in the sharing list.
func (h *Handler) policyFor(ctx context.Context, v viewer, set Settings) policy {
	shareStore.mu.Lock()
	defer shareStore.mu.Unlock()
	h.loadSharing(ctx)
	d := &shareStore.data
	p := policy{mode: set.Access, total: d.Total}
	if validMode(d.Mode) {
		p.mode = d.Mode
	}
	var u *ShareUser
	if v.id > 0 {
		u = d.Users[strconv.Itoa(v.id)]
	}
	p.allowed = v.admin || p.mode == "everyone" || (p.mode == "chosen" && u != nil && u.Allowed)
	if !v.admin && u != nil && u.Expires > 0 {
		p.expires = u.Expires
		if time.Now().Unix() >= u.Expires {
			p.allowed, p.expired = false, true
		}
	}
	if !v.admin {
		p.perUser = d.Limit
	}
	if u != nil && u.Limit != 0 {
		p.perUser = u.Limit
	}
	if p.perUser < 0 {
		p.perUser = 0
	}
	if v.id > 0 {
		h.noteViewer(v, u, p.allowed)
	}
	return p
}

// noteViewer adds or refreshes a person in the list. Callers hold
// shareStore.mu.
func (h *Handler) noteViewer(v viewer, u *ShareUser, allowed bool) {
	d := &shareStore.data
	now := time.Now()
	changed := false
	if u == nil {
		if len(d.Users) >= maxShareUsers {
			return
		}
		if d.Users == nil {
			d.Users = map[string]*ShareUser{}
		}
		u = &ShareUser{}
		d.Users[strconv.Itoa(v.id)] = u
		changed = true
	}
	if v.name != "" && u.Name != v.name {
		u.Name, changed = v.name, true
	}
	if v.profile != "" && u.Profile != v.profile {
		u.Profile, changed = v.profile, true
	}
	if u.Admin != v.admin {
		u.Admin, changed = v.admin, true
	}
	if asked := !allowed; u.Asked != asked {
		u.Asked, changed = asked, true
	}
	if now.Unix()-u.Seen > 6*3600 {
		changed = true
	}
	u.Seen = now.Unix()
	if changed {
		h.saveSharingLater()
	}
}

// saveSharingLater writes the list in the background. Callers hold
// shareStore.mu.
func (h *Handler) saveSharingLater() {
	if h.Store == nil || shareStore.saving {
		return
	}
	shareStore.saving = true
	go func() {
		time.Sleep(2 * time.Second) // gather a burst of page loads
		shareStore.mu.Lock()
		raw, _ := json.Marshal(shareStore.data)
		shareStore.saving = false
		shareStore.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = h.Store.Write(ctx, shareKey, raw)
	}()
}

// ShareView is one person in the admin's list.
type ShareView struct {
	ID string `json:"id"`
	ShareUser
	Playing int `json:"playing"`
}

func (h *Handler) sharingGet(w http.ResponseWriter, r *http.Request, v viewer, set Settings) {
	if !v.admin {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "only Silo admins can change sharing"})
		return
	}
	now := tracker.now()
	count := map[int]int{}
	for _, p := range now {
		count[p.User]++
	}
	shareStore.mu.Lock()
	h.loadSharing(r.Context())
	d := shareStore.data
	users := make([]ShareView, 0, len(d.Users))
	for id, u := range d.Users {
		n, _ := strconv.Atoi(id)
		users = append(users, ShareView{ID: id, ShareUser: *u, Playing: count[n]})
	}
	shareStore.mu.Unlock()
	sort.Slice(users, func(i, j int) bool {
		a, b := users[i], users[j]
		if a.Admin != b.Admin {
			return a.Admin
		}
		return strings.ToLower(a.label()) < strings.ToLower(b.label())
	})
	mode := d.Mode
	if !validMode(mode) {
		mode = set.Access
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":     mode,
		"limit":    d.Limit,
		"total":    d.Total,
		"users":    users,
		"playing":  now,
		"storage":  h.Store != nil,
		"playback": set.Playback,
		"links":    set.Links,
	})
}

func (u ShareUser) label() string {
	if u.Name != "" {
		return u.Name
	}
	return u.Profile
}

// sharePost is the admin's change: mode, limits, who's allowed, and the
// stop/forget actions.
type sharePost struct {
	Mode  *string `json:"mode"`
	Limit *int    `json:"limit"`
	Total *int    `json:"total"`
	Users map[string]struct {
		Allowed *bool   `json:"allowed"`
		Limit   *int    `json:"limit"`
		Expires *int64  `json:"expires"`
		Note    *string `json:"note"`
	} `json:"users"`
	Stop   string `json:"stop"`
	Forget string `json:"forget"`
}

func (h *Handler) sharingPost(w http.ResponseWriter, r *http.Request, v viewer, set Settings) {
	if !v.admin {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "only Silo admins can change sharing"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxShareBytes+1))
	if err != nil || len(body) > maxShareBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "too much to save at once"})
		return
	}
	var in sharePost
	if err := json.Unmarshal(body, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "not valid JSON"})
		return
	}
	if in.Stop != "" {
		tracker.stop(in.Stop)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	if h.Store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "this Silo server can't store plugin data; update Silo to save sharing"})
		return
	}
	clamp := func(n, lo int) int {
		if n < lo {
			return lo
		}
		if n > maxLimit {
			return maxLimit
		}
		return n
	}

	shareStore.mu.Lock()
	h.loadSharing(r.Context())
	d := shareStore.data // copy; written back only once saved
	users := make(map[string]*ShareUser, len(d.Users))
	for id, u := range d.Users {
		c := *u
		users[id] = &c
	}
	d.Users = users
	if in.Mode != nil {
		if !validMode(*in.Mode) {
			shareStore.mu.Unlock()
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "share with must be admins, everyone or chosen"})
			return
		}
		d.Mode = *in.Mode
	}
	if in.Limit != nil {
		d.Limit = clamp(*in.Limit, 0)
	}
	if in.Total != nil {
		d.Total = clamp(*in.Total, 0)
	}
	for id, c := range in.Users {
		u := d.Users[id]
		if u == nil {
			continue
		}
		if c.Allowed != nil {
			u.Allowed = *c.Allowed
		}
		if c.Limit != nil {
			u.Limit = clamp(*c.Limit, -1)
		}
		if c.Expires != nil {
			u.Expires = *c.Expires
			if u.Expires < 0 {
				u.Expires = 0
			}
		}
		if c.Note != nil {
			n := strings.TrimSpace(*c.Note)
			if len([]rune(n)) > 300 {
				n = string([]rune(n)[:300])
			}
			u.Note = n
		}
	}
	if in.Forget != "" {
		delete(d.Users, in.Forget)
	}
	raw, _ := json.Marshal(d)
	shareStore.mu.Unlock()

	if err := h.Store.Write(r.Context(), shareKey, raw); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Silo didn't save sharing: " + err.Error()})
		return
	}
	shareStore.mu.Lock()
	// Keep "seen" details that arrived while saving.
	for id, u := range shareStore.data.Users {
		if n := d.Users[id]; n != nil {
			n.Seen, n.Name, n.Profile, n.Asked = u.Seen, u.Name, u.Profile, u.Asked
			n.Watched, n.Last, n.LastAt = u.Watched, u.Last, u.LastAt
		} else if id != in.Forget {
			d.Users[id] = u
		}
	}
	shareStore.data = d
	shareStore.loaded = true
	mode := d.Mode
	if !validMode(mode) {
		mode = set.Access
	}
	var cut []int
	nowUnix := time.Now().Unix()
	for _, p := range tracker.now() {
		u := d.Users[strconv.Itoa(p.User)]
		admin := u != nil && u.Admin
		expired := u != nil && u.Expires > 0 && nowUnix >= u.Expires
		if !admin && (expired || !(mode == "everyone" || (mode == "chosen" && u != nil && u.Allowed))) {
			cut = append(cut, p.User)
		}
	}
	shareStore.mu.Unlock()
	for _, id := range cut {
		tracker.stopUser(id, "Your Silo admin stopped sharing "+set.Name+" with you.")
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// streamRoot is the proxy token of a play link, or "" for a direct link.
func streamRoot(link string) string {
	if !strings.HasPrefix(link, "p/") {
		return ""
	}
	tok := strings.TrimPrefix(link, "p/")
	if i := strings.IndexByte(tok, '.'); i >= 0 {
		tok = tok[:i]
	}
	return tok
}

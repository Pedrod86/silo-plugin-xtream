// Package web serves the Xtream page, its JSON API, the stream proxy and
// M3U playlists.
package web

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"silo-plugin-xtream/xtream"
)

//go:embed index.html
var indexHTML []byte

//go:embed hls.light.min.js
var hlsJS []byte

//go:embed providers.js
var providersJS []byte

// Prefix is the path segment every route lives under.
const Prefix = "/xtream"

// Settings come from the plugin's admin settings.
type Settings struct {
	// Name is what the page calls the service.
	Name string
	// Access is "admins" or "everyone".
	Access string
	// Links is who sees direct stream links (VLC, copy, M3U): "admins",
	// "everyone" or "off". Direct links contain the password.
	Links string
	// Playback is "proxy" (through Silo) or "direct" (browser to server).
	Playback string
	// Hide lists words; categories whose name contains one are hidden.
	Hide []string
	// ConfigErr is set when the server details are missing or wrong.
	ConfigErr error
}

// Handler serves everything under Prefix. Both funcs are read per request
// so a reconfigured plugin takes effect immediately.
type Handler struct {
	Client   func() *xtream.Client
	Settings func() Settings
	Sealer   *Sealer
	Proxy    *Proxy
	// Store keeps channel edits on the Silo server; nil when unavailable.
	Store Store
}

const (
	headerUserID   = "X-Silo-User-Id"
	headerUserRole = "X-Silo-User-Role"
	headerUserName = "X-Silo-User-Name"
	headerProfile  = "X-Silo-Profile-Name"
)

// viewer is the signed-in person a request comes from. id is 0 on hosts
// that don't say who it is.
type viewer struct {
	admin         bool
	id            int
	name, profile string
}

func viewerOf(r *http.Request) viewer {
	id, _ := strconv.Atoi(strings.TrimSpace(r.Header.Get(headerUserID)))
	if id <= 0 {
		// Hosts that predate viewer headers only reach this route for
		// signed-in users (access: authenticated); treat them as the owner.
		return viewer{admin: true}
	}
	return viewer{
		admin:   strings.EqualFold(r.Header.Get(headerUserRole), "admin"),
		id:      id,
		name:    strings.TrimSpace(r.Header.Get(headerUserName)),
		profile: strings.TrimSpace(r.Header.Get(headerProfile)),
	}
}

func (v viewer) label() string {
	if v.name != "" {
		return v.name
	}
	if v.profile != "" {
		return v.profile
	}
	return "User " + strconv.Itoa(v.id)
}

func (s Settings) canLink(v viewer) bool {
	switch s.Links {
	case "everyone":
		return true
	case "off":
		return false
	}
	return v.admin
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if i := strings.Index(p, Prefix); i >= 0 {
		p = p[i+len(Prefix):]
	}
	p = "/" + strings.Trim(p, "/")
	set := h.Settings()
	v := viewerOf(r)
	h.startPanel()
	pol := h.policyFor(r.Context(), v, set)
	if !pol.allowed {
		msg := "This page is only available to Silo admins."
		if pol.expired {
			msg = "Your access to " + set.Name + " ended on " + time.Unix(pol.expires, 0).UTC().Format("2 Jan 2006") + ". Ask your Silo admin to renew it."
		} else if pol.mode == "chosen" {
			msg = "Ask your Silo admin to share " + set.Name + " with you."
		}
		if p == "/" || p == "/index.html" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<!doctype html><meta charset="utf-8"><title>IPTV</title><body style="font:16px system-ui;background:#0b0f1a;color:#dfe6f5;display:grid;place-items:center;height:100vh;margin:0"><p>`+msg+`</p>`)
			return
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": msg})
		return
	}
	// People with a stream limit always play through Silo, where the limit
	// is counted, and never get direct links that would skip it.
	if pol.limited() && !v.admin {
		set.Playback = "proxy"
		set.Links = "off"
	}
	if r.Method == http.MethodPost && p == "/api/edits" {
		h.editsPost(w, r, v)
		return
	}
	if r.Method == http.MethodPost && p == "/api/recents" {
		h.recentsPost(w, r, v)
		return
	}
	if r.Method == http.MethodPost && p == "/api/sharing" {
		h.sharingPost(w, r, v, set)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 100*time.Second)
	defer cancel()
	r = r.WithContext(ctx)

	switch {
	case p == "/" || p == "/index.html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(indexHTML)
		return
	case p == "/providers.js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write(providersJS)
		return
	case p == "/hls.js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=604800")
		_, _ = w.Write(hlsJS)
		return
	case p == "/healthz":
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return
	case strings.HasPrefix(p, "/p/"):
		tok := strings.TrimPrefix(p, "/p/")
		if msg := tracker.touch(v, streamRoot("p/"+tok), pol.perUser, pol.total); msg != "" {
			writeJSON(w, http.StatusConflict, map[string]string{"error": msg})
			return
		}
		h.Proxy.ServeToken(w, r, tok)
		return
	case p == "/api/sharing":
		h.sharingGet(w, r, v, set)
		return
	case p == "/api/history":
		h.historyGet(w, r, v)
		return
	}

	c := h.Client()
	if p == "/api/recents" {
		h.recentsGet(w, r, c, v)
		return
	}
	if p == "/api/state" {
		h.state(w, r, c, v, set)
		return
	}
	if c == nil {
		msg := "add your Xtream server URL, username and password in the plugin settings"
		if set.ConfigErr != nil {
			msg = set.ConfigErr.Error()
		}
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": msg})
		return
	}
	switch p {
	case "/api/categories":
		h.categories(w, r, c, set)
	case "/api/list":
		h.list(w, r, c, set)
	case "/api/series":
		h.series(w, r, c)
	case "/api/movie":
		h.movie(w, r, c)
	case "/api/epg":
		h.epg(w, r, c)
	case "/api/guide":
		h.guide(w, r, c)
	case "/api/edits":
		h.editsGet(w, r, c, set)
	case "/api/edit-channels":
		h.editChannels(w, r, c)
	case "/api/match":
		h.match(w, r, c, set)
	case "/api/play":
		h.play(w, r, c, v, set, pol)
	case "/playlist.m3u":
		h.playlist(w, r, c, v, set)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

func (h *Handler) state(w http.ResponseWriter, r *http.Request, c *xtream.Client, v viewer, set Settings) {
	out := map[string]any{
		"name":       set.Name,
		"configured": c != nil,
		"can_link":   set.canLink(v),
		"playback":   set.Playback,
		"admin":      v.admin,
	}
	if pol := h.policyFor(r.Context(), v, set); !v.admin {
		if pol.perUser > 0 {
			out["stream_limit"] = pol.perUser
		}
		if pol.expires > 0 {
			out["expires"] = pol.expires
		}
	}
	if c == nil {
		msg := xtream.ErrNotConfigured.Error()
		if set.ConfigErr != nil {
			msg = set.ConfigErr.Error()
		}
		out["error"] = msg
		writeJSON(w, http.StatusOK, out)
		return
	}
	fresh := r.URL.Query().Get("fresh") == "1"
	if fresh {
		c.Forget()
		cache.mu.Lock()
		cache.lists = map[xtream.Kind]cachedItems{}
		cache.mu.Unlock()
	}
	acc, err := c.Account(r.Context(), fresh)
	out["account"] = acc
	out["hls"] = acc.HLS()
	if err != nil {
		out["error"] = err.Error()
	}
	writeJSON(w, http.StatusOK, out)
}

func hidden(set Settings, name string) bool {
	n := strings.ToLower(name)
	for _, w := range set.Hide {
		if w != "" && strings.Contains(n, w) {
			return true
		}
	}
	return false
}

func kindOf(w http.ResponseWriter, r *http.Request) (xtream.Kind, bool) {
	k, ok := xtream.ParseKind(r.URL.Query().Get("type"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "type must be live, movie or series"})
	}
	return k, ok
}

type catOut struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Count int    `json:"count"`
}

func (h *Handler) categories(w http.ResponseWriter, r *http.Request, c *xtream.Client, set Settings) {
	k, ok := kindOf(w, r)
	if !ok {
		return
	}
	groups, err := h.groups(r.Context(), c, k, set, false)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	out := make([]catOut, 0, len(groups))
	for _, g := range groups {
		out = append(out, catOut{ID: g.ID, Name: g.Name, Count: g.Count})
	}
	writeJSON(w, http.StatusOK, map[string]any{"categories": out})
}

// item is the common shape of a channel, movie or show in lists.
type item struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Icon        string `json:"icon,omitempty"`
	Num         int64  `json:"num,omitempty"`
	Rating      string `json:"rating,omitempty"`
	Ext         string `json:"ext,omitempty"`
	Year        string `json:"year,omitempty"`
	Archive     bool   `json:"archive,omitempty"`
	Added       int64  `json:"added,omitempty"`
	archiveDays int
	cat         string
	rawIcon     string
	epg         string
	lower       string
}

// itemCache keeps the converted lists so searching 30,000 channels
// doesn't rebuild them on every keystroke.
type itemCache struct {
	mu    sync.Mutex
	c     *xtream.Client
	lists map[xtream.Kind]cachedItems
}

type cachedItems struct {
	items []item
	at    time.Time
}

var cache itemCache

// items is the provider's list with the admin's channel edits applied:
// renamed, moved to other groups, hidden channels left out.
func (h *Handler) items(ctx context.Context, c *xtream.Client, k xtream.Kind) ([]item, error) {
	raw, err := h.rawItems(ctx, c, k)
	if err != nil {
		return nil, err
	}
	e, _ := h.edits(ctx, k)
	out, _ := e.apply(raw, false)
	return out, nil
}

// rawItems is the provider's list as it comes, cached for ten minutes.
func (h *Handler) rawItems(ctx context.Context, c *xtream.Client, k xtream.Kind) ([]item, error) {
	cache.mu.Lock()
	if cache.c != c {
		cache.c, cache.lists = c, map[xtream.Kind]cachedItems{}
	}
	if e, ok := cache.lists[k]; ok && time.Since(e.at) < 10*time.Minute {
		cache.mu.Unlock()
		return e.items, nil
	}
	cache.mu.Unlock()

	var out []item
	switch k {
	case xtream.Live:
		list, err := c.LiveStreams(ctx, false)
		if err != nil {
			return nil, err
		}
		out = make([]item, 0, len(list))
		for _, s := range list {
			if s.StreamID == 0 {
				continue
			}
			out = append(out, item{ID: strconv.FormatInt(int64(s.StreamID), 10), Name: string(s.Name), Num: int64(s.Num),
				Archive: s.TVArchive > 0, archiveDays: int(s.ArchiveDays), cat: string(s.CategoryID), rawIcon: string(s.Icon), epg: string(s.EPGChannelID)})
		}
	case xtream.Movie:
		list, err := c.VodStreams(ctx, false)
		if err != nil {
			return nil, err
		}
		out = make([]item, 0, len(list))
		for _, s := range list {
			if s.StreamID == 0 {
				continue
			}
			added, _ := strconv.ParseInt(string(s.Added), 10, 64)
			out = append(out, item{ID: strconv.FormatInt(int64(s.StreamID), 10), Name: string(s.Name), Num: int64(s.Num),
				Rating: rating(string(s.Rating)), Ext: string(s.Container), Added: added, cat: string(s.CategoryID), rawIcon: string(s.Icon)})
		}
	case xtream.Show:
		list, err := c.SeriesList(ctx, false)
		if err != nil {
			return nil, err
		}
		out = make([]item, 0, len(list))
		for _, s := range list {
			if s.SeriesID == 0 {
				continue
			}
			added, _ := strconv.ParseInt(string(s.LastModified), 10, 64)
			out = append(out, item{ID: strconv.FormatInt(int64(s.SeriesID), 10), Name: string(s.Name), Num: int64(s.Num),
				Rating: rating(string(s.Rating)), Year: s.Year(), Added: added, cat: string(s.CategoryID), rawIcon: string(s.Cover)})
		}
	}
	for i := range out {
		out[i].lower = strings.ToLower(out[i].Name)
	}
	cache.mu.Lock()
	if cache.c == c {
		cache.lists[k] = cachedItems{items: out, at: time.Now()}
	}
	cache.mu.Unlock()
	return out, nil
}

func rating(s string) string {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || f <= 0 {
		return ""
	}
	return strconv.FormatFloat(f, 'f', 1, 64)
}

func (h *Handler) icon(raw string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if raw == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(u.Path), "."))
	if len(ext) > 4 {
		ext = ""
	}
	return h.Sealer.ProxyPath(raw, ext)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request, c *xtream.Client, set Settings) {
	k, ok := kindOf(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	items, err := h.items(r.Context(), c, k)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	cats, _ := c.Categories(r.Context(), k, false)
	e, _ := h.edits(r.Context(), k)
	hiddenCats := map[string]bool{}
	catNames := map[string]string{}
	for _, cat := range cats {
		id := string(cat.ID)
		catNames[id] = e.groupName(id, string(cat.Name))
		if hidden(set, string(cat.Name)) || e.groupHidden(id) {
			hiddenCats[id] = true
		}
	}
	if e != nil {
		for _, n := range e.NewGroups {
			catNames[n.ID] = e.groupName(n.ID, n.Name)
			if e.groupHidden(n.ID) {
				hiddenCats[n.ID] = true
			}
		}
	}
	want := q.Get("category")
	ids := map[string]bool{}
	for _, id := range strings.Split(q.Get("ids"), ",") {
		if id = strings.TrimSpace(id); id != "" {
			ids[id] = true
		}
	}
	terms := strings.Fields(strings.ToLower(q.Get("q")))
	matched := make([]item, 0, 64)
	for _, it := range items {
		if hiddenCats[it.cat] || (len(set.Hide) > 0 && hidden(set, it.Name)) {
			continue
		}
		if len(ids) > 0 {
			if !ids[it.ID] {
				continue
			}
		} else if want != "" && want != "all" && it.cat != want {
			continue
		}
		ok := true
		for _, t := range terms {
			if !strings.Contains(it.lower, t) {
				ok = false
				break
			}
		}
		if ok {
			matched = append(matched, it)
		}
	}
	switch q.Get("sort") {
	case "", "default":
		// The admin's order for this group, from the channel editor.
		if want != "" && want != "all" && len(ids) == 0 {
			matched = e.ordered(want, matched)
		}
	case "name":
		sort.SliceStable(matched, func(i, j int) bool { return matched[i].lower < matched[j].lower })
	case "added":
		sort.SliceStable(matched, func(i, j int) bool { return matched[i].Added > matched[j].Added })
	case "rating":
		sort.SliceStable(matched, func(i, j int) bool { return ratingNum(matched[i].Rating) > ratingNum(matched[j].Rating) })
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 300 {
		limit = 120
	}
	if offset < 0 || offset > len(matched) {
		offset = len(matched)
	}
	page := matched[offset:min(len(matched), offset+limit)]
	out := make([]map[string]any, 0, len(page))
	for _, it := range page {
		m := map[string]any{"id": it.ID, "name": it.Name}
		if ic := h.icon(it.rawIcon); ic != "" {
			m["icon"] = ic
		}
		if it.Num > 0 {
			m["num"] = it.Num
		}
		if it.Rating != "" {
			m["rating"] = it.Rating
		}
		if it.Ext != "" {
			m["ext"] = it.Ext
		}
		if it.Year != "" {
			m["year"] = it.Year
		}
		if it.Archive {
			m["archive"] = true
		}
		if len(terms) > 0 || want == "all" || len(ids) > 0 {
			m["category"] = catNames[it.cat]
		}
		out = append(out, m)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out, "total": len(matched), "offset": offset})
}

func ratingNum(s string) float64 {
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

func idParam(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return 0, false
	}
	return id, true
}

func (h *Handler) series(w http.ResponseWriter, r *http.Request, c *xtream.Client) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	info, err := c.SeriesInfo(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	info.Cover = h.icon(info.Cover)
	info.Backdrop = h.icon(info.Backdrop)
	seasons := make([]xtream.SeasonOut, len(info.Seasons))
	for i, s := range info.Seasons {
		eps := make([]xtream.EpisodeOut, len(s.Episodes))
		for j, e := range s.Episodes {
			e.Image = h.icon(e.Image)
			eps[j] = e
		}
		s.Episodes = eps
		seasons[i] = s
	}
	info.Seasons = seasons
	writeJSON(w, http.StatusOK, info)
}

func (h *Handler) movie(w http.ResponseWriter, r *http.Request, c *xtream.Client) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	info, err := c.MovieInfo(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	info.Cover = h.icon(info.Cover)
	info.Backdrop = h.icon(info.Backdrop)
	writeJSON(w, http.StatusOK, info)
}

// epg returns now/next for up to 60 channels at once.
func (h *Handler) epg(w http.ResponseWriter, r *http.Request, c *xtream.Client) {
	var ids []int64
	for _, s := range strings.Split(r.URL.Query().Get("ids"), ",") {
		if id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil && id > 0 {
			ids = append(ids, id)
		}
		if len(ids) >= 60 {
			break
		}
	}
	out := make(map[string][]xtream.Programme, len(ids))
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 6)
	for _, id := range ids {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			progs, err := c.ShortEPG(r.Context(), id)
			if err != nil || len(progs) == 0 {
				return
			}
			if len(progs) > 3 {
				progs = progs[:3]
			}
			mu.Lock()
			out[strconv.FormatInt(id, 10)] = progs
			mu.Unlock()
		}(id)
	}
	wg.Wait()
	// Which of these channels keep catch-up, so the app can mark them.
	archive := []string{}
	if items, err := h.items(r.Context(), c, xtream.Live); err == nil {
		want := make(map[string]bool, len(ids))
		for _, id := range ids {
			want[strconv.FormatInt(id, 10)] = true
		}
		for _, it := range items {
			if it.Archive && want[it.ID] {
				archive = append(archive, it.ID)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"epg": out, "archive": archive, "now": time.Now().Unix()})
}

// guide returns each channel's programmes between now-past and now+ahead
// hours, for the TV guide grid. Past programmes carry archive=true when the
// channel keeps catch-up for them.
func (h *Handler) guide(w http.ResponseWriter, r *http.Request, c *xtream.Client) {
	q := r.URL.Query()
	past, _ := strconv.Atoi(q.Get("past"))
	ahead, _ := strconv.Atoi(q.Get("ahead"))
	if past < 0 || past > 24*14 {
		past = 0
	}
	if ahead <= 0 || ahead > 48 {
		ahead = 6
	}
	archive := map[string]int{}
	if items, err := h.items(r.Context(), c, xtream.Live); err == nil {
		for _, it := range items {
			if it.Archive {
				archive[it.ID] = it.archiveDays
			}
		}
	}
	var ids []int64
	for _, s := range strings.Split(q.Get("ids"), ",") {
		if id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil && id > 0 {
			ids = append(ids, id)
		}
		if len(ids) >= 40 {
			break
		}
	}
	now := time.Now().Unix()
	from, to := now-int64(past)*3600, now+int64(ahead)*3600
	out := make(map[string][]xtream.Programme, len(ids))
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 6)
	for _, id := range ids {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			key := strconv.FormatInt(id, 10)
			progs, err := c.FullEPG(r.Context(), id)
			if err != nil || len(progs) == 0 {
				// Some panels don't offer the full table: fall back to now/next.
				progs, err = c.ShortEPG(r.Context(), id)
				if err != nil {
					return
				}
			}
			days, hasArchive := archive[key]
			if days <= 0 {
				days = 7
			}
			oldest := now - int64(days)*86400
			var keep []xtream.Programme
			for _, p := range progs {
				if p.Stop <= from || p.Start >= to {
					continue
				}
				// Catch-up exists only for finished programmes on channels
				// that record, within the archive window.
				p.Archive = hasArchive && p.Stop <= now && p.Start >= oldest
				keep = append(keep, p)
			}
			mu.Lock()
			out[key] = keep
			mu.Unlock()
		}(id)
	}
	wg.Wait()
	archived := map[string]int{}
	for _, id := range ids {
		key := strconv.FormatInt(id, 10)
		if d, ok := archive[key]; ok {
			if d <= 0 {
				d = 7
			}
			archived[key] = d
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"guide": out, "archive_days": archived, "now": now})
}

// browserFriendly reports whether a browser is likely to play a container.
func browserFriendly(ext string) bool {
	switch strings.ToLower(ext) {
	case "mp4", "m4v", "webm", "mov":
		return true
	}
	return false
}

// play returns what the player should load for a channel, movie or episode.
func (h *Handler) play(w http.ResponseWriter, r *http.Request, c *xtream.Client, v viewer, set Settings, pol policy) {
	q := r.URL.Query()
	typ := q.Get("type")
	id := strings.TrimSpace(q.Get("id"))
	ext := strings.Trim(strings.ToLower(q.Get("ext")), ". ")
	if len(ext) > 5 {
		ext = ""
	}
	out := map[string]any{}
	switch typ {
	case "live":
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil || n <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
			return
		}
		hlsURL := c.LiveURL(n, "m3u8")
		if set.Playback == "direct" {
			out["hls"] = hlsURL
			out["direct"] = true
		} else {
			out["hls"] = h.Sealer.ProxyPath(hlsURL, "m3u8")
		}
		if set.canLink(v) {
			out["link"] = c.LiveURL(n, "ts")
			out["link_hls"] = hlsURL
			out["user_agent"] = c.UserAgent()
		}
		// The channel logo (through the proxy), for Omniplay's recently watched row.
		if items, err := h.items(r.Context(), c, xtream.Live); err == nil {
			for _, it := range items {
				if it.ID == id {
					if ic := h.icon(it.rawIcon); ic != "" {
						out["icon"] = ic
					}
					out["name"] = it.Name
					break
				}
			}
		}
	case "catchup":
		n, err := strconv.ParseInt(id, 10, 64)
		start, err2 := strconv.ParseInt(q.Get("start"), 10, 64)
		stop, err3 := strconv.ParseInt(q.Get("stop"), 10, 64)
		if err != nil || err2 != nil || err3 != nil || n <= 0 || stop <= start || start > time.Now().Unix() {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad catch-up request"})
			return
		}
		minutes := int((stop-start+59)/60) + 1
		if minutes > 600 {
			minutes = 600
		}
		tz := ""
		if acc, err := c.Account(r.Context(), false); err == nil {
			tz = acc.Timezone
		}
		t := time.Unix(start, 0)
		hlsURL := c.CatchupURL(n, t, minutes, tz, "m3u8")
		tsURL := c.CatchupURL(n, t, minutes, tz, "ts")
		if set.Playback == "direct" {
			out["hls"] = hlsURL
			out["direct"] = true
		} else {
			out["hls"] = h.Sealer.ProxyPath(hlsURL, "m3u8")
		}
		out["catchup"] = true
		if set.canLink(v) {
			out["link"] = tsURL
			out["link_hls"] = hlsURL
			out["user_agent"] = c.UserAgent()
		}
	case "movie", "episode":
		var raw string
		if typ == "movie" {
			n, err := strconv.ParseInt(id, 10, 64)
			if err != nil || n <= 0 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
				return
			}
			raw = c.MovieURL(n, ext)
		} else {
			if id == "" || strings.ContainsAny(id, "/?#") {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
				return
			}
			raw = c.EpisodeURL(id, ext)
		}
		if ext == "" {
			ext = "mp4"
		}
		if set.Playback == "direct" {
			out["file"] = raw
			out["direct"] = true
		} else {
			out["file"] = h.Sealer.ProxyPath(raw, ext)
		}
		out["browser_friendly"] = browserFriendly(ext)
		out["ext"] = ext
		if set.canLink(v) {
			out["link"] = raw
			out["user_agent"] = c.UserAgent()
		}
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "type must be live, catchup, movie or episode"})
		return
	}
	// A lookup for VLC/copy links only: no stream starts.
	if q.Get("links") == "1" {
		delete(out, "hls")
		delete(out, "file")
		writeJSON(w, http.StatusOK, out)
		return
	}
	// Count the stream against the person's limit (direct links can't be).
	link, _ := out["hls"].(string)
	if link == "" {
		link, _ = out["file"].(string)
	}
	if root := streamRoot(link); root != "" {
		title := strings.TrimSpace(q.Get("title"))
		if n, _ := out["name"].(string); n != "" {
			title = n
		}
		if title == "" {
			title = map[string]string{"live": "Live channel", "catchup": "Catch-up", "movie": "Movie", "episode": "Episode"}[typ]
		}
		if typ == "catchup" {
			title += " (catch-up)"
		}
		if len([]rune(title)) > 120 {
			title = string([]rune(title)[:120])
		}
		if err := tracker.start(v, root, title, typ, pol.perUser, pol.total); err != nil {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// playlist writes an M3U for VLC, Kodi, TiviMate and other players. The
// links carry the account's password, so only viewers allowed to see links
// get it.
func (h *Handler) playlist(w http.ResponseWriter, r *http.Request, c *xtream.Client, v viewer, set Settings) {
	if !set.canLink(v) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "playlist downloads are turned off for your account"})
		return
	}
	q := r.URL.Query()
	k, ok := kindOf(w, r)
	if !ok {
		return
	}
	if k == xtream.Show {
		h.seriesPlaylist(w, r, c)
		return
	}
	items, err := h.items(r.Context(), c, k)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	// Groups as the channel editor left them: renamed, hidden, new ones, in order.
	groups, _ := h.groups(r.Context(), c, k, set, true)
	names := map[string]string{}
	for _, g := range groups {
		if g.Hidden {
			names[g.ID] = "\x00"
			continue
		}
		names[g.ID] = g.Name
	}
	cats, _ := c.Categories(r.Context(), k, false)
	for _, cat := range cats {
		if _, ok := names[string(cat.ID)]; !ok {
			names[string(cat.ID)] = "\x00" // hidden by the plugin's settings
		}
	}
	if e, _ := h.edits(r.Context(), k); e != nil {
		pos := map[string]int{}
		for i, g := range groups {
			pos[g.ID] = i
		}
		byGroup := map[string][]item{}
		for _, it := range items {
			byGroup[it.cat] = append(byGroup[it.cat], it)
		}
		sorted := make([]item, 0, len(items))
		for _, g := range groups {
			sorted = append(sorted, e.ordered(g.ID, byGroup[g.ID])...)
		}
		items = sorted
	}
	want := q.Get("category")
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	n := 0
	for _, it := range items {
		if (want != "" && want != "all" && it.cat != want) || names[it.cat] == "\x00" {
			continue
		}
		id, _ := strconv.ParseInt(it.ID, 10, 64)
		link := c.LiveURL(id, "ts")
		if k == xtream.Movie {
			link = c.MovieURL(id, it.Ext)
		}
		fmt.Fprintf(&b, "#EXTINF:-1 tvg-id=\"%s\" tvg-name=\"%s\" tvg-logo=\"%s\" group-title=\"%s\",%s\n%s\n",
			attr(it.epg), attr(it.Name), attr(it.rawIcon), attr(names[it.cat]), oneLine(it.Name), link)
		n++
	}
	if n == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "nothing to put in the playlist"})
		return
	}
	name := "iptv-" + string(k)
	if want != "" && want != "all" {
		name += "-" + safeFilename(names[want])
	}
	sendM3U(w, name, b.String())
}

func (h *Handler) seriesPlaylist(w http.ResponseWriter, r *http.Request, c *xtream.Client) {
	q := r.URL.Query()
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	info, err := c.SeriesInfo(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	only, _ := strconv.ParseInt(q.Get("season"), 10, 64)
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	n := 0
	for _, s := range info.Seasons {
		if q.Has("season") && s.Season != only {
			continue
		}
		for _, e := range s.Episodes {
			title := fmt.Sprintf("%s S%02dE%02d", info.Name, s.Season, e.Num)
			if e.Title != "" && !strings.Contains(e.Title, info.Name) {
				title += " " + e.Title
			} else if e.Title != "" {
				title = e.Title
			}
			fmt.Fprintf(&b, "#EXTINF:-1 group-title=\"%s\",%s\n%s\n", attr(info.Name), oneLine(title), c.EpisodeURL(e.ID, e.Container))
			n++
		}
	}
	if n == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no episodes"})
		return
	}
	sendM3U(w, safeFilename(info.Name), b.String())
}

func sendM3U(w http.ResponseWriter, name, body string) {
	if name == "" {
		name = "iptv"
	}
	w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.m3u"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, body)
}

func attr(s string) string { return strings.ReplaceAll(oneLine(s), `"`, "'") }

func oneLine(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
}

func safeFilename(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.', r == ' ':
			b.WriteRune(r)
		}
		if b.Len() >= 80 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

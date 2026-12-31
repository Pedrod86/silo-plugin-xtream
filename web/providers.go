package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"

	"silo-plugin-xtream/xtream"
)

const providersKey = "providers:v1"
const maxProvidersBytes = 240 << 10

type providerContextKey struct{}

func scopedKind(ctx context.Context, k xtream.Kind) xtream.Kind {
	if id, _ := ctx.Value(providerContextKey{}).(string); id != "" {
		return xtream.Kind(id + ":" + string(k))
	}
	return k
}
func scopedOwner(ctx context.Context, v viewer) string {
	if id, _ := ctx.Value(providerContextKey{}).(string); id != "" {
		return id + ":" + recentsOwner(v)
	}
	return recentsOwner(v)
}

type savedProvider struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Server    string `json:"server"`
	Username  string `json:"username"`
	Password  string `json:"password"`
	UserAgent string `json:"user_agent,omitempty"`
}
type providerInfo struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Configured bool   `json:"configured"`
	Server     string `json:"server,omitempty"`
	Username   string `json:"username,omitempty"`
	UserAgent  string `json:"user_agent,omitempty"`
}

// Providers owns extra subscriptions in the host's encrypted instance state.
// Existing settings remain the default provider; sharing applies to all providers.
type Providers struct {
	Default    *Handler
	Store      Store
	NewHandler func(*xtream.Client) *Handler
	mu         sync.Mutex
	loaded     bool
	saved      []savedProvider
	handlers   map[string]*Handler
}

func (p *Providers) load(ctx context.Context) error {
	if p.loaded {
		return nil
	}
	if p.Store == nil {
		return nil
	}
	raw, found, err := p.Store.Read(ctx, providersKey)
	if err != nil {
		return err
	}
	if found && len(raw) > 0 {
		if err := json.Unmarshal(raw, &p.saved); err != nil {
			return err
		}
	}
	p.handlers = make(map[string]*Handler)
	for _, s := range p.saved {
		c, err := xtream.New(xtream.Config{Server: s.Server, Username: s.Username, Password: s.Password, UserAgent: s.UserAgent}, nil)
		if err != nil {
			return err
		}
		p.handlers[s.ID] = p.NewHandler(c)
	}
	p.loaded = true
	return nil
}

func (p *Providers) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	route := r.URL.Path
	if i := strings.Index(route, Prefix); i >= 0 {
		route = route[i+len(Prefix):]
	}
	if route == "/api/providers" {
		p.manage(w, r)
		return
	}
	if strings.HasPrefix(route, "/provider/") {
		rest := strings.TrimPrefix(route, "/provider/")
		id, tail, _ := strings.Cut(rest, "/")
		p.mu.Lock()
		err := p.load(r.Context())
		h := p.handlers[id]
		p.mu.Unlock()
		if err != nil {
			writeJSON(w, 503, map[string]string{"error": "Silo couldn't load providers. Try again."})
			return
		}
		if h == nil {
			writeJSON(w, 404, map[string]string{"error": "This provider no longer exists. Open Xtream IPTV to choose another."})
			return
		}
		if r.Method == http.MethodPost && viewerOf(r).id <= 0 {
			writeJSON(w, 403, map[string]string{"error": "Silo must identify the signed-in viewer."})
			return
		}
		r = r.Clone(context.WithValue(r.Context(), providerContextKey{}, id))
		u := *r.URL
		u.Path = Prefix + "/" + tail
		r.URL = &u
		h.ServeHTTP(w, r)
		return
	}
	p.Default.ServeHTTP(w, r)
}

func (p *Providers) manage(w http.ResponseWriter, r *http.Request) {
	v := viewerOf(r)
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
		return
	}
	if r.Method == http.MethodPost {
		// Fail closed on hosts that cannot establish administrator identity.
		if !v.admin || v.id <= 0 {
			writeJSON(w, 403, map[string]string{"error": "Only a signed-in Silo administrator can manage providers."})
			return
		}
		typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if typ != "application/json" || r.Header.Get("X-Xtream-Providers") != "1" {
			writeJSON(w, 400, map[string]string{"error": "Use the Providers form to save changes."})
			return
		}
	} else if !p.Default.policyFor(r.Context(), v, p.Default.Settings()).allowed {
		writeJSON(w, 403, map[string]string{"error": "Ask your Silo administrator to share IPTV with you."})
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.load(r.Context()); err != nil {
		writeJSON(w, 503, map[string]string{"error": "Silo couldn't load providers. No changes were saved."})
		return
	}
	if r.Method == http.MethodGet {
		p.list(w, v)
		return
	}
	if p.Store == nil {
		writeJSON(w, 503, map[string]string{"error": "Update Silo to a version that supports encrypted plugin state."})
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxProvidersBytes+1))
	if err != nil || len(raw) > maxProvidersBytes {
		writeJSON(w, 413, map[string]string{"error": "Provider details are too large."})
		return
	}
	var in struct {
		savedProvider
		Delete bool `json:"delete"`
	}
	if json.Unmarshal(raw, &in) != nil {
		writeJSON(w, 400, map[string]string{"error": "Invalid provider details."})
		return
	}
	next := append([]savedProvider(nil), p.saved...)
	index := -1
	for i, s := range next {
		if s.ID == in.ID {
			index = i
			break
		}
	}
	if in.ID != "" && index < 0 {
		writeJSON(w, 404, map[string]string{"error": "Provider not found. Existing settings are managed in Admin → Plugins."})
		return
	}
	var handler *Handler
	if in.Delete {
		if index < 0 {
			writeJSON(w, 400, map[string]string{"error": "Choose a provider to remove."})
			return
		}
		next = append(next[:index], next[index+1:]...)
	} else {
		in.Name = strings.TrimSpace(in.Name)
		if in.Name == "" || len([]rune(in.Name)) > 80 {
			writeJSON(w, 400, map[string]string{"error": "Enter a provider name of up to 80 characters."})
			return
		}
		if index >= 0 && in.Password == "" {
			in.Password = next[index].Password
		}
		c, err := xtream.New(xtream.Config{Server: in.Server, Username: in.Username, Password: in.Password, UserAgent: in.UserAgent}, nil)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": "Enter a valid server URL, username and password, or a full provider playlist link."})
			return
		}
		// Normalize and remove passwords embedded in pasted playlist URLs.
		base, user, pass, _ := xtream.ParseServer(in.Server)
		in.Server = base
		in.Username = strings.TrimSpace(in.Username)
		if in.Username == "" {
			in.Username = user
		}
		if in.Password == "" {
			in.Password = pass
		}
		if index < 0 {
			id := make([]byte, 12)
			if _, err := rand.Read(id); err != nil {
				writeJSON(w, 500, map[string]string{"error": "Couldn't create the provider. Try again."})
				return
			}
			in.ID = hex.EncodeToString(id)
			next = append(next, in.savedProvider)
		} else {
			next[index] = in.savedProvider
		}
		handler = p.NewHandler(c)
	}
	encoded, err := json.Marshal(next)
	if err != nil || len(encoded) > maxProvidersBytes {
		writeJSON(w, 413, map[string]string{"error": "Provider storage is full. Remove an unused provider first."})
		return
	}
	if p.Store.Write(r.Context(), providersKey, encoded) != nil {
		writeJSON(w, 502, map[string]string{"error": "Silo didn't save the provider. Your previous providers are unchanged."})
		return
	}
	p.saved = next
	if in.Delete {
		delete(p.handlers, in.ID)
	} else {
		p.handlers[in.ID] = handler
	}
	writeJSON(w, 200, map[string]any{"ok": true, "id": in.ID})
}

func (p *Providers) list(w http.ResponseWriter, v viewer) {
	items := []providerInfo{{ID: "default", Name: "Existing provider", Configured: p.Default.Client() != nil}}
	for _, s := range p.saved {
		item := providerInfo{ID: s.ID, Name: s.Name, Configured: true}
		if v.admin && v.id > 0 {
			item.Server = s.Server
			item.Username = s.Username
			item.UserAgent = s.UserAgent
		}
		items = append(items, item)
	}
	writeJSON(w, 200, map[string]any{"providers": items, "admin": v.admin && v.id > 0, "storage": p.Store != nil})
}

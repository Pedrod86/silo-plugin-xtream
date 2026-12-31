package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"silo-plugin-xtream/xtream"
)

type providerTestStore struct {
	values map[string][]byte
	fail   bool
}

func (s *providerTestStore) Read(_ context.Context, k string) ([]byte, bool, error) {
	v, ok := s.values[k]
	return v, ok, nil
}
func (s *providerTestStore) Write(_ context.Context, k string, v []byte) error {
	if s.fail {
		return errors.New("unavailable")
	}
	s.values[k] = append([]byte(nil), v...)
	return nil
}
func providerRequest(p http.Handler, method, path, body, role string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, Prefix+path, strings.NewReader(body))
	r.Header.Set(headerUserID, "51")
	r.Header.Set(headerUserRole, role)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Xtream-Providers", "1")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	return w
}
func providerSetup(t *testing.T) (*Providers, *providerTestStore) {
	h, _, _ := setup(t, Settings{Access: "everyone", Name: "IPTV", Links: "off", Playback: "proxy"})
	s := &providerTestStore{values: map[string][]byte{}}
	p := &Providers{Default: h, Store: s, NewHandler: func(c *xtream.Client) *Handler {
		sealer := NewSealer()
		return &Handler{Client: func() *xtream.Client { return c }, Settings: h.Settings, Store: s, Sealer: sealer, Proxy: &Proxy{Sealer: sealer, Client: http.DefaultClient, UserAgent: c.UserAgent, Secrets: c.Secrets}}
	}}
	return p, s
}
func addProvider(t *testing.T, p *Providers, name, server string) string {
	w := providerRequest(p, "POST", "/api/providers", `{"name":"`+name+`","server":"`+server+`","username":"viewer","password":"private-password"}`, "admin")
	if w.Code != 200 {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.ID == "" {
		t.Fatal("missing provider id")
	}
	return out.ID
}
func TestMultipleProvidersPersistAndRoute(t *testing.T) {
	p, s := providerSetup(t)
	upstream := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("username") != "viewer" || r.URL.Query().Get("password") != "private-password" {
				t.Error("wrong provider credentials")
			}
			switch r.URL.Query().Get("action") {
			case "get_live_streams":
				w.Write([]byte(`[{"name":"` + name + `","stream_id":42,"category_id":"1"}]`))
			default:
				w.Write([]byte(`[]`))
			}
		}))
	}
	a, b := upstream("Alpha Channel"), upstream("Beta Channel")
	defer a.Close()
	defer b.Close()
	idA, idB := addProvider(t, p, "Alpha", a.URL), addProvider(t, p, "Beta", b.URL)
	for _, pair := range []struct{ id, name string }{{idA, "Alpha Channel"}, {idB, "Beta Channel"}, {idA, "Alpha Channel"}} {
		w := providerRequest(p, "GET", "/provider/"+pair.id+"/api/list?type=live&category=all", "", "user")
		if w.Code != 200 || !strings.Contains(w.Body.String(), pair.name) {
			t.Fatalf("wrong channels: %d %s", w.Code, w.Body)
		}
	}
	restarted := &Providers{Default: p.Default, Store: s, NewHandler: p.NewHandler}
	w := providerRequest(restarted, "GET", "/api/providers", "", "user")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Alpha") || !strings.Contains(w.Body.String(), "Beta") {
		t.Fatalf("providers not persisted: %s", w.Body)
	}
	if strings.Contains(w.Body.String(), "private-password") || strings.Contains(w.Body.String(), "viewer") || strings.Contains(w.Body.String(), a.URL) {
		t.Fatal("provider credentials exposed to user")
	}
	w = providerRequest(p, "GET", "/api/providers", "", "admin")
	if strings.Contains(w.Body.String(), "private-password") {
		t.Fatal("saved password returned to admin")
	}
}
func TestProviderManagementRequiresAdminAndPreservesDataOnFailure(t *testing.T) {
	p, s := providerSetup(t)
	id := addProvider(t, p, "First", "https://provider.example")
	w := providerRequest(p, "POST", "/api/providers", `{"id":"`+id+`","delete":true}`, "user")
	if w.Code != 403 {
		t.Fatalf("user management: %d", w.Code)
	}
	r := httptest.NewRequest("POST", Prefix+"/api/providers", strings.NewReader(`{}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Xtream-Providers", "1")
	w = httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("unknown viewer may manage providers")
	}
	s.fail = true
	w = providerRequest(p, "POST", "/api/providers", `{"id":"`+id+`","delete":true}`, "admin")
	if w.Code != 502 || len(p.saved) != 1 {
		t.Fatal("failed save lost provider")
	}
	s.fail = false
	w = providerRequest(p, "POST", "/api/providers", `{"id":"`+id+`","name":"Renamed","server":"https://provider.example","username":"viewer","password":""}`, "admin")
	if w.Code != 200 || p.saved[0].Password != "private-password" {
		t.Fatal("blank edit lost password")
	}
	w = providerRequest(p, "POST", "/api/providers", `{"id":"`+id+`","delete":true}`, "admin")
	if w.Code != 200 {
		t.Fatal("delete failed")
	}
	w = providerRequest(p, "GET", "/provider/"+id+"/api/state", "", "user")
	if w.Code != 404 {
		t.Fatal("deleted provider still accessible")
	}
}
func TestProviderSharingAndSeparateEdits(t *testing.T) {
	p, _ := providerSetup(t)
	a, b := addProvider(t, p, "First", "https://one.example"), addProvider(t, p, "Second", "https://two.example")
	w := providerRequest(p, "POST", "/provider/"+a+"/api/edits?type=live", `{"channels":{"42":{"name":"Only First"}}}`, "admin")
	if w.Code != 200 {
		t.Fatalf("save edits: %s", w.Body)
	}
	ca := context.WithValue(context.Background(), providerContextKey{}, a)
	cb := context.WithValue(context.Background(), providerContextKey{}, b)
	ea, _ := p.handlers[a].edits(ca, xtream.Live)
	eb, _ := p.handlers[b].edits(cb, xtream.Live)
	if ea == nil || ea.Channels["42"].Name != "Only First" || eb != nil {
		t.Fatal("provider channel edits mixed")
	}
	if scopedOwner(ca, viewer{id: 51}) == scopedOwner(cb, viewer{id: 51}) {
		t.Fatal("provider recents owners mixed")
	}
	shareStore.mu.Lock()
	shareStore.loaded = true
	shareStore.data = Sharing{Mode: "admins", Users: map[string]*ShareUser{}}
	shareStore.mu.Unlock()
	defer func() { shareStore.mu.Lock(); shareStore.data = Sharing{}; shareStore.mu.Unlock() }()
	w = providerRequest(p, "GET", "/provider/"+a+"/api/state", "", "user")
	if w.Code != 403 {
		t.Fatal("new provider bypasses sharing")
	}
	w = providerRequest(p, "GET", "/api/providers", "", "user")
	if w.Code != 403 {
		t.Fatal("provider list bypasses sharing")
	}
}

func TestAdditionalProviderPlaybackUsesItsProxy(t *testing.T) {
	p, _ := providerSetup(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/live/viewer/private-password/42.m3u8" {
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			w.Write([]byte("#EXTM3U\n#EXTINF:6,\nsegment.ts\n"))
			return
		}
		if r.URL.Query().Get("action") == "" {
			w.Write([]byte(`{"user_info":{"username":"viewer","auth":1,"status":"Active","allowed_output_formats":["m3u8"]}}`))
			return
		}
		w.Write([]byte(`[]`))
	}))
	defer upstream.Close()
	id := addProvider(t, p, "Playback", upstream.URL)
	w := providerRequest(p, "GET", "/provider/"+id+"/api/play?type=live&id=42", "", "user")
	var out struct {
		HLS string `json:"hls"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 || !strings.HasPrefix(out.HLS, "p/") || strings.Contains(w.Body.String(), "private-password") {
		t.Fatalf("play: %d %s", w.Code, w.Body)
	}
	w = providerRequest(p, "GET", "/provider/"+id+"/"+out.HLS, "", "user")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "#EXTM3U") || strings.Contains(w.Body.String(), "private-password") {
		t.Fatalf("proxy: %d %s", w.Code, w.Body)
	}
}

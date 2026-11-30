package web

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"silo-plugin-xtream/xtream"
)

const pass = "s3cret"

// fakeServer imitates an Xtream panel: the API, a live channel that
// redirects to a tokenised HLS master playlist, and a movie file that
// supports ranges.
func fakeServer(t *testing.T, logins *int32) *httptest.Server {
	movie := make([]byte, 7<<20)
	for i := range movie {
		movie[i] = byte(i % 251)
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/player_api.php":
			switch r.URL.Query().Get("action") {
			case "":
				_, _ = w.Write([]byte(`{"user_info":{"username":"u","auth":1,"status":"Active","allowed_output_formats":["m3u8","ts"]}}`))
			case "get_live_categories":
				_, _ = w.Write([]byte(`[{"category_id":"1","category_name":"UK"},{"category_id":"2","category_name":"XXX Adult"}]`))
			case "get_live_streams":
				_, _ = w.Write([]byte(`[{"num":1,"name":"BBC One","stream_id":10,"stream_icon":"http://img.example/bbc.png","category_id":"1"},
				  {"num":2,"name":"ITV1","stream_id":11,"category_id":"1"},{"num":3,"name":"Hidden","stream_id":12,"category_id":"2"}]`))
			default:
				_, _ = w.Write([]byte(`[]`))
			}
		case r.URL.Path == "/live/u/"+pass+"/10.m3u8":
			atomic.AddInt32(logins, 1)
			http.Redirect(w, r, "/hls/tok123/master.m3u8", http.StatusFound)
		case r.URL.Path == "/hls/tok123/master.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\nlow/index.m3u8\n")
		case r.URL.Path == "/hls/tok123/low/index.m3u8":
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXT-X-KEY:METHOD=AES-128,URI=\"/keys/k1\"\n#EXTINF:6.0,\nseg1.ts\n#EXTINF:6.0,\n"+srv.URL+"/hls/tok123/low/seg2.ts?x=1\n")
		case strings.HasPrefix(r.URL.Path, "/hls/tok123/low/seg"):
			w.Header().Set("Content-Type", "video/mp2t")
			fmt.Fprint(w, "TSDATA:"+r.URL.Path)
		case r.URL.Path == "/movie/u/"+pass+"/50.mp4":
			http.ServeContent(w, r, "m.mp4", time.Time{}, strings.NewReader(string(movie)))
		default:
			http.NotFound(w, r)
		}
	}))
	return srv
}

func setup(t *testing.T, set Settings) (*Handler, *httptest.Server, *int32) {
	var logins int32
	srv := fakeServer(t, &logins)
	t.Cleanup(srv.Close)
	c, err := xtream.New(xtream.Config{Server: srv.URL, Username: "u", Password: pass}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	s := NewSealer()
	if set.Access == "" {
		set.Access = "admins"
	}
	h := &Handler{
		Client:   func() *xtream.Client { return c },
		Settings: func() Settings { return set },
		Sealer:   s,
		Proxy:    &Proxy{Sealer: s, Client: srv.Client(), UserAgent: func() string { return "test" }, Secrets: c.Secrets},
	}
	return h, srv, &logins
}

func get(h http.Handler, path string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/api/v2/plugin-content/plugins/7/xtream"+path, nil)
	r.Header.Set("X-Silo-User-Id", "1")
	r.Header.Set("X-Silo-User-Role", "admin")
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestListHidesCategoriesAndPassword(t *testing.T) {
	h, _, _ := setup(t, Settings{Hide: []string{"adult"}, Links: "admins"})
	w := get(h, "/api/categories?type=live", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), "Adult") || !strings.Contains(w.Body.String(), `"count":2`) {
		t.Fatalf("categories %d %s", w.Code, w.Body)
	}
	w = get(h, "/api/list?type=live&category=all&q=bbc", nil)
	var res struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if res.Total != 1 || res.Items[0]["name"] != "BBC One" || !strings.HasPrefix(res.Items[0]["icon"].(string), "p/") {
		t.Fatalf("list %s", w.Body)
	}
	w = get(h, "/api/list?type=live&category=all", nil)
	if strings.Contains(w.Body.String(), "Hidden") {
		t.Error("hidden category leaked")
	}
	for _, p := range []string{"/api/list?type=live&category=all", "/api/state"} {
		if b := get(h, p, nil).Body.String(); strings.Contains(b, pass) {
			t.Errorf("%s leaks the password: %s", p, b)
		}
	}
}

func TestLiveHLSProxy(t *testing.T) {
	h, _, logins := setup(t, Settings{Links: "off"})
	w := get(h, "/api/play?type=live&id=10", nil)
	var play map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &play)
	if w.Code != 200 || play["link"] != nil || strings.Contains(w.Body.String(), pass) {
		t.Fatalf("play %d %s", w.Code, w.Body)
	}
	master := get(h, "/"+play["hls"].(string), nil)
	if master.Code != 200 || !strings.Contains(master.Body.String(), "#EXT-X-STREAM-INF") || strings.Contains(master.Body.String(), "tok123") {
		t.Fatalf("master %d %s", master.Code, master.Body)
	}
	variantTok := lastLine(master.Body.String())
	if !strings.HasSuffix(variantTok, ".m3u8") || strings.Contains(variantTok, "/") {
		t.Fatalf("variant uri %q", variantTok)
	}
	variant := get(h, "/p/"+variantTok, nil)
	body := variant.Body.String()
	if variant.Code != 200 || !strings.Contains(body, `#EXT-X-KEY:METHOD=AES-128,URI="`) || strings.Contains(body, "seg1") || strings.Contains(body, "/keys/") {
		t.Fatalf("variant %d %s", variant.Code, body)
	}
	seg := get(h, "/p/"+lastLine(body), nil)
	if seg.Code != 200 || seg.Body.String() != "TSDATA:/hls/tok123/low/seg2.ts" || seg.Header().Get("Content-Type") != "video/mp2t" {
		t.Fatalf("segment %d %q %s", seg.Code, seg.Body, seg.Header())
	}
	// Refreshing the master playlist reuses the redirect instead of logging in again.
	get(h, "/"+play["hls"].(string), nil)
	if n := atomic.LoadInt32(logins); n != 1 {
		t.Errorf("logins = %d, want 1", n)
	}
	if w := get(h, "/p/bogus.ts", nil); w.Code != 404 {
		t.Errorf("bogus token: %d", w.Code)
	}
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

func TestMovieRanges(t *testing.T) {
	h, _, _ := setup(t, Settings{Links: "admins"})
	w := get(h, "/api/play?type=movie&id=50&ext=mp4", nil)
	var play map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &play)
	if play["link"] == nil || play["browser_friendly"] != true {
		t.Fatalf("play %s", w.Body)
	}
	file := "/" + play["file"].(string)
	r := get(h, file, map[string]string{"Range": "bytes=0-"})
	if r.Code != 206 || r.Body.Len() != ChunkSize || r.Header().Get("Content-Range") != fmt.Sprintf("bytes 0-%d/%d", ChunkSize-1, 7<<20) {
		t.Fatalf("first range %d %d %s", r.Code, r.Body.Len(), r.Header())
	}
	r = get(h, file, map[string]string{"Range": "bytes=7000000-"})
	if r.Code != 206 || r.Body.Len() != (7<<20)-7000000 || r.Body.Bytes()[0] != byte(7000000%251) {
		t.Fatalf("tail range %d %d %s", r.Code, r.Body.Len(), r.Header())
	}
	r = get(h, file, nil) // no Range: treated as bytes=0-
	if r.Code != 206 || r.Body.Len() != ChunkSize {
		t.Fatalf("no range %d %d", r.Code, r.Body.Len())
	}
	r = get(h, file, map[string]string{"Range": "bytes=-1000"})
	if r.Code != 206 || r.Body.Len() != 1000 || !strings.HasPrefix(r.Header().Get("Content-Range"), "bytes "+strconv.Itoa((7<<20)-1000)+"-") {
		t.Fatalf("suffix range %d %d %s", r.Code, r.Body.Len(), r.Header())
	}
}

func TestAccessAndLinks(t *testing.T) {
	h, _, _ := setup(t, Settings{Access: "admins", Links: "admins"})
	user := map[string]string{"X-Silo-User-Role": "user", "X-Silo-User-Id": "2"}
	if w := get(h, "/api/list?type=live", user); w.Code != 403 {
		t.Errorf("non-admin got %d", w.Code)
	}
	if w := get(h, "/", user); w.Code != 403 {
		t.Errorf("non-admin page %d", w.Code)
	}
	h2, _, _ := setup(t, Settings{Access: "everyone", Links: "admins"})
	if w := get(h2, "/api/play?type=live&id=10", user); w.Code != 200 || strings.Contains(w.Body.String(), pass) {
		t.Errorf("everyone play %d %s", w.Code, w.Body)
	}
	if w := get(h2, "/playlist.m3u?type=live", user); w.Code != 403 {
		t.Errorf("user playlist %d", w.Code)
	}
	w := get(h2, "/playlist.m3u?type=live&category=1", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "/live/u/"+pass+"/10.ts") || !strings.Contains(w.Body.String(), `group-title="UK"`) {
		t.Errorf("admin playlist %d %s", w.Code, w.Body)
	}
	if w := get(h2, "/", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "<title>") {
		t.Errorf("page %d", w.Code)
	}
	if w := get(h2, "/hls.js", nil); w.Code != 200 || w.Body.Len() < 100000 {
		t.Errorf("hls.js %d", w.Code)
	}
}

func TestRewriteRelative(t *testing.T) {
	s := NewSealer()
	base, _ := url.Parse("http://a.example/x/y/index.m3u8?t=1")
	out := string(RewritePlaylist([]byte("#EXTM3U\r\n#EXT-X-MAP:URI=\"init.mp4\"\r\n#EXTINF:4,\r\n../z/1.m4s\r\n"), base, s))
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 || !strings.HasSuffix(lines[3], ".m4s") {
		t.Fatalf("out %q", out)
	}
	u, err := s.Open(strings.TrimSuffix(lines[3], ".m4s"))
	if err != nil || u != "http://a.example/x/z/1.m4s" {
		t.Fatalf("open %q %v", u, err)
	}
	if s.Seal("abc") != s.Seal("abc") {
		t.Error("tokens should be stable for caching")
	}
	_, _ = io.Discard.Write(nil)
}

package xtream

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseServer(t *testing.T) {
	cases := []struct{ in, base, user, pass string }{
		{"line.example.com:8080", "http://line.example.com:8080", "", ""},
		{"http://line.example.com:8080/", "http://line.example.com:8080", "", ""},
		{"https://x.tv/player_api.php?username=a&password=b", "https://x.tv", "a", "b"},
		{"http://x.tv:80/get.php?username=u1&password=p%2B1&type=m3u_plus", "http://x.tv:80", "u1", "p+1"},
	}
	for _, c := range cases {
		base, u, p, err := ParseServer(c.in)
		if err != nil || base != c.base || u != c.user || p != c.pass {
			t.Errorf("ParseServer(%q) = %q %q %q %v", c.in, base, u, p, err)
		}
	}
	if _, _, _, err := ParseServer("ftp://x"); err == nil {
		t.Error("ftp accepted")
	}
	if _, err := New(Config{Server: "http://x.tv"}, nil); err != ErrNotConfigured {
		t.Errorf("missing creds: %v", err)
	}
	c, err := New(Config{Server: "http://x.tv/get.php?username=me&password=pw"}, nil)
	if err != nil || c.user != "me" || c.pass != "pw" {
		t.Fatalf("creds from URL: %v", err)
	}
}

func TestFlexTypes(t *testing.T) {
	body := `[{"num":"7","name":"BBC One","stream_id":"101","stream_icon":null,"category_id":5,"tv_archive":"1","epg_channel_id":null},
	          {"num":8,"name":"ITV","stream_id":102.0,"stream_icon":"http://i/x.png","category_id":"5","tv_archive":0}]`
	list, err := decode[[]LiveStream]([]byte(body), "channel")
	if err != nil || len(list) != 2 {
		t.Fatal(err)
	}
	if list[0].Num != 7 || list[0].StreamID != 101 || list[0].CategoryID != "5" || list[0].TVArchive != 1 || list[0].Icon != "" {
		t.Errorf("row 0: %+v", list[0])
	}
	if list[1].StreamID != 102 || list[1].CategoryID != "5" {
		t.Errorf("row 1: %+v", list[1])
	}
	var s Strs
	_ = s.UnmarshalJSON([]byte(`"m3u8"`))
	if len(s) != 1 || s[0] != "m3u8" {
		t.Errorf("Strs single: %v", s)
	}
}

func TestSeriesInfoShapes(t *testing.T) {
	asMap := `{"info":{"name":"Show","plot":"p","releaseDate":"2019-05-01","backdrop_path":["http://b/1.jpg"]},
	  "seasons":[{"season_number":1,"name":"Series One"}],
	  "episodes":{"2":[{"id":"9","episode_num":"2","title":"Two","container_extension":"mkv","info":[]},{"id":"8","episode_num":1,"title":"One","container_extension":"mp4","info":{"duration_secs":1500,"plot":"x"}}],
	              "1":[{"id":"5","episode_num":1,"title":"Pilot","container_extension":"mp4","season":1,"info":{"movie_image":"http://i/e.jpg"}}],
	              "0":[{"id":"3","episode_num":1,"title":"Special","container_extension":"mp4"}]}}`
	info, err := parseSeriesInfo([]byte(asMap), "")
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != "Show" || info.Year != "2019" || info.Backdrop != "http://b/1.jpg" {
		t.Errorf("info: %+v", info)
	}
	if len(info.Seasons) != 3 || info.Seasons[0].Season != 1 || info.Seasons[0].Name != "Series One" || info.Seasons[2].Name != "Specials" {
		t.Fatalf("seasons: %+v", info.Seasons)
	}
	s2 := info.Seasons[1]
	if s2.Episodes[0].ID != "8" || s2.Episodes[1].ID != "9" || s2.Episodes[0].Duration != "25m0s" {
		t.Errorf("season 2 order: %+v", s2.Episodes)
	}

	asList := `{"info":[],"episodes":[[{"id":"1","episode_num":1,"season":1,"title":"a"}],[{"id":"2","episode_num":1,"season":2,"title":"b"}]]}`
	info, err = parseSeriesInfo([]byte(asList), "Fallback")
	if err != nil || info.Name != "Fallback" || len(info.Seasons) != 2 {
		t.Fatalf("list shape: %+v %v", info, err)
	}
}

func TestEPG(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	body := `{"epg_listings":[
	 {"title":"` + b64("Old") + `","start_timestamp":"1","stop_timestamp":"2"},
	 {"title":"` + b64("News at Six") + `","description":"` + b64("Headlines") + `","start_timestamp":"999000","stop_timestamp":"1001000"},
	 {"title":"Plain title","start_timestamp":1001000,"stop_timestamp":1002000}]}`
	got := parseEPG([]byte(body), now)
	if len(got) != 2 || got[0].Title != "News at Six" || got[0].Desc != "Headlines" || got[1].Title != "Plain title" {
		t.Fatalf("epg: %+v", got)
	}
}

func fakePanel(t *testing.T, calls *int32) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/player_api.php" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		if q.Get("username") != "u" || q.Get("password") != "s3cret" {
			_, _ = w.Write([]byte(`{"user_info":{"auth":0}}`))
			return
		}
		atomic.AddInt32(calls, 1)
		switch q.Get("action") {
		case "":
			_, _ = w.Write([]byte(`{"user_info":{"username":"u","auth":1,"status":"Active","exp_date":"1900000000","max_connections":"2","active_cons":"0","allowed_output_formats":["m3u8","ts"]},"server_info":{"timezone":"Europe/London"}}`))
		case "get_live_categories":
			time.Sleep(20 * time.Millisecond)
			_, _ = w.Write([]byte(`[{"category_id":"5","category_name":"UK","parent_id":0}]`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
}

func TestClientAccountAndCache(t *testing.T) {
	var calls int32
	srv := fakePanel(t, &calls)
	defer srv.Close()
	c, err := New(Config{Server: srv.URL, Username: "u", Password: "s3cret"}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	acc, err := c.Account(context.Background(), false)
	if err != nil || acc.Status != "Active" || acc.MaxConnections != 2 || !acc.HLS() || acc.Expires != 1900000000 {
		t.Fatalf("account: %+v %v", acc, err)
	}
	// Concurrent callers share one upstream call.
	done := make(chan struct{})
	for i := 0; i < 5; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			cats, err := c.Categories(context.Background(), Live, false)
			if err != nil || len(cats) != 1 {
				t.Errorf("cats: %v %v", cats, err)
			}
		}()
	}
	for i := 0; i < 5; i++ {
		<-done
	}
	if n := atomic.LoadInt32(&calls); n != 2 {
		t.Errorf("upstream calls = %d, want 2", n)
	}
	if got := c.LiveURL(101, "m3u8"); got != srv.URL+"/live/u/s3cret/101.m3u8" {
		t.Errorf("live url %s", got)
	}
	if got := c.EpisodeURL("77", ".MKV"); !strings.HasSuffix(got, "/series/u/s3cret/77.mkv") {
		t.Errorf("episode url %s", got)
	}

	bad, _ := New(Config{Server: srv.URL, Username: "u", Password: "wrong"}, srv.Client())
	if _, err := bad.Account(context.Background(), false); err == nil || strings.Contains(err.Error(), "wrong") {
		t.Errorf("bad login err: %v", err)
	}
}

func TestErrorsHidePassword(t *testing.T) {
	c, _ := New(Config{Server: "http://127.0.0.1:1", Username: "u", Password: "hunter2"}, &http.Client{Timeout: time.Second})
	_, err := c.Account(context.Background(), false)
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("err = %v", err)
	}
}

func TestCatchupURL(t *testing.T) {
	c, _ := New(Config{Server: "http://h:8080", Username: "u", Password: "p"}, nil)
	start := time.Date(2026, 7, 1, 19, 30, 0, 0, time.UTC)
	got := c.CatchupURL(42, start, 61, "Europe/London", "ts")
	if got != "http://h:8080/timeshift/u/p/61/2026-07-01:20-30/42.ts" {
		t.Fatalf("catch-up url: %s", got)
	}
}

func TestFullEPGKeepsPast(t *testing.T) {
	now := time.Unix(2000, 0)
	body := `{"epg_listings":[{"title":"T2xk","start_timestamp":"100","stop_timestamp":"200","has_archive":1},{"title":"Tm93","start_timestamp":"1900","stop_timestamp":"2100"}]}`
	got := parseEPGList([]byte(body), now, true)
	if len(got) != 2 || got[0].Title != "Old" || !got[0].Archive {
		t.Fatalf("full epg: %+v", got)
	}
}

func TestXMLTV(t *testing.T) {
	doc := `<?xml version="1.0" encoding="UTF-8"?><tv>
<channel id="sky1"><display-name>Sky</display-name></channel>
<programme start="20261201190000 +0000" stop="20261201213000 +0000" channel="sky1"><title>Live: Arsenal v Man Utd</title></programme>
<programme start="20261101190000 +0000" stop="20261101213000 +0000" channel="sky1"><title>Old</title></programme>
</tv>`
	at := time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC).Unix()
	got, err := parseXMLTV(strings.NewReader(doc), at-3600, at+3600)
	if err != nil || len(got) != 1 || got[0].Norm != " live arsenal v man utd " {
		t.Fatalf("xmltv: %+v %v", got, err)
	}
	if Normalize("Atlético Madrid") != " atletico madrid " {
		t.Fatalf("normalize: %q", Normalize("Atlético Madrid"))
	}
}

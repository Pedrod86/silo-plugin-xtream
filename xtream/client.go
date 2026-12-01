// Package xtream talks to an Xtream Codes compatible IPTV panel through its
// player_api.php API.
package xtream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultUserAgent is sent to the panel unless the admin sets another one.
// Many IPTV providers only answer user agents that look like a media player.
const DefaultUserAgent = "VLC/3.0.21 LibVLC/3.0.21"

// maxBody caps API responses. Full channel and movie lists from big
// providers can run to tens of megabytes.
const maxBody = 96 << 20

// Config is what the admin enters in the plugin settings.
type Config struct {
	Server    string // e.g. http://line.example.com:8080
	Username  string
	Password  string
	UserAgent string
}

// ErrNotConfigured means the server URL, username or password is missing.
var ErrNotConfigured = errors.New("add your Xtream server URL, username and password in the plugin settings")

// ParseServer cleans up what people paste as the server URL: it adds http://
// when the scheme is missing and strips player_api.php, get.php and any
// query. If the pasted URL is a full get.php / player_api.php link with
// username and password in it, those are returned too.
func ParseServer(raw string) (base, user, pass string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", "", ErrNotConfigured
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", "", "", errors.New("the server URL doesn't look right; use something like http://line.example.com:8080")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", "", "", errors.New("the server URL must start with http:// or https://")
	}
	q := u.Query()
	user, pass = q.Get("username"), q.Get("password")
	p := u.Path
	for _, suffix := range []string{"/player_api.php", "/get.php", "/xmltv.php", "/panel_api.php"} {
		p = strings.TrimSuffix(p, suffix)
	}
	p = strings.TrimRight(p, "/")
	u.Path, u.RawPath, u.RawQuery, u.Fragment, u.User = p, "", "", "", nil
	return u.String(), user, pass, nil
}

// Client is a cached Xtream Codes API client. It is safe for concurrent use.
type Client struct {
	base, user, pass, ua string
	http                 *http.Client
	now                  func() time.Time

	mu    sync.Mutex
	cache map[string]*entry
}

type entry struct {
	done chan struct{}
	val  any
	err  error
	at   time.Time
	ttl  time.Duration
}

// New builds a client. It returns ErrNotConfigured when details are missing.
func New(cfg Config, hc *http.Client) (*Client, error) {
	base, u, p, err := ParseServer(cfg.Server)
	if err != nil {
		return nil, err
	}
	user, pass := strings.TrimSpace(cfg.Username), strings.TrimSpace(cfg.Password)
	if user == "" {
		user = u
	}
	if pass == "" {
		pass = p
	}
	if user == "" || pass == "" {
		return nil, ErrNotConfigured
	}
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	ua := strings.TrimSpace(cfg.UserAgent)
	if ua == "" {
		ua = DefaultUserAgent
	}
	return &Client{base: base, user: user, pass: pass, ua: ua, http: hc, now: time.Now, cache: map[string]*entry{}}, nil
}

// UserAgent is the user agent sent upstream, for the stream proxy.
func (c *Client) UserAgent() string { return c.ua }

// Base is the server URL without credentials.
func (c *Client) Base() string { return c.base }

// Secrets returns strings that must never appear in output.
func (c *Client) Secrets() []string {
	return []string{c.pass, url.QueryEscape(c.pass), url.PathEscape(c.pass)}
}

// LiveURL is a channel's stream URL. ext is "m3u8" or "ts".
func (c *Client) LiveURL(id int64, ext string) string {
	return c.streamURL("live", strconv.FormatInt(id, 10), ext)
}

// MovieURL is a movie's file URL.
func (c *Client) MovieURL(id int64, ext string) string {
	return c.streamURL("movie", strconv.FormatInt(id, 10), ext)
}

// EpisodeURL is an episode's file URL.
func (c *Client) EpisodeURL(id, ext string) string { return c.streamURL("series", id, ext) }

func (c *Client) streamURL(kind, id, ext string) string {
	ext = strings.Trim(strings.ToLower(ext), ". ")
	if ext == "" {
		if kind == "live" {
			ext = "ts"
		} else {
			ext = "mp4"
		}
	}
	return c.base + "/" + kind + "/" + url.PathEscape(c.user) + "/" + url.PathEscape(c.pass) + "/" + url.PathEscape(id) + "." + ext
}

// CatchupURL is the timeshift URL for a recorded programme on a channel
// with catch-up. start is shown in the panel's own time zone (tz), which is
// how Xtream panels read it. ext is "ts" or "m3u8".
func (c *Client) CatchupURL(id int64, start time.Time, minutes int, tz, ext string) string {
	if loc, err := time.LoadLocation(tz); tz != "" && err == nil {
		start = start.In(loc)
	} else {
		start = start.UTC()
	}
	if ext != "m3u8" {
		ext = "ts"
	}
	return c.base + "/timeshift/" + url.PathEscape(c.user) + "/" + url.PathEscape(c.pass) + "/" +
		strconv.Itoa(minutes) + "/" + start.Format("2006-01-02:15-04") + "/" + strconv.FormatInt(id, 10) + "." + ext
}

// scrub removes the credentials from error text.
func (c *Client) scrub(s string) string {
	for _, sec := range c.Secrets() {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "***")
		}
	}
	return s
}

// get calls player_api.php and returns the raw body.
func (c *Client) get(ctx context.Context, params url.Values) ([]byte, error) {
	q := url.Values{}
	for k, v := range params {
		q[k] = v
	}
	q.Set("username", c.user)
	q.Set("password", c.pass)
	// Results are shared between callers through the cache, so one viewer
	// closing the page shouldn't cancel a load others are waiting on.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/player_api.php?"+q.Encode(), nil)
	if err != nil {
		return nil, errors.New("bad server URL")
	}
	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("couldn't reach the Xtream server: %s", c.scrub(err.Error()))
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("reading from the Xtream server: %s", c.scrub(err.Error()))
	}
	switch {
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return nil, fmt.Errorf("the Xtream server refused the login (HTTP %d); check the username, password and user agent", res.StatusCode)
	case res.StatusCode >= 400:
		return nil, fmt.Errorf("the Xtream server answered HTTP %d", res.StatusCode)
	}
	return body, nil
}

// cached runs load once per key per ttl and shares the result with
// concurrent callers. Errors are kept for 15 seconds so a broken server
// doesn't get hammered.
func (c *Client) cached(key string, ttl time.Duration, fresh bool, load func() (any, error)) (any, error) {
	c.mu.Lock()
	if e, ok := c.cache[key]; ok {
		select {
		case <-e.done:
			age := c.now().Sub(e.at)
			if !fresh && ((e.err == nil && age < e.ttl) || (e.err != nil && age < 15*time.Second)) {
				c.mu.Unlock()
				return e.val, e.err
			}
		default:
			c.mu.Unlock()
			<-e.done
			return e.val, e.err
		}
	}
	e := &entry{done: make(chan struct{}), ttl: ttl}
	c.cache[key] = e
	c.mu.Unlock()

	e.val, e.err = load()
	e.at = c.now()
	close(e.done)
	return e.val, e.err
}

// Forget drops every cached list, for the page's refresh button.
func (c *Client) Forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.cache {
		select {
		case <-e.done:
			delete(c.cache, k)
		default:
		}
	}
}

func decode[T any](body []byte, what string) (T, error) {
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		var zero T
		trim := strings.TrimSpace(string(body))
		if trim == "" || trim == "[]" || trim == "null" {
			return zero, nil
		}
		return zero, fmt.Errorf("the Xtream server sent something that isn't a %s list", what)
	}
	return v, nil
}

// Account logs in and returns the subscription status.
func (c *Client) Account(ctx context.Context, fresh bool) (Account, error) {
	v, err := c.cached("account", 2*time.Minute, fresh, func() (any, error) {
		body, err := c.get(ctx, nil)
		if err != nil {
			return nil, err
		}
		var r loginResponse
		if err := json.Unmarshal(body, &r); err != nil {
			return nil, errors.New("the server didn't answer like an Xtream Codes panel; check the server URL (and port)")
		}
		ui := r.UserInfo
		if ui.Auth == 0 && ui.Username == "" && ui.Status == "" {
			return nil, errors.New("the Xtream server rejected the username or password")
		}
		exp, _ := strconv.ParseInt(string(ui.ExpDate), 10, 64)
		acc := Account{
			Username: string(ui.Username), Status: string(ui.Status), Expires: exp,
			Trial: ui.IsTrial == "1", ActiveCons: int64(ui.ActiveCons), MaxConnections: int64(ui.MaxConnections),
			Formats: ui.Formats, Timezone: string(r.ServerInfo.Timezone), Message: string(ui.Message),
		}
		if ui.Auth == 0 {
			return acc, errors.New("the Xtream server rejected the username or password")
		}
		return acc, nil
	})
	if v == nil {
		return Account{}, err
	}
	return v.(Account), err
}

// Kind is live, movie or series.
type Kind string

const (
	Live   Kind = "live"
	Movie  Kind = "movie"
	Show   Kind = "series"
	listTT      = 15 * time.Minute
)

// ParseKind accepts live, movie(s)/vod and series/show(s).
func ParseKind(s string) (Kind, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "live", "tv", "channels":
		return Live, true
	case "movie", "movies", "vod":
		return Movie, true
	case "series", "show", "shows":
		return Show, true
	}
	return "", false
}

// Categories lists a kind's categories in the panel's order.
func (c *Client) Categories(ctx context.Context, k Kind, fresh bool) ([]Category, error) {
	action := map[Kind]string{Live: "get_live_categories", Movie: "get_vod_categories", Show: "get_series_categories"}[k]
	if action == "" {
		return nil, errors.New("unknown type")
	}
	v, err := c.cached("cats:"+string(k), listTT, fresh, func() (any, error) {
		body, err := c.get(ctx, url.Values{"action": {action}})
		if err != nil {
			return nil, err
		}
		return decode[[]Category](body, "category")
	})
	if err != nil {
		return nil, err
	}
	return v.([]Category), nil
}

// LiveStreams lists every channel.
func (c *Client) LiveStreams(ctx context.Context, fresh bool) ([]LiveStream, error) {
	v, err := c.cached("list:live", listTT, fresh, func() (any, error) {
		body, err := c.get(ctx, url.Values{"action": {"get_live_streams"}})
		if err != nil {
			return nil, err
		}
		return decode[[]LiveStream](body, "channel")
	})
	if err != nil {
		return nil, err
	}
	return v.([]LiveStream), nil
}

// VodStreams lists every movie.
func (c *Client) VodStreams(ctx context.Context, fresh bool) ([]VodStream, error) {
	v, err := c.cached("list:movie", listTT, fresh, func() (any, error) {
		body, err := c.get(ctx, url.Values{"action": {"get_vod_streams"}})
		if err != nil {
			return nil, err
		}
		return decode[[]VodStream](body, "movie")
	})
	if err != nil {
		return nil, err
	}
	return v.([]VodStream), nil
}

// SeriesList lists every show.
func (c *Client) SeriesList(ctx context.Context, fresh bool) ([]Series, error) {
	v, err := c.cached("list:series", listTT, fresh, func() (any, error) {
		body, err := c.get(ctx, url.Values{"action": {"get_series"}})
		if err != nil {
			return nil, err
		}
		return decode[[]Series](body, "series")
	})
	if err != nil {
		return nil, err
	}
	return v.([]Series), nil
}

// SeriesInfo returns a show's seasons and episodes.
func (c *Client) SeriesInfo(ctx context.Context, id int64) (SeriesInfo, error) {
	v, err := c.cached("series:"+strconv.FormatInt(id, 10), listTT, false, func() (any, error) {
		body, err := c.get(ctx, url.Values{"action": {"get_series_info"}, "series_id": {strconv.FormatInt(id, 10)}})
		if err != nil {
			return nil, err
		}
		info, err := parseSeriesInfo(body, "")
		if err != nil {
			return nil, errors.New("the Xtream server sent an unreadable episode list")
		}
		return info, nil
	})
	if err != nil {
		return SeriesInfo{}, err
	}
	return v.(SeriesInfo), nil
}

// MovieInfo returns a movie's details.
func (c *Client) MovieInfo(ctx context.Context, id int64) (MovieInfo, error) {
	v, err := c.cached("movie:"+strconv.FormatInt(id, 10), listTT, false, func() (any, error) {
		body, err := c.get(ctx, url.Values{"action": {"get_vod_info"}, "vod_id": {strconv.FormatInt(id, 10)}})
		if err != nil {
			return nil, err
		}
		info, err := parseMovieInfo(body)
		if err != nil {
			return nil, errors.New("the Xtream server sent unreadable movie details")
		}
		return info, nil
	})
	if err != nil {
		return MovieInfo{}, err
	}
	return v.(MovieInfo), nil
}

// FullEPG returns a channel's whole guide the panel holds (usually the
// catch-up days plus a day or more ahead), past programmes included.
func (c *Client) FullEPG(ctx context.Context, streamID int64) ([]Programme, error) {
	v, err := c.cached("fullepg:"+strconv.FormatInt(streamID, 10), 15*time.Minute, false, func() (any, error) {
		body, err := c.get(ctx, url.Values{"action": {"get_simple_data_table"}, "stream_id": {strconv.FormatInt(streamID, 10)}})
		if err != nil {
			return nil, err
		}
		return parseEPGList(body, c.now(), true), nil
	})
	if err != nil {
		return nil, err
	}
	return v.([]Programme), nil
}

// ShortEPG returns the next few programmes on a channel, now first.
func (c *Client) ShortEPG(ctx context.Context, streamID int64) ([]Programme, error) {
	v, err := c.cached("epg:"+strconv.FormatInt(streamID, 10), 5*time.Minute, false, func() (any, error) {
		body, err := c.get(ctx, url.Values{"action": {"get_short_epg"}, "stream_id": {strconv.FormatInt(streamID, 10)}, "limit": {"4"}})
		if err != nil {
			return nil, err
		}
		return parseEPG(body, c.now()), nil
	})
	if err != nil {
		return nil, err
	}
	return v.([]Programme), nil
}

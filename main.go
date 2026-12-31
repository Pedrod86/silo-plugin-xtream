// Command plugin is the Xtream Codes IPTV plugin for Silo: sign in with
// your provider's server URL, username and password and watch live TV,
// movies and series on a page inside Silo.
package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtime"
	"google.golang.org/protobuf/types/known/structpb"

	"silo-plugin-xtream/web"
	"silo-plugin-xtream/xtream"
)

// version is set at build time with -ldflags "-X main.version=...".
var version string

//go:embed manifest.json
var manifestJSON []byte

type state struct {
	client   *xtream.Client // nil until configured
	settings web.Settings
}

var current atomic.Pointer[state]

func load() *state {
	if s := current.Load(); s != nil {
		return s
	}
	s := build(nil)
	current.CompareAndSwap(nil, s)
	return current.Load()
}

// configure rebuilds everything from the admin settings. The host calls it
// once per start and restarts the plugin when settings change.
func configure(_ context.Context, entries []*pluginv1.ConfigEntry) error {
	current.Store(build(entries))
	return nil
}

var apiClient = &http.Client{Timeout: 90 * time.Second}

func build(entries []*pluginv1.ConfigEntry) *state {
	cfg := map[string]string{}
	for _, e := range entries {
		cfg[strings.TrimSpace(e.GetKey())] = configString(e.GetValue())
	}
	set := web.Settings{
		Name:     strings.TrimSpace(cfg["display_name"]),
		Access:   pick(cfg["access"], "admins", "admins", "everyone", "chosen"),
		Links:    pick(cfg["direct_links"], "admins", "admins", "everyone", "off"),
		Playback: pick(cfg["playback"], "proxy", "proxy", "direct"),
	}
	if set.Name == "" {
		set.Name = "IPTV"
	}
	for _, w := range strings.Split(cfg["hide_categories"], ",") {
		if w = strings.ToLower(strings.TrimSpace(w)); w != "" {
			set.Hide = append(set.Hide, w)
		}
	}
	c, err := xtream.New(xtream.Config{
		Server: cfg["server_url"], Username: cfg["username"], Password: cfg["password"], UserAgent: cfg["user_agent"],
	}, apiClient)
	if err != nil {
		set.ConfigErr = err
		c = nil
	}
	return &state{client: c, settings: set}
}

func pick(v, def string, allowed ...string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	for _, a := range allowed {
		if v == a {
			return v
		}
	}
	return def
}

func configString(s *structpb.Struct) string {
	if s == nil {
		return ""
	}
	if v, ok := s.GetFields()["value"]; ok {
		switch x := v.AsInterface().(type) {
		case string:
			return strings.TrimSpace(x)
		case bool:
			return strconv.FormatBool(x)
		case float64:
			return strconv.FormatFloat(x, 'f', -1, 64)
		}
	}
	return ""
}

// ---------- http_routes.v1 ----------

type routesServer struct {
	pluginv1.UnimplementedHttpRoutesServer
	handler http.Handler
}

// Handle replays the host's request against the stdlib handler.
func (s routesServer) Handle(ctx context.Context, req *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	vals := url.Values{}
	for k, v := range req.GetQuery().GetFields() {
		switch x := v.AsInterface().(type) {
		case string:
			vals.Set(k, x)
		case bool:
			vals.Set(k, strconv.FormatBool(x))
		case float64:
			vals.Set(k, strconv.FormatFloat(x, 'f', -1, 64))
		case []any:
			for _, e := range x {
				if str, ok := e.(string); ok {
					vals.Add(k, str)
				}
			}
		}
	}
	path := req.GetPath()
	if p, q, ok := strings.Cut(path, "?"); ok { // some hosts pass the raw query in path
		path = p
		if extra, err := url.ParseQuery(q); err == nil {
			for k, v := range extra {
				if !vals.Has(k) {
					vals[k] = v
				}
			}
		}
	}
	method := req.GetMethod()
	if method == "" {
		method = http.MethodGet
	}
	u := &url.URL{Path: path, RawQuery: vals.Encode()}
	hr := httptest.NewRequest(method, u.String(), bytes.NewReader(req.GetBody())).WithContext(ctx)
	for k, v := range req.GetHeaders() {
		hr.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, hr)
	res := rec.Result()
	body, _ := io.ReadAll(res.Body)
	headers := map[string]string{}
	for k, v := range res.Header {
		headers[k] = strings.Join(v, ", ")
	}
	return &pluginv1.HandleHTTPResponse{StatusCode: int32(res.StatusCode), Headers: headers, Body: body}, nil
}

// hostStore keeps values in the plugin's state on the Silo server.
type hostStore struct{}

var errNoHost = errors.New("Silo isn't ready to store plugin data yet")

func (hostStore) Read(ctx context.Context, key string) ([]byte, bool, error) {
	host := runtime.Host()
	if host == nil {
		return nil, false, errNoHost
	}
	return host.ReadInstanceState(ctx, key)
}

func (hostStore) Write(ctx context.Context, key string, value []byte) error {
	host := runtime.Host()
	if host == nil {
		return errNoHost
	}
	return host.WriteInstanceState(ctx, key, value)
}

func newHandler(client func() *xtream.Client) *web.Handler {
	sealer := web.NewSealer()
	proxy := &web.Proxy{
		Sealer: sealer,
		// No overall timeout: the request context bounds each fetch.
		Client: &http.Client{Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       90 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			TLSHandshakeTimeout:   15 * time.Second,
		}},
		UserAgent: func() string {
			if c := client(); c != nil {
				return c.UserAgent()
			}
			return xtream.DefaultUserAgent
		},
		Secrets: func() []string {
			if c := client(); c != nil {
				return c.Secrets()
			}
			return nil
		},
	}
	h := &web.Handler{
		Client:   client,
		Settings: func() web.Settings { return load().settings },
		Sealer:   sealer,
		Proxy:    proxy,
		Store:    hostStore{},
	}
	return h
}

func main() {
	h := &web.Providers{Default: newHandler(func() *xtream.Client { return load().client }), Store: hostStore{}, NewHandler: func(c *xtream.Client) *web.Handler { return newHandler(func() *xtream.Client { return c }) }}
	runtime.ServeManifestWithOptions(manifestJSON, version,
		runtime.CapabilityServers{HttpRoutes: routesServer{handler: h}},
		runtime.WithConfigure(configure),
	)
}

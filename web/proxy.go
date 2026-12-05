package web

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Silo plugin routes answer each request with one complete response, so
// the plugin can't pipe an endless live stream through Silo. It proxies HLS
// instead: playlists are rewritten so every segment, key and sub-playlist
// comes back through the plugin, and big files (movies, episodes) are served
// in byte ranges the browser asks for one after another. That also lets an
// https Silo page play an http-only IPTV server, which browsers would
// otherwise block as mixed content, and gets round panels that send no CORS
// headers.

const (
	// ChunkSize caps each ranged reply for movies and episodes. Browsers
	// ask for the next range as they play.
	ChunkSize = 3 << 20
	// maxWhole caps anything fetched whole: segments, images, playlists.
	maxWhole = 24 << 20
	// maxPlaylist caps a playlist.
	maxPlaylist = 4 << 20
)

// Sealer turns upstream URLs into opaque tokens and back. Tokens are
// AES-GCM sealed with a key made when the plugin starts, so the browser
// never sees the upstream URL (which has the password in it) and the proxy
// only fetches URLs the plugin itself handed out. The nonce is derived from
// the URL so the same URL always gets the same token, which lets the
// browser cache channel logos.
type Sealer struct {
	aead cipher.AEAD
	mac  []byte
}

// NewSealer makes a sealer with a fresh random key.
func NewSealer() *Sealer {
	key := make([]byte, 32)
	mac := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic(err)
	}
	if _, err := rand.Read(mac); err != nil {
		panic(err)
	}
	block, _ := aes.NewCipher(key)
	aead, _ := cipher.NewGCM(block)
	return &Sealer{aead: aead, mac: mac}
}

// Seal returns the token for an upstream URL.
func (s *Sealer) Seal(raw string) string {
	h := hmac.New(sha256.New, s.mac)
	h.Write([]byte(raw))
	nonce := h.Sum(nil)[:s.aead.NonceSize()]
	out := s.aead.Seal(append([]byte{}, nonce...), nonce, []byte(raw), nil)
	return base64.RawURLEncoding.EncodeToString(out)
}

// Open returns the upstream URL for a token.
func (s *Sealer) Open(tok string) (string, error) {
	b, err := base64.RawURLEncoding.DecodeString(tok)
	if err != nil || len(b) < s.aead.NonceSize() {
		return "", errors.New("bad link")
	}
	n := s.aead.NonceSize()
	plain, err := s.aead.Open(nil, b[:n], b[n:], nil)
	if err != nil {
		return "", errors.New("this link has expired; reopen the channel")
	}
	return string(plain), nil
}

// ProxyPath is the page-relative path for an upstream URL, with an
// extension so players can tell what it is.
func (s *Sealer) ProxyPath(raw, ext string) string {
	if raw == "" {
		return ""
	}
	p := "p/" + s.Seal(raw)
	if ext = strings.Trim(ext, ". "); ext != "" {
		p += "." + ext
	}
	return p
}

// Proxy fetches sealed upstream URLs for the page.
type Proxy struct {
	Sealer    *Sealer
	Client    *http.Client
	UserAgent func() string
	Secrets   func() []string

	mu       sync.Mutex
	resolved map[string]resolvedURL
}

// resolvedURL remembers where a panel redirected a stream URL, so live
// playlist refreshes and movie range requests don't log in again each time.
type resolvedURL struct {
	to string
	at time.Time
}

const resolvedTTL = 3 * time.Minute

func (p *Proxy) resolve(orig string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r, ok := p.resolved[orig]; ok && time.Since(r.at) < resolvedTTL {
		return r.to
	}
	return orig
}

func (p *Proxy) remember(orig, to string) {
	if orig == to {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.resolved == nil {
		p.resolved = map[string]resolvedURL{}
	}
	if len(p.resolved) > 2000 {
		for k, v := range p.resolved {
			if time.Since(v.at) > resolvedTTL {
				delete(p.resolved, k)
			}
		}
	}
	p.resolved[orig] = resolvedURL{to: to, at: time.Now()}
}

func (p *Proxy) forget(orig string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.resolved, orig)
}

// ServeToken handles GET p/<token>[.ext].
func (p *Proxy) ServeToken(w http.ResponseWriter, r *http.Request, tokWithExt string) {
	tok, ext := tokWithExt, ""
	if i := strings.IndexByte(tokWithExt, '.'); i >= 0 {
		tok, ext = tokWithExt[:i], strings.ToLower(tokWithExt[i+1:])
	}
	orig, err := p.Sealer.Open(tok)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if u, err := url.Parse(orig); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad link"})
		return
	}

	rangeHdr := r.Header.Get("Range")
	if isMediaFile(ext) || (rangeHdr != "" && !isPlaylistExt(ext)) {
		p.serveRange(w, r, orig, ext, rangeHdr)
		return
	}
	p.serveWhole(w, r, orig, ext, tok)
}

func isPlaylistExt(ext string) bool { return ext == "m3u8" || ext == "m3u" }

func isMediaFile(ext string) bool {
	switch ext {
	case "mp4", "m4v", "mkv", "avi", "mov", "webm", "wmv", "flv", "mpg", "mpeg", "divx", "3gp", "ogv":
		return true
	}
	return false
}

func (p *Proxy) upstream(ctx context.Context, target, rangeHdr string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, errors.New("bad link")
	}
	req.Header.Set("User-Agent", p.UserAgent())
	req.Header.Set("Accept", "*/*")
	if rangeHdr != "" {
		req.Header.Set("Range", rangeHdr)
	}
	res, err := p.Client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("couldn't reach the stream: %s", p.scrub(err.Error()))
	}
	return res, nil
}

// fetch requests a URL, going straight to a remembered redirect target
// when there is one and starting over from the original if that fails.
func (p *Proxy) fetch(ctx context.Context, orig, rangeHdr string) (*http.Response, error) {
	target := p.resolve(orig)
	res, err := p.upstream(ctx, target, rangeHdr)
	if target != orig && (err != nil || res.StatusCode >= 400) {
		if res != nil {
			res.Body.Close()
		}
		p.forget(orig)
		res, err = p.upstream(ctx, orig, rangeHdr)
	}
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 400 {
		p.remember(orig, res.Request.URL.String())
	}
	return res, nil
}

func (p *Proxy) scrub(s string) string {
	for _, sec := range p.Secrets() {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "***")
		}
	}
	return s
}

func upstreamError(w http.ResponseWriter, res *http.Response) {
	msg := fmt.Sprintf("the IPTV server answered HTTP %d", res.StatusCode)
	switch res.StatusCode {
	case 401, 403:
		msg += " (it may be refusing this channel, or you've hit your connection limit)"
	case 404:
		msg += " (the channel or file isn't available right now)"
	case 458, 509, 429:
		msg += " (too many connections on your account)"
	}
	writeJSON(w, http.StatusBadGateway, map[string]string{"error": msg})
}

// serveWhole proxies a playlist, segment, key or image.
func (p *Proxy) serveWhole(w http.ResponseWriter, r *http.Request, orig, ext, tok string) {
	res, err := p.fetch(r.Context(), orig, "")
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	defer res.Body.Close()
	if res.StatusCode >= 400 {
		upstreamError(w, res)
		return
	}
	ctype := res.Header.Get("Content-Type")
	limit := int64(maxWhole)
	if isPlaylistExt(ext) {
		limit = maxPlaylist
	}
	br := bufio.NewReaderSize(res.Body, 4096)
	head, _ := br.Peek(7)
	if isPlaylistExt(ext) || isPlaylistType(ctype) || bytes.HasPrefix(head, []byte("#EXTM3U")) {
		body, err := io.ReadAll(io.LimitReader(br, maxPlaylist+1))
		if err != nil || len(body) > maxPlaylist {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "couldn't read the stream playlist"})
			return
		}
		if !bytes.HasPrefix(bytes.TrimLeft(body, "\ufeff \r\n\t"), []byte("#EXTM3U")) {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "the IPTV server didn't send an HLS playlist for this channel"})
			return
		}
		var kids []string
		out := RewritePlaylist(body, res.Request.URL, p.Sealer, &kids)
		// Fetching what the playlist lists counts as watching its stream.
		tracker.child(tok, kids)
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(out)
		return
	}
	body, err := io.ReadAll(io.LimitReader(br, limit+1))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "the stream stopped while loading"})
		return
	}
	if int64(len(body)) > limit {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "this piece of the stream is too big to send through Silo"})
		return
	}
	if ctype == "" || strings.HasPrefix(ctype, "application/octet-stream") {
		ctype = typeByExt(ext, ctype)
	}
	w.Header().Set("Content-Type", ctype)
	if strings.HasPrefix(ctype, "image/") {
		w.Header().Set("Cache-Control", "private, max-age=86400")
	} else {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func isPlaylistType(ct string) bool {
	ct = strings.ToLower(ct)
	return strings.Contains(ct, "mpegurl")
}

func typeByExt(ext, fallback string) string {
	switch ext {
	case "ts":
		return "video/mp2t"
	case "aac":
		return "audio/aac"
	case "mp4", "m4v", "m4s":
		return "video/mp4"
	case "mkv":
		return "video/x-matroska"
	case "webm":
		return "video/webm"
	case "key":
		return "application/octet-stream"
	}
	if t := mime.TypeByExtension("." + ext); t != "" {
		return t
	}
	if fallback != "" {
		return fallback
	}
	return "application/octet-stream"
}

var rangeRe = regexp.MustCompile(`^bytes=(\d*)-(\d*)$`)

// serveRange answers one byte range of a movie or episode, at most
// ChunkSize long. Browsers ask for "bytes=N-" and accept a shorter reply,
// then ask for the rest as playback goes on.
func (p *Proxy) serveRange(w http.ResponseWriter, r *http.Request, orig, ext, rangeHdr string) {
	start, end := int64(0), int64(-1)
	if rangeHdr != "" {
		m := rangeRe.FindStringSubmatch(strings.TrimSpace(rangeHdr))
		if m == nil || (m[1] == "" && m[2] == "") {
			w.Header().Set("Content-Range", "bytes */*")
			writeJSON(w, http.StatusRequestedRangeNotSatisfiable, map[string]string{"error": "unsupported range"})
			return
		}
		if m[1] == "" {
			// Suffix range ("last N bytes"), which some players use to read
			// an MP4's index at the end. Pass it on, capped.
			n, _ := strconv.ParseInt(m[2], 10, 64)
			if n > ChunkSize {
				n = ChunkSize
			}
			p.passRange(w, r, orig, ext, fmt.Sprintf("bytes=-%d", n), -1)
			return
		}
		start, _ = strconv.ParseInt(m[1], 10, 64)
		if m[2] != "" {
			end, _ = strconv.ParseInt(m[2], 10, 64)
		}
	}
	if end < 0 || end-start+1 > ChunkSize {
		end = start + ChunkSize - 1
	}
	if end < start {
		w.Header().Set("Content-Range", "bytes */*")
		writeJSON(w, http.StatusRequestedRangeNotSatisfiable, map[string]string{"error": "bad range"})
		return
	}
	p.passRange(w, r, orig, ext, fmt.Sprintf("bytes=%d-%d", start, end), start)
}

func (p *Proxy) passRange(w http.ResponseWriter, r *http.Request, orig, ext, rng string, start int64) {
	res, err := p.fetch(r.Context(), orig, rng)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	defer res.Body.Close()
	ctype := res.Header.Get("Content-Type")
	if ctype == "" || strings.HasPrefix(ctype, "application/octet-stream") || strings.HasPrefix(ctype, "text/") {
		ctype = typeByExt(ext, "video/mp4")
	}
	switch {
	case res.StatusCode == http.StatusPartialContent:
		body, err := io.ReadAll(io.LimitReader(res.Body, ChunkSize+1))
		if err != nil && len(body) == 0 {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "the file stopped while loading"})
			return
		}
		if len(body) > ChunkSize {
			body = body[:ChunkSize]
		}
		cr := res.Header.Get("Content-Range")
		total := "*"
		if i := strings.LastIndexByte(cr, '/'); i >= 0 {
			total = cr[i+1:]
		}
		first := start
		if first < 0 { // suffix range: trust the server's numbers
			if s, _, ok := parseContentRange(cr); ok {
				first = s
			} else {
				first = 0
			}
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%s", first, first+int64(len(body))-1, total))
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(body)
	case res.StatusCode == http.StatusOK && start == 0:
		// The server ignored the range and is sending the whole file:
		// pass on the first chunk as a range so the browser keeps asking.
		body, _ := io.ReadAll(io.LimitReader(res.Body, ChunkSize))
		if len(body) == 0 {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "the file is empty"})
			return
		}
		total := "*"
		if res.ContentLength > 0 {
			total = strconv.FormatInt(res.ContentLength, 10)
		}
		if res.ContentLength > 0 && int64(len(body)) >= res.ContentLength {
			w.Header().Set("Content-Type", ctype)
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%s", len(body)-1, total))
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(body)
	case res.StatusCode == http.StatusOK:
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "this IPTV server doesn't support seeking, so the file can't play through Silo; use VLC instead"})
	case res.StatusCode == http.StatusRequestedRangeNotSatisfiable:
		w.Header().Set("Content-Range", res.Header.Get("Content-Range"))
		writeJSON(w, http.StatusRequestedRangeNotSatisfiable, map[string]string{"error": "past the end of the file"})
	default:
		upstreamError(w, res)
	}
}

func parseContentRange(cr string) (start, end int64, ok bool) {
	cr = strings.TrimPrefix(strings.TrimSpace(cr), "bytes ")
	a, rest, ok1 := strings.Cut(cr, "-")
	b, _, ok2 := strings.Cut(rest, "/")
	if !ok1 || !ok2 {
		return 0, 0, false
	}
	s, err1 := strconv.ParseInt(a, 10, 64)
	e, err2 := strconv.ParseInt(b, 10, 64)
	return s, e, err1 == nil && err2 == nil
}

var uriAttr = regexp.MustCompile(`URI="([^"]*)"`)

// RewritePlaylist points every URI in an HLS playlist back at the proxy.
// Tokens are relative to the playlist's own proxy URL (all proxy URLs sit
// in the same p/ folder), so the page's mount path never matters.
func RewritePlaylist(body []byte, base *url.URL, s *Sealer, kids ...*[]string) []byte {
	note := func(link string) string {
		if len(kids) > 0 && kids[0] != nil && link != "" && !strings.Contains(link, ":") {
			tok := link
			if i := strings.IndexByte(tok, '.'); i >= 0 {
				tok = tok[:i]
			}
			*kids[0] = append(*kids[0], tok)
		}
		return link
	}
	var out bytes.Buffer
	nextIsPlaylist := false
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 64<<10), maxPlaylist)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		trim := strings.TrimSpace(line)
		switch {
		case trim == "":
			out.WriteString(line)
		case strings.HasPrefix(trim, "#"):
			if strings.HasPrefix(trim, "#EXT-X-STREAM-INF") {
				nextIsPlaylist = true
			}
			isPl := strings.HasPrefix(trim, "#EXT-X-MEDIA") || strings.HasPrefix(trim, "#EXT-X-I-FRAME-STREAM-INF")
			out.WriteString(uriAttr.ReplaceAllStringFunc(line, func(m string) string {
				raw := uriAttr.FindStringSubmatch(m)[1]
				return `URI="` + note(rel(s, base, raw, isPl)) + `"`
			}))
		default:
			out.WriteString(note(rel(s, base, trim, nextIsPlaylist)))
			nextIsPlaylist = false
		}
		out.WriteByte('\n')
	}
	return out.Bytes()
}

func rel(s *Sealer, base *url.URL, raw string, playlist bool) string {
	if strings.HasPrefix(raw, "data:") || strings.HasPrefix(raw, "skd:") {
		return raw
	}
	ref, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	abs := base.ResolveReference(ref)
	if abs.Scheme != "http" && abs.Scheme != "https" {
		return raw
	}
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(abs.Path), "."))
	if playlist || ext == "m3u8" {
		ext = "m3u8"
	}
	if len(ext) > 5 || strings.ContainsAny(ext, "/?&") {
		ext = ""
	}
	// Strip the "p/" folder: we're already in it.
	return strings.TrimPrefix(s.ProxyPath(abs.String(), ext), "p/")
}

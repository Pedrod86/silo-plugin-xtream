package xtream

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Listing is one programme from the panel's XMLTV guide, kept for matching
// sports fixtures to the channels showing them.
type Listing struct {
	Channel string // XMLTV channel id (a stream's epg_channel_id)
	Title   string
	Norm    string // Title, normalised for matching
	Start   int64
	Stop    int64
}

// XMLTV downloads the panel's whole guide (xmltv.php) once an hour and keeps
// the programmes from an hour ago to a day and a half ahead.
func (c *Client) XMLTV(ctx context.Context) ([]Listing, error) {
	v, err := c.cached("xmltv", time.Hour, false, func() (any, error) {
		q := url.Values{"username": {c.user}, "password": {c.pass}}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/xmltv.php?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", c.ua)
		hc := *c.http
		hc.Timeout = 3 * time.Minute
		resp, err := hc.Do(req)
		if err != nil {
			return nil, errors.New(c.scrub("the Xtream server's guide couldn't be downloaded: " + err.Error()))
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, errors.New("the Xtream server has no full guide (xmltv.php answered " + resp.Status + ")")
		}
		now := c.now().Unix()
		return parseXMLTV(io.LimitReader(resp.Body, 400<<20), now-3600, now+36*3600)
	})
	if err != nil {
		return nil, err
	}
	return v.([]Listing), nil
}

func parseXMLTV(r io.Reader, from, to int64) ([]Listing, error) {
	dec := xml.NewDecoder(r)
	dec.Strict = false
	dec.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	var out []Listing
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			if len(out) > 0 {
				break // keep what parsed before a broken tail
			}
			return nil, errors.New("the Xtream server's guide isn't valid XMLTV")
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "programme" {
			continue
		}
		var p struct {
			Start   string `xml:"start,attr"`
			Stop    string `xml:"stop,attr"`
			Channel string `xml:"channel,attr"`
			Title   string `xml:"title"`
		}
		if dec.DecodeElement(&p, &se) != nil {
			continue
		}
		start, stop := parseEPGTime(strings.TrimSpace(p.Start)), parseEPGTime(strings.TrimSpace(p.Stop))
		if start == 0 || stop <= from || start >= to || p.Channel == "" || p.Title == "" {
			continue
		}
		title := strings.TrimSpace(p.Title)
		out = append(out, Listing{Channel: p.Channel, Title: title, Norm: Normalize(title), Start: start, Stop: stop})
	}
	return out, nil
}

// Normalize lowercases s, folds common accents and turns punctuation into
// single spaces, with a space at each end so " word " matches whole words.
func Normalize(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte(' ')
	space := true
	for _, r := range strings.ToLower(s) {
		if f, ok := fold[r]; ok {
			r = f
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r > 0x24f {
			b.WriteRune(r)
			space = false
		} else if !space {
			b.WriteByte(' ')
			space = true
		}
	}
	if !space {
		b.WriteByte(' ')
	}
	return b.String()
}

var fold = map[rune]rune{
	'á': 'a', 'à': 'a', 'â': 'a', 'ä': 'a', 'ã': 'a', 'å': 'a', 'ç': 'c', 'é': 'e', 'è': 'e', 'ê': 'e', 'ë': 'e',
	'í': 'i', 'ì': 'i', 'î': 'i', 'ï': 'i', 'ñ': 'n', 'ó': 'o', 'ò': 'o', 'ô': 'o', 'ö': 'o', 'õ': 'o', 'ø': 'o',
	'ú': 'u', 'ù': 'u', 'û': 'u', 'ü': 'u', 'ý': 'y', 'ÿ': 'y', 'ß': 's',
}

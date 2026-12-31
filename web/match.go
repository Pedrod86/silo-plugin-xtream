package web

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"silo-plugin-xtream/xtream"
)

// match finds the channels showing a sports fixture, for Omniplay's "Sports on
// TV" panel. Query:
//
//	a, b   names for each side, alternatives separated by |  (team sports)
//	any    keywords, any of which is enough (fight cards, races, golf)
//	tv     broadcasters from the fixture, separated by |  (e.g. Sky Sports)
//	start  the fixture's start, unix seconds (default now)
//
// A programme matches when its title names both sides, or any keyword, and
// it airs around the start. Channels whose name is a listed broadcaster are
// added after those.
func (h *Handler) match(w http.ResponseWriter, r *http.Request, c *xtream.Client, set Settings) {
	q := r.URL.Query()
	sideA, sideB, anyOf, tvs := terms(q.Get("a")), terms(q.Get("b")), terms(q.Get("any")), terms(q.Get("tv"))
	if (len(sideA) == 0 || len(sideB) == 0) && len(anyOf) == 0 && len(tvs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "say what to look for"})
		return
	}
	start, _ := strconv.ParseInt(q.Get("start"), 10, 64)
	now := time.Now().Unix()
	if start <= 0 {
		start = now
	}
	from, to := start-20*60, start+3*3600

	items, err := h.items(r.Context(), c, xtream.Live)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	hide := map[string]bool{}
	if cats, err := c.Categories(r.Context(), xtream.Live, false); err == nil {
		for _, cat := range cats {
			if hidden(set, string(cat.Name)) {
				hide[string(cat.ID)] = true
			}
		}
	}
	byEPG := map[string][]item{}
	for _, it := range items {
		if it.epg != "" && !hide[it.cat] {
			byEPG[it.epg] = append(byEPG[it.epg], it)
		}
	}

	type hit struct {
		item
		Icon  string `json:"icon,omitempty"`
		Title string `json:"title,omitempty"`
		Start int64  `json:"start,omitempty"`
		Stop  int64  `json:"stop,omitempty"`
		Score int    `json:"score"`
	}
	best := map[string]*hit{}
	add := func(it item, l *xtream.Listing, score int) {
		if old, ok := best[it.ID]; ok && old.Score >= score {
			return
		}
		x := &hit{item: it, Score: score, Icon: h.icon(it.rawIcon)}
		if l != nil {
			x.Title, x.Start, x.Stop = l.Title, l.Start, l.Stop
		}
		best[it.ID] = x
	}

	guideErr := ""
	if (len(sideA) > 0 && len(sideB) > 0) || len(anyOf) > 0 {
		listings, err := c.XMLTV(r.Context())
		if err != nil {
			guideErr = err.Error()
		}
		for i := range listings {
			l := &listings[i]
			if l.Stop <= from || l.Start >= to {
				continue
			}
			score := 0
			if len(sideA) > 0 && len(sideB) > 0 && containsAny(l.Norm, sideA) && containsAny(l.Norm, sideB) {
				score = 10
			} else if containsAny(l.Norm, anyOf) {
				score = 6
			}
			if score == 0 {
				continue
			}
			// "Live" in the title, or airing at the start, beats a replay later.
			if strings.Contains(l.Norm, " live ") || (l.Start <= start+10*60 && l.Stop > start) {
				score += 2
			}
			for _, it := range byEPG[l.Channel] {
				add(it, l, score)
			}
		}
	}
	if len(tvs) > 0 {
		for _, it := range items {
			if hide[it.cat] {
				continue
			}
			if containsAny(xtream.Normalize(it.Name), tvs) {
				add(it, nil, 2)
			}
		}
	}

	out := make([]*hit, 0, len(best))
	for _, x := range best {
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		if out[i].Num != out[j].Num && out[i].Num > 0 && out[j].Num > 0 {
			return out[i].Num < out[j].Num
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > 12 {
		out = out[:12]
	}
	resp := map[string]any{"channels": out}
	if guideErr != "" {
		resp["guide_error"] = guideErr
	}
	writeJSON(w, http.StatusOK, resp)
}

// terms splits "a|b|c" into normalised, de-duplicated search terms. Very
// short terms (abbreviations like "MU") would match everything, so they go.
func terms(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, t := range strings.Split(s, "|") {
		n := xtream.Normalize(t)
		if len(strings.TrimSpace(n)) < 3 || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
		if len(out) >= 12 {
			break
		}
	}
	return out
}

func containsAny(norm string, list []string) bool {
	for _, t := range list {
		if strings.Contains(norm, t) {
			return true
		}
	}
	return false
}

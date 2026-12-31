package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"silo-plugin-xtream/xtream"
)

// Recently watched channels, one list per Silo user and profile, kept in the
// plugin's state on the Silo server so every device signed in as that person
// (Omniplay on a phone and on a TV) shows the same "Recently watched" row.

const (
	recentsKey   = "recents"
	maxRecents   = 30
	maxRecentsIn = 8 << 10
)

// Recent is one channel someone watched.
type Recent struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Num  int64  `json:"num,omitempty"`
	At   int64  `json:"at"`
	// Icon is filled in on the way out with a fresh proxied logo link.
	Icon string `json:"icon,omitempty"`
}

var recentStore struct {
	mu     sync.Mutex
	loaded bool
	saving bool
	lists  map[string][]Recent
}

// recentsOwner keys a list by Silo user and profile, so profiles on one
// account keep their own lists.
func recentsOwner(v viewer) string {
	return strconv.Itoa(v.id) + "/" + strings.ToLower(v.profile)
}

// loadRecents reads the saved lists once. Callers hold recentStore.mu.
func (h *Handler) loadRecents(ctx context.Context) {
	if recentStore.loaded {
		return
	}
	if recentStore.lists == nil {
		recentStore.lists = map[string][]Recent{}
	}
	if h.Store == nil {
		recentStore.loaded = true
		return
	}
	raw, ok, err := h.Store.Read(ctx, recentsKey)
	if err != nil {
		return // try again next time
	}
	recentStore.loaded = true
	if ok && len(raw) > 0 {
		var saved map[string][]Recent
		if json.Unmarshal(raw, &saved) == nil {
			for k, list := range saved {
				if _, seen := recentStore.lists[k]; !seen {
					recentStore.lists[k] = list
				}
			}
		}
	}
}

// saveRecentsLater writes the lists after a short pause, so channel
// surfing costs one write. Callers hold recentStore.mu.
func (h *Handler) saveRecentsLater() {
	if h.Store == nil || recentStore.saving {
		return
	}
	recentStore.saving = true
	go func() {
		time.Sleep(2 * time.Second)
		recentStore.mu.Lock()
		raw, _ := json.Marshal(recentStore.lists)
		recentStore.saving = false
		recentStore.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = h.Store.Write(ctx, recentsKey, raw)
	}()
}

// recentsGet lists the viewer's recent channels, newest first, with fresh
// logo links when the provider is reachable.
func (h *Handler) recentsGet(w http.ResponseWriter, r *http.Request, c *xtream.Client, v viewer) {
	recentStore.mu.Lock()
	h.loadRecents(r.Context())
	list := append([]Recent(nil), recentStore.lists[scopedOwner(r.Context(), v)]...)
	recentStore.mu.Unlock()
	if c != nil && len(list) > 0 {
		if items, err := h.items(r.Context(), c, xtream.Live); err == nil {
			byID := make(map[string]item, len(items))
			for _, it := range items {
				byID[it.ID] = it
			}
			for i := range list {
				if it, ok := byID[list[i].ID]; ok {
					list[i].Icon = h.icon(it.rawIcon)
					if it.Name != "" {
						list[i].Name = it.Name
					}
					if it.Num > 0 {
						list[i].Num = it.Num
					}
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list, "storage": h.Store != nil})
}

// recentsPost records a channel ({"id","name","num"}), or with
// {"clear":true} empties the viewer's list.
func (h *Handler) recentsPost(w http.ResponseWriter, r *http.Request, v viewer) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRecentsIn+1))
	if err != nil || len(body) > maxRecentsIn {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "too large"})
		return
	}
	var in struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Num   int64  `json:"num"`
		Clear bool   `json:"clear"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "not valid JSON"})
		return
	}
	in.ID = strings.TrimSpace(in.ID)
	if !in.Clear && (in.ID == "" || len(in.ID) > 64) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return
	}
	if len(in.Name) > 200 {
		in.Name = in.Name[:200]
	}
	owner := scopedOwner(r.Context(), v)
	recentStore.mu.Lock()
	h.loadRecents(r.Context())
	var list []Recent
	if !in.Clear {
		list = append(list, Recent{ID: in.ID, Name: in.Name, Num: in.Num, At: time.Now().Unix()})
		for _, old := range recentStore.lists[owner] {
			if old.ID != in.ID && len(list) < maxRecents {
				list = append(list, old)
			}
		}
	}
	if len(list) == 0 {
		delete(recentStore.lists, owner)
	} else {
		recentStore.lists[owner] = list
	}
	h.saveRecentsLater()
	out := append([]Recent(nil), list...)
	recentStore.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"items": out, "storage": h.Store != nil})
}

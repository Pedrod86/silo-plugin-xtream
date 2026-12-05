package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// The watch history: what each person watched and for how long. Finished
// streams are collected every half minute, added to each person's totals
// and kept, newest last, in the plugin's state on the Silo server.

const (
	historyKey = "history"
	maxHistory = 800
)

var histStore struct {
	mu     sync.Mutex
	loaded bool
	items  []Watch
}

var panelOnce sync.Once

// startPanel begins collecting finished streams in the background.
func (h *Handler) startPanel() {
	panelOnce.Do(func() {
		go func() {
			t := time.NewTicker(30 * time.Second)
			defer t.Stop()
			for range t.C {
				h.collect()
			}
		}()
	})
}

// collect files finished streams into the history and people's totals.
func (h *Handler) collect() {
	ended := tracker.takeEnded()
	if len(ended) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	shareStore.mu.Lock()
	h.loadSharing(ctx)
	for _, w := range ended {
		if u := shareStore.data.Users[strconv.Itoa(w.User)]; u != nil {
			if d := w.End - w.Start; d > 0 {
				u.Watched += d
			}
			if w.End >= u.LastAt {
				u.Last, u.LastAt = w.Title, w.End
			}
		}
	}
	h.saveSharingLater()
	shareStore.mu.Unlock()

	histStore.mu.Lock()
	h.loadHistory(ctx)
	histStore.items = append(histStore.items, ended...)
	if n := len(histStore.items); n > maxHistory {
		histStore.items = append([]Watch(nil), histStore.items[n-maxHistory:]...)
	}
	raw, _ := json.Marshal(histStore.items)
	histStore.mu.Unlock()
	if h.Store != nil {
		_ = h.Store.Write(ctx, historyKey, raw)
	}
}

// loadHistory reads the saved history once. Callers hold histStore.mu.
func (h *Handler) loadHistory(ctx context.Context) {
	if histStore.loaded {
		return
	}
	if h.Store == nil {
		histStore.loaded = true
		return
	}
	raw, ok, err := h.Store.Read(ctx, historyKey)
	if err != nil {
		return
	}
	histStore.loaded = true
	if ok && len(raw) > 0 {
		var items []Watch
		if json.Unmarshal(raw, &items) == nil {
			// Anything collected before the read finished goes after.
			histStore.items = append(items, histStore.items...)
		}
	}
}

// historyGet lists the watch history, newest first, optionally for one
// person (?user=ID).
func (h *Handler) historyGet(w http.ResponseWriter, r *http.Request, v viewer) {
	if !v.admin {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "only Silo admins can see the watch history"})
		return
	}
	h.collect()
	user, _ := strconv.Atoi(r.URL.Query().Get("user"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > maxHistory {
		limit = 300
	}
	histStore.mu.Lock()
	h.loadHistory(r.Context())
	out := make([]Watch, 0, limit)
	for i := len(histStore.items) - 1; i >= 0 && len(out) < limit; i-- {
		if it := histStore.items[i]; user == 0 || it.User == user {
			out = append(out, it)
		}
	}
	histStore.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"items": out, "storage": h.Store != nil})
}

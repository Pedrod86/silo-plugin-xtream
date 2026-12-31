package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"silo-plugin-xtream/xtream"
)

// Store keeps small values on the Silo server (the plugin's instance state),
// so channel edits are the same on every device.
type Store interface {
	Read(ctx context.Context, key string) ([]byte, bool, error)
	Write(ctx context.Context, key string, value []byte) error
}

// Edits are an admin's changes to the provider's line-up: renamed and hidden
// channels and groups, channels moved to another group, new groups, and the
// order of groups and of channels within a group.
type Edits struct {
	Channels   map[string]ChannelEdit `json:"channels,omitempty"`
	Groups     map[string]GroupEdit   `json:"groups,omitempty"`
	NewGroups  []NewGroup             `json:"new_groups,omitempty"`
	GroupOrder []string               `json:"group_order,omitempty"`
	Order      map[string][]string    `json:"order,omitempty"`
}

type ChannelEdit struct {
	Name  string `json:"name,omitempty"`
	Group string `json:"group,omitempty"`
	Hide  bool   `json:"hide,omitempty"`
	Num   int64  `json:"num,omitempty"`
}

type GroupEdit struct {
	Name string `json:"name,omitempty"`
	Hide bool   `json:"hide,omitempty"`
}

// NewGroup is a group the admin made; its id starts with "my-".
type NewGroup struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

const (
	editsKeyPrefix = "edits:"
	maxEditsBytes  = 240 << 10
	maxNameLen     = 120
)

func editsKey(k xtream.Kind) string { return editsKeyPrefix + string(k) }

type editsState struct {
	mu      sync.Mutex
	loaded  map[xtream.Kind]bool
	edits   map[xtream.Kind]*Edits
	version int
	retry   time.Time
}

var editStore = editsState{loaded: map[xtream.Kind]bool{}, edits: map[xtream.Kind]*Edits{}}

// edits returns the saved edits for a kind (nil when there are none).
func (h *Handler) edits(ctx context.Context, k xtream.Kind) (*Edits, int) {
	k = scopedKind(ctx, k)
	editStore.mu.Lock()
	defer editStore.mu.Unlock()
	if editStore.loaded[k] || h.Store == nil || time.Now().Before(editStore.retry) {
		return editStore.edits[k], editStore.version
	}
	raw, found, err := h.Store.Read(ctx, editsKey(k))
	if err != nil {
		// Try again in a minute rather than on every request.
		editStore.retry = time.Now().Add(time.Minute)
		return editStore.edits[k], editStore.version
	}
	editStore.loaded[k] = true
	if found && len(raw) > 0 {
		var e Edits
		if json.Unmarshal(raw, &e) == nil {
			editStore.edits[k] = &e
			editStore.version++
		}
	}
	return editStore.edits[k], editStore.version
}

func (e *Edits) groupName(id, orig string) string {
	if e != nil {
		if g, ok := e.Groups[id]; ok && g.Name != "" {
			return g.Name
		}
		for _, n := range e.NewGroups {
			if n.ID == id {
				return n.Name
			}
		}
	}
	return orig
}

func (e *Edits) groupHidden(id string) bool {
	return e != nil && e.Groups[id].Hide
}

// apply returns the items with the edits applied. Hidden channels go unless
// keepHidden; the second result marks which ones are hidden.
func (e *Edits) apply(raw []item, keepHidden bool) ([]item, map[string]bool) {
	if e == nil || len(e.Channels) == 0 {
		return raw, nil
	}
	out := make([]item, 0, len(raw))
	hidden := map[string]bool{}
	for _, it := range raw {
		ce, ok := e.Channels[it.ID]
		if !ok {
			out = append(out, it)
			continue
		}
		if ce.Hide {
			hidden[it.ID] = true
			if !keepHidden {
				continue
			}
		}
		if ce.Name != "" {
			it.Name = ce.Name
			it.lower = strings.ToLower(ce.Name)
		}
		if ce.Group != "" {
			it.cat = ce.Group
		}
		if ce.Num > 0 {
			it.Num = ce.Num
		}
		out = append(out, it)
	}
	return out, hidden
}

// ordered puts a group's channels in the saved order, then the rest as they came.
func (e *Edits) ordered(group string, list []item) []item {
	if e == nil || len(e.Order[group]) == 0 {
		return list
	}
	pos := map[string]int{}
	for i, id := range e.Order[group] {
		pos[id] = i
	}
	n := len(e.Order[group])
	type keyed struct {
		it item
		k  int
	}
	tmp := make([]keyed, len(list))
	for i, it := range list {
		k, ok := pos[it.ID]
		if !ok {
			k = n + i
		}
		tmp[i] = keyed{it, k}
	}
	sort.SliceStable(tmp, func(i, j int) bool { return tmp[i].k < tmp[j].k })
	out := make([]item, len(list))
	for i := range tmp {
		out[i] = tmp[i].it
	}
	return out
}

// groupOut is one group in the editor.
type groupOut struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Orig   string `json:"orig,omitempty"`
	Count  int    `json:"count"`
	Hidden bool   `json:"hidden,omitempty"`
	Custom bool   `json:"custom,omitempty"`
}

// groups lists every group (hidden ones too when all), named and ordered by the edits.
func (h *Handler) groups(ctx context.Context, c *xtream.Client, k xtream.Kind, set Settings, all bool) ([]groupOut, error) {
	cats, err := c.Categories(ctx, k, false)
	if err != nil {
		return nil, err
	}
	raw, err := h.rawItems(ctx, c, k)
	if err != nil {
		return nil, err
	}
	e, _ := h.edits(ctx, k)
	items, _ := e.apply(raw, false)
	counts := map[string]int{}
	for _, it := range items {
		counts[it.cat]++
	}
	var out []groupOut
	for _, cat := range cats {
		id, name := string(cat.ID), string(cat.Name)
		if hidden(set, name) {
			continue
		}
		g := groupOut{ID: id, Name: e.groupName(id, name), Count: counts[id], Hidden: e.groupHidden(id)}
		if g.Name != name {
			g.Orig = name
		}
		if !all && (g.Hidden || g.Count == 0) {
			continue
		}
		out = append(out, g)
	}
	if e != nil {
		for _, n := range e.NewGroups {
			g := groupOut{ID: n.ID, Name: e.groupName(n.ID, n.Name), Count: counts[n.ID], Hidden: e.groupHidden(n.ID), Custom: true}
			if !all && (g.Hidden || g.Count == 0) {
				continue
			}
			out = append(out, g)
		}
		if len(e.GroupOrder) > 0 {
			pos := map[string]int{}
			for i, id := range e.GroupOrder {
				pos[id] = i
			}
			n := len(e.GroupOrder)
			idx := map[string]int{}
			for i, g := range out {
				idx[g.ID] = i
			}
			sort.SliceStable(out, func(i, j int) bool {
				a, ok := pos[out[i].ID]
				if !ok {
					a = n + idx[out[i].ID]
				}
				b, ok := pos[out[j].ID]
				if !ok {
					b = n + idx[out[j].ID]
				}
				return a < b
			})
		}
	}
	return out, nil
}

// editsGet serves the editor: the saved edits and every group.
func (h *Handler) editsGet(w http.ResponseWriter, r *http.Request, c *xtream.Client, set Settings) {
	k, ok := kindOf(w, r)
	if !ok {
		return
	}
	groups, err := h.groups(r.Context(), c, k, set, true)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	e, _ := h.edits(r.Context(), k)
	if e == nil {
		e = &Edits{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"edits": e, "groups": groups, "storage": h.Store != nil})
}

// editChannels lists one group's channels for the editor, hidden ones included.
func (h *Handler) editChannels(w http.ResponseWriter, r *http.Request, c *xtream.Client) {
	k, ok := kindOf(w, r)
	if !ok {
		return
	}
	group := r.URL.Query().Get("group")
	raw, err := h.rawItems(r.Context(), c, k)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	orig := make(map[string]string, len(raw))
	for _, it := range raw {
		orig[it.ID] = it.Name
	}
	e, _ := h.edits(r.Context(), k)
	items, hiddenSet := e.apply(raw, true)
	var list []item
	for _, it := range items {
		if it.cat == group {
			list = append(list, it)
		}
	}
	list = e.ordered(group, list)
	out := make([]map[string]any, 0, len(list))
	for _, it := range list {
		m := map[string]any{"id": it.ID, "name": it.Name}
		if o := orig[it.ID]; o != it.Name {
			m["orig"] = o
		}
		if it.Num > 0 {
			m["num"] = it.Num
		}
		if hiddenSet[it.ID] {
			m["hidden"] = true
		}
		if ic := h.icon(it.rawIcon); ic != "" {
			m["icon"] = ic
		}
		out = append(out, m)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// editsPost saves the edits (admins only; the route itself is admin-only).
func (h *Handler) editsPost(w http.ResponseWriter, r *http.Request, v viewer) {
	if !v.admin {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "only Silo admins can edit channels"})
		return
	}
	k, ok := kindOf(w, r)
	if !ok {
		return
	}
	if h.Store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "this Silo server can't store plugin data; update Silo to save channel edits"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxEditsBytes+1))
	if err != nil || len(body) > maxEditsBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "too many edits to save at once"})
		return
	}
	var e Edits
	if err := json.Unmarshal(body, &e); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "edits aren't valid JSON"})
		return
	}
	if err := e.clean(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	k = scopedKind(r.Context(), k)
	clean, _ := json.Marshal(e)
	if err := h.Store.Write(r.Context(), editsKey(k), clean); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Silo didn't save the edits: " + err.Error()})
		return
	}
	editStore.mu.Lock()
	editStore.edits[k] = &e
	editStore.loaded[k] = true
	editStore.version++
	editStore.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// clean trims names, drops empty entries and checks the new groups.
func (e *Edits) clean() error {
	trim := func(s string) string {
		s = strings.TrimSpace(oneLine(s))
		if len([]rune(s)) > maxNameLen {
			s = string([]rune(s)[:maxNameLen])
		}
		return s
	}
	for id, ce := range e.Channels {
		ce.Name, ce.Group = trim(ce.Name), strings.TrimSpace(ce.Group)
		if ce.Num < 0 {
			ce.Num = 0
		}
		if ce == (ChannelEdit{}) {
			delete(e.Channels, id)
			continue
		}
		e.Channels[id] = ce
	}
	for id, g := range e.Groups {
		g.Name = trim(g.Name)
		if g == (GroupEdit{}) {
			delete(e.Groups, id)
			continue
		}
		e.Groups[id] = g
	}
	seen := map[string]bool{}
	var groups []NewGroup
	for _, n := range e.NewGroups {
		n.Name = trim(n.Name)
		if !strings.HasPrefix(n.ID, "my-") || len(n.ID) > 40 || n.Name == "" || seen[n.ID] {
			continue
		}
		seen[n.ID] = true
		groups = append(groups, n)
	}
	if len(groups) > 200 {
		return errors.New("too many new groups")
	}
	e.NewGroups = groups
	for g, ids := range e.Order {
		if len(ids) == 0 {
			delete(e.Order, g)
		}
	}
	return nil
}

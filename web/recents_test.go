package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type memStore struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (s *memStore) Read(_ context.Context, k string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[k]
	return v, ok, nil
}

func (s *memStore) Write(_ context.Context, k string, v []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[k] = v
	return nil
}

func TestRecentsSharedAcrossDevices(t *testing.T) {
	recentStore.mu.Lock()
	recentStore.loaded, recentStore.lists = false, nil
	recentStore.mu.Unlock()
	h, _, _ := setup(t, Settings{Access: "everyone"})
	h.Store = &memStore{m: map[string][]byte{}}
	post := func(body string, user string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/v2/plugin-content/plugins/7/xtream/api/recents", strings.NewReader(body))
		r.Header.Set("X-Silo-User-Id", user)
		r.Header.Set("X-Silo-User-Role", "user")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := post(`{"id":"11","name":"ITV1","num":2}`, "2"); w.Code != 200 {
		t.Fatalf("post %d %s", w.Code, w.Body)
	}
	post(`{"id":"10","name":"BBC One","num":1}`, "2")
	post(`{"id":"11","name":"ITV1","num":2}`, "2")
	post(`{"id":"10","name":"BBC One","num":1}`, "3")

	w := get(h, "/api/recents", map[string]string{"X-Silo-User-Id": "2", "X-Silo-User-Role": "user"})
	var out struct{ Items []Recent }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
		t.Fatalf("get %d %s", w.Code, w.Body)
	}
	if len(out.Items) != 2 || out.Items[0].ID != "11" || out.Items[1].ID != "10" {
		t.Fatalf("order %+v", out.Items)
	}
	if out.Items[1].Icon == "" {
		t.Errorf("BBC One has no fresh logo link")
	}
	if w := post(`{"clear":true}`, "2"); w.Code != 200 || strings.Contains(w.Body.String(), `"id"`) {
		t.Errorf("clear %d %s", w.Code, w.Body)
	}
	w = get(h, "/api/recents", map[string]string{"X-Silo-User-Id": "3", "X-Silo-User-Role": "user"})
	if !strings.Contains(w.Body.String(), "BBC One") {
		t.Errorf("other person's list lost: %s", w.Body)
	}
}

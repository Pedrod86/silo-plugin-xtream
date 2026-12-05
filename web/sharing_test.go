package web

import (
	"context"
	"testing"
	"time"
)

func TestPolicyExpiry(t *testing.T) {
	shareStore.mu.Lock()
	shareStore.loaded = true
	shareStore.data = Sharing{Mode: "everyone", Users: map[string]*ShareUser{
		"2": {Name: "amy", Expires: time.Now().Add(-time.Hour).Unix()},
		"3": {Name: "ben", Expires: time.Now().Add(time.Hour).Unix()},
	}}
	shareStore.mu.Unlock()
	t.Cleanup(func() {
		shareStore.mu.Lock()
		shareStore.data = Sharing{}
		shareStore.mu.Unlock()
	})
	h := &Handler{}
	set := Settings{Access: "admins", Name: "IPTV"}
	if p := h.policyFor(context.Background(), viewer{id: 2, name: "amy"}, set); p.allowed || !p.expired {
		t.Fatalf("expired person allowed: %+v", p)
	}
	if p := h.policyFor(context.Background(), viewer{id: 3, name: "ben"}, set); !p.allowed || p.expires == 0 {
		t.Fatalf("person within their dates refused: %+v", p)
	}
	if p := h.policyFor(context.Background(), viewer{id: 9, admin: true}, set); !p.allowed {
		t.Fatal("admin refused")
	}
}

package web

import (
	"strings"
	"testing"
	"time"
)

func TestStreamLimitStopsOldest(t *testing.T) {
	var s streams
	amy := viewer{id: 2, name: "amy"}
	if err := s.start(amy, "A", "Channel A", "live", 1, 0); err != nil {
		t.Fatal(err)
	}
	s.child("A", []string{"seg1"})
	if msg := s.touch(amy, "seg1", 1, 0); msg != "" {
		t.Fatalf("segment of a playing stream refused: %s", msg)
	}
	// Flicking to another channel stops the first.
	if err := s.start(amy, "B", "Channel B", "live", 1, 0); err != nil {
		t.Fatal(err)
	}
	if msg := s.touch(amy, "seg1", 1, 0); !strings.Contains(msg, "Stopped") {
		t.Fatalf("old stream still plays: %q", msg)
	}
	if msg := s.touch(amy, "B", 1, 0); msg != "" {
		t.Fatalf("new stream refused: %s", msg)
	}
	// Logos and posters aren't streams.
	if msg := s.touch(amy, "logo", 1, 0); msg != "" {
		t.Fatalf("logo refused: %s", msg)
	}
	if n := len(s.now()); n != 1 {
		t.Fatalf("playing now = %d, want 1", n)
	}
}

func TestStreamTotalLimit(t *testing.T) {
	var s streams
	amy, ben := viewer{id: 2}, viewer{id: 3}
	if err := s.start(amy, "A", "A", "live", 0, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.start(ben, "B", "B", "live", 0, 1); err == nil {
		t.Fatal("second person started past the total limit")
	}
	// Amy can still switch: her own stream makes room.
	if err := s.start(amy, "C", "C", "live", 0, 1); err != nil {
		t.Fatal(err)
	}
}

func TestStreamResumeOverLimit(t *testing.T) {
	var s streams
	amy := viewer{id: 2}
	_ = s.start(amy, "A", "A", "live", 1, 0)
	_ = s.start(amy, "B", "B", "live", 1, 0)
	// A went quiet long ago (paused), then B started; A's stop message wins.
	if msg := s.touch(amy, "A", 1, 0); msg == "" {
		t.Fatal("stopped stream resumed")
	}
	// Admin stop.
	if !s.stop(streamID(streamKey{2, "B"})) {
		t.Fatal("stop didn't find the stream")
	}
	if msg := s.touch(amy, "B", 1, 0); !strings.Contains(msg, "admin") {
		t.Fatalf("stopped stream plays: %q", msg)
	}
	// Idle streams stop counting.
	s.mu.Lock()
	for _, p := range s.active {
		p.last = time.Now().Add(-time.Hour)
	}
	s.mu.Unlock()
	if n := len(s.now()); n != 0 {
		t.Fatalf("idle streams still listed: %d", n)
	}
}

func TestStreamRoot(t *testing.T) {
	if got := streamRoot("p/abc.m3u8"); got != "abc" {
		t.Fatalf("got %q", got)
	}
	if got := streamRoot("http://x/live.m3u8"); got != "" {
		t.Fatalf("direct link has a root: %q", got)
	}
}

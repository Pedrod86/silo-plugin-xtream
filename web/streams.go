package web

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// Stream limits.
//
// A stream starts when someone asks /api/play for something to watch. The
// proxy URL it gets back is the stream's root; every playlist and segment the
// player then fetches through the proxy is traced back to that root, so the
// plugin knows who is still watching what. A stream counts as playing while
// its player keeps fetching (live players refresh every few seconds).
//
// When a person starts one stream more than they're allowed, their oldest
// stream stops: flicking through channels just works, and a second device
// takes over from the first.

const (
	// streamIdle is how long a stream counts as playing after its last fetch.
	streamIdle = 45 * time.Second
	// childTTL is how long a segment or sub-playlist remembers its stream.
	childTTL = 3 * time.Minute
	// rootTTL is how long a started stream's link keeps its stream.
	rootTTL = 12 * time.Hour
)

type streamKey struct {
	user int
	root string
}

type playing struct {
	user    int
	name    string
	title   string
	kind    string
	started time.Time
	last    time.Time
}

// Watch is one finished (or current) stream in the watch history.
type Watch struct {
	User  int    `json:"user"`
	Name  string `json:"name,omitempty"`
	Title string `json:"title"`
	Kind  string `json:"kind,omitempty"`
	Start int64  `json:"start"`
	End   int64  `json:"end"`
	// Why is set when the stream didn't end by itself: "limit", "admin"
	// or "access".
	Why string `json:"why,omitempty"`
}

type rootInfo struct {
	title string
	kind  string
	seen  time.Time
}

type childInfo struct {
	root string
	seen time.Time
}

// streams tracks who is playing what. The zero value is ready to use.
type streams struct {
	mu      sync.Mutex
	roots   map[string]rootInfo
	kids    map[string]childInfo
	active  map[streamKey]*playing
	stopped map[streamKey]string
	swept   time.Time
	// ended are finished streams not yet handed to the history.
	ended []Watch
}

// PlayingNow is a stream someone is watching, for the admin's list.
type PlayingNow struct {
	ID      string `json:"id"`
	User    int    `json:"user"`
	Name    string `json:"name"`
	Title   string `json:"title"`
	Kind    string `json:"kind,omitempty"`
	Started int64  `json:"started"`
}

// finish moves a stream from playing to the history. Callers hold s.mu.
func (s *streams) finish(k streamKey, why string) {
	p := s.active[k]
	if p == nil {
		return
	}
	delete(s.active, k)
	if p.last.Sub(p.started) >= 5*time.Second || why != "" {
		s.ended = append(s.ended, Watch{User: p.user, Name: p.name, Title: p.title, Kind: p.kind, Start: p.started.Unix(), End: p.last.Unix(), Why: why})
		if len(s.ended) > 1000 {
			s.ended = s.ended[len(s.ended)-1000:]
		}
	}
}

// takeEnded sweeps idle streams and returns the streams that finished since
// the last call.
func (s *streams) takeEnded() []Watch {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	s.swept = time.Time{}
	s.sweep(time.Now())
	out := s.ended
	s.ended = nil
	return out
}

// errLimit is shown when a stream can't start.
type errLimit struct{ msg string }

func (e errLimit) Error() string { return e.msg }

func (s *streams) init() {
	if s.roots == nil {
		s.roots = map[string]rootInfo{}
		s.kids = map[string]childInfo{}
		s.active = map[streamKey]*playing{}
		s.stopped = map[streamKey]string{}
	}
}

func (s *streams) sweep(now time.Time) {
	if now.Sub(s.swept) < 20*time.Second {
		return
	}
	s.swept = now
	for k, v := range s.kids {
		if now.Sub(v.seen) > childTTL {
			delete(s.kids, k)
		}
	}
	for k, v := range s.roots {
		if now.Sub(v.seen) > rootTTL {
			delete(s.roots, k)
		}
	}
	for k, v := range s.active {
		if now.Sub(v.last) > streamIdle {
			s.finish(k, "")
		}
	}
	if len(s.stopped) > 500 {
		s.stopped = map[streamKey]string{}
	}
}

// rootOf returns the stream a proxy token belongs to, or "" for things that
// aren't streams (channel logos, posters).
func (s *streams) rootOf(tok string, now time.Time) string {
	if r, ok := s.roots[tok]; ok {
		r.seen = now
		s.roots[tok] = r
		return tok
	}
	if c, ok := s.kids[tok]; ok {
		if _, ok := s.roots[c.root]; ok {
			return c.root
		}
	}
	return ""
}

// child records that a playlist listed these tokens, so fetching them counts
// as watching the playlist's stream.
func (s *streams) child(parent string, toks []string) {
	if len(toks) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	now := time.Now()
	root := s.rootOf(parent, now)
	if root == "" {
		return
	}
	for _, t := range toks {
		s.kids[t] = childInfo{root: root, seen: now}
	}
}

func (s *streams) mine(user int, except string, now time.Time) []*playing {
	var out []*playing
	for k, p := range s.active {
		if k.user == user && k.root != except && now.Sub(p.last) <= streamIdle {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].started.Before(out[j].started) })
	return out
}

func (s *streams) others(user int, now time.Time) int {
	n := 0
	for k, p := range s.active {
		if k.user != user && now.Sub(p.last) <= streamIdle {
			n++
		}
	}
	return n
}

func (s *streams) keyOf(p *playing) streamKey {
	for k, v := range s.active {
		if v == p {
			return k
		}
	}
	return streamKey{}
}

// start begins a stream for a person, stopping their oldest streams if this
// one would go over their limit. perUser and total are 0 for no limit.
func (s *streams) start(v viewer, root, title, kind string, perUser, total int) error {
	if v.id <= 0 || root == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	now := time.Now()
	s.sweep(now)
	k := streamKey{v.id, root}
	delete(s.stopped, k)
	mine := s.mine(v.id, root, now)
	drop := 0
	if perUser > 0 && len(mine) >= perUser {
		drop = len(mine) - perUser + 1
	}
	if total > 0 {
		over := s.others(v.id, now) + len(mine) - drop + 1 - total
		if over > 0 {
			if over > len(mine)-drop {
				return errLimit{fmt.Sprintf("All %d streams are in use right now. Try again when someone stops watching.", total)}
			}
			drop += over
		}
	}
	why := fmt.Sprintf("Stopped because you started watching something else and all %d streams were in use.", total)
	if perUser > 0 && len(mine) >= perUser {
		why = "Stopped because you started watching something else (your limit is " + plural(perUser, "stream") + " at once)."
	}
	for _, p := range mine[:drop] {
		ok := s.keyOf(p)
		s.finish(ok, "limit")
		s.stopped[ok] = why
	}
	s.roots[root] = rootInfo{title: title, kind: kind, seen: now}
	p := s.active[k]
	if p == nil {
		p = &playing{user: v.id, started: now}
		s.active[k] = p
	}
	p.name, p.title, p.kind, p.last = v.label(), title, kind, now
	return nil
}

// touch records a proxy fetch. It returns a message when the fetch must be
// refused: the stream was stopped, or it is coming back after a pause and
// the person is already at their limit.
func (s *streams) touch(v viewer, tok string, perUser, total int) string {
	if v.id <= 0 {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	now := time.Now()
	s.sweep(now)
	root := s.rootOf(tok, now)
	if root == "" {
		return ""
	}
	k := streamKey{v.id, root}
	if msg, ok := s.stopped[k]; ok {
		return msg
	}
	p := s.active[k]
	if p == nil || now.Sub(p.last) > streamIdle {
		if perUser > 0 && len(s.mine(v.id, root, now)) >= perUser {
			return "You're already watching " + plural(perUser, "stream") + ", your limit. Stop one to carry on with this."
		}
		if total > 0 && s.others(v.id, now)+len(s.mine(v.id, root, now)) >= total {
			return fmt.Sprintf("All %d streams are in use right now.", total)
		}
		if p == nil {
			p = &playing{user: v.id, started: now, title: s.roots[root].title, kind: s.roots[root].kind}
			s.active[k] = p
		}
	}
	p.name, p.last = v.label(), now
	return ""
}

// stop ends a stream from the admin's list. id is "user:root".
func (s *streams) stop(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	for k := range s.active {
		if streamID(k) == id {
			s.finish(k, "admin")
			s.stopped[k] = "Your Silo admin stopped this stream."
			return true
		}
	}
	return false
}

// stopUser ends every stream of a person who lost access.
func (s *streams) stopUser(user int, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	for k := range s.active {
		if k.user == user {
			s.finish(k, "access")
			s.stopped[k] = why
		}
	}
}

func streamID(k streamKey) string { return fmt.Sprintf("%d:%s", k.user, k.root) }

// now lists the streams playing right now, newest first.
func (s *streams) now() []PlayingNow {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	t := time.Now()
	out := []PlayingNow{}
	for k, p := range s.active {
		if t.Sub(p.last) <= streamIdle {
			out = append(out, PlayingNow{ID: streamID(k), User: k.user, Name: p.name, Title: p.title, Kind: p.kind, Started: p.started.Unix()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started > out[j].Started })
	return out
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

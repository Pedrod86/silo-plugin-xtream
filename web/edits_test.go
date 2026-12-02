package web

import "testing"

func TestEditsApplyAndOrder(t *testing.T) {
	raw := []item{
		{ID: "1", Name: "BBC One", cat: "uk", lower: "bbc one"},
		{ID: "2", Name: "ITV", cat: "uk", lower: "itv"},
		{ID: "3", Name: "Sky Sports", cat: "sport", lower: "sky sports"},
	}
	e := &Edits{
		Channels: map[string]ChannelEdit{
			"2": {Hide: true},
			"3": {Name: "Sky Sports Main Event", Group: "uk"},
		},
		Order: map[string][]string{"uk": {"3", "1"}},
	}
	got, hidden := e.apply(raw, false)
	if len(got) != 2 || !hidden["2"] {
		t.Fatalf("apply: %+v %v", got, hidden)
	}
	if got[1].Name != "Sky Sports Main Event" || got[1].cat != "uk" || got[1].lower != "sky sports main event" {
		t.Fatalf("rename/move: %+v", got[1])
	}
	ord := e.ordered("uk", got)
	if ord[0].ID != "3" || ord[1].ID != "1" {
		t.Fatalf("order: %+v", ord)
	}
	if raw[2].Name != "Sky Sports" {
		t.Fatal("apply changed the cached list")
	}
	var none *Edits
	if out, _ := none.apply(raw, false); len(out) != 3 {
		t.Fatal("nil edits")
	}
}

func TestEditsClean(t *testing.T) {
	e := &Edits{
		Channels:  map[string]ChannelEdit{"1": {Name: "  "}, "2": {Name: " News\n24 "}},
		Groups:    map[string]GroupEdit{"a": {}},
		NewGroups: []NewGroup{{ID: "bad", Name: "x"}, {ID: "my-1", Name: " Faves "}, {ID: "my-1", Name: "dup"}},
	}
	if err := e.clean(); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.Channels["1"]; ok || e.Channels["2"].Name != "News 24" || len(e.Groups) != 0 {
		t.Fatalf("clean: %+v", e)
	}
	if len(e.NewGroups) != 1 || e.NewGroups[0].Name != "Faves" {
		t.Fatalf("groups: %+v", e.NewGroups)
	}
}

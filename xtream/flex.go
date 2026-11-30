package xtream

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

// Xtream Codes panels are inconsistent about JSON types: the same field can
// be a number on one panel, a quoted string on another and null or "" on a
// third. These types accept all of them.

// Str is a string that also accepts numbers, booleans and null.
type Str string

func (s *Str) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*s = ""
		return nil
	}
	if b[0] == '"' {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*s = Str(strings.TrimSpace(v))
		return nil
	}
	if b[0] == '[' || b[0] == '{' {
		*s = ""
		return nil
	}
	*s = Str(string(b))
	return nil
}

func (s Str) String() string { return string(s) }

// Int is an int64 that also accepts numeric strings, "", null and floats.
type Int int64

func (n *Int) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*n = 0
		return nil
	}
	raw := string(b)
	if b[0] == '"' {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		raw = strings.TrimSpace(v)
	}
	if raw == "" || raw == "true" || raw == "false" || b[0] == '[' || b[0] == '{' {
		if raw == "true" {
			*n = 1
		} else {
			*n = 0
		}
		return nil
	}
	if i, err := strconv.ParseInt(raw, 10, 64); err == nil {
		*n = Int(i)
		return nil
	}
	if f, err := strconv.ParseFloat(raw, 64); err == nil {
		*n = Int(int64(f))
		return nil
	}
	*n = 0
	return nil
}

// Strs is a list of strings that also accepts a single string or null.
type Strs []string

func (s *Strs) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*s = nil
		return nil
	}
	if b[0] == '[' {
		var raw []Str
		if err := json.Unmarshal(b, &raw); err != nil {
			return nil
		}
		out := make([]string, 0, len(raw))
		for _, r := range raw {
			if r != "" {
				out = append(out, string(r))
			}
		}
		*s = out
		return nil
	}
	var one Str
	if err := one.UnmarshalJSON(b); err != nil {
		return err
	}
	if one != "" {
		*s = Strs{string(one)}
	}
	return nil
}

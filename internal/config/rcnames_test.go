package config

// tests/test_rcnames.py's ConfigTable cases: [remote_control].

import (
	"strings"
	"testing"
)

func TestParseRemoteControl(t *testing.T) {
	for _, raw := range []any{nil, map[string]any{}} {
		if r, err := ParseRemoteControl(raw); err != nil || r != (RemoteControlConfig{}) {
			t.Fatal(r, err)
		}
	}
	if r, err := ParseRemoteControl(map[string]any{"prefix": "  Home   lab "}); err != nil || r.Prefix != "Home lab" {
		t.Fatal(r, err)
	}
	for _, bad := range []any{"x", map[string]any{"prefix": strings.Repeat("x", 41)}, map[string]any{"prefix": "a\nb"},
		map[string]any{"prefix": int64(5)}, map[string]any{"name": "x"}} {
		if _, err := ParseRemoteControl(bad); err == nil {
			t.Error(bad)
		} else if _, ok := err.(*Error); !ok {
			t.Error(bad, err)
		}
	}
}

func TestRemoteControlTOMLRoundTrip(t *testing.T) {
	r := RemoteControlConfig{`lab "one"`}
	d, err := LoadsTOML("[remote_control]\n" + RemoteControlTOML(r))
	if err != nil {
		t.Fatal(err)
	}
	if back, err := ParseRemoteControl(d["remote_control"]); err != nil || back != r {
		t.Fatal(back, err)
	}
}

func TestParseReadsRemoteControl(t *testing.T) {
	d, err := LoadsTOML("domain = \"example.com\"\n[remote_control]\nprefix = \"lab\"\n")
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(d, nil, nil)
	if err != nil || c.RemoteControl.Prefix != "lab" {
		t.Fatal(c, err)
	}
}

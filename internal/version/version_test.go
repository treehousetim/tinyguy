package version

import "testing"

func TestParseDescribe(t *testing.T) {
	cases := map[string]Info{
		"v0.3.0-0-gabc123":        {Version: "v0.3.0", Tag: "v0.3.0", Commit: "abc123"},
		"v0.3.0-3-gabc123":        {Version: "v0.3.0+3", Tag: "v0.3.0", Ahead: 3, Commit: "abc123"},
		"v0.3.0-3-gabc123-dirty":  {Version: "v0.3.0+3-modified", Tag: "v0.3.0", Ahead: 3, Commit: "abc123", Modified: true},
		"v1.0.0-0-g0123abc-dirty": {Version: "v1.0.0-modified", Tag: "v1.0.0", Commit: "0123abc", Modified: true},
	}
	for in, want := range cases {
		if got, ok := ParseDescribe(in); !ok || got != want {
			t.Errorf("%s: %+v", in, got)
		}
	}
	for _, bad := range []string{"", "abc123", "v0.3-1-gabc"} {
		if _, ok := ParseDescribe(bad); ok {
			t.Error("accepted", bad)
		}
	}
}

func TestCurrentWithoutTags(t *testing.T) {
	old := Git
	defer func() { Git = old }()
	Git = func(args ...string) string {
		switch args[0] {
		case "rev-parse":
			return "abc1234"
		case "log":
			return "2026-12-11"
		}
		return ""
	}
	if v := Current(); v != (Info{Version: "unreleased", Commit: "abc1234", Date: "2026-12-11"}) {
		t.Fatalf("%+v", v)
	}
}

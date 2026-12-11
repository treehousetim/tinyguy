package pyjson

import "testing"

func TestDumpsMatchesPython(t *testing.T) {
	type copyT struct {
		Name  string `json:"name"`
		Added int    `json:"added"`
	}
	cases := []struct {
		v    any
		o    Options
		want string
	}{
		{map[string]any{"ok": true, "error": "x"}, Default, `{"error": "x", "ok": true}`},
		{NewOrdered("ok", false, "error", "caf\u00e9"), Default, "{\"ok\": false, \"error\": \"caf\\u00e9\"}"},
		{NewOrdered("ok", false, "error", "café"), Options{}, `{"ok": false, "error": "café"}`},
		{"\U0001F600", Default, "\"\\ud83d\\ude00\""},
		{[]any{}, Default, `[]`},
		{map[string]any{}, Options{Indent: 1}, `{}`},
		{NewOrdered("version", 1, "copies", []copyT{{"web", 1}}), Options{Indent: 1},
			"{\n \"version\": 1,\n \"copies\": [\n  {\n   \"name\": \"web\",\n   \"added\": 1\n  }\n ]\n}"},
		// A float with a whole-number value is written as an integer (Go's encoder drops the
		// difference before pyjson sees it).
		{[]any{1.0, 0.5, 1.5e-7, "a\x01<"}, Default, "[1, 0.5, 1.5e-07, \"a\\u0001<\"]"},
		{NewOrdered("b", 1, "a", 2), Options{SortKeys: true, Indent: 1}, "{\n \"a\": 2,\n \"b\": 1\n}"},
	}
	for _, c := range cases {
		got, err := Dumps(c.v, c.o)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != c.want {
			t.Errorf("Dumps(%#v) = %s, want %s", c.v, got, c.want)
		}
	}
}

func TestOrderedReplaceKeepsPlace(t *testing.T) {
	o := NewOrdered("a", 1, "b", 2)
	o.Set("a", 3)
	o.Delete("b")
	o.Set("c", 4)
	if s := String(o); s != `{"a": 3, "c": 4}` {
		t.Fatal(s)
	}
}

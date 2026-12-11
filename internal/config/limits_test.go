package config

import (
	"strings"
	"testing"
)

const gib = int64(1) << 30

func TestParseLimitValue(t *testing.T) {
	for in, want := range map[string]struct {
		v       LimitValue
		written string
	}{
		"50%":    {LimitValue{Pct: 50}, "50%"},
		" 10 % ": {LimitValue{Pct: 10}, "10%"},
		"95%":    {LimitValue{Pct: 95}, "95%"},
		"8G":     {LimitValue{Bytes: 8 * gib}, "8G"},
		"8g":     {LimitValue{Bytes: 8 * gib}, "8G"},
		"8GiB":   {LimitValue{Bytes: 8 * gib}, "8G"},
		"1.5G":   {LimitValue{Bytes: 3 * gib / 2}, "1.5G"},
		"512M":   {LimitValue{Bytes: 512 << 20}, "512M"},
		"1T":     {LimitValue{Bytes: 1 << 40}, "1T"},
	} {
		v, w, err := ParseLimitValue(in)
		if err != nil || v != want.v || w != want.written {
			t.Errorf("%q: %v %q %v", in, v, w, err)
		}
	}
	for _, bad := range []string{"", "9%", "96%", "100%", "50.5%", "511M", "1000", "abc", "8 GB of memory", "-1G", "1e3G",
		"99999999999999T"} {
		if _, _, err := ParseLimitValue(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestParseLimits(t *testing.T) {
	if l, err := ParseLimits(nil); err != nil || l != (LimitsConfig{}) {
		t.Fatal(l, err)
	}
	d, err := LoadsTOML("[limits]\nmemory_high = \"40%\"\nmemory_max = \"12g\"\nmemory_swap_max = \"\"\n")
	if err != nil {
		t.Fatal(err)
	}
	l, err := ParseLimits(d["limits"])
	if err != nil || l != (LimitsConfig{MemoryHigh: "40%", MemoryMax: "12G"}) {
		t.Fatal(l, err)
	}
	if e := l.Effective(); e != (LimitsConfig{"40%", "12G", "25%"}) {
		t.Fatal(e)
	}
	for text, msg := range map[string]string{
		"limits = 3\n":                         "limits must be a table: [limits]",
		"[limits]\nmemory = \"5G\"\n":          "[limits]: unknown key(s) memory (known: memory_high, memory_max, memory_swap_max)",
		"[limits]\nmemory_high = 50\n":         `[limits] memory_high must be a string such as "50%" or "8G"`,
		"[limits]\nmemory_max = \"5%\"\n":      "[limits] memory_max: a percentage must be from 10% to 95%",
		"[limits]\nmemory_swap_max = \"1M\"\n": "[limits] memory_swap_max: a size must be at least 512M",
	} {
		d, err := LoadsTOML(text)
		if err != nil {
			t.Fatal(text, err)
		}
		if _, err := ParseLimits(d["limits"]); err == nil || err.Error() != msg {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestLimitsTOMLReadsBack(t *testing.T) {
	for _, l := range []LimitsConfig{{}, {MemoryHigh: "40%"}, {"6G", "8G", "1.5G"}} {
		d, err := LoadsTOML("[limits]\n" + LimitsTOML(l))
		if err != nil {
			t.Fatal(err)
		}
		if back, err := ParseLimits(d["limits"]); err != nil || back != l {
			t.Fatal(l, back, err)
		}
	}
	if got := LimitsTOML(LimitsConfig{MemoryMax: "8G"}); got != "memory_high = \"\"\nmemory_max = \"8G\"\nmemory_swap_max = \"\"\n" {
		t.Fatalf("%q", got)
	}
}

func TestLimitsInTheMachineConfig(t *testing.T) {
	d, err := LoadsTOML("domain = \"example.com\"\n[limits]\nmemory_max = \"70%\"\n")
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(d, nil, nil)
	if err != nil || c.Limits != (LimitsConfig{MemoryMax: "70%"}) {
		t.Fatal(c, err)
	}
	d, _ = LoadsTOML("domain = \"example.com\"\n[limits]\nmemory_max = \"lots\"\n")
	if _, err := Parse(d, nil, nil); err == nil || !strings.HasPrefix(err.Error(), "[limits] memory_max:") {
		t.Fatal(err)
	}
}

func TestLimitBytes(t *testing.T) {
	ram := 16 * gib
	// the defaults: 50%, 65% and 25%, each rounded down to a whole MiB
	if b := (LimitsConfig{}).Bytes(ram); b != (LimitBytes{8 * gib, 10649 << 20, 4 * gib}) {
		t.Fatal(b)
	}
	// a size above the machine's memory is lowered to it; Clamped keeps high at or below max
	b := LimitsConfig{MemoryHigh: "20G", MemoryMax: "4G", MemorySwapMax: "1G"}.Bytes(ram)
	if b != (LimitBytes{16 * gib, 4 * gib, 1 * gib}) || b.Clamped() != (LimitBytes{4 * gib, 4 * gib, 1 * gib}) {
		t.Fatal(b, b.Clamped())
	}
}

func TestFormatBytes(t *testing.T) {
	for n, want := range map[int64]string{8 * gib: "8G", 10649 << 20: "10.4G", 512 << 20: "512M", 3 * gib / 2: "1.5G"} {
		if got := FormatBytes(n); got != want {
			t.Errorf("%d: %s, want %s", n, got, want)
		}
	}
}

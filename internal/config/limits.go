package config

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// LimitsConfig is the [limits] table: how much memory each person's processes may use
// together (their systemd user slice, user-<uid>.slice, which holds their terminal, their
// user manager and their rootless Docker's containers). Each value is a percentage of the
// machine's memory ("50%") or a size ("8G"); "" is the default (LimitDefaults).
//
//   - MemoryHigh: past it, the person's processes are slowed and their memory reclaimed.
//   - MemoryMax: past it, the kernel stops processes of that person only.
//   - MemorySwapMax: the most swap the person's processes may use.
//
// Only the Settings page's Machine tab writes the table (the root helper's
// limits_settings), and only when a value differs from its default, so a machine on the
// defaults has no table.
type LimitsConfig struct {
	MemoryHigh    string
	MemoryMax     string
	MemorySwapMax string
}

// LimitsKeys are [limits]'s keys.
var LimitsKeys = []string{"memory_high", "memory_max", "memory_swap_max"}

// LimitDefaults are the values used for an empty or missing key.
var LimitDefaults = LimitsConfig{MemoryHigh: "50%", MemoryMax: "65%", MemorySwapMax: "25%"}

// The bounds a value must be in: a percentage from LimitPctMin to LimitPctMax, a size of
// at least LimitSizeMin bytes (and, checked against the machine, not above its memory).
const (
	LimitPctMin  = 10
	LimitPctMax  = 95
	LimitSizeMin = 512 << 20
)

// Get is the value of key ("memory_high", "memory_max" or "memory_swap_max").
func (l LimitsConfig) Get(key string) string {
	switch key {
	case "memory_high":
		return l.MemoryHigh
	case "memory_max":
		return l.MemoryMax
	case "memory_swap_max":
		return l.MemorySwapMax
	}
	return ""
}

// Set sets the value of key.
func (l *LimitsConfig) Set(key, v string) {
	switch key {
	case "memory_high":
		l.MemoryHigh = v
	case "memory_max":
		l.MemoryMax = v
	case "memory_swap_max":
		l.MemorySwapMax = v
	}
}

// Effective is l with each empty value replaced by its default.
func (l LimitsConfig) Effective() LimitsConfig {
	out := l
	for _, k := range LimitsKeys {
		if out.Get(k) == "" {
			out.Set(k, LimitDefaults.Get(k))
		}
	}
	return out
}

// LimitValue is one value read: Pct > 0 for a percentage of the machine's memory, else
// Bytes.
type LimitValue struct {
	Pct   int
	Bytes int64
}

var (
	limitPctRE  = regexp.MustCompile(`^([0-9]+)\s*%$`)
	limitSizeRE = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)\s*([KMGTkmgt]?)(?:i?[Bb])?$`)
)

var limitUnits = map[string]float64{"": 1, "K": 1 << 10, "M": 1 << 20, "G": 1 << 30, "T": 1 << 40}

// ParseLimitValue reads a value: "N%" (a whole number from LimitPctMin to LimitPctMax), or
// a size: a number with an optional K, M, G or T (powers of 1024; "8G", "1.5G", "512M";
// a following "B" or "iB" is allowed) of at least 512M. It returns the value and its
// written form ("50%", "8G").
func ParseLimitValue(s string) (LimitValue, string, error) {
	s = strings.TrimSpace(s)
	if m := limitPctRE.FindStringSubmatch(s); m != nil {
		n, err := strconv.Atoi(m[1])
		if err != nil || n < LimitPctMin || n > LimitPctMax {
			return LimitValue{}, "", fmt.Errorf("a percentage must be from %d%% to %d%%", LimitPctMin, LimitPctMax)
		}
		return LimitValue{Pct: n}, fmt.Sprintf("%d%%", n), nil
	}
	m := limitSizeRE.FindStringSubmatch(s)
	if m == nil {
		return LimitValue{}, "", fmt.Errorf(`%q isn't a percentage ("50%%") or a size ("8G")`, s)
	}
	f, err := strconv.ParseFloat(m[1], 64)
	unit := strings.ToUpper(m[2])
	b := f * limitUnits[unit]
	if err != nil || math.IsInf(b, 0) || b > math.MaxInt64/2 {
		return LimitValue{}, "", fmt.Errorf("%q is too large", s)
	}
	if b < LimitSizeMin {
		return LimitValue{}, "", fmt.Errorf("a size must be at least 512M")
	}
	return LimitValue{Bytes: int64(b)}, m[1] + unit, nil
}

// ParseLimits reads [limits]: memory_high, memory_max and memory_swap_max, each a string
// ParseLimitValue reads, or "" for the default. The values come back in their written
// form. The checks that need the machine's memory are LimitsCheck's.
func ParseLimits(raw any) (LimitsConfig, error) {
	if raw == nil {
		return LimitsConfig{}, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return LimitsConfig{}, Errorf("limits must be a table: [limits]")
	}
	if unknown := unknownKeys(m, LimitsKeys); len(unknown) > 0 {
		return LimitsConfig{}, Errorf("[limits]: unknown key(s) %s (known: %s)", strings.Join(unknown, ", "),
			strings.Join(LimitsKeys, ", "))
	}
	var out LimitsConfig
	for _, k := range LimitsKeys {
		v := get(m, k, "")
		if v == nil {
			v = ""
		}
		s, ok := v.(string)
		if !ok {
			return LimitsConfig{}, Errorf(`[limits] %s must be a string such as "50%%" or "8G"`, k)
		}
		if strings.TrimSpace(s) == "" {
			continue
		}
		_, written, err := ParseLimitValue(s)
		if err != nil {
			return LimitsConfig{}, Errorf("[limits] %s: %s", k, err)
		}
		out.Set(k, written)
	}
	return out, nil
}

// LimitsTOML is the [limits] table's lines for l ("" for a default value).
func LimitsTOML(l LimitsConfig) string {
	var b strings.Builder
	for _, k := range LimitsKeys {
		b.WriteString(k + " = " + TOMLString(l.Get(k)) + "\n")
	}
	return b.String()
}

// LimitBytes is each limit in bytes for one machine.
type LimitBytes struct {
	MemoryHigh    int64 `json:"memory_high"`
	MemoryMax     int64 `json:"memory_max"`
	MemorySwapMax int64 `json:"memory_swap_max"`
}

// limitBytes is v in bytes on a machine with ram bytes of memory, rounded down to a whole
// MiB.
func limitBytes(v LimitValue, ram int64) int64 {
	b := v.Bytes
	if v.Pct > 0 {
		b = ram * int64(v.Pct) / 100
	}
	return b &^ (1<<20 - 1)
}

// Bytes is each limit in bytes on a machine with ram bytes of memory: the defaults for
// empty values, and a size above the memory lowered to it (a size written for a bigger
// machine). Clamped keeps memory_high at or below memory_max.
func (l LimitsConfig) Bytes(ram int64) LimitBytes {
	e := l.Effective()
	one := func(s string) int64 {
		v, _, err := ParseLimitValue(s)
		if err != nil { // ParseLimits wrote it; can't happen
			return 0
		}
		b := limitBytes(v, ram)
		if ram > 0 && b > ram {
			b = ram &^ (1<<20 - 1)
		}
		return b
	}
	return LimitBytes{MemoryHigh: one(e.MemoryHigh), MemoryMax: one(e.MemoryMax), MemorySwapMax: one(e.MemorySwapMax)}
}

// Clamped is b with memory_high no higher than memory_max.
func (b LimitBytes) Clamped() LimitBytes {
	if b.MemoryHigh > b.MemoryMax {
		b.MemoryHigh = b.MemoryMax
	}
	return b
}

// FormatBytes is n in G or M, rounded to one decimal ("10.4G", "512M").
func FormatBytes(n int64) string {
	trim := func(f float64) string { return strings.TrimSuffix(strconv.FormatFloat(f, 'f', 1, 64), ".0") }
	if n >= 1<<30 {
		return trim(math.Round(float64(n)/(1<<30)*10)/10) + "G"
	}
	return trim(math.Round(float64(n)/(1<<20)*10)/10) + "M"
}

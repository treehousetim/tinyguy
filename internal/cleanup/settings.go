package cleanup

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// SettingsFile and LastFile are cleanup's settings and the last run's report (written by
// the account helper only).
var (
	SettingsFile = envOr("TINYGUY_CLEANUP", "/var/lib/tinyguy/cleanup.json")
	LastFile     = envOr("TINYGUY_CLEANUP_LAST", "/var/lib/tinyguy/cleanup-last.json")
)

const (
	GraceDays    = 7
	MaxGraceDays = 365
	DaySeconds   = 86400
)

// Now is the time in seconds (a variable: tests fix it).
var Now = func() int64 { return time.Now().Unix() }

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// ---------------------------------------------------------------- settings

// Settings is cleanup.json: {"on": bool, "grace_days": int} and who changed it when.
type Settings struct {
	On        bool   `json:"on"`
	GraceDays int    `json:"grace_days"`
	ChangedBy string `json:"changed_by"`
	ChangedAt int64  `json:"changed_at"`
}

// Defaults is the settings with no file: off, 7 days.
func Defaults() Settings { return Settings{GraceDays: GraceDays} }

// asInt is a decoded JSON value as an integer when it is one (Python's isinstance(v, int)
// and not a bool: a float such as 7.0 isn't).
func asInt(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok || strings.ContainsAny(string(n), ".eE") {
		return 0, false
	}
	i, err := n.Int64()
	return i, err == nil
}

func when(v any) int64 {
	if n, ok := asInt(v); ok && n >= 0 {
		return n
	}
	return 0
}

func decodeObject(b []byte) (map[string]any, bool) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return nil, false
	}
	d, ok := v.(map[string]any)
	return d, ok
}

// ReadSettings is the cleanup settings; off (and 7 days) when there is no file or it can't
// be read. path "" is SettingsFile.
func ReadSettings(path string) Settings {
	if path == "" {
		path = SettingsFile
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return Defaults()
	}
	d, ok := decodeObject(b)
	if !ok {
		return Defaults()
	}
	g := int64(GraceDays)
	if v, has := d["grace_days"]; has {
		if n, ok := asInt(v); ok && n >= 1 && n <= MaxGraceDays {
			g = n
		}
	}
	by := ""
	if v, has := d["changed_by"]; has {
		by = pystr.Head(pystr.Str(v), 200)
	}
	on, _ := d["on"].(bool)
	return Settings{On: on, GraceDays: int(g), ChangedBy: by, ChangedAt: when(d["changed_at"])}
}

// WriteSettings writes s (with "version": 1), 644. path "" is SettingsFile.
func WriteSettings(s Settings, path string) error {
	if path == "" {
		path = SettingsFile
	}
	return writeJSON(path, map[string]any{"version": 1, "on": s.On, "grace_days": s.GraceDays,
		"changed_by": s.ChangedBy, "changed_at": s.ChangedAt}, 0o644)
}

// writeJSON replaces f at once (a temporary file beside it, renamed): indent 1, keys
// sorted, as the Python writes it.
func writeJSON(f string, d any, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(f), 0o777); err != nil {
		return err
	}
	text, err := pyjson.Dumps(d, pyjson.Options{Indent: 1, SortKeys: true, ASCII: true})
	if err != nil {
		return err
	}
	fh, err := os.CreateTemp(filepath.Dir(f), "."+filepath.Base(f)+".")
	if err != nil {
		return err
	}
	tmp := fh.Name()
	_, err = fh.Write(append(text, '\n'))
	if cerr := fh.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, mode)
	}
	if err == nil {
		err = os.Rename(tmp, f)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// FreshInstall writes a fresh install's settings (on, 7 days), only when there is no file
// (install.sh runs `tinyguy cleanup fresh` where it creates /etc/tinyguy/config.toml).
// True when it wrote one.
func FreshInstall(path string) (bool, error) {
	if path == "" {
		path = SettingsFile
	}
	if _, err := os.Stat(path); err == nil {
		return false, nil
	}
	s := Defaults()
	s.On, s.ChangedBy, s.ChangedAt = true, "install", Now()
	if err := WriteSettings(s, path); err != nil {
		return false, err
	}
	return true, nil
}

// DeleteOn is from when cleanup deletes a copy marked at removedAt: the start of the day
// (the machine's time zone) after the grace period has passed, so the daily run that day
// deletes it, and the date shown is that day.
func DeleteOn(removedAt int64, s Settings) int64 {
	t := time.Unix(removedAt+int64(s.GraceDays)*DaySeconds, 0).Local()
	return time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, time.Local).Unix()
}

// Day is the date of t in the machine's time zone (YYYY-MM-DD), as the dashboard shows it.
func Day(t int64) string { return time.Unix(t, 0).Local().Format("2006-01-02") }

// ReadLast is the last run's report ({} when there is none).
func ReadLast(path string) map[string]any {
	if path == "" {
		path = LastFile
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{}
	}
	d, ok := decodeObject(b)
	if !ok {
		return map[string]any{}
	}
	return d
}

// WriteLast keeps a run's report (600).
func WriteLast(report any, path string) error {
	if path == "" {
		path = LastFile
	}
	return writeJSON(path, report, 0o600)
}

// ---------------------------------------------------------------- the report

// Report is one cleanup run's report: it names accounts, copies and repositories, never
// what the copies held. Each item is a *pyjson.Ordered.
type Report struct {
	Started   int64             `json:"started"`
	By        string            `json:"by"`
	Scheduled bool              `json:"scheduled"`
	On        bool              `json:"on"`
	GraceDays int               `json:"grace_days"`
	Removed   []*pyjson.Ordered `json:"removed"`
	Kept      []*pyjson.Ordered `json:"kept"`
	Waiting   []*pyjson.Ordered `json:"waiting"`
	Leftovers []*pyjson.Ordered `json:"leftovers"`
	Catalog   []*pyjson.Ordered `json:"catalog"`
	Errors    []*pyjson.Ordered `json:"errors"`
	Off       bool              `json:"off,omitempty"`
	Finished  int64             `json:"finished"`
}

// NewReport is a run's report before it runs (every list empty).
func NewReport(started int64, by string, scheduled bool, s Settings) *Report {
	e := func() []*pyjson.Ordered { return []*pyjson.Ordered{} }
	return &Report{Started: started, By: by, Scheduled: scheduled, On: s.On, GraceDays: s.GraceDays,
		Removed: e(), Kept: e(), Waiting: e(), Leftovers: e(), Catalog: e(), Errors: e()}
}

// Summary is one line for the journal (names of copies and repositories, never their
// contents). report is a *Report or a decoded report (map[string]any).
func Summary(report any) string {
	var d map[string]any
	if m, ok := report.(map[string]any); ok {
		d = m
	} else if b, err := json.Marshal(report); err == nil {
		d, _ = decodeObject(b)
	}
	if pystr.Truthy(d["off"]) {
		return "cleanup is off"
	}
	var parts []string
	for _, kl := range [][2]string{{"removed", "copies deleted"}, {"kept", "kept (work appeared)"}, {"waiting", "waiting"},
		{"leftovers", "leftovers cleaned"}, {"catalog", "catalog entries cleaned"}, {"errors", "problems"}} {
		parts = append(parts, itoa(length(d[kl[0]]))+" "+kl[1])
	}
	return "cleanup: " + strings.Join(parts, ", ")
}

// length is len(report.get(k) or []).
func length(v any) int {
	if v == nil {
		return 0
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Map, reflect.String:
		return rv.Len()
	}
	return 0
}

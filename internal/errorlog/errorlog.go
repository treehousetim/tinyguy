// Package errorlog ports lib/tinyguy/errorlog.py: error entries in a copy's logs
// ([errors] in .tinyguy.toml, docs/REPO-CONFIG.md), picked out of log text by its format,
// and repeats grouped (the same message, normalized).
//
// Pure functions on text: internal/serve reads the sources, as the person, and passes
// their text here. Formats:
//
//   - php-fpm: PHP's Fatal error, Parse error, Recoverable fatal error and Warning lines
//     (an error_log file, or PHP messages in php-fpm's own output), with their stack traces,
//     the FPM master's WARNING / ERROR / ALERT / EMERG lines, and slowlog entries;
//   - nginx: the error log's [error], [crit], [alert] and [emerg] lines;
//   - json-lines: one JSON object per line whose level / severity / levelname is error or
//     higher (a name, or a number: 50 and up as pino and Bunyan write it, 400 and up as
//     Monolog does);
//   - plain: lines containing ERROR, FATAL, CRITICAL or Exception, with the stack-trace lines
//     after them, and Python tracebacks.
//
// Each entry is fatal, error or warning, as the levels table in docs/REPO-CONFIG.md says
// (the tests check that the table and this code agree).
//
// Owner: the "serve-render" unit (PORT.md).
package errorlog

import (
	"encoding/json"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/treehousetim/tinyguy/internal/pystr"
)

// Formats are the formats a source may have (FORMATS).
var Formats = []string{"php-fpm", "nginx", "json-lines", "plain"}

// Levels are an entry's levels, highest first (LEVELS).
var Levels = []string{"fatal", "error", "warning"}

const (
	MaxLine   = 4000 // characters of a line kept
	MaxDetail = 40   // stack-trace lines kept per entry
	MaxGroups = 200
)

// FormatOK says whether a format is one of Formats.
func FormatOK(f string) bool {
	for _, x := range Formats {
		if x == f {
			return true
		}
	}
	return false
}

// Entry is one error entry.
type Entry struct {
	Message string
	Level   string   // one of Levels
	Time    *float64 // seconds since the epoch; nil when the line has no time
	Detail  []string
}

func (e *Entry) add(line string) {
	if len(e.Detail) < MaxDetail {
		e.Detail = append(e.Detail, pystr.Head(line, MaxLine))
	}
}

func newEntry(msg, level string, t *float64) *Entry {
	return &Entry{Message: msg, Level: level, Time: t, Detail: []string{}}
}

// ------------------------------------------------------------------ times

var months = map[string]int{"Jan": 1, "Feb": 2, "Mar": 3, "Apr": 4, "May": 5, "Jun": 6, "Jul": 7, "Aug": 8,
	"Sep": 9, "Oct": 10, "Nov": 11, "Dec": 12}

var (
	isoRE     = PyRE(`(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2}):(\d{2})(?:[.,](\d{1,9}))?\s*(Z|[+-]\d{2}:?\d{2})?`)
	slashedRE = PyRE(`(\d{4})/(\d{2})/(\d{2}) (\d{2}):(\d{2}):(\d{2})`)                        // nginx
	phpTimeRE = PyRE(`(\d{2})-([A-Z][a-z]{2})-(\d{4}) (\d{2}):(\d{2}):(\d{2})`)                // PHP, php-fpm
	stampRE   = PyRE(`^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})) `) // docker --timestamps
)

func atoi(s string) int {
	n, _ := strconv.Atoi(asciiDigits(s))
	return n
}

// digitValue is a Unicode decimal digit's value (Python's int() reads any of them).
func digitValue(r rune) int {
	if r >= '0' && r <= '9' {
		return int(r - '0')
	}
	if unicode.IsDigit(r) {
		// Unicode decimal digits come in runs of ten starting at a zero.
		for z := r; z > r-10; z-- {
			if !unicode.IsDigit(z - 1) {
				return int(r - z)
			}
		}
	}
	return -1
}

func epoch(y, mo, d, h, mi, s, frac, tz string) *float64 {
	Y, M, D, H, Mi, S := atoi(y), atoi(mo), atoi(d), atoi(h), atoi(mi), atoi(s)
	// A time without a zone is read as UTC; a date Python's datetime refuses gives none.
	if Y < 1 || Y > 9999 || M < 1 || M > 12 || D < 1 || H > 23 || Mi > 59 || S > 59 {
		return nil
	}
	if D > time.Date(Y, time.Month(M)+1, 0, 0, 0, 0, 0, time.UTC).Day() {
		return nil
	}
	t := float64(time.Date(Y, time.Month(M), D, H, Mi, S, 0, time.UTC).Unix())
	if frac != "" {
		f, _ := strconv.ParseFloat("0."+asciiDigits(frac), 64)
		t += f
	}
	if tz != "" && tz != "Z" {
		sign := 1
		if tz[0] == '+' {
			sign = -1
		}
		rs := []rune(tz)
		hh, mm := atoi(string(rs[1:3])), atoi(string(rs[len(rs)-2:]))
		t += float64(sign * (hh*3600 + mm*60))
	}
	return &t
}

func asciiDigits(s string) string {
	var b strings.Builder
	for _, r := range s {
		b.WriteByte(byte('0' + digitValue(r)))
	}
	return b.String()
}

// When is the first time in a piece of text (ISO 8601, nginx's 2026/12/08 14:02:11, PHP's
// 08-Dec-2026 14:02:11), or nil.
func When(text string) *float64 {
	if m := isoRE.FindStringSubmatch(text); m != nil {
		return epoch(m[1], m[2], m[3], m[4], m[5], m[6], m[7], m[8])
	}
	if m := slashedRE.FindStringSubmatch(text); m != nil {
		return epoch(m[1], m[2], m[3], m[4], m[5], m[6], "", "")
	}
	if m := phpTimeRE.FindStringSubmatch(text); m != nil {
		if mon, ok := months[m[2]]; ok {
			return epoch(m[3], strconv.Itoa(mon), m[1], m[4], m[5], m[6], "", "")
		}
	}
	return nil
}

var leadingTimeRE = PyRE(`^\s*\[?(?:\d{4}-\d{2}-\d{2}[T ][\d:.,]+(?:Z|[+-]\d{2}:?\d{2})?|\d{4}/\d{2}/\d{2} [\d:]+|` +
	`\d{2}-[A-Z][a-z]{2}-\d{4} [\d:]+(?: (?:UTC|GMT|[A-Z][a-z]+/[A-Za-z_]+)\b)?)\]?\s*`)

// WithoutTime is the line without the time it starts with.
func WithoutTime(line string) string {
	if loc := leadingTimeRE.FindStringIndex(line); loc != nil {
		return line[loc[1]:]
	}
	return line
}

func head40(line string) string { return pystr.Head(line, 40) }

func or(a, b *float64) *float64 {
	if a != nil {
		return a
	}
	return b
}

// ------------------------------------------------------------------ formats

type stamped struct {
	stamp *float64
	line  string
}

var (
	phpErrorRE  = PyRE(`PHP (Fatal error|Parse error|Recoverable fatal error|Warning):\s+(.*)`)
	phpLevel    = map[string]string{"Fatal error": "fatal", "Parse error": "fatal", "Recoverable fatal error": "error", "Warning": "warning"}
	fpmLineRE   = PyRE(`^(?:\[[^\]]*\]\s+)?(WARNING|ERROR|ALERT|EMERG):\s+(.*)$`)
	fpmStderrRE = PyRE(`^\[pool [^\]]+\] child \d+ said into std(?:err|out): "(.*?)"?(?: \.\.\.)?$`)
	phpTraceRE  = PyRE(`^(Stack trace:|#\d+ |\s+thrown in |PHP Stack trace:|PHP\s+\d+\. |\{main\})`)
	fpmAccessRE = PyRE(`^\S+ -\s+\S* ?\d{2}/[A-Z][a-z]{2}/\d{4}:\d{2}:\d{2}:\d{2} [+-]\d{4} "`)
	fpmLevel    = map[string]string{"WARNING": "warning", "ERROR": "error", "ALERT": "fatal", "EMERG": "fatal"}
	// A pool's child killed: on a signal, or after request_terminate_timeout ("..., terminating").
	// \bchild ... in Python: the \b is SearchAtWord's (Go's \b is ASCII only)
	fpmKilledRE = PyRE(`^(?:child \d+ exited on signal \d+|child \d+, script .*, terminating$)`)
	// A slowlog entry (request_slowlog_timeout): a header, the script, then its PHP frames.
	//   [08-Dec-2026 20:52:14]  [pool www] pid 7
	//   script_filename = /var/www/html/slow.php
	//   [0x0000ffff8fc15150] usleep() /var/www/html/slow.php:3
	slowHeadRE   = PyRE(`^\[(\d{2}-[A-Z][a-z]{2}-\d{4} \d{2}:\d{2}:\d{2})\]\s+\[pool [^\]]+\] pid \d+$`)
	slowScriptRE = PyRE(`^script_filename = (.+)$`)
	slowFrameRE  = PyRE(`^\[0x[0-9a-fA-F]+\] \S`)
)

const slowMessage = "still running after request_slowlog_timeout: "

func phpFPM(lines []stamped) []*Entry {
	var out []*Entry
	var cur *Entry
	slow := false // in a slowlog entry
	var slowTime *float64
	for _, sl := range lines {
		stamp, line := sl.stamp, sl.line
		if head := slowHeadRE.FindStringSubmatch(line); head != nil {
			slow, slowTime, cur = true, or(stamp, When(head[1])), nil
			continue
		}
		if slow {
			if m := slowScriptRE.FindStringSubmatch(line); m != nil && cur == nil {
				cur = newEntry(slowMessage+pystr.Strip(m[1]), "warning", slowTime)
				out = append(out, cur)
				continue
			}
			if cur != nil && slowFrameRE.MatchString(line) {
				cur.add(line)
				continue
			}
			slow, cur = false, nil
		}
		t := or(stamp, When(head40(line)))
		text := WithoutTime(line)
		fpm := fpmLineRE.FindStringSubmatch(text)
		var inner []string
		if fpm != nil {
			inner = fpmStderrRE.FindStringSubmatch(fpm[2])
		}
		if inner != nil { // a worker's output, decorated by php-fpm
			text = inner[1]
		}
		if fpmAccessRE.MatchString(text) { // php-fpm's access log: between an error and its stack trace
			continue
		}
		if cur != nil && phpTraceRE.MatchString(text) {
			cur.add(text)
			continue
		}
		if m := phpErrorRE.FindStringSubmatch(text); m != nil {
			cur = newEntry(m[1]+": "+pystr.Strip(m[2]), phpLevel[m[1]], t)
			out = append(out, cur)
			continue
		}
		cur = nil
		if fpm != nil && inner == nil { // the FPM master's own WARNING / ERROR / ALERT / EMERG
			msg := pystr.Strip(fpm[2])
			level := fpmLevel[fpm[1]]
			if SearchAtWord(fpmKilledRE, msg) {
				level = "fatal"
			}
			out = append(out, newEntry(msg, level, t))
		}
	}
	return out
}

var nginxRE = PyRE(`^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}) \[(error|crit|alert|emerg)\] \d+#\d+: (?:\*\d+ )?(.*)$`)

func nginx(lines []stamped) []*Entry {
	var out []*Entry
	for _, sl := range lines {
		if m := nginxRE.FindStringSubmatch(sl.line); m != nil {
			level := "fatal"
			if m[2] == "error" {
				level = "error"
			}
			out = append(out, newEntry(pystr.Strip(m[3]), level, or(sl.stamp, When(m[1]))))
		}
	}
	return out
}

var jsonLevels = map[string]string{"error": "error", "err": "error", "severe": "error", "critical": "fatal", "crit": "fatal",
	"alert": "fatal", "fatal": "fatal", "emergency": "fatal", "emerg": "fatal", "panic": "fatal"}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if digitValue(r) < 0 {
			return false
		}
	}
	return true
}

// JSONLevel is error or fatal for a level of error or higher, else "" (json_level). value
// is a decoded JSON value (numbers as json.Number, float64 or int).
func JSONLevel(value any) string {
	var n float64
	switch v := value.(type) {
	case bool, nil:
		return ""
	case string:
		s := pystr.Strip(v)
		if !isDigits(s) {
			return jsonLevels[strings.ToLower(s)]
		}
		f, err := strconv.ParseFloat(asciiDigits(s), 64)
		if err != nil {
			return ""
		}
		n = f
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return ""
		}
		n = f
	case float64:
		n = v
	case int:
		n = float64(v)
	case int64:
		n = float64(v)
	default:
		return ""
	}
	if 50 <= n && n < 100 { // pino, Bunyan: 50 error, 60 fatal
		if n >= 60 {
			return "fatal"
		}
		return "error"
	}
	if n >= 400 { // Monolog: 400 error, 500 critical, 550 alert, 600 emergency
		if n >= 500 {
			return "fatal"
		}
		return "error"
	}
	return ""
}

// object is a decoded JSON object with its keys' order (Python's dict).
type object struct {
	keys []string
	m    map[string]any
}

func (o *object) get(k string) (any, bool) {
	v, ok := o.m[k]
	return v, ok
}

// decodeJSON is json.loads: objects keep their keys' order, numbers are json.Number.
func decodeJSON(text string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err == nil {
		return nil, errExtra
	}
	if dec.More() {
		return nil, errExtra
	}
	return v, nil
}

type jsonError string

func (e jsonError) Error() string { return string(e) }

const errExtra = jsonError("Extra data")

func decodeValue(dec *json.Decoder) (any, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch x := t.(type) {
	case json.Delim:
		switch x {
		case '{':
			o := &object{m: map[string]any{}}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k := kt.(string)
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				if _, seen := o.m[k]; !seen {
					o.keys = append(o.keys, k)
				}
				o.m[k] = v
			}
			_, err := dec.Token()
			return o, err
		case '[':
			out := []any{}
			for dec.More() {
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				out = append(out, v)
			}
			_, err := dec.Token()
			return out, err
		}
		return nil, jsonError("unexpected delimiter")
	default:
		return t, nil
	}
}

func jsonNumber(v any) (float64, bool) {
	if n, ok := v.(json.Number); ok {
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

func jsonTime(obj *object, stamp *float64) *float64 {
	for _, k := range []string{"time", "timestamp", "@timestamp", "ts", "datetime", "date", "asctime"} {
		v, _ := obj.get(k)
		switch x := v.(type) {
		case nil, bool:
			continue
		case json.Number:
			f, ok := jsonNumber(x)
			if !ok {
				continue
			}
			if f > 1e11 { // milliseconds (pino) or seconds
				f = f / 1000
			}
			return &f
		case string:
			if t := When(x); t != nil {
				return t
			}
		}
	}
	return stamp
}

// pyStrValue is Python's str() of a decoded JSON value.
func pyStrValue(v any) string {
	switch x := v.(type) {
	case *object:
		return pyRepr(x)
	case []any:
		return pyRepr(x)
	default:
		return pystr.Str(x)
	}
}

func pyRepr(v any) string {
	switch x := v.(type) {
	case *object:
		parts := make([]string, len(x.keys))
		for i, k := range x.keys {
			parts[i] = pystr.Repr(k) + ": " + pyRepr(x.m[k])
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = pyRepr(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case string:
		return pystr.Repr(x)
	case json.Number:
		s := x.String()
		if strings.ContainsAny(s, ".eE") {
			if f, err := x.Float64(); err == nil {
				return pystr.Str(f)
			}
		}
		return s
	default:
		return pystr.Str(x)
	}
}

func jsonDetail(obj *object) []string {
	paths := [][]string{{"stack"}, {"stack_trace"}, {"exc_info"}, {"err", "stack"}, {"error", "stack"},
		{"exception", "trace"}, {"context", "exception", "trace"}, {"exception"}}
	for _, path := range paths {
		var v any = obj
		for _, k := range path {
			if o, ok := v.(*object); ok {
				v = o.m[k]
			} else {
				v = nil
			}
		}
		switch x := v.(type) {
		case string:
			if pystr.Strip(x) != "" {
				ls := pystr.SplitLines(x, false)
				if len(ls) > MaxDetail {
					ls = ls[:MaxDetail]
				}
				return ls
			}
		case []any:
			if len(x) > 0 {
				if len(x) > MaxDetail {
					x = x[:MaxDetail]
				}
				out := make([]string, len(x))
				for i, e := range x {
					out[i] = pyStrValue(e)
				}
				return out
			}
		}
	}
	return nil
}

func jsonLines(lines []stamped) []*Entry {
	var out []*Entry
	for _, sl := range lines {
		line := sl.line
		start := strings.Index(line, "{")
		if start < 0 {
			continue
		}
		v, err := decodeJSON(line[start:])
		if err != nil {
			continue
		}
		obj, ok := v.(*object)
		if !ok {
			continue
		}
		level := ""
		for _, k := range []string{"level", "severity", "levelname"} {
			if x, ok := obj.get(k); ok {
				level = JSONLevel(x)
				break
			}
		}
		if level == "" {
			continue
		}
		msg := ""
		for _, k := range []string{"message", "msg"} {
			if s, ok := obj.m[k].(string); ok && pystr.Strip(s) != "" {
				msg = s
				break
			}
		}
		errv := obj.m["err"]
		if !pyTruthy(errv) {
			errv = obj.m["error"]
		}
		if eo, ok := errv.(*object); ok {
			if em, ok := eo.m["message"].(string); ok {
				if msg != "" {
					msg = msg + ": " + em
				} else {
					msg = em
				}
			}
		} else if es, ok := errv.(string); ok && es != "" {
			if msg != "" {
				msg = msg + ": " + es
			} else {
				msg = es
			}
		}
		if msg == "" {
			msg = pyslice(line, start, start+300)
		}
		t := sl.stamp
		if t == nil {
			t = jsonTime(obj, sl.stamp)
		}
		e := newEntry(msg, level, t)
		for _, d := range jsonDetail(obj) {
			e.add(d)
		}
		out = append(out, e)
	}
	return out
}

// pyslice is s[start:end] with start a byte offset (of an ASCII "{") and end counted in
// characters from it, as Python's line[start:start + 300].
func pyslice(s string, start, end int) string {
	return pystr.Head(s[start:], end-start)
}

func pyTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case *object:
		return len(x.keys) > 0
	case []any:
		return len(x) > 0
	case json.Number:
		f, _ := x.Float64()
		return f != 0
	default:
		return pystr.Truthy(x)
	}
}

var (
	plainTraceRE = PyRE(`^(\s|#\d+ |\[stacktrace\]|Stack trace:|Caused by:|"\}|\.\.\. \d+ more)`)
)

const traceback = "Traceback (most recent call last):"

func plain(lines []stamped) []*Entry {
	var out []*Entry
	var cur *Entry
	var tb []string // a Python traceback being read: its lines so far
	inTB := false
	var tbTime *float64
	for _, sl := range lines {
		stamp, line := sl.stamp, sl.line
		if inTB {
			if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
				if cur != nil {
					cur.add(line)
				} else {
					tb = append(tb, line)
				}
				continue
			}
			if cur != nil { // the exception's line, after an ERROR line's traceback
				cur.add(line)
			} else {
				cur = newEntry(pystr.Strip(line), "error", or(tbTime, When(head40(line))))
				for _, x := range tb {
					cur.add(x)
				}
				out = append(out, cur)
			}
			inTB, tb = false, nil
			cur = nil
			continue
		}
		if strings.HasPrefix(line, traceback) {
			inTB, tb, tbTime = true, []string{line}, stamp
			if cur != nil {
				cur.add(line)
			}
			continue
		}
		// Python: \bERROR\b|\bFATAL\b|\bCRITICAL\b|Exception, with Unicode \b (HasWord)
		if HasWord(line, "ERROR", "FATAL", "CRITICAL") || strings.Contains(line, "Exception") {
			level := "error"
			if HasWord(line, "FATAL", "CRITICAL") {
				level = "fatal"
			}
			cur = newEntry(pystr.Strip(WithoutTime(line)), level, or(stamp, When(head40(line))))
			out = append(out, cur)
			continue
		}
		if cur != nil && plainTraceRE.MatchString(line) {
			cur.add(line)
			continue
		}
		cur = nil
	}
	return out
}

var parsers = map[string]func([]stamped) []*Entry{"php-fpm": phpFPM, "nginx": nginx, "json-lines": jsonLines, "plain": plain}

// Parse is the error entries in a source's text, oldest first. stamped: each line starts
// with the time Docker received it (`docker compose logs --timestamps`), used when the
// line has no time of its own.
func Parse(text, format string, isStamped bool) []*Entry {
	var lines []stamped
	for _, raw := range pystr.SplitLines(text, false) {
		var stamp *float64
		if isStamped {
			if m := stampRE.FindStringSubmatchIndex(raw); m != nil {
				stamp = When(raw[m[2]:m[3]])
				raw = raw[m[1]:]
			}
		}
		if pystr.Strip(raw) != "" {
			lines = append(lines, stamped{stamp, pystr.Head(pystr.RStrip(raw), MaxLine)})
		}
	}
	p, ok := parsers[format]
	if !ok {
		return nil
	}
	return p(lines)
}

// ------------------------------------------------------------------ grouping

var (
	keepGroup1 = regexp.MustCompile(`^(?:\.[A-Za-z]{1,8}[:(]\p{Nd}+\)?)`) // file.php:3, file.php(5)
	keepLine   = regexp.MustCompile(`^(?i:line \p{Nd}+)`)                 // line 3 (after \b)
	uuidRE     = regexp.MustCompile(`^(?i:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`)
	hexRE      = regexp.MustCompile(`^(?i:0x[0-9a-f]+)`)
	numberRE   = regexp.MustCompile(`^\p{Nd}+(?:\.\p{Nd}+)?`)
	spacesRE   = PyRE(`\s+`)
)

func isWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsNumber(r)
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// boundaryBefore: \b holds at i for a match that starts with a word character.
func boundaryBefore(s string, i int) bool {
	if i == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(s[:i])
	return !isWordRune(r)
}

func boundaryAfter(s string, j int) bool {
	if j >= len(s) {
		return true
	}
	for _, r := range s[j:] {
		return !isWordRune(r)
	}
	return true
}

// Normalize is the message with what changes between repeats taken out: numbers, ids and
// hex values become #, except a file's line number (index.php:3, line 3).
//
// The Python pattern is one alternation, tried in order at each position: a file's line
// number or "line N" (kept), a UUID, 0x hex, a hex word of 8 or more with a digit and a
// letter (lookaheads in Python, a check here), a number.
func Normalize(message string) string {
	var b strings.Builder
	s := message
	for i := 0; i < len(s); {
		rest := s[i:]
		if m := keepGroup1.FindString(rest); m != "" {
			b.WriteString(m)
			i += len(m)
			continue
		}
		bb := boundaryBefore(s, i)
		if bb {
			if m := keepLine.FindString(rest); m != "" {
				b.WriteString(m)
				i += len(m)
				continue
			}
		}
		if m := uuidRE.FindString(rest); m != "" {
			b.WriteByte('#')
			i += len(m)
			continue
		}
		if bb {
			if m := hexRE.FindString(rest); m != "" && boundaryAfter(s, i+len(m)) {
				b.WriteByte('#')
				i += len(m)
				continue
			}
			j := i
			digit, letter := false, false
			for j < len(s) && isHex(s[j]) {
				if s[j] <= '9' {
					digit = true
				} else {
					letter = true
				}
				j++
			}
			if j-i >= 8 && digit && letter && boundaryAfter(s, j) {
				b.WriteByte('#')
				i = j
				continue
			}
		}
		if m := numberRE.FindString(rest); m != "" {
			b.WriteByte('#')
			i += len(m)
			continue
		}
		_, size := utf8.DecodeRuneInString(rest)
		b.WriteString(rest[:size])
		i += size
	}
	return pystr.Head(pystr.Strip(spacesRE.ReplaceAllString(b.String(), " ")), 500)
}

// Group is one group of repeats: the latest message, its source, level and stack trace,
// when it was first and last seen (nil: no time in the line), and how many times it
// appears. The JSON keys are the Python dict's, in its order.
type Group struct {
	Source    string   `json:"source"`
	Format    string   `json:"format"`
	Count     int      `json:"count"`
	FirstSeen *float64 `json:"first_seen"`
	Message   string   `json:"message"`
	Level     string   `json:"level"`
	LastSeen  *float64 `json:"last_seen"`
	Detail    []string `json:"detail"`
	seq       int
}

// Source is one source's parsed entries, for GroupAll.
type Source struct {
	Name    string
	Format  string
	Entries []*Entry
}

// GroupAll is group(): [(source, format, entries)] -> groups, newest first.
func GroupAll(sources []Source) []*Group {
	type key struct{ source, norm string }
	groups := map[key]*Group{}
	var order []*Group
	seq := 0
	for _, src := range sources {
		for _, e := range src.Entries {
			seq++
			k := key{src.Name, Normalize(e.Message)}
			g := groups[k]
			if g == nil {
				g = &Group{Source: src.Name, Format: src.Format, FirstSeen: e.Time}
				groups[k] = g
				order = append(order, g)
			}
			g.Message = pystr.Head(e.Message, MaxLine)
			g.Level = e.Level
			if e.Time != nil {
				g.LastSeen = e.Time
			}
			g.Detail = e.Detail
			if g.Detail == nil {
				g.Detail = []string{}
			}
			g.seq = seq
			g.Count++
		}
	}
	// sorted(key=(last_seen is not None, last_seen or 0, seq), reverse=True)
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if (a.LastSeen != nil) != (b.LastSeen != nil) {
			return a.LastSeen != nil
		}
		av, bv := 0.0, 0.0
		if a.LastSeen != nil {
			av = *a.LastSeen
		}
		if b.LastSeen != nil {
			bv = *b.LastSeen
		}
		if av != bv && !(math.IsNaN(av) || math.IsNaN(bv)) {
			return av > bv
		}
		return a.seq > b.seq
	})
	if len(order) > MaxGroups {
		order = order[:MaxGroups]
	}
	return order
}

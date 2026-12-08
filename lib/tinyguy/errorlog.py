"""Error entries in a copy's logs ([errors] in .tinyguy.toml, docs/REPO-CONFIG.md): picked
out of log text by its format, and repeats grouped (the same message, normalized).

Pure functions on text: lib/tinyguy/serve.py reads the sources, as the person, and passes
their text here. Formats:

- php-fpm: PHP's Fatal error, Parse error, Recoverable fatal error and Warning lines
  (an error_log file, or PHP messages in php-fpm's own output), with their stack traces,
  the FPM master's WARNING / ERROR / ALERT / EMERG lines, and slowlog entries;
- nginx: the error log's [error], [crit], [alert] and [emerg] lines;
- json-lines: one JSON object per line whose level / severity / levelname is error or
  higher (a name, or a number: 50 and up as pino and Bunyan write it, 400 and up as
  Monolog does);
- plain: lines containing ERROR, FATAL, CRITICAL or Exception, with the stack-trace lines
  after them, and Python tracebacks.

Each entry is fatal, error or warning, as the levels table in docs/REPO-CONFIG.md says
(tests/test_errors.py checks that the table and this code agree).
"""

from __future__ import annotations

import json
import re
from dataclasses import dataclass, field
from datetime import datetime, timezone

FORMATS = ("php-fpm", "nginx", "json-lines", "plain")
LEVELS = ("fatal", "error", "warning")
MAX_LINE = 4000          # characters of a line kept
MAX_DETAIL = 40          # stack-trace lines kept per entry
MAX_GROUPS = 200


@dataclass
class Entry:
    message: str
    level: str                      # one of LEVELS
    time: float | None = None       # seconds since the epoch; None when the line has no time
    detail: list[str] = field(default_factory=list)

    def add(self, line: str) -> None:
        if len(self.detail) < MAX_DETAIL:
            self.detail.append(line[:MAX_LINE])


# ------------------------------------------------------------------ times

MONTHS = {m: i for i, m in enumerate(("Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov",
                                       "Dec"), 1)}
ISO = re.compile(r"(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2}):(\d{2})(?:[.,](\d{1,9}))?\s*(Z|[+-]\d{2}:?\d{2})?")
SLASHED = re.compile(r"(\d{4})/(\d{2})/(\d{2}) (\d{2}):(\d{2}):(\d{2})")                   # nginx
PHP_TIME = re.compile(r"(\d{2})-([A-Z][a-z]{2})-(\d{4}) (\d{2}):(\d{2}):(\d{2})")           # PHP, php-fpm
STAMP = re.compile(r"^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})) ")   # docker --timestamps


def _epoch(y, mo, d, h, mi, s, frac="", tz="") -> float | None:
    """A time without a zone is read as UTC."""
    try:
        t = datetime(int(y), int(mo), int(d), int(h), int(mi), int(s), tzinfo=timezone.utc).timestamp()
    except ValueError:
        return None
    if frac:
        t += float("0." + frac)
    if tz and tz != "Z":
        sign = -1 if tz[0] == "+" else 1
        hh, mm = int(tz[1:3]), int(tz[-2:])
        t += sign * (hh * 3600 + mm * 60)
    return t


def when(text: str) -> float | None:
    """The first time in a piece of text (ISO 8601, nginx's 2026/12/08 14:02:11, PHP's
    08-Dec-2026 14:02:11), or None."""
    m = ISO.search(text)
    if m:
        return _epoch(*m.groups()[:6], m.group(7) or "", m.group(8) or "")
    m = SLASHED.search(text)
    if m:
        return _epoch(*m.groups())
    m = PHP_TIME.search(text)
    if m and m.group(2) in MONTHS:
        d, mon, y, h, mi, s = m.groups()
        return _epoch(y, MONTHS[mon], d, h, mi, s)
    return None


LEADING_TIME = re.compile(r"^\s*\[?(?:\d{4}-\d{2}-\d{2}[T ][\d:.,]+(?:Z|[+-]\d{2}:?\d{2})?|\d{4}/\d{2}/\d{2} [\d:]+|"
                          r"\d{2}-[A-Z][a-z]{2}-\d{4} [\d:]+(?: (?:UTC|GMT|[A-Z][a-z]+/[A-Za-z_]+)\b)?)\]?\s*")


def without_time(line: str) -> str:
    return LEADING_TIME.sub("", line, count=1)


# ------------------------------------------------------------------ formats

PHP_ERROR = re.compile(r"PHP (Fatal error|Parse error|Recoverable fatal error|Warning):\s+(.*)")
PHP_LEVEL = {"Fatal error": "fatal", "Parse error": "fatal", "Recoverable fatal error": "error", "Warning": "warning"}
FPM_LINE = re.compile(r"^(?:\[[^\]]*\]\s+)?(WARNING|ERROR|ALERT|EMERG):\s+(.*)$")
FPM_STDERR = re.compile(r'^\[pool [^\]]+\] child \d+ said into std(?:err|out): "(.*?)"?(?: \.\.\.)?$')
PHP_TRACE = re.compile(r"^(Stack trace:|#\d+ |\s+thrown in |PHP Stack trace:|PHP\s+\d+\. |\{main\})")
FPM_ACCESS = re.compile(r"^\S+ -\s+\S* ?\d{2}/[A-Z][a-z]{2}/\d{4}:\d{2}:\d{2}:\d{2} [+-]\d{4} \"")
FPM_LEVEL = {"WARNING": "warning", "ERROR": "error", "ALERT": "fatal", "EMERG": "fatal"}
# A pool's child killed: on a signal, or after request_terminate_timeout ("..., terminating").
FPM_KILLED = re.compile(r"\bchild \d+ exited on signal \d+|\bchild \d+, script .*, terminating$")
# A slowlog entry (request_slowlog_timeout): a header, the script, then its PHP frames.
#   [08-Dec-2026 20:52:14]  [pool www] pid 7
#   script_filename = /var/www/html/slow.php
#   [0x0000ffff8fc15150] usleep() /var/www/html/slow.php:3
SLOW_HEAD = re.compile(r"^\[(\d{2}-[A-Z][a-z]{2}-\d{4} \d{2}:\d{2}:\d{2})\]\s+\[pool [^\]]+\] pid \d+$")
SLOW_SCRIPT = re.compile(r"^script_filename = (.+)$")
SLOW_FRAME = re.compile(r"^\[0x[0-9a-fA-F]+\] \S")
SLOW_MESSAGE = "still running after request_slowlog_timeout: "


def _php_fpm(lines: list[tuple[float | None, str]]) -> list[Entry]:
    out: list[Entry] = []
    cur: Entry | None = None
    slow = False                    # in a slowlog entry
    slow_time: float | None = None
    for stamp, line in lines:
        head = SLOW_HEAD.match(line)
        if head:
            slow, slow_time, cur = True, stamp or when(head.group(1)), None
            continue
        if slow:
            m = SLOW_SCRIPT.match(line)
            if m and cur is None:
                cur = Entry(SLOW_MESSAGE + m.group(1).strip(), "warning", slow_time)
                out.append(cur)
                continue
            if cur and SLOW_FRAME.match(line):
                cur.add(line)
                continue
            slow, cur = False, None
        t = stamp or when(line[:40])
        text = without_time(line)
        fpm = FPM_LINE.match(text)
        inner = FPM_STDERR.match(fpm.group(2)) if fpm else None
        if inner:                   # a worker's output, decorated by php-fpm
            text = inner.group(1)
        if FPM_ACCESS.match(text):  # php-fpm's access log: between an error and its stack trace
            continue
        if cur and PHP_TRACE.match(text):
            cur.add(text)
            continue
        m = PHP_ERROR.search(text)
        if m:
            cur = Entry(f"{m.group(1)}: {m.group(2).strip()}", PHP_LEVEL[m.group(1)], t)
            out.append(cur)
            continue
        cur = None
        if fpm and not inner:       # the FPM master's own WARNING / ERROR / ALERT / EMERG
            msg = fpm.group(2).strip()
            out.append(Entry(msg, "fatal" if FPM_KILLED.search(msg) else FPM_LEVEL[fpm.group(1)], t))
    return out


NGINX = re.compile(r"^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}) \[(error|crit|alert|emerg)\] \d+#\d+: (?:\*\d+ )?(.*)$")


def _nginx(lines: list[tuple[float | None, str]]) -> list[Entry]:
    out = []
    for stamp, line in lines:
        m = NGINX.match(line)
        if m:
            level = "error" if m.group(2) == "error" else "fatal"
            out.append(Entry(m.group(3).strip(), level, stamp or when(m.group(1))))
    return out


JSON_LEVELS = {"error": "error", "err": "error", "severe": "error", "critical": "fatal", "crit": "fatal",
               "alert": "fatal", "fatal": "fatal", "emergency": "fatal", "emerg": "fatal", "panic": "fatal"}


def json_level(value) -> str:
    """error or fatal for a level of error or higher, else ""."""
    if isinstance(value, bool):
        return ""
    if isinstance(value, str):
        v = value.strip()
        if not v.isdigit():
            return JSON_LEVELS.get(v.lower(), "")
        value = int(v)
    if isinstance(value, (int, float)):
        if 50 <= value < 100:               # pino, Bunyan: 50 error, 60 fatal
            return "fatal" if value >= 60 else "error"
        if value >= 400:                    # Monolog: 400 error, 500 critical, 550 alert, 600 emergency
            return "fatal" if value >= 500 else "error"
    return ""


def _json_time(obj: dict, stamp: float | None) -> float | None:
    for k in ("time", "timestamp", "@timestamp", "ts", "datetime", "date", "asctime"):
        v = obj.get(k)
        if isinstance(v, bool) or v is None:
            continue
        if isinstance(v, (int, float)):
            return v / 1000 if v > 1e11 else float(v)       # milliseconds (pino) or seconds
        if isinstance(v, str):
            t = when(v)
            if t is not None:
                return t
    return stamp


def _json_detail(obj: dict) -> list[str]:
    for path in (("stack",), ("stack_trace",), ("exc_info",), ("err", "stack"), ("error", "stack"),
                 ("exception", "trace"), ("context", "exception", "trace"), ("exception",)):
        v = obj
        for k in path:
            v = v.get(k) if isinstance(v, dict) else None
        if isinstance(v, str) and v.strip():
            return v.splitlines()[:MAX_DETAIL]
        if isinstance(v, list) and v:
            return [str(x) for x in v[:MAX_DETAIL]]
    return []


def _json_lines(lines: list[tuple[float | None, str]]) -> list[Entry]:
    out = []
    for stamp, line in lines:
        start = line.find("{")
        if start < 0:
            continue
        try:
            obj = json.loads(line[start:])
        except ValueError:
            continue
        if not isinstance(obj, dict):
            continue
        level = next((json_level(obj[k]) for k in ("level", "severity", "levelname") if k in obj), "")
        if not level:
            continue
        msg = next((obj[k] for k in ("message", "msg") if isinstance(obj.get(k), str) and obj[k].strip()), "")
        err = obj.get("err") or obj.get("error")
        if isinstance(err, dict) and isinstance(err.get("message"), str):
            msg = f"{msg}: {err['message']}" if msg else err["message"]
        elif isinstance(err, str) and err:
            msg = f"{msg}: {err}" if msg else err
        e = Entry(msg or line[start:start + 300], level, stamp or _json_time(obj, stamp))
        for d in _json_detail(obj):
            e.add(d)
        out.append(e)
    return out


PLAIN = re.compile(r"\bERROR\b|\bFATAL\b|\bCRITICAL\b|Exception")
PLAIN_FATAL = re.compile(r"\bFATAL\b|\bCRITICAL\b")
PLAIN_TRACE = re.compile(r"^(\s|#\d+ |\[stacktrace\]|Stack trace:|Caused by:|\"\}|\.\.\. \d+ more)")
TRACEBACK = "Traceback (most recent call last):"


def _plain(lines: list[tuple[float | None, str]]) -> list[Entry]:
    out: list[Entry] = []
    cur: Entry | None = None
    tb: list[str] | None = None         # a Python traceback being read: its lines so far
    tb_time: float | None = None
    for stamp, line in lines:
        if tb is not None:
            if line[:1] in (" ", "\t"):
                if cur:
                    cur.add(line)
                else:
                    tb.append(line)
                continue
            if cur:                     # the exception's line, after an ERROR line's traceback
                cur.add(line)
            else:
                cur = Entry(line.strip(), "error", tb_time or when(line[:40]))
                for x in tb:
                    cur.add(x)
                out.append(cur)
            tb = None
            cur = None
            continue
        if line.startswith(TRACEBACK):
            tb, tb_time = [line], stamp
            if cur:
                cur.add(line)
            continue
        m = PLAIN.search(line)
        if m:
            cur = Entry(without_time(line).strip(), "fatal" if PLAIN_FATAL.search(line) else "error",
                        stamp or when(line[:40]))
            out.append(cur)
            continue
        if cur and PLAIN_TRACE.match(line):
            cur.add(line)
            continue
        cur = None
    return out


PARSERS = {"php-fpm": _php_fpm, "nginx": _nginx, "json-lines": _json_lines, "plain": _plain}


def parse(text: str, fmt: str, stamped: bool = False) -> list[Entry]:
    """The error entries in a source's text, oldest first. stamped: each line starts with
    the time Docker received it (`docker compose logs --timestamps`), used when the line
    has no time of its own."""
    lines = []
    for raw in text.splitlines():
        stamp = None
        if stamped:
            m = STAMP.match(raw)
            if m:
                stamp, raw = when(m.group(1)), raw[m.end():]
        if raw.strip():
            lines.append((stamp, raw.rstrip()[:MAX_LINE]))
    return PARSERS[fmt](lines)


# ------------------------------------------------------------------ grouping

_KEEP_OR_NUMBER = re.compile(r"(\.[A-Za-z]{1,8}[:(]\d+\)?|\bline \d+)|"           # file.php:3, file.php(5), line 3
                             r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|"
                             r"\b0x[0-9a-f]+\b|\b(?=[0-9a-f]*\d)(?=[0-9a-f]*[a-f])[0-9a-f]{8,}\b|"
                             r"\d+(?:\.\d+)?", re.I)


def normalize(message: str) -> str:
    """The message with what changes between repeats taken out: numbers, ids and hex
    values become #, except a file's line number (index.php:3, line 3)."""
    s = _KEEP_OR_NUMBER.sub(lambda m: m.group(1) or "#", message)
    return re.sub(r"\s+", " ", s).strip()[:500]


def group(sources: list[tuple[str, str, list[Entry]]]) -> list[dict]:
    """[(source, format, entries)] -> groups, newest first: the latest message, its source,
    level and stack trace, when it was last seen (None: no time in the line), and how many
    times it appears."""
    groups: dict[tuple[str, str], dict] = {}
    seq = 0
    for source, fmt, entries in sources:
        for e in entries:
            seq += 1
            key = (source, normalize(e.message))
            g = groups.get(key)
            if g is None:
                g = groups[key] = {"source": source, "format": fmt, "count": 0, "first_seen": e.time}
            g.update(message=e.message[:MAX_LINE], level=e.level, last_seen=e.time if e.time is not None else g.get("last_seen"),
                     detail=e.detail, seq=seq)
            g["count"] += 1
    out = sorted(groups.values(), key=lambda g: (g["last_seen"] is not None, g["last_seen"] or 0, g["seq"]), reverse=True)
    for g in out:
        del g["seq"]
    return out[:MAX_GROUPS]

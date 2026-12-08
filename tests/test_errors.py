"""[errors] in .tinyguy.toml: the table, the formats (on real log lines, tests/data/errors/),
grouping, reading a copy's sources (since it started), `dev errors` and the dashboard's ops."""
import contextlib
import io
import json
import os
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib")]
import hermetic  # noqa: E402,F401
from tinyguy import config as cfg  # noqa: E402
from tinyguy import errorlog  # noqa: E402
from tinyguy import serve as srv  # noqa: E402
from tinyguy import users as usr  # noqa: E402

DATA = ROOT / "tests" / "data" / "errors"


def groups(name: str, fmt: str, stamped: bool = False) -> list[dict]:
    return errorlog.group([(name, fmt, errorlog.parse((DATA / name).read_text(), fmt, stamped))])


class FormatTests(unittest.TestCase):
    """Each format on lines from the real programs (php-fpm 8.3 and nginx 1.29 in Docker,
    PHP's error_log, pino, Go's log/slog, Monolog, Python's logging)."""

    def test_php_fpm_in_docker(self):
        g = groups("php-fpm-docker.log", "php-fpm", stamped=True)
        msgs = [(x["count"], x["level"], x["message"][:60]) for x in g]
        self.assertEqual(msgs, [
            (2, "fatal", "[pool www] child 8 exited on signal 15 (SIGTERM) after 1.010"),   # a child killed
            (2, "fatal", "[pool www] child 8, script '/var/www/html/slow.php' (request"),   # ... terminating
            (2, "fatal", "Fatal error: Uncaught RuntimeException: Payment gateway time"),
            (1, "fatal", "Fatal error: Uncaught Error: Call to undefined function unde"),
            (1, "warning", "Warning: Undefined array key \"missing\" in /var/www/html/warn"),
            (1, "warning", "Warning: Undefined variable $undefinedTotal in /var/www/html"),
        ])
        fatal = g[2]
        # the stack trace, also when php-fpm's access line comes between it and the error
        self.assertEqual(fatal["detail"], ["Stack trace:", "#0 /var/www/html/fatal.php(5): charge(1043)", "#1 {main}",
                                           "  thrown in /var/www/html/fatal.php on line 3"])
        self.assertEqual(g[3]["detail"][-1], "  thrown in /var/www/html/warn.php on line 7")
        self.assertIn("order 1043", fatal["message"])                     # the latest of the two
        self.assertAlmostEqual(fatal["last_seen"], 1796761176.996, places=2)   # Docker's time, UTC
        text = (DATA / "php-fpm-docker.log").read_text()
        self.assertNotIn("Deprecated", json.dumps(g))                     # not an error
        self.assertIn("NOTICE: fpm is running", text)                     # and NOTICE lines aren't either

    def test_php_error_log(self):
        g = groups("php_errors.log", "php-fpm")
        self.assertEqual([(x["count"], x["level"]) for x in g], [(2, "fatal"), (1, "fatal"), (1, "warning"), (1, "warning")])
        self.assertEqual(g[0]["last_seen"], 1796761182.0)                  # [08-Dec-2026 20:19:42 UTC]
        self.assertEqual(len(g[0]["detail"]), 4)

    def test_php_fpm_decorated_worker_output(self):
        """php-fpm with decorate_workers_output on: a worker's lines are wrapped."""
        text = ('[08-Dec-2026 20:19:36] WARNING: [pool www] child 7 said into stderr: "NOTICE: PHP message: PHP Fatal error:  '
                'Uncaught Error: Call to undefined function foo() in /var/www/html/index.php:2"\n'
                '[08-Dec-2026 20:19:36] WARNING: [pool www] child 7 said into stderr: "Stack trace:"\n'
                '[08-Dec-2026 20:19:36] WARNING: [pool www] child 7 said into stderr: "#0 {main}"\n'
                '[08-Dec-2026 20:19:36] WARNING: [pool www] child 7 said into stderr: "NOTICE: PHP message: PHP Deprecated:  x"\n'
                '[08-Dec-2026 20:19:37] ERROR: unable to bind listening socket for address \'9000\': Address in use (98)\n')
        e = errorlog.parse(text, "php-fpm")
        self.assertEqual([(x.level, x.message[:40]) for x in e], [
            ("fatal", "Fatal error: Uncaught Error: Call to und"),
            ("error", "unable to bind listening socket for addr")])
        self.assertEqual(e[0].detail, ["Stack trace:", "#0 {main}"])

    def test_nginx(self):
        g = groups("nginx.log", "nginx")
        self.assertEqual([(x["count"], x["level"], x["message"][:28]) for x in g], [
            (1, "fatal", 'open() "/var/cache/nginx/cli'),                   # [crit]
            (2, "error", "recv() failed (104: Connecti"),
            (1, "error", "connect() failed (111: Conne"),
            (1, "error", 'open() "/var/www/html/missin'),
        ])
        self.assertEqual(g[1]["last_seen"], 1796761206.0)                 # 2026/12/08 20:20:06, UTC

    def test_json_lines(self):
        g = groups("app.jsonl", "json-lines")
        got = {x["message"]: x["level"] for x in g}
        self.assertEqual(got, {
            "database unavailable: connect ECONNREFUSED 127.0.0.1:5432": "error",     # pino 50, err.message
            "out of memory": "fatal",                                                 # pino 60
            "charge failed: gateway timeout": "error",                                # slog "ERROR"
            "SQLSTATE[HY000] [2002] Connection refused": "error",                     # Monolog 400
            "Queue worker stopped": "fatal",                                          # Monolog 500 (CRITICAL)
            "job 17 failed": "error",                                                 # levelname
        })
        pino = next(x for x in g if x["message"].startswith("database"))
        self.assertEqual(pino["detail"][0], "Error: connect ECONNREFUSED 127.0.0.1:5432")
        self.assertAlmostEqual(pino["last_seen"], 1796761237.363)                     # milliseconds
        slog = next(x for x in g if x["message"].startswith("charge"))
        self.assertAlmostEqual(slog["last_seen"], 1796761239.164838, places=3)        # -06:00 taken into account
        self.assertEqual(g[0]["message"], "Queue worker stopped")                     # newest first

    def test_json_levels(self):
        for v in ("error", "ERROR", "Err", "critical", "fatal", "emergency", "panic", 50, 60, "50", 400, 500, 600):
            self.assertTrue(errorlog.json_level(v), v)
        for v in ("warning", "info", "debug", 30, 40, 200, 300, 3, True, None, "", "erroneous"):
            self.assertFalse(errorlog.json_level(v), v)

    def test_plain(self):
        g = groups("plain.log", "plain")
        self.assertEqual([(x["count"], x["level"], x["message"][:36]) for x in g], [
            (1, "fatal", "local.CRITICAL: Queue worker stopped"),     # Laravel / Monolog's line format
            (1, "error", "local.ERROR: SQLSTATE[HY000] [2002] "),
            (2, "error", "ERROR worker: job 18 failed"),              # Python logging.exception, twice
            (1, "fatal", 'FATAL: password authentication faile'),     # no time: after those with one
            (1, "error", "ValueError: invalid literal for int("),   # a traceback on its own
        ])
        self.assertEqual(g[1]["detail"], ["[stacktrace]", "#0 {main}", '"} '.rstrip()])
        self.assertEqual(g[2]["detail"], ["Traceback (most recent call last):", '  File "/srv/worker.py", line 7, in <module>',
                                          "KeyError: 'user_id'"])
        self.assertEqual(g[4]["detail"][0], "Traceback (most recent call last):")
        self.assertNotIn("WARNING", json.dumps(g))        # plain: ERROR, FATAL, CRITICAL or Exception only

    def test_plain_critical(self):
        """Monolog's CRITICAL (Laravel's log file), with its stack trace, and Python logging's."""
        line = ('production.CRITICAL: Payment provider unreachable {"exception":"[object] '
                '(GuzzleHttp\\\\Exception\\\\ConnectException(code: 0): cURL error 7 at /var/www/html/vendor/guzzlehttp/'
                'guzzle/src/Handler/CurlFactory.php:275)')
        text = (f'[2026-12-08 20:21:07] {line}\n'
                '[stacktrace]\n'
                '#0 /var/www/html/app/Payments.php(41): GuzzleHttp\\\\Client->post()\n'
                '#1 {main}\n'
                '"} \n'
                f'[2026-12-08 20:21:08] {line}\n'
                '2026-12-08 20:21:09,001 CRITICAL app: disk full\n'
                '[2026-12-08 20:21:10] production.INFO: CRITICALITY is a word, not a level\n')
        g = errorlog.group([("laravel.log", "plain", errorlog.parse(text, "plain"))])
        self.assertEqual([(x["count"], x["level"], x["message"][:50]) for x in g], [
            (1, "fatal", "CRITICAL app: disk full"),
            (2, "fatal", "production.CRITICAL: Payment provider unreachable "),
        ])
        self.assertEqual(g[1]["detail"], [])                                       # the latest one's
        first = errorlog.parse(text, "plain")[0]
        self.assertEqual(first.detail[:2], ["[stacktrace]", "#0 /var/www/html/app/Payments.php(41): GuzzleHttp\\\\Client->post()"])
        self.assertEqual(first.time, 1796761267.0)

    def test_php_fpm_slowlog(self):
        """A slowlog entry, from php-fpm 8.3 in Docker (request_slowlog_timeout = 1s, slowlog
        = /proc/self/fd/2, a script that sleeps 1.6 s), requested twice."""
        g = groups("php-fpm-slowlog.log", "php-fpm", stamped=True)
        self.assertEqual([(x["count"], x["level"], x["message"][:70]) for x in g], [
            (2, "warning", "still running after request_slowlog_timeout: /var/www/html/slow.php"),
            (2, "warning", "[pool www] child 8, script '/var/www/html/slow.php' (request: \"GET /sl"),   # executing too slow
        ])
        self.assertEqual(g[0]["detail"], ["[0x0000ffff8fc15150] usleep() /var/www/html/slow.php:3",
                                          "[0x0000ffff8fc150f0] wait_for_gateway() /var/www/html/slow.php:8",
                                          "[0x0000ffff8fc15080] charge() /var/www/html/slow.php:11"])
        self.assertAlmostEqual(g[0]["last_seen"], 1796763136.403, places=2)     # Docker's time
        # a slowlog file: the same entries, with the header's time
        text = "\n".join(line.split(" ", 1)[1] if line[:2] == "20" else line
                         for line in (DATA / "php-fpm-slowlog.log").read_text().splitlines())
        e = [x for x in errorlog.parse(text, "php-fpm") if x.message.startswith("still")]
        self.assertEqual([(x.time, len(x.detail)) for x in e], [(1796763134.0, 3), (1796763136.0, 3)])
        # a header without script_filename is no entry; the lines after it are read as usual
        e = errorlog.parse("[08-Dec-2026 20:52:14]  [pool www] pid 7\n[08-Dec-2026 20:52:15] ERROR: x\n", "php-fpm")
        self.assertEqual([(x.level, x.message) for x in e], [("error", "x")])

    # A line for each name in the levels table of docs/REPO-CONFIG.md, by format.
    LEVEL_SAMPLES = {
        "php-fpm": {
            "PHP Fatal error": "[08-Dec-2026 20:19:42 UTC] PHP Fatal error:  Uncaught Error: x in /a.php:2",
            "PHP Parse error": "[08-Dec-2026 20:19:42 UTC] PHP Parse error:  syntax error in /a.php on line 2",
            "ALERT": "[08-Dec-2026 20:19:42] ALERT: [pool www] unable to allocate memory",
            "EMERG": "[08-Dec-2026 20:19:42] EMERG: unable to read the configuration",
            "exited on signal": "[08-Dec-2026 20:19:42] WARNING: [pool www] child 9 exited on signal 11 (SIGSEGV - core "
                                "dumped) after 2.1 seconds from start",
            "terminating": "[08-Dec-2026 20:19:42] WARNING: [pool www] child 7, script '/a.php' (request: \"GET /a.php\") "
                           "execution timed out (1.25 sec), terminating",
            "PHP Recoverable fatal error": "[08-Dec-2026 20:19:42 UTC] PHP Recoverable fatal error:  Object of class X "
                                           "could not be converted to string in /a.php on line 3",
            "ERROR": "[08-Dec-2026 20:19:42] ERROR: unable to bind listening socket for address '9000'",
            "PHP Warning": "NOTICE: PHP message: PHP Warning:  Undefined variable $x in /a.php on line 2",
            "WARNING": "[08-Dec-2026 20:19:42] WARNING: [pool www] server reached pm.max_children setting (5), "
                       "consider raising it",
            "script_filename = …": "[08-Dec-2026 20:19:42]  [pool www] pid 7\nscript_filename = /a.php\n"
                                   "[0x00007f0a1c615150] sleep() /a.php:3",
        },
        "nginx": {
            "[emerg]": "2026/12/08 20:19:42 [emerg] 1#1: bind() to 0.0.0.0:80 failed (98: Address in use)",
            "[alert]": "2026/12/08 20:19:42 [alert] 1#1: worker process 22 exited on signal 9",
            "[crit]": "2026/12/08 20:19:42 [crit] 21#21: *9 open() \"/x\" failed (13: Permission denied)",
            "[error]": "2026/12/08 20:19:42 [error] 26#26: *5 open() \"/x\" failed (2: No such file or directory)",
        },
        "json-lines": {
            **{name: json.dumps({"level": name, "msg": "x"}) for name in
               ("fatal", "panic", "emergency", "emerg", "alert", "critical", "crit", "error", "err", "severe")},
            **{str(n): json.dumps({"level": n, "msg": "x"}) for n in (60, 99, 500, 50, 59, 400, 499)},
        },
        "plain": {
            "FATAL": "FATAL: password authentication failed",
            "CRITICAL": "[2026-12-08 20:21:07] production.CRITICAL: Queue worker stopped",
            "ERROR": "[2026-12-08 20:21:07] production.ERROR: job failed",
            "Exception": "java.lang.IllegalStateException: closed",
            "Traceback (most recent call last):": "Traceback (most recent call last):\n  File \"/a.py\", line 1\n"
                                                  "KeyError: 'x'",
        },
    }

    def test_levels_table(self):
        """docs/REPO-CONFIG.md's levels table and the parser agree: every name in a cell has a
        line here, and that line is an entry of the cell's level."""
        import re
        doc = (ROOT / "docs" / "REPO-CONFIG.md").read_text()
        section = doc.split("### Levels\n", 1)[1].split("\n#", 1)[0]
        rows = [r.strip().strip("|").split(" | ") for r in section.splitlines() if r.startswith("| `")]
        header = next(r for r in section.splitlines() if r.startswith("| Format"))
        self.assertEqual(re.findall(r"`([^`]+)`", header), list(errorlog.LEVELS))
        self.assertEqual([re.findall(r"`([^`]+)`", r[0])[0] for r in rows], list(errorlog.FORMATS))
        for row in rows:
            fmt = re.findall(r"`([^`]+)`", row[0])[0]
            samples = self.LEVEL_SAMPLES[fmt]
            names = []
            for level, cell in zip(errorlog.LEVELS, row[1:]):
                for name in re.findall(r"`([^`]+)`", cell):
                    names.append(name)
                    with self.subTest(fmt=fmt, name=name):
                        self.assertEqual([e.level for e in errorlog.parse(samples[name], fmt)], [level])
                if "none" in cell:
                    self.assertEqual(cell.strip(), "none")
            self.assertEqual(sorted(names), sorted(samples), fmt)

    def test_normalize(self):
        n = errorlog.normalize
        self.assertEqual(n("Payment timeout for order 1042 in /var/www/html/fatal.php:3"),
                         n("Payment timeout for order 1043 in /var/www/html/fatal.php:3"))
        self.assertNotEqual(n("Undefined variable $x in /a.php on line 2"), n("Undefined variable $x in /a.php on line 9"))
        self.assertNotEqual(n("boom in /a.php:3"), n("boom in /a.php:4"))
        self.assertEqual(n("job 3f2c9a1e-0b7d-4c55-9a1e-2b3c4d5e6f70 failed"), n("job 0b7d4c55-9a1e-2b3c-3f2c-9a1e4d5e6f71 failed"))
        self.assertEqual(n("object 0x7f3a2c at  deadbeef42"), n("object 0x11 at deadbeef43"))
        self.assertEqual(n("took 1.25 seconds"), "took # seconds")

    def test_times(self):
        self.assertEqual(errorlog.when("2026/12/08 20:19:16 [error]"), 1796761156.0)
        self.assertEqual(errorlog.when("[08-Dec-2026 20:19:16 UTC] PHP"), 1796761156.0)
        self.assertEqual(errorlog.when("2026-12-08T14:19:16-06:00"), 1796761156.0)
        self.assertEqual(errorlog.when("2026-12-08 20:19:16,500 ERROR"), 1796761156.5)
        self.assertIsNone(errorlog.when("no time here"))
        self.assertEqual(errorlog.without_time("[08-Dec-2026 20:19:33] NOTICE: x"), "NOTICE: x")
        self.assertEqual(errorlog.without_time("08-Dec-2026 20:19:33 WARNING: x"), "WARNING: x")


class TableTests(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.copy = Path(self.d.name)
        (self.copy / "compose.yaml").write_text("services: {}\n")

    def tearDown(self):
        self.d.cleanup()

    def detect(self, text: str):
        (self.copy / srv.RECIPE_FILE).write_text(text)
        return srv.detect(self.copy)

    def test_sources(self):
        r = self.detect('[errors]\nfiles = ["storage/logs/app.log", { path = "w.jsonl", format = "json-lines" }]\n'
                        'services = ["php", { service = "nginx", format = "nginx" }]\nformat = "php-fpm"\n')
        self.assertEqual(r.error, "")
        self.assertEqual(r.kind, "compose")                       # [errors] alone: the rules decide how it runs
        self.assertEqual(r.errors, [{"file": "storage/logs/app.log", "format": "php-fpm"},
                                    {"file": "w.jsonl", "format": "json-lines"},
                                    {"service": "php", "format": "php-fpm"}, {"service": "nginx", "format": "nginx"}])
        self.assertEqual(self.detect('[errors]\nservices = ["web"]\n').errors, [{"service": "web", "format": "plain"}])
        back = self.detect(r.to_toml())                            # the gear's file reads back the same
        self.assertEqual(back.errors, r.errors)

    def test_mistakes_refuse_the_file(self):
        for text, err in (('[errors]\nfiles = "a.log"\n', "errors: files must be a list"),
                          ('[errors]\nfiles = ["/var/log/a.log"]\n', "must be a path inside the repository"),
                          ('[errors]\nfiles = ["logs/../../a.log"]\n', "must be a path inside the repository"),
                          ('[errors]\nfiles = ["a.log"]\nformat = "syslog"\n', "format must be one of php-fpm, nginx, json-lines, plain"),
                          ('[errors]\nfiles = [{ path = "a.log", format = "xml" }]\n', "a.log: format must be one of"),
                          ('[errors]\nservices = ["php; rm -rf ~"]\n', "isn't a compose service name"),
                          ('[errors]\nservices = [{ name = "php" }]\n', "unknown key(s) name"),
                          ('[errors]\nservices = [3]\n', "each of services is a service name"),
                          ('[errors]\nlevel = "warning"\nfiles = ["a.log"]\n', "errors: unknown key(s): level"),
                          ('[errors]\n', "needs files or services"),
                          ('errors = ["a.log"]\n', "errors must be a table")):
            with self.subTest(text):
                r = self.detect(text)
                self.assertEqual(r.kind, "none")
                self.assertIn(err, r.error)

    def test_x_names_in_a_sources_table(self):
        r = self.detect('[errors]\nx-toby-retention = 7\nfiles = [{ path = "a.log", x-toby-tag = "app" }]\n')
        self.assertEqual((r.error, r.errors), ("", [{"file": "a.log", "format": "plain"}]))
        self.assertEqual(r.ignored, ["errors.x-toby-retention", "errors.files[0].x-toby-tag"])

    def test_reserved_names(self):
        for name in ("ERRORS_URL", "ERRORS_TOKEN"):
            self.assertFalse(srv.option_name_ok(name))
            self.assertIn("isn't allowed", self.detect(f'[env]\n{name} = "x"\n').error)
        self.assertTrue(srv.option_name_ok("ERRORS_SHOWN"))


class ReadTests(unittest.TestCase):
    """read_errors: a copy's files and services, as the person; since it last started."""

    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.home = Path(self.d.name)
        self.copy = self.home / "projects" / "shop"
        (self.copy / "storage" / "logs").mkdir(parents=True)
        (self.copy / "compose.yaml").write_text("services: {}\n")
        (self.copy / srv.RECIPE_FILE).write_text('[errors]\nfiles = ["storage/logs/php_errors.log"]\n'
                                                 'services = [{ service = "nginx", format = "nginx" }]\nformat = "php-fpm"\n')
        self.log = self.copy / "storage" / "logs" / "php_errors.log"
        self.log.write_text((DATA / "php_errors.log").read_text())
        self.sd = srv.state_dir(self.home, "shop")
        self.sd.mkdir(parents=True)
        (self.sd / "ports.env").write_text("PORT=20000\n")
        self.docker = []

    def tearDown(self):
        self.d.cleanup()

    def run_docker(self, cmd, **kw):
        self.docker.append(cmd)
        if cmd[:3] == ["docker", "compose", "logs"]:
            body = (DATA / "nginx.log").read_text().splitlines()
            out = "".join(f"2026-12-08T20:21:{i:02d}.000000000Z {x}\n" for i, x in enumerate(body))
            return subprocess.CompletedProcess(cmd, 0, out.encode(), b"")
        return subprocess.CompletedProcess(cmd, 0, "", "")

    def read(self, **kw):
        with mock.patch.object(srv.subprocess, "run", side_effect=self.run_docker):
            return srv.read_errors(self.home, "shop", **kw)

    def test_files_and_services(self):
        r = self.read()
        self.assertEqual((r["declared"], r["sources"], r["notes"]), (True, ["storage/logs/php_errors.log", "service nginx"], []))
        self.assertEqual(r["count"], 5 + 5)
        self.assertEqual({g["source"] for g in r["groups"]}, {"storage/logs/php_errors.log", "service nginx"})
        self.assertEqual(r["groups"][0]["source"], "service nginx")         # Docker's times: the newest
        logs = next(c for c in self.docker if c[:3] == ["docker", "compose", "logs"])
        self.assertEqual(logs[-1], "nginx")
        self.assertIn("--timestamps", logs)
        self.assertNotIn("--since", logs)

    def test_since_the_copy_started(self):
        r = srv.detect(self.copy)
        self.assertEqual(self.read(since_start=True)["count"], 0)          # not started since [errors] was read
        srv.mark_errors_start(self.copy, r, self.sd)
        with self.log.open("a") as f:
            f.write("[08-Dec-2026 21:00:00 UTC] PHP Warning:  Undefined variable $later in /var/www/html/a.php on line 9\n")
        got = self.read(since_start=True)
        files = [g for g in got["groups"] if g["source"] != "service nginx"]
        self.assertEqual([g["message"][:30] for g in files], ["Warning: Undefined variable $l"])
        logs = next(c for c in self.docker if c[:3] == ["docker", "compose", "logs"])
        self.assertIn("--since", logs)                                     # the services' output since the start too
        # a log replaced (rotated) since the start: all of it counts
        self.log.unlink()
        self.log.write_text("[08-Dec-2026 21:00:01 UTC] PHP Warning:  x in /a.php on line 1\n")
        self.assertEqual(len([g for g in self.read(since_start=True)["groups"] if g["source"] != "service nginx"]), 1)

    def test_only_the_last_part_of_a_big_file(self):
        with mock.patch.object(srv, "ERRORS_READ_BYTES", 400):
            self.assertEqual(srv._file_tail(self.log), self.log.read_text()[-400:].partition("\n")[2])
            self.log.write_text("x" * 100 + "\n")
            self.assertEqual(srv._file_tail(self.log), "x" * 100 + "\n")

    def test_paths_stay_inside_the_copy(self):
        outside = self.home / "secret.log"
        outside.write_text("[08-Dec-2026 21:00:00 UTC] PHP Warning:  secret in /a.php on line 1\n")
        self.log.unlink()
        self.log.symlink_to(outside)
        r = self.read()
        self.assertNotIn("secret", json.dumps(r["groups"]))
        self.assertIn("storage/logs/php_errors.log: no such file in the copy", r["notes"])

    def test_what_cant_be_read_is_said(self):
        (self.sd / "ports.env").unlink()
        self.log.unlink()
        r = self.read()
        self.assertEqual(r["notes"], ["storage/logs/php_errors.log: no such file in the copy",
                                      "service nginx: the site hasn't been started yet"])
        (self.copy / srv.RECIPE_FILE).write_text('[serve]\ncommand = "x"\n')
        self.assertEqual(self.read()["declared"], False)

    def test_count_is_kept_for_a_while(self):
        srv.mark_errors_start(self.copy, srv.detect(self.copy), self.sd)
        with self.log.open("a") as f:
            f.write("[08-Dec-2026 21:00:00 UTC] PHP Warning:  a in /a.php on line 1\n")
        with mock.patch.object(srv.subprocess, "run", side_effect=self.run_docker):
            self.assertEqual(srv.error_count(self.home, "shop"), 1 + 5)
            with self.log.open("a") as f:
                f.write("[08-Dec-2026 21:00:01 UTC] PHP Warning:  b in /a.php on line 1\n")
            self.assertEqual(srv.error_count(self.home, "shop"), 6)       # kept
            kept = json.loads((self.sd / srv.ERRORS_COUNT).read_text())
            kept["at"] -= srv.ERRORS_COUNT_TTL + 1
            (self.sd / srv.ERRORS_COUNT).write_text(json.dumps(kept))
            self.assertEqual(srv.error_count(self.home, "shop"), 7)
            srv.mark_errors_start(self.copy, srv.detect(self.copy), self.sd)      # a restart: from 0 again
            self.assertEqual(srv.error_count(self.home, "shop"), 5)              # (the fake service's output)

    def test_start_marks_the_start(self):
        """start() keeps the time and each file's size before anything runs."""
        with mock.patch.object(srv.subprocess, "run", side_effect=self.run_docker), \
                mock.patch.object(srv.Path, "home", return_value=self.home), mock.patch.object(srv, "_check_needs"), \
                mock.patch.object(srv, "compose_services", return_value={"services": {}, "external_networks": []}), \
                contextlib.redirect_stdout(io.StringIO()), self.assertRaises(SystemExit):
            srv.start("shop")                                    # stops at "no site service"
        mark = json.loads((self.sd / srv.ERRORS_START).read_text())
        self.assertEqual(mark["files"]["storage/logs/php_errors.log"][1], self.log.stat().st_size)
        self.assertLess(time.time() - mark["started"], 60)

    def test_command_line(self):
        out = io.StringIO()
        with mock.patch.object(srv.subprocess, "run", side_effect=self.run_docker), \
                mock.patch.object(srv.Path, "home", return_value=self.home), contextlib.redirect_stdout(out):
            srv.main(["errors", "shop"])
        text = out.getvalue()
        self.assertTrue(text.startswith("shop: 10 errors (8 different), newest first; read from the last 2 MB of "
                                        "storage/logs/php_errors.log, service nginx\n"), text)
        self.assertIn("\n2x fatal, last 2026-12-08 20:19:42 UTC, storage/logs/php_errors.log\n"
                      "  Fatal error: Uncaught RuntimeException: Payment gateway timeout for order 1043 in "
                      "/var/www/html/fatal.php:3\n    Stack trace:\n", text)
        out = io.StringIO()
        with mock.patch.object(srv.subprocess, "run", side_effect=self.run_docker), \
                mock.patch.object(srv.Path, "home", return_value=self.home), contextlib.redirect_stdout(out):
            srv.main(["errors", "shop", "--json"])
            srv.main(["error-counts", "shop", "../x"])
        first, counts = out.getvalue().splitlines()
        self.assertEqual(json.loads(first)["count"], 10)
        self.assertEqual(json.loads(counts), {"shop": 0})                  # not started since; bad names left out
        out = io.StringIO()                             # what the copy's Claude is told
        with mock.patch.object(srv.Path, "home", return_value=self.home), contextlib.redirect_stdout(out):
            srv.main(["prompt", "shop"])
        self.assertIn("this copy's errors are written to storage/logs/php_errors.log (php-fpm), the nginx service's "
                      "output (nginx)", out.getvalue())
        self.assertIn("`dev errors shop` lists them", out.getvalue())
        (self.copy / srv.RECIPE_FILE).unlink()
        out = io.StringIO()
        with mock.patch.object(srv.Path, "home", return_value=self.home), contextlib.redirect_stdout(out):
            srv.main(["errors", "shop"])
        self.assertIn("has no [errors] table", out.getvalue())


class HelperTests(unittest.TestCase):
    """The account helper: each running copy's count in `copies`, and the `errors` op."""

    def test_copies_and_errors(self):
        from tinyguy import provision
        from test_core import inline_run_as
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            (root / "m.toml").write_text('domain = "example.com"\nusers = true\nadmin_account = "tinyguy"\n')
            from tinyguy import lists
            lists.save(lists.PersonalList("pat", (cfg.Project("web", "O/web", "web"), cfg.Project("api", "O/api", "api"))),
                       root / "lists")                         # pat's list: web and api
            reg = root / "users.json"
            usr.Registry([usr.User("pat@example.com", "pat", "member", "active")], reg).save()
            db = root / "serve.json"
            db.write_text(json.dumps({"slots": {}, "sites": {}}))
            for n in ("web", "api"):
                (root / "projects" / n / ".git").mkdir(parents=True)
                (root / "projects" / n / "compose.yaml").write_text("services: {}\n")
            (root / "projects" / "web" / srv.RECIPE_FILE).write_text('[errors]\nservices = ["php"]\n')
            h = provision.Helper(load_config=lambda: cfg.load(root / "m.toml"), registry_path=reg, lists_dir=root / "lists")
            calls = []

            def as_user(unix, args, **kw):
                calls.append(args)
                if "error-counts" in args:
                    return subprocess.CompletedProcess(args, 0, json.dumps({"web": 3}), "")
                if "errors" in args:
                    return subprocess.CompletedProcess(args, 0, json.dumps({"copy": "web", "declared": True, "count": 3,
                                                                            "groups": [], "notes": [], "sources": []}), "")
                return subprocess.CompletedProcess(args, 0, "web\t1\tmain\t0\tabc x · now\toff\tactive\n"
                                                            "api\t1\tmain\t0\tabc x · now\toff\tactive\n", "")
            with mock.patch.object(provision, "SERVE_DB", db), mock.patch.object(provision, "as_user", side_effect=as_user), \
                    mock.patch.object(provision, "run_as", side_effect=inline_run_as), \
                    mock.patch("pwd.getpwnam") as gp:
                gp.return_value.pw_dir, gp.return_value.pw_uid = d, 1002
                r = h.handle({"op": "copies", "login": "pat@example.com"})
                self.assertEqual((r["copies"]["web"]["errors"], r["copies"]["web"]["errors_declared"]), (3, True))
                self.assertNotIn("errors", r["copies"]["api"])                     # declares none
                self.assertNotIn("errors_declared", r["copies"]["api"])
                counted = next(a for a in calls if "error-counts" in a)
                self.assertEqual(counted[-2:], ["error-counts", "web"])
                got = h.handle({"op": "errors", "login": "pat@example.com", "name": "web"})
                self.assertEqual((got["ok"], got["count"]), (True, 3))
                self.assertEqual(calls[-1], ["python3", "-m", "tinyguy.serve", "errors", "web", "--json"])
                with self.assertRaises(provision.Refused):
                    h.handle({"op": "errors", "login": "pat@example.com", "name": "../x"})

    def test_a_stopped_copy_isnt_counted(self):
        from tinyguy import provision
        h = provision.Helper.__new__(provision.Helper)
        out = {"web": {"exists": True, "serve": "inactive"}}
        with mock.patch.object(provision, "as_user") as au:
            h._error_counts(usr.User("pat@example.com", "pat", "member", "active"), out,
                            {"web": {"recipe": {"errors": True}}})
        au.assert_not_called()
        self.assertEqual(out["web"], {"exists": True, "serve": "inactive", "errors_declared": True})
        out["web"]["serve"] = "failed"                  # a failed site is counted; reading too slowly isn't fatal
        with mock.patch.object(provision, "as_user", side_effect=subprocess.TimeoutExpired("python3", 60)):
            h._error_counts(usr.User("pat@example.com", "pat", "member", "active"), out,
                            {"web": {"recipe": {"errors": True}}})
        self.assertNotIn("errors", out["web"])


if __name__ == "__main__":
    unittest.main()

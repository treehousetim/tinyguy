"""API v1, a copy's site, logs, migrate, reset, checks, errors and Remote Control
(dashboard/api_v1_sites.py): each endpoint sends the helper op the dashboard's own buttons
send, and refuses what it should before the helper is asked.

Run: python3 -m unittest discover -s tests
"""

import sys
import types
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "dashboard"))

try:
    import api_v1
    REGISTRY = getattr(api_v1, "ROUTES", None)
except ImportError:         # the framework isn't on this branch: a stand-in with the same interface
    api_v1 = types.ModuleType("api_v1")

    class _ApiError(Exception):
        def __init__(self, status, code, message):
            super().__init__(message)
            self.status, self.code, self.message = status, code, message

    REGISTRY = {}
    api_v1.ApiError = _ApiError

    def _route(method, path, scope, summary="", mcp=None, body=None, query=None):
        def deco(fn):
            REGISTRY[(method, path)] = {"fn": fn, "scope": scope, "mcp": mcp}
            return fn
        return deco
    api_v1.route = _route
    sys.modules["api_v1"] = api_v1

import api_v1_sites  # noqa: E402

ApiError = api_v1.ApiError
SITE, LOGS, MIGRATE, RESET = "/copies/{name}/site", "/copies/{name}/logs", "/copies/{name}/migrate", "/copies/{name}/reset"
CHECKS, RUN, ERRORS, RC = "/copies/{name}/checks", "/copies/{name}/checks/run", "/copies/{name}/errors", "/copies/{name}/rc"
HANDLERS = {
    ("GET", SITE): api_v1_sites.site_get, ("POST", SITE): api_v1_sites.site_set,
    ("GET", LOGS): api_v1_sites.logs, ("POST", MIGRATE): api_v1_sites.migrate,
    ("POST", RESET): api_v1_sites.reset, ("GET", CHECKS): api_v1_sites.checks_get,
    ("POST", RUN): api_v1_sites.checks_run, ("GET", ERRORS): api_v1_sites.errors,
    ("POST", RC): api_v1_sites.rc,
}


class Ctx:
    def __init__(self, copies=None, refuse=None):
        self.calls, self.jobs = [], []
        self.copies = copies if copies is not None else {
            "app": {"exists": True, "serve": "active", "site": "https://a.example", "health": "ok", "ports": [4000, 4001]}}
        self.refuse = refuse

    def helper(self, payload):
        self.calls.append(payload)
        if self.refuse:
            raise ApiError(422, "refused", self.refuse)
        if payload["op"] == "copies":
            return {"ok": True, "copies": self.copies}
        return {"ok": True, "site": "https://a.example", "log": "line\n", "output": "done", "started": False,
                "rc": "on", "checks": [{"name": "t"}], "running": False}

    def job(self, kind, payload):
        self.jobs.append((kind, payload))
        return 202, {"job": "j1"}


def call(method, path, ctx, params=None, body=None):
    return HANDLERS[(method, path)](ctx, params or {"name": "app"}, body or {})


class Sites(unittest.TestCase):
    def test_site_get(self):
        st, out = call("GET", SITE, Ctx())
        self.assertEqual(st, 200)
        self.assertEqual(out, {"state": "active", "url": "https://a.example", "health": "ok", "ports": [4000, 4001]})

    def test_site_get_unknown_copy(self):
        with self.assertRaises(ApiError) as e:
            call("GET", SITE, Ctx(copies={"app": {"exists": False}}))
        self.assertEqual(e.exception.status, 404)

    def test_site_set_actions(self):
        for action, on in (("start", "on"), ("stop", "off"), ("restart", "restart")):
            c = Ctx()
            st, _ = call("POST", SITE, c, body={"action": action})
            self.assertEqual(st, 200)
            self.assertEqual(c.calls, [{"op": "serve", "name": "app", "on": on}])

    def test_site_set_bad_action(self):
        c = Ctx()
        with self.assertRaises(ApiError) as e:
            call("POST", SITE, c, body={"action": "explode"})
        self.assertEqual(e.exception.status, 400)
        self.assertEqual(c.calls, [])

    def test_logs(self):
        c = Ctx()
        _, out = call("GET", LOGS, c, params={"name": "app", "lines": "50"})
        self.assertEqual(out, {"log": "line\n"})
        self.assertEqual(c.calls, [{"op": "site_log", "name": "app", "lines": 50}])
        call("GET", LOGS, c)
        self.assertEqual(c.calls[-1]["lines"], 200)

    def test_logs_bad_lines(self):
        for bad in ("0", "5001", "x", "-1"):
            c = Ctx()
            with self.assertRaises(ApiError) as e:
                call("GET", LOGS, c, params={"name": "app", "lines": bad})
            self.assertEqual(e.exception.status, 400)
            self.assertEqual(c.calls, [])

    def test_migrate(self):
        c = Ctx()
        self.assertEqual(call("POST", MIGRATE, c), (200, {"output": "done"}))
        self.assertEqual(c.calls, [{"op": "migrate", "name": "app"}])

    def test_reset_needs_the_copys_name(self):
        for body in ({}, {"confirm": "other"}, {"confirm": ""}):
            c = Ctx()
            with self.assertRaises(ApiError) as e:
                call("POST", RESET, c, body=body)
            self.assertEqual(e.exception.status, 400)
            self.assertEqual(c.calls, [])

    def test_reset(self):
        c = Ctx()
        st, _ = call("POST", RESET, c, body={"confirm": "app"})
        self.assertEqual(st, 200)
        self.assertEqual(c.calls, [{"op": "reset", "name": "app"}])

    def test_checks(self):
        c = Ctx()
        _, out = call("GET", CHECKS, c)
        self.assertEqual(out["checks"], [{"name": "t"}])
        self.assertNotIn("ok", out)
        self.assertEqual(c.calls[0]["op"], "checks")

    def test_checks_run_is_a_job(self):
        c = Ctx()
        self.assertEqual(call("POST", RUN, c), (202, {"job": "j1"}))
        self.assertEqual(c.jobs, [("checks_run", {"op": "checks_run", "name": "app", "action": "run"})])
        c = Ctx()
        call("POST", RUN, c, body={"check": "lint"})
        self.assertEqual(c.jobs[0][1]["check"], "lint")

    def test_errors(self):
        c = Ctx()
        call("GET", ERRORS, c)
        self.assertIs(c.calls[0]["since_start"], False)
        c = Ctx()
        call("GET", ERRORS, c, params={"name": "app", "since_start": "true"})
        self.assertIs(c.calls[0]["since_start"], True)

    def test_rc(self):
        for on, word in ((True, "on"), (False, "off")):
            c = Ctx()
            st, _ = call("POST", RC, c, body={"on": on})
            self.assertEqual(st, 200)
            self.assertEqual(c.calls, [{"op": "rc", "name": "app", "on": word}])
        with self.assertRaises(ApiError) as e:
            call("POST", RC, Ctx(), body={"on": "yes"})
        self.assertEqual(e.exception.status, 400)

    def test_a_helper_refusal_passes_through(self):
        with self.assertRaises(ApiError) as e:
            call("POST", MIGRATE, Ctx(refuse="no project called app"))
        self.assertEqual(e.exception.message, "no project called app")


if __name__ == "__main__":
    unittest.main()

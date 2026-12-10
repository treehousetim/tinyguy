"""API v1's framework and personal API tokens: the token rules and file (lib/tinyguy/apitokens.py),
the account helper's api_token_* operations, dashboard/api_v1.py (routes, the caller, Act-As,
scopes, errors, jobs), and the dashboard's part: /auth for /api/v1 and /mcp, the dispatch, the
Settings endpoints, and View as refusing another admin.

Run: python3 -m unittest tests.test_api_v1
"""

import http.client
import json
import os
import stat
import sys
import tempfile
import threading
import time
import unittest
from http.server import ThreadingHTTPServer
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "lib"))
sys.path.insert(0, str(ROOT / "dashboard"))
sys.path.insert(0, str(ROOT / "tests"))
import hermetic  # noqa: E402,F401

from tinyguy import apitokens  # noqa: E402
from tinyguy import config as cfg  # noqa: E402
from tinyguy import provision  # noqa: E402
from tinyguy import users as usr  # noqa: E402
import api_v1  # noqa: E402
import server  # noqa: E402

PEOPLE = [usr.User("alice@example.com", "alice", "admin", "active"),
          usr.User("pat@example.com", "pat", "member", "active"),
          usr.User("bob@example.com", "bob", "admin", "active"),
          usr.User("gone@example.com", "gone", "member", "revoked"),
          usr.User("new@example.com", "newbie", "member", "invited")]


class TokenRules(unittest.TestCase):
    def setUp(self):
        self.d = apitokens.empty()

    def make(self, login="pat@example.com", account="pat", admin=False, **kw):
        args = {"name": "laptop", "scopes": ["read"], "days": None, **kw}
        return apitokens.create(self.d, login, account, admin, args["name"], args["scopes"], args["days"])

    def test_create_keeps_only_a_hash(self):
        tok, rec = self.make()
        self.assertRegex(tok, apitokens.TOKEN_RE)
        self.assertNotIn(tok, json.dumps(self.d))
        self.assertEqual(rec["hash"], apitokens.hash_token(tok))
        self.assertEqual(rec["expires"] - rec["created"], 90 * 86400)
        self.assertNotIn("hash", apitokens.public(rec))

    def test_create_refusals(self):
        for kw, code in (({"name": ""}, "bad_request"), ({"name": "x" * 61}, "bad_request"),
                         ({"scopes": []}, "bad_request"), ({"scopes": ["root"]}, "bad_request"),
                         ({"scopes": ["admin"]}, "forbidden"), ({"days": 366}, "bad_request"),
                         ({"days": 0}, "bad_request"), ({"days": True}, "bad_request")):
            with self.subTest(kw):
                with self.assertRaises(apitokens.Refusal) as e:
                    self.make(**kw)
                self.assertEqual(e.exception.code, code)
        self.make(name="one")
        with self.assertRaises(apitokens.Refusal):
            self.make(name="ONE")                       # names are the person's, case aside
        _, rec = self.make(name="adm", admin=True, scopes=["admin", "read"], days=365)
        self.assertEqual(rec["scopes"], ["read", "admin"])
        for i in range(apitokens.MAX_TOKENS - 2):
            self.make(name=f"t{i}")
        with self.assertRaises(apitokens.Refusal):
            self.make(name="one too many")

    def test_check(self):
        tok, rec = self.make()
        out, _ = apitokens.check(self.d, tok, PEOPLE)
        self.assertEqual((out["login"], out["account"], out["role"]), ("pat@example.com", "pat", "member"))
        for bad in ("", "tg_short", "ghp_" + "a" * 40, None, apitokens.new_token()):
            with self.assertRaises(apitokens.Refusal) as e:
                apitokens.check(self.d, bad, PEOPLE)
            self.assertEqual(e.exception.code, "unauthorized")
        with self.assertRaises(apitokens.Refusal):
            apitokens.check(self.d, tok, PEOPLE, now=rec["expires"])          # expired
        revoked = [usr.User("pat@example.com", "pat", "member", "revoked")]
        with self.assertRaises(apitokens.Refusal):
            apitokens.check(self.d, tok, revoked)                               # its person is revoked
        apitokens.revoke(self.d, "pat", rec["id"])
        with self.assertRaises(apitokens.Refusal):
            apitokens.check(self.d, tok, PEOPLE)

    def test_act_as(self):
        adm, _ = self.make("alice@example.com", "alice", admin=True, name="a")
        mem, _ = self.make(name="p")
        out, _ = apitokens.check(self.d, adm, PEOPLE, act_as="pat@example.com")
        self.assertEqual(out["acting_as"], {"login": "pat@example.com", "account": "pat", "role": "member"})
        out, _ = apitokens.check(self.d, adm, PEOPLE, act_as="PAT")               # an account name too
        self.assertEqual(out["acting_as"]["login"], "pat@example.com")
        out, _ = apitokens.check(self.d, adm, PEOPLE, act_as="alice@example.com")  # themselves: no Act-As
        self.assertNotIn("acting_as", out)
        for tok, who in ((mem, "alice@example.com"), (adm, "bob@example.com"), (adm, "gone@example.com"),
                         (adm, "new@example.com"), (adm, "nobody@example.com")):
            with self.subTest(who):
                with self.assertRaises(apitokens.Refusal) as e:
                    apitokens.check(self.d, tok, PEOPLE, act_as=who)
                self.assertEqual(e.exception.code, "forbidden")
        with self.assertRaises(apitokens.Refusal):
            apitokens.check(self.d, adm, PEOPLE, act_as="pat", account_exists=lambda u: False)
        # The role comes from the user list at each check, not the token: demoted, refused.
        demoted = [usr.User("alice@example.com", "alice", "member", "active"), *PEOPLE[1:]]
        with self.assertRaises(apitokens.Refusal):
            apitokens.check(self.d, adm, demoted, act_as="pat")

    def test_acted_and_touch(self):
        for i in range(apitokens.ACTED_KEEP + 3):
            apitokens.note_acted(self.d, "pat", "alice@example.com", f"GET /x{i}", "a", now=i)
        acted = apitokens.acted(self.d, "pat")
        self.assertEqual((len(acted), acted[0]["what"]), (apitokens.ACTED_KEEP, f"GET /x{apitokens.ACTED_KEEP + 2}"))
        rec = {"last_used": 0}
        self.assertTrue(apitokens.touch(rec, now=1000))
        self.assertFalse(apitokens.touch(rec, now=1030))
        self.assertTrue(apitokens.touch(rec, now=1061))


class HelperOps(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        users = self.tmp / "users.json"
        usr.Registry(list(PEOPLE), users).save()
        self.h = provision.Helper(registry_path=users, dry_run=True)
        self.h.api_tokens = self.tmp / "api" / "tokens.json"

    def test_create_list_check_revoke(self):
        h = self.h
        r = h.handle({"op": "api_token_create", "login": "pat@example.com", "name": "laptop", "scopes": ["read", "agents"]})
        tok = r["token"]
        self.assertEqual(r["info"]["scopes"], ["read", "agents"])
        f = h.api_tokens
        self.assertEqual(stat.S_IMODE(f.stat().st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(f.parent.stat().st_mode), 0o700)
        self.assertNotIn(tok, f.read_text())
        bad = h.handle({"op": "api_token_create", "login": "pat@example.com", "name": "x", "scopes": ["admin"]})
        self.assertEqual((bad["ok"], bad["code"]), (False, "forbidden"))
        c = h.handle({"op": "api_token_check", "token": tok, "what": "GET /me"})
        self.assertEqual((c["ok"], c["login"], c["token"]["name"]), (True, "pat@example.com", "laptop"))
        lst = h.handle({"op": "api_tokens", "login": "pat@example.com"})
        self.assertEqual(lst["scopes"], ["read", "control", "agents"])
        self.assertGreater(lst["tokens"][0]["last_used"], 0)
        self.assertNotIn("hash", lst["tokens"][0])
        self.assertTrue(h.handle({"op": "api_token_revoke", "login": "pat@example.com", "id": r["info"]["id"]})["ok"])
        c = h.handle({"op": "api_token_check", "token": tok})
        self.assertEqual((c["ok"], c["code"]), (False, "unauthorized"))
        with self.assertRaises(provision.Refused):            # not active: no tokens
            h.handle({"op": "api_token_create", "login": "gone@example.com", "name": "x", "scopes": ["read"]})

    def test_act_as_is_recorded(self):
        h = self.h
        tok = h.handle({"op": "api_token_create", "login": "alice@example.com", "name": "ops",
                        "scopes": ["read", "admin"]})["token"]
        with mock.patch.object(provision.subprocess, "run") as run:
            c = h.handle({"op": "api_token_check", "token": tok, "act_as": "pat@example.com", "what": "GET /copies"})
        self.assertEqual(c["acting_as"]["login"], "pat@example.com")
        logged = [a.args[0][-1] for a in run.call_args_list if a.args and a.args[0][:1] == ["logger"]]
        self.assertIn("api as=pat@example.com op=GET /copies by=alice@example.com via token ops", logged)
        acted = h.handle({"op": "api_tokens", "login": "pat@example.com"})["acted"]
        self.assertEqual((acted[0]["by"], acted[0]["what"], acted[0]["token"]), ("alice@example.com", "GET /copies", "ops"))
        c = h.handle({"op": "api_token_check", "token": tok, "act_as": "bob@example.com"})
        self.assertEqual((c["ok"], c["code"]), (False, "forbidden"))

    def test_revoking_a_person_deletes_their_tokens(self):
        h = self.h
        tok = h.handle({"op": "api_token_create", "login": "pat@example.com", "name": "l", "scopes": ["read"]})["token"]
        with mock.patch.object(h, "ssh_sync", return_value=""), mock.patch.object(provision.subprocess, "run"):
            r = h.handle({"op": "revoke", "actor": "alice@example.com", "role": "admin", "login": "pat@example.com"})
        self.assertIn("API tokens deleted: 1", r["done"])
        self.assertEqual(apitokens.load(h.api_tokens)["tokens"], [])
        self.assertFalse(h.handle({"op": "api_token_check", "token": tok})["ok"])


def bearer(tok, **more):
    return {"Authorization": f"Bearer {tok}", **more}


class Framework(unittest.TestCase):
    def setUp(self):
        self.asked = []
        self.tb = api_v1.TestBackend(helper=lambda p: self.asked.append(p) or {"ok": True, "branches": ["main"]}).install()
        self.addCleanup(self.tb.uninstall)
        self.tb.person("bob@example.com", role="admin")
        self.tb.person("gone@example.com", status="revoked")
        self.pat = self.tb.token("pat@example.com")
        self.alice = self.tb.token("alice@example.com", role="admin", name="ops")
        self.reader = self.tb.token("pat@example.com", scopes=("read",), name="ro")

    def test_me_and_errors(self):
        st, b = api_v1.dispatch("GET", "/api/v1/me", bearer(self.pat), None)
        self.assertEqual((st, b["login"], b["unix"], b["role"], b["token"]["name"]),
                         (200, "pat@example.com", "pat", "member", "test"))
        self.assertNotIn("acting_as", b)
        st, b = api_v1.dispatch("GET", "/api/v1/me", {}, None)
        self.assertEqual((st, b["error"]["code"]), (401, "unauthorized"))
        st, b = api_v1.dispatch("GET", "/api/v1/me", {"Authorization": "Bearer tg_" + "x" * 43}, None)
        self.assertEqual(st, 401)
        st, b = api_v1.dispatch("GET", "/API/V1/me/", {"authorization": f"bearer {self.pat}"}, None)
        self.assertEqual(st, 200)
        st, b = api_v1.dispatch("GET", "/api/v1/nothing", bearer(self.pat), None)
        self.assertEqual((st, b["error"]["code"]), (404, "not_found"))
        st, b = api_v1.dispatch("POST", "/api/v1/me", bearer(self.pat), None)
        self.assertEqual(st, 405)
        st, b = api_v1.dispatch("GET", "/api/v1/../me", bearer(self.pat), None)
        self.assertEqual(st, 404)

    def test_route_fields_scope_and_helper(self):
        seen = {}

        @api_v1.route("POST", "/tests/{name}/thing", scope="control", summary="t", mcp="test_thing",
                      body={"n": ("integer", True, "a number"), "flag": ("boolean", False, "")},
                      query={"lines": ("integer", False, "")})
        def thing(ctx, params, body):
            seen.update(params=params, body=body)
            return 200, [ctx.helper({"op": "branches", "name": params["name"], "login": "evil"})]
        self.addCleanup(lambda: api_v1.ROUTES.remove(api_v1.find_tool("test_thing")))

        st, b = api_v1.dispatch("POST", "/api/v1/tests/a%20b/thing?lines=5", bearer(self.pat), b'{"n": 3}')
        self.assertEqual((st, b["items"][0]["branches"]), (200, ["main"]))
        self.assertEqual(seen, {"params": {"name": "a b", "lines": "5"}, "body": {"n": 3}})
        self.assertEqual(self.asked[-1], {"op": "branches", "name": "a b", "login": "pat@example.com",
                                          "actor": "pat@example.com", "role": "member"})
        for raw, q in ((b'{"n": "3"}', ""), (b'{"n": true}', ""), (b"{}", ""), (b'{"n": 1, "x": 1}', ""),
                       (b"[1]", ""), (b"nope", ""), (b'{"n": 1}', "?lines=x")):
            with self.subTest(raw):
                st, b = api_v1.dispatch("POST", f"/api/v1/tests/a/thing{q}", bearer(self.pat), raw)
                self.assertEqual((st, b["error"]["code"]), (400, "bad_request"))
        st, b = api_v1.dispatch("POST", "/api/v1/tests/a%2Fb/thing", bearer(self.pat), b'{"n": 1}')
        self.assertEqual(st, 404)
        st, b = api_v1.dispatch("POST", "/api/v1/tests/a/thing", bearer(self.reader), b'{"n": 1}')
        self.assertEqual((st, b["error"]["code"]), (403, "forbidden"))
        self.tb.fake = lambda p: {"ok": False, "error": "you have no copy called a"}
        st, b = api_v1.dispatch("POST", "/api/v1/tests/a/thing", bearer(self.pat), b'{"n": 1}')
        self.assertEqual((st, b), (400, {"error": {"code": "refused", "message": "you have no copy called a"}}))
        self.tb.fake = mock.Mock(side_effect=FileNotFoundError)
        st, b = api_v1.dispatch("POST", "/api/v1/tests/a/thing", bearer(self.pat), b'{"n": 1}')
        self.assertEqual((st, b["error"]["code"]), (503, "unavailable"))

    def test_act_as(self):
        st, b = api_v1.dispatch("GET", "/api/v1/me", bearer(self.alice, **{"Act-As": "pat@example.com"}), None)
        self.assertEqual((st, b["login"], b["acting_as"], b["token"]["login"]), (200, "pat@example.com", "pat@example.com",
                                                                                 "alice@example.com"))
        self.assertEqual(self.tb.audits, ["as=pat@example.com op=GET /me by=alice@example.com via token ops"])
        for tok, who in ((self.pat, "alice@example.com"), (self.alice, "bob@example.com"),
                         (self.alice, "gone@example.com"), (self.alice, "x@example.com")):
            st, b = api_v1.dispatch("GET", "/api/v1/me", bearer(tok, **{"Act-As": who}), None)
            self.assertEqual((st, b["error"]["code"]), (403, "forbidden"), who)

    def test_person_only_ops_under_act_as(self):
        ctx = api_v1.authenticate(bearer(self.alice, **{"Act-As": "pat"}))
        for op in ("ssh_key_add", "copy_check", "copy_diff", "secrets_set", "api_token_create"):
            with self.assertRaises(api_v1.ApiError) as e:
                ctx.helper({"op": op})
            self.assertEqual(e.exception.status, 403)
        ctx.helper({"op": "branches", "name": "web"})
        self.assertEqual(self.tb.audits[-1], "as=pat@example.com op=branches name=web by=alice@example.com via token ops")
        self.assertEqual(self.asked[-1]["actor"], "pat@example.com")

    def test_dispatch_as(self):
        ctx = api_v1.authenticate(bearer(self.alice))
        st, b = api_v1.dispatch_as(ctx, api_v1.find_tool("whoami"), {"act_as": "pat@example.com"})
        self.assertEqual((st, b["acting_as"]), (200, "pat@example.com"))
        self.assertIn("mcp whoami: GET /me", self.tb.audits[-1])
        st, b = api_v1.dispatch_as(ctx, api_v1.find_tool("whoami"), {})
        self.assertEqual((st, b["login"]), (200, "alice@example.com"))
        st, b = api_v1.dispatch_as(ctx, api_v1.find_tool("whoami"), {}, act_as="bob@example.com")
        self.assertEqual(st, 403)

    def test_jobs(self):
        ctx = api_v1.authenticate(bearer(self.pat))
        gate = threading.Event()
        self.tb.fake = lambda p: gate.wait(5) and {"ok": True, "output": "cloned\n"}
        st, b = ctx.job("clone", {"op": "clone", "name": "web"})
        self.assertEqual(st, 202)
        path = f"/api/v1/jobs/{b['job']}"
        st, j = api_v1.dispatch("GET", path, bearer(self.pat), None)
        self.assertEqual((st, j["state"]), (200, "running"))
        gate.set()
        for _ in range(100):
            st, j = api_v1.dispatch("GET", path, bearer(self.pat), None)
            if j["state"] != "running":
                break
            time.sleep(0.02)
        self.assertEqual((j["state"], j["output_tail"], j["result"]["ok"]), ("done", "cloned\n", True))
        st, _ = api_v1.dispatch("GET", path, bearer(self.alice), None)              # someone else's job
        self.assertEqual(st, 404)
        self.tb.fake = lambda p: {"ok": False, "error": "no"}
        st, b = ctx.job("clone", {"op": "clone", "name": "web"})
        for _ in range(100):
            j = api_v1.JOBS[b["job"]]
            if j["state"] != "running":
                break
            time.sleep(0.02)
        self.assertEqual((j["state"], j["result"]["error"]["message"]), ("failed", "no"))

    def test_registry_refuses_mistakes(self):
        for args in (("GET", "/me", "read", "x"), ("GET", "/x", "root", "x"), ("GET", "x", "read", "x"),
                     ("GET", "/a/{Bad}", "read", "x")):
            with self.assertRaises(ValueError):
                api_v1.route(*args)(lambda c, p, b: (200, {}))


class Dashboard(unittest.TestCase):
    table = {"100.64.0.1": {"login": "alice@example.com", "device": "mac"},
             "100.64.0.2": {"login": "pat@example.com", "device": "phone"},
             "100.64.0.3": {"login": "stranger@example.com", "device": "ci"}}

    @classmethod
    def setUpClass(cls):
        from test_core import FakeIdentity, MULTI
        handler = type("H", (server.Handler,), {})
        handler.identity = FakeIdentity(cls.table, owner="alice@example.com", own={"100.64.0.9"})
        reg = usr.Registry(list(PEOPLE))
        handler.access = server.Access(handler.identity, load_config=lambda: cfg.parse(MULTI),
                                       load_registry=lambda: reg, current_user="tg")
        handler.hub = server.Hub()
        handler.state = None
        cls.handler = handler
        cls.srv = ThreadingHTTPServer(("127.0.0.1", 0), handler)
        threading.Thread(target=cls.srv.serve_forever, daemon=True).start()

    @classmethod
    def tearDownClass(cls):
        cls.srv.shutdown()

    def call(self, method, path, headers=None, body=None):
        c = http.client.HTTPConnection("127.0.0.1", self.srv.server_address[1], timeout=10)
        c.request(method, path, body=body, headers=headers or {})
        r = c.getresponse()
        data = r.read()
        c.close()
        return r, data

    def auth(self, ip, uri):
        return self.call("GET", "/auth?route=dashboard", {"X-Forwarded-For": ip, "X-Forwarded-Uri": uri,
                                                          "X-Forwarded-Host": "tinyguy.example.com"})

    def test_auth_lets_tailnet_devices_reach_the_api_without_an_identity(self):
        for uri in ("/api/v1/me", "/API/v1/copies?x=1", "/mcp", "/mcp/"):
            r, _ = self.auth("100.64.0.3", uri)                     # not invited: the token decides
            self.assertEqual((r.status, r.getheader("X-Tinyguy-Role"), r.getheader("X-Tinyguy-User")),
                             (204, "api", ""), uri)
        self.handler.hub.impersonate("alice@example.com", {"login": "pat@example.com", "unix": "pat", "role": "member"})
        try:                                                          # View as doesn't reach the API
            r, _ = self.auth("100.64.0.1", "/api/v1/me")
            self.assertEqual((r.getheader("X-Tinyguy-Actor"), r.getheader("X-Tinyguy-Role")), (None, "api"))
        finally:
            self.handler.hub.stop_impersonating("alice@example.com")
        for ip in ("192.0.2.1", "100.64.0.8", "100.64.0.9"):         # off the tailnet, unknown, this machine
            r, _ = self.auth(ip, "/api/v1/me")
            self.assertEqual(r.status, 403, ip)
        r, _ = self.auth("100.64.0.3", "/api/v1/../state")            # not the API: the person's rules
        self.assertEqual(r.status, 403)

    def test_dispatch_and_api_role(self):
        with api_v1.TestBackend() as tb:
            tok = tb.token("pat@example.com")
            r, data = self.call("GET", "/api/v1/me", {"Authorization": f"Bearer {tok}", "X-Tinyguy-Role": "api"})
            self.assertEqual((r.status, json.loads(data)["login"]), (200, "pat@example.com"))
            r, data = self.call("GET", "/api/v1/me", {"X-Tinyguy-Role": "api"})
            self.assertEqual((r.status, r.getheader("WWW-Authenticate")), (401, 'Bearer realm="tinyguy"'))
            r, _ = self.call("DELETE", "/api/v1/me", {"Authorization": f"Bearer {tok}"})
            self.assertEqual(r.status, 405)
        r, _ = self.call("GET", "/api/state", {"X-Tinyguy-Role": "api"})   # the API's pass opens nothing else
        self.assertEqual(r.status, 403)

    def test_tokens_endpoints_and_view_as(self):
        asked = []
        h = {"X-Tailnet-User": "pat@example.com", "X-Tinyguy-User": "pat", "X-Tinyguy-Role": "member",
             "Content-Type": "application/json"}
        with mock.patch.object(server.provision, "request", side_effect=lambda p, timeout=0: asked.append(p) or {"ok": True}):
            self.assertEqual(self.call("GET", "/api/tokens", h)[0].status, 200)
            body = json.dumps({"name": "n", "scopes": ["read"], "days": 30})
            self.assertEqual(self.call("POST", "/api/tokens/create", h, body)[0].status, 200)
            self.assertEqual(self.call("POST", "/api/tokens/revoke", h, json.dumps({"id": "abc"}))[0].status, 200)
            self.assertEqual([a["op"] for a in asked], ["api_tokens", "api_token_create", "api_token_revoke"])
            self.assertEqual(asked[1]["login"], "pat@example.com")
            va = {**h, "X-Tinyguy-Actor": "alice@example.com"}
            for method, path, b in (("GET", "/api/tokens", None), ("POST", "/api/tokens/create", body),
                                    ("POST", "/api/tokens/revoke", json.dumps({"id": "abc"}))):
                self.assertEqual(self.call(method, path, va, b)[0].status, 403, path)
            self.assertEqual(len(asked), 3)
            adm = {"X-Tailnet-User": "alice@example.com", "X-Tinyguy-User": "alice", "X-Tinyguy-Role": "admin",
                   "Content-Type": "application/json"}
            r, data = self.call("POST", "/api/impersonate/start", adm, json.dumps({"login": "bob@example.com"}))
            self.assertEqual(r.status, 403)
            self.assertIn("another admin", json.loads(data)["error"])
            self.assertIsNone(self.handler.hub.impersonating("alice@example.com"))


if __name__ == "__main__":
    unittest.main()

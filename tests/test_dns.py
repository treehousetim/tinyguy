"""DNS providers: the records clients (no network: urllib is replaced), checking
credentials, rewriting [dns] in the config, the root helper's dns_* operations and the
background job that applies a change.

Run: python3 -m unittest discover -s tests
"""

import io
import json
import os
import stat
import sys
import tempfile
import tomllib
import unittest
import urllib.error
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "lib"))
sys.path.insert(0, str(ROOT / "tests"))
import hermetic  # noqa: E402,F401  (every TINYGUY_* path: the template, or a temporary folder)

from tinyguy import config as cfg  # noqa: E402
from tinyguy import dnsjob  # noqa: E402
from tinyguy import dnsprovider as dp  # noqa: E402
from tinyguy import provision  # noqa: E402


class FakeResponse:
    def __init__(self, body):
        self.body = json.dumps(body).encode()

    def read(self):
        return self.body

    def __enter__(self):
        return self

    def __exit__(self, *a):
        return False


def http_error(code, body=b'{"message": "no"}'):
    return urllib.error.HTTPError("https://x", code, "err", {}, io.BytesIO(body))


class ApiCase(unittest.TestCase):
    """urlopen replaced: each call takes the next answer (a dict / list, or an exception)."""

    def setUp(self):
        self.sent, self.answers = [], []

        def urlopen(req, timeout=None):
            self.sent.append((req.get_method(), req.full_url, json.loads(req.data) if req.data else None,
                              req.get_header("Authorization")))
            a = self.answers.pop(0)
            if isinstance(a, Exception):
                raise a
            return FakeResponse(a)
        p = mock.patch("urllib.request.urlopen", urlopen)
        p.start()
        self.addCleanup(p.stop)


class HetznerTests(ApiCase):
    API = "https://api.hetzner.cloud/v1"

    def setUp(self):
        super().setUp()
        self.h = dp.Hetzner({"HETZNER_API_TOKEN": "htok"})

    def test_zones_pages_and_records(self):
        self.answers = [
            {"zones": [{"id": 1, "name": "example.com"}], "meta": {"pagination": {"next_page": 2}}},
            {"zones": [{"id": 2, "name": "example.org"}], "meta": {"pagination": {"next_page": None}}},
            {"rrsets": [
                {"id": "*.dev/A", "name": "*.dev", "type": "A", "records": [{"value": "100.64.0.1"}]},
                {"id": "@/TXT", "name": "@", "type": "TXT",
                 "records": [{"value": '"v=spf1 -all"'}, {"value": '"google-site-verification=x"'}]},
                {"id": "send/MX", "name": "send", "type": "MX", "records": [{"value": "10 mx.example.net."}]},
                {"id": "k/TXT", "name": "k", "type": "TXT", "records": [{"value": '"p=AB" "CD"'}]}],
             "meta": {"pagination": {"next_page": None}}},
        ]
        self.assertEqual(self.h.zones(), ["example.com", "example.org"])
        recs = self.h.records("example.com")
        self.assertEqual([(r["type"], r["name"], r["data"]) for r in recs], [
            ("A", "*.dev", "100.64.0.1"), ("TXT", "@", "v=spf1 -all"), ("TXT", "@", "google-site-verification=x"),
            ("MX", "send", "mx.example.net"), ("TXT", "k", "p=ABCD")])
        self.assertEqual([(m, u) for m, u, _, _ in self.sent], [
            ("GET", f"{self.API}/zones?per_page=50&page=1"), ("GET", f"{self.API}/zones?per_page=50&page=2"),
            ("GET", f"{self.API}/zones/example.com/rrsets?per_page=50&page=1")])
        self.assertTrue(all(auth == "Bearer htok" for *_, auth in self.sent))

    def test_create_new_set_and_add_to_set(self):
        self.answers = [http_error(404), {"rrset": {}},
                        {"rrset": {"records": [{"value": '"google-site-verification=x"'}]}}, {"action": {}}]
        self.h.create("example.com", "A", "*.dev", "100.64.0.1", 300)
        self.h.create("example.com", "TXT", "@", "v=spf1 include:x -all", 300)
        self.assertEqual(self.sent[0][:2], ("GET", f"{self.API}/zones/example.com/rrsets/*.dev/A"))
        self.assertEqual(self.sent[1][:3], ("POST", f"{self.API}/zones/example.com/rrsets",
                                            {"name": "*.dev", "type": "A", "ttl": 300,
                                             "records": [{"value": "100.64.0.1"}]}))
        self.assertEqual(self.sent[3][:3], ("POST", f"{self.API}/zones/example.com/rrsets/@/TXT/actions/set_records",
                                            {"records": [{"value": '"google-site-verification=x"'},
                                                         {"value": '"v=spf1 include:x -all"'}]}))

    def test_update_replaces_only_that_value(self):
        self.answers = [{"rrsets": [{"name": "@", "type": "TXT",
                                     "records": [{"value": '"v=spf1 -all"'}, {"value": '"other"'}]}]},
                        {"rrset": {"records": [{"value": '"v=spf1 -all"'}, {"value": '"other"'}]}}, {"action": {}}]
        spf = next(r for r in self.h.records("example.com") if r["data"].startswith("v=spf1"))
        self.h.update("example.com", spf["id"], "TXT", "@", "v=spf1 include:x -all", 300)
        self.assertEqual(self.sent[-1][2], {"records": [{"value": '"v=spf1 include:x -all"'}, {"value": '"other"'}]})

    def test_mx_and_cname_values(self):
        self.answers = [http_error(404), {}, http_error(404), {}]
        self.h.create("example.com", "MX", "send", "mx.example.net", 300, 10)
        self.h.create("example.com", "CNAME", "www", "example.net", 300)
        self.assertEqual(self.sent[1][2]["records"], [{"value": "10 mx.example.net."}])
        self.assertEqual(self.sent[3][2]["records"], [{"value": "example.net."}])

    def test_check(self):
        self.answers = [{"zones": [{"name": "example.com"}]}, {"rrsets": []}]
        self.assertEqual(self.h.check("tinyguy.example.com"),
                         {"ok": True, "message": "Token works; zone example.com found"})
        self.answers = [{"zones": [{"name": "example.org"}]}]
        r = self.h.check("example.com")
        self.assertFalse(r["ok"])
        self.assertIn("can't see example.com", r["message"])
        self.answers = [http_error(401)]
        self.assertEqual(self.h.check("example.com"),
                         {"ok": False, "message": "Hetzner refused the credentials (HTTP 401: no)"})
        self.answers = [http_error(401, b'{"error": {"code": "unauthorized", "message": "token invalid"}}')]
        self.assertEqual(self.h.check("example.com")["message"],
                         "Hetzner refused the credentials (HTTP 401: token invalid)")


class PorkbunTests(ApiCase):
    API = "https://api.porkbun.com/api/json/v3"
    KEYS = {"apikey": "pk1_key", "secretapikey": "sk1_secret"}

    def setUp(self):
        super().setUp()
        self.p = dp.Porkbun({"PORKBUN_API_KEY": "pk1_key", "PORKBUN_API_SECRET_KEY": "sk1_secret"})

    def test_zones_and_records(self):
        self.answers = [{"status": "SUCCESS", "domains": [{"domain": "example.com"}, {"domain": "example.org"}]},
                        {"status": "SUCCESS", "records": [
                            {"id": "11", "name": "example.com", "type": "A", "content": "1.2.3.4", "ttl": "600"},
                            {"id": "12", "name": "*.dev.example.com", "type": "A", "content": "100.64.0.1"},
                            {"id": "13", "name": "send.example.com", "type": "MX", "content": "mx.example.net",
                             "prio": "10"}]}]
        self.assertEqual(self.p.zones(), ["example.com", "example.org"])
        self.assertEqual([(r["id"], r["name"], r["data"]) for r in self.p.records("example.com")],
                         [("11", "@", "1.2.3.4"), ("12", "*.dev", "100.64.0.1"), ("13", "send", "mx.example.net")])
        self.assertEqual(self.sent[0], ("POST", f"{self.API}/domain/listAll", {**self.KEYS, "start": "0"}, None))
        self.assertEqual(self.sent[1], ("POST", f"{self.API}/dns/retrieve/example.com", self.KEYS, None))

    def test_create_and_edit(self):
        self.answers = [{"status": "SUCCESS", "id": 99}, {"status": "SUCCESS"}, {"status": "SUCCESS"}]
        self.p.create("example.com", "A", "*.dev", "100.64.0.1", 300)
        self.p.update("example.com", "12", "A", "@", "100.64.0.2", 300)
        self.p.create("example.com", "MX", "send", "mx.example.net.", 300, 10)
        self.assertEqual(self.sent[0][:3], ("POST", f"{self.API}/dns/create/example.com",
                                            {**self.KEYS, "name": "*.dev", "type": "A", "content": "100.64.0.1",
                                             "ttl": 600}))
        self.assertEqual(self.sent[1][:3], ("POST", f"{self.API}/dns/edit/example.com/12",
                                            {**self.KEYS, "name": "", "type": "A", "content": "100.64.0.2",
                                             "ttl": 600}))
        self.assertEqual(self.sent[2][2], {**self.KEYS, "name": "send", "type": "MX", "content": "mx.example.net",
                                           "ttl": 600, "prio": 10})

    def test_error_status(self):
        self.answers = [{"status": "ERROR", "message": "Invalid API key."}]
        with self.assertRaises(dp.DnsApiError):
            self.p.zones()

    def test_check(self):
        self.answers = [{"status": "SUCCESS", "domains": [{"domain": "example.com"}]},
                        {"status": "SUCCESS", "records": []}]
        self.assertEqual(self.p.check("example.com"), {"ok": True, "message": "API keys work; zone example.com found"})
        self.answers = [{"status": "SUCCESS", "domains": [{"domain": "example.com"}]},
                        http_error(400, b'{"status": "ERROR", "message": "Domain is not opted in to API access."}')]
        r = self.p.check("example.com")
        self.assertFalse(r["ok"])
        self.assertIn("turn on API access", r["message"])


class GandiTests(ApiCase):
    API = "https://api.gandi.net/v5/livedns"

    def setUp(self):
        super().setUp()
        self.g = dp.Gandi({"GANDI_BEARER_TOKEN": "pat_x"})

    def test_zones_and_records(self):
        self.answers = [[{"fqdn": "example.com"}],
                        [{"rrset_name": "*.dev", "rrset_type": "A", "rrset_values": ["100.64.0.1"]},
                         {"rrset_name": "@", "rrset_type": "MX", "rrset_values": ["10 spool.mail.gandi.net."]}]]
        self.assertEqual(self.g.zones(), ["example.com"])
        recs = self.g.records("example.com")
        self.assertEqual([(r["type"], r["name"], r["data"]) for r in recs],
                         [("A", "*.dev", "100.64.0.1"), ("MX", "@", "spool.mail.gandi.net")])
        self.assertEqual([u for _, u, _, _ in self.sent], [f"{self.API}/domains?per_page=100&page=1",
                                                           f"{self.API}/domains/example.com/records"])
        self.assertEqual(self.sent[0][3], "Bearer pat_x")

    def test_create_and_update_put_the_set(self):
        self.answers = [http_error(404), {"message": "created"},
                        {"rrset_values": ["100.64.0.9"]}, {"message": "ok"}]
        self.g.create("example.com", "A", "*.dev", "100.64.0.1", 300)
        self.g.update("example.com", json.dumps(["*.dev", "A", "100.64.0.9"]), "A", "*.dev", "100.64.0.1", 300)
        self.assertEqual(self.sent[0][:2], ("GET", f"{self.API}/domains/example.com/records/*.dev/A"))
        self.assertEqual(self.sent[1][:3], ("PUT", f"{self.API}/domains/example.com/records/*.dev/A",
                                            {"rrset_values": ["100.64.0.1"], "rrset_ttl": 300}))
        self.assertEqual(self.sent[3][2], {"rrset_values": ["100.64.0.1"], "rrset_ttl": 300})

    def test_check(self):
        self.answers = [[{"fqdn": "example.org"}]]
        r = self.g.check("example.com")
        self.assertFalse(r["ok"])
        self.assertIn("Token works, but it can't see example.com", r["message"])


class CheckTests(ApiCase):
    def test_cloudflare_verify_then_zone(self):
        self.answers = [{"success": True, "result": {"status": "active"}},
                        {"success": True, "result": [{"id": "z", "name": "example.com"}],
                         "result_info": {"total_pages": 1}},
                        {"success": True, "result": [], "result_info": {"total_pages": 1}}]
        r = dp.check("cloudflare", {"CF_API_TOKEN": "cftoken1"}, "example.com")
        self.assertEqual(r, {"ok": True, "message": "Token works; zone example.com found"})
        self.assertEqual(self.sent[0][1], "https://api.cloudflare.com/client/v4/user/tokens/verify")

    def test_cloudflare_without_zone(self):
        self.answers = [{"success": True, "result": {"status": "active"}},
                        {"success": True, "result": [], "result_info": {"total_pages": 1}}]
        r = dp.check("cloudflare", {"CF_API_TOKEN": "cftoken1"}, "example.com")
        self.assertEqual(r["message"], "Token works, but it can't see example.com: give it Zone:Read and DNS:Edit on that zone")

    def test_cloudflare_refused(self):
        body = b'{"success": false, "errors": [{"code": 1000, "message": "Invalid API Token"}]}'
        self.answers = [http_error(401, body), http_error(401, body)]
        r = dp.check("cloudflare", {"CF_API_TOKEN": "cftoken1"}, "example.com")
        self.assertEqual(r, {"ok": False, "message": "Cloudflare refused the credentials (HTTP 401: Invalid API Token)"})

    def test_porkbun_bad_keys_are_refused_credentials(self):
        body = b'{"status": "ERROR", "message": "Invalid API key. (001)", "code": "INVALID_API_KEYS_001"}'
        self.answers = [http_error(400, body)]
        r = dp.check("porkbun", {"PORKBUN_API_KEY": "pk1_x", "PORKBUN_API_SECRET_KEY": "sk1_x"}, "example.com")
        self.assertEqual(r["message"], "Porkbun refused the credentials (HTTP 400: Invalid API key. (001))")

    def test_digitalocean(self):
        self.answers = [{"domains": [{"name": "example.com"}]}, {"domain_records": []}]
        self.assertTrue(dp.check("digitalocean", {"DO_AUTH_TOKEN": "dotoken"}, "example.com")["ok"])

    def test_unreachable(self):
        self.answers = [urllib.error.URLError("Name or service not known")]
        r = dp.check("digitalocean", {"DO_AUTH_TOKEN": "dotoken"}, "example.com")
        self.assertEqual(r, {"ok": False, "message": "couldn't reach DigitalOcean: Name or service not known"})

    def test_no_records_client_and_missing(self):
        self.assertEqual(dp.check("route53", {}, "example.com"), {"ok": None, "message": dp.UNCHECKED})
        self.assertEqual(dp.check("porkbun", {"PORKBUN_API_KEY": "k"}, "example.com"),
                         {"ok": False, "message": "PORKBUN_API_SECRET_KEY not set"})
        self.assertEqual(self.sent, [])

    def test_message_never_has_the_secret(self):
        # A provider that echoes what it was sent.
        self.answers = [http_error(400, b'{"message": "bad token sekrit-123456"}')]
        r = dp.check("digitalocean", {"DO_AUTH_TOKEN": "sekrit-123456"}, "example.com")
        self.assertNotIn("sekrit-123456", r["message"])
        self.assertIn("[hidden]", r["message"])


class RecordSetValueTests(unittest.TestCase):
    def test_txt_long_values_split_and_join(self):
        long = "p=" + "A" * 400
        v = dp.rr_value("TXT", long, None)
        self.assertEqual(v.count('"'), 4)
        self.assertEqual(dp.rr_data("TXT", v), long)
        self.assertEqual(dp.rr_data("TXT", dp.rr_value("TXT", 'say "hi"', None)), 'say "hi"')
        self.assertEqual(dp.rr_value("MX", "mx.example.net.", None), "10 mx.example.net.")


class ReplaceTableTests(unittest.TestCase):
    NEW = 'provider = "cloudflare"\n'

    def test_absent(self):
        text = '# My machine\ndomain = "example.com"\n\n[upgrade]\nauto = true  # nightly\n'
        out = cfg.replace_table(text, "dns", self.NEW)
        self.assertTrue(out.startswith(text))
        self.assertEqual(tomllib.loads(out)["dns"], {"provider": "cloudflare"})
        self.assertEqual(tomllib.loads(out)["upgrade"], {"auto": True})

    def test_present_in_the_middle(self):
        text = ('domain = "example.com"\n\n# Who serves DNS\n[dns]  # see README\n# the old one:\n'
                'provider = "digitalocean"\n\n# Upgrades\n[upgrade]\nchannel = "main"\n')
        out = cfg.replace_table(text, "dns", self.NEW)
        self.assertEqual(out, ('domain = "example.com"\n\n# Who serves DNS\n[dns]  # see README\n# the old one:\n'
                               'provider = "cloudflare"\n\n# Upgrades\n[upgrade]\nchannel = "main"\n'))

    def test_last_table_with_multiline_value(self):
        text = ('domain = "example.com"\n[[project]]\nname = "a"\nrepo = "o/a"\n[dns]\nprovider = "manual"\n'
                'caddy_module = "github.com/caddy-dns/desec@v1.1.0"\ncaddy_dns = """desec {\n[upgrade]\n'
                '  token {env.DESEC_TOKEN}\n}"""')
        out = cfg.replace_table(text, "dns", self.NEW)
        self.assertEqual(out, 'domain = "example.com"\n[[project]]\nname = "a"\nrepo = "o/a"\n[dns]\n' + self.NEW)
        self.assertEqual(tomllib.loads(out)["project"], [{"name": "a", "repo": "o/a"}])

    def test_no_keys_yet_and_arrays(self):
        text = 'domain = "x.org"\nlist = [\n  "[dns]",\n]\n[dns]\n# later\n[upgrade]\n'
        out = cfg.replace_table(text, "dns", self.NEW)
        self.assertEqual(out, 'domain = "x.org"\nlist = [\n  "[dns]",\n]\n[dns]\n' + self.NEW + '# later\n[upgrade]\n')

    def test_refused(self):
        for text in ('dns.provider = "gandi"\n', 'dns = { provider = "gandi" }\n', '[dns]\na = 1\n[dns]\nb = 2\n'):
            with self.subTest(text), self.assertRaises(cfg.ConfigError):
                cfg.replace_table(text, "dns", self.NEW)


class RenderProvidersTests(unittest.TestCase):
    def test_dns_providers(self):
        from tinyguy import render
        buf = io.StringIO()
        with mock.patch("sys.stdout", buf):
            self.assertEqual(render.main(["dns-providers"]), 0)
        rows = [line.split("\t") for line in buf.getvalue().splitlines()]
        self.assertEqual(rows[0], ["digitalocean", "DigitalOcean", "api"])
        self.assertIn(["route53", "Amazon Route 53", "manual"], rows)
        self.assertEqual({r[0] for r in rows}, set(dp.PROVIDERS))


ADMIN = {"actor": "alice@example.com", "role": "admin"}
CF_TOKEN = "cf-token-value-0123456789"


class DnsHelperTests(unittest.TestCase):
    """The root helper's dns_* operations, on temporary files."""

    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.addCleanup(self.d.cleanup)
        root = Path(self.d.name)
        self.conf = root / "config.toml"
        self.env = root / "dns.env"
        self.conf.write_text('# This machine\ndomain = "example.com"\n\n[dns]\nprovider = "digitalocean"\n\n'
                             '[upgrade]\nchannel = "release"\n')
        self.env.write_text("DO_AUTH_TOKEN=do-old-token-123\n")
        os.chmod(self.env, 0o600)
        files = {"config": self.conf, "env": self.env, "legacy": root / "do.env", "state": root / "dns-apply.json"}
        self.h = provision.Helper(load_config=lambda: cfg.load(self.conf), dry_run=True, dns_files=files)
        p = mock.patch.object(provision, "audit")
        self.audit = p.start()
        self.addCleanup(p.stop)

    def logged(self) -> str:
        return " ".join(" ".join(map(str, c.args)) for c in self.audit.call_args_list)

    def test_admins_only(self):
        for op in ("dns_get", "dns_check", "dns_set", "dns_apply", "dns_records"):
            with self.subTest(op), self.assertRaises(provision.Refused):
                self.h.handle({"op": op, "actor": "pat@example.com", "role": "member", "provider": "cloudflare",
                               "values": {"CF_API_TOKEN": CF_TOKEN}})
        self.assertEqual(self.env.read_text(), "DO_AUTH_TOKEN=do-old-token-123\n")

    def test_get_names_never_values(self):
        r = self.h.handle({"op": "dns_get", **ADMIN})
        self.assertEqual((r["provider"], r["label"], r["records"]), ("digitalocean", "DigitalOcean", "api"))
        self.assertEqual(r["variables"], [{"name": "DO_AUTH_TOKEN", "set": True}])
        self.assertNotIn("do-old-token-123", json.dumps(r))
        names = {p["name"]: p for p in r["providers"]}
        self.assertEqual(names["cloudflare"]["env"], ["CF_API_TOKEN"])
        self.assertEqual(names["namecheap"]["records"], "manual")

    def test_validation(self):
        bad = [{"provider": "bind9", "values": {}},
               {"provider": "manual", "values": {}},
               {"provider": "cloudflare", "values": "CF_API_TOKEN=x"},
               {"provider": "cloudflare", "values": {}},                                  # needed: not saved
               {"provider": "cloudflare", "values": {"CF_API_TOKEN": "a=b"}},
               {"provider": "cloudflare", "values": {"CF_API_TOKEN": "abc\nX=1"}},
               {"provider": "cloudflare", "values": {"CF_API_TOKEN": 'ab"c'}},
               {"provider": "cloudflare", "values": {"CF_API_TOKEN": "ab c"}},
               {"provider": "cloudflare", "values": {"CF_API_TOKEN": "ab$HOME"}},
               {"provider": "cloudflare", "values": {"CF_API_TOKEN": "x" * 513}},
               {"provider": "cloudflare", "values": {"CF_API_TOKEN": 12345}},
               {"provider": "cloudflare", "values": {"CF_API_TOKEN": "tok", "EXTRA": "1"}},
               {"provider": "porkbun", "values": {"PORKBUN_API_KEY": "k"}}]
        for req in bad:
            for op in ("dns_check", "dns_set"):
                with self.subTest(op=op, req=req), self.assertRaises(provision.Refused) as e:
                    self.h.handle({"op": op, **ADMIN, **req})
                self.assertNotIn("a=b", str(e.exception))
        self.assertIn('provider = "digitalocean"', self.conf.read_text())

    def test_set_writes_config_and_env(self):
        before = self.conf.read_text()
        r = self.h.handle({"op": "dns_set", **ADMIN, "provider": "cloudflare", "values": {"CF_API_TOKEN": CF_TOKEN}})
        self.assertEqual(r, {"ok": True, "provider": "cloudflare", "label": "Cloudflare", "changed": True})
        self.assertEqual(self.conf.read_text(), before.replace('provider = "digitalocean"', 'provider = "cloudflare"'))
        self.assertEqual(cfg.load(self.conf).dns.provider, "cloudflare")
        self.assertEqual(self.env.read_text(), f"CF_API_TOKEN={CF_TOKEN}\n")
        self.assertEqual(stat.S_IMODE(self.env.stat().st_mode), 0o600)
        bak_env, bak_conf = self.env.with_name("dns.env.bak"), self.conf.with_name("config.toml.bak")
        self.assertEqual(bak_env.read_text(), "DO_AUTH_TOKEN=do-old-token-123\n")
        self.assertEqual(bak_conf.read_text(), before)
        self.assertEqual(stat.S_IMODE(bak_env.stat().st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(bak_conf.stat().st_mode), 0o600)
        self.assertNotIn(CF_TOKEN, json.dumps(r))
        self.assertNotIn(CF_TOKEN, self.logged())
        self.assertIn("set provider=cloudflare", self.logged())

    def test_empty_keeps_the_saved_value(self):
        self.env.write_text("AWS_ACCESS_KEY_ID=AKIA1234\nAWS_SECRET_ACCESS_KEY=old-secret\nAWS_REGION=eu-west-1\n")
        self.conf.write_text(self.conf.read_text().replace("digitalocean", "route53"))
        self.h.handle({"op": "dns_set", **ADMIN, "provider": "route53",
                       "values": {"AWS_ACCESS_KEY_ID": "", "AWS_SECRET_ACCESS_KEY": "new-secret"}})
        self.assertEqual(self.env.read_text(),
                         "AWS_ACCESS_KEY_ID=AKIA1234\nAWS_SECRET_ACCESS_KEY=new-secret\nAWS_REGION=eu-west-1\n")
        # Another provider: nothing is kept, so every value is needed.
        with self.assertRaises(provision.Refused):
            self.h.handle({"op": "dns_set", **ADMIN, "provider": "cloudflare", "values": {"CF_API_TOKEN": ""}})

    def test_set_without_dns_table(self):
        self.conf.write_text('domain = "example.com"\n')
        self.h.handle({"op": "dns_set", **ADMIN, "provider": "gandi", "values": {"GANDI_BEARER_TOKEN": "pat_abc"}})
        self.assertEqual(self.conf.read_text(), 'domain = "example.com"\n\n[dns]\nprovider = "gandi"\n')

    def test_set_refused_while_applying(self):
        dnsjob.write_state({"running": True}, self.h.dns_state)
        with self.assertRaises(provision.Refused):
            self.h.handle({"op": "dns_set", **ADMIN, "provider": "cloudflare", "values": {"CF_API_TOKEN": CF_TOKEN}})
        self.assertEqual(stat.S_IMODE(self.h.dns_state.stat().st_mode), 0o644)

    def test_check_saves_nothing(self):
        with mock.patch.object(provision.dnsprovider, "check",
                               return_value={"ok": True, "message": "Token works; zone example.com found"}) as chk:
            r = self.h.handle({"op": "dns_check", **ADMIN, "provider": "cloudflare",
                               "values": {"CF_API_TOKEN": CF_TOKEN}})
        self.assertEqual(r, {"ok": True, "result": True, "message": "Token works; zone example.com found"})
        self.assertEqual(chk.call_args.args, ("cloudflare", {"CF_API_TOKEN": CF_TOKEN}, "example.com"))
        self.assertEqual(self.env.read_text(), "DO_AUTH_TOKEN=do-old-token-123\n")
        self.assertNotIn(CF_TOKEN, self.logged())
        # The saved value stands in for an empty one (same provider).
        with mock.patch.object(provision.dnsprovider, "check", return_value={"ok": True, "message": "x"}) as chk:
            self.h.handle({"op": "dns_check", **ADMIN, "provider": "digitalocean", "values": {}})
        self.assertEqual(chk.call_args.args[1], {"DO_AUTH_TOKEN": "do-old-token-123"})

    def test_apply_and_records_dry_run(self):
        self.assertEqual(self.h.handle({"op": "dns_apply", **ADMIN}), {"ok": True})
        self.assertEqual(self.h.handle({"op": "dns_records", **ADMIN})["records"], "api")

    def test_default_dry_run_writes_nothing(self):
        h = provision.Helper(load_config=lambda: cfg.load(self.conf), dry_run=True)
        self.assertFalse(h.dns_writes)


class DnsRouteTests(unittest.TestCase):
    def test_posts_map_to_helper_ops(self):
        sys.path.insert(0, str(ROOT / "dashboard"))
        import server
        fake = type("H", (), {"_actor": lambda self: dict(ADMIN), "_login": lambda self: ADMIN["actor"]})()
        body = {"provider": "cloudflare", "values": {"CF_API_TOKEN": CF_TOKEN}, "role": "admin"}
        for path, op in (("/api/admin/dns/check", "dns_check"), ("/api/admin/dns/set", "dns_set"),
                         ("/api/admin/dns/apply", "dns_apply"), ("/api/admin/dns/records", "dns_records")):
            got = server.Handler.POSTS[path](fake, body)
            self.assertEqual((got["op"], got["actor"], got["role"]), (op, ADMIN["actor"], "admin"))
        # The role comes from the request's headers (set by Caddy), never from the body.
        member = type("H", (), {"_actor": lambda self: {"actor": "pat@example.com", "role": "member"}})()
        self.assertEqual(server.Handler.POSTS["/api/admin/dns/set"](member, body)["role"], "member")


class DnsJobTests(unittest.TestCase):
    def test_output_scrubbed_and_state(self):
        with tempfile.TemporaryDirectory() as d:
            state = Path(d) / "dns-apply.json"
            st = dnsjob.run(state, ["sh", "-c", "echo building; echo 'token tok-abcdef123 rejected'; exit 0"],
                            ["tok-abcdef123"])
            self.assertEqual((st["running"], st["error"]), (False, ""))
            self.assertIn("token [hidden] rejected", st["output"])
            saved = dnsjob.read_state(state)
            self.assertNotIn("tok-abcdef123", json.dumps(saved))
            self.assertEqual(stat.S_IMODE(state.stat().st_mode), 0o644)
            st = dnsjob.run(state, ["sh", "-c", "echo NOT OK; exit 1"], [])
            self.assertIn("exit 1", st["error"])
            self.assertFalse(dnsjob.running(state, active=lambda: True))

    def test_secrets_from_file(self):
        with tempfile.TemporaryDirectory() as d:
            f = Path(d) / "dns.env"
            f.write_text("A=short\nB=longer-value\nC=x\n")
            self.assertEqual(dnsjob.secrets(f), ["longer-value", "short"])


if __name__ == "__main__":
    unittest.main()

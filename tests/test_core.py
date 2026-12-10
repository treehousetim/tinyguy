"""Unit tests: config validation, rendering, and the dashboard's access check.

Run: python3 -m unittest discover -s tests   (or: make test)
"""

import copy
import hashlib
import http.client
import json
import os
import re
import shutil
import sys
import tempfile
import threading
import subprocess
import tomllib
import unittest
from http.server import ThreadingHTTPServer
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "lib"))
sys.path.insert(0, str(ROOT / "dashboard"))
sys.path.insert(0, str(ROOT / "tests"))
import hermetic  # noqa: E402,F401  (every TINYGUY_* path: the template, or a temporary folder)

from tinyguy import config as cfg  # noqa: E402
from tinyguy import lists  # noqa: E402
from tinyguy import render  # noqa: E402
from tinyguy import users as usr  # noqa: E402
import server  # noqa: E402

BASE = {
    "domain": "example.com",
    "project": [{
        "name": "app.example",
        "repo": "owner/app.example",
        "label": "App",
    }, {
        "name": "static-site",
        "repo": "owner/static-site",
    }],
}


def inline_run_as(unix, fn, *args, timeout=120):
    """provision.run_as in this process (tests run as one account): the arguments and
    the result go through JSON, as they do between the helper and its child."""
    from tinyguy import provision
    inline_run_as.calls.append((unix, fn.__name__))
    provision._fn_ref(fn)                       # a module-level function, as run_as requires
    return json.loads(json.dumps(fn(*json.loads(json.dumps(list(args))))))


inline_run_as.calls = []


def plist(unix: str, raw: dict, lists_dir: Path | None = None) -> "lists.PersonalList":
    """<unix>'s list holding <raw>'s [[project]] / [[workspace]] (the shape the tests' configs
    are written in), saved to <lists_dir> (default: the tests' lists folder)."""
    ps = cfg._parse_projects(raw.get("project", []))
    lst = lists.PersonalList(unix, tuple(ps), tuple(cfg._parse_workspaces(raw.get("workspace", []), ps)))
    lists.save(lst, lists_dir)
    return lst


def bad(mutate):
    raw = copy.deepcopy(BASE)
    mutate(raw)
    return raw


class ConfigTests(unittest.TestCase):
    def test_template_config_loads(self):
        c = cfg.load(cfg.TEMPLATE_CONFIG)
        self.assertEqual(c.catalog, (), "repositories are added in Settings → Catalog")
        self.assertEqual(c.admin_account, "tinyguy")
        self.assertEqual(c.dashboard_fqdn, "tinyguy.example.com")
        self.assertNotIn("[[project]]", re.sub(r"(?m)^#.*$", "", cfg.TEMPLATE_CONFIG.read_text()))

    def test_dashboard_host(self):
        c = cfg.parse(BASE)
        self.assertEqual(c.dashboard_fqdn, "tinyguy.example.com")
        self.assertTrue(c.dashboard_in_wildcard)
        c = cfg.parse({"domain": "tinyguy.example.com", "dashboard_host": "tinyguy.example.com"})
        self.assertEqual(c.dashboard_fqdn, "tinyguy.example.com")
        self.assertFalse(c.dashboard_in_wildcard)
        self.assertFalse(cfg.parse({"domain": "a.com", "dashboard_host": "x.y.a.com"}).dashboard_in_wildcard)
        with self.assertRaises(cfg.ConfigError):
            cfg.parse({"domain": "a.com", "dashboard_host": "Bad Name"})

    def test_config_path_selection(self):
        import os
        with tempfile.TemporaryDirectory() as d:
            mf = Path(d) / "machine"
            mc = Path(d) / "config.toml"
            cdir = Path(d) / "config"
            cdir.mkdir()
            old = os.environ.pop("TINYGUY_CONFIG", None)
            old_mc, old_dir, old_default = cfg.MACHINE_CONFIG, cfg.CONFIG_DIR, cfg.DEFAULT_CONFIG
            cfg.MACHINE_CONFIG, cfg.CONFIG_DIR, cfg.DEFAULT_CONFIG = mc, cdir, cdir / "projects.toml"
            try:
                with self.assertRaisesRegex(cfg.ConfigError, "TEMPLATE.toml.example"):
                    cfg.config_path(mf)                                     # no config at all
                cfg.DEFAULT_CONFIG.write_text('domain = "example.com"\n')
                self.assertEqual(cfg.config_path(mf), cfg.DEFAULT_CONFIG)   # no machine file: the default
                mc.write_text('domain = "example.com"\n')
                self.assertEqual(cfg.config_path(mf), mc)                   # /etc/tinyguy/config.toml first
                mc.unlink()
                (cdir / "office.toml").write_text('domain = "example.com"\n')
                mf.write_text("office\n")
                self.assertEqual(cfg.config_path(mf), cdir / "office.toml")
                for wrong in ("../etc/passwd\n", "nosuchmachine\n"):
                    mf.write_text(wrong)
                    with self.assertRaises(cfg.ConfigError):
                        cfg.config_path(mf)
                os.environ["TINYGUY_CONFIG"] = "/x/y.toml"
                self.assertEqual(cfg.config_path(mf), Path("/x/y.toml"))   # env wins
            finally:
                cfg.MACHINE_CONFIG, cfg.CONFIG_DIR, cfg.DEFAULT_CONFIG = old_mc, old_dir, old_default
                os.environ.pop("TINYGUY_CONFIG", None)
                if old is not None:
                    os.environ["TINYGUY_CONFIG"] = old

    def test_parse_ok(self):
        # [[project]] in the config: catalog entries (read-only) until install.sh removes them
        c = cfg.parse(BASE)
        self.assertEqual([e.repo for e in c.catalog], ["owner/app.example", "owner/static-site"])
        e = c.catalog_entry("OWNER/app.example")
        self.assertEqual((e.label, e.branch, e.read_only, e.removed), ("App", "", True, False))
        self.assertEqual(c.catalog_entry("owner/static-site").label, "static-site")
        p = cfg._parse_projects(BASE["project"])[0]
        self.assertEqual(p.tmux_session, "claude-app_example")
        self.assertEqual(p.github, "https://github.com/owner/app.example")
        self.assertEqual(p.path.name, "app.example")

    def test_rejections(self):
        app = lambda r: r["project"][0]  # noqa: E731
        cases = {
            "path in name": lambda r: app(r).update(name="../etc"),
            "space in name": lambda r: app(r).update(name="a b"),
            "duplicate name": lambda r: r["project"][1].update(name="app.example"),
            "bad repo": lambda r: app(r).update(repo="nope"),
            "bad branch": lambda r: app(r).update(branch="a..b"),
            "bad domain": lambda r: r.update(domain="not a domain"),
        }
        for label, mutate in cases.items():
            with self.subTest(label), self.assertRaises(cfg.ConfigError):
                cfg.parse(bad(mutate))

    def test_old_machine_site_keys_are_ignored(self):
        # Older config files and projects.d entries still have a machine site's settings
        # (and `users = true`): they load, and nothing comes of them.
        raw = bad(lambda r: r.update(users=True) or r["project"][0].update(
            host="App Bad", upstream="0.0.0.0:80", static="../x", env={"RC_DIR": "/"}, build="a\nb",
            built="/etc", run="x", proxy_host="yes"))
        cfg.parse(raw)
        p = cfg._parse_projects(raw["project"])[0]
        self.assertEqual((p.name, p.repo, p.label), ("app.example", "owner/app.example", "App"))
        for gone in ("host", "upstream", "static", "env", "run", "url", "has_site"):
            self.assertFalse(hasattr(p, gone), gone)


class RenderTests(unittest.TestCase):
    def setUp(self):
        self.c = cfg.parse(BASE)

    def test_sync_writes_the_dashboard_file_once(self):
        with tempfile.TemporaryDirectory() as d:
            f = Path(d) / "state" / "dashboard.caddy"
            t = f.parent / "tls-dns.caddy"
            self.assertEqual(render.sync(self.c, f), [f"wrote {t}", f"wrote {f}"])
            self.assertEqual(f.read_text(), render.dashboard_caddy(self.c))
            self.assertEqual(t.read_text(), render.tls_dns_caddy(self.c))
            self.assertEqual(render.sync(self.c, f), [])
            self.assertEqual(sorted(p.name for p in Path(d).rglob("*")), ["dashboard.caddy", "state", "tls-dns.caddy"])

    def test_dashboard_caddy(self):
        # Inside the wildcard (tinyguy): only comments, no site block.
        text = render.dashboard_caddy(self.c)
        self.assertNotIn("{\n", text)
        self.assertTrue(all(line.startswith("#") for line in text.splitlines() if line.strip()))
        # Outside it (dev sites one level down): its own site, tailnet-only, behind the identity check.
        own = render.dashboard_caddy(cfg.parse({"domain": "tinyguy.example.com", "dashboard_host": "tinyguy.example.com"}))
        self.assertIn("\ntinyguy.example.com {\n", own)
        for needed in ("import tailnet_only", "import /etc/edge-gen/tls-dns.caddy", "import dashboard_routes"):
            self.assertIn(needed, own)


WS = copy.deepcopy(BASE)
WS["project"].append({"name": "solo", "repo": "owner/solo"})
WS["workspace"] = [{"name": "both", "label": "Both", "projects": ["app.example", "static-site"]}]


class WorkspaceTests(unittest.TestCase):
    def test_sessions(self):
        lst = plist("alice", WS)
        self.assertEqual([s.name for s in lst.sessions], ["both", "solo"])
        w = lst.session("both")
        self.assertIs(lst.session("static-site"), w, "a member's name gives its group")
        self.assertEqual(lst.session("solo").name, "solo")
        self.assertEqual(w.tmux_session, "claude-both")
        with self.assertRaises(KeyError):
            lst.session("nope")
        # the config's [[workspace]]: a catalog group of its members' repositories
        self.assertEqual(cfg.parse(WS).catalog_group("both").repos, ("owner/app.example", "owner/static-site"))

    def test_rejections(self):
        ws = lambda r: r["workspace"][0]  # noqa: E731
        cases = {
            "name of a project": lambda r: ws(r).update(name="solo"),
            "bad name": lambda r: ws(r).update(name="../x"),
            "unknown member": lambda r: ws(r).update(projects=["app.example", "nope"]),
            "one member": lambda r: ws(r).update(projects=["app.example"]),
            "member twice": lambda r: r["workspace"].append({"name": "w2", "projects": ["static-site", "solo"]}),
        }
        for label, mutate in cases.items():
            with self.subTest(label), self.assertRaises(cfg.ConfigError):
                raw = copy.deepcopy(WS)
                mutate(raw)
                ps = cfg._parse_projects(raw["project"])
                cfg._parse_workspaces(raw["workspace"], ps)             # earlier releases' rules (load_legacy)
        # In the config itself a member may have been in projects.d: it is left out of the group.
        raw = copy.deepcopy(WS)
        raw["workspace"][0]["projects"] = ["app.example", "in-projects-d"]
        self.assertEqual(cfg.parse(raw).catalog_group("both").repos, ("owner/app.example",))

    def test_sync_workspace(self):
        w = plist("alice", WS).session("both")
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            old = cfg.PROJECTS_DIR
            cfg.PROJECTS_DIR = d / "projects"
            try:
                src = d / "sources" / "both"
                src.mkdir(parents=True)
                (src / "CLAUDE.md").write_text("# both\n")
                render.sync_workspace(w, d / "sources")
                folder = d / "projects" / "both"
                self.assertTrue((folder / "CLAUDE.md").is_symlink())
                settings = json.loads((folder / ".claude" / "settings.json").read_text())
                self.assertEqual(settings["permissions"]["additionalDirectories"],
                                 [str(d / "projects" / "app.example"), str(d / "projects" / "static-site")])
                # Other settings in the file are kept; a second sync changes nothing.
                settings["model"] = "x"
                (folder / ".claude" / "settings.json").write_text(json.dumps(settings))
                render.sync_workspace(w, d / "sources")
                self.assertEqual(json.loads((folder / ".claude" / "settings.json").read_text())["model"], "x")
                self.assertEqual(render.sync_workspace(w, d / "sources"), [])
            finally:
                cfg.PROJECTS_DIR = old

    def test_dashboard_state(self):
        c = cfg.parse(WS)
        st = server.build_state(c, plist("alice", WS))
        cards = {x["name"]: x for x in st["sessions"]}
        self.assertEqual(list(cards), ["both", "solo"])
        self.assertTrue(cards["both"]["workspace"])
        self.assertFalse(cards["solo"]["workspace"])
        self.assertEqual([m["name"] for m in cards["both"]["members"]], ["app.example", "static-site"])
        self.assertEqual({p["name"]: p["session"] for p in st["projects"]}["static-site"], "both")
        self.assertEqual(st["projects"][0]["github"], "https://github.com/owner/app.example")


class FakeIdentity(server.Identity):
    def __init__(self, table, owner="owner@example.com", own=()):
        super().__init__(whois=lambda ip: table.get(ip), owner=lambda: owner)
        self._own_set = set(own)

    def own_addresses(self):
        return self._own_set


class IdentityTests(unittest.TestCase):
    table = {
        "100.64.0.1": {"login": "owner@example.com", "device": "mac"},
        "100.64.0.2": {"login": "guest@example.com", "device": "phone"},
        "fd7a:115c:a1e0::1": {"login": "Owner@Example.com", "device": "v6"},
    }

    def test_any_tailnet_login_is_named(self):
        # Whether a login may come in is the user list's to say (Access), not this check.
        ident = FakeIdentity(self.table)
        self.assertEqual(ident.check("100.64.0.2")[1]["login"], "guest@example.com")
        self.assertTrue(ident.check("fd7a:115c:a1e0::1")[0])

    def test_non_tailnet_and_unknown(self):
        ident = FakeIdentity(self.table)
        for ip in ("192.0.2.30", "127.0.0.1", "8.8.8.8", "garbage", "", "100.64.0.9"):
            with self.subTest(ip):
                self.assertFalse(ident.check(ip)[0])

    def test_same_origin(self):
        self.assertTrue(server.same_origin(None, "tinyguy:8800"))
        self.assertTrue(server.same_origin("http://tinyguy:8800", "tinyguy:8800"))
        self.assertTrue(server.same_origin("http://TinyGuy:8800", "tinyguy:8800"))
        self.assertFalse(server.same_origin("https://evil.example", "tinyguy:8800"))
        self.assertFalse(server.same_origin("http://tinyguy:8801", "tinyguy:8800"))
        self.assertFalse(server.same_origin("http://tinyguy:8800", None))


class HttpTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        handler = type("H", (server.Handler,), {})
        # No user list yet: only the machine's owner gets in, as admin (bootstrap).
        handler.identity = FakeIdentity(IdentityTests.table)
        handler.access = server.Access(handler.identity, load_config=lambda: cfg.parse(BASE),
                                       load_registry=lambda: usr.Registry([]), current_user="tg")
        handler.state = type("S", (), {"get": staticmethod(lambda *a: {"projects": [], "host": None, "generated": 0})})()
        cls.srv = ThreadingHTTPServer(("127.0.0.1", 0), handler)
        threading.Thread(target=cls.srv.serve_forever, daemon=True).start()
        cls.port = cls.srv.server_address[1]

    @classmethod
    def tearDownClass(cls):
        cls.srv.shutdown()

    def get(self, path, headers=None):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=5)
        conn.request("GET", path, headers=headers or {})
        r = conn.getresponse()
        body = r.read()
        conn.close()
        return r, body

    def test_auth_allows_owner(self):
        r, _ = self.get("/auth?route=dashboard", {"X-Forwarded-For": "100.64.0.1", "X-Forwarded-Host": "tinyguy:8800"})
        self.assertEqual(r.status, 204)
        self.assertEqual(r.getheader("X-Tailnet-User"), "owner@example.com")
        self.assertEqual((r.getheader("X-Tinyguy-User"), r.getheader("X-Tinyguy-Role")), ("tinyguy", "admin"))

    def test_upgrade_names_agent_updates_for_admins(self):
        from unittest import mock
        from tinyguy import agents as ag
        st = {"agents": {"agy": {"update": True}, "codex": {"update": False}, "grok": {"update": True},
                         "claude": {"update": True}}}
        with tempfile.TemporaryDirectory() as d, mock.patch.object(ag, "VERSIONS", Path(d) / "v.json"):
            ag.write_versions(st)
            r, body = self.get("/api/upgrade", {"X-Tinyguy-Role": "admin"})
            self.assertEqual(json.loads(body)["agent_updates"], ["Grok Build", "agy"])
            r, body = self.get("/api/upgrade", {"X-Tinyguy-Role": "member"})
            self.assertNotIn("agent_updates", json.loads(body))

    def test_release_notes_are_read_when_opened(self):
        from unittest import mock
        from tinyguy import upgrade as up
        avail = [{"tag": f"v1.0.{i}", "name": f"v1.0.{i}", "url": "", "date": "", "notes": f"notes {i}"} for i in range(7, 0, -1)]
        with mock.patch.object(up, "read_state", return_value={"available": avail}):
            r, body = self.get("/api/upgrade", {"X-Tinyguy-Role": "admin"})
            got = json.loads(body)["available"]
            self.assertEqual([a["tag"] for a in got], [a["tag"] for a in avail])
            self.assertFalse(any("notes" in a for a in got))
            r, body = self.get("/api/upgrade/notes?start=5&count=5", {"X-Tinyguy-Role": "admin"})
            self.assertEqual(json.loads(body), {"ok": True, "total": 7, "releases": [
                {"tag": "v1.0.2", "notes": "notes 2"}, {"tag": "v1.0.1", "notes": "notes 1"}]})
            r, body = self.get("/api/upgrade/notes", {"X-Tinyguy-Role": "member"})
            self.assertEqual(json.loads(body)["releases"], [])

    def test_auth_refuses_others(self):
        for ip in ("100.64.0.2", "192.0.2.30"):
            with self.subTest(ip):
                r, _ = self.get("/auth?route=dashboard", {"X-Forwarded-For": ip})
                self.assertEqual(r.status, 403)

    def test_refusal_is_a_small_page_for_a_browser(self):
        # Caddy hands /auth's 403 to the browser: a page for a browser (readable on a phone),
        # the plain text for anything else.
        r, body = self.get("/auth?route=dashboard", {"X-Forwarded-For": "100.64.0.2", "Accept": "text/html,*/*"})
        self.assertEqual((r.status, r.getheader("Content-Type")), (403, "text/html; charset=utf-8"))
        self.assertIn(b"<meta name=viewport content='width=device-width,initial-scale=1'>", body)
        self.assertIn(b"<p>Not allowed: ", body)
        self.assertNotIn(b"<script", body)
        r, body = self.get("/auth?route=dashboard", {"X-Forwarded-For": "100.64.0.2"})
        self.assertEqual((r.status, r.getheader("Content-Type")), (403, "text/plain; charset=utf-8"))
        self.assertTrue(body.startswith(b"Not allowed: "), body)

    def test_auth_refuses_cross_origin(self):
        r, _ = self.get("/auth?route=dashboard", {"X-Forwarded-For": "100.64.0.1", "X-Forwarded-Host": "tinyguy:8800",
                                  "Origin": "https://evil.example"})
        self.assertEqual(r.status, 403)

    def test_state_and_static(self):
        r, body = self.get("/api/state")
        self.assertEqual(r.status, 200)
        self.assertEqual(json.loads(body)["projects"], [])
        r, body = self.get("/")
        self.assertEqual(r.status, 200)
        self.assertIn(b"<title>tinyguy</title>", body)
        self.assertIn("script-src 'self'", r.getheader("Content-Security-Policy"))

    def test_admin_pages(self):
        admin = {"X-Tinyguy-Role": "admin"}
        for path, title in (("/admin", b"<title>Users"), ("/admin/users", b"<title>Users"),
                            ("/settings", b"<title>Settings"), ("/settings/", b"<title>Settings"),
                            ("/printers", b"<title>Printers"), ("/printers/", b"<title>Printers")):
            with self.subTest(path):
                r, body = self.get(path, admin)
                self.assertEqual(r.status, 200)
                self.assertIn(title, body)
                # Scripts and styles by absolute path: /settings/'s relative "x.js" would be /settings/x.js.
                for ref in re.findall(rb'(?:src|href)="([^"]+\.(?:js|css|svg))"', body):
                    self.assertTrue(ref.startswith(b"/"), ref)
                    self.assertEqual(self.get(ref.decode())[0].status, 200, ref)

    def test_system_page_redirects_to_settings(self):
        # The browser keeps the address's #tab across the redirect; ?tab= is Machine, for an address without one.
        for path in ("/admin/system", "/admin/system/"):
            with self.subTest(path):
                r, body = self.get(path, {"X-Tinyguy-Role": "admin"})
                self.assertEqual((r.status, r.getheader("Location"), body), (302, "/settings?tab=machine", b""))
        self.assertFalse(server.path_allowed("member", "/admin/system"), "a member's old link: refused, as before")

    def test_settings_for_an_admin_and_for_a_member(self):
        tabs = re.compile(rb'role="tab"[^>]*data-hash="([a-z]+)">([^<]+)<')
        r, body = self.get("/settings", {"X-Tinyguy-Role": "admin"})
        self.assertEqual(r.status, 200)
        self.assertIn(b"<h1>Settings</h1>", body)
        self.assertEqual([(h.decode(), t.decode()) for h, t in tabs.findall(body)],
                         [("personal", "Personal"), ("catalog", "Catalog"), ("machine", "Machine"), ("dns", "DNS and certificates"),
                          ("upgrades", "Upgrades"), ("mail", "Email"), ("agents", "Agents"), ("plugins", "Plugins")])
        for part in (b'id="personal-card"', b'id="github"', b'id="doppler"', b'id="secrets"', b'id="git"', b'id="claude"',
                     b'id="machine-card"', b'id="plugins-card"', b"/system.js", b"/admin-plugins.js", b"/personal.js",
                     b'id="catalog-card"', b"/catalog.js"):
            self.assertIn(part, body)
        # A member (and anyone the role header doesn't name an admin): the Personal sections alone,
        # without the tabs, the System sections or their scripts, whatever the address.
        for path, role in (("/settings", "member"), ("/settings", ""), ("/settings.html", "member"), ("/SETTINGS.html", "member")):
            with self.subTest(path=path, role=role):
                r, body = self.get(path, {"X-Tinyguy-Role": role} if role else {})
                if r.status == 404:            # /SETTINGS.html: only where the file system ignores case
                    continue
                self.assertEqual(r.status, 200)
                for part in (b'id="personal-card"', b'id="github"', b'id="doppler"', b'id="secrets"', b'id="git"', b'id="claude"',
                             b"/github.js", b"/doppler.js", b"/secrets.js", b"/personal.js", b"/accounts.js", b"/nav.js"):
                    self.assertIn(part, body)
                for part in (b"sys-tabs", b'role="tab"', b"machine-card", b"plugins-card", b"system.js", b"admin-",
                             b"catalog-card", b"catalog.js",
                             b"plugins.js", b"reboot.js", b"<!-- admin", b"<!-- /admin"):
                    self.assertNotIn(part, body)
                self.assertEqual(body.count(b"<main"), body.count(b"</main>"))

    def test_every_page_has_the_menu(self):
        for path in ("/", "/admin", "/settings", "/printers", "/welcome", "/docs", "/docs/users"):
            with self.subTest(path):
                r, body = self.get(path)
                self.assertEqual(r.status, 200)
                self.assertIn(b'id=nav-btn' if path.startswith("/docs") else b'id="nav-btn"', body)
                self.assertRegex(body, rb'<script src=["]?/?nav\.js')
        r, _ = self.get("/nav.js")
        self.assertEqual(r.status, 200)
        r, body = self.get("/")
        self.assertNotIn(b"printers-toggle", body)

    def test_static_traversal(self):
        for p in ("/../server.py", "/%2e%2e/server.py", "/../../lib/tinyguy/config.py"):
            with self.subTest(p):
                r, _ = self.get(p)
                self.assertEqual(r.status, 404)


@unittest.skipUnless(Path("/proc/stat").exists(), "Linux only: reads /proc (runs in CI and on the servers)")
class SysmonTests(unittest.TestCase):
    def test_readers(self):
        import sysmon
        cpu = sysmon.cpu_times()
        self.assertGreaterEqual(len(cpu), 2, "all-CPU line plus at least one core")
        self.assertTrue(all(total >= busy >= 0 for busy, total in cpu))
        self.assertGreater(sysmon.meminfo()["MemTotal"], 0)
        self.assertNotIn("lo", sysmon.net_bytes())
        self.assertEqual(len(sysmon.disk_bytes()), 2)

    def test_size_parsing(self):
        import sysmon
        self.assertEqual(sysmon._size("1.5GiB"), 1610612736)
        self.assertEqual(sysmon._size("26.3MiB"), int(26.3 * 1024**2))
        self.assertEqual(sysmon._size("512B"), 512)
        self.assertEqual(sysmon._size("junk"), 0)

    def test_kernel_version_order(self):
        import sysmon
        ks = ["6.12.99+deb13-amd64", "6.12.118+deb13-amd64", "6.12.117+deb13-amd64"]
        self.assertEqual(sorted(ks, key=sysmon._version_key)[-1], "6.12.118+deb13-amd64")
        h = sysmon.health_facts("6.12.117+deb13-amd64", sorted(ks, key=sysmon._version_key), True)
        self.assertEqual(h["newer_kernel"], "6.12.118+deb13-amd64")
        self.assertTrue(h["reboot_required"])

    def test_host_facts(self):
        import sysmon
        f = sysmon.host_facts()
        for key in ("os", "machine", "kernel", "cpu", "storage", "network", "software", "health"):
            self.assertIn(key, f)
        self.assertTrue(f["kernel"]["release"])
        self.assertTrue(all("[" not in m["source"] for m in f["storage"]["mounts"]))
        self.assertTrue(all(v["state"] in ("ok", "mitigated", "bad") for v in f["cpu"]["vulnerabilities"]))

    def test_snapshot_shape(self):
        import sysmon
        snap = sysmon.Sampler().snapshot()  # not started: empty history is fine
        for key in ("history", "mem", "disk", "load", "cpus", "temps", "procs", "containers"):
            self.assertIn(key, snap)
        self.assertEqual(set(snap["history"]), {"t", "cpu", "cores", "mem", "rx", "tx", "read", "write", "temp", "ssd", "load"})


class FormatTests(unittest.TestCase):
    def test_template_toml_is_valid(self):
        with open(ROOT / "config" / "TEMPLATE.toml.example", "rb") as fh:
            tomllib.load(fh)


if __name__ == "__main__":
    unittest.main()


class DnsTests(unittest.TestCase):
    def test_names_zone_relative(self):
        from tinyguy import dns
        own = cfg.parse({"domain": "tinyguy.example.org", "dashboard_host": "tinyguy.example.org"})
        self.assertEqual(dns.wanted_names(own), ["*.tinyguy.example.org", "tinyguy.example.org"])
        self.assertEqual(dns.wanted_names(cfg.parse(BASE)), ["*.example.com"])   # dashboard inside
        zones = ["example.org", "media.example.net"]
        self.assertEqual(dns.zone_for("*.tinyguy.example.org", zones), "example.org")
        self.assertIsNone(dns.zone_for("tinyguy.example.com", zones))
        self.assertEqual(dns.relative("tinyguy.example.org", "example.org"), "tinyguy")
        self.assertEqual(dns.relative("*.tinyguy.example.org", "example.org"), "*.tinyguy")
        self.assertEqual(dns.relative("example.org", "example.org"), "@")

    def test_plan(self):
        from tinyguy import dns
        existing = [
            {"id": 1, "type": "A", "name": "tinyguy", "data": "100.1.1.1"},
            {"id": 2, "type": "A", "name": "*.tinyguy", "data": "100.9.9.9"},
            {"id": 3, "type": "A", "name": "dup", "data": "1"}, {"id": 4, "type": "A", "name": "dup", "data": "2"},
            {"id": 5, "type": "A", "name": "www", "data": "165.1.1.1"},   # someone else's: untouched
        ]
        wanted = {("A", "tinyguy"): "100.1.1.1", ("A", "*.tinyguy"): "100.1.1.1",
                  ("AAAA", "tinyguy"): "fd7a::1", ("A", "dup"): "1"}
        got = {(t, n): (act, rid) for act, t, n, _, rid in dns.plan(wanted, existing)}
        self.assertEqual(got[("A", "tinyguy")], ("ok", 1))
        self.assertEqual(got[("A", "*.tinyguy")], ("update", 2))
        self.assertEqual(got[("AAAA", "tinyguy")], ("create", None))
        self.assertEqual(got[("A", "dup")], ("conflict", None))
        self.assertNotIn(("A", "www"), got)


MULTI = {"domain": "tinyguy.example.com", "dashboard_host": "tinyguy.example.com", "users": True, "admin_account": "tinyguy"}


class DnsProviderTests(unittest.TestCase):
    def dns(self, table):
        return cfg.parse({**BASE, "dns": table}).dns

    def test_default_is_digitalocean(self):
        from tinyguy import dnsprovider as dp
        d = cfg.parse(BASE).dns
        self.assertEqual((d.provider, d.caddy_module, d.caddy_dns), ("digitalocean", "", ""))
        self.assertTrue(dp.module(d).startswith("github.com/caddy-dns/digitalocean@v"))
        self.assertEqual(dp.caddy_dns(d), "digitalocean {env.DO_AUTH_TOKEN}")
        self.assertEqual(dp.env_vars(d), ("DO_AUTH_TOKEN",))
        self.assertEqual(self.dns({}).provider, "digitalocean")

    def test_builtin_and_custom(self):
        from tinyguy import dnsprovider as dp
        d = self.dns({"provider": "cloudflare"})
        self.assertTrue(dp.module(d).startswith("github.com/caddy-dns/cloudflare@v"))
        self.assertEqual(dp.env_vars(d), ("CF_API_TOKEN",))
        d = self.dns({"caddy_module": "github.com/caddy-dns/porkbun@v0.3.1",
                      "caddy_dns": "porkbun {\n api_key {env.PORKBUN_API_KEY}\n api_secret_key {$PORKBUN_API_SECRET_KEY}\n}"})
        self.assertEqual(d.provider, "manual")
        self.assertEqual(dp.module(d), "github.com/caddy-dns/porkbun@v0.3.1")
        self.assertEqual(dp.env_vars(d), ("PORKBUN_API_KEY", "PORKBUN_API_SECRET_KEY"))
        self.assertIsNone(dp.records_client(d))
        self.assertEqual(self.dns({"provider": "manual", "caddy_module": "example.com/dns/x",
                                   "caddy_dns": "x"}).provider, "manual")

    def test_errors(self):
        for table in ("cloudflare", {"provider": "bind9"}, {"provider": "digitalocean", "token": "x"},
                      {"provider": "manual"}, {"caddy_module": "github.com/caddy-dns/porkbun"},
                      {"caddy_dns": "porkbun {env.X}"},
                      {"provider": "cloudflare", "caddy_module": "github.com/caddy-dns/x", "caddy_dns": "x"},
                      {"caddy_module": "github.com/caddy-dns/x; rm -rf /", "caddy_dns": "x"},
                      {"caddy_module": "github.com/caddy-dns/x", "caddy_dns": "x {env.A"},
                      {"caddy_module": "github.com/caddy-dns/x", "caddy_dns": "x }\n}"},
                      {"caddy_module": "github.com/caddy-dns/x", "caddy_dns": "{env.A}"}):
            with self.subTest(table=table), self.assertRaises(cfg.ConfigError):
                self.dns(table)

    def test_registry(self):
        from tinyguy import dnsprovider as dp
        self.assertGreaterEqual(len(dp.PROVIDERS), 6)
        for p in dp.PROVIDERS.values():
            with self.subTest(p.name):
                self.assertRegex(p.module, dp.MODULE_RE)
                self.assertIsNone(dp.check_caddy_dns(p.caddy_dns))
                self.assertTrue(p.caddy_dns.startswith(p.name))
                self.assertTrue(p.env and p.label and p.credentials)
                # Every variable the dns line names is one the credentials file must set.
                self.assertLessEqual(set(dp.PLACEHOLDER_RE.findall(p.caddy_dns)), set(p.env))
        self.assertEqual([n for n, p in dp.PROVIDERS.items() if p.records],
                         ["digitalocean", "cloudflare", "hetzner", "porkbun", "gandi"])

    def test_tls_snippet(self):
        text = render.tls_dns_caddy(cfg.parse(BASE))
        self.assertEqual([l for l in text.splitlines() if not l.startswith("#")], ["dns digitalocean {env.DO_AUTH_TOKEN}"])
        text = render.tls_dns_caddy(cfg.parse({**BASE, "dns": {"provider": "porkbun"}}))
        self.assertIn("dns porkbun {\n\tapi_key {env.PORKBUN_API_KEY}\n", text)
        self.assertEqual(text.count("{"), text.count("}"))
        caddyfile = (ROOT / "edge" / "Caddyfile").read_text()
        self.assertNotIn("dns digitalocean", caddyfile)
        self.assertIn("\t\timport /etc/edge-gen/tls-dns.caddy\n", caddyfile)

    def test_env_file(self):
        from tinyguy import dnsprovider as dp
        with tempfile.TemporaryDirectory() as d:
            new, old = Path(d) / "dns.env", Path(d) / "do.env"
            do, cf = cfg.parse(BASE).dns, self.dns({"provider": "cloudflare"})
            self.assertEqual(dp.env_file(do, new, old), new)          # neither: the file to create
            old.write_text("DO_AUTH_TOKEN=x\n")
            self.assertEqual(dp.env_file(do, new, old), old)          # a DigitalOcean machine's do.env
            self.assertEqual(dp.env_file(cf, new, old), new)
            new.write_text("DO_AUTH_TOKEN=y\n")
            self.assertEqual(dp.env_file(do, new, old), new)
            client = dp.records_client(do, new)
            self.assertEqual((type(client).__name__, client.token), ("DigitalOcean", "y"))
            with self.assertRaises(SystemExit):
                dp.records_client(cf, new)                            # no CF_API_TOKEN in it

    def test_manual_lines(self):
        from tinyguy import dnsprovider as dp
        self.assertEqual(dp.manual_lines([("*.example.com", "A", "100.64.0.1", 300, None),
                                          ("example.com", "MX", "mx.example.net", 300, 10)]),
                         ["  *.example.com  A  100.64.0.1  TTL 300", "  example.com  MX  mx.example.net  TTL 300  priority 10"])


class FakeResponse:
    def __init__(self, body):
        self.body = json.dumps(body).encode()

    def read(self):
        return self.body

    def __enter__(self):
        return self

    def __exit__(self, *a):
        return False


class CloudflareTests(unittest.TestCase):
    def setUp(self):
        from unittest import mock
        from tinyguy import dnsprovider as dp
        self.sent, self.answers = [], []

        def urlopen(req, timeout=None):
            self.sent.append((req.get_method(), req.full_url, json.loads(req.data) if req.data else None,
                              req.get_header("Authorization")))
            return FakeResponse(self.answers.pop(0))
        p = mock.patch("urllib.request.urlopen", urlopen)
        p.start()
        self.addCleanup(p.stop)
        self.cf = dp.Cloudflare({"CF_API_TOKEN": "tok"})

    def test_zones_pages_and_records(self):
        self.answers = [
            {"success": True, "result": [{"id": "z1", "name": "example.com"}], "result_info": {"total_pages": 2}},
            {"success": True, "result": [{"id": "z2", "name": "example.org"}], "result_info": {"total_pages": 2}},
            {"success": True, "result_info": {"total_pages": 1}, "result": [
                {"id": "r1", "type": "A", "name": "dev.example.com", "content": "100.64.0.1"},
                {"id": "r2", "type": "A", "name": "*.dev.example.com", "content": "100.64.0.1"},
                {"id": "r3", "type": "TXT", "name": "example.com", "content": "\"v=spf1 -all\""}]},
        ]
        self.assertEqual(self.cf.zones(), ["example.com", "example.org"])
        recs = self.cf.records("example.com")
        self.assertEqual([(r["id"], r["name"]) for r in recs], [("r1", "dev"), ("r2", "*.dev"), ("r3", "@")])
        api = "https://api.cloudflare.com/client/v4"
        self.assertEqual([(m, u) for m, u, _, _ in self.sent], [
            ("GET", f"{api}/zones?per_page=100&page=1"), ("GET", f"{api}/zones?per_page=100&page=2"),
            ("GET", f"{api}/zones/z1/dns_records?per_page=100&page=1")])
        self.assertTrue(all(auth == "Bearer tok" for *_, auth in self.sent))

    def test_create_update_and_zone_lookup(self):
        self.answers = [{"success": True, "result": [{"id": "z9", "name": "example.com"}]},
                        {"success": True, "result": {}}, {"success": True, "result": {}},
                        {"success": True, "result": {}}]
        self.cf.create("example.com", "A", "*.dev", "100.64.0.1", 300)
        self.cf.update("example.com", "r7", "CNAME", "send", "feedback.example.net.", 300)
        self.cf.create("example.com", "MX", "send", "mx.example.net", 300, 10)
        api = "https://api.cloudflare.com/client/v4"
        self.assertEqual(self.sent[0][:2], ("GET", f"{api}/zones?name=example.com"))
        self.assertEqual(self.sent[1][:3], ("POST", f"{api}/zones/z9/dns_records",
                                            {"type": "A", "name": "*.dev.example.com", "content": "100.64.0.1",
                                             "ttl": 300, "proxied": False}))
        self.assertEqual(self.sent[2][:3], ("PUT", f"{api}/zones/z9/dns_records/r7",
                                            {"type": "CNAME", "name": "send.example.com",
                                             "content": "feedback.example.net", "ttl": 300, "proxied": False}))
        self.assertEqual(self.sent[3][2], {"type": "MX", "name": "send.example.com", "content": "mx.example.net",
                                           "ttl": 300, "priority": 10})

    def test_api_error(self):
        from tinyguy import dnsprovider as dp
        self.answers = [{"success": False, "errors": [{"code": 9109, "message": "Invalid access token"}]}]
        with self.assertRaises(dp.DnsApiError):
            self.cf.zones()

    def test_mail_records_by_hand(self):
        from tinyguy import mail
        d = cfg.parse({**BASE, "dns": {"provider": "namecheap"}}).dns
        want = mail.dns_wanted([{"record": "DKIM", "name": "resend._domainkey", "type": "TXT", "value": "p=ABC"},
                                {"record": "SPF", "name": "send", "type": "MX", "value": "mx.example.net",
                                 "priority": 10}], "example.com")
        lines = []
        self.assertFalse(mail.apply_dns(want, True, lines.append, d))
        self.assertEqual(lines[1:], ["  resend._domainkey.example.com  TXT  p=ABC  TTL 300",
                                     "  send.example.com  MX  mx.example.net  TTL 300  priority 10"])
        self.assertIn("Namecheap", lines[0])
        self.assertEqual(self.sent, [])

    def test_digitalocean_bodies(self):
        from tinyguy import dnsprovider as dp
        do = dp.DigitalOcean({"DO_AUTH_TOKEN": "t"})
        self.answers = [{}, {}]
        do.create("example.com", "MX", "send", "mx.example.net", 300, 10)
        do.update("example.com", 5, "A", "*.dev", "100.64.0.1", 300)
        api = "https://api.digitalocean.com/v2"
        self.assertEqual(self.sent[0][:3], ("POST", f"{api}/domains/example.com/records",
                                            {"type": "MX", "name": "send", "data": "mx.example.net.", "ttl": 300,
                                             "priority": 10}))
        self.assertEqual(self.sent[1][:3], ("PUT", f"{api}/domains/example.com/records/5",
                                            {"type": "A", "name": "*.dev", "data": "100.64.0.1", "ttl": 300}))


class UsersTests(unittest.TestCase):
    def test_config(self):
        c = cfg.parse(MULTI)
        self.assertEqual(c.admin_account, "tinyguy")
        self.assertEqual(cfg.parse({**MULTI, "admin_account": "devbox"}).admin_account, "devbox")
        self.assertEqual(cfg.parse(BASE).admin_account, "tinyguy")              # every box: "tinyguy" unless set
        for old in (True, False, "yes"):                                         # `users` is from before: ignored
            self.assertEqual(cfg.parse({**MULTI, "users": old}).admin_account, "tinyguy")
        with self.assertRaises(cfg.ConfigError):
            cfg.parse({**MULTI, "admin_account": ""})
        with self.assertRaises(cfg.ConfigError):
            cfg.parse({**MULTI, "admin_account": "Bad Name"})

    def test_suggest_and_validate(self):
        self.assertEqual(usr.suggest_unix("Alice.Smith@example.com"), "alice-smith")
        self.assertEqual(usr.suggest_unix("9lives@x.com"), "u-9lives")
        for bad_user in (usr.User("not-a-login", "pat"), usr.User("pat@x.com", "Pat"),
                         usr.User("pat@x.com", "root"), usr.User("pat@x.com", "tinyguy"),
                         usr.User("pat@x.com", "pat", role="god")):
            with self.subTest(bad_user), self.assertRaises(usr.UsersError):
                usr.validate(bad_user, admin_account="tinyguy")

    def test_invite_redeem_activate_and_save(self):
        reg = usr.Registry([])
        u, code = reg.invite("Pat@example.com", admin_account="tinyguy", now=1000)
        self.assertEqual((u.login, u.unix, u.status), ("pat@example.com", "pat", "invited"))
        self.assertNotIn(code, u.invite_hash, "only the hash is kept")
        with self.assertRaises(usr.UsersError):
            reg.redeem("pat@example.com", "wrong", now=1001)
        with self.assertRaises(usr.UsersError):
            reg.redeem("pat@example.com", code, now=1000 + usr.INVITE_TTL + 1)   # expired
        with self.assertRaises(usr.UsersError):
            reg.redeem("someone@else.org", code, now=1001)                   # bound to the login
        self.assertIs(reg.redeem("pat@example.com", code, now=1001), u)
        reg.activate("pat@example.com")
        self.assertEqual((u.status, u.invite_hash), ("active", ""))
        with self.assertRaises(usr.UsersError):
            reg.invite("pat@example.com")                                        # already set up
        with tempfile.TemporaryDirectory() as d:
            reg.path = Path(d) / "users.json"
            reg.save()
            again = usr.Registry.load(reg.path)
            self.assertEqual(again.by_login("pat@example.com").unix, "pat")

    def test_last_admin_is_protected(self):
        reg = usr.Registry([usr.User("alice@example.com", "alice", "admin", "active")])
        for change in (lambda: reg.revoke("alice@example.com"), lambda: reg.set_role("alice@example.com", "member")):
            with self.assertRaises(usr.UsersError):
                change()

    def test_decide(self):
        reg = usr.Registry([
            usr.User("alice@example.com", "alice", "admin", "active"),
            usr.User("pat@example.com", "pat", "member", "active"),
            usr.User("new@example.com", "new", "member", "invited"),
            usr.User("gone@example.com", "gone", "member", "revoked"),
        ])
        d = lambda login: usr.decide(login, reg, "alice@example.com", "tinyguy")  # noqa: E731
        self.assertEqual((d("ALICE@example.com").role, d("alice@example.com").unix), ("admin", "alice"))
        self.assertEqual((d("pat@example.com").role, d("pat@example.com").unix), ("member", "pat"))
        self.assertEqual(d("new@example.com").role, "invited")
        self.assertFalse(d("gone@example.com").allowed)
        self.assertFalse(d("stranger@x.org").allowed)
        self.assertFalse(d("").allowed)

    def test_bootstrap_only_owner(self):
        empty = usr.Registry([])
        self.assertEqual(usr.decide("alice@example.com", empty, "alice@example.com", "tinyguy").role, "admin")
        self.assertEqual(usr.decide("alice@example.com", empty, "alice@example.com", "tinyguy").unix, "tinyguy")
        self.assertFalse(usr.decide("pat@example.com", empty, "alice@example.com", "tinyguy").allowed)
        self.assertFalse(usr.decide("alice@example.com", empty, "", "tinyguy").allowed)

    def test_path_rules(self):
        allowed = server.path_allowed
        self.assertTrue(allowed("admin", "/admin/users"))
        self.assertTrue(allowed("admin", "/term-admin/"))
        self.assertFalse(allowed("member", "/admin/users"))
        self.assertFalse(allowed("member", "/term-admin/"))
        self.assertFalse(allowed("member", "/api/admin/users"))
        self.assertTrue(allowed("member", "/term/"))
        self.assertTrue(allowed("member", "/api/state"))
        self.assertTrue(allowed("invited", "/welcome"))
        for path in ("/settings", "/settings/", "/SETTINGS", "/%73ettings", "/settings.html"):
            with self.subTest(path):
                self.assertTrue(allowed("admin", path))
                self.assertTrue(allowed("member", path))
                self.assertFalse(allowed("invited", path))
        self.assertTrue(allowed("invited", "/style.css"))
        self.assertFalse(allowed("invited", "/"))
        self.assertFalse(allowed("invited", "/term/"))
        self.assertFalse(allowed("invited", "/api/state"))
        self.assertFalse(server.path_allowed("invited", "/administrator"))
        self.assertTrue(allowed("member", "/administrator"), "/admin matches whole path segments only")

    def test_printers_page_rules(self):
        allowed = server.path_allowed
        for path in ("/printers", "/printers/", "/PRINTERS", "/%70rinters"):
            with self.subTest(path):
                self.assertTrue(allowed("admin", path))
                self.assertTrue(allowed("member", path))
                self.assertFalse(allowed("invited", path))
        self.assertFalse(allowed("invited", "/api/printers"))

    def test_invited_see_the_docs_and_version_only(self):
        allowed = server.path_allowed
        for path in ("/docs", "/docs/users", "/api/version", "/nav.js"):
            with self.subTest(path):
                self.assertTrue(allowed("invited", path))
        for path in ("/", "/printers", "/admin", "/api/upgrade", "/api/admin/users"):
            with self.subTest(path):
                self.assertFalse(allowed("invited", path))


class MultiUserHttpTests(unittest.TestCase):
    table = {
        "100.64.0.1": {"login": "alice@example.com", "device": "mac"},
        "100.64.0.2": {"login": "pat@example.com", "device": "phone"},
        "100.64.0.3": {"login": "stranger@x.org", "device": "laptop"},
    }

    @classmethod
    def setUpClass(cls):
        reg = usr.Registry([usr.User("alice@example.com", "alice", "admin", "active"),
                            usr.User("pat@example.com", "pat", "member", "active")])
        handler = type("H", (server.Handler,), {})
        handler.identity = FakeIdentity(cls.table, owner="alice@example.com", own={"100.64.0.9"})
        handler.access = server.Access(handler.identity, load_config=lambda: cfg.parse(MULTI),
                                       load_registry=lambda: reg, current_user="tinyguy")
        handler.hub = server.Hub()
        cls.handler = handler
        cls.srv = ThreadingHTTPServer(("127.0.0.1", 0), handler)
        threading.Thread(target=cls.srv.serve_forever, daemon=True).start()
        cls.port = cls.srv.server_address[1]

    @classmethod
    def tearDownClass(cls):
        cls.srv.shutdown()

    def test_watch_route_admins_read_only_only(self):
        r, _ = self.auth("100.64.0.1", "/term-watch/?u=pat&arg=~watch:claude-web")
        self.assertEqual((r.status, r.getheader("X-Tinyguy-User")), (204, "pat"))       # pat's own terminal
        r, _ = self.auth("100.64.0.1", "/term-watch/ws?u=pat&arg=~watch:home")
        self.assertEqual(r.status, 204)                                                  # its WebSocket too
        r, _ = self.auth("100.64.0.1", "/term-watch/?u=pat&arg=web")                    # not a watch: full access
        self.assertEqual(r.status, 403)
        r, _ = self.auth("100.64.0.1", "/term-watch/?u=nobody&arg=~watch:home")
        self.assertEqual(r.status, 403)
        r, _ = self.auth("100.64.0.2", "/term-watch/?u=alice&arg=~watch:home")            # members can't watch
        self.assertEqual(r.status, 403)

    def test_view_as(self):
        hub = self.handler.hub
        hub.impersonate("alice@example.com", {"login": "pat@example.com", "unix": "pat", "role": "member"})
        try:
            r, _ = self.auth("100.64.0.1", "/")
            self.assertEqual((r.getheader("X-Tailnet-User"), r.getheader("X-Tinyguy-User"), r.getheader("X-Tinyguy-Role"),
                              r.getheader("X-Tinyguy-Actor")), ("pat@example.com", "pat", "member", "alice@example.com"))
            from unittest import mock
            with mock.patch.object(server, "has_terminal", return_value=True):       # no pat account on a dev Mac
                r, _ = self.auth("100.64.0.1", "/term/?arg=~home")                      # pat's terminal
            self.assertEqual((r.status, r.getheader("X-Tinyguy-User")), (204, "pat"))
            r, _ = self.auth("100.64.0.1", "/admin/users")                              # the admin's own pages stay theirs
            self.assertEqual((r.getheader("X-Tinyguy-User"), r.getheader("X-Tinyguy-Actor")), ("alice", None))
            r, _ = self.auth("100.64.0.2", "/")                                         # pat isn't affected
            self.assertEqual((r.getheader("X-Tinyguy-User"), r.getheader("X-Tinyguy-Actor")), ("pat", None))
            self.assertEqual(hub.presence("pat")["acting"], ["alice@example.com"])          # and is told
        finally:
            hub.stop_impersonating("alice@example.com")
        r, _ = self.auth("100.64.0.1", "/")
        self.assertEqual(r.getheader("X-Tinyguy-User"), "alice")

    def auth(self, ip, uri="/", route="dashboard", host="tinyguy.example.com"):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=5)
        conn.request("GET", "/auth" + (f"?route={route}" if route else ""), headers={"X-Forwarded-For": ip, "X-Forwarded-Uri": uri,
                                               "X-Forwarded-Host": host})
        r = conn.getresponse()
        body = r.read().decode()
        conn.close()
        return r, body

    def test_agent_terminal_and_agent_list(self):
        from unittest import mock
        with mock.patch.object(server, "has_terminal", return_value=True):
            r, _ = self.auth("100.64.0.2", "/term/?arg=web&arg=agy", route="term")     # copy + agent
            self.assertEqual((r.status, r.getheader("X-Tinyguy-User")), (204, "pat"))
            r, _ = self.auth("100.64.0.2", "/term/?arg=~signin:codex", route="term")      # sign-in, own home
            self.assertEqual((r.status, r.getheader("X-Tinyguy-User")), (204, "pat"))
        conf = cfg.parse({**MULTI, "agents": {"codex": True}})
        with mock.patch.object(cfg, "load", return_value=conf):
            conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=5)
            conn.request("GET", "/api/agents")
            body = json.loads(conn.getresponse().read())
            conn.close()
        self.assertEqual([a["id"] for a in body["agents"]], ["claude", "codex"])
        self.assertNotIn("messaging", body)

    def test_member_cant_reach_admin_by_spelling(self):
        """Caddy routes on a decoded, case-insensitive, cleaned path: /auth must judge the same."""
        for uri in ("/TERM-ADMIN/", "/Term-Admin/?arg=~home", "/%74erm-admin/", "/term%2Dadmin/", "//term-admin/",
                    "/x/../term-admin/", "/./term-admin", "/API/ADMIN/users", "/api/%61dmin/users", "/ADMIN"):
            r, _ = self.auth("100.64.0.2", uri)
            self.assertEqual(r.status, 403, uri)
        r, _ = self.auth("100.64.0.2", "/anything", route="term-admin")       # the terminal route decides
        self.assertEqual(r.status, 403)
        r, _ = self.auth("100.64.0.1", "/TERM-ADMIN/", route="term-admin")    # admins still get in
        self.assertEqual(r.status, 204)
        r, _ = self.auth("100.64.0.1", "/term-watch/?u=pat&arg=~watch:x&arg=~home", route="term-watch")
        self.assertEqual(r.status, 403, "a second arg ttyd would see")

    def test_copy_sites_need_a_set_up_person(self):
        from unittest import mock
        site = "web-pat.example.com"
        # Which names are copy sites comes from cfg.load() (kept for a minute): this test's
        # config, whose copy sites are <copy>-<person>.example.com.
        conf = cfg.parse({**MULTI, "domain": "example.com"})
        server.Handler._site_names = (0.0, "", "")
        self.addCleanup(setattr, server.Handler, "_site_names", (0.0, "", ""))
        with mock.patch.object(server.cfg, "load", return_value=conf):
            r, _ = self.auth("100.64.0.2", "/any/page?x=1", route="site", host=site)
            self.assertEqual((r.status, r.getheader("X-Tinyguy-User")), (204, "pat"))
            r, _ = self.auth("100.64.0.3", "/", route="site", host=site)          # on the tailnet, not invited
            self.assertEqual(r.status, 403)

    def test_auth_route_comes_from_caddy_only(self):
        for route in ("", "nonsense", "site&route=dashboard"):
            r, _ = self.auth("100.64.0.2", "/", route=route)
            self.assertEqual(r.status, 403, route)
        # the site route on the dashboard's own name (a browser adding ?route=site) is refused
        r, _ = self.auth("100.64.0.2", "/admin", route="site", host="tinyguy.example.com")
        self.assertEqual(r.status, 403)
        r, _ = self.auth("100.64.0.2", "/admin", route="site", host="a.b.example.com")   # one label only
        self.assertEqual(r.status, 403)

    def test_canonical_path(self):
        from server import canonical_path
        for raw, want in (("/", "/"), ("/A/b/", "/a/b/"), ("//x//y", "/x/y"), ("/a/../b", "/b"),
                          ("/%2e%2e/term-admin", "/term-admin"), ("/x?y=1", "/x"), ("", "/")):
            self.assertEqual(canonical_path(raw), want, raw)

    def test_roles(self):
        r, _ = self.auth("100.64.0.1", "/admin/users")
        self.assertEqual((r.status, r.getheader("X-Tinyguy-User"), r.getheader("X-Tinyguy-Role")), (204, "alice", "admin"))
        r, _ = self.auth("100.64.0.2", "/")
        self.assertEqual((r.status, r.getheader("X-Tinyguy-User"), r.getheader("X-Tinyguy-Role")), (204, "pat", "member"))
        r, _ = self.auth("100.64.0.2", "/term-admin/")
        self.assertEqual(r.status, 403)
        r, body = self.auth("100.64.0.3", "/")
        self.assertEqual(r.status, 403)
        self.assertIn("stranger@x.org", body, "tells them which login to get invited")

    def test_machine_itself_is_refused(self):
        # whois names the machine's owner for its own address: a local account must not pass as them.
        MultiUserHttpTests.table["100.64.0.9"] = {"login": "alice@example.com", "device": "the-box"}
        r, body = self.auth("100.64.0.9", "/")
        self.assertEqual(r.status, 403)
        self.assertIn("this machine itself", body)


class UsersCliTests(unittest.TestCase):
    def test_invite_list_role_revoke(self):
        import contextlib
        import io
        import os
        from unittest import mock
        with tempfile.TemporaryDirectory() as d:
            conf = Path(d) / "m.toml"
            conf.write_text('domain = "tinyguy.example.com"\ndashboard_host = "tinyguy.example.com"\n'
                            'users = true\nadmin_account = "tinyguy"\n')
            ufile = Path(d) / "users.json"
            (Path(d) / "projects.d").mkdir()
            (Path(d) / "groups.d").mkdir()
            env = {"TINYGUY_CONFIG": str(conf), "TINYGUY_ACTOR": "tester"}
            # usr.main reads the config (cfg.load: the file, projects.d and groups.d): all of them here.
            with mock.patch.dict(os.environ, env), mock.patch.object(usr, "USERS_FILE", ufile), \
                    mock.patch.object(cfg, "PROJECTS_D", Path(d) / "projects.d"), \
                    mock.patch.object(cfg, "GROUPS_D", Path(d) / "groups.d"), \
                    mock.patch("os.geteuid", return_value=0), mock.patch.object(usr, "_audit") as audit:
                out = io.StringIO()
                with contextlib.redirect_stdout(out):
                    self.assertEqual(usr.main(["invite", "Pat@example.com", "--admin"]), 0)
                text = out.getvalue()
                self.assertIn("https://tinyguy.example.com/welcome?code=", text)
                self.assertIn("pat@example.com", text)
                self.assertIn("Install Tailscale", text)
                audit.assert_called_once()
                out = io.StringIO()
                with contextlib.redirect_stdout(out):
                    usr.main(["list", "--json"])
                listed = json.loads(out.getvalue())
                self.assertEqual((listed[0]["unix"], listed[0]["role"], listed[0]["status"]), ("pat", "admin", "invited"))
                self.assertNotIn("invite_hash", listed[0], "the hash isn't printed")
                with contextlib.redirect_stdout(io.StringIO()):
                    self.assertEqual(usr.main(["role", "pat@example.com", "member"]), 0)
                    self.assertEqual(usr.main(["revoke", "pat@example.com"]), 0)
                self.assertEqual(usr.Registry.load(ufile).by_login("pat@example.com").status, "revoked")
            with mock.patch.dict(os.environ, env), mock.patch.object(usr, "USERS_FILE", ufile), \
                    mock.patch("os.geteuid", return_value=1000), contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(usr.main(["revoke", "pat@example.com"]), 2, "changes need root")


class TerminalTests(unittest.TestCase):
    def test_which_accounts_have_one(self):
        from types import SimpleNamespace
        uids = {"pat": 1001, "alice": 1002, "old": 1300, "sys": 999}

        def getpw(name):
            if name not in uids:
                raise KeyError(name)
            return SimpleNamespace(pw_uid=uids[name])
        self.assertTrue(server.has_terminal("tinyguy", "tinyguy", getpw))          # the admin account
        self.assertTrue(server.has_terminal("pat", "tinyguy", getpw))
        self.assertTrue(server.has_terminal("alice", "tinyguy", getpw))
        self.assertFalse(server.has_terminal("old", "tinyguy", getpw))          # outside the range
        self.assertFalse(server.has_terminal("sys", "tinyguy", getpw))          # system accounts: never
        self.assertFalse(server.has_terminal("nobody-here", "tinyguy", getpw))
        self.assertFalse(server.has_terminal("", "tinyguy", getpw))


class ProvisionTests(unittest.TestCase):
    """The root helper's decisions (dry_run: nothing is created on this machine)."""

    def setUp(self):
        from tinyguy import provision
        self.p = provision
        self.d = tempfile.TemporaryDirectory()
        self.reg_path = Path(self.d.name) / "users.json"
        conf = {**MULTI, "project": [{"name": "web", "repo": "Org/web", "host": "web", "upstream": "127.0.0.1:8080"}]}
        self.h = provision.Helper(load_config=lambda: cfg.parse(conf), registry_path=self.reg_path, dry_run=True)
        from unittest import mock
        self._log = mock.patch.object(provision, "audit")
        self.audit = self._log.start()

    def tearDown(self):
        self._log.stop()
        self.d.cleanup()

    def save_reg(self, *users):
        reg = usr.Registry(list(users), self.reg_path)
        reg.save()

    def test_admin_ops_need_admin(self):
        for op in ("list", "invite", "set_role", "revoke"):
            with self.subTest(op), self.assertRaises(self.p.Refused):
                self.h.handle({"op": op, "actor": "pat@example.com", "role": "member", "login": "x@y.z"})
        with self.assertRaises(self.p.Refused):
            self.h.handle({"op": "rm -rf /"})

    def test_invite_then_welcome(self):
        r = self.h.handle({"op": "invite", "actor": "alice@example.com", "role": "admin", "login": "Pat@example.com"})
        self.assertIn("/welcome?code=", r["invitation"])
        self.assertIsNone(usr.Registry.load(self.reg_path).by_login("pat@example.com"), "dry_run saves nothing")
        reg = usr.Registry([], self.reg_path)
        _, code = reg.invite("pat@example.com", admin_account="tinyguy")
        reg.save()
        with self.assertRaises(usr.UsersError):
            self.h.handle({"op": "welcome", "login": "pat@example.com", "code": "wrong"})
        with self.assertRaises(usr.UsersError):
            self.h.handle({"op": "welcome", "login": "someone@else.org", "code": code})   # bound to the login
        r = self.h.handle({"op": "welcome", "login": "pat@example.com", "code": code})
        self.assertEqual(r["account"], "pat")
        self.assertTrue(self.audit.called)

    def test_invite_email(self):
        from unittest import mock
        base = {"op": "invite", "actor": "alice@example.com", "role": "admin", "email": True}
        r = self.h.handle({**base, "login": "pat@example.com"})        # dry_run: mail never "ready"
        self.assertFalse(r["mailed"])
        self.assertIn("doesn't send mail", r["mail_error"])
        with mock.patch.object(self.h, "mail_ready", return_value=True), \
                mock.patch.object(self.p.mail, "send") as send:
            r = self.h.handle({**base, "login": "pat@example.com"})
            self.assertTrue(r["mailed"])
            to, subject, body = send.call_args.args
            self.assertEqual(to, ["pat@example.com"])
            self.assertIn("/welcome?code=", body)
            send.side_effect = self.p.mail.MailError("relay said no")
            r = self.h.handle({**base, "login": "sam@example.com"})
            self.assertFalse(r["mailed"])
            self.assertIn("relay said no", r["mail_error"])
            self.assertTrue(r["ok"], "the invitation still exists; it can be copied")
        r = self.h.handle({**base, "login": "pat@example.com", "email": False})
        self.assertNotIn("mail_error", r)

    def test_git_and_github_validation(self):
        self.save_reg(usr.User("pat@example.com", "pat", "member", "active"),
                      usr.User("new@example.com", "new", "member", "invited"))
        with self.assertRaises(self.p.Refused):
            self.h.handle({"op": "git", "login": "new@example.com", "name": "N", "email": "n@x.org"})   # not active yet
        for bad_req in ({"name": "", "email": "p@x.org"}, {"name": "Pat", "email": "not-an-email"},
                        {"name": "Pat\n[core]", "email": "p@x.org"}):
            with self.subTest(bad_req), self.assertRaises(self.p.Refused):
                self.h.handle({"op": "git", "login": "pat@example.com", **bad_req})
        self.assertTrue(self.h.handle({"op": "git", "login": "pat@example.com", "name": "Pat", "email": "1+pat@users.noreply.github.com"})["ok"])
        for tok in ("", "hunter2", "github_pat_short", "ghp_" + "a" * 5, "github_pat_" + "a" * 30 + "; rm -rf ~"):
            with self.subTest(tok), self.assertRaises(self.p.Refused):
                self.h.handle({"op": "github", "login": "pat@example.com", "token": tok})
        self.assertTrue(self.h.handle({"op": "github", "login": "pat@example.com", "token": "github_pat_" + "A1_b" * 20})["ok"])

    def test_status(self):
        self.save_reg(usr.User("new@example.com", "new", "member", "invited"))
        s = self.h.handle({"op": "status", "login": "new@example.com"})
        self.assertEqual((s["account"], s["status"], s["repos"]), ("new", "invited", ["Org/web"]))
        self.assertFalse(any(s["steps"].values()))
        with self.assertRaises(self.p.Refused):
            self.h.handle({"op": "status", "login": "stranger@x.org"})
        self.assertIn("claude", s["steps"])
        import dataclasses
        c = self.h.config()
        off = dataclasses.replace(c, agents=dataclasses.replace(c.agents, claude=False))
        from unittest import mock
        with mock.patch.object(self.h, "config", return_value=off):
            s = self.h.handle({"op": "status", "login": "new@example.com"})
        self.assertNotIn("claude", s["steps"])        # no Claude step on the welcome page



class UnixSocketServerTests(unittest.TestCase):
    def test_dashboard_on_a_unix_socket(self):
        import socket as so
        with tempfile.TemporaryDirectory(dir="/tmp") as d:
            path = Path(d) / "dash.sock"
            handler = type("H", (server.Handler,), {})
            handler.identity = FakeIdentity(IdentityTests.table)
            handler.access = server.Access(handler.identity, load_config=lambda: cfg.parse(BASE),
                                           load_registry=lambda: usr.Registry([]), current_user="tg")
            srv = server.make_server(f"unix:{path}", handler)
            threading.Thread(target=srv.serve_forever, daemon=True).start()
            try:
                self.assertEqual(oct(path.stat().st_mode & 0o777), "0o660")
                c = so.socket(so.AF_UNIX, so.SOCK_STREAM)
                c.connect(str(path))
                c.sendall(b"GET /auth?route=dashboard HTTP/1.0\r\nX-Forwarded-For: 100.64.0.1\r\nX-Forwarded-Host: tinyguy:8800\r\n\r\n")
                reply = c.recv(4096).decode()
                c.close()
                self.assertIn("204", reply.splitlines()[0])
            finally:
                srv.shutdown()


from tinyguy import mail  # noqa: E402


class MailTests(unittest.TestCase):
    def test_config_mail_domain(self):
        c = cfg.parse({"domain": "example.com", "mail_domain": "example.org"})
        self.assertEqual(c.mail_domain, "example.org")
        self.assertEqual(cfg.parse({"domain": "example.com"}).mail_domain, "")
        with self.assertRaises(cfg.ConfigError):
            cfg.parse({"domain": "example.com", "mail_domain": "not a domain"})

    def test_config_names_the_sending_domain(self):
        self.assertEqual(cfg.parse({**MULTI, "mail_domain": "example.com"}).mail_domain, "example.com")

    def test_record_names(self):
        self.assertEqual(mail.record_fqdn("send", "example.com"), "send.example.com")
        self.assertEqual(mail.record_fqdn("resend._domainkey.example.com", "example.com"), "resend._domainkey.example.com")
        self.assertEqual(mail.record_fqdn("@", "example.com"), "example.com")

    def test_wanted_skips_receiving_and_tracking(self):
        recs = [{"record": "DKIM", "name": "resend._domainkey", "type": "TXT", "value": "p=ABC"},
                {"record": "SPF", "name": "send", "type": "CNAME", "value": "send.forge.rmta.net"},
                {"record": "Receiving", "name": "@", "type": "MX", "value": "receive.forge.rmta.net", "priority": 10},
                {"record": "Tracking", "name": "links", "type": "CNAME", "value": "links1.resend-dns.com"}]
        got = mail.dns_wanted(recs, "example.com")
        self.assertEqual([(w["type"], w["fqdn"]) for w in got],
                         [("TXT", "resend._domainkey.example.com"), ("CNAME", "send.example.com")])

    def test_wanted_refuses_names_outside_the_domain(self):
        with self.assertRaises(mail.MailError):
            mail.dns_wanted([{"record": "SPF", "name": "evil.example.net.", "type": "TXT", "value": "x"}], "example.com")

    def test_dns_plan(self):
        want = mail.dns_wanted([
            {"record": "DKIM", "name": "resend._domainkey", "type": "TXT", "value": "p=ABC"},
            {"record": "SPF", "name": "send", "type": "CNAME", "value": "send.forge.rmta.net"},
            {"record": "SPF", "name": "rsend", "type": "CNAME", "value": "rsend.forge.rmta.net"}], "example.com")
        existing = [{"id": 1, "type": "TXT", "name": "resend._domainkey", "data": "p=ABC"},
                    {"id": 2, "type": "CNAME", "name": "send", "data": "old.example.net."},
                    {"id": 3, "type": "TXT", "name": "resend._domainkey", "data": "v=spf1 -all"}]
        plan = {w["fqdn"]: (action, rid) for action, w, rid in mail.dns_plan(want, "example.com", existing)}
        self.assertEqual(plan["resend._domainkey.example.com"], ("ok", 1))     # the unrelated SPF TXT is ignored
        self.assertEqual(plan["send.example.com"], ("update", 2))
        self.assertEqual(plan["rsend.example.com"], ("create", None))

    def test_message_and_system_files(self):
        env = {"RESEND_API_KEY": "re_x", "MAIL_FROM": "tinyguy@example.com", "MAIL_NAME": "tinyguy (tinyguy.example.com)",
               "ALERTS_TO": "a@x.com, b@y.com"}
        self.assertTrue(mail.configured(env))
        self.assertEqual(mail.recipients(env), ["a@x.com", "b@y.com"])
        m = mail.build(env, ["a@x.com"], "hi", "body")
        self.assertIn("tinyguy@example.com", m["From"])
        self.assertEqual(m["Auto-Submitted"], "auto-generated")
        files = mail.system_files(env)
        self.assertNotIn("re_x", files[mail.MSMTPRC][0])           # the key stays in mail.env
        self.assertEqual(files[mail.MSMTPRC][1], 0o600)
        self.assertIn("root: a@x.com, b@y.com", files[mail.ALIASES][0])
        self.assertIn("OnFailure=tinyguy-alert@%n.service", files[mail.UNIT_DIR / "ifup@.service.d" / mail.DROPIN_NAME][0])


class CatalogTests(unittest.TestCase):
    """The catalog: catalog.d / catalog-groups.d files, and config.toml's [[project]]."""

    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.dir = Path(self.d.name)
        (self.dir / "base.toml").write_text('domain = "example.com"\nusers = true\nadmin_account = "tinyguy"\n')
        self.cd = self.dir / "catalog.d"

    def tearDown(self):
        self.d.cleanup()

    def load(self):
        return cfg.load(self.dir / "base.toml", catalog_d=self.cd)

    def write(self, e: cfg.CatalogEntry):
        cfg.write_file(cfg.catalog_file(e.repo, self.cd), cfg.catalog_toml(e))

    def test_entries_from_files(self):
        self.write(cfg.CatalogEntry("Example-Org/Web", "Web app", "", "alice@example.com", added=5))
        self.write(cfg.CatalogEntry("o/old", "Old", "main", "alice@example.com", removed_at=9, removed_by="bob@x"))
        self.assertTrue((self.cd / "example-org__web.toml").is_file(), "one file per repository, in lower case")
        self.assertEqual(oct((self.cd / "example-org__web.toml").stat().st_mode & 0o777), "0o644")
        c = self.load()
        e = c.catalog_entry("example-org/WEB")
        self.assertEqual((e.repo, e.label, e.added_by, e.added, e.read_only), ("Example-Org/Web", "Web app",
                                                                               "alice@example.com", 5, False))
        self.assertIsNone(c.catalog_entry("o/old"), "a removed entry isn't offered")
        old = c.catalog_entry("o/old", include_removed=True)
        self.assertEqual((old.removed, old.removed_by, old.branch), (True, "bob@x", "main"))
        self.assertEqual(c.catalog_repos, ["Example-Org/Web"])

    def test_explicit_path_ignores_the_machine_catalog(self):
        self.write(cfg.CatalogEntry("O/web", "web"))
        self.assertEqual(cfg.load(self.dir / "base.toml").catalog, ())

    def test_the_config_and_the_files(self):
        # [[project]] in the config are entries too (read-only), after the files: a repository
        # with a file is read from its file.
        (self.dir / "base.toml").write_text('domain = "example.com"\n[[project]]\nname = "web"\nrepo = "O/web"\n'
                                            'label = "Config label"\n[[project]]\nname = "api"\nrepo = "O/api"\n')
        self.write(cfg.CatalogEntry("o/WEB", "File label"))
        c = self.load()
        self.assertEqual([(e.repo, e.label, e.read_only) for e in c.catalog],
                         [("o/WEB", "File label", False), ("O/api", "api", True)])

    def test_catalog_from_projects(self):
        P = cfg.Project
        es = cfg.catalog_from_projects([P("web-x", "O/web", "Web X", branch="x"), P("web", "O/web", "Web app"),
                                        P("web-2", "o/WEB", "Web 2"), P("api-m", "O/api", "API", branch="main"),
                                        P("api-m2", "O/api", "API 2", branch="main"), P("m", "O/m", "M1", branch="a"),
                                        P("m2", "O/m", "M2", branch="b")])
        self.assertEqual([(e.repo, e.label, e.branch) for e in es],
                         [("O/web", "Web app", ""), ("O/api", "api", "main"), ("O/m", "m", "")])

    def test_bad_files_are_refused(self):
        self.cd.mkdir()
        for body in ('repo = "nope"\n', 'repo = "O/x"\nbranch = "a..b"\n', 'repo = "O/x"\nremoved_at = "soon"\n',
                     "repo = = broken"):
            with self.subTest(body):
                (self.cd / "o__x.toml").write_text(body)
                with self.assertRaises(cfg.ConfigError):
                    self.load()
        (self.cd / "o__x.toml").write_text('repo = "O/x"\nlater_key = 1\n')          # a later release's key
        self.assertEqual(self.load().catalog_entry("O/x").label, "x")


class ProjectOpsTests(unittest.TestCase):
    """The helper's catalog and list operations, with `gh`/`git` (as_user) faked."""

    def setUp(self):
        import subprocess
        from unittest import mock
        from tinyguy import provision
        self.p, self.mock, self.sp = provision, mock, subprocess
        self.d = tempfile.TemporaryDirectory()
        root = Path(self.d.name)
        (root / "m.toml").write_text('domain = "example.com"\nusers = true\nadmin_account = "tinyguy"\n')
        self.cd, self.ld = root / "catalog.d", root / "lists"
        self.reg_path = root / "users.json"
        usr.Registry([usr.User("alice@example.com", "alice", "admin", "active"),
                      usr.User("pat@example.com", "pat", "member", "active"),
                      usr.User("bob@example.com", "bob", "member", "active")], self.reg_path).save()
        load = lambda: cfg.load(root / "m.toml", catalog_d=self.cd)
        self.h = provision.Helper(load_config=load, registry_path=self.reg_path, catalog_d=self.cd, lists_dir=self.ld)
        self.calls = []
        self.readable = {"example-org/web": "example-org/web", "alice/blog": "alice/blog", "other/app": "Other/App"}

        def fake(unix, args, stdin=None, timeout=120, extra_env=None):
            self.calls.append((unix, args))
            # GitHub's repo list: one private organization repo, one public repo the token wasn't given
            if provision.Helper.LIST_SCRIPT in args:
                out = "example-org/web\ttrue\tExample web app\nalice/blog\tfalse\t\n"
            elif provision.Helper.PUSH_CHECK_SCRIPT in args:
                out = "403"                                       # push refused: not given to the token
            elif provision.Helper.READ_SCRIPT in args:            # what their GitHub access reads
                name = self.readable.get(args[-1].lower(), "")
                return subprocess.CompletedProcess(args, 0 if name else 1, name + "\n", "")
            else:
                out = ""
            return subprocess.CompletedProcess(args, 0, out, "")
        self.patches = [mock.patch.object(provision, "as_user", side_effect=fake), mock.patch.object(provision, "audit"),
                        mock.patch.object(provision, "run_as", side_effect=inline_run_as),
                        mock.patch.object(provision.Helper, "_home", staticmethod(lambda u: root / f"home-{u if isinstance(u, str) else u.unix}"))]
        for x in self.patches:
            x.start()
        self.h.handle({"op": "catalog_add", "actor": "alice@example.com", "role": "admin", "repo": "example-org/web",
                       "label": "Web app"})

    def tearDown(self):
        for x in self.patches:
            x.stop()
        self.d.cleanup()

    def add(self, login="pat@example.com", **kw):
        return self.h.handle({"op": "project_add", "login": login, "from": "catalog", "repo": "example-org/web", **kw})

    def names(self, unix):
        return [p.name for p in lists.load(unix, self.ld).copies]

    def test_catalog_add_update_remove(self):
        h = self.h
        admin = {"actor": "alice@example.com", "role": "admin"}
        self.assertTrue((self.cd / "example-org__web.toml").is_file())
        self.assertTrue(all(u == "alice" for u, _ in self.calls), "GitHub is asked as the admin, never root")
        with self.assertRaisesRegex(self.p.Refused, "already"):
            h.handle({"op": "catalog_add", **admin, "repo": "Example-Org/Web"})
        with self.assertRaisesRegex(self.p.Refused, "can't read"):        # their GitHub access doesn't reach it
            h.handle({"op": "catalog_add", **admin, "repo": "nobody/secret"})
        r = h.handle({"op": "catalog_add", **admin, "repo": "https://github.com/other/app.git"})
        self.assertEqual((r["entry"]["repo"], r["entry"]["label"]), ("Other/App", "App"), "GitHub's own spelling")
        for who in ({"actor": "pat@example.com", "role": "member"}, {"actor": "pat@example.com", "role": "admin"}):
            with self.subTest(who), self.assertRaises(self.p.Refused):     # admins only, by the user list too
                h.handle({"op": "catalog_add", **who, "repo": "alice/blog"})
        h.handle({"op": "catalog_update", **admin, "repo": "other/app", "label": "The app", "branch": "dev"})
        e = h.config().catalog_entry("Other/App")
        self.assertEqual((e.label, e.branch), ("The app", "dev"))
        with self.assertRaises(self.p.Refused):
            h.handle({"op": "catalog_update", **admin, "repo": "other/app", "branch": "a..b"})
        h.handle({"op": "catalog_remove", **admin, "repo": "Other/App"})
        self.assertTrue((self.cd / "other__app.toml").is_file(), "a tombstone: the file stays")
        self.assertIsNone(h.config().catalog_entry("Other/App"))
        listed = h.handle({"op": "catalog", "login": "pat@example.com"})
        self.assertEqual([x["repo"] for x in listed["entries"]], ["example-org/web"])
        every = h.handle({"op": "catalog_admin", **admin})
        self.assertEqual({x["repo"]: bool(x.get("removed_at")) for x in every["entries"]},
                         {"example-org/web": False, "Other/App": True})
        with self.assertRaises(self.p.Refused):
            h.handle({"op": "catalog_admin", "actor": "pat@example.com", "role": "member"})
        h.handle({"op": "catalog_add", **admin, "repo": "other/app"})     # added again: back in the catalog
        self.assertEqual(h.config().catalog_entry("other/app").label, "The app")

    ADMIN = {"actor": "alice@example.com", "role": "admin"}

    def test_catalog_groups_are_for_admins(self):
        h, admin = self.h, self.ADMIN
        h.handle({"op": "catalog_add", **admin, "repo": "other/app"})
        r = h.handle({"op": "catalog_group_create", **admin, "label": "The Shop", "repos": ["example-org/WEB", "other/app"]})
        self.assertEqual((r["group"]["name"], [x["repo"] for x in r["group"]["repos"]]),
                         ("the-shop", ["example-org/web", "Other/App"]), "the catalog's spelling")
        self.assertFalse(r["group"]["read_only"])
        f = self.cd.parent / "catalog-groups.d" / "the-shop.toml"
        self.assertTrue(f.is_file())
        g = h.config().catalog_group("the-shop")
        self.assertEqual((g.label, g.repos, g.added_by), ("The Shop", ("example-org/web", "Other/App"), "alice@example.com"))
        self.assertEqual(h.handle({"op": "catalog_group_create", **admin, "label": "The Shop",
                                   "repos": ["example-org/web", "other/app"]})["group"]["name"], "the-shop-2")
        for bad in ({"label": "x", "repos": ["example-org/web"]},                      # two or more
                    {"label": "x", "repos": ["example-org/web", "nobody/else"]},        # not in the catalog
                    {"label": "", "repos": ["example-org/web", "other/app"]},
                    {"label": "x", "repos": "example-org/web"}):
            with self.subTest(bad), self.assertRaises(self.p.Refused):
                h.handle({"op": "catalog_group_create", **admin, **bad})
        for who in ({"actor": "pat@example.com", "role": "member"}, {"actor": "pat@example.com", "role": "admin"},
                    {"actor": "alice@example.com", "role": "member"}):
            for req in ({"op": "catalog_group_create", "label": "x", "repos": ["example-org/web", "other/app"]},
                        {"op": "catalog_group_update", "name": "the-shop", "label": "y"},
                        {"op": "catalog_group_remove", "name": "the-shop"},
                        {"op": "give", "repo": "example-org/web", "people": ["pat@example.com"]},
                        {"op": "give_people", "repo": "example-org/web"}):
                with self.subTest(who=who, op=req["op"]), self.assertRaisesRegex(self.p.Refused, "admins only"):
                    h.handle({**req, **who})
        h.handle({"op": "catalog_group_update", **admin, "name": "the-shop", "label": "Shop", "repos": ["other/app"]})
        g = h.config().catalog_group("the-shop")
        self.assertEqual((g.name, g.label, g.repos), ("the-shop", "Shop", ("Other/App",)), "its name stays")
        with self.assertRaisesRegex(self.p.Refused, "at least one"):
            h.handle({"op": "catalog_group_update", **admin, "name": "the-shop", "repos": []})
        # a removed entry: shown as removed, and can't be put in a group
        h.handle({"op": "catalog_remove", **admin, "repo": "other/app"})
        listed = {x["name"]: x for x in h.handle({"op": "catalog_admin", **admin})["groups"]}
        self.assertEqual(listed["the-shop"]["repos"], [{"repo": "Other/App", "label": "App", "removed": True}])
        with self.assertRaisesRegex(self.p.Refused, "isn't in the catalog"):
            h.handle({"op": "catalog_group_update", **admin, "name": "the-shop", "repos": ["other/app"]})
        h.handle({"op": "catalog_group_remove", **admin, "name": "the-shop"})
        self.assertFalse(f.exists())
        self.assertIsNone(h.config().catalog_group("the-shop"))
        with self.assertRaisesRegex(self.p.Refused, "no catalog group"):
            h.handle({"op": "catalog_group_remove", **admin, "name": "the-shop"})

    def _give(self, **req):
        clones = []
        def start_clone(h, u, p, need_gh=True):
            clones.append((u.unix, p.name, need_gh))
            return {"ok": True, "started": True}
        with self.mock.patch.object(self.p, "account_exists", return_value=True), \
                self.mock.patch.object(self.p.Helper, "start_clone", start_clone):
            r = self.h.handle({"op": "give", **self.ADMIN, **req})
        return r, clones

    def test_give_a_repository(self):
        self.add()                                                    # pat has web already
        r, clones = self._give(repo="Example-Org/Web", people=["pat@example.com", "BOB@example.com", "nobody@x.com"])
        got = {x["login"]: x for x in r["results"]}
        self.assertEqual((got["pat@example.com"]["added"], got["pat@example.com"]["skipped"]), ([], ["example-org/web"]))
        self.assertEqual((got["bob@example.com"]["added"], got["bob@example.com"]["skipped"]), (["web"], []))
        self.assertFalse(got["nobody@x.com"]["ok"])
        p = lists.load("bob", self.ld).copy("web")
        self.assertEqual((p.repo, p.label, p.origin), ("example-org/web", "Web app", "given:alice@example.com"))
        self.assertEqual(clones, [("bob", "web", False)], "cloned for them, with no GitHub check first")
        self.assertEqual(self.names("pat"), ["web"], "nothing added for someone who has it")
        gives = [c.args[1] for c in self.p.audit.call_args_list if c.args[0] == "give"]
        self.assertEqual(len(gives), 2)
        self.assertTrue(all(c.args[2] == "alice@example.com" for c in self.p.audit.call_args_list if c.args[0] == "give"))
        # the dialog: who has it
        with self.mock.patch.object(self.p, "account_exists", return_value=True):
            ppl = self.h.handle({"op": "give_people", **self.ADMIN, "repo": "example-org/web"})["people"]
        self.assertEqual({x["unix"]: x["has_all"] for x in ppl}, {"alice": False, "pat": True, "bob": True})
        with self.assertRaisesRegex(self.p.Refused, "pick one or more"):
            self._give(repo="example-org/web", people=[])
        self.h.handle({"op": "catalog_remove", **self.ADMIN, "repo": "example-org/web"})
        with self.assertRaisesRegex(self.p.Refused, "isn't in the catalog"):
            self._give(repo="example-org/web", people=["bob@example.com"])

    def test_give_a_group(self):
        self.h.handle({"op": "catalog_add", **self.ADMIN, "repo": "other/app"})
        self.h.handle({"op": "catalog_add", **self.ADMIN, "repo": "alice/blog"})
        self.h.handle({"op": "catalog_group_create", **self.ADMIN, "label": "Shop",
                       "repos": ["example-org/web", "other/app", "alice/blog"]})
        self.add()                                                    # pat has web already
        (Path(self.d.name) / "home-pat" / "projects" / "App").mkdir(parents=True)     # a folder of theirs
        self.h.handle({"op": "catalog_remove", **self.ADMIN, "repo": "alice/blog"})  # left out of a give
        r, clones = self._give(group="shop", people=["pat@example.com", "bob@example.com"])
        got = {x["login"]: x for x in r["results"]}
        self.assertEqual((got["pat@example.com"]["added"], got["pat@example.com"]["skipped"], got["pat@example.com"]["group"]),
                         (["App-2"], ["example-org/web"], "shop"))
        self.assertEqual((got["bob@example.com"]["added"], got["bob@example.com"]["group"]), (["web", "App"], "shop"))
        bob = lists.load("bob", self.ld)
        w = bob.group("shop")
        self.assertEqual(([m.name for m in w.members], w.label, w.catalog), (["web", "App"], "Shop", "shop"))
        self.assertTrue(all(p.origin == "given:alice@example.com" for p in bob.copies))
        self.assertEqual([m.name for m in lists.load("pat", self.ld).group("shop").members], ["App-2"],
                         "a group of the copies they were given")
        self.assertEqual(sorted(clones), [("bob", "App", False), ("bob", "web", False), ("pat", "App-2", False)])
        # their group is theirs: changing or removing the catalog group changes nobody's
        self.h.handle({"op": "catalog_group_update", **self.ADMIN, "name": "shop", "label": "Store", "repos": ["other/app"]})
        self.h.handle({"op": "catalog_group_remove", **self.ADMIN, "name": "shop"})
        self.assertEqual(lists.load("bob", self.ld), bob)
        # given again (another group with the same repositories): everything skipped, no group
        self.h.handle({"op": "catalog_group_create", **self.ADMIN, "label": "Shop", "repos": ["example-org/web", "other/app"]})
        r, clones = self._give(group="shop", people=["bob@example.com"])
        self.assertEqual((r["results"][0]["added"], r["results"][0]["group"], clones), ([], "", []))
        self.assertEqual(lists.load("bob", self.ld), bob)

    def test_give_without_github_access(self):
        # Someone with no GitHub access for it: the copy stays on their list, the clone job runs
        # (its card shows the failure); a clone that can't start is reported, the copy stays.
        h = self.p.Helper(load_config=self.h._load_config, registry_path=self.reg_path, catalog_d=self.cd,
                          lists_dir=self.ld, dry_run=True)
        no_access = self.p.Refused("your GitHub token isn't set up yet: Settings → GitHub tokens")
        with self.mock.patch.object(self.p, "account_exists", return_value=True), \
                self.mock.patch.object(self.p.Helper, "_gh_ready", side_effect=no_access):
            r = h.handle({"op": "give", **self.ADMIN, "repo": "example-org/web", "people": ["bob@example.com"]})
            self.assertEqual((r["results"][0]["added"], r["results"][0]["notes"]), (["web"], []))
            with self.assertRaisesRegex(self.p.Refused, "isn't set up yet"):       # Get my copy still checks
                h.handle({"op": "clone", "login": "bob@example.com", "name": "web"})
            with self.mock.patch.object(self.p.Helper, "start_clone", side_effect=self.p.Refused("couldn't start the clone: x")):
                r = h.handle({"op": "give", **self.ADMIN, "repo": "example-org/web", "people": ["pat@example.com"]})
        self.assertEqual((r["results"][0]["ok"], r["results"][0]["notes"]), (True, ["web: couldn't start the clone: x"]))
        self.assertEqual((self.names("bob"), self.names("pat")), (["web"], ["web"]))

    def test_each_person_their_own(self):
        self.assertEqual(self.add()["name"], "web")
        self.assertEqual(self.add("bob@example.com")["name"], "web", "alice and bob both have web")
        self.assertEqual(self.names("pat"), ["web"])
        self.assertEqual(self.names("bob"), ["web"])
        self.assertEqual(self.names("alice"), [])
        p = lists.load("pat", self.ld).copy("web")
        self.assertEqual((p.repo, p.label, p.origin), ("example-org/web", "Web app", "catalog"))
        f = self.ld / "pat.json"
        self.assertEqual(oct(f.stat().st_mode & 0o777), "0o640")
        with self.assertRaisesRegex(self.p.Refused, "already"):          # a name that's taken on your list
            self.add(name="web")
        r = self.h.handle({"op": "catalog", "login": "pat@example.com"})
        self.assertEqual(r["entries"][0]["on_list"], ["web"])
        self.assertEqual(self.h.handle({"op": "my_list", "login": "bob@example.com"})["copies"][0]["origin"], "catalog")

    def test_from_github_and_from_the_list(self):
        r = self.h.handle({"op": "project_add", "login": "pat@example.com", "from": "github",
                           "repo": "https://github.com/alice/blog/tree/main"})
        self.assertEqual((r["name"], r["repo"]), ("blog", "alice/blog"))
        self.assertEqual(lists.load("pat", self.ld).copy("blog").origin, "github")
        self.assertIsNone(self.h.config().catalog_entry("alice/blog"), "only they see it")
        with self.assertRaisesRegex(self.p.Refused, "can't read"):
            self.h.handle({"op": "project_add", "login": "pat@example.com", "from": "github", "repo": "nobody/secret"})
        # New copy of a repository on the list
        r = self.h.handle({"op": "project_add", "login": "pat@example.com", "from": "list", "repo": "alice/blog",
                           "branch": "draft"})
        self.assertEqual((r["name"], r["label"]), ("blog-draft", "blog (draft)"))
        with self.assertRaisesRegex(self.p.Refused, "isn't on your list"):
            self.h.handle({"op": "project_add", "login": "bob@example.com", "from": "list", "repo": "alice/blog"})
        # a catalog entry removed: not from the catalog; New copy of it through their own access
        self.add()
        self.h.handle({"op": "catalog_remove", "actor": "alice@example.com", "role": "admin", "repo": "example-org/web"})
        with self.assertRaisesRegex(self.p.Refused, "was removed from the catalog"):
            self.add()
        self.readable.pop("example-org/web")
        with self.assertRaisesRegex(self.p.Refused, "can't read"):
            self.h.handle({"op": "project_add", "login": "pat@example.com", "from": "list", "repo": "example-org/web"})
        self.readable["example-org/web"] = "example-org/web"
        r = self.h.handle({"op": "project_add", "login": "pat@example.com", "from": "list", "repo": "example-org/web"})
        self.assertEqual(r["name"], "web-2")

    def test_only_granted_repos(self):
        r = self.h.handle({"op": "repos", "login": "pat@example.com"})
        self.assertEqual([x["repo"] for x in r["repos"]], ["example-org/web"])            # private: at once
        self.assertEqual([x["repo"] for x in r["check"]], ["alice/blog"])  # public: to check
        self.assertFalse(self.h.handle({"op": "repo_check", "login": "pat@example.com",
                                        "repo": "alice/blog"})["granted"])
        with self.assertRaises(self.p.Refused):
            self.h.handle({"op": "repo_check", "login": "pat@example.com", "repo": "x; rm -rf ~"})

    def test_same_repo_on_several_branches(self):
        self.assertEqual(self.add()["name"], "web")
        r = self.add(branch="feature/checkout")
        self.assertEqual((r["name"], r["branch"]), ("web-feature-checkout", "feature/checkout"))
        p = lists.load("pat", self.ld).copy("web-feature-checkout")
        self.assertEqual((p.branch, p.label), ("feature/checkout", "Web app (feature/checkout)"))
        self.assertEqual(self.add()["name"], "web-2")                                   # another copy, same branch
        self.assertEqual(self.add(branch="feature/checkout")["name"], "web-feature-checkout-2")
        self.assertEqual(self.add(branch="hotfix", name="web-hot")["name"], "web-hot")   # a name of your own
        for bad in ("-x", "a..b", "a b", "x.lock", "x/", "a//b", "a@{1}"):
            with self.subTest(bad), self.assertRaises(self.p.Refused):
                self.add(branch=bad)

    def test_the_catalog_entrys_branch(self):
        # an entry whose copies start on main: a copy of it is api (not api-main), on main
        self.h.handle({"op": "catalog_add", "actor": "alice@example.com", "role": "admin", "repo": "other/app",
                       "label": "The app", "branch": "main"})
        r = self.add(repo="other/app")
        self.assertEqual((r["name"], r["branch"], r["label"]), ("App", "main", "The app"))
        r = self.add(repo="other/app", branch="dev")
        self.assertEqual((r["name"], r["branch"], r["label"]), ("App-dev", "dev", "The app (dev)"))

    def test_a_folder_already_there_isnt_taken(self):
        home = Path(self.d.name) / "home-pat"
        (home / "projects" / "web").mkdir(parents=True)              # something of theirs, not on the list
        self.assertEqual(self.add()["name"], "web-2")
        with self.assertRaisesRegex(self.p.Refused, "already have ~/projects/web"):
            self.add(name="web")

    def test_branches_mark_the_ones_already_projects(self):
        import json as _json
        self.add()
        # two pages, as gh --paginate prints them; out of date order on purpose
        pages = [{"defaultBranchRef": {"name": "main"}, "nodes": [
                     {"name": "main", "target": {"committedDate": "2026-12-01T10:00:00Z", "author": {"name": "Alice"}}}]},
                 {"defaultBranchRef": {"name": "main"}, "nodes": [
                     {"name": "feature/x", "target": {"committedDate": "2026-12-02T10:00:00Z", "author": {"name": "Bob"}}}]}]
        out = "\n".join(_json.dumps(p) for p in pages)
        with self.mock.patch.object(self.p, "as_user",
                                    return_value=self.sp.CompletedProcess([], 0, out, "")) as au:
            r = self.h.handle({"op": "branches", "login": "pat@example.com", "repo": "example-org/web"})
            self.assertEqual(au.call_args.args[0], "pat")
        self.assertEqual([b["name"] for b in r["branches"]], ["feature/x", "main"])   # newest first
        got = {b["name"]: (b["default"], b["project"]) for b in r["branches"]}
        self.assertEqual(got, {"feature/x": (False, ""), "main": (True, "web")})   # web = the default branch
        with self.assertRaises(self.p.Refused):
            self.h.handle({"op": "branches", "login": "pat@example.com", "repo": "x y"})

    def test_remove_only_what_isnt_cloned(self):
        self.add()
        self.add(branch="dev")
        home = Path(self.d.name) / "home-pat"
        (home / "projects" / "web" / ".git").mkdir(parents=True)
        run = lambda cmd, **kw: self.sp.CompletedProcess(cmd, 1, "", "")              # no clone running
        with self.mock.patch.object(self.p.subprocess, "run", side_effect=run):
            with self.assertRaisesRegex(self.p.Refused, "cloned copy stays"):
                self.h.handle({"op": "project_remove", "login": "pat@example.com", "name": "web"})
            with self.assertRaises(self.p.Refused):                                    # not on their list
                self.h.handle({"op": "project_remove", "login": "bob@example.com", "name": "web-dev"})
            self.h.handle({"op": "project_remove", "login": "pat@example.com", "name": "web-dev"})
        self.assertEqual(self.names("pat"), ["web"])
        self.assertTrue((home / "projects" / "web" / ".git").is_dir(), "nothing in their home is touched")

    def test_bad_input(self):
        for req in ({"repo": "nope"}, {"repo": "a/b; rm -rf ~"}, {"repo": "example-org/web", "name": "../x"},
                    {"repo": "example-org/web", "from": "x"},
                    {"repo": "O/not-in-catalog"}):
            with self.subTest(req), self.assertRaises(self.p.Refused):
                self.h.handle({"op": "project_add", "login": "pat@example.com", "from": "catalog", **req})
        with self.assertRaises(self.p.Refused):      # not on the user list
            self.h.handle({"op": "project_add", "login": "stranger@x.com", "from": "catalog", "repo": "example-org/web"})

    def test_repo_from(self):
        f = self.p.Helper.repo_from
        for text, want in (("O/web", "O/web"), ("https://github.com/O/web", "O/web"), ("github.com/O/web.git", "O/web"),
                           ("https://github.com/O/web/pull/3", "O/web"), ("git@github.com:O/my.site.git", "O/my.site"),
                           ("http://www.github.com/O/x.github.io", "O/x.github.io"), ("https://gitlab.com/O/web", ""),
                           ("O/web; rm", ""), ("../x", ""), ("https://github.com/O/..", "")):
            with self.subTest(text):
                self.assertEqual(f(text), want)

    def _clone(self, name, home):
        """Start a clone with systemd faked; returns the systemd-run command."""
        runs = []
        def fake_run(cmd, **kw):
            runs.append(cmd)
            rc = 1 if cmd[:2] == ["systemctl", "is-active"] else 0      # nothing running yet
            return self.sp.CompletedProcess(cmd, rc, "", "")
        with self.mock.patch("pwd.getpwnam") as gp, self.mock.patch.object(self.p.subprocess, "run", side_effect=fake_run):
            gp.return_value.pw_dir, gp.return_value.pw_uid, gp.return_value.pw_gid = str(home), 1002, 1002
            r = self.h.handle({"op": "clone", "login": "pat@example.com", "name": name})
        self.assertTrue(r["started"])
        return next(c for c in runs if c[0] == "systemd-run")

    def test_clone_runs_as_its_own_job_as_the_person(self):
        self.add()
        home = Path(self.d.name) / "home-pat"
        cmd = self._clone("web", home)
        self.assertIn("--uid=1002", cmd)
        self.assertIn("--unit=tinyguy-clone-pat_web.service", cmd)
        self.assertEqual(cmd[-4:], ["example-org/web", "web", "", ""])          # repo, name, branch, reference
        # systemd (root) opens nothing in their home: the script writes its own log, as them
        self.assertFalse(any(c.startswith("--property=Standard") for c in cmd))
        self.assertIn('exec >>"$HOME/projects/.cloning-$name.log" 2>&1', cmd[cmd.index("-c") + 1])
        (home / "projects").mkdir(parents=True, exist_ok=True)
        (home / "projects" / ".cloning-web.log").write_text("TINYGUY-PHASE Connecting to GitHub\n")
        with self.mock.patch("pwd.getpwnam") as gp, self.mock.patch.object(
                self.p.subprocess, "run", return_value=self.sp.CompletedProcess([], 0, "", "")):   # the job is running
            gp.return_value.pw_dir, gp.return_value.pw_uid = str(home), 1002
            inline_run_as.calls.clear()
            r = self.h.handle({"op": "copies", "login": "pat@example.com"})
        self.assertFalse(r["claude"])            # not logged in to Claude: no Remote Control yet
        self.assertIn("clone", r["copies"]["web"])   # its log, read as them
        self.assertTrue(inline_run_as.calls and all(u == "pat" for u, _ in inline_run_as.calls))
        with self.assertRaises(self.p.Refused):     # bob has no web on his list
            self.h.handle({"op": "clone", "login": "bob@example.com", "name": "web"})

    def test_second_copy_clones_from_the_first(self):
        self.add()
        self.add(branch="dev")
        home = Path(self.d.name) / "home-pat"
        (home / "projects" / "web" / ".git").mkdir(parents=True)
        cmd = self._clone("web-dev", home)
        self.assertEqual(cmd[-4:], ["example-org/web", "web-dev", "dev", "web"])

    def test_clone_progress_from_git_output(self):
        prog = self.p.Helper.clone_progress
        log = "TINYGUY-PHASE Connecting to GitHub\nCloning into '.cloning-web'...\n" \
              "remote: Counting objects: 100% (5/5)\rReceiving objects:  10% (1/9)\rReceiving objects:  42% (4/9)\r"
        self.assertEqual(prog(log), {"phase": "Receiving objects", "pct": 42})
        self.assertEqual(prog(log + "Resolving deltas:  7% (1/12)\r")["phase"], "Resolving deltas")
        self.assertTrue(prog(log + "TINYGUY-NOTE new branch x\nTINYGUY-DONE\n")["done"])
        f = prog(log + "fatal: could not read from remote\nTINYGUY-FAILED git clone failed\n")
        self.assertIn("git clone failed: fatal: could not read", f["failed"])

    def test_groups_are_each_persons_own(self):
        self.add()
        self.add(branch="dev")
        self.add("bob@example.com")
        g = self.h.handle({"op": "group_create", "login": "pat@example.com", "label": "Both webs", "projects": ["web", "web-dev"]})
        self.assertEqual(g["name"], "both-webs")
        self.assertEqual([w.name for w in lists.load("pat", self.ld).groups], ["both-webs"])
        self.assertEqual(lists.load("bob", self.ld).groups, (), "nobody else's list changes")
        renders = [a for u, a in self.calls if "tinyguy.render" in a]
        self.assertTrue(renders and all(u == "pat" for u, a in self.calls if "tinyguy.render" in a))
        with self.assertRaisesRegex(self.p.Refused, "two or more of your copies"):     # bob's web isn't pat's
            self.h.handle({"op": "group_create", "login": "bob@example.com", "label": "x", "projects": ["web", "web-dev"]})
        with self.assertRaisesRegex(self.p.Refused, "already in a group"):
            self.h.handle({"op": "group_create", "login": "pat@example.com", "label": "x", "projects": ["web", "web-dev"]})
        # a member out (one is enough), renamed, then ungrouped
        self.h.handle({"op": "group_update", "login": "pat@example.com", "name": "both-webs", "remove": "web-dev"})
        with self.assertRaisesRegex(self.p.Refused, "at least one"):
            self.h.handle({"op": "group_update", "login": "pat@example.com", "name": "both-webs", "remove": "web"})
        r = self.h.handle({"op": "group_update", "login": "pat@example.com", "name": "both-webs", "label": "Shop"})
        w = lists.load("pat", self.ld).group("shop")
        self.assertEqual((r["name"], w.formerly, [m.name for m in w.members]), ("shop", ("both-webs",), ["web"]))
        with self.assertRaises(self.p.Refused):        # a group needs to be theirs
            self.h.handle({"op": "group_remove", "login": "bob@example.com", "name": "shop"})
        self.h.handle({"op": "group_remove", "login": "pat@example.com", "name": "shop"})
        self.assertEqual(lists.load("pat", self.ld).groups, ())

    def test_remote_control_needs_a_copy_and_a_claude_login(self):
        self.add()
        home = Path(self.d.name) / "home-pat"
        with self.mock.patch("pwd.getpwnam") as gp:
            gp.return_value.pw_dir = str(home)
            gp.return_value.pw_uid = 1002
            with self.assertRaises(self.p.Refused):                     # no copy yet
                self.h.handle({"op": "rc", "login": "pat@example.com", "name": "web", "on": "on"})
            (home / "projects" / "web" / ".git").mkdir(parents=True)
            with self.assertRaises(self.p.Refused):                     # not logged in to Claude
                self.h.handle({"op": "rc", "login": "pat@example.com", "name": "web", "on": "on"})
            with self.assertRaises(self.p.Refused):                     # bad switch value
                self.h.handle({"op": "rc", "login": "pat@example.com", "name": "web", "on": "maybe"})
            (home / ".claude").mkdir()
            (home / ".claude" / ".credentials.json").write_text("{}")
            with self.mock.patch.object(self.h, "_linger"):
                self.h.handle({"op": "rc", "login": "pat@example.com", "name": "web", "on": "on"})
            # Claude Code turned off on the machine: Remote Control (Claude's) is refused
            import dataclasses
            c = self.h.config()
            off = dataclasses.replace(c, agents=dataclasses.replace(c.agents, claude=False))
            with self.mock.patch.object(self.h, "config", return_value=off), self.mock.patch.object(self.h, "_linger"):
                with self.assertRaisesRegex(self.p.Refused, "Claude Code isn't turned on"):
                    self.h.handle({"op": "rc", "login": "pat@example.com", "name": "web", "on": "on"})
                self.h.handle({"op": "rc", "login": "pat@example.com", "name": "web", "on": "off"})   # off still works
        switch = [a for u, a in self.calls if self.p.Helper.RC_SWITCH in a]
        self.assertEqual(switch[-2][-3:-1], ["web", "on"])
        self.assertEqual(switch[-1][-3:-1], ["web", "off"])
        self.assertTrue(switch[-1][-1].endswith("/bin/agent-window"), "only Claude's window restarts")
        self.assertTrue(all(u == "pat" for u, a in self.calls if self.p.Helper.RC_SWITCH in a), "their own systemd, as them")


from tinyguy import serve as srv  # noqa: E402


class ServeFileTests(unittest.TestCase):
    """Serving comes only from a repository's .tinyguy.toml (docs/REPO-CONFIG.md)."""

    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.root = Path(self.d.name)

    def tearDown(self):
        self.d.cleanup()

    def repo(self, files: dict) -> Path:
        r = self.root / f"r{len(list(self.root.iterdir()))}"
        for rel, text in files.items():
            f = r / rel
            f.parent.mkdir(parents=True, exist_ok=True)
            f.write_text(text)
        return r

    def x(self, files: dict) -> Path:
        r = self.repo(files)
        for f in r.rglob("*"):
            if f.name in ("up", "up.sh", "down", "down.sh", "migrate", "migrate.sh", "install", "install.sh", "composer") or f.parent.name in ("sh", "phinx"):
                f.chmod(0o755)
        return r

    def test_rule2_scripts_next_to_a_compose_file(self):          # a web app with docker/ scripts
        r = srv.detect(self.x({"docker/docker-compose.yml": "services: {}\n",
                               "docker/up": "#!/bin/bash\n./sh/pull\ndocker compose --project-name webdev up -d\n",
                               "docker/down": "#!/bin/bash\n",
                               "docker/sh/pull": "doppler secrets download --project web --config dev --no-file\n"}))
        self.assertEqual((r.kind, r.dir, r.up, r.down, r.project_name, r.doppler),
                         ("scripts", "docker", "./up", "./down", "webdev", ["web/dev"]))
        self.assertIn("rule 2", r.source)
        r = srv.detect(self.x({"docker-compose.yml": "services: {}\n",                  # a compose service with up.sh
                               "up.sh": "exec doppler run \\\n  --project a --config dev_local \\\n  -- docker compose up \"$@\" -d\n"}))
        self.assertEqual((r.kind, r.dir, r.up, r.down, r.doppler), ("scripts", ".", "./up.sh", "docker compose down", ["a/dev_local"]))

    def test_migrate_script_beside_up(self):
        r = srv.detect(self.x({"docker/docker-compose.yml": "services: {}\n", "docker/up": "#!/bin/bash\n",
                               "docker/down": "#!/bin/bash\n", "docker/migrate": "#!/bin/bash\n"}))
        self.assertEqual(r.migrate, "./migrate")
        r = srv.detect(self.x({"compose.yaml": "services: {}\n", "migrate.sh": "#!/bin/bash\n"}))
        self.assertEqual((r.kind, r.migrate), ("compose", "./migrate.sh"))
        r = srv.detect(self.x({"docker/docker-compose.yml": "services: {}\n", "docker/up": "#!/bin/bash\n",
                               "docker/phinx/migrate": "#!/bin/bash\n"}))            # not beside up: not found
        self.assertEqual(r.migrate, "")
        r = srv.detect(self.x({".tinyguy.toml": '[serve]\nkind = "compose"\ncompose_files = ["c.yml"]\nmigrate = "./phinx/migrate"\n'}))
        self.assertEqual(r.migrate, "./phinx/migrate")

    def test_install_script_beside_up(self):
        r = srv.detect(self.x({"docker/docker-compose.yml": "services: {}\n", "docker/up": "#!/bin/bash\n",
                               "docker/install": "#!/bin/bash\n./composer install\n"}))
        self.assertEqual((r.prepare, r.prepare_when), ("./install", "always"))
        r = srv.detect(self.x({"compose.yaml": "services: {}\n", "install.sh": "#!/bin/bash\n"}))
        self.assertEqual((r.kind, r.prepare), ("compose", "./install.sh"))
        self.assertEqual(srv.detect(self.x({"compose.yaml": "services: {}\n"})).prepare, "")

    def test_composer_project(self):
        base = {"docker/docker-compose.yml": "services: {}\n", "docker/up": "#!/bin/bash\n", "src/composer.json": "{}"}
        r = srv.detect(self.x({**base, "docker/composer": "#!/bin/bash\n"}))              # like web: its own wrapper
        self.assertEqual((r.prepare, r.prepare_when), ("./composer install --no-interaction", "missing:src/vendor"))
        r = srv.detect(self.x(base))                                                       # no wrapper: the official image
        self.assertIn('"$PWD/../src":/app', r.prepare)
        self.assertIn("composer:2 install", r.prepare)
        r = srv.detect(self.x({**base, "docker/install": "#!/bin/bash\n"}))               # an install script wins
        self.assertEqual(r.prepare, "./install")

    def test_rule3_compose_only(self):
        r = srv.detect(self.x({"compose.yaml": "services: {}\n"}))
        self.assertEqual((r.kind, r.up, r.down, r.compose_files), ("compose", "docker compose up -d", "docker compose down", ["compose.yaml"]))

    def test_rule4_dev_script(self):
        r = srv.detect(self.x({"src/package.json": json.dumps({"scripts": {"dev": "astro dev"}, "dependencies": {"astro": "5"}}),
                               "src/package-lock.json": "{}"}))
        self.assertEqual((r.kind, r.dir, r.prepare, r.prepare_when), ("command", "src", "npm ci", "missing:src/node_modules"))
        self.assertEqual(r.command, "npm run dev -- --port $PORT --host 127.0.0.1")
        r = srv.detect(self.x({"package.json": json.dumps({"scripts": {"dev": "next dev"}, "dependencies": {"next": "15"}}),
                               "pnpm-lock.yaml": ""}))
        self.assertEqual((r.prepare, r.command), ("pnpm install --frozen-lockfile", "pnpm run dev -p $PORT -H 127.0.0.1"))

    def test_rule5_nothing_to_run(self):
        for files in ({"package.json": json.dumps({"scripts": {"start": "expo start"}})},     # like mobile-app-react
                      {"README.md": "hi"}, {"src/main.go": "package main"}):
            r = srv.detect(self.x(files))
            self.assertEqual(r.kind, "none")
            self.assertIn("rule 5", r.source)

    def test_the_file_wins_over_the_rules(self):
        r = srv.detect(self.x({"docker-compose.yml": "services: {}\n",
                               ".tinyguy.toml": '[serve]\nkind = "command"\ncommand = "make dev"\n'}))
        self.assertEqual((r.kind, r.source), ("command", ".tinyguy.toml"))

    def test_site_service_rule(self):
        svc = {"api": {"container": "", "targets": [8080]}, "edge": {"container": "", "targets": [80]},
               "db": {"container": "", "targets": [5432]}, "worker": {"container": "", "targets": []}}
        self.assertEqual(srv.site_service(svc), "edge")                       # publishes 80
        del svc["edge"]
        self.assertEqual(srv.site_service(svc), "api")                        # first by name that publishes
        self.assertEqual(srv.site_service(svc, "db"), "db")                   # the file's choice
        self.assertEqual(srv.site_service({"w": {"container": "", "targets": []}}), "")

    def test_scripts_kind(self):                 # the scripts example from the spec
        r = srv.detect(self.repo({".tinyguy.toml": '[serve]\nkind = "scripts"\ndir = "docker"\nup = "./up"\ndown = "./down"\n'
                                  'compose_files = ["docker/docker-compose.yml"]\nproject_name = "webdev"\n'
                                  'site_service = "web"\nneeds = ["docker"]\ndoppler = ["web/dev"]\n'}))
        self.assertEqual((r.kind, r.dir, r.up, r.down, r.site_service, r.project_name),
                         ("scripts", "docker", "./up", "./down", "web", "webdev"))
        self.assertEqual(r.needs, ["docker", "doppler"])          # doppler implies the need
        self.assertEqual(r.doppler, ["web/dev"])

    def test_command_kind_and_defaults(self):
        r = srv.detect(self.repo({".tinyguy.toml": '[serve]\nkind = "command"\ndir = "src"\nprepare = "npm ci"\n'
                                  'command = "npm run dev -- --port $PORT"\nproxy_host = true\n'}))
        self.assertEqual((r.kind, r.prepare_when, r.proxy_host), ("command", "always", True))
        r = srv.detect(self.repo({".tinyguy.toml": '[serve]\nkind = "compose"\ncompose_files = ["c.yml"]\nsite_service = "nginx"\n'}))
        self.assertEqual((r.up, r.down), ("docker compose up -d", "docker compose down"))

    def test_mistakes_are_refused_not_guessed(self):
        bad = {
            "unknown key": 'kind = "command"\ncommand = "x"\ncomand = "typo"\n',
            "scripts without up": 'down = "./down"\ncompose_files = ["c.yml"]\n',
            "no compose file": 'up = "./up"\n',
            "bad health": 'command = "x"\nhealth = "health"\n',
            "bad kind": 'kind = "magic"\n',
            "command without command": 'kind = "command"\n',
            "outside path": 'kind = "compose"\ncompose_files = ["../c.yml"]\nsite_service = "w"\n',
            "absolute dir": 'kind = "command"\ncommand = "x"\ndir = "/etc"\n',
            "wrong type": 'kind = "command"\ncommand = "x"\nproxy_host = "yes"\n',
            "bad need": 'kind = "command"\ncommand = "x"\nneeds = ["magic"]\n',
            "bad doppler": 'kind = "command"\ncommand = "x"\ndoppler = ["nope"]\n',
            "bad prepare_when": 'kind = "command"\ncommand = "x"\nprepare = "y"\nprepare_when = "sometimes"\n',
        }
        for name, body in bad.items():
            with self.subTest(name):
                r = srv.detect(self.repo({".tinyguy.toml": "[serve]\n" + body}))
                self.assertEqual(r.kind, "none")
                self.assertTrue(r.source.startswith(".tinyguy.toml:"), r.source)
        self.assertEqual(srv.detect(self.repo({".tinyguy.toml": "[other]\n"})).kind, "none")
        self.assertIn("doesn't parse", srv.detect(self.repo({".tinyguy.toml": "[serve\n"})).source)

    def test_worked_out(self):                   # what a short file leaves to the Tiny Guy
        r = srv.detect(self.repo({".tinyguy.toml": '[serve]\nup = "./up.sh"\ndown = "./down.sh"\nprepare = "./build"\n'
                                  'doppler = ["a/dev"]\nhealth = "/api/health"\n\n[links]\n"/api/docs/" = "API docs"\n'
                                  '"/admin/" = "Admin"\n', "docker-compose.yml": "services: {}\n"}))
        self.assertEqual((r.kind, r.compose_files, r.prepare_when, r.health), ("scripts", ["docker-compose.yml"], "always", "/api/health"))
        self.assertEqual(r.needs, ["docker", "doppler"])
        self.assertEqual(r.links, [["/api/docs/", "API docs"], ["/admin/", "Admin"]])     # in the file's order
        r = srv.detect(self.repo({".tinyguy.toml": '[serve]\ncommand = "npm run dev"\nprepare = "npm ci"\n',
                                  "package.json": "{}"}))
        self.assertEqual((r.kind, r.needs, r.prepare_when), ("command", ["node"], "missing:node_modules"))
        r = srv.detect(self.repo({".tinyguy.toml": '[serve]\nsite_service = "web"\n', "compose.yaml": "services: {}\n"}))
        self.assertEqual((r.kind, r.up, r.compose_files), ("compose", "docker compose up -d", ["compose.yaml"]))
        shown = r.to_toml()
        self.assertNotIn("kind", shown)
        self.assertNotIn("compose_files", shown)                  # found, so not written
        self.assertIn('health = "/"', shown)                      # standard: always offered
        # links work without [serve] too (the rules decide how it's served)
        r = srv.detect(self.repo({".tinyguy.toml": '[links]\n"/docs" = "Docs"\n', "docker-compose.yml": "services: {}\n"}))
        self.assertEqual((r.kind, r.links), ("compose", [["/docs", "Docs"]]))
        # a [serve] with only health / notes: the rules still decide how it runs
        r = srv.detect(self.repo({".tinyguy.toml": '[serve]\nhealth = "/healthz"\nnotes = ["hi"]\n', "compose.yml": "services: {}\n"}))
        self.assertEqual((r.kind, r.source, r.health, r.notes), ("compose", "rule 3: compose.yml", "/healthz", ["hi"]))
        self.assertEqual(srv.detect(self.repo({".tinyguy.toml": '[serve]\nhealth = "nope"\n', "compose.yml": "x"})).kind, "none")
        for bad in ('[links]\n"docs" = "x"\n', '[links]\n"/x" = ""\n', '[links]\n"/x" = 3\n'):
            self.assertEqual(srv.detect(self.repo({".tinyguy.toml": bad})).kind, "none", bad)

    def test_site_health(self):
        import http.server, threading
        from tinyguy import provision
        class H(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_response({"/ok": 200, "/missing": 404}.get(self.path, 500)); self.end_headers()
            def log_message(self, *a): pass
        srv_ = http.server.HTTPServer(("127.0.0.1", 0), H)
        threading.Thread(target=srv_.serve_forever, daemon=True).start()
        port = srv_.server_address[1]
        try:
            self.assertEqual(provision.site_health(port, "/ok"), "ok")
            self.assertEqual(provision.site_health(port, "/missing"), "bad")   # a health path must answer 2xx/3xx
            self.assertEqual(provision.site_health(port, ""), "bad")           # "/" here answers 500
        finally:
            srv_.shutdown()
        self.assertEqual(provision.site_health(1, "/"), "bad")                 # nothing listening

    def test_shown_file_round_trips(self):
        r = srv.detect(self.repo({".tinyguy.toml": '[serve]\nkind = "command"\ncommand = "make dev PORT=$PORT"\n'}))
        again = srv.detect(self.repo({".tinyguy.toml": r.to_toml()}))
        self.assertEqual((again.kind, again.command), (r.kind, r.command))

    def test_ports_and_override(self):
        services = {"web": {"container": "nginx", "targets": [80]}, "db_app": {"container": "dbapp", "targets": [3306]},
                    "php": {"container": "php", "targets": []}}
        site = srv.site_service(services, "web")
        self.assertEqual(site, "web")
        self.assertEqual(srv.site_service(services, "nope"), "")   # the file's name, or nothing
        plan = srv.port_plan(services, site, 20000)
        self.assertEqual(plan, [("web", 80, 20000), ("db_app", 3306, 20001)])
        y = srv.override_yaml(plan)
        self.assertIn('ports: !override\n      - "127.0.0.1:20000:80"', y)
        self.assertNotIn("php", y)
        y = srv.override_yaml(plan, services)                        # container names reset, php too
        self.assertIn('  php:\n    container_name: !reset null\n', y)
        self.assertIn('  web:\n    container_name: !reset null\n    ports: !override\n      - "127.0.0.1:20000:80"', y)

    def test_site_names_fit_dns(self):
        self.assertEqual(srv.host_label("web", "alice"), "web-alice")
        long = srv.host_label("web-PROJ-116-remove-old-card-payment-form-registration-code-path", "alice")
        self.assertLessEqual(len(long), 63)
        self.assertTrue(long.endswith("-alice") and long.startswith("web-proj-116"))
        self.assertNotEqual(long, srv.host_label("web-PROJ-116-remove-old-card-payment-form-registration-code-path-2", "alice"))


class CopyComposeProjectTests(unittest.TestCase):
    """Two copies of one repository on one Docker: their own container names and project names."""

    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.home = Path(self.d.name)

    def tearDown(self):
        self.d.cleanup()

    def copy(self, name: str, files: dict) -> Path:
        c = self.home / "projects" / name
        for rel, text in files.items():
            f = c / rel
            f.parent.mkdir(parents=True, exist_ok=True)
            f.write_text(text)
            if f.name in ("up", "up.sh", "down", "down.sh"):
                f.chmod(0o755)
        srv.state_dir(self.home, name).mkdir(parents=True, exist_ok=True)
        return c

    def test_override_resets_every_container_name(self):
        services = {"web": {"container": "web-nginx", "targets": [80]}, "php": {"container": "web-php", "targets": []},
                    "db": {"container": "", "targets": [3306]}, "cron": {"container": "", "targets": []}}
        plan = srv.port_plan(services, "web", 20000)
        y = srv.override_yaml(plan, services)
        self.assertIn('  web:\n    container_name: !reset null\n    ports: !override\n      - "127.0.0.1:20000:80"\n', y)
        self.assertIn('  php:\n    container_name: !reset null\n', y)       # publishes no port: listed for the name
        self.assertIn('  db:\n    ports: !override\n      - "127.0.0.1:20001:3306"\n', y)
        self.assertNotIn("cron", y)                                           # no name, no port: not listed
        self.assertEqual(y.count("container_name"), 2)
        shared = srv.override_yaml(plan, services, reset_names=False)         # a project name every copy shares
        self.assertNotIn("container_name", shared)
        self.assertNotIn("php", shared)

    @unittest.skipUnless(shutil.which("docker") and subprocess.run(["docker", "compose", "version"], capture_output=True).returncode == 0,
                         "needs docker compose")
    def test_compose_reads_the_override(self):
        c = self.copy("web", {"docker/compose.yml": "services:\n  web:\n    image: nginx\n    container_name: web-nginx\n"
                                                   "    ports: [\"8080:80\"]\n  php:\n    image: php\n    container_name: web-php\n"})
        services = {"web": {"container": "web-nginx", "targets": [80]}, "php": {"container": "web-php", "targets": []}}
        ov = self.home / "ov.yml"
        ov.write_text(srv.override_yaml(srv.port_plan(services, "web", 20000), services))
        out = subprocess.run(["docker", "compose", "-f", str(c / "docker/compose.yml"), "-f", str(ov), "config", "--format", "json"],
                             capture_output=True, text=True, env={**os.environ, "COMPOSE_PROJECT_NAME": "web-proj-1"})
        self.assertEqual(out.returncode, 0, out.stderr)
        data = json.loads(out.stdout)
        self.assertEqual(data["name"], "web-proj-1")
        self.assertNotIn("container_name", data["services"]["web"])
        self.assertNotIn("container_name", data["services"]["php"])
        self.assertEqual([(p["host_ip"], str(p["published"]), p["target"]) for p in data["services"]["web"]["ports"]],
                         [("127.0.0.1", "20000", 80)])

    def test_each_copy_its_own_project_name(self):
        files = {"docker/docker-compose.yml": "services: {}\n"}
        a, b = self.copy("web", files), self.copy("web-PROJ-116", files)
        ra, rb = srv.detect(a), srv.detect(b)
        self.assertEqual(srv.project_name(self.home, "web", a, ra), ("web", ""))
        self.assertEqual(srv.project_name(self.home, "web-PROJ-116", b, rb), ("web-proj-116", ""))
        self.assertEqual(srv.copy_project("_My.Copy-2"), "mycopy-2")          # compose's form
        self.assertEqual(srv.copy_project("..."), "copy")

    def test_compose_env_carries_the_copys_project(self):
        c = self.copy("web-b", {"compose.yaml": "services: {}\n"})
        (srv.state_dir(self.home, "web-b") / "ports.env").write_text("PORT=20010\n")
        from unittest import mock
        with mock.patch.object(srv, "started_here", return_value=set()):
            env = srv.compose_env(self.home, "web-b", c, srv.detect(c))
        self.assertEqual(env["COMPOSE_PROJECT_NAME"], "web-b")

    def test_an_earlier_releases_stack_keeps_its_name(self):
        """A copy started before each copy had its own project: Stop finds its containers by the
        copy's override file, stops them under that name, and the copy keeps the name."""
        from unittest import mock
        c = self.copy("web", {"docker/docker-compose.yml": "services: {}\n"})
        ov = srv.state_dir(self.home, "web") / "compose.override.yml"
        ov.write_text("services: {}\n")
        other = srv.state_dir(self.home, "web-b") / "compose.override.yml"
        ps = (f"docker\t{c}/docker/docker-compose.yml,{ov}\n"                     # this copy's
              f"docker\t{c}/docker/docker-compose.yml,{ov}\n"
              f"webb\t/x/compose.yml,{other}\n"                                    # another copy's
              f"tg-test\t/elsewhere/compose.yml\n")
        calls = []

        def run(cmd, **kw):
            calls.append((cmd, kw.get("env", {}).get("COMPOSE_PROJECT_NAME")))
            return subprocess.CompletedProcess(cmd, 0, ps if cmd[:2] == ["docker", "ps"] else "", "")

        import contextlib, io
        with mock.patch.object(srv.subprocess, "run", side_effect=run), mock.patch.object(srv.Path, "home", return_value=self.home), \
                contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(srv.started_here(self.home, "web", {}), {"docker"})
            self.assertEqual(srv.stop("web"), 0)
        down = [x for x in calls if x[0][:2] == ["bash", "-lc"]]
        self.assertEqual(down, [(["bash", "-lc", "docker compose down"], "docker")])
        self.assertEqual((srv.state_dir(self.home, "web") / srv.PROJECT_FILE).read_text(), "docker\n")
        self.assertEqual(srv.project_name(self.home, "web", c, srv.detect(c)), ("docker", ""))   # kept, no Docker needed
        self.assertFalse([x for x in calls if "--project-name" in x[0]])     # nothing else of this copy's to remove

    def test_other_stacks_of_the_copy_are_removed(self):
        from unittest import mock
        c = self.copy("web", {"compose.yaml": "services: {}\n"})
        ov = srv.state_dir(self.home, "web") / "compose.override.yml"
        ps = f"web\t{c}/compose.yaml,{ov}\nold\t{c}/compose.yaml,{ov}\n"
        calls = []

        def run(cmd, **kw):
            calls.append(cmd)
            return subprocess.CompletedProcess(cmd, 0, ps if cmd[:2] == ["docker", "ps"] else "", "")

        import contextlib, io
        with mock.patch.object(srv.subprocess, "run", side_effect=run), contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(srv.project_name(self.home, "web", c, srv.detect(c), {}), ("web", ""))   # its own is there
            srv._down_others(self.home, "web", "web", {}, c)
        self.assertIn(["docker", "compose", "--project-name", "old", "--profile", "*", "down"], calls)
        self.assertFalse([x for x in calls if x[:4] == ["docker", "compose", "--project-name", "web"]])

    def test_compose_profiles_reach_every_command_and_stop_takes_every_profile(self):
        """A copy's COMPOSE_PROFILES option: up, migrate and the logs start and follow those
        profiles' services; Stop runs down with every profile (COMPOSE_PROFILES=*)."""
        import contextlib, io
        from unittest import mock
        services = {"web": {"container": "", "targets": [80]}, "search": {"container": "", "targets": [9200]}}
        c = self.copy("shop", {"compose.yaml": "services: {}\n",
                               ".tinyguy.toml": '[serve]\nmigrate = "./migrate"\n'
                                                '[options.COMPOSE_PROFILES]\nchoices = ["", "search"]\ndefault = ""\n'})
        (srv.state_dir(self.home, "shop") / "options.env").write_text("COMPOSE_PROFILES=search\n")
        said, calls, logs = self.start("shop", services)
        self.assertEqual(logs["COMPOSE_PROFILES"], "search")
        envs = []

        def run(cmd, **kw):
            envs.append((cmd, dict(kw.get("env") or {})))
            return subprocess.CompletedProcess(cmd, 0, "", "")

        with mock.patch.object(srv.subprocess, "run", side_effect=run), mock.patch.object(srv.Path, "home", return_value=self.home), \
                contextlib.redirect_stdout(io.StringIO()):
            srv.migrate("shop")
            srv.stop("shop")
        by = {cmd[-1]: env for cmd, env in envs if cmd[:2] == ["bash", "-lc"]}
        self.assertEqual(by["./migrate"]["COMPOSE_PROFILES"], "search")
        self.assertEqual(by["docker compose down"]["COMPOSE_PROFILES"], "*")
        self.assertEqual(srv.copy_env(self.home, "shop")["COMPOSE_PROFILES"], "search")      # the copy's Claude too

    @unittest.skipUnless(shutil.which("docker") and subprocess.run(["docker", "info"], capture_output=True).returncode == 0,
                         "needs a running Docker")
    def test_down_with_every_profile_stops_a_profiles_service(self):
        """On a real Docker: `down` without the profile leaves its service running, and
        COMPOSE_PROFILES=* (what Stop uses) stops it."""
        c = self.copy("prof", {"compose.yaml": "services:\n  web:\n    image: busybox:latest\n    command: sleep 300\n"
                                               "  search:\n    image: busybox:latest\n    command: sleep 300\n"
                                               "    profiles: [search]\n"})
        project = "tgtest-profiles-" + str(os.getpid())
        env = {**os.environ, "COMPOSE_PROJECT_NAME": project}
        if subprocess.run(["docker", "image", "inspect", "busybox:latest"], capture_output=True).returncode and \
                subprocess.run(["docker", "pull", "-q", "busybox:latest"], capture_output=True).returncode:
            self.skipTest("no busybox image")

        def running() -> set:
            out = subprocess.run(["docker", "ps", "-a", "--filter", f"label=com.docker.compose.project={project}",
                                  "--format", '{{.Label "com.docker.compose.service"}}'], capture_output=True, text=True).stdout
            return set(out.split())

        try:
            up = subprocess.run(["docker", "compose", "up", "-d"], cwd=c, capture_output=True, text=True,
                                env={**env, "COMPOSE_PROFILES": "search"})
            self.assertEqual(up.returncode, 0, up.stderr)
            self.assertEqual(running(), {"web", "search"})
            subprocess.run(["docker", "compose", "down"], cwd=c, capture_output=True, env=env)
            self.assertEqual(running(), {"search"})
            subprocess.run(["docker", "compose", "up", "-d"], cwd=c, capture_output=True, env={**env, "COMPOSE_PROFILES": "search"})
            subprocess.run(["docker", "compose", "down"], cwd=c, capture_output=True, env={**env, "COMPOSE_PROFILES": "*"})
            self.assertEqual(running(), set())
        finally:
            subprocess.run(["docker", "compose", "--profile", "*", "down"], cwd=c, capture_output=True, env=env)

    def start(self, name: str, services: dict) -> tuple[str, list, dict]:
        """srv.start with Docker left out: (what it said, the commands it ran, the logs' env)."""
        import contextlib, io
        from unittest import mock
        (srv.state_dir(self.home, name) / "ports.env").write_text("PORT=20000\nPORT_1=20001\n")
        calls, logs = [], {}

        def run(cmd, **kw):
            calls.append((cmd, (kw.get("env") or {}).get("COMPOSE_PROJECT_NAME")))
            return subprocess.CompletedProcess(cmd, 0, "", "")

        def execvpe(prog, argv, env):
            logs.update(env)
            raise SystemExit(0)

        out = io.StringIO()
        with mock.patch.object(srv.subprocess, "run", side_effect=run), \
                mock.patch.object(srv.Path, "home", return_value=self.home), \
                mock.patch.object(srv, "_check_needs"), mock.patch.object(srv, "grant_containers", return_value=False), \
                mock.patch.object(srv, "compose_services", return_value={"services": services, "external_networks": []}), \
                mock.patch.object(srv.os, "chdir"), mock.patch.object(srv.os, "execvpe", side_effect=execvpe), \
                mock.patch.dict(os.environ, {"USER": "pat"}), contextlib.redirect_stdout(out):
            with self.assertRaises(SystemExit):
                srv.start(name)
        return out.getvalue(), calls, logs

    def test_start_uses_the_copys_project(self):
        services = {"web": {"container": "web-nginx", "targets": [80]}, "php": {"container": "web-php", "targets": []}}
        self.copy("web-b", {"docker/docker-compose.yml": "services: {}\n", "docker/up": "#!/bin/bash\ndocker compose up -d\n"})
        said, calls, logs = self.start("web-b", services)
        self.assertIn("compose project web-b (this copy's own)", said)
        self.assertIn("container_name reset", said)
        self.assertIn((["bash", "-lc", "./up"], "web-b"), calls)
        self.assertEqual(logs["COMPOSE_PROJECT_NAME"], "web-b")                # the logs follow the same project
        ov = (srv.state_dir(self.home, "web-b") / "compose.override.yml").read_text()
        self.assertEqual(ov.count("container_name: !reset null"), 2)

    def test_start_says_when_a_script_sets_the_name(self):
        services = {"web": {"container": "web-nginx", "targets": [80]}}
        self.copy("web-c", {"docker/docker-compose.yml": "services: {}\n",
                            "docker/up": "#!/bin/bash\ndocker compose --project-name webdev up -d\n"})
        said, calls, logs = self.start("web-c", services)
        self.assertIn("tinyguy: warning: Every copy of this repository uses the compose project name webdev (set in docker/up)", said)
        self.assertEqual(logs["COMPOSE_PROJECT_NAME"], "webdev")               # so the logs find its containers
        self.assertNotIn("container_name", (srv.state_dir(self.home, "web-c") / "compose.override.yml").read_text())

    def test_hard_coded_project_names_are_found(self):
        found = {
            "docker compose --project-name webdev up -d": "webdev",
            "docker compose --project-name=webdev up -d": "webdev",
            "docker compose -f docker-compose.yml -p webdev up -d": "webdev",
            "docker compose -pwebdev up -d": "webdev",
            "/usr/bin/docker-compose -p webdev up -d": "webdev",
            "exec doppler run --project a --config dev -- \\\n  docker compose --project-name web_dev up -d": "web_dev",
            "COMPOSE_PROJECT_NAME=webdev docker compose up -d": "webdev",
            "export COMPOSE_PROJECT_NAME='webdev'": "webdev",
            "docker compose --profile x --env-file .env -p 'webdev' up": "webdev",
        }
        for text, name in found.items():
            with self.subTest(text):
                self.assertEqual(srv.script_project(text), name)
        not_fixed = (
            "docker compose up -d",
            "docker compose run -p 8080:80 web",                      # publishes a port
            "docker run -p 8080:80 nginx",
            "doppler secrets download -p web -c dev",
            'docker compose -p "${COMPOSE_PROJECT_NAME:-webdev}" up -d',  # a variable: each copy's
            "docker compose -p $PROJECT up -d",
            "COMPOSE_PROJECT_NAME=${COMPOSE_PROJECT_NAME:-webdev}",
            "# docker compose -p webdev up -d",
            "ssh -p 22 host 'docker compose up'",
        )
        for text in not_fixed:
            with self.subTest(text):
                self.assertEqual(srv.script_project(text), "")

    def test_a_shared_name_is_used_and_warned_about(self):
        from unittest import mock
        compose = {"docker/docker-compose.yml": "services: {}\n"}
        c = self.copy("web", {**compose, "docker/up": "#!/bin/bash\ndocker compose -p webdev up -d\n"})
        r = srv.detect(c)
        self.assertEqual(r.project_name, "webdev")                           # rule 2 reads -p too
        self.assertEqual(srv.project_name(self.home, "web", c, r), ("webdev", "docker/up"))
        c = self.copy("web2", {**compose, "docker/up": "#!/bin/bash\ndocker compose up -d\n",
                               "docker/down": "#!/bin/bash\ndocker compose --project-name webdev down\n"})
        self.assertEqual(srv.fixed_project(c, srv.detect(c)), ("webdev", "docker/down"))
        c = self.copy("api", {"compose.yaml": "services: {}\n",
                              ".tinyguy.toml": '[serve]\nup = "docker compose -p api up -d"\n'})
        self.assertEqual(srv.fixed_project(c, srv.detect(c)), ("api", "the up command, docker compose -p api up -d"))
        # a file's project_name is accepted and not used: the copy's own name, said on the gear
        c = self.copy("shop", {"compose.yaml": "services: {}\n", ".tinyguy.toml": '[serve]\nproject_name = "shop"\n'})
        r = srv.detect(c)
        self.assertEqual((r.error, r.project_name), ("", "shop"))
        self.assertEqual(srv.fixed_project(c, r), ("", ""))
        self.assertEqual(srv.project_name(self.home, "shop-2", c, r), ("shop-2", ""))
        self.assertNotIn("project_name", r.to_toml())
        with mock.patch.object(srv, "compose_services", return_value={}), mock.patch.object(srv.Path, "home", return_value=self.home):
            d = srv.describe(c)
        self.assertEqual((d["project_name_unused"], d["compose_project"]["name"]), (True, "shop"))
        # a script's hard-coded name still wins over it, and is warned about
        c = self.copy("shop3", {"compose.yaml": "services: {}\n", "up.sh": "docker compose -p shopdev up -d\n",
                                ".tinyguy.toml": '[serve]\nup = "./up.sh"\nproject_name = "shop"\n'})
        self.assertEqual(srv.fixed_project(c, srv.detect(c)), ("shopdev", "up.sh"))
        c = self.copy("plain", {"compose.yaml": "services: {}\n"})
        with mock.patch.object(srv, "compose_services", return_value={}), mock.patch.object(srv.Path, "home", return_value=self.home):
            self.assertFalse(srv.describe(c)["project_name_unused"])
        c = self.copy("site", {"compose.yaml": "services: {}\n", "up.sh": 'docker compose -p "${COMPOSE_PROJECT_NAME:-x}" up -d\n'})
        self.assertEqual(srv.fixed_project(c, srv.detect(c)), ("", ""))
        # the gear: the name, where it's set, and the warning; container names stay as they are
        c = self.copy("web3", {**compose, "docker/up": "#!/bin/bash\ndocker compose -p webdev up -d\n"})
        svc = {"services": {"php": {"container": "web-php", "targets": [80]}}, "external_networks": []}
        with mock.patch.object(srv, "compose_services", return_value=svc), mock.patch.object(srv.Path, "home", return_value=self.home):
            d = srv.describe(c)
        self.assertEqual((d["compose_project"]["name"], d["compose_project"]["shared"]), ("webdev", "docker/up"))
        self.assertIn("Every copy of this repository uses the compose project name webdev (set in docker/up)",
                      d["compose_project"]["warning"])
        self.assertEqual(d["container_names"], {})
        c = self.copy("web4", compose)
        with mock.patch.object(srv, "compose_services", return_value=svc), mock.patch.object(srv.Path, "home", return_value=self.home):
            d = srv.describe(c)
        self.assertEqual(d["compose_project"], {"name": "web4", "shared": "", "warning": ""})
        self.assertEqual(d["container_names"], {"php": "web-php"})


class Exec(Exception):
    """os.execvpe in the tests: the process would become another program here."""


class SeedTests(unittest.TestCase):
    """seed, reset and [seed_files] (docs/REPO-CONFIG.md, Seed data): the runner's side."""

    FILE = ('[serve]\nup = "./up"\nmigrate = "./migrate"\nseed = "./seed"\nreset = "./reset"\n\n'
            '[seed_files]\n"accounts.sql.gz" = "Anonymized accounts"\n')

    def setUp(self):
        from unittest import mock
        self.d = tempfile.TemporaryDirectory()
        self.home = Path(self.d.name) / "home"
        self.seed_root = Path(self.d.name) / "seed"
        p = mock.patch.object(srv, "SEED_ROOT", self.seed_root)
        p.start()
        self.addCleanup(p.stop)

    def tearDown(self):
        self.d.cleanup()

    def copy(self, name: str, toml: str, files: dict | None = None) -> Path:
        c = self.home / "projects" / name
        for rel, text in {"compose.yaml": "services: {}\n", ".tinyguy.toml": toml,
                          ".git/config": '[remote "origin"]\n\turl = https://github.com/Acme/Shop.git\n', **(files or {})}.items():
            f = c / rel
            f.parent.mkdir(parents=True, exist_ok=True)
            f.write_text(text)
        sd = srv.state_dir(self.home, name)
        sd.mkdir(parents=True, exist_ok=True)
        (sd / "ports.env").write_text("PORT=20000\n")
        return c

    def upload(self, name: str = "accounts.sql.gz") -> None:
        d = self.seed_root / "acme__shop"
        d.mkdir(parents=True, exist_ok=True)
        (d / name).write_text("data")

    def run_it(self, fn, *args, fail: str = "") -> tuple[str, list, dict, object]:
        """fn(*args) with Docker and the commands left out: (what it said, the commands it ran
        (bash -lc ...), the environment of the logs or the command, the SystemExit's code or None)."""
        import contextlib, io
        from unittest import mock
        calls, final = [], {}

        def run(cmd, **kw):
            if cmd[:2] == ["bash", "-lc"]:
                calls.append(cmd[2])
                final.update(kw.get("env") or {})
            return subprocess.CompletedProcess(cmd, 1 if cmd[-1] == fail else 0, "", "")

        def execvpe(prog, argv, env):
            final.clear()
            final.update(env)
            raise Exec()

        out, code = io.StringIO(), None
        services = {"services": {"web": {"container": "", "targets": [80]}}, "external_networks": []}
        with mock.patch.object(srv.subprocess, "run", side_effect=run), \
                mock.patch.object(srv.Path, "home", return_value=self.home), \
                mock.patch.object(srv, "_check_needs"), mock.patch.object(srv, "grant_containers", return_value=False), \
                mock.patch.object(srv, "compose_services", return_value=services), \
                mock.patch.object(srv, "started_here", return_value=set()), \
                mock.patch.object(srv.os, "chdir"), mock.patch.object(srv.os, "execvpe", side_effect=execvpe), \
                mock.patch.dict(os.environ, {"USER": "pat"}), contextlib.redirect_stdout(out):
            try:
                fn(*args)
            except SystemExit as e:
                code = e.code
            except Exec:                       # the process became the logs or the command
                pass
        return out.getvalue(), calls, final, code

    def state(self, name: str) -> str:
        return (srv.state_dir(self.home, name) / srv.START_STATE).read_text().strip()

    def test_a_missing_seed_file_fails_the_start_before_anything_runs(self):
        self.copy("shop", self.FILE)
        said, calls, _, code = self.run_it(srv.start, "shop")
        self.assertEqual(code, "seed files missing: accounts.sql.gz (Anonymized accounts). An admin uploads them on "
                               "the Settings page (Machine, Seed files).")
        self.assertEqual(calls, [])
        self.assertFalse(srv.seeded(self.home, "shop"))
        self.assertTrue(self.state("shop").startswith("failed seed files missing: accounts.sql.gz"))

    def test_seed_runs_after_migrate_once(self):
        self.copy("shop", self.FILE)
        self.upload()
        said, calls, env, code = self.run_it(srv.start, "shop")
        self.assertEqual(calls, ["./up", "./migrate", "./seed"])
        self.assertEqual(env["SEED_DIR"], str(self.seed_root / "acme__shop"))
        self.assertTrue(srv.seeded(self.home, "shop"))
        self.assertEqual(self.state("shop"), "ready")
        (self.seed_root / "acme__shop" / "accounts.sql.gz").unlink()     # a seeded copy doesn't need the files
        said, calls, env, code = self.run_it(srv.start, "shop")
        self.assertEqual(calls, ["./up", "./migrate"])
        self.assertEqual(self.state("shop"), "ready")

    def test_seed_runs_after_up_without_migrate(self):
        self.copy("shop", '[serve]\nup = "./up"\nseed = "./seed"\n')
        _, calls, env, _ = self.run_it(srv.start, "shop")
        self.assertEqual(calls, ["./up", "./seed"])
        self.assertNotIn("SEED_DIR", env)                  # only with [seed_files]

    def test_a_failing_seed_fails_the_start_without_a_marker(self):
        self.copy("shop", self.FILE)
        self.upload()
        _, calls, _, code = self.run_it(srv.start, "shop", fail="./seed")
        self.assertIn("`./seed` failed (exit 1)", code)
        self.assertFalse(srv.seeded(self.home, "shop"))
        _, calls, _, _ = self.run_it(srv.start, "shop")
        self.assertEqual(calls, ["./up", "./migrate", "./seed"])             # the next start runs it again
        self.assertTrue(srv.seeded(self.home, "shop"))

    def test_without_a_seed_command_the_first_start_sets_the_marker(self):
        self.copy("shop", '[seed_files]\n"accounts.sql.gz" = "Anonymized accounts"\n')     # a database image loads them
        self.upload()
        _, calls, env, _ = self.run_it(srv.start, "shop")
        self.assertEqual(calls, ["docker compose up -d"])
        self.assertTrue(srv.seeded(self.home, "shop"))
        self.assertTrue((srv.state_dir(self.home, "shop") / srv.SEED_MARKER).read_text().startswith("start "))

    def test_a_dev_server_seeds_before_its_command(self):
        self.copy("site", '[serve]\ncommand = "npm run dev"\nseed = "npm run seed"\n')
        _, calls, env, _ = self.run_it(srv.start, "site")
        self.assertEqual(calls, ["npm run seed"])
        self.assertTrue(srv.seeded(self.home, "site"))

    def test_seed_and_reset_keep_the_rules(self):
        c = self.copy("shop", '[serve]\nseed = "./seed"\nreset = "./reset"\nhealth = "/"\n')
        r = srv.detect(c)
        self.assertEqual((r.kind, r.source, r.seed, r.reset), ("compose", "rule 3: compose.yaml", "./seed", "./reset"))

    def test_reset(self):
        self.copy("shop", self.FILE)
        self.upload()
        said, calls, env, code = self.run_it(srv.reset, "shop")
        self.assertIsNone(code)
        self.assertEqual(calls, ["./reset"])
        self.assertEqual(env["SEED_DIR"], str(self.seed_root / "acme__shop"))
        self.assertEqual(env["COMPOSE_PROJECT_NAME"], "shop")
        self.assertTrue((srv.state_dir(self.home, "shop") / srv.SEED_MARKER).read_text().startswith("reset "))
        _, calls, _, code = self.run_it(srv.reset, "shop", fail="./reset")
        self.assertIn("`./reset` failed (exit 1)", code)

    def test_reset_refusals(self):
        self.copy("shop", self.FILE)
        _, calls, _, code = self.run_it(srv.reset, "shop")
        self.assertTrue(code.startswith("seed files missing: accounts.sql.gz"))
        self.assertEqual(calls, [])
        self.copy("only", '[serve]\nseed = "./seed"\n')                  # seed without reset: no reset
        _, calls, _, code = self.run_it(srv.reset, "only")
        self.assertEqual(code, "This repository's .tinyguy.toml has no reset command.")

    def test_reset_waits_for_the_start(self):
        self.copy("shop", '[serve]\nreset = "./reset"\n')
        (srv.state_dir(self.home, "shop") / srv.START_STATE).write_text("failed `./up` failed (exit 2)\n")
        _, calls, _, code = self.run_it(srv.reset, "shop", True)
        self.assertEqual(code, "The copy didn't start: `./up` failed (exit 2)")
        self.assertEqual(calls, [])
        (srv.state_dir(self.home, "shop") / srv.START_STATE).write_text("ready\n")
        _, calls, _, code = self.run_it(srv.reset, "shop", True)
        self.assertEqual((calls, code), (["./reset"], None))

    def test_seed_dir_isnt_an_option_or_env_name(self):
        self.assertFalse(srv.option_allowed("SEED_DIR"))
        self.assertIn("SEED_DIR", srv.RESERVED_OPTIONS)

    def test_describe_and_to_toml(self):
        c = self.copy("shop", self.FILE)
        from unittest import mock
        with mock.patch.object(srv, "compose_services", return_value={}), mock.patch.object(srv.Path, "home", return_value=self.home):
            d = srv.describe(c)
        self.assertEqual(d["seed"], {"dir": str(self.seed_root / "acme__shop"), "seeded": False})
        self.assertEqual(d["recipe"]["seed_files"], [["accounts.sql.gz", "Anonymized accounts"]])
        self.assertIn('seed = "./seed"\nreset = "./reset"', d["toml"])
        self.assertIn('[seed_files]\n"accounts.sql.gz" = "Anonymized accounts"', d["toml"])


class SeedFileHelperTests(unittest.TestCase):
    """The helper's seed files (seed_list, seed_put, seed_remove) and Reset data."""

    def setUp(self):
        import io
        from unittest import mock
        from tinyguy import provision
        self.p, self.io = provision, io
        self.d = tempfile.TemporaryDirectory()
        root = Path(self.d.name)
        (root / "m.toml").write_text('domain = "example.com"\nusers = true\nadmin_account = "tinyguy"\n')
        cd = root / "catalog.d"
        cfg.write_file(cfg.catalog_file("Acme/Shop", cd), cfg.catalog_toml(cfg.CatalogEntry("Acme/Shop", "Shop")))
        reg = root / "users.json"
        usr.Registry([usr.User("alice@example.com", "alice", "admin", "active"),
                      usr.User("pat@example.com", "pat", "member", "active")], reg).save()
        for who in ("alice", "pat"):
            plist(who, {"project": [{"name": "shop", "repo": "Acme/Shop"}]}, root / "lists")
        self.h = provision.Helper(load_config=lambda: cfg.load(root / "m.toml", catalog_d=cd), registry_path=reg,
                                  catalog_d=cd, lists_dir=root / "lists")
        self.seed_root = root / "seed"
        self.declared = {"acme__shop": {"repo": "Acme/Shop", "files": {"accounts.sql.gz": "Anonymized accounts"}}}
        for x in (mock.patch.object(srv, "SEED_ROOT", self.seed_root), mock.patch.object(provision, "audit"),
                  mock.patch.object(provision.Helper, "_seed_declared", lambda h, c: self.declared)):
            x.start()
            self.addCleanup(x.stop)
        self.admin = {"actor": "alice@example.com", "role": "admin"}

    def tearDown(self):
        self.d.cleanup()

    def put(self, data: bytes, size: int | None = None, **req):
        ready = []
        r = self.h.seed_put({**self.admin, "repo": "acme/shop", "name": "accounts.sql.gz",
                             "size": len(data) if size is None else size, **req},
                            self.io.BytesIO(data), lambda: ready.append(1))
        return r, ready

    def test_upload_replace_remove(self):
        data = os.urandom(3 * 1024 * 1024 + 5)              # more than one 1 MB piece
        r, ready = self.put(data)
        self.assertEqual((r["ok"], ready), (True, [1]))
        f = self.seed_root / "acme__shop" / "accounts.sql.gz"
        self.assertEqual(f.read_bytes(), data)
        self.assertEqual(oct(f.stat().st_mode & 0o777), "0o644")
        self.assertEqual(oct((self.seed_root / "acme__shop").stat().st_mode & 0o777), "0o755")
        self.assertEqual(oct(self.seed_root.stat().st_mode & 0o777), "0o750")
        with self.assertRaises(self.p.Refused) as e:        # the upload stops early: the old file stays
            self.put(b"short", size=100)
        self.assertIn("the upload stopped after 5 of 100 bytes", str(e.exception))
        self.assertEqual(f.read_bytes(), data)
        self.assertEqual(sorted(x.name for x in f.parent.iterdir()), ["accounts.sql.gz"])   # no partial file left
        self.put(b"new")
        self.assertEqual(f.read_bytes(), b"new")
        (f.parent / "old.sql").write_text("x")              # no longer in [seed_files]
        lst = self.h.handle({"op": "seed_list", **self.admin})
        self.assertEqual(lst["max"], 5 * 1024 ** 3)
        [repo] = lst["repos"]
        self.assertEqual((repo["repo"], repo["dir"], repo["on_list"]), ("Acme/Shop", str(f.parent), True))
        self.assertEqual([(x["name"], x["declared"], x["present"], x.get("size")) for x in repo["files"]],
                         [("accounts.sql.gz", True, True, 3), ("old.sql", False, True, 1)])
        self.h.handle({"op": "seed_remove", **self.admin, "repo": "Acme/Shop", "name": "accounts.sql.gz"})
        self.assertFalse(f.exists())
        [repo] = self.h.handle({"op": "seed_list", **self.admin})["repos"]
        self.assertEqual([(x["name"], x["present"]) for x in repo["files"]], [("accounts.sql.gz", False), ("old.sql", True)])

    def test_refusals_before_anything_is_read(self):
        cases = [({"role": "member"}, "admins only"), ({"repo": "acme/other"}, "isn't on this server's list"),
                 ({"name": ".env"}, "isn't a valid seed file name"), ({"name": "a/b.sql"}, "isn't a valid seed file name"),
                 ({"name": "../x"}, "isn't a valid seed file name"), ({"name": "other.sql"}, "isn't in the repository's [seed_files]"),
                 ({"size": 0}, "1 byte to 5 GB"), ({"size": 5 * 1024 ** 3 + 1}, "1 byte to 5 GB"), ({"size": "3"}, "1 byte to 5 GB")]
        for req, text in cases:
            with self.subTest(req):
                with self.assertRaises(self.p.Refused) as e:
                    self.put(b"abc", **req)
                self.assertIn(text, str(e.exception))
        for req in ({"role": "member"}, {"name": "../x"}):
            with self.assertRaises(self.p.Refused):
                self.h.handle({"op": "seed_remove", **self.admin, "repo": "Acme/Shop", "name": "accounts.sql.gz", **req})

    def test_one_upload_at_a_time_and_disk_space(self):
        from unittest import mock
        with self.h._seed_lock:
            with self.assertRaises(self.p.Refused) as e:
                self.put(b"abc")
            self.assertIn("another seed file is uploading", str(e.exception))
        usage = shutil.disk_usage("/")._replace(free=1024 ** 3 + 2)
        with mock.patch.object(self.p.shutil, "disk_usage", return_value=usage):
            with self.assertRaises(self.p.Refused) as e:
                self.put(b"abc")
        self.assertIn("not enough free disk space", str(e.exception))

    def test_declared_files_are_read_from_copies(self):
        home = Path(self.d.name) / "home"
        c = home / "projects" / "shop"
        (c / ".git").mkdir(parents=True)
        (c / ".git" / "config").write_text('[remote "origin"]\n\turl = git@github.com:Acme/Shop.git\n')
        (c / srv.RECIPE_FILE).write_text('[seed_files]\n"accounts.sql.gz" = "Anonymized accounts"\n')
        (home / "projects" / "none").mkdir()
        self.assertEqual(self.p.u_seed_declared(str(home), ["shop", "none", "missing"]),
                         [["Acme/Shop", [["accounts.sql.gz", "Anonymized accounts"]]]])

    @unittest.skipUnless(sys.platform.startswith("linux"), "the helper's socket checks the peer with SO_PEERCRED (Linux)")
    def test_streamed_through_the_socket(self):
        from unittest import mock
        import time
        import types
        sock = Path(tempfile.mkdtemp(dir="/tmp")) / "p.sock"
        for x in (mock.patch.object(self.p.os, "chown"),     # the socket's group: the dashboard account's
                  mock.patch.object(self.p.pwd, "getpwuid", return_value=types.SimpleNamespace(pw_gid=os.getgid()))):
            x.start()
            self.addCleanup(x.stop)
        threading.Thread(target=self.p.serve, args=(self.h, os.getuid(), sock), daemon=True).start()
        for _ in range(100):
            if sock.exists() and sock.stat().st_mode & 0o777 == 0o660:     # listening, set up
                break
            time.sleep(0.05)
        data = os.urandom(2 * 1024 * 1024 + 7)
        r = self.p.request_stream({"op": "seed_put", **self.admin, "repo": "Acme/Shop", "name": "accounts.sql.gz",
                                   "size": len(data)}, self.io.BytesIO(data), len(data), path=sock)
        self.assertEqual(r, {"ok": True, "name": "accounts.sql.gz", "size": len(data)})
        self.assertEqual((self.seed_root / "acme__shop" / "accounts.sql.gz").read_bytes(), data)
        r = self.p.request_stream({"op": "seed_put", **self.admin, "repo": "Acme/Shop", "name": "accounts.sql.gz",
                                   "size": 10}, self.io.BytesIO(b"abc"), 10, path=sock)
        self.assertIn("the upload stopped after 3 of 10 bytes", r["error"])
        r = self.p.request_stream({"op": "seed_put", "actor": "pat@example.com", "role": "member", "repo": "Acme/Shop",
                                   "name": "accounts.sql.gz", "size": 3}, self.io.BytesIO(b"abc"), 3, path=sock)
        self.assertEqual(r, {"ok": False, "error": "admins only"})        # refused before the file is sent
        self.assertEqual((self.seed_root / "acme__shop" / "accounts.sql.gz").read_bytes(), data)

    def test_reset_in_dry_run_and_copies_say_reset(self):
        self.h.dry_run = True
        r = self.h.handle({"op": "reset", "login": "pat@example.com", "name": "shop"})
        self.assertTrue(r["ok"])
        with self.assertRaises(self.p.Refused):
            self.h.handle({"op": "reset", "login": "pat@example.com", "name": "nope"})
        home = Path(self.d.name) / "home2"
        c = home / "projects" / "shop"
        (c / ".git").mkdir(parents=True)
        (c / "compose.yaml").write_text("services: {}\n")
        (c / srv.RECIPE_FILE).write_text('[serve]\nreset = "./reset"\n')
        self.assertEqual(self.p.u_copies(str(home), ["shop"])["shop"]["recipe"]["reset"], "./reset")


class SeedUploadHttpTests(unittest.TestCase):
    """POST /api/admin/seed/upload: the body goes to the helper as it arrives (request_stream)."""

    @classmethod
    def setUpClass(cls):
        reg = usr.Registry([usr.User("alice@example.com", "alice", "admin", "active")])
        handler = type("H", (server.Handler,), {})
        handler.identity = FakeIdentity(MultiUserHttpTests.table)
        handler.access = server.Access(handler.identity, load_config=lambda: cfg.parse(MULTI),
                                       load_registry=lambda: reg, current_user="tinyguy")
        cls.srv = ThreadingHTTPServer(("127.0.0.1", 0), handler)
        threading.Thread(target=cls.srv.serve_forever, daemon=True).start()
        cls.port = cls.srv.server_address[1]

    @classmethod
    def tearDownClass(cls):
        cls.srv.shutdown()

    def post(self, body: bytes, role="admin", ctype="application/octet-stream", query="repo=Acme/Shop&name=a.sql"):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=10)
        conn.request("POST", f"/api/admin/seed/upload?{query}", body=body,
                     headers={"Content-Type": ctype, "X-Tailnet-User": "alice@example.com", "X-Tinyguy-Role": role})
        r = conn.getresponse()
        out = json.loads(r.read() or b"{}")
        conn.close()
        return r.status, out

    def test_upload_streams_to_the_helper(self):
        from unittest import mock
        from tinyguy import provision
        seen = {}

        def stream(payload, src, size):
            seen.update(payload=payload, size=size, data=src.read(size))
            return {"ok": True, "name": payload["name"], "size": size}

        with mock.patch.object(provision, "request_stream", side_effect=stream):
            status, out = self.post(b"x" * 5000)
            self.assertEqual((status, out["ok"]), (200, True))
            self.assertEqual(seen["payload"], {"op": "seed_put", "actor": "alice@example.com", "role": "admin",
                                               "repo": "Acme/Shop", "name": "a.sql", "size": 5000})
            self.assertEqual(seen["data"], b"x" * 5000)
            self.assertEqual(self.post(b"abc", role="member")[0], 403)
            self.assertEqual(self.post(b"abc", ctype="application/json")[0], 415)
        with mock.patch.object(provision, "request_stream", return_value={"ok": False, "error": "admins only"}):
            status, out = self.post(b"abc")
        self.assertEqual((status, out), (400, {"ok": False, "error": "admins only"}))


class ServeHelperTests(unittest.TestCase):
    def test_copies_report_the_site(self):
        """A served copy's address shows up in copies (it was a KeyError once)."""
        from unittest import mock
        from tinyguy import provision
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            (root / "m.toml").write_text('domain = "example.com"\nusers = true\nadmin_account = "tinyguy"\n')
            reg = root / "users.json"
            usr.Registry([usr.User("pat@example.com", "pat", "member", "active")], reg).save()
            plist("pat", {"project": [{"name": "web", "repo": "O/web"}]}, root / "lists")
            db = root / "serve.json"
            db.write_text(json.dumps({"slots": {"pat": {"web": 0}},
                                      "sites": {"web-pat": {"unix": "pat", "copy": "web", "port": 20000}}}))
            h = provision.Helper(load_config=lambda: cfg.load(root / "m.toml"), registry_path=reg, lists_dir=root / "lists")
            out = "web\t1\tmain\t0\tabc x · now\toff\tactive\n"
            with mock.patch.object(provision, "SERVE_DB", db), \
                    mock.patch.object(provision, "as_user", return_value=subprocess.CompletedProcess([], 0, out, "")), \
                    mock.patch.object(provision, "run_as", side_effect=inline_run_as), \
                    mock.patch.object(provision, "port_listeners", return_value=[]), \
                    mock.patch("pwd.getpwnam") as gp:
                gp.return_value.pw_dir, gp.return_value.pw_uid = d, 1002
                r = h.handle({"op": "copies", "login": "pat@example.com"})
            self.assertEqual(r["copies"]["web"]["site"], "https://web-pat.example.com")
            self.assertEqual(r["copies"]["web"]["serve"], "active")

    def test_port_blocks_dont_overlap(self):
        from tinyguy import provision
        H = provision.Helper
        blocks = {(uid, slot): H.port_base(uid, slot) for uid in (1001, 1002, 1150) for slot in range(srv.SLOTS_PER_ACCOUNT)}
        starts = sorted(blocks.values())
        self.assertTrue(all(b - a >= srv.PORTS_PER_COPY for a, b in zip(starts, starts[1:])))
        self.assertEqual(H.port_base(1001, 0), srv.BASE_PORT)


class DopplerTests(unittest.TestCase):
    def test_token_shape(self):
        from tinyguy import provision
        ok = provision.DOPPLER_TOKEN_RE.fullmatch
        self.assertTrue(ok("dp.pt." + "a1B2" * 10))
        self.assertTrue(ok("dp.st.dev." + "a1B2" * 10))              # service tokens name their config
        self.assertTrue(ok("dp.st.dev_personal." + "a1B2" * 10))
        self.assertFalse(ok("dp.st.dev.x.y." + "a" * 40))
        for bad in ("", "dp.pt.short", "github_pat_" + "a" * 40, "dp.pt." + "a" * 40 + "; rm -rf ~", "dp.xx." + "a" * 40):
            self.assertFalse(ok(bad), bad)


class DopplerRepoTests(unittest.TestCase):
    def test_repo_of_a_copy(self):
        with tempfile.TemporaryDirectory() as d:
            for url, want in (("https://github.com/example-org/web.git", "example-org/web"),
                              ("git@github.com:example-org/api.git", "example-org/api"),
                              ("https://github.com/alice/blog", "alice/blog")):
                g = Path(d) / ".git"
                g.mkdir(exist_ok=True)
                (g / "config").write_text(f'[core]\n\tbare = false\n[remote "origin"]\n\turl = {url}\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n')
                self.assertEqual(srv.repo_of(Path(d)), want)
        self.assertEqual(srv.doppler_token_file(Path("/home/pat"), "example-org/web"),
                         Path("/home/pat/.config/tinyguy/doppler/example-org__web.token"))

class DopplerTokenTests(unittest.TestCase):
    """Doppler tokens: named, owned, private or shared, applied to repositories."""

    def tok(self, tid, owner, shared, repos, created):
        return {"id": tid, "name": tid, "owner": owner, "owner_unix": owner.split("@")[0], "shared": shared,
                "repos": repos, "created": created}

    def test_which_token_a_copy_uses(self):
        from tinyguy import provision
        h = provision.Helper(load_config=lambda: cfg.parse(MULTI), dry_run=True)
        tokens = {t["id"]: t for t in (
            self.tok("pat-old", "pat@x", False, ["O/web"], 1), self.tok("pat-new", "pat@x", False, ["O/web"], 2),
            self.tok("alice-shared", "alice@x", True, ["O/web", "O/api"], 3), self.tok("alice-private", "alice@x", False, ["O/web"], 4))}
        self.assertEqual(h._resolve(tokens, "pat@x", "O/web"), "pat-new")       # your own, newest first
        self.assertEqual(h._resolve(tokens, "pat@x", "O/api"), "alice-shared")    # else a shared one
        self.assertEqual(h._resolve(tokens, "bob@x", "O/web"), "alice-shared")    # someone else's private: never
        self.assertEqual(h._resolve(tokens, "bob@x", "O/other"), "")

    def test_who_can_change_what(self):
        from unittest import mock
        from tinyguy import provision
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            (root / "m.toml").write_text('domain = "example.com"\nusers = true\nadmin_account = "tinyguy"\n'
                                         '[[project]]\nname = "web"\nrepo = "O/web"\nhost = "web"\n')
            reg = root / "users.json"
            usr.Registry([usr.User("pat@example.com", "pat", "member", "active"), usr.User("bob@example.com", "bob", "member", "active"),
                          usr.User("alice@example.com", "alice", "admin", "active")], reg).save()
            ddir = root / "doppler"
            ddir.mkdir()
            (ddir / "tokens.json").write_text(json.dumps({"t1": self.tok("t1", "pat@example.com", False, ["O/web"], 1)}))
            h = provision.Helper(load_config=lambda: cfg.load(root / "m.toml"), registry_path=reg, dry_run=True)
            with mock.patch.object(srv, "DOPPLER_DIR", ddir), mock.patch.object(provision, "audit"):
                with self.assertRaises(provision.Refused):                         # not the owner
                    h.handle({"op": "doppler_update", "login": "bob@example.com", "id": "t1", "shared": True})
                with self.assertRaises(provision.Refused):                         # not the owner, not an admin
                    h.handle({"op": "doppler_delete", "login": "bob@example.com", "role": "member", "id": "t1"})
                with self.assertRaises(provision.Refused):                         # only repositories on the list
                    h.handle({"op": "doppler_update", "login": "pat@example.com", "id": "t1", "repos": ["O/nope"]})
                self.assertTrue(h.handle({"op": "doppler_update", "login": "pat@example.com", "id": "t1", "name": "web dev"})["ok"])
                with self.assertRaises(provision.Refused):
                    h.handle({"op": "doppler_add", "login": "pat@example.com", "name": "x", "token": "hunter2", "repos": []})
                ls = h.handle({"op": "doppler_list", "login": "bob@example.com", "role": "member"})
                self.assertEqual([t["id"] for t in ls["tokens"]], [])              # pat's private token isn't listed to bob
                ls = h.handle({"op": "doppler_list", "login": "alice@example.com", "role": "admin"})
                self.assertEqual([(t["id"], t["can_edit"], t["can_delete"]) for t in ls["tokens"]], [("t1", False, True)])
                self.assertTrue(h.handle({"op": "doppler_delete", "login": "alice@example.com", "role": "admin", "id": "t1"})["ok"])


class OptionTests(unittest.TestCase):
    """Options: declared by a repository's .tinyguy.toml, values per repository / branch / copy."""

    def copy_with(self, d, toml):
        c = Path(d) / "web"
        (c / ".git").mkdir(parents=True)
        (c / ".git" / "HEAD").write_text("ref: refs/heads/PROJ-297\n")
        if toml is not None:
            (c / ".tinyguy.toml").write_text(toml)
        return c

    def test_declared(self):
        with tempfile.TemporaryDirectory() as d:
            c = self.copy_with(d, '[options.PHP_DEPRECATIONS]\nlabel = "Show PHP deprecation notices"\n'
                                  'type = "choice"\nchoices = ["on", "off"]\ndefault = "on"\nrestart = "php"\n'
                                  '[options.DEBUG]\ntype = "bool"\ndefault = false\n'
                                  '[options.PORT]\ndefault = "1"\n'                       # reserved
                                  '[options.BAD]\ntype = "choice"\nchoices = ["a"]\ndefault = "b"\n')
            opts, err = srv.declared_options(c)
            self.assertEqual(sorted(opts), ["DEBUG", "PHP_DEPRECATIONS"])
            self.assertEqual(opts["PHP_DEPRECATIONS"]["restart"], "php")
            self.assertEqual((opts["DEBUG"]["choices"], opts["DEBUG"]["default"]), (["true", "false"], "false"))
            self.assertIn("options.PORT", err)
            self.assertIn("options.BAD", err)
            self.assertEqual(srv.read_branch(c), "PROJ-297")
            c2 = self.copy_with(Path(d) / "b", '[options.A]\nchoices = ["x", "y"]\ndefault = "x"\n[options.B]\ndefault = true\n[options.C]\n')
            o2, _ = srv.declared_options(c2)
            self.assertEqual([o2[k]["type"] for k in "ABC"], ["choice", "bool", "text"])   # worked out
            self.assertEqual(srv.detect(c).kind, "none")            # only [options]: the rules decide serving

    def test_precedence(self):
        declared = {"A": {"default": "on"}, "B": {"default": "1"}}
        eff = srv.effective_options(declared, [("repository", {"A": "off", "FREE": "x"}),
                                               ("branch PROJ-297", {"A": "on"}), ("copy", {"B": "2"})])
        self.assertEqual(eff["A"], {"value": "on", "source": "branch PROJ-297"})
        self.assertEqual(eff["B"], {"value": "2", "source": "copy"})
        self.assertEqual(eff["FREE"]["source"], "repository")      # undeclared names work too

    def test_names(self):
        for bad in ("PORT", "PORT_DB", "COMPOSE_FILE", "COMPOSE_PROJECT_NAME", "COMPOSE_PROFILES_X", "COMPOSE_",
                    "LD_PRELOAD", "lower", "1X", "TINYGUY_X", "PATH"):
            self.assertFalse(srv.option_name_ok(bad), bad)
        for good in ("PHP_DEPRECATIONS", "COMPOSE_PROFILES"):
            self.assertTrue(srv.option_name_ok(good), good)
            self.assertTrue(srv.option_allowed(good), good)
        with tempfile.TemporaryDirectory() as d:
            c = self.copy_with(d, '[options.COMPOSE_PROFILES]\nchoices = ["", "search", "search,webhooks"]\ndefault = ""\n'
                                  '[options.COMPOSE_FILE]\ndefault = "x.yml"\n')
            opts, err = srv.declared_options(c)
            self.assertEqual(sorted(opts), ["COMPOSE_PROFILES"])
            self.assertIn("options.COMPOSE_FILE", err)

    def test_set_and_clear(self):
        from unittest import mock
        from tinyguy import provision
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            (root / "m.toml").write_text('domain = "example.com"\nusers = true\nadmin_account = "tinyguy"\n')
            reg = root / "users.json"
            usr.Registry([usr.User("bob@example.com", "bob", "member", "active"),
                          usr.User("alice@example.com", "alice", "admin", "active")], reg).save()
            ld = root / "lists"
            for who in ("bob", "alice"):          # each has their own web, a copy of O/web
                plist(who, {"project": [{"name": "web", "repo": "O/web"}]}, ld)
            homes = {}
            for who in ("bob", "alice"):
                c = self.copy_with(root / who / "projects", '[options.PHP_DEPRECATIONS]\nchoices = ["on", "off"]\n'
                                                            'default = "on"\n[options.NODE_OPTIONS]\ndefault = ""\n')
                (c / ".git" / "config").write_text('[remote "origin"]\n\turl = https://github.com/O/web.git\n')
                homes[who] = root / who
            h = provision.Helper(load_config=lambda: cfg.load(root / "m.toml"), registry_path=reg, lists_dir=ld)

            def pw(name):
                x = mock.Mock()
                x.pw_dir, x.pw_uid = str(homes[name]), 1002
                return x
            set_ = lambda who, **kw: h.handle({"op": "options_set", "login": f"{who}@example.com", "name": "web", **kw})
            env = lambda who: (homes[who] / ".config/tinyguy/serve/web/options.env").read_text()
            with mock.patch.object(provision, "OPTIONS_DB", root / "options.json"), \
                    mock.patch.object(provision, "audit") as audit, \
                    mock.patch.object(provision, "run_as", side_effect=inline_run_as), \
                    mock.patch.object(provision, "account_exists", return_value=True), \
                    mock.patch("pwd.getpwnam", side_effect=pw):
                for bad in ({"level": "everyone", "key": "A"}, {"level": "copy", "key": "PORT"},
                            {"level": "copy", "key": "A", "value": "x\ny"},
                            {"level": "copy", "key": "NODE_OPTIONS", "value": "--require /tmp/x.js"},
                            {"level": "copy", "key": "PROMPT_COMMAND"}, {"level": "copy", "key": "GIT_CONFIG_COUNT"}):
                    with self.subTest(bad), self.assertRaises(provision.Refused):
                        set_("bob", **{"value": "1", **bad})
                # your own copy: any allowed name, declared or not
                set_("bob", level="copy", key="PHP_DEPRECATIONS", value="off")
                set_("bob", level="copy", key="FREE", value="secret-value")
                self.assertIn("FREE=secret-value", env("bob"))
                set_("bob", level="copy", key="COMPOSE_PROFILES", value="search")     # the one COMPOSE_ name
                self.assertIn("COMPOSE_PROFILES=search", env("bob"))
                for name in ("COMPOSE_FILE", "COMPOSE_PROJECT_NAME"):
                    with self.assertRaises(provision.Refused):
                        set_("bob", level="copy", key=name, value="x")
                set_("bob", level="copy", key="COMPOSE_PROFILES", value=None)
                self.assertNotIn("secret-value", str(audit.call_args_list), "values aren't logged, only keys")
                # everyone's copies (repository, branch): a member who didn't add the project can't
                for level in ("repo", "branch"):
                    with self.assertRaises(provision.Refused):
                        set_("bob", level=level, key="PHP_DEPRECATIONS", value="off")
                # an admin can, for declared names only
                with self.assertRaises(provision.Refused):
                    set_("alice", level="repo", key="FREE", value="1")
                set_("alice", level="branch", key="PHP_DEPRECATIONS", value="off")
                self.assertIn("PHP_DEPRECATIONS=off", env("bob"))          # bob's copy is on that branch too
                self.assertNotIn("NODE_OPTIONS", env("bob"))               # declared, but never an option
                # a list entry for O/web whose folder is a clone of another repository gets none of
                # O/web's repository or branch values; its own copy values still apply
                set_("bob", level="copy", key="PHP_DEPRECATIONS", value=None)
                self.assertIn("PHP_DEPRECATIONS=off", env("bob"))          # alice's branch value
                bob_git = homes["bob"] / "projects/web/.git/config"
                bob_git.write_text('[remote "origin"]\n\turl = https://github.com/other/thing\n')
                bob = usr.User("bob@example.com", "bob", "member", "active")
                h.write_options_env(bob, lists.load("bob", ld).copy("web"), homes["bob"] / "projects/web")
                self.assertNotIn("PHP_DEPRECATIONS=off", env("bob"))
                self.assertIn("FREE=secret-value", env("bob"))
                bob_git.write_text('[remote "origin"]\n\turl = https://github.com/o/WEB.git\n')   # its spelling: either
                h.write_options_env(bob, lists.load("bob", ld).copy("web"), homes["bob"] / "projects/web")
                self.assertIn("PHP_DEPRECATIONS=off", env("bob"))
                # the copy must be a clone of the project's repository
                (homes["alice"] / "projects/web/.git/config").write_text('[remote "origin"]\n\turl = https://github.com/evil/x\n')
                with self.assertRaises(provision.Refused):
                    set_("alice", level="repo", key="PHP_DEPRECATIONS", value="on")
                set_("bob", level="copy", key="PHP_DEPRECATIONS", value=None)
                got = h.handle({"op": "options_get", "login": "bob@example.com", "name": "web"})
                self.assertEqual(sorted(got["levels"]), ["branch", "copy", "repo"])   # the names the dashboard uses
                self.assertEqual(got["levels"]["branch"], {"PHP_DEPRECATIONS": "off"})
                self.assertEqual(got["levels"]["copy"], {"FREE": "secret-value"})
                self.assertFalse(got["may_set_shared"])
                self.assertNotIn("NODE_OPTIONS", got["declared"])
                self.assertIn("options.NODE_OPTIONS", got["error"])
                # adding the project (again, under another name) doesn't make a member able to
                # set values that reach everyone's copies of the repository
                import dataclasses
                bob = usr.User("bob@example.com", "bob", "member", "active")
                added = dataclasses.replace(lists.load("bob", ld).copy("web"), origin="github")
                self.assertFalse(provision.Helper._may_set_shared(bob, added))
        for bad in ("OPENSSL_CONF", "HTTPS_PROXY", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "PIP_INDEX_URL",
                    "GOPROXY", "COPY_WEB_URL", "NO_PROXY"):
            self.assertFalse(srv.option_allowed(bad), bad)
        for bad_value in ("x\rOPENSSL_CONF=/tmp/e", "a\u2028b", "a\x0bb", "a\x85b", "x" * 501):
            self.assertFalse(srv.option_value_ok(bad_value), repr(bad_value))
        self.assertTrue(srv.option_value_ok("on"))
        for bad in ("NODE_OPTIONS", "PYTHONSTARTUP", "GIT_SSH_COMMAND", "LD_AUDIT", "BASH_ENV", "JAVA_TOOL_OPTIONS",
                    "NPM_CONFIG_PREFIX", "GH_HOST", "SSH_AUTH_SOCK", "PERL5OPT", "RUBYOPT", "PATH"):
            self.assertFalse(srv.option_allowed(bad), bad)
        for good in ("NODE_ENV", "PHP_DEPRECATIONS", "DEBUG", "FEATURE_X"):
            self.assertTrue(srv.option_allowed(good), good)


class MarkdownTests(unittest.TestCase):
    def test_render(self):
        from tinyguy import markdown as md
        out = md.render("# `.tinyguy.toml`: how\n\nText with `<x>` and **bold** and [a](/docs) and [b](javascript:alert(1)).\n\n"
                        "## Options: settings a copy starts with\n\n| Key | |\n|---|---|\n| `a|b` | <i>no</i> |\n\n"
                        "1. one\n   more\n2. two\n\n```toml\n[x]\na = \"<b>\"\n```\n")
        self.assertIn('<h1 id="tinyguy-toml-how"><code>.tinyguy.toml</code>: how</h1>', out)
        self.assertIn('id="options-settings-a-copy-starts-with"', out)     # the dashboard links here
        self.assertIn("<code>&lt;x&gt;</code>", out)
        self.assertIn("<strong>bold</strong>", out)
        self.assertIn('<a href="/docs">a</a>', out)
        self.assertNotIn('href="javascript', out)
        self.assertIn('<td data-label="Key"><code>a|b</code></td><td>&lt;i&gt;no&lt;/i&gt;</td>', out)   # | inside code stays
        cols = md.render('| A `<b>` "q" | B |\n|---|---|\n| 1 | 2 |\n')
        self.assertIn('<td data-label="A &lt;b&gt; &quot;q&quot;">1</td><td data-label="B">2</td>', cols)   # the column's name, as text
        self.assertIn("<ol><li>one more</li><li>two</li></ol>", out)
        self.assertIn('<pre><code class="lang-toml">[x]\na = "&lt;b&gt;"</code></pre>', out)


class VersionTests(unittest.TestCase):
    def test_describe(self):
        from tinyguy import version as v
        self.assertEqual(v.parse_describe("v1.0.0-0-gabc1234")["version"], "v1.0.0")
        self.assertEqual(v.parse_describe("v1.2.3-4-gabc1234")["version"], "v1.2.3+4")
        d = v.parse_describe("v1.2.3-0-gabc1234-dirty")
        self.assertEqual((d["version"], d["commit"], d["modified"]), ("v1.2.3-modified", "abc1234", True))
        self.assertEqual(v.parse_describe("abc1234"), {})          # no tag: "unreleased" upstream
        self.assertIn("version", v.current())


class PersonalWorkspaceTests(unittest.TestCase):
    """A group is on its person's list; they make its folder from their copies."""

    def test_make_from_your_copies(self):
        import subprocess
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            (root / "m.toml").write_text('domain = "example.com"\n')
            raw = {"project": [{"name": "app", "repo": "o/app"}, {"name": "site", "repo": "o/site"}],
                   "workspace": [{"name": "shop", "label": "Shop", "projects": ["app", "site"]}]}
            plist(lists.me(), raw, root / "lists")
            home = root / "projects"
            home.mkdir()
            env = {**os.environ, "PYTHONPATH": str(Path(__file__).resolve().parents[1] / "lib"),
                   "TINYGUY_CONFIG": str(root / "m.toml"), "TINYGUY_PROJECTS": str(home),
                   "TINYGUY_LISTS_DIR": str(root / "lists")}
            run = lambda *a: subprocess.run([sys.executable, "-m", "tinyguy.render", *a],
                                            env=env, capture_output=True, text=True)
            r = run("workspace", "shop")
            self.assertEqual(r.returncode, 3)                           # no copy of any member yet
            (home / "app" / ".git").mkdir(parents=True)
            (home / "app" / "README").write_text("app")
            r = run("workspace", "shop")
            self.assertEqual(r.returncode, 0, r.stderr)
            # the copy moved inside the group's folder; ~/projects/app still leads to it
            self.assertTrue((home / "shop" / "app" / ".git").is_dir())
            self.assertTrue((home / "app").is_symlink())
            self.assertEqual((home / "app" / "README").read_text(), "app")
            (home / "site" / ".git").mkdir(parents=True)                # a later copy joins on the next sync
            self.assertEqual(run("groups").returncode, 0)
            self.assertTrue((home / "shop" / "site" / ".git").is_dir() and (home / "site").is_symlink())
            # renamed: the old folder moves to the new name, links follow
            raw["workspace"][0].update(name="storefront", formerly=["shop"])
            plist(lists.me(), raw, root / "lists")
            self.assertEqual(run("workspace", "storefront").returncode, 0)
            self.assertFalse((home / "shop").exists())
            self.assertEqual((home / "app" / "README").read_text(), "app")
            self.assertEqual((home / "app").resolve(), (home / "storefront" / "app").resolve())
            # ungroup: copies back where they were, the group's folder gone
            r = run("ungroup", "storefront", "app", "site")
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertTrue((home / "app").is_dir() and not (home / "app").is_symlink())
            self.assertTrue((home / "site" / ".git").is_dir() and not (home / "site").is_symlink())
            self.assertFalse((home / "storefront").exists())


class CopyEnvTests(unittest.TestCase):
    """What a copy's commands and its Claude get: ports, other copies, [env], options."""

    def test_layers(self):
        with tempfile.TemporaryDirectory() as d:
            home = Path(d)
            for name, port in (("shop-app", 20000), ("shop-site", 20010)):
                sd = srv.state_dir(home, name); sd.mkdir(parents=True)
                (sd / "ports.env").write_text(f"PORT={port}\nPORT_1={port + 1}\nSITE_URL=https://{name}-pat.x\n")
            app = home / "projects" / "shop-app"; app.mkdir(parents=True)
            (app / ".tinyguy.toml").write_text('[serve]\nup = "./up"\ncompose_files = ["c.yml"]\n\n[env]\n'
                                                'APP_URL = "${SITE_URL}"\nSITE_ORIGIN = "${COPY_SHOP_SITE_URL}"\n'
                                                'LOG_LEVEL = "info"\nCFG = "${HOME}/.config/x"\n')
            (srv.state_dir(home, "shop-app") / "options.env").write_text("# x\nLOG_LEVEL=debug\n")
            e = srv.copy_env(home, "shop-app")
            self.assertEqual((e["PORT"], e["SITE_URL"]), ("20000", "https://shop-app-pat.x"))
            self.assertEqual(e["COPY_SHOP_SITE_URL"], "https://shop-site-pat.x")   # your other copy
            self.assertEqual(e["COPY_SHOP_SITE_PORT"], "20010")
            self.assertEqual(e["APP_URL"], "https://shop-app-pat.x")                     # ${...} expanded
            self.assertEqual(e["SITE_ORIGIN"], "https://shop-site-pat.x")
            self.assertEqual(e["LOG_LEVEL"], "debug")                                         # options win over [env]
            self.assertEqual(e["CFG"], f"{home}/.config/x")
            self.assertEqual(srv.copy_key("web-PROJ-116.x"), "WEB_PROJ_116_X")

    def test_static_and_env_rules(self):
        with tempfile.TemporaryDirectory() as d:
            c = Path(d)
            (c / ".tinyguy.toml").write_text('[serve]\nprepare = "npm run build"\nstatic = "dist"\nhealth = "/"\n')
            r = srv.detect(c)
            self.assertEqual((r.kind, r.static, r.prepare_when), ("command", "dist", "always"))
            self.assertIn('http.server "$PORT" --bind 127.0.0.1 --directory "dist"', r.command)
            self.assertIn('static = "dist"', r.to_toml())
            self.assertNotIn("http.server", r.to_toml())                   # worked out, not written
            for bad in ('[serve]\nstatic = "../x"\n', '[serve]\nstatic = "d"\ncommand = "x"\n',
                        '[env]\nPORT = "1"\n', '[env]\nlower = "1"\n', '[env]\nA = ["x"]\n'):
                (c / ".tinyguy.toml").write_text(bad)
                self.assertEqual(srv.detect(c).kind, "none", bad)


class PrinterTests(unittest.TestCase):
    """Printers and scanners: reading CUPS / SANE output, and who may change what."""

    def test_parsers(self):
        from tinyguy import printers as pr
        self.assertEqual(pr.parse_lpstat_v("device for Office: ipp://192.0.2.20/ipp/print\n"),
                         {"Office": "ipp://192.0.2.20/ipp/print"})
        p = pr.parse_lpstat_p("printer Office is idle.  enabled since Thu\n\tDescription: Office printer\n\tLocation: Home\n"
                              "printer Lab now printing Lab-12.  enabled since x\nprinter Old disabled since Mon -\n")
        self.assertEqual(p["Office"], {"state": "idle", "info": "Office printer", "location": "Home"})
        self.assertEqual((p["Lab"]["state"], p["Old"]["state"]), ("printing", "disabled"))
        j = pr.parse_jobs("Office-7          unknown          184320   Thu 26 Nov 2026 03:23:36 PM CST\n")
        self.assertEqual((j[0]["id"], j[0]["queue"], j[0]["user"], j[0]["size"]), ("Office-7", "Office", "unknown", 184320))
        f = pr.parse_ippfind("ipp://office-printer.local:631/ipp/print\tOffice printer\toffice-printer.local.\n"
                             "ipp://x;rm -rf /\tEvil\th\n")
        self.assertEqual([(x["uri"], x["host"]) for x in f], [("ipp://office-printer.local:631/ipp/print", "office-printer.local")])
        s = pr.parse_scanners("device `airscan:e0:Office' is a eSCL Office ip=192.0.2.20\n")
        self.assertEqual(s, [{"device": "airscan:e0:Office", "description": "eSCL Office ip=192.0.2.20"}])

    def test_checks_before_running_anything(self):
        from tinyguy import printers as pr
        for bad in (("bad name!", "ipp://x/p"), ("Office", "http://x/p"), ("Office", "ipp://x/p;reboot")):
            with self.assertRaises(pr.PrintError):
                pr.add(*bad)
        for job in ("x", "Office-1; rm", ""):
            with self.assertRaises(pr.PrintError):
                pr.cancel(job)
        with self.assertRaises(pr.PrintError):
            pr.scan("airscan:x", fmt="exe")

    def test_who_may_change_printers(self):
        from unittest import mock
        from tinyguy import provision, printers as pr
        h = provision.Helper(load_config=lambda: cfg.parse(MULTI), dry_run=True)
        with mock.patch.object(provision, "audit"):
            with self.assertRaises(provision.Refused):          # members can't add or remove
                h.handle({"op": "printers", "actor": "pat@x", "role": "member", "action": "add", "name": "P", "uri": "ipp://x/p"})
            self.assertTrue(h.handle({"op": "printers", "actor": "alice@x", "role": "admin", "action": "add",
                                      "name": "P", "uri": "ipp://x/p"})["ok"])
            with mock.patch.object(pr, "job_owner", return_value="someone"), \
                    mock.patch.object(provision.Helper, "_active", return_value=usr.User("pat@x", "pat", "member", "active")):
                with self.assertRaises(provision.Refused):      # not your job
                    h.handle({"op": "printers", "login": "pat@x", "role": "member", "action": "cancel", "job": "P-1"})
            with mock.patch.object(pr, "job_owner", return_value="pat"), \
                    mock.patch.object(provision.Helper, "_active", return_value=usr.User("pat@x", "pat", "member", "active")):
                self.assertTrue(h.handle({"op": "printers", "login": "pat@x", "role": "member", "action": "cancel", "job": "P-1"})["ok"])


class GitHubTokenTests(unittest.TestCase):
    def test_recheck_follows_github(self):
        from unittest import mock
        from tinyguy import provision
        with tempfile.TemporaryDirectory() as d:
            gh = Path(d) / "github"; (gh / "tokens").mkdir(parents=True)
            (gh / "tokens" / "0123456789ab").write_text("github_pat_x")
            # "../../etc": not a token id, so it is dropped (never a path root or the person uses)
            (gh / "tokens.json").write_text(json.dumps({"0123456789ab": {"name": "mine", "repos": ["O/web"], "added": 1},
                                                        "../../etc": {"name": "x", "repos": [], "added": 2}}))
            h = provision.Helper(load_config=lambda: cfg.parse(MULTI), dry_run=False)
            u = usr.User("pat@x", "pat", "member", "active")
            now_covers = {"O/web": "no access", "O/api": "read and write"}
            with mock.patch.object(provision.Helper, "_gh_dir", return_value=gh), \
                    mock.patch.object(provision, "run_as", side_effect=inline_run_as), \
                    mock.patch.object(provision.Helper, "_gh_write", lambda self, u, rel, data, mode=0o600: (gh / rel).write_text(data)), \
                    mock.patch.object(provision.Helper, "_gh_relink"), mock.patch.object(provision, "audit"), \
                    mock.patch.object(provision.Helper, "_gh_cover", return_value=now_covers):
                r = h.github_recheck(u)
            self.assertEqual(r["changes"], [{"id": "0123456789ab", "name": "mine", "added": ["O/api"], "removed": ["O/web"]}])
            self.assertEqual(json.loads((gh / "tokens.json").read_text()), {"0123456789ab": {
                "name": "mine", "repos": ["O/api"], "added": 1, "checked": json.loads((gh / "tokens.json").read_text())["0123456789ab"]["checked"]}})
            with self.assertRaises(provision.Refused):      # a token id is 12 hex digits, never a path
                h._gh_cover(u, ["O/web"], tid="../../../etc/shadow")

    def test_newest_covering_token_wins(self):
        from tinyguy import provision
        meta = {"a": {"added": 1, "repos": ["me/x", "me/y"]}, "b": {"added": 2, "repos": ["org/z", "me/y"]}}
        self.assertEqual(provision.Helper.gh_choose(meta), {"me/x": "a", "me/y": "b", "org/z": "b"})

    def test_credential_helper(self):
        import subprocess
        with tempfile.TemporaryDirectory() as d:
            home = Path(d)
            f = home / ".config/tinyguy/github/repo/me__x.token"; f.parent.mkdir(parents=True); f.write_text("tok123")
            h = Path(__file__).resolve().parents[1] / "bin" / "git-credential-tinyguy"
            run = lambda inp: subprocess.run([str(h), "get"], input=inp, capture_output=True, text=True,
                                             env={"HOME": d, "PATH": "/usr/bin:/bin"}).stdout
            self.assertEqual(run("protocol=https\nhost=github.com\npath=me/x.git\n\n"), "username=x-access-token\npassword=tok123\n")
            self.assertEqual(run("protocol=https\nhost=github.com\npath=me/other.git\n\n"), "")   # falls through to gh
            self.assertEqual(run("protocol=https\nhost=gitlab.com\npath=me/x.git\n\n"), "")


class SharedGitHubTokenTests(unittest.TestCase):
    """Shared GitHub tokens: added by admins, kept in /etc/tinyguy/github (root:dev 640), used
    for a repository by anyone without a token of their own covering it."""
    TID, MINE = "aaaaaaaaaaaa", "bbbbbbbbbbbb"
    TOKEN = "github_pat_" + "S1_x" * 20

    def setUp(self):
        from unittest import mock
        from tinyguy import provision
        self.p, self.mock = provision, mock
        self.d = tempfile.TemporaryDirectory()
        root = self.root = Path(self.d.name)
        (root / "m.toml").write_text('domain = "example.com"\nusers = true\nadmin_account = "tinyguy"\n'
                                     '[[project]]\nname = "web"\nrepo = "O/web"\nhost = "web"\n'
                                     '[[project]]\nname = "api"\nrepo = "O/api"\nhost = "api"\n')
        self.reg = root / "users.json"
        usr.Registry([usr.User("pat@example.com", "pat", "member", "active"),
                      usr.User("alice@example.com", "alice", "admin", "active")], self.reg).save()
        self.gdir = root / "github"
        self.homes = root / "homes"
        self.relinked = []
        self.audit = mock.Mock()
        self.patches = [mock.patch.object(provision, "GITHUB_DIR", self.gdir),
                        mock.patch.object(provision, "audit", self.audit),
                        mock.patch.object(provision, "account_exists", return_value=True),
                        mock.patch.object(provision, "run_as", side_effect=inline_run_as),
                        mock.patch.object(provision.Helper, "_gh_dir", lambda h, u: self.homes / u.unix / "github"),
                        mock.patch.object(provision.grp, "getgrnam", return_value=mock.Mock(gr_gid=os.getgid())),
                        mock.patch.object(provision, "as_user", return_value=subprocess.CompletedProcess([], 0, "", "")),
                        mock.patch("os.chown")]
        for x in self.patches:
            x.start()
        inline_run_as.calls.clear()
        self.h = provision.Helper(load_config=lambda: cfg.load(root / "m.toml"), registry_path=self.reg)

    def tearDown(self):
        for x in self.patches:
            x.stop()
        self.d.cleanup()

    def user(self, login):
        return usr.Registry.load(self.reg).by_login(login)

    def mine(self, unix, meta, values=None):
        d = self.homes / unix / "github"
        (d / "tokens").mkdir(parents=True, exist_ok=True)
        (d / "tokens.json").write_text(json.dumps(meta))
        for tid, v in (values or {}).items():
            (d / "tokens" / tid).write_text(v)

    def test_only_admins_add_share_recheck_or_remove_a_shared_token(self):
        h = self.p.Helper(load_config=lambda: cfg.load(self.root / "m.toml"), registry_path=self.reg, dry_run=True)
        for req in ({"op": "github_add", "token": self.TOKEN, "name": "machine", "shared": True},
                    {"op": "github_remove", "id": self.TID, "shared": True},
                    {"op": "github_recheck", "id": self.TID, "shared": True},
                    {"op": "github_share", "id": self.TID, "shared": True}):
            for login, role in (("pat@example.com", "member"),     # a member
                                ("pat@example.com", "admin"),      # a member, whatever the request says
                                ("alice@example.com", "member")):  # an admin viewing as a member
                with self.subTest(op=req["op"], login=login, role=role), self.assertRaises(self.p.Refused):
                    h.handle({**req, "login": login, "role": role})
            self.assertTrue(h.handle({**req, "login": "alice@example.com", "role": "admin"})["ok"])
        # A token of one's own: anyone
        self.assertTrue(h.handle({"op": "github_add", "login": "pat@example.com", "role": "member",
                                  "token": self.TOKEN, "name": "mine"})["ok"])

    def test_welcome_github_step_with_a_shared_token(self):
        # The GitHub step: done with their own gh login, or when every repository on the list has a
        # token their copies use (a shared one, or their own); the shared ones in use are named.
        def status(gh_login, shared, mine=None):
            (self.gdir).mkdir(parents=True, exist_ok=True)
            (self.gdir / "shared.json").write_text(json.dumps(shared))
            self.mine("pat", mine or {})
            def as_user(unix, cmd, **kw):
                if cmd[:3] == ["gh", "auth", "status"]:
                    return subprocess.CompletedProcess(cmd, 0 if gh_login else 1, "", "")
                if cmd[:3] == ["gh", "api", "user"]:
                    return subprocess.CompletedProcess(cmd, 0, "pat-gh\t42\tPat\n", "")
                return subprocess.CompletedProcess(cmd, 0, "", "")
            with self.mock.patch.object(self.p, "as_user", side_effect=as_user), \
                    self.mock.patch.object(self.p.Helper, "_home", return_value=self.homes / "pat"), \
                    self.mock.patch.object(self.p.Helper, "_kinds", return_value=["file", "file"]):
                return self.h.handle({"op": "status", "login": "pat@example.com"})
        both = {self.TID: {"name": "machine", "added": 1, "repos": ["O/api", "O/web"]}}
        s = status(False, both)
        self.assertTrue(s["steps"]["github"])
        self.assertEqual(s["github_shared"], [{"repo": "O/api", "name": "machine"}, {"repo": "O/web", "name": "machine"}])
        self.assertEqual(s["github_uncovered"], [])
        self.assertNotIn("github_noreply", s, "the shared token's GitHub account isn't theirs")
        # One repository not covered: their own token is still needed
        s = status(False, {self.TID: {"name": "machine", "added": 1, "repos": ["O/api"]}})
        self.assertFalse(s["steps"]["github"])
        self.assertEqual((s["github_shared"], s["github_uncovered"]), ([{"repo": "O/api", "name": "machine"}], ["O/web"]))
        # ... or covered by a token of their own
        s = status(False, {self.TID: {"name": "machine", "added": 1, "repos": ["O/api"]}},
                   {self.MINE: {"name": "pat's", "added": 2, "repos": ["O/web"]}})
        self.assertTrue(s["steps"]["github"])
        self.assertEqual(s["github_shared"], [{"repo": "O/api", "name": "machine"}])
        # No shared token, no gh login: not done; their gh login: done, and filled in from GitHub
        s = status(False, {})
        self.assertEqual((s["steps"]["github"], s["github_shared"]), (False, []))
        s = status(True, both)
        self.assertTrue(s["steps"]["github"])
        self.assertEqual(s["github_noreply"], "42+pat-gh@users.noreply.github.com")
        self.assertEqual(s["github_shared"], [{"repo": "O/api", "name": "machine"}, {"repo": "O/web", "name": "machine"}])

    def test_own_token_first_then_shared_then_none(self):
        meta = {"m1": {"added": 5, "repos": ["O/web"]}}
        shared = {"s1": {"added": 1, "repos": ["O/web", "O/api"]}, "s2": {"added": 2, "repos": ["O/api"]}}
        pick = self.p.Helper.gh_pick(meta, shared)
        self.assertEqual(pick, {"O/web": ("m1", False),       # your own, when one covers it
                                "O/api": ("s2", True)})       # else the newest shared one; else none
        self.assertEqual(self.p.Helper.gh_pick({}, {}), {})

    def test_links_point_at_the_shared_value_and_are_made_as_the_person(self):
        u = self.user("pat@example.com")
        sdir = str(self.gdir / "tokens")
        with self.mock.patch.object(self.p, "as_user", return_value=subprocess.CompletedProcess([], 0, "", "")) as au:
            self.h._gh_relink(u, {self.MINE: {"added": 3, "repos": ["O/web"]}},
                              {self.TID: {"added": 1, "repos": ["O/web", "O/api", "../../etc"]}})
            self.assertFalse(au.called, "someone with a token of their own: git's helper is already set up")
            link = self.homes / "pat" / "github" / "repo"
            self.assertEqual(os.readlink(link / "O__web.token"), f"../tokens/{self.MINE}")
            self.assertEqual(os.readlink(link / "O__api.token"), f"{sdir}/{self.TID}")
            self.assertEqual(sorted(x.name for x in link.iterdir()), ["O__api.token", "O__web.token"])
            # The shared token removed, pat's own removed: no links left
            self.h._gh_relink(u, {}, {})
            self.assertEqual(list(link.iterdir()), [])
            # Only a shared token: git's credential helper is set up for them
            self.h._gh_relink(u, {}, {self.TID: {"added": 1, "repos": ["O/web"]}})
            self.assertIn(self.p.Helper.GIT_SETUP_SCRIPT, au.call_args.args[1])
            self.assertEqual(au.call_args.args[0], "pat")
        self.assertEqual({c[0] for c in inline_run_as.calls if c[1] == "u_relink"}, {"pat"})

    def test_add_list_and_remove_a_shared_token(self):
        alice = self.user("alice@example.com")
        self.mine("pat", {self.MINE: {"name": "pat's", "added": 9, "repos": ["O/web"]}})
        covers = {"O/api": "read and write", "O/web": "read and write"}
        with self.mock.patch.object(self.p.Helper, "_gh_identify", return_value=("tg-machine", "2027-03-01 00:00:00 UTC")), \
                self.mock.patch.object(self.p.Helper, "_gh_cover", return_value=covers), \
                self.mock.patch.object(self.p, "as_user", return_value=subprocess.CompletedProcess([], 0, "", "")):
            r = self.h.handle({"op": "github_add", "login": alice.login, "role": "admin", "token": self.TOKEN,
                               "name": "machine", "shared": True})
            self.assertTrue(r["ok"])
            tid = hashlib.sha256(self.TOKEN.encode()).hexdigest()[:12]
            value = self.gdir / "tokens" / tid
            self.assertEqual(value.read_text(), self.TOKEN)
            self.assertEqual(oct(value.stat().st_mode & 0o777), "0o640")
            self.assertEqual(oct((self.gdir / "shared.json").stat().st_mode & 0o777), "0o600")
            self.assertEqual(oct((self.gdir / "tokens").stat().st_mode & 0o777), "0o750")
            os.chown.assert_any_call(value.with_name(f".{tid}.tmp"), 0, os.getgid())     # root:dev
            saved = json.loads((self.gdir / "shared.json").read_text())[tid]
            self.assertEqual((saved["owner"], saved["login"], saved["repos"]), ("alice@example.com", "tg-machine", ["O/api", "O/web"]))
            self.assertFalse((self.homes / "alice" / "github" / "tokens" / tid).exists(), "kept outside every home")
            # Everyone's links: pat's own token for web, the shared one for api; alice's, the shared one for both
            pat_links = self.homes / "pat" / "github" / "repo"
            self.assertEqual(os.readlink(pat_links / "O__web.token"), f"../tokens/{self.MINE}")
            self.assertEqual(os.readlink(pat_links / "O__api.token"), f"{self.gdir}/tokens/{tid}")
            self.assertEqual(os.readlink(self.homes / "alice" / "github" / "repo" / "O__web.token"), f"{self.gdir}/tokens/{tid}")
            self.assertIn("add shared", self.audit.call_args.args[1])

            ls = self.h.handle({"op": "github_list", "login": "pat@example.com", "role": "member"})
            self.assertFalse(ls["admin"])
            self.assertEqual([(t["id"], t["name"], t["login"], t["expires"], t["repos"], t["can_manage"]) for t in ls["shared"]],
                             [(tid, "machine", "tg-machine", "2027-03-01 00:00:00 UTC", ["O/api", "O/web"], False)])
            self.assertEqual([t["id"] for t in ls["tokens"]], [self.MINE])
            self.assertEqual(ls["repos"], [{"repo": "O/api", "using": tid, "shared": True, "name": "machine"},
                                           {"repo": "O/web", "using": self.MINE, "shared": False, "name": "pat's"}])
            self.assertNotIn(self.TOKEN, json.dumps(ls), "never the value")
            ls = self.h.handle({"op": "github_list", "login": "alice@example.com", "role": "admin"})
            self.assertTrue(ls["admin"])
            self.assertEqual([(t["can_manage"], t["can_unshare"], t["mine"]) for t in ls["shared"]], [(True, True, True)])

            # The project list: pat reaches both repositories; a clone of api needs no gh login of theirs
            self.assertEqual(self.h.gh_access(self.user("pat@example.com")), ["O/api", "O/web"])
            self.assertEqual(self.h._gh_ready(self.user("pat@example.com"), "O/api"), {"GH_TOKEN": self.TOKEN})
            self.assertEqual(self.h._gh_ready(self.user("pat@example.com"), "O/web"), {},
                             "their own token's file is gone: gh's login")
            self.mine("pat", {self.MINE: {"name": "pat's", "added": 9, "repos": ["O/web"]}}, {self.MINE: self.TOKEN[:-2] + "pp"})
            self.assertEqual(self.h._gh_ready(self.user("pat@example.com"), "o/WEB"), {"GH_TOKEN": self.TOKEN[:-2] + "pp"},
                             "the token their link for it points at: their own")

            self.assertTrue(self.h.handle({"op": "github_remove", "login": alice.login, "role": "admin",
                                           "id": tid, "shared": True})["ok"])
            self.assertFalse(value.exists())
            self.assertEqual(json.loads((self.gdir / "shared.json").read_text()), {})
            self.assertEqual(os.readlink(pat_links / "O__web.token"), f"../tokens/{self.MINE}", "back to their own")
            self.assertFalse(os.path.lexists(pat_links / "O__api.token"), "or to none")
            self.assertFalse(os.path.lexists(self.homes / "alice" / "github" / "repo" / "O__web.token"))
            self.assertIn("remove shared", self.audit.call_args.args[1])
            with self.assertRaises(self.p.Refused):
                self.h.handle({"op": "github_remove", "login": alice.login, "role": "admin", "id": tid, "shared": True})

    def test_no_shared_token_no_gh_login_is_refused(self):
        with self.mock.patch.object(self.p, "as_user", return_value=subprocess.CompletedProcess([], 1, "", "not logged in")):
            with self.assertRaisesRegex(self.p.Refused, "isn't set up yet"):
                self.h._gh_ready(self.user("pat@example.com"), "O/web")

    def test_share_and_make_private_move_the_value(self):
        alice = self.user("alice@example.com")
        self.mine("alice", {self.TID: {"name": "machine", "login": "tg", "added": 1, "repos": ["O/web"]}}, {self.TID: self.TOKEN})
        with self.mock.patch.object(self.p, "as_user", return_value=subprocess.CompletedProcess([], 0, "", "")):
            with self.assertRaises(self.p.Refused):         # not hers
                self.h.handle({"op": "github_share", "login": alice.login, "role": "admin", "id": self.MINE, "shared": True})
            self.h.handle({"op": "github_share", "login": alice.login, "role": "admin", "id": self.TID, "shared": True})
            home = self.homes / "alice" / "github"
            self.assertFalse((home / "tokens" / self.TID).exists())
            self.assertEqual(json.loads((home / "tokens.json").read_text()), {})
            self.assertEqual((self.gdir / "tokens" / self.TID).read_text(), self.TOKEN)
            self.assertEqual(json.loads((self.gdir / "shared.json").read_text())[self.TID]["owner"], alice.login)
            self.assertEqual(os.readlink(self.homes / "pat" / "github" / "repo" / "O__web.token"), f"{self.gdir}/tokens/{self.TID}")
            self.assertIn(f"share {self.TID}", self.audit.call_args.args[1])
            self.h.handle({"op": "github_share", "login": alice.login, "role": "admin", "id": self.TID, "shared": False})
            self.assertEqual((home / "tokens" / self.TID).read_text(), self.TOKEN)
            self.assertEqual(json.loads((home / "tokens.json").read_text())[self.TID]["repos"], ["O/web"])
            self.assertFalse((self.gdir / "tokens" / self.TID).exists())
            self.assertFalse(os.path.lexists(self.homes / "pat" / "github" / "repo" / "O__web.token"))
            self.assertIn(f"unshare {self.TID}", self.audit.call_args.args[1])

    def test_daily_recheck_covers_shared_tokens(self):
        self.gdir.mkdir()
        (self.gdir / "tokens").mkdir()
        (self.gdir / "tokens" / self.TID).write_text(self.TOKEN)
        (self.gdir / "shared.json").write_text(json.dumps({self.TID: {"name": "machine", "owner": "alice@example.com",
                                                                     "owner_unix": "alice", "added": 1, "repos": ["O/web"]}}))
        seen = []
        with self.mock.patch.object(self.p.Helper, "_gh_cover",
                                    side_effect=lambda u, repos, token="", tid="": seen.append((u, token)) or
                                    {"O/web": "no access", "O/api": "read and write"}):
            self.assertEqual(self.h.recheck_everyone(), 1)
        self.assertEqual(seen, [("alice", self.TOKEN)], "checked in its owner's account, the value on stdin")
        self.assertEqual(json.loads((self.gdir / "shared.json").read_text())[self.TID]["repos"], ["O/api"])
        self.assertEqual(os.readlink(self.homes / "pat" / "github" / "repo" / "O__api.token"), f"{self.gdir}/tokens/{self.TID}")


class UpgradeTests(unittest.TestCase):
    """Releases, what's newer, and migrations in order (lib/tinyguy/upgrade.py)."""

    def test_versions_and_pending(self):
        from tinyguy import upgrade as up
        self.assertEqual(up.parse_tag("v0.12.3"), (0, 12, 3))
        self.assertIsNone(up.parse_tag("latest"))
        rel = [{"tag": t} for t in ("v0.13.0", "v0.12.1", "v0.12.0", "v0.11.0")]
        self.assertEqual([r["tag"] for r in up.pending(rel, "v0.12.0")], ["v0.13.0", "v0.12.1"])
        self.assertEqual(len(up.pending(rel, "")), 4)             # no release yet: all are newer

    def test_fetch_releases(self):
        import io
        from tinyguy import upgrade as up
        body = json.dumps([
            {"tag_name": "v0.2.0", "name": "v0.2.0", "body": "two", "html_url": "u2", "published_at": "d2"},
            {"tag_name": "v0.10.0", "body": "ten", "html_url": "u10"},
            {"tag_name": "v0.3.0-rc1", "body": "x"},                       # not a release tag
            {"tag_name": "v0.4.0", "draft": True},
            {"tag_name": "v0.5.0", "prerelease": True}]).encode()
        class R(io.BytesIO):
            def __enter__(self): return self
            def __exit__(self, *a): return False
        seen = []
        rel = up.fetch_releases("o/r", opener=lambda req, timeout: (seen.append(req.full_url), R(body))[1])
        self.assertEqual([r["tag"] for r in rel], ["v0.10.0", "v0.2.0"])  # newest first, by number
        self.assertIn("/repos/o/r/releases", seen[0])

    def test_fetch_releases_asks_again_with_the_etag(self):
        import io
        import urllib.error
        from tinyguy import upgrade as up
        body = json.dumps([{"tag_name": "v0.2.0", "body": "two", "html_url": "u2"}]).encode()
        class R(io.BytesIO):
            headers = {"ETag": '"abc"'}
            def __enter__(self): return self
            def __exit__(self, *a): return False
        sent = []
        def unchanged(req, timeout):
            sent.append(req.get_header("If-none-match"))
            raise urllib.error.HTTPError(req.full_url, 304, "Not Modified", {}, None)
        with tempfile.TemporaryDirectory() as d:
            cache = Path(d) / "releases.json"
            up.fetch_releases("o/r", opener=lambda req, timeout: R(body), cache=cache)
            rel = up.fetch_releases("o/r", opener=unchanged, cache=cache)
            self.assertEqual(sent, ['"abc"'])
            self.assertEqual([r["tag"] for r in rel], ["v0.2.0"])     # the kept list
            with self.assertRaises(urllib.error.HTTPError):               # another repository: nothing kept for it
                up.fetch_releases("o/other", opener=unchanged, cache=cache)

    def test_migrations_run_in_order_once(self):
        from tinyguy import upgrade as up
        with tempfile.TemporaryDirectory() as d:
            m, done = Path(d) / "migrations", Path(d) / "done"
            m.mkdir()
            (m / "0002-second.py").write_text("def run(ctx):\n    return 'two'\n")
            (m / "0001-first.py").write_text("def run(ctx):\n    return 'one'\n")
            (m / "README.md").write_text("not a migration")
            self.assertEqual(up.run_migrations(m, done, log=lambda s: None), ["0001-first", "0002-second"])
            self.assertEqual(up.run_migrations(m, done, log=lambda s: None), [])     # done: skipped
            (m / "0003-broken.py").write_text("def run(ctx):\n    raise RuntimeError('disk full')\n")
            (m / "0004-after.py").write_text("def run(ctx):\n    return 'four'\n")
            with self.assertRaises(up.UpgradeError) as e:
                up.run_migrations(m, done, log=lambda s: None)
            self.assertIn("0003-broken.py failed: disk full", str(e.exception))
            self.assertEqual(up.done_ids(done), {"0001", "0002"})                    # stops at the failure

    def test_config_checks_upgrade_table(self):
        base = {"domain": "example.com"}
        cfg.parse({**base, "upgrade": {"channel": "main", "auto": True}})
        for bad in ({"channel": "nightly"}, {"auto": "yes"}, {"when": "daily"}):
            with self.assertRaises(cfg.ConfigError):
                cfg.parse({**base, "upgrade": bad})

    def test_settings(self):
        from tinyguy import upgrade as up
        with tempfile.TemporaryDirectory() as d:
            f = Path(d) / "c.toml"
            f.write_text('domain = "example.com"\n')
            self.assertEqual(up.settings(f), {"channel": "release", "auto": False})  # the defaults
            f.write_text('domain = "example.com"\n[upgrade]\nchannel = "main"\nauto = true\n')
            self.assertEqual(up.settings(f), {"channel": "main", "auto": True})


class HubTests(unittest.TestCase):
    def setUp(self):
        self.now = [1000.0]
        self.hub = server.Hub(clock=lambda: self.now[0])

    def test_screen_mirror_only_while_watched(self):
        h = self.hub
        self.assertFalse(h.page_report("pat", {"path": "/", "html": "<p>x</p>"}))   # nobody watching: dropped
        self.assertNotIn("pat", h.mirror)
        wid = h.start_watch("alice@x", "pat", h.PAGE)
        self.assertTrue(h.page_report("pat", {"path": "/welcome", "vw": 800, "vh": 600, "html": "<p>one</p>"}))
        r = h.page_read("pat", 0, 0, timeout=0)
        self.assertEqual((r["path"], r["html"], r["vw"]), ("/welcome", "<p>one</p>", 800))
        h.page_report("pat", {"pointer": [10, 20]})                                  # a pointer move: no new HTML
        r2 = h.page_read("pat", r["seq"], r["html_seq"], timeout=0)
        self.assertEqual(r2["pointer"], [10, 20])
        self.assertNotIn("html", r2)
        h.stop_watch(wid, "alice@x")
        self.assertFalse(h.page_report("pat", {"html": "<p>two</p>"}))              # watch over: forgotten
        self.assertNotIn("pat", h.mirror)

    def test_watch_presence_modes_and_drawings(self):
        h = self.hub
        wid = h.start_watch("alice@x", "pat", "claude-web")
        seq, evs = h.poll("pat", 0, timeout=0)
        self.assertEqual(evs[-1]["watching"], [{"admin": "alice@x", "session": "claude-web", "mode": "view"}])
        self.assertIsNone(h.beat(wid, "someone@else"))                     # only the admin who started it
        h.beat(wid, "alice@x", "help")
        h.draw(h.watch(wid, "alice@x"), {"kind": "dot", "pts": [[3, 4]]})
        _, evs = h.poll("pat", seq, timeout=0)
        self.assertEqual([e["type"] for e in evs], ["presence", "draw"])
        self.assertEqual(evs[0]["watching"][0]["mode"], "help")
        self.assertEqual((evs[1]["session"], evs[1]["pts"]), ("claude-web", [[3, 4]]))
        self.assertEqual(h.poll("bob", 0, timeout=0)[1], [])               # nobody else's
        h.stop_watch(wid, "alice@x")
        self.assertEqual(h.presence("pat")["watching"], [])

    def test_quiet_after_their_input(self):
        h = self.hub
        self.assertTrue(h.quiet("pat", "home"))
        h.touch("pat", "home")
        self.assertFalse(h.quiet("pat", "home"))
        self.now[0] += 2.1
        self.assertTrue(h.quiet("pat", "home"))

    def test_things_end_by_themselves(self):
        h = self.hub
        wid = h.start_watch("alice@x", "pat", "home")
        h.impersonate("alice@x", {"login": "pat@x", "unix": "pat", "role": "member"})
        self.now[0] += server.Hub.WATCH_TTL + 1
        self.assertIsNone(h.watch(wid, "alice@x"))                             # no heartbeat
        self.assertIsNotNone(h.impersonating("alice@x"))
        self.now[0] += server.Hub.IMPERSONATE_TTL
        self.assertIsNone(h.impersonating("alice@x"))                          # an hour at most
        self.assertEqual(h.presence("pat"), {"type": "presence", "watching": [], "acting": []})


class ContainerAccessTests(unittest.TestCase):
    def test_acl_spec_maps_container_users_into_the_persons_range(self):
        spec = srv.acl_spec(1001, 165536)
        self.assertIn("u:165617:rwX", spec)      # www-data (82, Alpine) -> 165536 + 82 - 1
        self.assertIn("u:165636:rwX", spec)      # nginx (101)
        self.assertIn("u:166534:rwX", spec)      # mysql (999)
        self.assertIn("u:1001:rwX", spec)        # and the person keeps access to what they create
        self.assertTrue(spec.endswith("m::rwX"))  # a file's own mode (say 600) can't cancel it
        self.assertIn(f"u:{165536 + 1001 - 1}:rwX", spec)   # "as me" inside a container (docker run --user $(id -u))


class RunAsTests(unittest.TestCase):
    """provision.run_as: root's file work inside a person's home runs as that person."""

    def setUp(self):
        import getpass
        from tinyguy import provision
        self.p = provision
        self.me = getpass.getuser()

    def test_runs_the_function_in_a_child_and_returns_its_result(self):
        with tempfile.TemporaryDirectory() as d:
            f = Path(d) / "a" / "b" / "token"
            self.assertIsNone(self.p.run_as(self.me, self.p.u_write, str(f), "secret", 0o600))
            self.assertEqual(f.read_text(), "secret")
            self.assertEqual(f.stat().st_mode & 0o777, 0o600)
            self.assertEqual(f.parent.stat().st_mode & 0o777, 0o700)     # umask 077, folders 700
            self.assertEqual(self.p.run_as(self.me, self.p.u_kinds, [str(f), str(f.parent), d + "/nope"]),
                             ["file", "dir", ""])
            self.assertEqual(self.p.run_as(self.me, self.p.u_read_text, str(f)), "secret")
            with self.assertRaises(self.p.AsUserError):         # the child's exception, reported
                self.p.run_as(self.me, self.p.u_relink, str(f), {}, "x")

    def test_only_module_level_functions(self):
        with self.assertRaises(ValueError):
            self.p.run_as(self.me, lambda: 1)

    def test_drops_to_the_persons_ids_as_root(self):
        from unittest import mock
        pw = mock.Mock(pw_uid=1002, pw_gid=1003, pw_dir="/home/pat")
        seen = {}

        def fake_run(cmd, **kw):
            seen.update(kw, cmd=cmd)
            return subprocess.CompletedProcess(cmd, 0, '{"ok": true, "value": 7}', "")
        with mock.patch("pwd.getpwnam", return_value=pw), mock.patch("os.geteuid", return_value=0), \
                mock.patch("os.getgrouplist", return_value=[1003, 27]), \
                mock.patch.object(self.p.subprocess, "run", side_effect=fake_run):
            self.assertEqual(self.p.run_as("pat", self.p.u_kinds, ["/home/pat/x"]), 7)
        self.assertEqual((seen["user"], seen["group"], seen["extra_groups"]), (1002, 1003, [1003, 27]))
        self.assertEqual((seen["umask"], seen["cwd"]), (0o077, "/"))
        self.assertIn("-I", seen["cmd"])                               # nothing from their environment is imported
        self.assertEqual(seen["cmd"][-2:], ["tinyguy.provision", "u_kinds"])
        self.assertEqual(json.loads(seen["input"]), [["/home/pat/x"]])
        self.assertEqual(seen["env"]["HOME"], "/home/pat")
        self.assertNotIn("PYTHONPATH", seen["env"])
        with mock.patch("pwd.getpwnam", return_value=pw), mock.patch("os.geteuid", return_value=0), \
                mock.patch("os.getgrouplist", return_value=[]), mock.patch.object(
                    self.p.subprocess, "run",
                    return_value=subprocess.CompletedProcess([], 0, '{"ok": false, "type": "Refused", "error": "no"}', "")):
            with self.assertRaises(self.p.Refused):
                self.p.run_as("pat", self.p.u_kinds, [])
        with mock.patch("pwd.getpwnam", return_value=pw), mock.patch("os.geteuid", return_value=1000):
            with self.assertRaises(self.p.AsUserError):                 # not root, not them
                self.p.run_as("pat", self.p.u_kinds, [])

    def test_link_folders_dont_touch_what_isnt_a_link_of_ours(self):
        with tempfile.TemporaryDirectory() as d:
            folder = Path(d) / "repo"
            folder.mkdir()
            (folder / "mine.token").write_text("theirs")                  # a real file: left alone
            (folder / "old.token").symlink_to("../tokens/aaaaaaaaaaaa")   # ours, no longer wanted
            (folder / "other").symlink_to("/etc/passwd")                   # not ours: left alone
            self.p.u_relink(str(folder), {"mine.token": "../tokens/x", "new.token": "../tokens/bbbbbbbbbbbb",
                                          "../escape": "../tokens/c"}, "../tokens/")
            self.assertEqual((folder / "mine.token").read_text(), "theirs")
            self.assertFalse((folder / "old.token").is_symlink())
            self.assertEqual(os.readlink(folder / "new.token"), "../tokens/bbbbbbbbbbbb")
            self.assertEqual(os.readlink(folder / "other"), "/etc/passwd")
            self.assertFalse((Path(d) / "escape").exists())
            (folder / "a__b.token").write_text("dp.st.x")
            (folder / "c__d.token").symlink_to(str(folder / "a__b.token"))
            self.assertEqual([x[:2] for x in self.p.u_read_files(str(folder), "*__*.token")], [["a__b.token", "dp.st.x"]])


class RootStaysOutOfHomesTests(unittest.TestCase):
    """The helper's operations inside a home go through run_as, as that home's person."""

    def setUp(self):
        from unittest import mock
        from tinyguy import provision
        self.p, self.mock = provision, mock
        self.d = tempfile.TemporaryDirectory()
        self.root = root = Path(self.d.name)
        (root / "m.toml").write_text('domain = "example.com"\nusers = true\nadmin_account = "tinyguy"\n')
        self.reg = root / "users.json"
        usr.Registry([usr.User("pat@example.com", "pat", "member", "active"),
                      usr.User("x@example.com", "x-pat", "member", "active"),
                      usr.User("alice@example.com", "alice", "admin", "active")], self.reg).save()
        for unix in ("pat", "x-pat", "alice"):
            plist(unix, {"project": [{"name": "web", "repo": "O/web"}, {"name": "web-x", "repo": "O/web"}]}, root / "lists")
        self.h = provision.Helper(load_config=lambda: cfg.load(root / "m.toml"), registry_path=self.reg,
                                  lists_dir=root / "lists")
        self.runs, self.cmds = [], []

        def run_as(unix, fn, *args, timeout=120):
            self.runs.append((unix, fn.__name__, args))
            return {"u_kinds": lambda: ["dir"] * len(args[0]), "u_recipe": lambda: {"kind": "command", "source": "", "proxy_host": True},
                    "u_copy_facts": lambda: {"git": True, "repo": "O/web", "branch": "main", "declared": {}, "error": ""},
                    "u_read_text": lambda: None, "u_read_json": lambda: None}.get(fn.__name__, lambda: None)()

        def getpw(name):
            return mock.Mock(pw_dir=f"/home/{name}", pw_uid={"pat": 1002, "x-pat": 1003}.get(name, 1001), pw_gid=1002)
        self.patches = [mock.patch.object(provision, "run_as", side_effect=run_as),
                        mock.patch.object(provision, "as_user", return_value=subprocess.CompletedProcess([], 0, "", "")),
                        mock.patch.object(provision, "audit"), mock.patch("pwd.getpwnam", side_effect=getpw),
                        mock.patch.object(provision, "account_exists", return_value=True),
                        mock.patch.object(provision, "SERVE_DB", root / "serve.json"),
                        mock.patch.object(provision, "OPTIONS_DB", root / "options.json"),
                        mock.patch.object(provision.Helper, "_linger"),
                        mock.patch.object(provision.subprocess, "run",
                                          side_effect=lambda cmd, **kw: self.cmds.append(cmd) or subprocess.CompletedProcess(cmd, 0, "", "")),
                        # anything that changes owners or modes in a home would show up here
                        mock.patch("os.chown", side_effect=AssertionError("root chowned a path")),
                        mock.patch("os.lchown", side_effect=AssertionError("root chowned a path"))]
        for x in self.patches:
            x.start()

    def tearDown(self):
        for x in self.patches:
            x.stop()
        self.d.cleanup()

    def test_github_token_files_are_written_and_linked_as_the_person(self):          # C3, L2
        u = usr.User("pat@example.com", "pat", "member", "active")
        self.h._gh_write(u, "tokens/0123456789ab", "github_pat_x")
        self.h._gh_relink(u, {"0123456789ab": {"repos": ["O/web", "../../etc"], "added": 1}})
        self.assertEqual([(r[0], r[1]) for r in self.runs], [("pat", "u_write"), ("pat", "u_relink")])
        self.assertEqual(self.runs[0][2][0], "/home/pat/.config/tinyguy/github/tokens/0123456789ab")
        self.assertEqual(self.runs[1][2][1], {"O__web.token": "../tokens/0123456789ab"})   # bad names dropped

    def test_recheck_reads_the_token_as_the_person(self):                              # H1
        u = usr.User("pat@example.com", "pat", "member", "active")
        with self.mock.patch.object(self.p.Helper, "_gh_meta", return_value={"0123456789ab": {"repos": [], "added": 1}}):
            self.h.github_recheck(u)
        script = [c for c in self.p.as_user.call_args_list if self.p.Helper.GH_CHECK_SCRIPT in c.args[1]]
        args = script[0].args[1]
        self.assertEqual(args[args.index("chk") + 1:], ["0123456789ab", "O/web"])
        self.assertIsNone(script[0].kwargs.get("stdin"), "root passes no token: the script reads the person's file")
        self.assertIn('cat -- "$HOME/.config/tinyguy/github/tokens/$1"', self.p.Helper.GH_CHECK_SCRIPT)

    def test_serve_grants_access_as_the_person_and_routes_with_sign_in(self):         # H2, H4
        self.h.handle({"op": "serve", "login": "pat@example.com", "name": "web", "on": "on"})
        self.assertIn(("pat", "u_grant_containers"), [(r[0], r[1]) for r in self.runs])
        self.assertFalse(any(c and c[0] == "setfacl" for c in self.cmds), "root runs no setfacl")
        routes = [r for r in self.runs if r[1] == "u_write" and r[2][0].endswith("copies.caddy")]
        self.assertEqual(routes[0][0], "tinyguy")              # the machine account's file, written as it
        text = routes[0][2][1]
        block = text[text.index("handle @copy_web_pat {"):]
        order = [block.index(x) for x in ("route {", "request_header -X-Tailnet-User", "request_header -X-Tinyguy-Actor",
                                          "forward_auth {$DASH_UPSTREAM}", "uri /auth?route=site",
                                          "copy_headers X-Tailnet-User X-Tinyguy-User X-Tinyguy-Role", "reverse_proxy 127.0.0.1:")]
        self.assertEqual(order, sorted(order))
        for h in ("X-Tailnet-Device", "X-Tinyguy-User", "X-Tinyguy-Role"):
            self.assertIn(f"request_header -{h}\n", block)

    def test_site_names_that_collide_are_refused(self):                               # M5
        self.h.handle({"op": "serve", "login": "pat@example.com", "name": "web-x", "on": "on"})      # web-x-pat
        with self.assertRaises(self.p.Refused) as e:
            self.h.handle({"op": "serve", "login": "x@example.com", "name": "web", "on": "on"})      # web-x-pat too
        self.assertIn("already used by pat's copy web-x", str(e.exception))
        with self.assertRaises(self.p.Refused):     # and x-pat can't take it down either
            self.h.handle({"op": "serve", "login": "x@example.com", "name": "web", "on": "off"})
        self.assertIn("web-x-pat", json.loads((self.root / "serve.json").read_text())["sites"])

    def test_clone_log_is_opened_by_the_script_as_the_person(self):                   # C4
        with self.mock.patch.object(self.p.Helper, "_kinds", return_value=[""]), \
                self.mock.patch.object(self.p.Helper, "_copies_present", return_value=[]), \
                self.mock.patch.object(self.p.Helper, "claude_ready", return_value=False), \
                self.mock.patch.object(self.p.subprocess, "run",
                                       side_effect=lambda cmd, **kw: self.cmds.append(cmd) or subprocess.CompletedProcess(
                                           cmd, 1 if cmd[:2] == ["systemctl", "is-active"] else 0, "", "")):
            self.h.handle({"op": "clone", "login": "pat@example.com", "name": "web"})
        cmd = next(c for c in self.cmds if c[0] == "systemd-run")
        self.assertIn("--uid=1002", cmd)
        self.assertFalse(any("Standard" in c for c in cmd if c.startswith("--property")))

    def test_groups_move_only_their_own_copies(self):                                 # M3
        with self.mock.patch.object(self.p.Helper, "_on_disk", return_value=set()):     # (u_kinds says "dir" to all here)
            r = self.h.handle({"op": "group_create", "login": "pat@example.com", "label": "G", "projects": ["web", "web-x"]})
        self.assertTrue(r["ok"])
        self.assertEqual({c.args[0] for c in self.p.as_user.call_args_list}, {"pat"}, "render runs as them only")
        self.assertEqual([g.name for g in lists.load("pat", self.root / "lists").groups], ["g"])
        self.assertEqual(lists.load("alice", self.root / "lists").groups, ())
        self.p.as_user.reset_mock()
        self.h.handle({"op": "group_remove", "login": "pat@example.com", "name": "g"})
        self.assertEqual({c.args[0] for c in self.p.as_user.call_args_list}, {"pat"})

    def test_revoke_stops_what_they_run(self):                                        # M4
        (self.root / "serve.json").write_text(json.dumps({"slots": {}, "sites": {
            "web-pat": {"unix": "pat", "copy": "web", "port": 20000},
            "web-alice": {"unix": "alice", "copy": "web", "port": 21000}}}))
        ddir = self.root / "doppler"
        ddir.mkdir()
        (ddir / "tokens.json").write_text(json.dumps({"t1": {"id": "t1", "name": "web", "owner": "pat@example.com",
                                                             "owner_unix": "pat", "shared": True, "repos": ["O/web"],
                                                             "created": 1}}))
        with self.mock.patch.object(srv, "DOPPLER_DIR", ddir), \
                self.mock.patch.object(self.p.Helper, "_write_value"), self.mock.patch.object(self.p.Helper, "_relink"):
            r = self.h.handle({"op": "revoke", "actor": "alice@example.com", "role": "admin", "login": "pat@example.com"})
        self.assertEqual(list(json.loads((self.root / "serve.json").read_text())["sites"]), ["web-alice"])
        self.assertFalse(json.loads((ddir / "tokens.json").read_text())["t1"]["shared"])
        for want in (["loginctl", "disable-linger", "pat"], ["systemctl", "stop", "user@1002.service"],
                     ["systemctl", "disable", "--now", "tinyguy-term@pat.service"],
                     ["usermod", "--lock", "--expiredate", "1", "pat"], ["pkill", "-KILL", "-u", "pat"]):
            self.assertIn(want, self.cmds)
        self.assertLess(self.cmds.index(["usermod", "--lock", "--expiredate", "1", "pat"]),
                        self.cmds.index(["systemctl", "stop", "user@1002.service"]))
        self.assertTrue(r["ok"])


class HardeningTests(unittest.TestCase):
    def test_scripts_scan_skips_links_and_stays_shallow(self):                        # L1
        with tempfile.TemporaryDirectory() as d:
            docker = Path(d) / "docker"
            (docker / "lib" / "deep").mkdir(parents=True)
            (docker / "up").write_text("doppler run --project web --config dev -- x\n")
            (docker / "up").chmod(0o755)
            (docker / "lib" / "a.sh").write_text("doppler run -p api -c prd -- y\n")
            (docker / "lib" / "deep" / "b.sh").write_text("doppler run -p deep -c x -- z\n")
            (docker / "root").symlink_to("/")
            (docker / "s.sh").symlink_to("/etc/hosts")
            text = srv._folder_scripts(docker)
            self.assertIn("--project web", text)
            self.assertIn("-p api", text)
            self.assertNotIn("-p deep", text)            # deeper than one level below
            self.assertNotIn("localhost", text)          # a linked file isn't read
            self.assertEqual(srv._folder_scripts(docker, limit=0), "")   # an entry limit, whatever the folder holds

    def test_port_listeners(self):                                                    # M5 (port squatting)
        from tinyguy import provision
        table = ("  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
                 "   0: 0100007F:4E20 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1003        0 1 1\n"
                 "   1: 0100007F:4E21 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1002        0 2 1\n"
                 "   2: 0100007F:4E20 0100007F:9C40 01 00000000:00000000 00:00000000 00000000  1002        0 3 1\n")
        self.assertEqual(provision.listeners_in(table, 20000), [1003])     # LISTEN only
        self.assertEqual(provision.listeners_in(table, 20001), [1002])
        self.assertEqual(provision.listeners_in(table, 1), [])

    def test_helper_shells_skip_profiles(self):                                       # H1
        from unittest import mock
        from tinyguy import provision
        pw = mock.Mock(pw_uid=1002, pw_gid=1002, pw_dir="/home/pat", pw_shell="/bin/bash")
        with mock.patch("pwd.getpwnam", return_value=pw), mock.patch("grp.getgrall", return_value=[]), \
                mock.patch.object(provision.subprocess, "run") as run:
            provision.as_user("pat", ["gh", "auth", "login", "--with-token"], stdin="tok")
        cmd, kw = run.call_args.args[0], run.call_args.kwargs
        self.assertEqual(cmd[:4], ["bash", "--noprofile", "--norc", "-c"])
        self.assertTrue(kw["env"]["PATH"].startswith("/usr/local/bin:/usr/bin:/bin:"))
        self.assertTrue(kw["env"]["PATH"].endswith("/home/pat/.local/bin"))

    def test_users_cli_revoke_stops_their_things(self):                               # M4
        import contextlib
        import io
        from unittest import mock
        from tinyguy import provision
        with tempfile.TemporaryDirectory() as d:
            ufile = Path(d) / "users.json"
            usr.Registry([usr.User("pat@example.com", "pat", "member", "active"),
                          usr.User("al@example.com", "al", "admin", "active")], ufile).save()
            conf = Path(d) / "m.toml"
            conf.write_text('domain = "example.com"\n')
            (Path(d) / "projects.d").mkdir()
            (Path(d) / "groups.d").mkdir()
            # usr.main reads the config (cfg.load: the file, projects.d and groups.d): all of them here.
            with mock.patch.dict(os.environ, {"TINYGUY_CONFIG": str(conf)}), \
                    mock.patch.object(cfg, "PROJECTS_D", Path(d) / "projects.d"), \
                    mock.patch.object(cfg, "GROUPS_D", Path(d) / "groups.d"), \
                    mock.patch.object(usr, "USERS_FILE", ufile), mock.patch("os.geteuid", return_value=0), \
                    mock.patch.object(usr, "_audit"), \
                    mock.patch.object(provision.Helper, "stop_person", return_value=["sites off: web-pat"]) as stop, \
                    contextlib.redirect_stdout(io.StringIO()) as out:
                self.assertEqual(usr.main(["revoke", "pat@example.com"]), 0)
            self.assertEqual(stop.call_args.args[0].unix, "pat")
            self.assertIn("sites off: web-pat", out.getvalue())


class WatchPollLoopTests(unittest.TestCase):
    """A page's watch poll: the first call (since=0) is answered at once; every later call
    waits for news. The counter it hands back is never 0, so a page that has seen no events
    doesn't ask with since=0 again and again (a dashboard tab did ~17 requests a second)."""

    def test_counter_never_zero_and_later_calls_wait(self):
        now = [1000.0]
        hub = server.Hub(clock=lambda: now[0])
        self.assertGreaterEqual(hub.seq, 1)
        waited = []

        def wait(t):
            waited.append(t)
            now[0] += t
        hub.cond.wait = wait
        seq, events = hub.poll("alice", hub.seq, timeout=25.0)
        self.assertEqual(events, [])
        self.assertGreaterEqual(sum(waited), 25.0)      # it waited the whole time for news
        self.assertGreaterEqual(seq, 1)

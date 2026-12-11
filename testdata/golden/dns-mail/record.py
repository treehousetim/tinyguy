#!/usr/bin/env python3.12
"""Record golden fixtures for the Go port: what the Python dns, dnsjob, dnsprovider and
mail modules do, as data.

    python3.12 testdata/golden/dns-mail/record.py

Writes dns.json, dnsprovider.json, dnsprovider_clients.json, dnsjob.json and mail.json
next to this file. Hermetic: tests/hermetic.py sets every TINYGUY_* path to a temporary
folder; HTTP (urllib.request.urlopen), subprocesses (subprocess.run / Popen where a
system tool would run), the clock and host names are replaced as each case's "setup"
says. Nothing touches the network, root's files or the real home.

Conventions in the fixtures (also in each file's "conventions"):
  - "$TMP" stands for the case's temporary folder, "$REPO" for the checkout's root.
  - A case's "setup.http_answers" are the answers urlopen gives, in order:
      {"json": X}                    200 with JSON body X
      {"http_error": N, "body": S}   urllib.error.HTTPError with status N and body S
      {"url_error": S}               urllib.error.URLError(S)
    and "requests" lists what was sent: method, url, JSON body (or null), headers.
  - "output": the lines handed to an out= callback (or printed), in order.
  - Errors: {"type", "message"}; DnsApiError adds "status" and "detail"; SystemExit's
    message is str(its code).
  - Bytes are {"base64": "..."}.
  - Dicts keyed by tuples (dns.plan's wanted) are given as [[key...], value] pairs.
"""

from __future__ import annotations

import base64
import contextlib
import dataclasses
import io
import json
import os
import stat
import subprocess
import sys
import tempfile
import time
import urllib.error
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
sys.path.insert(0, str(ROOT / "lib"))
sys.path.insert(0, str(ROOT / "tests"))
import hermetic  # noqa: E402,F401

os.environ["TZ"] = "UTC"
time.tzset()

from tinyguy import config as cfg  # noqa: E402
from tinyguy import dns  # noqa: E402
from tinyguy import dnsjob  # noqa: E402
from tinyguy import dnsprovider as dp  # noqa: E402
from tinyguy import mail  # noqa: E402

REPO = str(ROOT)
NOW = 1767225600  # 2026-01-01 00:00:00 UTC, the clock where a case fixes it

CONVENTIONS = __doc__.split("Conventions in the fixtures (also in each file's \"conventions\"):\n")[1].strip()

# ------------------------------------------------------------------ helpers

_tmp_stack: list[str] = []


@contextlib.contextmanager
def tmpdir():
    with tempfile.TemporaryDirectory(dir=hermetic.TMP) as d:
        real = str(Path(d).resolve())
        _tmp_stack.append(d)
        _tmp_stack.append(real)
        yield Path(d)   # kept on the stack: results are normalized after the folder is gone


def subst(s: str) -> str:
    for t in sorted(_tmp_stack, key=len, reverse=True):
        s = s.replace(t, "$TMP")
    s = s.replace(str(hermetic.TMP.resolve()), "$HERMETIC").replace(str(hermetic.TMP), "$HERMETIC")
    return s.replace(REPO, "$REPO")


def norm(x):
    from email.message import EmailMessage
    if isinstance(x, dict):
        return {str(norm(k)) if not isinstance(k, str) else subst(k): norm(v) for k, v in x.items()}
    if isinstance(x, (list, tuple)):
        return [norm(v) for v in x]
    if isinstance(x, (set, frozenset)):
        return sorted(norm(v) for v in x)
    if isinstance(x, Path):
        return subst(str(x))
    if isinstance(x, str):
        return subst(x)
    if isinstance(x, (bytes, bytearray)):
        return {"base64": base64.b64encode(bytes(x)).decode()}
    if isinstance(x, EmailMessage):
        return {"email": subst(x.as_string())}
    if dataclasses.is_dataclass(x) and not isinstance(x, type):
        return {f.name: norm(getattr(x, f.name)) for f in dataclasses.fields(x)}
    if isinstance(x, type):
        return {"class": x.__name__}
    if hasattr(x, "pattern") and hasattr(x, "match"):
        return {"regex": x.pattern}
    if x is None or isinstance(x, (bool, int, float)):
        return x
    return {"repr": subst(repr(x))}


def err(e: BaseException) -> dict:
    if isinstance(e, SystemExit):
        out = {"type": "SystemExit", "message": subst(str(e.code))}
    else:
        out = {"type": type(e).__name__, "message": subst(str(e))}
    if isinstance(e, dp.DnsApiError):
        out["status"] = e.status
        out["detail"] = subst(e.detail)
    return out


class Http:
    """urlopen replaced: each call takes the next answer; the requests are kept."""

    def __init__(self, answers):
        self.answers = list(answers or [])
        self.requests = []

    def urlopen(self, req, timeout=None):
        body = req.data
        try:
            body = json.loads(body) if body else None
        except ValueError:
            body = {"raw": body.decode(errors="replace")}
        self.requests.append({"method": req.get_method(), "url": req.full_url, "body": body,
                              "headers": dict(sorted(req.header_items())), "timeout": timeout})
        if not self.answers:
            raise AssertionError("no answer left for " + req.full_url)
        a = self.answers.pop(0)
        if "http_error" in a:
            raise urllib.error.HTTPError(req.full_url, a["http_error"], "err", {},
                                         io.BytesIO(a.get("body", "").encode()))
        if "url_error" in a:
            raise urllib.error.URLError(a["url_error"])

        class R:
            def __init__(s, b): s.b = b
            def read(s): return s.b
            def __enter__(s): return s
            def __exit__(s, *x): return False
        return R(json.dumps(a["json"]).encode() if "json" in a else a.get("raw", "").encode())


FILES: dict[str, dict] = {}


def group(file: str, module: str, note: str = ""):
    FILES[file] = {"module": module, "python": sys.version.split()[0], "conventions": CONVENTIONS, "note": note, "cases": []}
    return FILES[file]["cases"]


def rec(cases, name, fn, call, args=None, kwargs=None, setup=None, http=None, capture_out=False,
        capture_stdout=False, after=None):
    """Run call(ctx) and record it. ctx has .out (a list, the out= callback's lines),
    .http (the fake urlopen, when http answers are given)."""
    case = {"name": name, "fn": fn, "args": norm(args or []), "kwargs": norm(kwargs or {})}
    if setup is not None or http is not None:
        case["setup"] = norm({**(setup or {}), **({"http_answers": http} if http is not None else {})})

    class Ctx:
        pass
    ctx = Ctx()
    ctx.out = []
    ctx.http = Http(http)
    stdout, stderr = io.StringIO(), io.StringIO()
    with contextlib.ExitStack() as st:
        if http is not None:
            st.enter_context(mock.patch("urllib.request.urlopen", ctx.http.urlopen))
        if capture_stdout:
            st.enter_context(contextlib.redirect_stdout(stdout))
            st.enter_context(contextlib.redirect_stderr(stderr))
        try:
            r = call(ctx)
        except BaseException as e:  # noqa: BLE001
            case["error"] = err(e)
        else:
            case["result"] = norm(r)
        if after is not None:
            case["after"] = norm(after(ctx))
    if http is not None:
        case["requests"] = norm(ctx.http.requests)
    if capture_out or ctx.out:
        case["output"] = norm(ctx.out)
    if capture_stdout:
        case["stdout"] = subst(stdout.getvalue())
        if stderr.getvalue():
            case["stderr"] = subst(stderr.getvalue())
    cases.append(case)
    return case


def mkcfg(spec: dict) -> cfg.Config:
    d = dict(spec)
    dnsd = d.pop("dns", {})
    return cfg.Config(dns=cfg.DnsConfig(**dnsd), **d)


def dnscfg(**kw) -> cfg.DnsConfig:
    return cfg.DnsConfig(**kw)


def const(cases, name, value):
    cases.append({"name": name, "fn": "constant", "args": [], "kwargs": {}, "result": norm(value)})


def fake_run(table):
    """subprocess.run replaced: table maps the argv's first words to (returncode, stdout, stderr);
    the calls are kept in .calls."""
    calls = []

    def run(argv, *a, **kw):
        calls.append({"argv": list(argv), "input": kw.get("input")})
        for prefix, (rc, out, errt) in table.items():
            if tuple(argv[:len(prefix)]) == prefix:
                break
        else:
            rc, out, errt = 0, "", ""
        if not kw.get("text"):
            out, errt = out.encode(), errt.encode()
        return subprocess.CompletedProcess(argv, rc, out, errt)
    run.calls = calls
    return run


# ================================================================== dnsprovider (pure)

def record_dnsprovider():
    C = group("dnsprovider.json", "tinyguy.dnsprovider",
              "Pure functions, the provider registry, credentials files, and check() against "
              "fake provider answers. dnsprovider_clients.json has each records client's calls.")

    for n in ("DEFAULT_PROVIDER", "TLS_DNS_IMPORT", "MANUAL", "NAMES", "UNCHECKED", "MODULE_RE",
              "PLACEHOLDER_RE", "_CREDENTIAL_ERRORS"):
        const(C, f"dnsprovider.{n}", getattr(dp, n))
    const(C, "dnsprovider.DNS_ENV", str(dp.DNS_ENV))
    const(C, "dnsprovider.LEGACY_DO_ENV", str(dp.LEGACY_DO_ENV))
    for name, p in dp.PROVIDERS.items():
        const(C, f"dnsprovider.PROVIDERS[{name}]", p)
    for cls in (dp.DigitalOcean, dp.Cloudflare, dp.Hetzner, dp.Porkbun, dp.Gandi):
        const(C, f"dnsprovider.{cls.__name__} attributes",
              {k: getattr(cls, k) for k in ("label", "works", "zone_hint", "API", "MIN_TTL") if hasattr(cls, k)})

    # _reason
    for nm, body in [
        ("not json", "Bad gateway <html>"),
        ("long not json", "x" * 300),
        ("cloudflare errors with chain", json.dumps({"errors": [{"code": 6003, "message": "Invalid request headers",
                                                     "error_chain": [{"code": 6111, "message": "Invalid format for Authorization header"}]}]})),
        ("cloudflare errors no chain", json.dumps({"errors": [{"code": 9109, "message": "Invalid access token"}]})),
        ("cloudflare errors empty message", json.dumps({"errors": [{"code": 1}]})),
        ("cloudflare errors not dicts", json.dumps({"errors": ["a"], "message": "fallback"})),
        ("hetzner error", json.dumps({"error": {"code": "unauthorized", "message": "unable to authenticate"}})),
        ("hetzner error without message", json.dumps({"error": {"code": "x"}})),
        ("message field", json.dumps({"status": "ERROR", "message": "Invalid API key. (002)"})),
        ("message number", json.dumps({"message": 42})),
        ("empty message", json.dumps({"message": ""})),
        ("json list", json.dumps([1, 2])),
        ("json string", json.dumps("hello")),
        ("empty dict", "{}"),
        ("empty body", ""),
        ("long message", json.dumps({"message": "m" * 250})),
    ]:
        rec(C, f"_reason: {nm}", "dnsprovider._reason", lambda c, b=body: dp._reason(b), [body])

    for a in [("example.com.", "example.com"), ("example.com", "example.com"), ("www.example.com", "example.com"),
              ("*.dev.example.com.", "example.com"), ("other.org", "example.com"), ("xexample.com", "example.com"),
              ("a.b.example.com", "b.example.com"), ("", "example.com")]:
        rec(C, f"_relative {a}", "dnsprovider._relative", lambda c, a=a: dp._relative(*a), list(a))

    for v in ['"abc"', '"a" "b"', '"with \\"quote\\""', '"back\\\\slash"', 'plain', '', '"unterminated',
              '"v=spf1 include:amazonses.com ~all"', '"a"b"c"', '""']:
        rec(C, f"_txt_text {v!r}", "dnsprovider._txt_text", lambda c, v=v: dp._txt_text(v), [v])
    for v in ["abc", "", 'say "hi"', "back\\slash", '"already quoted"', '"', "x" * 255, "y" * 256, "z" * 600,
              "p=" + "K" * 400]:
        rec(C, f"_txt_value len={len(v)} {v[:20]!r}", "dnsprovider._txt_value", lambda c, v=v: dp._txt_value(v), [v])

    for t, v in [("TXT", '"v=spf1 -all"'), ("TXT", "bare"), ("MX", "10 feedback-smtp.example.com."),
                 ("MX", "mail.example.com."), ("MX", "x10 host."), ("MX", "10"), ("CNAME", "target.example.com."),
                 ("NS", "ns1.example.com."), ("A", "100.64.0.1"), ("AAAA", "fd7a:115c:a1e0::1"),
                 ("CNAME", "nodot.example.com")]:
        rec(C, f"rr_data {t} {v!r}", "dnsprovider.rr_data", lambda c, t=t, v=v: dp.rr_data(t, v), [t, v])
    for t, d, p in [("TXT", "v=spf1 -all", None), ("TXT", "q" * 300, None), ("MX", "mail.example.com", None),
                    ("MX", "mail.example.com.", 20), ("MX", "mail.example.com", 0), ("CNAME", "t.example.com", None),
                    ("CNAME", "t.example.com.", None), ("NS", "ns.example.com", None), ("A", "100.64.0.1", None),
                    ("AAAA", "fd7a::1", 5)]:
        rec(C, f"rr_value {t} {d[:20]!r} {p}", "dnsprovider.rr_value", lambda c, t=t, d=d, p=p: dp.rr_value(t, d, p), [t, d, p])

    for t in ["porkbun {env.PORKBUN_API_KEY}", "cloudflare {env.CF_API_TOKEN}", "route53 {\n\taccess_key_id x\n}",
              "plain", "Porkbun x", "{env.X}", "", " porkbun x", "duck_dns tok", "x {", "x }{", "x }",
              "x {a} # comment", "x `cmd`", "x {{}}", "a-b x"]:
        rec(C, f"check_caddy_dns {t!r}", "dnsprovider.check_caddy_dns", lambda c, t=t: dp.check_caddy_dns(t), [t])

    for s in ["github.com/caddy-dns/porkbun@v0.3.1", "github.com/caddy-dns/porkbun", "github.com/caddy-dns/hetzner/v2@v2.0.1",
              "GitHub.com/x/y", "github.com", "github.com/a b", "example.com/x@v1.0.0+incompatible", "x.io/a@",
              "github.com/caddy-dns/x@v0.0.0-20250606074528-04bde2867106", "a.b/c;rm"]:
        rec(C, f"MODULE_RE.match {s!r}", "dnsprovider.MODULE_RE.match", lambda c, s=s: bool(dp.MODULE_RE.match(s)), [s])
    for s in ["porkbun {env.A} {env.B}", "x {$TOKEN}", "x {env.A:default}", "x {env.A} {env.A}", "x {env.1A}",
              "x {other.A}", "x {$A:b} {env._B9}"]:
        rec(C, f"PLACEHOLDER_RE.findall {s!r}", "dnsprovider.PLACEHOLDER_RE.findall",
            lambda c, s=s: dp.PLACEHOLDER_RE.findall(s), [s])

    dns_cfgs = [{"provider": p} for p in dp.NAMES] + [
        {"provider": "manual", "caddy_module": "github.com/caddy-dns/duckdns@v0.4.0", "caddy_dns": "duckdns {env.DUCKDNS_API_TOKEN}"},
        {"provider": "manual", "caddy_module": "github.com/x/y", "caddy_dns": "y {$A} {env.B} {env.A}"},
        {"provider": "cloudflare", "caddy_module": "github.com/caddy-dns/cloudflare@v0.2.1", "caddy_dns": "cloudflare {env.CF_TOKEN_2}"},
        {"provider": "unknown-thing"},
    ]
    for dc in dns_cfgs:
        d = dnscfg(**dc)
        for fn in ("provider", "label", "module", "caddy_dns", "env_vars", "tls_snippet"):
            rec(C, f"{fn} {dc}", f"dnsprovider.{fn}", lambda c, fn=fn, d=d: getattr(dp, fn)(d), [{"dns": dc}])
    rec(C, "tls_snippet with header", "dnsprovider.tls_snippet",
        lambda c: dp.tls_snippet(dnscfg(provider="gandi"), "# header\n"), [{"dns": {"provider": "gandi"}}, "# header\n"])

    # env_file
    for dc, have_new, have_old in [({"provider": "digitalocean"}, False, True), ({"provider": "digitalocean"}, True, True),
                                   ({"provider": "digitalocean"}, False, False), ({"provider": "cloudflare"}, False, True),
                                   ({"provider": "digitalocean", "caddy_dns": "digitalocean {env.X}"}, False, True)]:
        def call(c, dc=dc, have_new=have_new, have_old=have_old):
            with tmpdir() as t:
                new, old = t / "dns.env", t / "do.env"
                if have_new:
                    new.write_text("X=1\n")
                if have_old:
                    old.write_text("DO_AUTH_TOKEN=x\n")
                return dp.env_file(dnscfg(**dc), new, old)
        rec(C, f"env_file {dc} dns.env={have_new} do.env={have_old}", "dnsprovider.env_file", call,
            [{"dns": dc}, "$TMP/dns.env", "$TMP/do.env"], setup={"files": {"$TMP/dns.env": have_new, "$TMP/do.env": have_old}})

    # read_env
    for nm, text in [
        ("simple", "A=1\nB=two\n"),
        ("quotes and spaces", 'A = "quoted"\nB=\'single\'\n  C  =  spaced  \n'),
        ("comments and blanks", "# comment\n\n  # indented=comment\nA=1\nnot a line\n"),
        ("equals in value", "TOKEN=abc=def==\n"),
        ("empty value", "A=\nB=\"\"\n"),
        ("duplicate key", "A=1\nA=2\n"),
        ("mixed quotes", "A=\"'x'\"\n"),
        ("export prefix", "export A=1\n"),
        ("crlf", "A=1\r\nB=2\r\n"),
    ]:
        def call(c, text=text):
            with tmpdir() as t:
                (t / "f.env").write_text(text)
                return dp.read_env(t / "f.env")
        rec(C, f"read_env: {nm}", "dnsprovider.read_env", call, ["$TMP/f.env"], setup={"file_text": text})
    def missing(c):
        with tmpdir() as t:
            return dp.read_env(t / "missing.env")
    rec(C, "read_env: missing file", "dnsprovider.read_env", missing, ["$TMP/missing.env"])

    # records_client
    for nm, dc, text in [
        ("manual has none", {"provider": "manual"}, None),
        ("route53 has none", {"provider": "route53"}, "AWS_ACCESS_KEY_ID=a\n"),
        ("namecheap has none", {"provider": "namecheap"}, None),
        ("missing file", {"provider": "digitalocean"}, None),
        ("missing variable", {"provider": "cloudflare"}, "OTHER=1\n"),
        ("empty variable", {"provider": "cloudflare"}, "CF_API_TOKEN=\n"),
        ("porkbun missing both", {"provider": "porkbun"}, "\n"),
        ("porkbun missing secret", {"provider": "porkbun"}, "PORKBUN_API_KEY=pk1_abcd\n"),
        ("digitalocean", {"provider": "digitalocean"}, "DO_AUTH_TOKEN=dop_v1_abcd\n"),
        ("cloudflare", {"provider": "cloudflare"}, "CF_API_TOKEN=cf-abcd\n"),
        ("hetzner", {"provider": "hetzner"}, "HETZNER_API_TOKEN=hz-abcd\n"),
        ("porkbun", {"provider": "porkbun"}, "PORKBUN_API_KEY=pk1_a\nPORKBUN_API_SECRET_KEY=sk1_b\n"),
        ("gandi", {"provider": "gandi"}, "GANDI_BEARER_TOKEN=gd-abcd\n"),
    ]:
        def call(c, dc=dc, text=text):
            with tmpdir() as t:
                f = t / "dns.env"
                if text is not None:
                    f.write_text(text)
                cl = dp.records_client(dnscfg(**dc), f)
                return None if cl is None else {"class": type(cl).__name__}
        rec(C, f"records_client: {nm}", "dnsprovider.records_client", call, [{"dns": dc}, "$TMP/dns.env"],
            setup={"file_text": text})

    # check(name, env, domain)
    DOMAIN = "dev.example.com"
    check_cases = [
        ("manual", "manual", {}, None),
        ("route53 unchecked", "route53", {"AWS_ACCESS_KEY_ID": "a"}, None),
        ("namecheap unchecked", "namecheap", {}, None),
        ("unknown provider", "nope", {}, None),
        ("missing one", "cloudflare", {}, None),
        ("missing empty", "cloudflare", {"CF_API_TOKEN": ""}, None),
        ("porkbun missing both", "porkbun", {}, None),
        ("digitalocean ok", "digitalocean", {"DO_AUTH_TOKEN": "dop-secret-1"},
         [{"json": {"domains": [{"name": "example.com"}, {"name": "example.org"}]}}, {"json": {"domain_records": []}}]),
        ("digitalocean zone missing", "digitalocean", {"DO_AUTH_TOKEN": "dop-secret-1"},
         [{"json": {"domains": [{"name": "example.org"}]}}]),
        ("digitalocean refused 401", "digitalocean", {"DO_AUTH_TOKEN": "dop-secret-1"},
         [{"http_error": 401, "body": json.dumps({"id": "unauthorized", "message": "Unable to authenticate you"})}]),
        ("digitalocean 403", "digitalocean", {"DO_AUTH_TOKEN": "dop-secret-1"},
         [{"http_error": 403, "body": json.dumps({"message": "You do not have access"})}]),
        ("digitalocean 500", "digitalocean", {"DO_AUTH_TOKEN": "dop-secret-1"},
         [{"http_error": 500, "body": "oops"}]),
        ("digitalocean unreachable", "digitalocean", {"DO_AUTH_TOKEN": "dop-secret-1"},
         [{"url_error": "[Errno 8] nodename nor servname provided"}]),
        ("digitalocean records refused", "digitalocean", {"DO_AUTH_TOKEN": "dop-secret-1"},
         [{"json": {"domains": [{"name": "example.com"}]}}, {"http_error": 403, "body": json.dumps({"message": "forbidden"})}]),
        ("message hides secret", "digitalocean", {"DO_AUTH_TOKEN": "dop-secret-1"},
         [{"http_error": 401, "body": json.dumps({"message": "token dop-secret-1 is bad"})}]),
        ("short values are not hidden", "digitalocean", {"DO_AUTH_TOKEN": "abc"},
         [{"http_error": 401, "body": json.dumps({"message": "token abc is bad"})}]),
        ("cloudflare verify active then zone", "cloudflare", {"CF_API_TOKEN": "cf-token-xyz"},
         [{"json": {"success": True, "result": {"status": "active"}}},
          {"json": {"success": True, "result": [{"name": "example.com", "id": "z1"}], "result_info": {"total_pages": 1}}},
          {"json": {"success": True, "result": [], "result_info": {"total_pages": 1}}}]),
        ("cloudflare token disabled", "cloudflare", {"CF_API_TOKEN": "cf-token-xyz"},
         [{"json": {"success": True, "result": {"status": "disabled"}}}]),
        ("cloudflare verify without status", "cloudflare", {"CF_API_TOKEN": "cf-token-xyz"},
         [{"json": {"success": True, "result": {}}},
          {"json": {"success": True, "result": [], "result_info": {"total_pages": 1}}}]),
        ("cloudflare verify refused then zones work (account token)", "cloudflare", {"CF_API_TOKEN": "cf-token-xyz"},
         [{"http_error": 401, "body": json.dumps({"success": False, "errors": [{"code": 1000, "message": "Invalid API Token"}]})},
          {"json": {"success": True, "result": [{"name": "example.com", "id": "z1"}], "result_info": {"total_pages": 1}}},
          {"json": {"success": True, "result": [], "result_info": {"total_pages": 1}}}]),
        ("cloudflare verify refused and zones refused", "cloudflare", {"CF_API_TOKEN": "cf-token-xyz"},
         [{"http_error": 400, "body": json.dumps({"success": False, "errors": [{"code": 6003, "message": "Invalid request headers",
                                                  "error_chain": [{"code": 6111, "message": "Invalid format for Authorization header"}]}]})},
          {"http_error": 400, "body": json.dumps({"success": False, "errors": [{"code": 6003, "message": "Invalid request headers"}]})}]),
        ("cloudflare verify refused and zone missing", "cloudflare", {"CF_API_TOKEN": "cf-token-xyz"},
         [{"http_error": 401, "body": json.dumps({"errors": [{"message": "Invalid API Token"}]})},
          {"json": {"success": True, "result": [{"name": "example.org", "id": "z2"}], "result_info": {"total_pages": 1}}}]),
        ("cloudflare no success", "cloudflare", {"CF_API_TOKEN": "cf-token-xyz"},
         [{"json": {"success": False, "errors": [{"code": 9, "message": "nope"}]}},
          {"json": {"success": False, "errors": []}}]),
        ("cloudflare unreachable", "cloudflare", {"CF_API_TOKEN": "cf-token-xyz"},
         [{"url_error": "timed out"}, {"url_error": "timed out"}]),
        ("hetzner ok", "hetzner", {"HETZNER_API_TOKEN": "hz-token-1"},
         [{"json": {"zones": [{"name": "example.com"}], "meta": {"pagination": {"next_page": None}}}},
          {"json": {"rrsets": [], "meta": {"pagination": {"next_page": None}}}}]),
        ("hetzner zone missing", "hetzner", {"HETZNER_API_TOKEN": "hz-token-1"},
         [{"json": {"zones": [], "meta": {}}}]),
        ("hetzner refused", "hetzner", {"HETZNER_API_TOKEN": "hz-token-1"},
         [{"http_error": 401, "body": json.dumps({"error": {"code": "unauthorized", "message": "unable to authenticate"}})}]),
        ("porkbun ok", "porkbun", {"PORKBUN_API_KEY": "pk1_key", "PORKBUN_API_SECRET_KEY": "sk1_secret"},
         [{"json": {"status": "SUCCESS", "domains": [{"domain": "example.com"}]}},
          {"json": {"status": "SUCCESS", "records": []}}]),
        ("porkbun bad keys (400 INVALID_API_KEYS)", "porkbun", {"PORKBUN_API_KEY": "pk1_key", "PORKBUN_API_SECRET_KEY": "sk1_secret"},
         [{"http_error": 400, "body": json.dumps({"status": "ERROR", "code": "INVALID_API_KEYS_001", "message": "Invalid API key. (001)"})}]),
        ("porkbun records not enabled", "porkbun", {"PORKBUN_API_KEY": "pk1_key", "PORKBUN_API_SECRET_KEY": "sk1_secret"},
         [{"json": {"status": "SUCCESS", "domains": [{"domain": "example.com"}]}},
          {"json": {"status": "ERROR", "message": "Domain is not opted in to API access."}}]),
        ("porkbun status error on list", "porkbun", {"PORKBUN_API_KEY": "pk1_key", "PORKBUN_API_SECRET_KEY": "sk1_secret"},
         [{"json": {"status": "ERROR"}}]),
        ("gandi ok", "gandi", {"GANDI_BEARER_TOKEN": "gd-token-1"},
         [{"json": [{"fqdn": "example.com"}]}, {"json": []}]),
        ("gandi zone missing", "gandi", {"GANDI_BEARER_TOKEN": "gd-token-1"}, [{"json": []}]),
        ("gandi 403", "gandi", {"GANDI_BEARER_TOKEN": "gd-token-1"},
         [{"http_error": 403, "body": json.dumps({"code": 403, "message": "Access was denied to this resource.", "object": "HTTPForbidden"})}]),
    ]
    for nm, name, env, http in check_cases:
        rec(C, f"check: {nm}", "dnsprovider.check", lambda c, n=name, e=env: dp.check(n, e, DOMAIN),
            [name, env, DOMAIN], http=http if http is not None else [])

    # manual_lines
    for recs in [[], [("*.example.com", "A", "100.64.0.1", 300, None)],
                 [("example.com", "MX", "feedback-smtp.example.com", 300, 10), ("x.example.com", "TXT", "v=spf1 -all", 60, 0)]]:
        rec(C, f"manual_lines {len(recs)} records", "dnsprovider.manual_lines", lambda c, r=recs: dp.manual_lines(r), [recs])

    # _request error mapping and headers
    for nm, ans, token, body in [
        ("ok with token", {"json": {"a": 1}}, "tok", None),
        ("ok without token, body", {"json": {"a": 1}}, None, {"k": "v"}),
        ("empty answer is {}", {"raw": ""}, "tok", None),
        ("400 credentials (code 6003)", {"http_error": 400, "body": '{"errors":[{"code":6003,"message":"Invalid request headers"}]}'}, "tok", None),
        ("400 credentials (code: 6003 spaced)", {"http_error": 400, "body": '{"errors": [{"code": 6003, "message": "x"}]}'}, "tok", None),
        ("400 auth header format", {"http_error": 400, "body": "Invalid format for Authorization header"}, "tok", None),
        ("400 other", {"http_error": 400, "body": '{"message":"bad request"}'}, "tok", None),
        ("404", {"http_error": 404, "body": '{"message":"not found"}'}, "tok", None),
        ("500 long body", {"http_error": 500, "body": "e" * 2500}, "tok", None),
        ("url error", {"url_error": "Name or service not known"}, "tok", None),
    ]:
        rec(C, f"_request: {nm}", "dnsprovider._request",
            lambda c, t=token, b=body: dp._request("https://api.example.com/v1/x", "POST" if b else "GET", t, b, "Thing"),
            ["https://api.example.com/v1/x", "POST" if body else "GET", token, body, "Thing"], http=[ans])


# ================================================================== records clients

def record_clients():
    C = group("dnsprovider_clients.json", "tinyguy.dnsprovider (records clients)",
              "fn is '<Class>.<method>'; setup.env is the credentials dict the client is made with. "
              "The requests list is exactly what the client sends, in order.")

    def client_case(name, cls, env, method, args, http):
        rec(C, name, f"{cls.__name__}.{method}",
            lambda c: getattr(cls(env), method)(*args), args, setup={"env": env}, http=http)

    DO = dp.DigitalOcean
    doe = {"DO_AUTH_TOKEN": "dop-token"}
    client_case("DigitalOcean zones", DO, doe, "zones", [], [{"json": {"domains": [{"name": "example.com"}, {"name": "example.org"}]}}])
    client_case("DigitalOcean records", DO, doe, "records", ["example.com"],
                [{"json": {"domain_records": [{"id": 11, "type": "A", "name": "*.dev", "data": "100.64.0.1", "ttl": 300},
                                              {"id": 12, "type": "MX", "name": "@", "data": "mail.example.com", "priority": 10}]}}])
    client_case("DigitalOcean create A", DO, doe, "create", ["example.com", "A", "*.dev", "100.64.0.1", 300], [{"json": {}}])
    client_case("DigitalOcean create MX priority", DO, doe, "create", ["example.com", "MX", "send", "feedback-smtp.example.com", 300, 10], [{"json": {}}])
    client_case("DigitalOcean create CNAME already dotted", DO, doe, "create", ["example.com", "CNAME", "www", "t.example.com.", 300], [{"json": {}}])
    client_case("DigitalOcean create TXT", DO, doe, "create", ["example.com", "TXT", "resend._domainkey", "p=ABC", 300], [{"json": {}}])
    client_case("DigitalOcean update", DO, doe, "update", ["example.com", 11, "A", "*.dev", "100.64.0.2", 300], [{"json": {}}])
    client_case("DigitalOcean error", DO, doe, "zones", [], [{"http_error": 401, "body": '{"message":"Unable to authenticate you"}'}])
    rec(C, "DigitalOcean missing token", "DigitalOcean.__init__", lambda c: DO({}), [{}])

    CF = dp.Cloudflare
    cfe = {"CF_API_TOKEN": "cf-token"}
    z1 = {"success": True, "result": [{"name": "example.com", "id": "zid1"}], "result_info": {"total_pages": 2}}
    z2 = {"success": True, "result": [{"name": "example.org", "id": "zid2"}], "result_info": {"total_pages": 2}}
    client_case("Cloudflare zones two pages", CF, cfe, "zones", [], [{"json": z1}, {"json": z2}])
    client_case("Cloudflare zones no result_info", CF, cfe, "zones", [], [{"json": {"success": True, "result": [{"name": "example.com", "id": "a"}]}}])
    client_case("Cloudflare zone_id lookup", CF, cfe, "zone_id", ["example.com"], [{"json": {"success": True, "result": [{"id": "zid1"}]}}])
    client_case("Cloudflare zone_id missing", CF, cfe, "zone_id", ["example.com"], [{"json": {"success": True, "result": []}}])
    client_case("Cloudflare records", CF, cfe, "records", ["example.com"],
                [{"json": {"success": True, "result": [{"id": "zid1"}]}},
                 {"json": {"success": True, "result": [
                     {"id": "r1", "type": "A", "name": "x.dev.example.com", "content": "100.64.0.1"},
                     {"id": "r2", "type": "TXT", "name": "example.com", "content": "\"v=spf1 -all\""},
                     {"id": "r3", "type": "MX", "name": "send.example.com", "content": "feedback-smtp.example.com", "priority": 10},
                     {"id": "r4", "type": "CAA", "name": "example.com"}], "result_info": {"total_pages": 1}}}])
    client_case("Cloudflare create A (proxied off)", CF, cfe, "create", ["example.com", "A", "*.dev", "100.64.0.1", 300],
                [{"json": {"success": True, "result": [{"id": "zid1"}]}}, {"json": {"success": True}}])
    client_case("Cloudflare create MX at apex", CF, cfe, "create", ["example.com", "MX", "@", "mx.example.com.", 300, 10],
                [{"json": {"success": True, "result": [{"id": "zid1"}]}}, {"json": {"success": True}}])
    client_case("Cloudflare create TXT", CF, cfe, "create", ["example.com", "TXT", "send", "v=spf1 include:amazonses.com ~all", 300],
                [{"json": {"success": True, "result": [{"id": "zid1"}]}}, {"json": {"success": True}}])
    client_case("Cloudflare update CNAME", CF, cfe, "update", ["example.com", "r9", "CNAME", "www", "t.example.com", 300],
                [{"json": {"success": True, "result": [{"id": "zid1"}]}}, {"json": {"success": True}}])
    client_case("Cloudflare call not success", CF, cfe, "zones", [],
                [{"json": {"success": False, "errors": [{"code": 1, "message": "first"}, "second"]}}])
    client_case("Cloudflare call no success key", CF, cfe, "zones", [], [{"json": {}}])

    HZ = dp.Hetzner
    hze = {"HETZNER_API_TOKEN": "hz-token"}
    client_case("Hetzner zones pages", HZ, hze, "zones", [],
                [{"json": {"zones": [{"name": "example.com"}], "meta": {"pagination": {"next_page": 2}}}},
                 {"json": {"zones": [{"name": "example.org"}], "meta": {"pagination": {"next_page": None}}}}])
    rrsets = {"rrsets": [{"name": "@", "type": "TXT", "records": [{"value": '"google-site-verification=abc"'}, {"value": '"v=spf1 -all"'}]},
                         {"name": "send", "type": "MX", "records": [{"value": "10 feedback-smtp.example.com."}]},
                         {"name": "www", "type": "CNAME", "records": [{"value": "example.com."}]},
                         {"name": "*.dev", "type": "A", "records": [{"value": "100.64.0.1"}]},
                         {"name": "empty", "type": "A"}],
              "meta": {"pagination": {"next_page": None}}}
    client_case("Hetzner rrsets", HZ, hze, "rrsets", ["example.com"], [{"json": rrsets}])
    client_case("Hetzner records (one per value)", HZ, hze, "records", ["example.com"], [{"json": rrsets}])
    client_case("Hetzner get_set found", HZ, hze, "get_set", ["example.com", "*.dev", "A"],
                [{"json": {"rrset": {"records": [{"value": "100.64.0.1"}]}}}])
    client_case("Hetzner get_set 404", HZ, hze, "get_set", ["example.com", "@", "TXT"], [{"http_error": 404, "body": "{}"}])
    client_case("Hetzner get_set 500 raises", HZ, hze, "get_set", ["example.com", "@", "TXT"], [{"http_error": 500, "body": "{}"}])
    client_case("Hetzner create new set (ttl min 60)", HZ, hze, "create", ["example.com", "A", "*.dev", "100.64.0.1", 30],
                [{"http_error": 404, "body": "{}"}, {"json": {}}])
    client_case("Hetzner create adds to set", HZ, hze, "create", ["example.com", "TXT", "@", "v=spf1 -all", 300],
                [{"json": {"rrset": {"records": [{"value": '"google-site-verification=abc"'}]}}}, {"json": {}}])
    client_case("Hetzner create already there", HZ, hze, "create", ["example.com", "TXT", "@", "v=spf1 -all", 300],
                [{"json": {"rrset": {"records": [{"value": '"v=spf1 -all"'}]}}}])
    client_case("Hetzner create MX default priority", HZ, hze, "create", ["example.com", "MX", "send", "feedback-smtp.example.com", 300],
                [{"http_error": 404, "body": "{}"}, {"json": {}}])
    client_case("Hetzner update replaces only that value", HZ, hze, "update",
                ["example.com", json.dumps(["@", "TXT", '"v=spf1 ~all"']), "TXT", "@", "v=spf1 -all", 300],
                [{"json": {"rrset": {"records": [{"value": '"google-site-verification=abc"'}, {"value": '"v=spf1 ~all"'}]}}}, {"json": {}}])
    client_case("Hetzner update set gone", HZ, hze, "update",
                ["example.com", json.dumps(["*.dev", "A", "100.64.0.9"]), "A", "*.dev", "100.64.0.1", 300],
                [{"http_error": 404, "body": "{}"}, {"json": {}}])
    client_case("Hetzner update dedups", HZ, hze, "update",
                ["example.com", json.dumps(["*.dev", "A", "100.64.0.9"]), "A", "*.dev", "100.64.0.1", 300],
                [{"json": {"rrset": {"records": [{"value": "100.64.0.9"}, {"value": "100.64.0.1"}]}}}, {"json": {}}])
    client_case("Hetzner quoting of names", HZ, hze, "get_set", ["exa mple.com", "_dmarc/x", "TXT"], [{"json": {"rrset": {}}}])

    PB = dp.Porkbun
    pbe = {"PORKBUN_API_KEY": "pk1_key", "PORKBUN_API_SECRET_KEY": "sk1_secret"}
    client_case("Porkbun zones", PB, pbe, "zones", [], [{"json": {"status": "SUCCESS", "domains": [{"domain": "example.com"}]}}])
    client_case("Porkbun zones 1000 then more", PB, pbe, "zones", [],
                [{"json": {"status": "SUCCESS", "domains": [{"domain": f"d{i}.example.com"} for i in range(1000)]}},
                 {"json": {"status": "SUCCESS", "domains": [{"domain": "last.example.com"}]}}])
    client_case("Porkbun records", PB, pbe, "records", ["example.com"],
                [{"json": {"status": "SUCCESS", "records": [{"id": 101, "name": "example.com", "type": "TXT", "content": "v=spf1 -all"},
                                                            {"id": "102", "name": "x.dev.example.com", "type": "A", "content": "100.64.0.1"},
                                                            {"id": 103, "name": "send.example.com", "type": "MX"}]}}])
    client_case("Porkbun create apex MX (ttl min 600)", PB, pbe, "create", ["example.com", "MX", "@", "mx.example.com.", 300, 10],
                [{"json": {"status": "SUCCESS", "id": 5}}])
    client_case("Porkbun create TXT keeps data", PB, pbe, "create", ["example.com", "TXT", "send", "v=spf1 -all.", 900],
                [{"json": {"status": "SUCCESS"}}])
    client_case("Porkbun update", PB, pbe, "update", ["example.com", 102, "A", "*.dev", "100.64.0.2", 300],
                [{"json": {"status": "SUCCESS"}}])
    client_case("Porkbun error status", PB, pbe, "records", ["example.com"],
                [{"json": {"status": "ERROR", "message": "Domain is not opted in to API access."}}])
    rec(C, "Porkbun records_refused", "Porkbun.records_refused",
        lambda c: PB(pbe).records_refused("example.com", dp.DnsApiError("x", None, "not opted in")),
        ["example.com", {"DnsApiError": {"message": "x", "status": None, "detail": "not opted in"}}], setup={"env": pbe})

    GD = dp.Gandi
    gde = {"GANDI_BEARER_TOKEN": "gd-token"}
    client_case("Gandi zones", GD, gde, "zones", [], [{"json": [{"fqdn": "example.com"}, {"fqdn": "example.org"}]}])
    client_case("Gandi zones paged", GD, gde, "zones", [],
                [{"json": [{"fqdn": f"d{i}.example.com"} for i in range(100)]}, {"json": []}])
    client_case("Gandi zones null answer", GD, gde, "zones", [], [{"json": None}])
    gsets = [{"rrset_name": "@", "rrset_type": "MX", "rrset_values": ["10 spool.mail.gandi.net.", "50 fb.mail.gandi.net."]},
             {"rrset_name": "@", "rrset_type": "TXT", "rrset_values": ['"v=spf1 include:_mailcust.gandi.net ?all"']},
             {"rrset_name": "www", "rrset_type": "CNAME", "rrset_values": ["webredir.vip.gandi.net."]},
             {"rrset_name": "none", "rrset_type": "A"}]
    client_case("Gandi rrsets", GD, gde, "rrsets", ["example.com"], [{"json": gsets}])
    client_case("Gandi records", GD, gde, "records", ["example.com"], [{"json": gsets}])
    client_case("Gandi get_set 404", GD, gde, "get_set", ["example.com", "send", "MX"], [{"http_error": 404, "body": "{}"}])
    client_case("Gandi create new (ttl min 300)", GD, gde, "create", ["example.com", "MX", "send", "feedback-smtp.example.com", 60, 10],
                [{"http_error": 404, "body": "{}"}, {"json": {}}])
    client_case("Gandi create add", GD, gde, "create", ["example.com", "TXT", "@", "v=spf1 -all", 600],
                [{"json": {"rrset_values": ['"other"']}}, {"json": {}}])
    client_case("Gandi update", GD, gde, "update", ["example.com", json.dumps(["www", "CNAME", "old.example.com."]), "CNAME", "www", "new.example.com", 300],
                [{"json": {"rrset_values": ["old.example.com."]}}, {"json": {}}])

    # _Checks.refused and records_refused (base)
    for status in (401, 403, 0, 500, None, 404):
        e = dp.DnsApiError("m", status, "the detail")
        rec(C, f"DigitalOcean.refused status={status}", "DigitalOcean.refused",
            lambda c, e=e: DO(doe).refused(e), [{"DnsApiError": {"message": "m", "status": status, "detail": "the detail"}}],
            setup={"env": doe})
    rec(C, "Hetzner.records_refused (base)", "Hetzner.records_refused",
        lambda c: HZ(hze).records_refused("example.com", dp.DnsApiError("m", 403, "HTTP 403: no")),
        ["example.com", {"DnsApiError": {"message": "m", "status": 403, "detail": "HTTP 403: no"}}], setup={"env": hze})
    rec(C, "DnsApiError detail defaults to message", "dnsprovider.DnsApiError",
        lambda c: err(dp.DnsApiError("only message")), ["only message"])


# ================================================================== dns

def record_dns():
    C = group("dns.json", "tinyguy.dns",
              "Config args are given as {domain, dashboard_host, dns:{provider, caddy_module, caddy_dns}}. "
              "Credentials files are written in $TMP as setup.env_file_text says.")
    const(C, "dns.TTL", dns.TTL)

    cfgs = [
        {"domain": "example.com"},
        {"domain": "example.com", "dashboard_host": "tinyguy.example.com"},
        {"domain": "example.com", "dashboard_host": "dash.example.com"},
        {"domain": "dev.example.com", "dashboard_host": "tinyguy.example.com"},
        {"domain": "example.com", "dashboard_host": "panel.other.example.org"},
        {"domain": "example.com", "dashboard_host": "Bad_Name.example.com"},
        {"domain": "example.com", "dashboard_host": "a.b.example.com"},
        {"domain": "example.com", "dashboard_host": "-x.example.com"},
    ]
    for s in cfgs:
        rec(C, f"wanted_names {s}", "dns.wanted_names", lambda c, s=s: dns.wanted_names(mkcfg(s)), [s])

    zones = ["example.com", "dev.example.com", "example.org"]
    for n in ["*.example.com", "*.dev.example.com", "x.dev.example.com", "dev.example.com", "example.com",
              "tinyguy.example.org", "example.net", "xexample.com", "*.a.b.example.com", "*.", "", "EXAMPLE.COM"]:
        rec(C, f"zone_for {n!r}", "dns.zone_for", lambda c, n=n: dns.zone_for(n, zones), [n, zones])
    rec(C, "zone_for no zones", "dns.zone_for", lambda c: dns.zone_for("example.com", []), ["example.com", []])

    for n, z in [("*.example.com", "example.com"), ("example.com", "example.com"), ("*.dev.example.com", "example.com"),
                 ("tinyguy.example.com", "example.com"), ("resend._domainkey.example.com", "example.com"),
                 ("other.org", "example.com"), ("a.example.com", "dev.example.com")]:
        rec(C, f"relative {n} in {z}", "dns.relative", lambda c, n=n, z=z: dns.relative(n, z), [n, z])

    plan_cases = [
        ("empty", {}, []),
        ("create both", {("A", "*.dev"): "100.64.0.1", ("AAAA", "*.dev"): "fd7a::1"}, []),
        ("ok", {("A", "*.dev"): "100.64.0.1"}, [{"id": 1, "type": "A", "name": "*.dev", "data": "100.64.0.1"}]),
        ("update", {("A", "*.dev"): "100.64.0.1"}, [{"id": 1, "type": "A", "name": "*.dev", "data": "100.64.0.9"}]),
        ("conflict", {("A", "*.dev"): "100.64.0.1"}, [{"id": 1, "type": "A", "name": "*.dev", "data": "100.64.0.1"},
                                                     {"id": 2, "type": "A", "name": "*.dev", "data": "100.64.0.2"}]),
        ("other types and names ignored", {("A", "@"): "100.64.0.1"},
         [{"id": 1, "type": "AAAA", "name": "@", "data": "fd7a::1"}, {"id": 2, "type": "A", "name": "www", "data": "1.2.3.4"}]),
        ("sorted output", {("AAAA", "z"): "fd7a::1", ("A", "z"): "100.64.0.1", ("A", "a"): "100.64.0.2"},
         [{"id": "x", "type": "A", "name": "z", "data": "100.64.0.1"}]),
    ]
    for nm, wanted, existing in plan_cases:
        rec(C, f"plan: {nm}", "dns.plan", lambda c, w=wanted, e=existing: dns.plan(w, e),
            [[[list(k), v] for k, v in wanted.items()], existing])

    # tailnet_ips with a fake `tailscale`
    for nm, v4, v6 in [("both", "100.64.0.1\n", "fd7a:115c:a1e0::1\n"), ("v4 only", "100.64.0.1\n", ""),
                       ("several", "100.64.0.1\n100.64.0.2\n", "fd7a::1 fd7a::2\n"), ("none", "", "")]:
        def call(c, v4=v4, v6=v6):
            fr = fake_run({("tailscale", "ip", "-4"): (0, v4, ""), ("tailscale", "ip", "-6"): (0, v6, "")})
            with mock.patch.object(dns.subprocess, "run", fr):
                return dns.tailnet_ips()
        rec(C, f"tailnet_ips: {nm}", "dns.tailnet_ips", call, setup={"tailscale ip -4": v4, "tailscale ip -6": v6})

    # check(c, path)
    def check_case(nm, spec, text, http, path_missing=False):
        def call(c):
            with tmpdir() as t:
                f = t / "dns.env"
                if text is not None:
                    f.write_text(text)
                return dns.check(mkcfg(spec), f)
        rec(C, f"check: {nm}", "dns.check", call, [spec, "$TMP/dns.env"], setup={"env_file_text": text}, http=http)
    check_case("manual", {"domain": "example.com", "dns": {"provider": "manual"}}, None, [])
    check_case("route53", {"domain": "example.com", "dns": {"provider": "route53"}}, None, [])
    check_case("custom caddy_dns on a records provider", {"domain": "example.com",
               "dns": {"provider": "cloudflare", "caddy_dns": "cloudflare {env.X}"}}, None, [])
    check_case("missing file", {"domain": "example.com", "dns": {"provider": "digitalocean"}}, None, [])
    check_case("missing variable", {"domain": "example.com", "dns": {"provider": "digitalocean"}}, "OTHER=1\n", [])
    check_case("digitalocean ok", {"domain": "dev.example.com", "dns": {"provider": "digitalocean"}}, "DO_AUTH_TOKEN=dop-tok\n",
               [{"json": {"domains": [{"name": "example.com"}]}}, {"json": {"domain_records": []}}])

    # run(c, apply, out, ips, path)
    IPS = {"A": "100.64.0.1", "AAAA": "fd7a:115c:a1e0::1"}

    def run_case(nm, spec, apply, text, http, ips=IPS):
        def call(c):
            with tmpdir() as t:
                f = t / "dns.env"
                if text is not None:
                    f.write_text(text)
                return dns.run(mkcfg(spec), apply, c.out.append, ips, f)
        rec(C, f"run: {nm}", "dns.run", call, [spec, apply, "<out>", ips, "$TMP/dns.env"],
            setup={"env_file_text": text}, http=http, capture_out=True)

    run_case("manual report", {"domain": "example.com", "dns": {"provider": "manual"}}, False, None, [])
    run_case("manual apply", {"domain": "example.com", "dashboard_host": "panel.example.org",
                              "dns": {"provider": "manual", "caddy_module": "github.com/x/y", "caddy_dns": "y {env.T}"}}, True, None, [])
    run_case("route53 v4 only", {"domain": "example.com", "dns": {"provider": "route53"}}, False, None, [], {"A": "100.64.0.1"})
    run_case("missing credentials file", {"domain": "example.com", "dns": {"provider": "digitalocean"}}, False, None, [])
    run_case("credentials missing a variable", {"domain": "example.com", "dns": {"provider": "porkbun"}}, False,
             "PORKBUN_API_KEY=pk1_x\n", [])
    do_env = "DO_AUTH_TOKEN=dop-tok\n"
    do_zones = {"json": {"domains": [{"name": "example.com"}]}}
    run_case("digitalocean report: create both", {"domain": "dev.example.com"}, False, do_env,
             [do_zones, {"json": {"domain_records": []}}])
    run_case("digitalocean apply: create both", {"domain": "dev.example.com"}, True, do_env,
             [do_zones, {"json": {"domain_records": []}}, {"json": {}}, {"json": {}}])
    run_case("digitalocean apply: ok + update", {"domain": "dev.example.com"}, True, do_env,
             [do_zones, {"json": {"domain_records": [
                 {"id": 1, "type": "A", "name": "*.dev", "data": "100.64.0.1"},
                 {"id": 2, "type": "AAAA", "name": "*.dev", "data": "fd7a::9"}]}}, {"json": {}}])
    run_case("digitalocean conflict", {"domain": "dev.example.com"}, True, do_env,
             [do_zones, {"json": {"domain_records": [
                 {"id": 1, "type": "A", "name": "*.dev", "data": "100.64.0.1"},
                 {"id": 3, "type": "A", "name": "*.dev", "data": "100.64.0.3"},
                 {"id": 2, "type": "AAAA", "name": "*.dev", "data": "fd7a:115c:a1e0::1"}]}}])
    run_case("digitalocean zone missing", {"domain": "example.net"}, False, do_env, [do_zones])
    run_case("digitalocean with separate dashboard", {"domain": "dev.example.com", "dashboard_host": "tinyguy.example.com"},
             False, do_env, [do_zones, {"json": {"domain_records": []}}, {"json": {"domain_records": [
                 {"id": 7, "type": "A", "name": "tinyguy", "data": "100.64.0.1"}]}}])
    run_case("digitalocean apex domain", {"domain": "example.com"}, False, do_env,
             [do_zones, {"json": {"domain_records": []}}])
    run_case("api error", {"domain": "dev.example.com"}, False, do_env,
             [{"http_error": 401, "body": '{"id":"unauthorized","message":"Unable to authenticate you"}'}])
    run_case("cloudflare apply", {"domain": "dev.example.com", "dns": {"provider": "cloudflare"}}, True, "CF_API_TOKEN=cf-tok\n",
             [{"json": {"success": True, "result": [{"name": "example.com", "id": "zid"}], "result_info": {"total_pages": 1}}},
              {"json": {"success": True, "result": [], "result_info": {"total_pages": 1}}},
              {"json": {"success": True}}, {"json": {"success": True}}])

    # main
    def main_case(nm, argv, spec, text=None, http=None):
        def call(c):
            with tmpdir() as t:
                f = t / "dns.env"
                if text is not None:
                    f.write_text(text)
                a = [x.replace("$TMP", str(t)) for x in argv]
                with mock.patch.object(cfg, "load", lambda *x, **k: mkcfg(spec)):
                    return dns.main(a)
        rec(C, f"main: {nm}", "dns.main", call, [argv], setup={"config": spec, "env_file_text": text},
            http=http if http is not None else [], capture_stdout=True)
    main_case("check unchecked provider", ["check"], {"domain": "example.com", "dns": {"provider": "route53"}})
    main_case("check ok", ["check", "--env-file", "$TMP/dns.env"], {"domain": "example.com", "dns": {"provider": "gandi"}},
              "GANDI_BEARER_TOKEN=gd-token\n", [{"json": [{"fqdn": "example.com"}]}, {"json": []}])
    main_case("check fails", ["check", "--env-file", "$TMP/dns.env"], {"domain": "example.com", "dns": {"provider": "gandi"}},
              None)
    main_case("bad argument", ["nope"], {"domain": "example.com"})
    main_case("report through manual provider (ips from fake tailscale not used: manual)", ["--apply"],
              {"domain": "example.com", "dns": {"provider": "manual"}})
    # The last one calls tailnet_ips: replace it.
    C[-1]["name"] += " [tailscale faked]"
    def call(c):
        fr = fake_run({("tailscale", "ip", "-4"): (0, "100.64.0.1\n", ""), ("tailscale", "ip", "-6"): (0, "", "")})
        with mock.patch.object(dns.subprocess, "run", fr), \
                mock.patch.object(cfg, "load", lambda *x, **k: mkcfg({"domain": "example.com", "dns": {"provider": "manual"}})):
            return dns.main(["--apply"])
    C.pop()
    rec(C, "main: --apply with manual provider", "dns.main", call, [["--apply"]],
        setup={"config": {"domain": "example.com", "dns": {"provider": "manual"}}, "tailscale ip -4": "100.64.0.1\n",
               "tailscale ip -6": ""}, capture_stdout=True)


# ================================================================== dnsjob

def record_dnsjob():
    C = group("dnsjob.json", "tinyguy.dnsjob",
              f"The clock is fixed at {NOW} where started/finished appear. dnsjob.run is given its "
              "command (sh -c ...) and hidden values; the default (sudo install.sh) isn't run.")
    const(C, "dnsjob.UNIT", dnsjob.UNIT)
    const(C, "dnsjob.OUTPUT_TAIL", dnsjob.OUTPUT_TAIL)
    const(C, "dnsjob.STATE default (env TINYGUY_DNS_APPLY_STATE overrides)", "/var/lib/tinyguy/dns-apply.json")

    for nm, text in [("missing", None), ("valid", '{"running": true, "started": 5}'), ("invalid json", "{nope"),
                     ("empty", ""), ("list", "[1]")]:
        def call(c, text=text):
            with tmpdir() as t:
                p = t / "s.json"
                if text is not None:
                    p.write_text(text)
                return dnsjob.read_state(p)
        rec(C, f"read_state: {nm}", "dnsjob.read_state", call, ["$TMP/s.json"], setup={"file_text": text})

    def call(c):
        with tmpdir() as t:
            p = t / "sub" / "s.json"
            dnsjob.write_state({"running": False, "error": "", "output": "a\nb"}, p)
            return {"text": p.read_text(), "mode": oct(stat.S_IMODE(p.stat().st_mode)),
                    "tmp_left": (t / "sub" / "s.tmp").exists()}
    rec(C, "write_state: creates folder, indent=1, mode 644", "dnsjob.write_state", call,
        [{"running": False, "error": "", "output": "a\nb"}, "$TMP/sub/s.json"])

    for nm, text, active in [("running and active", '{"running": true}', True), ("running, unit gone", '{"running": true}', False),
                             ("not running", '{"running": false}', True), ("no state", None, True)]:
        def call(c, text=text, active=active):
            with tmpdir() as t:
                p = t / "s.json"
                if text is not None:
                    p.write_text(text)
                return dnsjob.running(p, active=lambda: active)
        rec(C, f"running: {nm}", "dnsjob.running", call, ["$TMP/s.json"], setup={"file_text": text, "unit_active": active})

    for nm, text in [("mixed lengths", "A=short\nB=longer-value\nC=x\n"), ("duplicates", "A=same-value\nB=same-value\n"),
                     ("quoted", 'T="quoted-token"\n'), ("missing", None), ("empty", "")]:
        def call(c, text=text):
            with tmpdir() as t:
                p = t / "dns.env"
                if text is not None:
                    p.write_text(text)
                return dnsjob.secrets(p)
        rec(C, f"secrets: {nm}", "dnsjob.secrets", call, ["$TMP/dns.env"], setup={"file_text": text})

    def call(c):
        with tmpdir() as t:
            new, old = t / "dns.env", t / "do.env"
            new.write_text("CF_API_TOKEN=cf-abc\n")
            old.write_text("DO_AUTH_TOKEN=do-longer-token\nX=cf-abc\n")
            with mock.patch.object(dp, "DNS_ENV", new), mock.patch.object(dp, "LEGACY_DO_ENV", old):
                return dnsjob.secrets()
    rec(C, "secrets: default files (dns.env and do.env)", "dnsjob.secrets", call, [],
        setup={"dns.env": "CF_API_TOKEN=cf-abc\n", "do.env": "DO_AUTH_TOKEN=do-longer-token\nX=cf-abc\n"})

    for t, vals in [("token abc123 rejected", ["abc123"]), ("aaaa", ["aa"]), ("x-long-y", ["x-long-y", "long"]),
                    ("nothing", []), ("a a a", ["a"])]:
        rec(C, f"scrub {t!r}", "dnsjob.scrub", lambda c, t=t, v=vals: dnsjob.scrub(t, v), [t, vals])

    def run_case(nm, script, hidden):
        def call(c):
            with tmpdir() as t, mock.patch.object(dnsjob.time, "time", lambda: NOW):
                p = t / "dns-apply.json"
                st = dnsjob.run(p, ["sh", "-c", script], hidden)
                return {"returned": st, "saved": dnsjob.read_state(p)}
        rec(C, f"run: {nm}", "dnsjob.run", call, ["$TMP/dns-apply.json", ["sh", "-c", script], hidden],
            setup={"clock": NOW})
    run_case("ok, secret hidden", "echo building; echo 'token tok-abcdef123 rejected'; exit 0", ["tok-abcdef123"])
    run_case("fails", "echo NOT OK; exit 1", [])
    run_case("exit 3 with stderr", "echo out; echo err >&2; exit 3", [])
    run_case("ansi codes removed", r"printf '\033[1;32mOK\033[0m done\n\033[31mred\033[0m\n'", [])
    run_case("no output", "true", [])
    run_case("output tail kept", "i=0; while [ $i -lt 1000 ]; do echo line-$i-xxxxxxxx; i=$((i+1)); done", [])
    run_case("no trailing newline", "printf 'a\\nb'", [])
    run_case("invalid utf-8 replaced", r"printf 'bad \377 byte\n'", [])

    def call(c):
        with tmpdir() as t, mock.patch.object(dnsjob.time, "time", lambda: NOW):
            p = t / "dns-apply.json"
            return dnsjob.run(p, ["/nonexistent/tinyguy-install.sh"], [])
    rec(C, "run: command missing", "dnsjob.run", call, ["$TMP/dns-apply.json", ["/nonexistent/tinyguy-install.sh"], []],
        setup={"clock": NOW})

    def call(c):
        with tmpdir() as t:
            p = t / "dns-apply.json"
            p.write_text('{"running": false, "error": "", "output": "x"}')
            with mock.patch.object(dnsjob, "STATE", p):
                return dnsjob.main(["status"])
    rec(C, "main status", "dnsjob.main", call, [["status"]], setup={"state_text": '{"running": false, "error": "", "output": "x"}'},
        capture_stdout=True)

    def call(c):
        with tmpdir() as t, mock.patch.object(dnsjob, "STATE", t / "none.json"):
            return dnsjob.main(["status"])
    rec(C, "main status, no state", "dnsjob.main", call, [["status"]], capture_stdout=True)

    def call(c):
        with mock.patch.object(dnsjob.os, "geteuid", lambda: 1000):
            return dnsjob.main(["run"])
    rec(C, "main run as non-root", "dnsjob.main", call, [["run"]], setup={"euid": 1000}, capture_stdout=True)
    rec(C, "main bad argument", "dnsjob.main", lambda c: dnsjob.main(["nope"]), [["nope"]], capture_stdout=True)
    rec(C, "main no argument", "dnsjob.main", lambda c: dnsjob.main([]), [[]], capture_stdout=True)


# ================================================================== mail

def record_mail():
    C = group("mail.json", "tinyguy.mail",
              "Where a case needs fixed paths, mail.MSMTPRC, ALIASES, APT_CONF, UNIT_DIR, STAMP_DIR are moved into $TMP "
              "(setup.paths says so). build() has formatdate and make_msgid fixed. $REPO is the checkout "
              "(mail.REPO, used in the unit files).")
    for n in ("MARK", "WATCHED", "DROPIN_NAME", "ALERT_EVERY", "CERT_WARN_DAYS", "DISK_WARN_PCT", "SENDMAIL", "API", "UA",
              "ALERT_UNIT", "DAILY_UNIT", "DROPIN"):
        const(C, f"mail.{n}", getattr(mail, n))
    for n in ("MAIL_ENV", "MSMTPRC", "ALIASES", "APT_CONF", "UNIT_DIR", "STAMP_DIR"):
        const(C, f"mail.{n}", str(getattr(mail, n)))

    env_ok = {"RESEND_API_KEY": "re_sendingkey123", "MAIL_FROM": "tinyguy@example.com",
              "MAIL_NAME": "tinyguy (tinyguy.example.com)", "ALERTS_TO": "a@example.com, b@example.com"}

    for nm, text in [("full", "# c\nRESEND_API_KEY=re_x\nMAIL_FROM=tinyguy@example.com\nALERTS_TO=a@example.com\n"),
                     ("quotes", 'A="x"\nB=\'y\'\n C = z \n'), ("comments", "#A=1\n  #B=2\nC=3\nnoequals\n"),
                     ("equals in value", "K=a=b\n"), ("empty", ""), ("missing", None)]:
        def call(c, text=text):
            with tmpdir() as t:
                p = t / "mail.env"
                if text is not None:
                    p.write_text(text)
                return mail.read_env(p)
        rec(C, f"read_env: {nm}", "mail.read_env", call, ["$TMP/mail.env"], setup={"file_text": text})

    for nm, env in [("all set", env_ok), ("empty", {}), ("no key", {**env_ok, "RESEND_API_KEY": ""}),
                    ("no from", {k: v for k, v in env_ok.items() if k != "MAIL_FROM"}),
                    ("no alerts", {k: v for k, v in env_ok.items() if k != "ALERTS_TO"}),
                    ("no name is fine", {k: v for k, v in env_ok.items() if k != "MAIL_NAME"})]:
        rec(C, f"configured: {nm}", "mail.configured", lambda c, e=env: mail.configured(e), [env])

    for nm, env in [("all", env_ok), ("some empty, extra ignored", {"RESEND_API_KEY": "re_x", "MAIL_FROM": "",
                                                                    "ALERTS_TO": "a@example.com", "OTHER": "z"}), ("none", {})]:
        def call(c, env=env):
            with tmpdir() as t:
                p = t / "etc" / "mail.env"
                mail.write_env(env, p)
                return {"text": p.read_text(), "mode": oct(stat.S_IMODE(p.stat().st_mode))}
        rec(C, f"write_env: {nm}", "mail.write_env", call, [env, "$TMP/etc/mail.env"])

    for to in ["a@example.com", "a@example.com, b@example.com", " a@example.com ,, b@example.com ,", "", None]:
        env = {} if to is None else {"ALERTS_TO": to}
        rec(C, f"recipients {to!r}", "mail.recipients", lambda c, e=env: mail.recipients(e), [env])

    def build_call(env, to, subject, body):
        def call(c):
            with mock.patch.object(mail, "formatdate", lambda localtime=True: "Thu, 01 Jan 2026 00:00:00 +0000"), \
                    mock.patch.object(mail, "make_msgid", lambda domain=None: f"<fixed.id@{domain}>"):
                m = mail.build(env, to, subject, body)
                return {"headers": [[k, v] for k, v in m.items()], "as_string": m.as_string(),
                        "as_bytes": m.as_bytes()}
        return call
    for nm, env, to, subj, body in [
        ("plain", env_ok, ["a@example.com"], "Hello", "Body line\n"),
        ("two recipients, no name", {k: v for k, v in env_ok.items() if k != "MAIL_NAME"}, ["a@example.com", "b@example.com"], "Subj", "x"),
        ("non-ascii", env_ok, ["a@example.com"], "Café ✓", "Grüße\n"),
        ("long line", env_ok, ["a@example.com"], "Long", "w" * 1200 + "\n"),
        ("name with comma", {**env_ok, "MAIL_NAME": "Tiny, Guy"}, ["a@example.com"], "s", "b"),
    ]:
        rec(C, f"build: {nm}", "mail.build", build_call(env, to, subj, body), [env, to, subj, body],
            setup={"formatdate": "Thu, 01 Jan 2026 00:00:00 +0000", "make_msgid": "<fixed.id@{domain}>"})
    rec(C, "build: missing MAIL_FROM", "mail.build", build_call({"ALERTS_TO": "a@example.com"}, ["a@example.com"], "s", "b"),
        [{"ALERTS_TO": "a@example.com"}, ["a@example.com"], "s", "b"])

    def send_call(env, to, rc=0, out="", errt=""):
        def call(c):
            fr = fake_run({(mail.SENDMAIL,): (rc, out, errt)})
            with mock.patch.object(mail.subprocess, "run", fr), \
                    mock.patch.object(mail, "formatdate", lambda localtime=True: "Thu, 01 Jan 2026 00:00:00 +0000"), \
                    mock.patch.object(mail, "make_msgid", lambda domain=None: f"<fixed.id@{domain}>"):
                try:
                    mail.send(to, "Subject", "Body\n", env)
                finally:
                    c.calls = fr.calls
            return None
        return call
    for nm, env, to, rc, out, errt in [
        ("not configured", {}, ["a@example.com"], 0, "", ""),
        ("no recipient", env_ok, [], 0, "", ""),
        ("ok", env_ok, ["a@example.com", "b@example.com"], 0, "", ""),
        ("sendmail fails with stderr", env_ok, ["a@example.com"], 78, "", "msmtp: authentication failed (method PLAIN)\n"),
        ("sendmail fails with stdout only", env_ok, ["a@example.com"], 1, "out msg", ""),
        ("sendmail fails silently", env_ok, ["a@example.com"], 75, "", ""),
        ("sendmail long error kept last 300", env_ok, ["a@example.com"], 1, "", "E" * 200 + "F" * 200),
    ]:
        call = send_call(env, to, rc, out, errt)
        rec(C, f"send: {nm}", "mail.send", call, [to, "Subject", "Body\n", env],
            setup={"sendmail": {"returncode": rc, "stdout": out, "stderr": errt}},
            after=lambda c: getattr(c, "calls", []))
        C[-1]["sendmail_calls"] = C[-1].pop("after")

    # Resend
    rec(C, "Resend.call GET", "mail.Resend.call", lambda c: mail.Resend("re_full").call("GET", "/domains"),
        ["GET", "/domains"], setup={"key": "re_full"}, http=[{"json": {"data": []}}])
    rec(C, "Resend.call POST", "mail.Resend.call", lambda c: mail.Resend("re_full").call("POST", "/domains", {"name": "example.com"}),
        ["POST", "/domains", {"name": "example.com"}], setup={"key": "re_full"}, http=[{"json": {"id": "d1"}}])
    rec(C, "Resend.call empty body", "mail.Resend.call", lambda c: mail.Resend("re_full").call("POST", "/domains/d1/verify"),
        ["POST", "/domains/d1/verify"], setup={"key": "re_full"}, http=[{"raw": ""}])
    rec(C, "Resend.call HTTP error", "mail.Resend.call", lambda c: mail.Resend("re_full").call("GET", "/domains"),
        ["GET", "/domains"], setup={"key": "re_full"},
        http=[{"http_error": 401, "body": '{"statusCode":401,"message":"API key is invalid","name":"validation_error"}'}])
    rec(C, "Resend.call HTTP error long body", "mail.Resend.call", lambda c: mail.Resend("re_full").call("GET", "/x"),
        ["GET", "/x"], setup={"key": "re_full"}, http=[{"http_error": 500, "body": "z" * 400}])
    dom = {"id": "d1", "name": "example.com", "status": "not_started", "region": "us-east-1", "records": []}
    rec(C, "Resend.domain found", "mail.Resend.domain", lambda c: mail.Resend("re_full").domain("example.com"),
        ["example.com"], setup={"key": "re_full"},
        http=[{"json": {"data": [{"id": "d0", "name": "example.org"}, {"id": "d1", "name": "example.com"}]}}, {"json": dom}])
    rec(C, "Resend.domain added", "mail.Resend.domain", lambda c: mail.Resend("re_full").domain("example.com"),
        ["example.com"], setup={"key": "re_full"}, http=[{"json": {"data": []}}, {"json": dom}])
    rec(C, "Resend.domain no data key", "mail.Resend.domain", lambda c: mail.Resend("re_full").domain("example.com"),
        ["example.com"], setup={"key": "re_full"}, http=[{"json": {}}, {"json": dom}])

    for n, d in [("send", "example.com"), ("resend._domainkey", "example.com"), ("send.example.com", "example.com"),
                 ("send.example.com.", "example.com"), ("other.org.", "example.com"), ("", "example.com"), ("@", "example.com"),
                 ("example.com", "example.com"), ("SEND", "Example.COM"), ("send.mail", "mail.example.com"),
                 ("send.mail.example.com", "mail.example.com"), (".", "example.com")]:
        rec(C, f"record_fqdn {n!r} {d!r}", "mail.record_fqdn", lambda c, n=n, d=d: mail.record_fqdn(n, d), [n, d])

    resend_records = [
        {"record": "SPF", "name": "send", "type": "MX", "ttl": "Auto", "status": "not_started",
         "value": "feedback-smtp.us-east-1.amazonses.com", "priority": 10},
        {"record": "SPF", "name": "send", "value": "\"v=spf1 include:amazonses.com ~all\"", "type": "TXT", "ttl": "Auto"},
        {"record": "DKIM", "name": "resend._domainkey", "value": "p=MIGfMA0GCSqGSIb3DQEB", "type": "TXT", "ttl": "Auto"},
        {"record": "DKIM", "name": "x._domainkey", "value": "x.dkim.example.net.", "type": "CNAME"},
        {"record": "Receiving", "name": "@", "type": "MX", "value": "inbound-smtp.us-east-1.amazonaws.com", "priority": 10},
        {"record": "Tracking", "name": "links", "type": "CNAME", "value": "links.example.net"},
        {"record": "DKIM", "name": "weird", "type": "A", "value": "1.2.3.4"},
    ]
    rec(C, "dns_wanted: Resend's usual records", "mail.dns_wanted", lambda c: mail.dns_wanted(resend_records, "example.com"),
        [resend_records, "example.com"])
    rec(C, "dns_wanted: empty", "mail.dns_wanted", lambda c: mail.dns_wanted([], "example.com"), [[], "example.com"])
    rec(C, "dns_wanted: fully qualified name", "mail.dns_wanted",
        lambda c: mail.dns_wanted([{"record": "DKIM", "name": "resend._domainkey.example.com.", "type": "TXT", "value": " p=K "}], "example.com"),
        [[{"record": "DKIM", "name": "resend._domainkey.example.com.", "type": "TXT", "value": " p=K "}], "example.com"])
    rec(C, "dns_wanted: outside the domain", "mail.dns_wanted",
        lambda c: mail.dns_wanted([{"record": "SPF", "name": "send.example.org.", "type": "TXT", "value": "v=spf1"}], "example.com"),
        [[{"record": "SPF", "name": "send.example.org.", "type": "TXT", "value": "v=spf1"}], "example.com"])
    rec(C, "dns_wanted: missing fields", "mail.dns_wanted",
        lambda c: mail.dns_wanted([{"record": "SPF", "type": "MX"}], "example.com"), [[{"record": "SPF", "type": "MX"}], "example.com"])

    for t, d in [("TXT", ' "v=spf1 -all" '), ("TXT", "P=ABC"), ("MX", "Feedback.Example.com."), ("CNAME", " X.example.com "),
                 ("A", "100.64.0.1")]:
        rec(C, f"_norm {t} {d!r}", "mail._norm", lambda c, t=t, d=d: mail._norm(t, d), [t, d])

    W = mail.dns_wanted(resend_records[:3], "example.com")
    plan_cases = [
        ("nothing there", W, "example.com", []),
        ("all ok (case, dots, quotes)", W, "example.com", [
            {"id": 1, "type": "MX", "name": "send", "data": "Feedback-SMTP.us-east-1.amazonses.com."},
            {"id": 2, "type": "TXT", "name": "send", "data": "\"v=spf1 include:amazonses.com ~all\""},
            {"id": 3, "type": "TXT", "name": "resend._domainkey", "data": "p=MIGfMA0GCSqGSIb3DQEB"}]),
        ("updates, unrelated TXT left alone", W, "example.com", [
            {"id": 1, "type": "MX", "name": "send", "data": "other.example.com"},
            {"id": 2, "type": "TXT", "name": "send", "data": "v=spf1 -all"},
            {"id": 4, "type": "TXT", "name": "send", "data": "google-site-verification=x"},
            {"id": 3, "type": "TXT", "name": "resend._domainkey", "data": "p=OLD"}]),
        ("two SPF: conflict", W, "example.com", [
            {"id": 2, "type": "TXT", "name": "send", "data": "v=spf1 -all"},
            {"id": 5, "type": "TXT", "name": "send", "data": "v=spf1 ~all"}]),
        ("zone above the domain", mail.dns_wanted(resend_records[:3], "mail.example.com"), "example.com", [
            {"id": 9, "type": "TXT", "name": "resend._domainkey.mail", "data": "p=MIGfMA0GCSqGSIb3DQEB"}]),
        ("CNAME update", [{"type": "CNAME", "fqdn": "x.example.com", "value": "a.example.net", "priority": None}], "example.com",
         [{"id": 1, "type": "CNAME", "name": "x", "data": "b.example.net"}]),
    ]
    for nm, w, z, ex in plan_cases:
        rec(C, f"dns_plan: {nm}", "mail.dns_plan", lambda c, w=w, z=z, ex=ex: mail.dns_plan(w, z, ex), [w, z, ex])

    # apply_dns
    def apply_dns_case(nm, wanted, apply, dc, text, http):
        def call(c):
            with tmpdir() as t:
                f = t / "dns.env"
                if text is not None:
                    f.write_text(text)
                with mock.patch.object(dp, "env_file", lambda d, *a, **k: f):
                    return mail.apply_dns(wanted, apply, c.out.append, dnscfg(**dc))
        rec(C, f"apply_dns: {nm}", "mail.apply_dns", call, [wanted, apply, "<out>", {"dns": dc}],
            setup={"credentials_file": "$TMP/dns.env", "env_file_text": text}, http=http, capture_out=True)
    apply_dns_case("manual provider", W, True, {"provider": "manual"}, None, [])
    apply_dns_case("route53 with MX without priority", [{"type": "MX", "fqdn": "send.example.com", "value": "fb.example.net", "priority": None}] + W[1:],
                   False, {"provider": "route53"}, None, [])
    do_env = "DO_AUTH_TOKEN=dop-tok\n"
    apply_dns_case("digitalocean report", W, False, {"provider": "digitalocean"}, do_env,
                   [{"json": {"domains": [{"name": "example.com"}]}}, {"json": {"domain_records": []}}])
    apply_dns_case("digitalocean apply", W, True, {"provider": "digitalocean"}, do_env,
                   [{"json": {"domains": [{"name": "example.com"}]}},
                    {"json": {"domain_records": [{"id": 3, "type": "TXT", "name": "resend._domainkey", "data": "p=OLD"}]}},
                    {"json": {}}, {"json": {}}, {"json": {}}])
    apply_dns_case("digitalocean ok and conflict", W, True, {"provider": "digitalocean"}, do_env,
                   [{"json": {"domains": [{"name": "example.com"}]}},
                    {"json": {"domain_records": [
                        {"id": 1, "type": "MX", "name": "send", "data": "other.example.com."},
                        {"id": 2, "type": "TXT", "name": "send", "data": "v=spf1 include:amazonses.com ~all"},
                        {"id": 3, "type": "TXT", "name": "resend._domainkey", "data": "p=MIGfMA0GCSqGSIb3DQEB"}]}}])
    apply_dns_case("no zone", W, True, {"provider": "digitalocean"}, do_env,
                   [{"json": {"domains": [{"name": "example.org"}]}}])
    apply_dns_case("long value shortened in label", [{"type": "TXT", "fqdn": "resend._domainkey.example.com", "value": "p=" + "A" * 100,
                                                     "priority": None}], False, {"provider": "digitalocean"}, do_env,
                   [{"json": {"domains": [{"name": "example.com"}]}}, {"json": {"domain_records": []}}])
    apply_dns_case("api error", W, True, {"provider": "digitalocean"}, do_env,
                   [{"http_error": 401, "body": '{"message":"Unable to authenticate you"}'}])
    apply_dns_case("missing credentials", W, True, {"provider": "digitalocean"}, None, [])

    # system files text
    rec(C, "msmtprc", "mail.msmtprc", lambda c: mail.msmtprc(env_ok), [env_ok])
    rec(C, "msmtprc missing MAIL_FROM", "mail.msmtprc", lambda c: mail.msmtprc({}), [{}])
    rec(C, "aliases", "mail.aliases", lambda c: mail.aliases(env_ok), [env_ok])
    rec(C, "aliases none", "mail.aliases", lambda c: mail.aliases({}), [{}])
    rec(C, "apt_conf", "mail.apt_conf", lambda c: mail.apt_conf(env_ok), [env_ok])
    rec(C, "alert_unit", "mail.alert_unit", lambda c: mail.alert_unit(), [])
    rec(C, "daily_units", "mail.daily_units", lambda c: mail.daily_units(), [])
    rec(C, "system_files", "mail.system_files",
        lambda c: {str(p): {"text": t, "mode": oct(m)} for p, (t, m) in mail.system_files(env_ok).items()}, [env_ok])

    # apply_system / status with paths in $TMP
    @contextlib.contextmanager
    def paths(t, env, systemctl_enabled=0):
        fr = fake_run({("systemctl", "is-enabled"): (systemctl_enabled, "", ""),
                       ("journalctl",): (0, "2026-01-01T00:00:00+0000 host msmtp[1]: host=smtp.resend.com status=250\n", ""),
                       ("dig",): (0, '"p=MIGf"\n', "")})
        with mock.patch.object(mail, "MSMTPRC", t / "msmtprc"), mock.patch.object(mail, "ALIASES", t / "aliases"), \
                mock.patch.object(mail, "APT_CONF", t / "apt" / "52tinyguy-mail"), mock.patch.object(mail, "UNIT_DIR", t / "systemd"), \
                mock.patch.object(mail, "read_env", lambda path=None: dict(env)), mock.patch.object(mail.subprocess, "run", fr):
            yield fr
    P = {"MSMTPRC": "$TMP/msmtprc", "ALIASES": "$TMP/aliases", "APT_CONF": "$TMP/apt/52tinyguy-mail", "UNIT_DIR": "$TMP/systemd"}

    def tree(t):
        return {str(p.relative_to(t)): oct(stat.S_IMODE(p.stat().st_mode)) for p in sorted(t.rglob("*")) if p.is_file()}

    def sys_case(nm, env, steps, enabled=0):
        def call(c):
            with tmpdir() as t, paths(t, env, enabled) as fr:
                res = []
                for chk in steps:
                    lines = []
                    res.append({"check": chk, "changed": mail.apply_system(chk, lines.append), "output": lines})
                return {"runs": res, "files": tree(t), "subprocess": fr.calls}
        rec(C, f"apply_system: {nm}", "mail.apply_system", call, [steps, "<out>"],
            setup={"paths": P, "mail_env": env, "systemctl is-enabled returncode": enabled})
    sys_case("not set up", {}, [False])
    sys_case("check on empty system", env_ok, [True])
    sys_case("write, then nothing to do", env_ok, [False, False, True])
    sys_case("timer not enabled", env_ok, [False], enabled=1)

    def call(c):
        with tmpdir() as t, paths(t, env_ok) as fr:
            mail.apply_system(False, lambda s: None)
            (t / "aliases").write_text("changed\n")
            os.chmod(t / "msmtprc", 0o644)
            lines = []
            ch = mail.apply_system(True, lines.append)
            lines2 = []
            ch2 = mail.apply_system(False, lines2.append)
            return {"check": {"changed": ch, "output": lines}, "apply": {"changed": ch2, "output": lines2}}
    rec(C, "apply_system: drift in text and mode", "mail.apply_system", call, [], setup={"paths": P, "mail_env": env_ok})

    def status_case(nm, spec, env, written):
        def call(c):
            with tmpdir() as t, paths(t, env) as fr:
                if written:
                    mail.apply_system(False, lambda s: None)
                return mail.status(mkcfg(spec))
        rec(C, f"status: {nm}", "mail.status", call, [spec],
            setup={"paths": P, "mail_env": env, "system_files_written": written,
                   "dig": '"p=MIGf"', "journalctl": "one msmtp line"}, capture_stdout=True)
    status_case("not set up", {"domain": "example.com"}, {}, False)
    status_case("set up, files written", {"domain": "example.com", "mail_domain": "example.com"}, env_ok, True)
    status_case("set up, files missing, no mail_domain", {"domain": "example.com"},
                {k: v for k, v in env_ok.items() if k != "MAIL_NAME"}, False)

    # alert
    def alert_case(nm, stamp_age):
        def call(c):
            with tmpdir() as t:
                sent = []
                fr = fake_run({("systemctl", "status"): (3, "● ssh.service - OpenBSD Secure Shell server\n     Active: failed\n", ""),
                               ("journalctl",): (0, "2026-01-01T00:00:00+0000 host sshd[1]: fatal\n", "")})
                stamps = t / "stamps"
                if stamp_age is not None:
                    stamps.mkdir()
                    (stamps / "ssh.service").touch()
                    os.utime(stamps / "ssh.service", (NOW - stamp_age, NOW - stamp_age))
                with mock.patch.object(mail, "STAMP_DIR", stamps), mock.patch.object(mail.socket, "getfqdn", lambda: "box.example.com"), \
                        mock.patch.object(mail.subprocess, "run", fr), mock.patch.object(mail, "read_env", lambda path=None: dict(env_ok)), \
                        mock.patch.object(mail, "send", lambda to, s, b, e=None: sent.append({"to": to, "subject": s, "body": b})):
                    rc = mail.alert("ssh.service", now=NOW)
                return {"returned": rc, "sent": sent, "subprocess": [x["argv"] for x in fr.calls],
                        "stamp_exists": (stamps / "ssh.service").exists()}
        rec(C, f"alert: {nm}", "mail.alert", call, ["ssh.service", NOW],
            setup={"stamp_age_seconds": stamp_age, "getfqdn": "box.example.com", "TZ": "UTC", "mail_env": env_ok})
    alert_case("first alert", None)
    alert_case("within the hour: nothing sent", 600)
    alert_case("an hour later", 3600)

    def call(c):
        with tmpdir() as t:
            with mock.patch.object(mail, "STAMP_DIR", t / "s"), mock.patch.object(mail.socket, "getfqdn", lambda: "box.example.com"), \
                    mock.patch.object(mail.subprocess, "run", fake_run({})), mock.patch.object(mail, "read_env", lambda path=None: dict(env_ok)), \
                    mock.patch.object(mail, "send", lambda *a, **k: None):
                mail.alert("tinyguy-term@alice/x.service", now=NOW)
                return sorted(p.name for p in (t / "s").iterdir())
    rec(C, "alert: stamp name for a unit with a slash", "mail.alert", call, ["tinyguy-term@alice/x.service", NOW])

    # daily_problems
    def daily_case(nm, cert, mounts, usage, failed):
        def call(c):
            def cdl(host, port=443):
                if isinstance(cert, str):
                    raise {"OSError": OSError, "KeyError": KeyError, "ValueError": ValueError}[cert.split(":")[0]](cert.split(":", 1)[1])
                return cert

            class U:
                def __init__(s, total, used, free): s.total, s.used, s.free = total, used, free
            with mock.patch.object(mail, "cert_days_left", cdl), \
                    mock.patch.object(mail.os.path, "ismount", lambda m: m in mounts), \
                    mock.patch.object(mail.shutil, "disk_usage", lambda m: U(*usage[m])), \
                    mock.patch.object(mail.subprocess, "run", fake_run({("systemctl", "list-units"): (0, failed, "")})):
                return mail.daily_problems(mkcfg({"domain": "example.com"}))
        rec(C, f"daily_problems: {nm}", "mail.daily_problems", call, [{"domain": "example.com"}],
            setup={"cert_days_left": cert, "mounts": mounts, "disk_usage(total,used,free)": usage, "failed_units": failed})
    G = 2 ** 30
    daily_case("all well", 60.0, ["/"], {"/": (100 * G, 50 * G, 50 * G)}, "")
    daily_case("cert soon, disks full, failed units", 3.4,
               ["/", "/home", "/var/lib/docker"],
               {"/": (100 * G, 95 * G, 5 * G), "/home": (200 * G, 180 * G, 20 * G), "/var/lib/docker": (10 * G, 1 * G, 9 * G)},
               "ssh.service loaded failed failed OpenBSD Secure Shell server\n  \ndocker.service loaded failed failed Docker\n")
    daily_case("cert check fails (OSError)", "OSError:[Errno 61] Connection refused", ["/"], {"/": (1, 0, 1)}, "")
    daily_case("cert check fails (KeyError)", "KeyError:notAfter", ["/"], {"/": (1, 0, 1)}, "")
    daily_case("exactly 14 days, exactly 90%", 14.0, ["/"], {"/": (100, 90, 10)}, "")
    daily_case("13.6 days rounds to 14", 13.6, ["/"], {"/": (100, 89, 11)}, "")

    # default_alerts_to: the users file is hermetic's TINYGUY_USERS_FILE
    from tinyguy import users as usr
    for nm, data in [("admins with addresses", {"users": [
                         {"login": "a@example.com", "unix": "a", "role": "admin", "status": "active"},
                         {"login": "b@example.com", "unix": "b", "role": "member", "status": "active"},
                         {"login": "c@example.com", "unix": "c", "role": "admin", "status": "invited"},
                         {"login": "plainname", "unix": "d", "role": "admin", "status": "active"},
                         {"login": "e@example.com", "unix": "e", "role": "admin", "status": "active"}]}),
                     ("no users file", None), ("bad users file", "{not json")]:
        def call(c, data=data):
            with tmpdir() as t:
                f = t / "users.json"
                if isinstance(data, dict):
                    f.write_text(json.dumps(data))
                elif data is not None:
                    f.write_text(data)
                with mock.patch.object(usr, "USERS_FILE", f):
                    return mail.default_alerts_to(mkcfg({"domain": "example.com"}))
        rec(C, f"default_alerts_to: {nm}", "mail.default_alerts_to", call, [{"domain": "example.com"}],
            setup={"users_json": data})

    # setup
    def setup_case(nm, spec, key, existing_env, alerts_to, new_key, http, typed_alerts="", statuses_note=None):
        def call(c):
            written = []
            with tmpdir() as t, \
                    mock.patch.object(mail.getpass, "getpass", lambda prompt="": key), \
                    mock.patch("builtins.input", lambda prompt="": typed_alerts), \
                    mock.patch.object(mail.time, "sleep", lambda s: None), \
                    mock.patch.object(mail.socket, "gethostname", lambda: "box"), \
                    mock.patch.object(mail, "read_env", lambda path=None: dict(existing_env)), \
                    mock.patch.object(mail, "write_env", lambda env, path=None: written.append(dict(env))), \
                    mock.patch.object(mail, "apply_system", lambda check, out=print: out("  (apply_system ran)")), \
                    mock.patch.object(mail, "default_alerts_to", lambda c: ""), \
                    mock.patch.object(dp, "env_file", lambda d, *a, **k: t / "dns.env"):
                (t / "dns.env").write_text("DO_AUTH_TOKEN=dop-tok\n")
                rc = mail.setup(mkcfg(spec), alerts_to, new_key)
                c.written = written
            return rc
        rec(C, f"setup: {nm}", "mail.setup", call, [spec, alerts_to, new_key],
            setup={"getpass": key, "input": typed_alerts, "mail_env": existing_env, "dns_env": "DO_AUTH_TOKEN=dop-tok\n",
                   "notes": "time.sleep, write_env, apply_system and default_alerts_to('') replaced; gethostname 'box'"},
            http=http, capture_stdout=True, after=lambda c: getattr(c, "written", []))
        C[-1]["written_env"] = C[-1].pop("after")
    base = {"domain": "example.com", "mail_domain": "example.com"}
    setup_case("no mail_domain", {"domain": "example.com"}, "re_full", {}, "", False, [])
    setup_case("not a Resend key", base, "sk_nope", {}, "", False, [])
    dom = {"id": "d1", "name": "example.com", "status": "not_started", "region": "us-east-1",
           "records": resend_records[:3]}
    flow = [{"json": {"data": []}}, {"json": dom},
            {"json": {"domains": [{"name": "example.com"}]}}, {"json": {"domain_records": []}},
            {"json": {}}, {"json": {}}, {"json": {}},
            {"json": {"object": "domain", "id": "d1"}},
            {"json": {"id": "d1", "status": "pending"}}, {"json": {"id": "d1", "status": "verified"}},
            {"json": {"id": "k1", "token": "re_sendingonly"}}]
    setup_case("full flow, new key", base, "re_full", {}, "ops@example.com", False, flow)
    flow_keep = flow[:9] + [{"json": {"id": "d1", "status": "pending"}}] * 11
    setup_case("keeps the key, never verified, alerts from input, bad list", base, " re_full ",
               {"RESEND_API_KEY": "re_old", "ALERTS_TO": ""}, "", False, flow_keep, typed_alerts="not-an-address")
    setup_case("keeps existing ALERTS_TO", base, "re_full",
               {"RESEND_API_KEY": "re_old", "ALERTS_TO": "x@example.com"}, "", False,
               flow[:9] + [{"json": {"status": "verified"}}])

    # main
    def main_case(nm, argv, euid=0, extra=None):
        def call(c):
            with mock.patch.object(mail.os, "geteuid", lambda: euid), contextlib.ExitStack() as st:
                for p in (extra or []):
                    st.enter_context(p)
                return mail.main(argv)
        rec(C, f"main: {nm}", "mail.main", call, [argv], setup={"euid": euid}, capture_stdout=True)
    main_case("non-root", ["status"], euid=1000)
    main_case("no subcommand", [])
    main_case("unknown subcommand", ["nope"])
    main_case("test, not set up", ["test"], extra=[mock.patch.object(mail, "read_env", lambda path=None: {}),
                                                   mock.patch.object(cfg, "load", lambda *a, **k: mkcfg({"domain": "example.com"}))])
    sent = []
    main_case("test to an address", ["test", "x@example.com"], extra=[
        mock.patch.object(mail, "read_env", lambda path=None: dict(env_ok)),
        mock.patch.object(mail, "send", lambda to, s, b, e=None: sent.append({"to": to, "subject": s, "body": b})),
        mock.patch.object(mail.socket, "getfqdn", lambda: "box.example.com"),
        mock.patch.object(cfg, "load", lambda *a, **k: mkcfg({"domain": "example.com"}))])
    C[-1]["sent"] = norm(list(sent))
    sent.clear()
    main_case("daily with problems", ["daily"], extra=[
        mock.patch.object(mail, "read_env", lambda path=None: dict(env_ok)),
        mock.patch.object(mail, "daily_problems", lambda c: ["one", "two"]),
        mock.patch.object(mail, "send", lambda to, s, b, e=None: sent.append({"to": to, "subject": s, "body": b})),
        mock.patch.object(mail.socket, "getfqdn", lambda: "box.example.com"),
        mock.patch.object(cfg, "load", lambda *a, **k: mkcfg({"domain": "example.com"}))])
    C[-1]["sent"] = norm(list(sent))
    main_case("apply not set up", ["apply", "--check"], extra=[mock.patch.object(mail, "read_env", lambda path=None: {})])


def main():
    record_dnsprovider()
    record_clients()
    record_dns()
    record_dnsjob()
    record_mail()
    total = 0
    for name, data in FILES.items():
        (HERE / name).write_text(json.dumps(data, indent=1, ensure_ascii=False) + "\n")
        total += len(data["cases"])
        print(f"{name}: {len(data['cases'])} cases")
    print(f"total: {total}")


if __name__ == "__main__":
    main()

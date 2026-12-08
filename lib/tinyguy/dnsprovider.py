"""DNS providers: the certificate's DNS challenge (Caddy) and the public records.

The machine config's optional [dns] table picks one (lib/tinyguy/config.py):

    [dns]
    provider = "cloudflare"        # default "digitalocean"

For each built-in provider this module knows:
  - the Caddy module the edge image is built with (edge/Dockerfile, DNS_MODULE),
  - the `dns …` line Caddy uses for the DNS challenge (written by `dev sync` to
    ~/.local/state/tinyguy/tls-dns.caddy, imported inside each `tls { }` block),
  - the variables its credentials file must set,
  - a records client, when `dev dns` and `dev mail setup` can create records
    through the provider's API (DigitalOcean, Cloudflare, Hetzner, Porkbun, Gandi).
    Without one, they print the records to create by hand. A records client also
    checks credentials (check()) before they are saved.

Any other Caddy DNS module: provider = "manual" (or no provider) with
caddy_module and caddy_dns; its records are created by hand.

Credentials: /etc/edge/dns.env (root, 600), KEY=value lines. A DigitalOcean machine
without that file uses /etc/edge/do.env, the file earlier setups wrote.

Python standard library only.
"""

from __future__ import annotations

import json
import re
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass
from pathlib import Path

DNS_ENV = Path("/etc/edge/dns.env")
LEGACY_DO_ENV = Path("/etc/edge/do.env")
DEFAULT_PROVIDER = "digitalocean"
# Where the edge container finds the generated snippet (render.TLS_DNS_FILE on the host).
TLS_DNS_IMPORT = "/etc/edge-gen/tls-dns.caddy"


class DnsApiError(RuntimeError):
    """A provider's API refused or failed a call. status: the HTTP status (0: no answer;
    None: an error inside a successful answer). detail: the reason, short, for people."""

    def __init__(self, message: str, status: int | None = None, detail: str = ""):
        super().__init__(message)
        self.status = status
        self.detail = detail or message


# ------------------------------------------------------------------ records clients
#
# A records client works with records named relative to their zone ("@" for the zone
# itself, "*.dev" for *.dev.<zone>), whatever the provider's API uses:
#   zones()                                  -> zone names, e.g. ["example.com"]
#   records(zone)                            -> [{"id", "type", "name", "data"}]
#   create(zone, type, name, data, ttl, priority=None)
#   update(zone, record_id, type, name, data, ttl, priority=None)
# data for CNAME and MX is a host name without the trailing dot.


def _reason(body: str) -> str:
    """The message in a provider's JSON error answer, or the answer's start."""
    try:
        j = json.loads(body)
    except ValueError:
        return body[:200]
    if isinstance(j, dict):
        errs = j.get("errors")
        if isinstance(errs, list) and errs and isinstance(errs[0], dict):        # Cloudflare
            chain = errs[0].get("error_chain") or [{}]
            return "; ".join(str(x) for x in (errs[0].get("message"), chain[0].get("message")) if x)[:200]
        if isinstance(j.get("error"), dict):                                     # Hetzner
            return str(j["error"].get("message", ""))[:200]
        if j.get("message"):                                                     # Porkbun, Gandi, DigitalOcean
            return str(j["message"])[:200]
    return body[:200]


# Answers that mean "these credentials are wrong" though their HTTP status says otherwise.
_CREDENTIAL_ERRORS = ("INVALID_API_KEYS", '"code":6003', '"code": 6003', "Invalid format for Authorization header")


def _request(url: str, method: str, token: str | None, body: dict | None, what: str):
    """One JSON call. token: sent as "Authorization: Bearer <token>"; None sends no
    Authorization header (Porkbun takes its keys in the body)."""
    headers = {"Content-Type": "application/json", "User-Agent": "tinyguy/1"}
    if token is not None:
        headers["Authorization"] = f"Bearer {token}"
    req = urllib.request.Request(
        url, method=method, data=json.dumps(body).encode() if body is not None else None, headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=20) as r:
            return json.loads(r.read() or b"{}")
    except urllib.error.HTTPError as e:
        raw = e.read().decode(errors="replace")[:2000]
        code = 401 if e.code == 400 and any(x in raw for x in _CREDENTIAL_ERRORS) else e.code
        raise DnsApiError(f"{what} {method} {url}: HTTP {e.code} {raw[:300]}", code,
                          f"HTTP {e.code}: {_reason(raw)}".strip()) from None
    except urllib.error.URLError as e:
        raise DnsApiError(f"{what} {method} {url}: {e.reason}", 0, str(e.reason)[:200]) from None


def _relative(fqdn: str, zone: str) -> str:
    """A record's full name relative to its zone: "@" for the zone itself."""
    fqdn = fqdn.rstrip(".")
    if fqdn == zone:
        return "@"
    return fqdn[: -(len(zone) + 1)] if fqdn.endswith("." + zone) else fqdn


# ------------------------------------------------------------------ checking credentials
#
# Each records client has check(domain) -> {"ok": bool, "message": str}: are the
# credentials accepted, and can they see the zone that holds <domain>? The message is
# short, for people, and never contains a credential.

class _Checks:
    label = ""
    works = "Token works"           # what an accepted credential is called in messages
    zone_hint = ""                  # how to give the credential access to a zone it can't see

    def refused(self, e: DnsApiError) -> dict:
        if e.status in (401, 403):
            return {"ok": False, "message": f"{self.label} refused the credentials ({e.detail})"}
        if e.status == 0:
            return {"ok": False, "message": f"couldn't reach {self.label}: {e.detail}"}
        return {"ok": False, "message": f"{self.label} refused the call: {e.detail}"}

    def records_refused(self, zone: str, e: DnsApiError) -> str:
        return f"{self.works} and zone {zone} is there, but its records can't be read: {self.refused(e)['message']}"

    def check(self, domain: str) -> dict:
        from .dns import zone_for
        try:
            zones = self.zones()
        except DnsApiError as e:
            return self.refused(e)
        zone = zone_for(domain, zones)
        if zone is None:
            return {"ok": False, "message": f"{self.works}, but it can't see {domain}: {self.zone_hint}"}
        try:
            self.records(zone)
        except DnsApiError as e:
            return {"ok": False, "message": self.records_refused(zone, e)}
        return {"ok": True, "message": f"{self.works}; zone {zone} found"}


# ------------------------------------------------------------------ record sets
#
# Hetzner and Gandi keep records as record sets: one name and type, a list of values in
# zone-file form (TXT quoted, MX "10 host.", CNAME "host."). A records client lists one
# record per value; its id names the set and the value, so an update replaces that value
# and leaves the set's other values (a site verification beside SPF, say) alone.

def _txt_text(value: str) -> str:
    """A TXT value's text: its quoted strings joined ("a" "b" -> ab), or the value itself."""
    if not value.startswith('"'):
        return value
    parts = re.findall(r'"((?:[^"\\]|\\.)*)"', value)
    return "".join(re.sub(r"\\(.)", r"\1", p) for p in parts)


def _txt_value(text: str) -> str:
    """Text as a TXT value: quoted strings of at most 255 characters each."""
    if text.startswith('"') and text.endswith('"') and len(text) > 1:
        return text
    chunks = [text[i:i + 255] for i in range(0, len(text), 255)] or [""]
    return " ".join('"' + c.replace("\\", "\\\\").replace('"', '\\"') + '"' for c in chunks)


def rr_data(rtype: str, value: str) -> str:
    """A zone-file value as records clients report it (see the interface above)."""
    if rtype == "TXT":
        return _txt_text(value)
    if rtype == "MX":
        parts = value.split(None, 1)
        return (parts[1] if len(parts) == 2 and parts[0].isdigit() else value).rstrip(".")
    if rtype in ("CNAME", "NS"):
        return value.rstrip(".")
    return value


def rr_value(rtype: str, data: str, priority: int | None) -> str:
    """Record data in zone-file form, for a record set."""
    if rtype == "TXT":
        return _txt_value(data)
    if rtype == "MX":
        return f"{10 if priority is None else priority} {data.rstrip('.')}."
    if rtype in ("CNAME", "NS"):
        return data.rstrip(".") + "."
    return data


class _RecordSets(_Checks):
    # Subclasses: rrsets(zone) -> [(name, type, [values])], get_set(zone, name, type) ->
    # [values] or None, put_set(zone, name, type, values, ttl, exists).

    def records(self, zone: str) -> list[dict]:
        return [{"id": json.dumps([name, rtype, v]), "type": rtype, "name": name, "data": rr_data(rtype, v)}
                for name, rtype, values in self.rrsets(zone) for v in values]

    def create(self, zone: str, rtype: str, name: str, data: str, ttl: int, priority: int | None = None) -> None:
        new = rr_value(rtype, data, priority)
        have = self.get_set(zone, name, rtype)
        if have is None:
            self.put_set(zone, name, rtype, [new], ttl, False)
        elif new not in have:
            self.put_set(zone, name, rtype, have + [new], ttl, True)

    def update(self, zone: str, record_id, rtype: str, name: str, data: str, ttl: int,
               priority: int | None = None) -> None:
        old = json.loads(record_id)[2]
        new = rr_value(rtype, data, priority)
        have = self.get_set(zone, name, rtype)
        values = [new if v == old else v for v in (have or [])]
        if new not in values:
            values.append(new)
        self.put_set(zone, name, rtype, list(dict.fromkeys(values)), ttl, have is not None)


class DigitalOcean(_Checks):
    """DigitalOcean's API v2 (token with the domain scope)."""
    label = "DigitalOcean"
    zone_hint = "add the domain in DigitalOcean (Networking → Domains), in the team the token belongs to"
    API = "https://api.digitalocean.com/v2"

    def __init__(self, env: dict[str, str]):
        self.token = env["DO_AUTH_TOKEN"]

    def call(self, method: str, path: str, body: dict | None = None) -> dict:
        return _request(self.API + path, method, self.token, body, self.label)

    def zones(self) -> list[str]:
        return [d["name"] for d in self.call("GET", "/domains?per_page=200")["domains"]]

    def records(self, zone: str) -> list[dict]:
        return [{"id": r["id"], "type": r["type"], "name": r["name"], "data": r["data"]}
                for r in self.call("GET", f"/domains/{zone}/records?per_page=200")["domain_records"]]

    @staticmethod
    def _body(rtype: str, name: str, data: str, ttl: int, priority: int | None) -> dict:
        # DigitalOcean takes CNAME and MX targets as absolute names (trailing dot).
        body = {"type": rtype, "name": name, "ttl": ttl,
                "data": data + ("." if rtype in ("MX", "CNAME") and not data.endswith(".") else "")}
        if priority is not None:
            body["priority"] = priority
        return body

    def create(self, zone: str, rtype: str, name: str, data: str, ttl: int, priority: int | None = None) -> None:
        self.call("POST", f"/domains/{zone}/records", self._body(rtype, name, data, ttl, priority))

    def update(self, zone: str, record_id, rtype: str, name: str, data: str, ttl: int,
               priority: int | None = None) -> None:
        self.call("PUT", f"/domains/{zone}/records/{record_id}", self._body(rtype, name, data, ttl, priority))


class Cloudflare(_Checks):
    """Cloudflare's API v4 (API token with Zone:Read and DNS:Edit)."""
    label = "Cloudflare"
    zone_hint = "give it Zone:Read and DNS:Edit on that zone"
    API = "https://api.cloudflare.com/client/v4"

    def __init__(self, env: dict[str, str]):
        self.token = env["CF_API_TOKEN"]
        self._ids: dict[str, str] = {}

    def call(self, method: str, path: str, body: dict | None = None) -> dict:
        out = _request(self.API + path, method, self.token, body, self.label)
        if not out.get("success", False):
            why = "; ".join(str(x.get("message", x) if isinstance(x, dict) else x) for x in out.get("errors") or []) or "no success"
            raise DnsApiError(f"{self.label} {method} {path}: {out.get('errors')}", None, why[:200])
        return out

    def _pages(self, path: str) -> list[dict]:
        sep = "&" if "?" in path else "?"
        out, page = [], 1
        while True:
            r = self.call("GET", f"{path}{sep}per_page=100&page={page}")
            out += r.get("result") or []
            if page >= int((r.get("result_info") or {}).get("total_pages") or 1):
                return out
            page += 1

    def zones(self) -> list[str]:
        zs = self._pages("/zones")
        for z in zs:
            self._ids[z["name"]] = z["id"]
        return [z["name"] for z in zs]

    def zone_id(self, zone: str) -> str:
        if zone not in self._ids:
            found = self.call("GET", "/zones?name=" + urllib.parse.quote(zone)).get("result") or []
            if not found:
                raise DnsApiError(f"{self.label}: no zone {zone}")
            self._ids[zone] = found[0]["id"]
        return self._ids[zone]

    _relative = staticmethod(_relative)

    @staticmethod
    def _fqdn(name: str, zone: str) -> str:
        return zone if name == "@" else f"{name}.{zone}"

    def records(self, zone: str) -> list[dict]:
        return [{"id": r["id"], "type": r["type"], "name": self._relative(r["name"], zone),
                 "data": str(r.get("content", ""))}
                for r in self._pages(f"/zones/{self.zone_id(zone)}/dns_records")]

    def _body(self, zone: str, rtype: str, name: str, data: str, ttl: int, priority: int | None) -> dict:
        body = {"type": rtype, "name": self._fqdn(name, zone), "content": data.rstrip("."), "ttl": ttl}
        if rtype in ("A", "AAAA", "CNAME"):
            # The names point at tailnet addresses, which Cloudflare's proxy can't reach.
            body["proxied"] = False
        if priority is not None:
            body["priority"] = priority
        return body

    def create(self, zone: str, rtype: str, name: str, data: str, ttl: int, priority: int | None = None) -> None:
        self.call("POST", f"/zones/{self.zone_id(zone)}/dns_records",
                  self._body(zone, rtype, name, data, ttl, priority))

    def update(self, zone: str, record_id, rtype: str, name: str, data: str, ttl: int,
               priority: int | None = None) -> None:
        self.call("PUT", f"/zones/{self.zone_id(zone)}/dns_records/{record_id}",
                  self._body(zone, rtype, name, data, ttl, priority))

    def check(self, domain: str) -> dict:
        # A user token answers /user/tokens/verify; an account token doesn't (it has its own
        # verify call under the account), so a failed verify falls through to the zone list.
        try:
            status = (self.call("GET", "/user/tokens/verify").get("result") or {}).get("status", "active")
        except DnsApiError as e:
            out = super().check(domain)
            return out if out["ok"] or "refused" not in out["message"] else self.refused(e)
        if status != "active":
            return {"ok": False, "message": f"Cloudflare says the token is {status}"}
        return super().check(domain)


class Hetzner(_RecordSets):
    """Hetzner's Cloud API (DNS zones in the Hetzner Console), with the same API token the
    Caddy module (caddy-dns/hetzner/v2, libdns/hetzner/v2) uses."""
    label = "Hetzner"
    API = "https://api.hetzner.cloud/v1"
    zone_hint = "the zone must be in the Hetzner Console project the token was made in"

    def __init__(self, env: dict[str, str]):
        self.token = env["HETZNER_API_TOKEN"]

    def call(self, method: str, path: str, body: dict | None = None) -> dict:
        return _request(self.API + path, method, self.token, body, self.label)

    def _pages(self, path: str, key: str) -> list[dict]:
        sep = "&" if "?" in path else "?"
        out, page = [], 1
        while True:
            r = self.call("GET", f"{path}{sep}per_page=50&page={page}")
            out += r.get(key) or []
            nxt = ((r.get("meta") or {}).get("pagination") or {}).get("next_page")
            if not nxt:
                return out
            page = int(nxt)

    @staticmethod
    def _q(s: str) -> str:
        return urllib.parse.quote(s, safe="@*")

    def zones(self) -> list[str]:
        return [z["name"] for z in self._pages("/zones", "zones")]

    def rrsets(self, zone: str) -> list[tuple]:
        return [(r["name"], r["type"], [x["value"] for x in r.get("records") or []])
                for r in self._pages(f"/zones/{self._q(zone)}/rrsets", "rrsets")]

    def get_set(self, zone: str, name: str, rtype: str) -> list[str] | None:
        try:
            r = self.call("GET", f"/zones/{self._q(zone)}/rrsets/{self._q(name)}/{rtype}")
        except DnsApiError as e:
            if e.status == 404:
                return None
            raise
        return [x["value"] for x in (r.get("rrset") or {}).get("records") or []]

    def put_set(self, zone: str, name: str, rtype: str, values: list[str], ttl: int, exists: bool) -> None:
        records = [{"value": v} for v in values]
        if exists:
            self.call("POST", f"/zones/{self._q(zone)}/rrsets/{self._q(name)}/{rtype}/actions/set_records",
                      {"records": records})
        else:
            self.call("POST", f"/zones/{self._q(zone)}/rrsets",
                      {"name": name, "type": rtype, "ttl": max(ttl, 60), "records": records})


class Porkbun(_Checks):
    """Porkbun's API v3: POST with the API key and secret key in the JSON body. Porkbun
    has no list of DNS zones: the zones are the account's domains (/domain/listAll)."""
    label = "Porkbun"
    API = "https://api.porkbun.com/api/json/v3"
    works = "API keys work"
    zone_hint = "the domain must be in this Porkbun account"
    MIN_TTL = 600           # Porkbun's usual minimum

    def __init__(self, env: dict[str, str]):
        self.keys = {"apikey": env["PORKBUN_API_KEY"], "secretapikey": env["PORKBUN_API_SECRET_KEY"]}

    def call(self, path: str, body: dict | None = None) -> dict:
        out = _request(self.API + path, "POST", None, {**self.keys, **(body or {})}, self.label)
        if out.get("status") != "SUCCESS":
            why = str(out.get("message") or out.get("status"))[:200]
            raise DnsApiError(f"{self.label} {path}: {why}", None, why)
        return out

    def zones(self) -> list[str]:
        out, start = [], 0
        while True:
            got = self.call("/domain/listAll", {"start": str(start)}).get("domains") or []
            out += [d["domain"] for d in got]
            if len(got) < 1000:             # Porkbun answers at most 1000 per call
                return out
            start += len(got)

    def records(self, zone: str) -> list[dict]:
        return [{"id": str(r["id"]), "type": r["type"], "name": _relative(r["name"], zone),
                 "data": str(r.get("content", ""))}
                for r in self.call(f"/dns/retrieve/{urllib.parse.quote(zone)}").get("records") or []]

    def _body(self, rtype: str, name: str, data: str, ttl: int, priority: int | None) -> dict:
        body = {"name": "" if name == "@" else name, "type": rtype, "content": data.rstrip(".") if rtype in
                ("CNAME", "MX") else data, "ttl": max(ttl, self.MIN_TTL)}
        if priority is not None:
            body["prio"] = priority
        return body

    def create(self, zone: str, rtype: str, name: str, data: str, ttl: int, priority: int | None = None) -> None:
        self.call(f"/dns/create/{urllib.parse.quote(zone)}", self._body(rtype, name, data, ttl, priority))

    def update(self, zone: str, record_id, rtype: str, name: str, data: str, ttl: int,
               priority: int | None = None) -> None:
        self.call(f"/dns/edit/{urllib.parse.quote(zone)}/{urllib.parse.quote(str(record_id))}",
                  self._body(rtype, name, data, ttl, priority))

    def records_refused(self, zone: str, e: DnsApiError) -> str:
        return (f"{self.works} and {zone} is in the account, but its records can't be read ({e.detail}): "
                "turn on API access for the domain (Domain Management → the domain → Details)")


class Gandi(_RecordSets):
    """Gandi's LiveDNS API v5, with a personal access token (Bearer)."""
    label = "Gandi"
    API = "https://api.gandi.net/v5/livedns"
    zone_hint = "give the token the domain's technical configuration (or all domains) in the organization"

    def __init__(self, env: dict[str, str]):
        self.token = env["GANDI_BEARER_TOKEN"]

    def call(self, method: str, path: str, body: dict | None = None):
        return _request(self.API + path, method, self.token, body, self.label)

    @staticmethod
    def _q(s: str) -> str:
        return urllib.parse.quote(s, safe="@*")

    def zones(self) -> list[str]:
        out, page = [], 1
        while True:
            got = self.call("GET", f"/domains?per_page=100&page={page}") or []
            out += [d["fqdn"] for d in got]
            if len(got) < 100:
                return out
            page += 1

    def rrsets(self, zone: str) -> list[tuple]:
        return [(r["rrset_name"], r["rrset_type"], list(r.get("rrset_values") or []))
                for r in self.call("GET", f"/domains/{self._q(zone)}/records") or []]

    def get_set(self, zone: str, name: str, rtype: str) -> list[str] | None:
        try:
            r = self.call("GET", f"/domains/{self._q(zone)}/records/{self._q(name)}/{rtype}")
        except DnsApiError as e:
            if e.status == 404:
                return None
            raise
        return list(r.get("rrset_values") or [])

    def put_set(self, zone: str, name: str, rtype: str, values: list[str], ttl: int, exists: bool) -> None:
        # PUT creates the set or replaces its values.
        self.call("PUT", f"/domains/{self._q(zone)}/records/{self._q(name)}/{rtype}",
                  {"rrset_values": values, "rrset_ttl": max(ttl, 300)})


# ------------------------------------------------------------------ registry

@dataclass(frozen=True)
class Provider:
    name: str
    label: str
    module: str                  # Go module path @ an exact version, for `xcaddy build --with`
    caddy_dns: str               # what follows `dns` inside a tls { } block
    env: tuple[str, ...]         # variables the credentials file must set
    records: type | None = None  # records client, or None: records are created by hand
    credentials: str = ""        # what the credentials are, for the docs and messages


PROVIDERS: dict[str, Provider] = {p.name: p for p in (
    Provider("digitalocean", "DigitalOcean", "github.com/caddy-dns/digitalocean@v0.0.0-20250606074528-04bde2867106",
             "digitalocean {env.DO_AUTH_TOKEN}", ("DO_AUTH_TOKEN",), DigitalOcean,
             "API token with the domain scope"),
    Provider("cloudflare", "Cloudflare", "github.com/caddy-dns/cloudflare@v0.2.4",
             "cloudflare {env.CF_API_TOKEN}", ("CF_API_TOKEN",), Cloudflare,
             "API token with Zone:Read and DNS:Edit on the zone"),
    Provider("route53", "Amazon Route 53", "github.com/caddy-dns/route53@v1.6.3",
             # The region is us-east-1 unless AWS_REGION is set; Route 53 itself is global.
             "route53 {\n\taccess_key_id {env.AWS_ACCESS_KEY_ID}\n\tsecret_access_key {env.AWS_SECRET_ACCESS_KEY}\n}",
             ("AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"), None,
             "IAM access key allowed to change the hosted zone's records"),
    Provider("hetzner", "Hetzner", "github.com/caddy-dns/hetzner/v2@v2.0.1",
             "hetzner {env.HETZNER_API_TOKEN}", ("HETZNER_API_TOKEN",), Hetzner,
             "Hetzner Console API token (read and write), from the project that holds the zone"),
    Provider("porkbun", "Porkbun", "github.com/caddy-dns/porkbun@v0.3.1",
             "porkbun {\n\tapi_key {env.PORKBUN_API_KEY}\n\tapi_secret_key {env.PORKBUN_API_SECRET_KEY}\n}",
             ("PORKBUN_API_KEY", "PORKBUN_API_SECRET_KEY"), Porkbun,
             "API key and secret key, with API access turned on for the domain"),
    Provider("namecheap", "Namecheap", "github.com/caddy-dns/namecheap@v1.0.0",
             "namecheap {\n\tapi_key {env.NAMECHEAP_API_KEY}\n\tuser {env.NAMECHEAP_API_USER}\n"
             "\tapi_endpoint https://api.namecheap.com/xml.response\n\tclient_ip {env.NAMECHEAP_CLIENT_IP}\n}",
             ("NAMECHEAP_API_KEY", "NAMECHEAP_API_USER", "NAMECHEAP_CLIENT_IP"), None,
             "API key, account name, and the machine's public IPv4 address (allow-listed in Namecheap)"),
    Provider("gandi", "Gandi", "github.com/caddy-dns/gandi@v1.2.1",
             "gandi {env.GANDI_BEARER_TOKEN}", ("GANDI_BEARER_TOKEN",), Gandi,
             "personal access token with the domain's technical configuration"),
)}
MANUAL = "manual"
NAMES = (*PROVIDERS, MANUAL)

# A Go module path, optionally @version: what xcaddy's --with takes.
MODULE_RE = re.compile(r"^[a-z0-9.-]+\.[a-z]{2,}(/[A-Za-z0-9._~-]+)+(@[A-Za-z0-9._+-]+)?$")
PLACEHOLDER_RE = re.compile(r"\{(?:env\.|\$)([A-Za-z_][A-Za-z0-9_]*)(?::[^}]*)?\}")


def check_caddy_dns(text: str) -> str | None:
    """Why <text> can't follow `dns` in a tls block, or None when it can."""
    if not re.match(r"^[a-z0-9_]+(\s|$)", text):
        return "caddy_dns must start with the module's provider name, e.g. \"porkbun {env.PORKBUN_API_KEY} …\""
    depth = 0
    for ch in text:
        depth += {"{": 1, "}": -1}.get(ch, 0)
        if depth < 0:
            break
    if depth != 0:
        return "caddy_dns has unbalanced braces"
    if "#" in text or "`" in text:
        return "caddy_dns may not contain '#' or '`'"
    return None


# ------------------------------------------------------------------ for a machine's [dns]
# <d> is config.DnsConfig: provider, caddy_module, caddy_dns.

def provider(d) -> Provider | None:
    """The built-in provider, or None for "manual"."""
    return PROVIDERS.get(d.provider)


def label(d) -> str:
    p = provider(d)
    return p.label if p else "your DNS provider"


def module(d) -> str:
    return d.caddy_module or provider(d).module


def caddy_dns(d) -> str:
    return d.caddy_dns or provider(d).caddy_dns


def env_vars(d) -> tuple[str, ...]:
    """Variables the credentials file must set: the built-in's, or every {env.X} / {$X}
    in caddy_dns."""
    if d.caddy_dns:
        return tuple(dict.fromkeys(PLACEHOLDER_RE.findall(d.caddy_dns)))
    return provider(d).env


def env_file(d, dns_env: Path = DNS_ENV, legacy: Path = LEGACY_DO_ENV) -> Path:
    """The credentials file: /etc/edge/dns.env, or /etc/edge/do.env on a DigitalOcean
    machine that has only that one."""
    if d.provider == "digitalocean" and not d.caddy_dns and not dns_env.exists() and legacy.exists():
        return legacy
    return dns_env


def tls_snippet(d, header: str = "") -> str:
    """The generated tls-dns.caddy, imported inside the edge Caddyfile's `tls { }` blocks."""
    return (header + f"# The DNS challenge for the certificates ({d.provider}). Imported inside tls {{ }}.\n"
            f"dns {caddy_dns(d)}\n")


def read_env(path: Path) -> dict[str, str]:
    out = {}
    for line in path.read_text().splitlines():
        if "=" in line and not line.lstrip().startswith("#"):
            k, v = line.split("=", 1)
            out[k.strip()] = v.strip().strip('"').strip("'")
    return out


def records_client(d, path: Path | None = None):
    """A records client for the machine's provider, or None when its records are made by hand.
    Reads the credentials file (root only)."""
    p = provider(d)
    if p is None or p.records is None:
        return None
    path = env_file(d) if path is None else path
    try:
        env = read_env(path)
    except OSError as e:
        raise SystemExit(f"Can't read {path} ({e.strerror}): the {p.label} credentials.") from None
    missing = [k for k in p.env if not env.get(k)]
    if missing:
        raise SystemExit(f"{path} doesn't set {', '.join(missing)} ({p.label}).")
    return p.records(env)


UNCHECKED = "can't be checked before the certificate is requested"


def check(name: str, env: dict[str, str], domain: str) -> dict:
    """Try a provider's credentials (saved or not) against <domain>'s zone:
    {"ok": True | False | None, "message"}. None: the provider has no records client, so
    nothing here can try them. The message never contains a credential."""
    p = PROVIDERS.get(name)
    if p is None or p.records is None:
        return {"ok": None, "message": UNCHECKED}
    missing = [k for k in p.env if not env.get(k)]
    if missing:
        return {"ok": False, "message": f"{', '.join(missing)} not set"}
    try:
        out = p.records(env).check(domain)
    except DnsApiError as e:            # a client's own check let one through
        out = {"ok": False, "message": f"{p.label}: {e.detail}"}
    msg = out["message"]
    for v in env.values():
        if len(v) >= 4:
            msg = msg.replace(v, "[hidden]")
    return {"ok": out["ok"], "message": msg}


def manual_lines(records: list[tuple[str, str, str, int, int | None]]) -> list[str]:
    """(fqdn, type, value, ttl, priority) as lines to copy into the provider's control panel."""
    out = []
    for fqdn, rtype, value, ttl, prio in records:
        extra = f"  priority {prio}" if prio is not None else ""
        out.append(f"  {fqdn}  {rtype}  {value}  TTL {ttl}{extra}")
    return out

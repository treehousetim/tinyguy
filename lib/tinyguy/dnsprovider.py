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
    through the provider's API. Without one, they print the records to create by hand.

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
    pass


# ------------------------------------------------------------------ records clients
#
# A records client works with records named relative to their zone ("@" for the zone
# itself, "*.dev" for *.dev.<zone>), whatever the provider's API uses:
#   zones()                                  -> zone names, e.g. ["example.com"]
#   records(zone)                            -> [{"id", "type", "name", "data"}]
#   create(zone, type, name, data, ttl, priority=None)
#   update(zone, record_id, type, name, data, ttl, priority=None)
# data for CNAME and MX is a host name without the trailing dot.


def _request(url: str, method: str, token: str, body: dict | None, what: str) -> dict:
    req = urllib.request.Request(
        url, method=method,
        data=json.dumps(body).encode() if body is not None else None,
        headers={"Authorization": f"Bearer {token}", "Content-Type": "application/json",
                 "User-Agent": "tinyguy/1"})
    try:
        with urllib.request.urlopen(req, timeout=20) as r:
            return json.loads(r.read() or b"{}")
    except urllib.error.HTTPError as e:
        detail = e.read().decode(errors="replace")[:300]
        raise DnsApiError(f"{what} {method} {url}: HTTP {e.code} {detail}") from None
    except urllib.error.URLError as e:
        raise DnsApiError(f"{what} {method} {url}: {e.reason}") from None


class DigitalOcean:
    """DigitalOcean's API v2 (token with the domain scope)."""
    label = "DigitalOcean"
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


class Cloudflare:
    """Cloudflare's API v4 (API token with Zone:Read and DNS:Edit)."""
    label = "Cloudflare"
    API = "https://api.cloudflare.com/client/v4"

    def __init__(self, env: dict[str, str]):
        self.token = env["CF_API_TOKEN"]
        self._ids: dict[str, str] = {}

    def call(self, method: str, path: str, body: dict | None = None) -> dict:
        out = _request(self.API + path, method, self.token, body, self.label)
        if not out.get("success", False):
            raise DnsApiError(f"{self.label} {method} {path}: {out.get('errors')}")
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

    @staticmethod
    def _relative(fqdn: str, zone: str) -> str:
        fqdn = fqdn.rstrip(".")
        if fqdn == zone:
            return "@"
        return fqdn[: -(len(zone) + 1)] if fqdn.endswith("." + zone) else fqdn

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
             "hetzner {env.HETZNER_API_TOKEN}", ("HETZNER_API_TOKEN",), None,
             "Hetzner Console API token (read and write)"),
    Provider("porkbun", "Porkbun", "github.com/caddy-dns/porkbun@v0.3.1",
             "porkbun {\n\tapi_key {env.PORKBUN_API_KEY}\n\tapi_secret_key {env.PORKBUN_API_SECRET_KEY}\n}",
             ("PORKBUN_API_KEY", "PORKBUN_API_SECRET_KEY"), None,
             "API key and secret key, with API access turned on for the domain"),
    Provider("namecheap", "Namecheap", "github.com/caddy-dns/namecheap@v1.0.0",
             "namecheap {\n\tapi_key {env.NAMECHEAP_API_KEY}\n\tuser {env.NAMECHEAP_API_USER}\n"
             "\tapi_endpoint https://api.namecheap.com/xml.response\n\tclient_ip {env.NAMECHEAP_CLIENT_IP}\n}",
             ("NAMECHEAP_API_KEY", "NAMECHEAP_API_USER", "NAMECHEAP_CLIENT_IP"), None,
             "API key, account name, and the machine's public IPv4 address (allow-listed in Namecheap)"),
    Provider("gandi", "Gandi", "github.com/caddy-dns/gandi@v1.2.1",
             "gandi {env.GANDI_BEARER_TOKEN}", ("GANDI_BEARER_TOKEN",), None,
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


def manual_lines(records: list[tuple[str, str, str, int, int | None]]) -> list[str]:
    """(fqdn, type, value, ttl, priority) as lines to copy into the provider's control panel."""
    out = []
    for fqdn, rtype, value, ttl, prio in records:
        extra = f"  priority {prio}" if prio is not None else ""
        out.append(f"  {fqdn}  {rtype}  {value}  TTL {ttl}{extra}")
    return out

#!/usr/bin/env python3
"""Writes spec/api-v1.openapi.json (OpenAPI 3.1) from the API's route registry.

    python3 tools/openapi.py           write spec/api-v1.openapi.json
    python3 tools/openapi.py --check   exit 1 when the committed file differs

The registry is dashboard/api_v1.py's ROUTES, filled by the modules server.py imports.
Each route has method, path, scope, summary, mcp, body and query; a body or query field
is {"field": (type, required, description)}.
"""
from __future__ import annotations

import json
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
OUT = ROOT / "spec" / "api-v1.openapi.json"

PATH_PARAMS = {
    "name": "The copy's name, or a group's name.",
    "agent": "claude, codex, grok or agy, among the agents an admin turned on.",
    "id": "The job's id.",
}

ERROR_CODES = {
    "400": ("bad_request", "A field is missing or has the wrong type."),
    "401": ("unauthorized", "No token, or a token that is unknown, expired or revoked."),
    "403": ("forbidden", "The token lacks the endpoint's scope, or Act-As isn't allowed."),
    "404": ("not_found", "No such endpoint, copy, agent or job."),
    "409": ("conflict", "The copy's state doesn't allow it."),
    "422": ("refused", "The account helper refused it; the message is its reason, as it gave it."),
    "503": ("unavailable", "A part of the machine the call needs isn't running."),
}


def _field(spec):
    """(type, required, description) from a field spec."""
    if isinstance(spec, dict):
        return spec.get("type", "string"), bool(spec.get("required")), spec.get("description", "")
    typ, required, *rest = spec
    return typ, bool(required), (rest[0] if rest else "")


def _schema(spec) -> dict:
    typ, _, desc = _field(spec)
    out = {"type": typ}
    if desc:
        out["description"] = desc
    return out


def _operation_id(route) -> str:
    if getattr(route, "mcp", None):
        return route.mcp
    words = re.findall(r"[A-Za-z]+", route.path)
    return route.method.lower() + "".join(w.capitalize() for w in words)


def build(routes) -> dict:
    paths: dict = {}
    for r in sorted(routes, key=lambda r: (r.path, r.method)):
        op = {
            "operationId": _operation_id(r),
            "summary": r.summary,
            "security": [{"bearer": [r.scope]}],
            "parameters": [{"$ref": "#/components/parameters/ActAs"}],
        }
        if getattr(r, "mcp", None):
            op["x-mcp-tool"] = r.mcp
        for p in re.findall(r"\{(\w+)\}", r.path):
            param = {"name": p, "in": "path", "required": True, "schema": {"type": "string"}}
            if p in PATH_PARAMS:
                param["description"] = PATH_PARAMS[p]
            op["parameters"].append(param)
        for field, spec in sorted((getattr(r, "query", None) or {}).items()):
            param = {"name": field, "in": "query", "required": _field(spec)[1], "schema": _schema(spec)}
            if _field(spec)[2]:
                param["description"] = _field(spec)[2]
            op["parameters"].append(param)
        body = getattr(r, "body", None) or {}
        if body:
            props = {f: _schema(s) for f, s in sorted(body.items())}
            schema = {"type": "object", "properties": props}
            req = sorted(f for f, s in body.items() if _field(s)[1])
            if req:
                schema["required"] = req
            op["requestBody"] = {"required": bool(req),
                                 "content": {"application/json": {"schema": schema}}}
        op["responses"] = {"200": {"description": "The result, as JSON.",
                                   "content": {"application/json": {"schema": {"type": "object"}}}}}
        for status in ("400", "401", "403", "404", "409", "422", "503"):
            op["responses"][status] = {"$ref": f"#/components/responses/E{status}"}
        paths.setdefault("/api/v1" + r.path, {})[r.method.lower()] = op

    responses = {}
    for status, (code, text) in ERROR_CODES.items():
        responses[f"E{status}"] = {
            "description": f"{code}: {text}",
            "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Error"}}}}
    return {
        "openapi": "3.1.0",
        "info": {
            "title": "Tiny Guy API",
            "version": "1",
            "description": ("Your copies, branches, sites, checks, errors and agents. Reachable from "
                            "tailnet devices only. Each call carries a personal API token. An admin's "
                            "token may send Act-As to run one call as another person. Routes that "
                            "start long work answer 202 with {job}; read it at /api/v1/jobs/{id}."),
            "license": {"name": "MIT"},
        },
        "servers": [{"url": "https://{dashboard}", "variables": {
            "dashboard": {"default": "dev.example.com", "description": "Your dashboard's address."}}}],
        "security": [{"bearer": []}],
        "paths": paths,
        "components": {
            "securitySchemes": {"bearer": {
                "type": "http", "scheme": "bearer",
                "description": ("A personal API token (tg_...) from Settings > Personal > API tokens. "
                                "Scopes: read, control, agents, admin (admin has no endpoints yet).")}},
            "parameters": {"ActAs": {
                "name": "Act-As", "in": "header", "required": False, "schema": {"type": "string"},
                "description": ("An admin's token only: run this call as this person (their login). "
                                "Refused for another admin, a revoked person or a login without an "
                                "account. Audited; the response carries acting_as.")}},
            "schemas": {"Error": {
                "type": "object", "required": ["error"],
                "properties": {"error": {"type": "object", "required": ["code", "message"], "properties": {
                    "code": {"type": "string", "enum": [c for c, _ in ERROR_CODES.values()]},
                    "message": {"type": "string"}}}}}},
            "responses": responses,
        },
    }


def render(routes) -> str:
    return json.dumps(build(routes), indent=2, sort_keys=True) + "\n"


def load_routes():
    sys.path[:0] = [str(ROOT / "dashboard"), str(ROOT / "lib")]
    import api_v1  # noqa: E402
    import api_v1_agents, api_v1_copies, api_v1_sites  # noqa: E402,F401
    return api_v1.ROUTES


def main(argv) -> int:
    text = render(load_routes())
    if "--check" in argv:
        if not OUT.exists() or OUT.read_text() != text:
            print("spec/api-v1.openapi.json is out of date: run python3 tools/openapi.py")
            return 1
        return 0
    OUT.write_text(text)
    print(f"wrote {OUT.relative_to(ROOT)}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))

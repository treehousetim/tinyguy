"""The MCP server (dashboard/mcp.py): POST /mcp with JSON-RPC 2.0, the Bearer token, the tools
made from the API v1 routes that have an MCP name, filtered by the token's scopes, and tool calls
that run through api_v1.dispatch_as with Act-As."""

import json
import sys
import types
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "lib"))
sys.path.insert(0, str(ROOT / "dashboard"))
sys.path.insert(0, str(ROOT / "tests"))
import hermetic  # noqa: E402,F401

import api_v1  # noqa: E402
import mcp  # noqa: E402

ApiError = api_v1.ApiError
CALLS = []          # (who the call ran as, the admin acting, the tool, its params, its body)


def _branches(ctx, params, body):
    CALLS.append((ctx.login, ctx.actor, "list_branches", dict(params), dict(body)))
    return 200, {"branches": ["main", "dev"], "copy": params["name"]}


def _new_branch(ctx, params, body):
    CALLS.append((ctx.login, ctx.actor, "create_branch", dict(params), dict(body)))
    if params["name"] == "gone":
        raise ApiError(404, "not_found", "No copy named gone")
    return 200, {"copy": params["name"], "branch": body["name"], "from": body.get("from")}


def _logs(ctx, params, body):
    CALLS.append((ctx.login, ctx.actor, "site_logs", dict(params), dict(body)))
    return 200, {"lines": params.get("lines"), "since_start": params.get("since_start")}


def _remove(ctx, params, body):
    raise ApiError(409, "blocked", "The copy has work that isn't pushed", blockers={"dirty": 2})


def _secret(ctx, params, body):
    return 200, ctx.helper({"op": "copy_files", "name": params["name"]})


TEST_ROUTES = [
    ("GET", "/mcptest/{name}/branches", "read", "List a copy's branches", "t_list_branches", None, None, _branches),
    ("POST", "/mcptest/{name}/branches", "control", "Create a branch and switch to it", "t_create_branch",
     {"name": ("string", True, "The branch's name"), "from": ("string", False, "Start point")}, None, _new_branch),
    ("GET", "/mcptest/{name}/logs", "read", "The site's log", "t_site_logs", None,
     {"lines": ("integer", False, "How many lines"), "since_start": ("boolean", False, "")}, _logs),
    ("DELETE", "/mcptest/{name}", "control", "Remove a copy", "t_remove_copy", None, None, _remove),
    ("GET", "/mcptest/{name}/files", "read", "A copy's files", "t_files", None, None, _secret),
    ("GET", "/mcptest/{name}/plain", "read", "Not a tool", None, None, None, _branches),
]
TB = None
TOK = {}


def setUpModule():
    global TB
    before = list(api_v1.ROUTES)
    for method, path, scope, summary, tool, body, query, fn in TEST_ROUTES:
        api_v1.route(method, path, scope, summary, mcp=tool, body=body, query=query)(fn)
    setUpModule.added = [r for r in api_v1.ROUTES if r not in before]
    TB = api_v1.TestBackend(helper=lambda p: {"ok": True, "files": []}).install()
    TB.person("pat@example.com")
    TB.person("bob@example.com")
    TB.person("ann@example.com", role="admin")
    TB.person("old@example.com", status="revoked")
    TOK["read"] = TB.token("pat@example.com", scopes=("read",), name="read only")
    TOK["all"] = TB.token("pat@example.com", name="laptop")
    TOK["admin"] = TB.token("tim@example.com", role="admin", name="admin laptop")


def tearDownModule():
    TB.uninstall()
    for r in setUpModule.added:          # the registry is shared with the other tests (OpenAPI)
        api_v1.ROUTES.remove(r)


def post(payload, token="all", headers=None, raw=None):
    h = {"Content-Type": "application/json", "Accept": "application/json, text/event-stream"}
    if token:
        h["Authorization"] = f"Bearer {TOK.get(token, token)}"
    h.update(headers or {})
    status, rh, body = mcp.handle("POST", h, raw if raw is not None else json.dumps(payload).encode())
    if body is not None:
        body = json.loads(json.dumps(body))          # what server.py sends is JSON
    return status, rh, body


def call(tool, args, token="all", id_=7):
    status, _, out = post({"jsonrpc": "2.0", "id": id_, "method": "tools/call",
                           "params": {"name": tool, "arguments": args}}, token)
    assert status == 200, (status, out)
    return out


class Transport(unittest.TestCase):
    def test_no_token_is_401_with_a_bearer_challenge(self):
        status, h, out = post({"jsonrpc": "2.0", "id": 1, "method": "ping"}, token=None)
        self.assertEqual(status, 401)
        self.assertTrue(h["WWW-Authenticate"].startswith("Bearer"))
        self.assertEqual(out["error"]["code"], "unauthorized")

    def test_a_bad_token_is_401_invalid_token(self):
        status, h, _ = post({"jsonrpc": "2.0", "id": 1, "method": "ping"}, token="tg_nope")
        self.assertEqual(status, 401)
        self.assertIn('error="invalid_token"', h["WWW-Authenticate"])

    def test_get_and_delete_are_405(self):
        for m in ("GET", "DELETE"):
            status, h, _ = mcp.handle(m, {"Authorization": f"Bearer {TOK['all']}"}, b"")
            self.assertEqual(status, 405)
            self.assertEqual(h["Allow"], "POST")

    def test_initialize(self):
        status, h, out = post({"jsonrpc": "2.0", "id": 1, "method": "initialize",
                               "params": {"protocolVersion": "2025-06-18", "capabilities": {},
                                          "clientInfo": {"name": "test", "version": "1"}}})
        self.assertEqual(status, 200)
        self.assertTrue(h["Mcp-Session-Id"])
        r = out["result"]
        self.assertEqual(out["id"], 1)
        self.assertEqual(r["protocolVersion"], "2025-06-18")
        self.assertEqual(r["capabilities"], {"tools": {}})
        self.assertEqual(r["serverInfo"]["name"], "tinyguy")

    def test_initialize_accepts_2025_03_26_and_answers_its_own_for_others(self):
        for asked, answered in (("2025-03-26", "2025-03-26"), ("2024-11-05", "2025-06-18"), (None, "2025-06-18")):
            _, _, out = post({"jsonrpc": "2.0", "id": 1, "method": "initialize",
                              "params": {"protocolVersion": asked}})
            self.assertEqual(out["result"]["protocolVersion"], answered)

    def test_the_session_id_is_never_required(self):
        status, _, out = post({"jsonrpc": "2.0", "id": "a", "method": "tools/list"})
        self.assertEqual(status, 200)
        self.assertIn("tools", out["result"])
        status, _, _ = post({"jsonrpc": "2.0", "id": 2, "method": "ping"}, headers={"Mcp-Session-Id": "whatever"})
        self.assertEqual(status, 200)

    def test_notifications_get_202_and_no_body(self):
        status, _, out = post({"jsonrpc": "2.0", "method": "notifications/initialized"})
        self.assertEqual((status, out), (202, None))

    def test_ping(self):
        _, _, out = post({"jsonrpc": "2.0", "id": 3, "method": "ping"})
        self.assertEqual(out, {"jsonrpc": "2.0", "id": 3, "result": {}})

    def test_errors(self):
        status, _, out = post(None, raw=b"{nope")
        self.assertEqual((status, out["error"]["code"]), (400, mcp.PARSE_ERROR))
        _, _, out = post({"jsonrpc": "2.0", "id": 4, "method": "resources/list"})
        self.assertEqual(out["error"]["code"], mcp.METHOD_NOT_FOUND)
        _, _, out = post({"id": 4, "method": "ping"})
        self.assertEqual(out["error"]["code"], mcp.INVALID_REQUEST)
        status, _, _ = post({"jsonrpc": "2.0", "id": 4, "method": "ping"}, headers={"MCP-Protocol-Version": "1999-01-01"})
        self.assertEqual(status, 400)
        status, _, _ = post({"jsonrpc": "2.0", "id": 4, "method": "ping"}, headers={"MCP-Protocol-Version": "2025-03-26"})
        self.assertEqual(status, 200)

    def test_a_batch_is_refused(self):
        status, _, out = post([{"jsonrpc": "2.0", "id": 1, "method": "ping"}])
        self.assertEqual((status, out["error"]["code"]), (400, mcp.INVALID_REQUEST))


class Tools(unittest.TestCase):
    def tools(self, token):
        _, _, out = post({"jsonrpc": "2.0", "id": 1, "method": "tools/list"}, token)
        return {t["name"]: t for t in out["result"]["tools"]}

    def test_one_tool_per_route_with_an_mcp_name_filtered_by_scope(self):
        mine = {"t_list_branches", "t_create_branch", "t_site_logs", "t_remove_copy", "t_files"}
        names = set(self.tools("all"))
        self.assertLessEqual(mine | {"whoami", "get_job"}, names)
        self.assertEqual(names, {r.mcp for r in api_v1.routes() if r.mcp})
        read = set(self.tools("read"))
        self.assertEqual(read & mine, {"t_list_branches", "t_site_logs", "t_files"})
        self.assertEqual(read, {r.mcp for r in api_v1.routes() if r.mcp and r.scope == "read"})

    def test_input_schemas(self):
        t = self.tools("all")
        s = t["t_list_branches"]["inputSchema"]
        self.assertEqual(s["type"], "object")
        self.assertEqual(s["required"], ["name"])
        self.assertEqual(set(s["properties"]), {"name", "act_as"})
        self.assertTrue(t["t_list_branches"]["annotations"]["readOnlyHint"])
        self.assertEqual(t["t_list_branches"]["description"],
                         "List a copy's branches (GET /api/v1/mcptest/{name}/branches)")
        # a body field with the path parameter's name is body_<field>
        s = t["t_create_branch"]["inputSchema"]
        self.assertEqual(set(s["properties"]), {"name", "body_name", "from", "act_as"})
        self.assertEqual(s["required"], ["name", "body_name"])
        self.assertEqual(s["properties"]["body_name"], {"type": "string", "description": "The branch's name"})
        self.assertFalse(t["t_create_branch"]["annotations"]["readOnlyHint"])
        s = t["t_site_logs"]["inputSchema"]
        self.assertEqual(s["properties"]["lines"]["type"], "integer")
        self.assertEqual(s["properties"]["since_start"], {"type": "boolean"})
        self.assertEqual(s["properties"]["act_as"]["type"], "string")
        self.assertNotIn("required", t["whoami"]["inputSchema"])

    def test_a_call_runs_the_route(self):
        CALLS.clear()
        r = call("t_list_branches", {"name": "shop"})["result"]
        self.assertNotIn("isError", r)
        self.assertEqual(r["content"][0]["type"], "text")
        self.assertEqual(json.loads(r["content"][0]["text"]), {"branches": ["main", "dev"], "copy": "shop"})
        self.assertEqual(CALLS, [("pat@example.com", "", "list_branches", {"name": "shop"}, {})])
        me = json.loads(call("whoami", {})["result"]["content"][0]["text"])
        self.assertEqual((me["login"], me["token"]["name"]), ("pat@example.com", "laptop"))

    def test_body_and_query_arguments(self):
        CALLS.clear()
        out = call("t_create_branch", {"name": "shop", "body_name": "feature", "from": "main"})
        self.assertEqual(json.loads(out["result"]["content"][0]["text"]),
                         {"copy": "shop", "branch": "feature", "from": "main"})
        self.assertEqual(CALLS[-1][3:], ({"name": "shop"}, {"name": "feature", "from": "main"}))
        call("t_site_logs", {"name": "shop", "lines": 50, "since_start": True})
        self.assertEqual(CALLS[-1][3], {"name": "shop", "lines": "50", "since_start": "true"})

    def test_bad_arguments_are_a_tool_error(self):
        CALLS.clear()
        for args in ({}, {"name": "shop"}, {"name": "shop", "body_name": 3},
                     {"name": "shop", "body_name": "x", "zap": 1}, {"name": "a/b", "body_name": "x"}):
            r = call("t_create_branch", args)["result"]
            self.assertTrue(r["isError"], args)
            self.assertTrue(r["content"][0]["text"].startswith("bad_request: "), r)
        self.assertEqual(CALLS, [])

    def test_an_unknown_tool_or_one_out_of_scope_is_invalid_params(self):
        out = call("nope", {})
        self.assertEqual(out["error"]["code"], mcp.INVALID_PARAMS)
        out = call("t_create_branch", {"name": "shop", "body_name": "x"}, token="read")
        self.assertEqual(out["error"]["code"], mcp.INVALID_PARAMS)
        self.assertIn("control", out["error"]["message"])

    def test_api_errors_are_tool_errors_with_the_message(self):
        r = call("t_create_branch", {"name": "gone", "body_name": "x"})["result"]
        self.assertTrue(r["isError"])
        self.assertEqual(r["content"][0]["text"], "not_found: No copy named gone")
        r = call("t_remove_copy", {"name": "shop"})["result"]
        self.assertTrue(r["isError"])
        text = r["content"][0]["text"]
        self.assertTrue(text.startswith("blocked: The copy has work that isn't pushed\n"))
        self.assertEqual(json.loads(text.split("\n", 1)[1]), {"blockers": {"dirty": 2}})


class ActAs(unittest.TestCase):
    def test_an_admin_acts_as_a_person_for_one_call(self):
        CALLS.clear()
        TB.audits.clear()
        r = call("t_list_branches", {"name": "shop", "act_as": "pat@example.com"}, token="admin")["result"]
        self.assertNotIn("isError", r)
        text = r["content"][0]["text"]
        self.assertTrue(text.startswith("(acting as pat@example.com)\n"))
        self.assertEqual(json.loads(text.split("\n", 1)[1])["acting_as"], "pat@example.com")
        self.assertEqual(CALLS[-1][:2], ("pat@example.com", "tim@example.com"))
        self.assertTrue(any("as=pat@example.com" in a and "by=tim@example.com" in a for a in TB.audits))
        call("t_list_branches", {"name": "shop"}, token="admin")
        self.assertEqual(CALLS[-1][:2], ("tim@example.com", ""))

    def test_refusals(self):
        for token, who in (("all", "bob@example.com"), ("admin", "ann@example.com"),
                           ("admin", "old@example.com"), ("admin", "nobody@example.com")):
            r = call("t_list_branches", {"name": "shop", "act_as": who}, token=token)["result"]
            self.assertTrue(r["isError"], (token, who))
            self.assertTrue(r["content"][0]["text"].startswith(("forbidden: ", "not_found: ")), r)

    def test_person_only_operations_stay_the_persons(self):
        r = call("t_files", {"name": "shop", "act_as": "pat@example.com"}, token="admin")["result"]
        self.assertTrue(r["isError"])
        self.assertTrue(r["content"][0]["text"].startswith("(acting as pat@example.com)\nforbidden: ")
                        or r["content"][0]["text"].startswith("forbidden: "), r)
        self.assertNotIn("isError", call("t_files", {"name": "shop"})["result"])

    def test_an_act_as_header_applies_to_calls_without_act_as(self):
        CALLS.clear()
        for args in ({"name": "shop"}, {"name": "shop", "act_as": "bob@example.com"}):
            _, _, out = post({"jsonrpc": "2.0", "id": 1, "method": "tools/call",
                              "params": {"name": "t_list_branches", "arguments": args}},
                             token="admin", headers={"Act-As": "pat@example.com"})
            self.assertNotIn("isError", out["result"])
        self.assertEqual([c[:2] for c in CALLS], [("pat@example.com", "tim@example.com"),
                                                  ("bob@example.com", "tim@example.com")])
        status, _, out = post({"jsonrpc": "2.0", "id": 1, "method": "ping"}, token="admin",
                              headers={"Act-As": "ann@example.com"})
        self.assertEqual((status, out["error"]["code"]), (403, "forbidden"))


if __name__ == "__main__":
    unittest.main()

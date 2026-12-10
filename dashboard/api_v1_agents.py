"""API v1: the coding agents in a copy's (or group's) agent terminal.

A copy's agent terminal is the person's tmux session claude-<name>, one window per coding
agent (claude, codex, grok, agy: the ones turned on on this machine). A group's agent
terminal answers under the group's name; a group member's name gives its group. Every call
goes through the account helper, which runs tmux as the person (ops agent_list,
agent_start, agents_close, agent_screen, agent_prompt in lib/tinyguy/provision.py).

Sending a prompt types the text into the agent's window and presses Enter, as the messaging
plugin does (pluginapi.Terminal.type_into). With wait, the call returns when the window's
screen has stayed the same for the helper's AGENT_QUIET seconds (quiet: true) or after
wait seconds (quiet: false), with the last lines of the screen. An admin acting as the
person may prompt, as in View as; ctx audits the call.
"""
from __future__ import annotations

import re

from api_v1 import ApiError, route
from tinyguy import agents as ag

WAIT_MAX = 600
LINES_DEFAULT = 80
LINES_MAX = 2000
TEXT_MAX = 16000

# Escape sequences (CSI, OSC, the two-character ones) and control characters other than
# newline and tab: tmux's capture without -e has none, and the API never passes one on.
_ANSI_RE = re.compile(r"\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]|[\x00-\x08\x0b-\x1f\x7f]")


def strip_ansi(text: str) -> str:
    return _ANSI_RE.sub("", text or "")


def _agent(params: dict) -> str:
    agent = params.get("agent", "")
    if agent not in ag.AGENTS:
        raise ApiError(404, "not_found", f"{agent!r} isn't an agent. The agents: {', '.join(ag.ORDER)}.")
    return agent


def _int(value, field: str, low: int, high: int, default: int) -> int:
    """A number from the body (an integer) or the query (digits)."""
    if value is None or value == "":
        return default
    if isinstance(value, str) and value.strip().isdigit():
        value = int(value.strip())
    if isinstance(value, bool) or not isinstance(value, int) or not low <= value <= high:
        raise ApiError(400, "bad_request", f"{field} must be a number from {low} to {high}")
    return value


@route("GET", "/copies/{name}/agents", scope="read", mcp="list_agents",
       summary="The coding agents turned on on this machine, in a copy's or group's agent terminal: "
               "each one's installed, running, and seconds since its window's screen last changed "
               "(null when it isn't running).")
def list_agents(ctx, params, body):
    r = ctx.helper({"op": "agent_list", "name": params["name"]})
    return 200, [{"agent": a["agent"], "installed": bool(a["installed"]), "running": bool(a["running"]),
                  "quiet_for_seconds": a.get("quiet_for_seconds")} for a in r.get("agents", [])]


@route("POST", "/copies/{name}/agents/{agent}", scope="agents", mcp="start_stop_agent",
       summary="Start or stop one agent's window in a copy's or group's agent terminal. Starting one that "
               "runs already changes nothing. Claude's window isn't stopped while Remote Control is on.",
       body={"action": ("string", True, "start or stop")})
def start_stop_agent(ctx, params, body):
    agent = _agent(params)
    action = body.get("action")
    if action == "start":
        r = ctx.helper({"op": "agent_start", "name": params["name"], "agent": agent})
        return 200, {"agent": agent, "running": True, "started": bool(r.get("started"))}
    if action == "stop":
        ctx.helper({"op": "agents_close", "name": params["name"], "agent": agent})
        return 200, {"agent": agent, "running": False}
    raise ApiError(400, "bad_request", "action must be start or stop")


@route("POST", "/copies/{name}/agents/{agent}/prompt", scope="agents", mcp="prompt_agent",
       summary="Type text into an agent's window and press Enter (each newline becomes a space). With wait, "
               "wait until the window's screen stays the same for 3 seconds (quiet: true) or wait seconds pass "
               "(quiet: false), then return its last lines.",
       body={"text": ("string", True, f"what to type, 1 to {TEXT_MAX} characters"),
             "wait": ("integer", False, f"seconds to wait for the agent to finish, 0 to {WAIT_MAX} (default 0: "
                                        "return right after Enter)"),
             "lines": ("integer", False, f"lines of the screen to return, 1 to {LINES_MAX} (default {LINES_DEFAULT})")})
def prompt_agent(ctx, params, body):
    agent = _agent(params)
    text = body.get("text")
    if not isinstance(text, str) or not text.strip() or len(text) > TEXT_MAX:
        raise ApiError(400, "bad_request", f"text must be 1 to {TEXT_MAX} characters")
    wait = _int(body.get("wait"), "wait", 0, WAIT_MAX, 0)
    lines = _int(body.get("lines"), "lines", 1, LINES_MAX, LINES_DEFAULT)
    r = ctx.helper({"op": "agent_prompt", "name": params["name"], "agent": agent, "text": text,
                    "wait": wait, "lines": lines})
    out = {"sent": True, "quiet": bool(r.get("quiet"))}
    if wait:
        out["screen"] = strip_ansi(r.get("screen", ""))
    return 200, out


@route("GET", "/copies/{name}/agents/{agent}/screen", scope="read", mcp="read_agent_screen",
       summary="The last lines of an agent's window, as text, and the seconds since its screen last changed. "
               "Nothing is typed.",
       query={"lines": ("integer", False, f"lines to return, 1 to {LINES_MAX} (default {LINES_DEFAULT})")})
def read_agent_screen(ctx, params, body):
    agent = _agent(params)
    lines = _int(params.get("lines"), "lines", 1, LINES_MAX, LINES_DEFAULT)
    r = ctx.helper({"op": "agent_screen", "name": params["name"], "agent": agent, "lines": lines})
    return 200, {"agent": agent, "screen": strip_ansi(r.get("screen", "")),
                 "quiet_for_seconds": r.get("quiet_for_seconds")}

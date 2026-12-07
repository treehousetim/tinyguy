"""The coding agents a person can run in a copy's agent terminal, and the files Tiny Guy
installs for them.

Claude Code is always installed (per person, by the root helper's ensure_claude). The
others are turned on in [agents] in /etc/tinyguy/config.toml (the System page's Agents
tab): Gemini CLI and Codex CLI are installed for the whole machine with npm, as root, at
the versions pinned below; Grok Build is installed per person, as the person, with
xAI's installer script, at the version pinned below.

A copy's (or group's) agent terminal is its tmux session, claude-<name>, with one window
per agent, named by the agent's id (bin/agent-window, bin/claude-shell).

With `[agents] messaging = true`, each person's turned-on agents get a skill and a /tell
command that describe tg-tell and tg-read (lib/tinyguy/tell.py). Every file written for
that carries the MARK line, so turning messaging (or an agent) off removes exactly those
files. They are written in the person's home folder, as the person (run_as), never in a
repository.

    python3 -m tinyguy.agents check <agent>     is it known and turned on (bin/claude-term)
    python3 -m tinyguy.agents command <agent>   its window's command, one word per line
    python3 -m tinyguy.agents signin <agent>    the shell command for its sign-in window
    python3 -m tinyguy.agents machine [--check] install / remove the machine-wide ones (root)
"""
from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
from dataclasses import dataclass
from pathlib import Path

from . import config as cfg


@dataclass(frozen=True)
class Agent:
    id: str
    label: str
    command: tuple[str, ...]        # the window's command (bin/claude-shell runs it)
    install: str                    # "person" (in the person's home) or "machine" (npm, as root)
    package: str                    # npm package (machine) or "" (person)
    version: str                    # the pinned version ("" for Claude Code: its own updater)
    signin: str                     # the sign-in command, typed in the person's home terminal
    signin_note: str                # what the sign-in asks for
    needs: str                      # what a person needs to use it
    creds: tuple[str, ...]          # files under ~ whose presence means "signed in"
    key_files: tuple[tuple[str, str], ...]   # (file under ~, variable): an API key set there
    instructions: str               # its instructions file under ~
    remote_control: bool
    untested: bool                  # not yet used with real accounts
    env: tuple[tuple[str, str], ...] = ()     # set in its window (and its sign-in window)


AGENTS: dict[str, Agent] = {a.id: a for a in (
    Agent("claude", "Claude Code", ("claude",), "person", "", "",
          "claude", "In Claude, type /login and follow the link.",
          "A Claude subscription (Pro or Max) or an Anthropic Console account.",
          (".claude/.credentials.json",), (), ".claude/CLAUDE.md", True, False),
    Agent("gemini", "Gemini CLI", ("gemini",), "machine", "@google/gemini-cli", "0.72.0",
          "gemini", "Choose Sign in with Google; open the link it prints and paste the code back.",
          "A Google account (a free tier exists), or a Gemini API key.",
          (".gemini/oauth_creds.json",), ((".gemini/.env", "GEMINI_API_KEY"),), ".gemini/GEMINI.md", False, True,
          (("NO_BROWSER", "true"),)),
    Agent("codex", "Codex CLI", ("codex",), "machine", "@openai/codex", "0.174.0",
          "codex login --device-auth", "Open the link it prints and enter the code it shows.",
          "A ChatGPT plan that includes Codex, or an OpenAI API key.",
          (".codex/auth.json",), (), ".codex/AGENTS.md", False, True),
    Agent("grok", "Grok Build", ("grok",), "person", "", "1.0.104",
          "grok login --device-auth", "Open the link it prints and enter the code it shows.",
          "An xAI account with Grok Build access, or an xAI API key.",
          (".grok/auth.json",), ((".grok/config.toml", "api_key"),), ".grok/AGENTS.md", False, True),
)}
ORDER = tuple(AGENTS)
OPTIONAL = ("gemini", "codex", "grok")
ID_RE = re.compile(r"^[a-z]{1,20}$")

GROK_INSTALLER = "https://x.ai/cli/install.sh"
NPM_PREFIX = Path(os.environ.get("TINYGUY_NPM_PREFIX", "/usr/local"))


def turned_on(c: cfg.Config) -> list[Agent]:
    """The agents turned on on this machine, Claude Code first."""
    return [a for a in AGENTS.values() if c.agents.on(a.id)]


def public(a: Agent, on: bool) -> dict:
    """What the dashboard shows of an agent."""
    return {"id": a.id, "label": a.label, "on": on, "install": a.install, "version": a.version,
            "needs": a.needs, "remote_control": a.remote_control, "untested": a.untested,
            "always": a.id == "claude"}


# ------------------------------------------------------------------ machine-wide (npm, root)
def npm_installed_version(a: Agent, prefix: Path | None = None) -> str:
    """The installed version of a machine-wide agent ("" when it isn't installed)."""
    if a.install != "machine":
        return ""
    f = (prefix or NPM_PREFIX) / "lib" / "node_modules" / a.package / "package.json"
    try:
        return str(json.loads(f.read_text()).get("version", ""))
    except (OSError, ValueError):
        return ""


def machine_plan(c: cfg.Config, prefix: Path | None = None) -> list[tuple[Agent, str]]:
    """What `machine` does: ("install", "remove" or "") for each machine-wide agent."""
    out = []
    for a in AGENTS.values():
        if a.install != "machine":
            continue
        have = npm_installed_version(a, prefix)
        if c.agents.on(a.id):
            out.append((a, "" if have == a.version else "install"))
        else:
            out.append((a, "remove" if have else ""))
    return out


def npm_args(a: Agent, action: str, prefix: Path | None = None) -> list[str]:
    p = str(prefix or NPM_PREFIX)
    if action == "install":
        return ["npm", "install", "--global", "--prefix", p, "--no-fund", "--no-audit", f"{a.package}@{a.version}"]
    return ["npm", "uninstall", "--global", "--prefix", p, a.package]


def machine(c: cfg.Config, check: bool = False, say=print) -> int:
    """Install the turned-on machine-wide agents at their pinned versions and remove the
    turned-off ones. Returns the number that failed."""
    failed = 0
    for a, action in machine_plan(c):
        if not action:
            have = npm_installed_version(a)
            say(f"ok {a.label} {have}" if have else f"ok {a.label} (off)")
            continue
        if check:
            say(f"would {action} {a.label}" + (f" {a.version}" if action == "install" else ""))
            continue
        r = subprocess.run(npm_args(a, action), capture_output=True, text=True, timeout=900, check=False)
        if r.returncode:
            failed += 1
            last = (r.stderr or r.stdout).strip().splitlines()[-3:]
            say(f"NOT OK: {a.label} didn't {action}: {' | '.join(last)[:400]}")
        else:
            say(f"{'installed' if action == 'install' else 'removed'} {a.label}"
                + (f" {a.version}" if action == "install" else ""))
    return failed


# ------------------------------------------------------------------ per person (as the person)
def grok_install_script(version: str) -> str:
    """Grok Build's installer, run as the person (as_user). It downloads the pinned
    release into ~/.grok, links grok into ~/.grok/bin and ~/.local/bin, and adds
    ~/.grok/bin to PATH in ~/.bashrc."""
    return f"curl -fsSL {GROK_INSTALLER} | bash -s {version}"


# Removing Grok Build: what its installer added, except the person's settings and sign-in
# (~/.grok/config.toml, its credentials), which stay for when it is turned on again.
GROK_REMOVE = r"""
set -u
rm -rf "$HOME/.grok/bin" "$HOME/.grok/downloads" "$HOME/.grok/completions"
rm -f "$HOME/.config/fish/completions/grok.fish"
for n in grok agent; do
  l="$HOME/.local/bin/$n"
  if [ -L "$l" ]; then case $(readlink "$l") in *"/.grok/"*) rm -f "$l" ;; esac; fi
done
rc="$HOME/.bashrc"
if [ -f "$rc" ] && grep -qF '# >>> grok installer >>>' "$rc"; then
  sed -i '/^# >>> grok installer >>>$/,/^# <<< grok installer <<<$/d' "$rc"
fi
exit 0
"""


def u_signed_in(home: str, ids: list[str]) -> dict:
    """Run as the person: for each agent, is it signed in? A credentials file exists, or
    an API key is set in its settings file."""
    out = {}
    for i in ids:
        a = AGENTS.get(i)
        if a is None:
            continue
        yes = any(os.path.isfile(os.path.join(home, f)) for f in a.creds)
        for f, var in a.key_files:
            if yes:
                break
            try:
                text = Path(home, f).read_text(errors="replace")
            except OSError:
                continue
            yes = bool(re.search(rf"^\s*(export\s+)?{re.escape(var)}\s*=\s*\S", text, re.M))
        out[i] = yes
    return out


# ------------------------------------------------------------------ messaging files
MARK = "tinyguy:messaging"      # in every file written for messaging; only those are removed
SKILL = "tinyguy-messaging"


def _skill(others: str) -> str:
    return f"""---
name: {SKILL}
description: Send a message to another coding agent running in this Tiny Guy agent terminal (tg-tell), or read the end of its screen (tg-read). Use only when the person asks you to involve another agent, or when the task needs another agent's work.
---
<!-- {MARK}: written by Tiny Guy while messaging between agents is on; it is removed when messaging is turned off. -->

# Messages between agents (Tiny Guy)

This terminal is a Tiny Guy agent terminal: one tmux session per copy, with one window
per coding agent. The agents turned on here: {others}.

- `tg-tell <agent> <message>` types `[from <you>] <message>` into that agent's window and
  presses Enter. Your own id is your window's name; Tiny Guy adds it.
- `tg-read <agent> [lines]` prints the last lines of that agent's window (default 40).

Rules:

- The person sees every message, in both windows. Write each one as you would write to
  them.
- Send a message only when the person asks you to, or when the task needs another
  agent's work. Don't start a conversation for its own sake, and don't answer a message
  that needs no answer.
- One message every 3 seconds at most, and 10 a minute. The person can pause messaging
  from the agent terminal's tab row; tg-tell then says so and sends nothing.
- tg-tell and tg-read work only inside the agent terminal of the person's own copy or
  group.
"""


def _tell_md(others: str, extra_front: str = "") -> str:
    return f"""---
description: Send a message to another agent in this terminal (tg-tell)
argument-hint: <agent> <message>
{extra_front}---
<!-- {MARK}: written by Tiny Guy while messaging between agents is on; it is removed when messaging is turned off. -->

Send a message to another coding agent in this Tiny Guy agent terminal. The first word
of the arguments is the agent's id ({others}); the rest is the message.

Arguments: $ARGUMENTS

Run `tg-tell <agent> '<message>'` as a shell command, with the message quoted for the
shell, and report what it printed. Send it once, as written; don't add to it.
"""


def _tell_toml(others: str) -> str:
    return f"""# {MARK}: written by Tiny Guy while messaging between agents is on; it is removed when messaging is turned off.
description = "Send a message to another agent in this terminal (tg-tell)"
prompt = \"\"\"
Send a message to another coding agent in this Tiny Guy agent terminal. The first word
of the arguments is the agent's id ({others}); the rest is the message.

Arguments: {{{{args}}}}

Run `tg-tell <agent> '<message>'` as a shell command, with the message quoted for the
shell, and report what it printed. Send it once, as written; don't add to it.
\"\"\"
"""


def _grok_tell(others: str) -> str:
    return f"""---
name: tell
description: Send a message to another agent in this terminal (tg-tell)
argument-hint: <agent> <message>
user-invocable: true
disable-model-invocation: true
---
<!-- {MARK}: written by Tiny Guy while messaging between agents is on; it is removed when messaging is turned off. -->

Send a message to another coding agent in this Tiny Guy agent terminal. The first word
of the arguments is the agent's id ({others}); the rest is the message.

Arguments: $ARGUMENTS

Run `tg-tell <agent> '<message>'` as a shell command, with the message quoted for the
shell, and report what it printed. Send it once, as written; don't add to it.
"""


# Every file messaging may write, by agent (paths under ~). The shared skill folder
# ~/.agents/skills is read by Codex, Gemini CLI and Grok Build.
SHARED_SKILL = f".agents/skills/{SKILL}/SKILL.md"
FILES: dict[str, tuple[str, ...]] = {
    "claude": (f".claude/skills/{SKILL}/SKILL.md", ".claude/commands/tell.md"),
    "codex": (SHARED_SKILL, ".codex/prompts/tell.md"),
    "gemini": (SHARED_SKILL, ".gemini/commands/tell.toml"),
    "grok": (SHARED_SKILL, ".grok/skills/tell/SKILL.md"),
}
ALL_FILES = tuple(sorted({f for fs in FILES.values() for f in fs}))


def messaging_files(on_ids: list[str], messaging: bool) -> dict[str, str]:
    """The messaging files a person should have ({path under ~: text}), for these
    turned-on agents. Empty when messaging is off."""
    if not messaging:
        return {}
    ids = [i for i in ORDER if i in on_ids]
    others = ", ".join(ids)
    out: dict[str, str] = {}
    for i in ids:
        for f in FILES[i]:
            if f.endswith(f"{SKILL}/SKILL.md"):
                out[f] = _skill(others)
            elif f == ".claude/commands/tell.md":
                out[f] = _tell_md(others, "allowed-tools: Bash(tg-tell:*)\n")
            elif f == ".codex/prompts/tell.md":
                out[f] = _tell_md(others)
            elif f.endswith(".toml"):
                out[f] = _tell_toml(others)
            elif f == ".grok/skills/tell/SKILL.md":
                out[f] = _grok_tell(others)
    return out


def u_sync_files(home: str, want: dict, candidates: list) -> dict:
    """Run as the person: make the messaging files in their home match <want> ({path
    under ~: text}). A file is written only where there is none, or where the one there
    carries MARK (a person's own tell.md stays); of <candidates>, a file that carries MARK
    and isn't wanted is removed, with its folder when that is left empty. Returns
    {"written": [...], "removed": [...], "kept": [...]}: kept = a file of theirs in the way."""
    import tempfile
    res: dict[str, list] = {"written": [], "removed": [], "kept": []}
    root = Path(home)

    def ours(p: Path) -> bool:
        try:
            return not p.is_symlink() and p.is_file() and MARK in p.read_text(errors="replace")
        except OSError:
            return False

    for rel in sorted(set(candidates) - set(want)):
        p = root / rel
        if ".." in Path(rel).parts or not ours(p):
            continue
        p.unlink()
        res["removed"].append(rel)
        if p.parent.name in (SKILL, "tell"):
            try:
                p.parent.rmdir()
            except OSError:
                pass
    for rel, text in sorted(want.items()):
        p = root / rel
        if ".." in Path(rel).parts:
            continue
        if p.is_symlink() or (p.exists() and not ours(p)):
            res["kept"].append(rel)
            continue
        try:
            if p.read_text() == text:
                continue
        except OSError:
            pass
        p.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        fd, tmp = tempfile.mkstemp(dir=p.parent, prefix=f".{p.name}.")
        try:
            with os.fdopen(fd, "w") as fh:
                fh.write(text)
            os.chmod(tmp, 0o644)
            os.replace(tmp, p)
        except BaseException:
            os.unlink(tmp)
            raise
        res["written"].append(rel)
    return res


# ------------------------------------------------------------------ terminal commands
def window_command(a: Agent) -> list[str]:
    return list(a.command)


def signin_shell(a: Agent) -> str:
    """The sign-in window's shell command (bash -lc). Built from the registry's fixed
    strings only."""
    env = "".join(f"export {k}={v}; " for k, v in a.env)
    return (f"export PATH=\"$HOME/.grok/bin:$HOME/.local/bin:$PATH\"; {env}"
            f"printf '\\n  Signing in to {a.label}. {a.signin_note}\\n\\n'; "
            f"{a.signin}; "
            f"printf '\\n  When you are signed in, close this tab (or type exit).\\n\\n'; exec bash -l")


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="tinyguy-agents")
    ap.add_argument("what", choices=["check", "command", "env", "signin", "machine"])
    ap.add_argument("agent", nargs="?", default="")
    ap.add_argument("--check", action="store_true")
    x = ap.parse_args(argv)
    c = cfg.load()
    if x.what == "machine":
        if os.geteuid() != 0 and not x.check:
            print("agents machine is for root (setup/base.sh runs it)", file=sys.stderr)
            return 2
        return 1 if machine(c, x.check) else 0
    a = AGENTS.get(x.agent)
    if a is None:
        print(f"{x.agent!r} isn't a coding agent Tiny Guy knows.")
        return 3
    if not c.agents.on(a.id):
        print(f"{a.label} isn't turned on on this machine (an admin turns it on in System settings → Agents).")
        return 4
    if x.what == "command":
        print("\n".join(window_command(a)))
    elif x.what == "env":
        print("\n".join(f"{k}={v}" for k, v in a.env))
    elif x.what == "signin":
        print(signin_shell(a))
    return 0


if __name__ == "__main__":
    sys.exit(main())

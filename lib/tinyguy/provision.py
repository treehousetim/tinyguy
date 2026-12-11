"""The root helper: tinyguy-provision.service.

The dashboard runs as the admin account and never as root. What needs root
(creating someone's Linux account, writing the user list, setting up a person's
git identity and GitHub login inside their own account) goes through this
helper, over /run/tinyguy/provision.sock: one JSON request per connection, one
JSON answer. Only the dashboard's account can connect (socket mode 0660, group =
that account; the peer's uid is checked too).

Every operation is fixed and validated here; nothing passes a command through.
The dashboard says who is asking (their Tailscale login and role, from /auth);
the admin operations also require role == "admin". Each change is logged to the
journal (tag tinyguy-users) with who asked. Secrets (a GitHub token) are passed
to `gh` on stdin and never logged.

Operations
  status        {login}                        -> the wizard's progress for that login
  welcome       {login, code}                  -> create their account from a valid invite
  git           {login, name, email}           -> git user.name / user.email in their account
  github        {login, token}                 -> the wizard's step: add their first GitHub token (github_add)
  group_create  {login, label, projects}       -> a group of two or more of their copies, on their list
  group_update  {login, name, label?, add?, remove?} -> rename it, or add / take out one of their copies
  group_remove  {login, name}                  -> ungroup: their copies move back out of its folder
  github_list   {login, role}                  -> their GitHub tokens, the shared ones, what each covers, and
                                                  which one each repository's copies use
  github_add    {login, role, token, name, shared?} -> check a token, apply it to the repositories it can
                                                  push to (shared: admins only; kept in /etc/tinyguy/github)
  github_remove {login, role, id, shared?}     -> forget one of their tokens (shared: admins)
  github_recheck {login, role, id?, shared?}   -> test their token(s), or a shared one (admins), against the
                                                  server's repositories again
  github_share  {login, role, id, shared}      -> an admin's own token becomes shared, or a shared one they
                                                  own becomes theirs only
  upgrade_check {actor, role}                  -> compare this machine with the repository's releases now (admins)
  upgrade_start {actor, role, to?}             -> install the newest release (or `to`) in the background (admins)
  upgrade_settings {actor, role, channel, auto} -> [upgrade] in the config: "release" or "main", and
                                                  whether the daily check installs new releases (admins)
  system_get    {actor, role}                  -> the machine's domain, dashboard name, tailnet name, config
                                                  file and Remote Control name prefix (admins)
  reboot_get    {actor, role}                  -> kernels, whether a restart is needed, the watchdog and
                                                  panic settings, GRUB, the checks, the schedule, the
                                                  results, who has a terminal attached (admins)
  reboot_settings {actor, role, auto, day, time} -> [reboot] in the config, and the timer rewritten (admins)
  reboot_now    {actor, role}                  -> the checks, then a restart in a minute (admins)
  reboot_cancel {actor, role, undo?}           -> stop a counting-down restart, or skip the next scheduled
                                                  one (undo: don't skip it) (admins; lib/tinyguy/reboot.py)
  mail_status   {actor, role}                  -> whether alert mail is set up, the sending address and the
                                                  recipients; never the key (admins)
  mail_test     {actor, role}                  -> one test message to the recipients (admins)
  dns_get       {actor, role}                  -> the DNS provider, which of its variables are set (names
                                                  only), the certificate, the last apply; the providers (admins)
  dns_check     {actor, role, provider, values} -> try credentials against the domain's zone; saves nothing
  dns_set       {actor, role, provider, values} -> [dns] in the config and /etc/edge/dns.env (an empty
                                                  value keeps the saved one when the provider stays)
  dns_apply     {actor, role}                  -> install.sh in the background: the edge image with the
                                                  provider's module, then the certificates (lib/tinyguy/dnsjob.py)
  dns_records   {actor, role}                  -> `dev dns --apply`: the records, through the API or listed
                                                  to create by hand (dns_*: admins; values never logged)
  agents_get    {actor, role}                  -> each coding agent: on or off, installed version, what it
                                                  needs; the last version check and the last apply (admins)
  agents_set    {actor, role, codex, grok, agy, auto_update?} -> [agents] in the config, then a
                                                  background job installs / removes agents and writes
                                                  each person's plugin files (lib/tinyguy/agentjob.py) (admins)
  agents_check  {actor, role}                  -> each agent's installed and newest published version, now
                                                  (agents.check_versions) (admins)
  agents_update {actor, role, agent?, version?} -> [agents] <agent>_version: that version, or the newest
                                                  published, of one agent or of every turned-on one; then
                                                  the same background job installs it (admins)
  agents_status {login}                        -> their turned-on agents, each signed in or not (checked as them)
  agents_session {login, name}                 -> their agent terminal for a copy or group: which agents run
  agents_close  {login, name, agent}           -> end one agent's window there (not Claude's while Remote
                                                  Control is on for it)
  agent_list    {login, name}                  -> each turned-on agent there: installed, running, seconds
                                                  since its window last changed (the API's agents list)
  agent_start   {login, name, agent}           -> that agent's window, started when it isn't running
  agent_screen  {login, name, agent, lines}    -> the last lines of that agent's window, as text
  agent_prompt  {login, name, agent, text, wait?, lines?} -> type text into that agent's window
                                                  and press Enter; with wait (seconds, at most 600): wait until
                                                  the window stays the same for AGENT_QUIET seconds, then its
                                                  last lines
  plugins_list  {actor, role}                  -> plugin sources, the plugins and versions they offer, what is
                                                  installed and on, settings, updates, the last job (admins)
  plugins_check {actor, role}                  -> fetch every source again (background job)
  plugins_install {actor, role, source, id, version, commit} -> install that version, refused unless its
                                                  tag still points to <commit>, the one the admin saw
                                                  (background job; applied when the plugin is on or requested)
  plugins_update {actor, role, id, version, commit} -> install its newest compatible version, when that is
                                                  still <version> at <commit> (background job)
  plugins_remove {actor, role, id}             -> turn it off, delete it (background job)
  plugins_on    {actor, role, id, on}          -> apply or undo its extension points for everyone (job)
  plugins_settings {actor, role, id, values}   -> its settings; everyone's files written again when it is on
  plugins_sources {actor, role, sources}       -> [plugins] sources in the config, then a check
                (plugins_*: admins; lib/tinyguy/pluginjob.py does the work, in tinyguy-plugins-job)
  plugin_call   {login, id, name?, request}    -> a turned-on plugin's handler, run as that person, with
                                                  request (a panel's call); admin_actions need an admin
  plugin_file   {login, id, version, copy, path} -> the files route: the handler's "file" action, run as that
                                                  person, for a file of their own copy ([files] serve = true)
  doppler_list  {login, role}                   -> Doppler tokens they can see (theirs, shared; admins: all names)
  doppler_add   {login, name, token, shared, repos} -> a new token, checked against what each repository reads
  doppler_update {login, id, name?, shared?, repos?} -> its owner changes it
  doppler_delete {login, role, id}             -> its owner or an admin deletes it
  secrets_list  {login, role}                  -> the secrets each repository declares ([secrets]), and which
                                                  have a value: yours, a shared one, or from Doppler (never values)
  secrets_set   {login, role, repo, name, value, shared?} -> your value for a declared secret (shared: an
                                                  admin's, for everyone's copies of the repository)
  secrets_remove {login, role, repo, name, shared?} -> yours, or the shared one (admins)
  secrets_share {login, role, repo, name, shared} -> an admin's own value becomes the shared one, or the
                                                  shared one they set becomes theirs only
  list          {actor, role=admin}            -> everyone (no invite hashes)
  invite        {actor, role=admin, login, admin?, account?, email?} -> new invite + the text to send
                (email: also email it to the login, when this machine sends mail)
  set_role      {actor, role=admin, login, new_role}
  revoke        {actor, role=admin, login}   (also deletes their SSH keys and API tokens, and takes them off
                                              sshd's list)

SSH for people, keys only (lib/tinyguy/sshkeys.py: the key rules, the files, the sshd drop-in)
  ssh_keys      {login}                        -> their SSH keys, whether SSH for people is on, and
                                                  the account and host they log in as
  ssh_key_add   {login, key}                   -> a public key into their key file (/etc/tinyguy/ssh/
                                                  <account>); refused unless sshkeys.parse accepts it
                                                  and nobody on the machine has it already
  ssh_key_remove {login, id}                   -> one of their keys out (id: its SHA256 fingerprint)
  ssh_get       {actor, role}                  -> the switch, everyone's keys, who sshd lets in (admins)
  ssh_settings  {actor, role, enabled}         -> SSH for people on or off (/var/lib/tinyguy/ssh.json)
  ssh_remove    {actor, role, account, id}     -> anyone's key out (admins)
                (each change writes 30-tinyguy-people.conf again: the active people with a key,
                while the switch is on; checked with sshd -t and sshd -T before sshd reloads)

Personal API tokens (lib/tinyguy/apitokens.py: the rules and /var/lib/tinyguy/api/tokens.json, root 600)
  api_token_check {token, act_as?, what}       -> whose token it is and who the call runs as; refused
                                                  ({ok: false, code, error}) when expired, revoked, its
                                                  person isn't active, or Act-As isn't allowed; each
                                                  Act-As call recorded (audit log, the person's list)
  api_tokens    {login}                        -> their tokens (never a hash) and who last acted as them
  api_token_create {login, name, scopes, days?} -> a token, in this answer only (only its hash is kept)
  api_token_revoke {login, id}                 -> one of their tokens out

Their list and the catalog (any active person; each uses their *own* GitHub login, from the wizard)
  my_list       {login}                        -> their list (lib/tinyguy/lists.py): copies and groups, for
                                                  the dashboard's /api/state
  catalog       {login}                        -> the catalog's repositories (not removed), each with the
                                                  names of their copies of it
  catalog_admin {actor, role}                  -> every catalog entry, removed ones too (admins)
  catalog_add   {actor, role, repo, label?, branch?} -> a repository into the catalog (catalog.d), when the
                                                  admin's GitHub access reads it (admins)
  catalog_update {actor, role, repo, label?, branch?} -> its label, or the branch copies start on (admins)
  catalog_remove {actor, role, repo}           -> nobody can add it from the catalog; its file stays
                                                  as a tombstone, copies people have keep working (admins)
  catalog_group_create {actor, role, label, repos} -> a catalog group (catalog-groups.d) of two or more
                                                  catalog entries (admins)
  catalog_group_update {actor, role, name, label?, repos?} -> its label, or its repositories (admins)
  catalog_group_remove {actor, role, name}     -> its file deleted; nobody's own group changes (admins)
  give_people   {actor, role, repo | group}    -> the active people, each with what of it their list has (admins)
  give          {actor, role, repo | group, people} -> a copy of the entry (or of each of the group's entries,
                                                  and a group of them) on each person's list, cloned for them;
                                                  people who have it already are skipped (admins)
  repos         {login}                        -> private repos their token was given, + public ones to check
  repo_check    {login, repo}                  -> was this public repo given to their token? (push check)
  branches      {login, repo}                  -> its branches, newest commit first, and which they have copies on
  project_add   {login, from, repo, branch?, name?, label?} -> a copy on their list: from "catalog" (an
                                                  entry not removed), "github" (owner/name or a GitHub address
                                                  their own GitHub access reads) or "list" (New copy of a
                                                  repository on their list)
  project_remove {login, name}                 -> off their list: only a copy they haven't cloned (and that
                                                  isn't cloning or in a group)
  copy_check    {login, name}                  -> Remove my copy's dialog: what removing their copy would
                                                  lose (working folder, branches, stash), read as them now
                                                  and never kept (lib/tinyguy/cleanup.py)
  copy_files    {login, name, kind, ref}       -> a commit's or stash entry's files, read as them
  copy_diff     {login, name, kind, ref, path} -> one file's diff (capped; a binary file: its size)
  copy_remove   {login, name}                  -> Remove my copy: refused while anything would be lost;
                                                  else its site stops and the copy is marked for cleanup
  copy_keep     {login, name}                  -> Keep: the mark comes off
  copy_blockers {login, name}                  -> the counts of what blocks removing a copy (working changes,
                                                  unpushed commits per branch, stash), never the files; read as them
  copies_git    {login}                        -> each cloned copy's branch, commits ahead of its upstream and
                                                  last commit (the API's copy list; lib/tinyguy/copygit.py)
  git_status    {login, name}                  -> a copy's changed files, unpushed commits per branch, stash
  git_branch    {login, name, branch, from}    -> a new branch (from a branch, or where the copy is), switched to;
                                                  refused with uncommitted changes
  git_checkout  {login, name, branch}          -> switch to a branch (git refuses when changes would be lost)
  git_pull      {login, name}                  -> git pull --ff-only, with their GitHub access
  cleanup_get   {actor, role}                  -> cleanup's settings, its last run, the copies waiting (admins)
  cleanup_settings {actor, role, on, grace_days} -> turn cleanup on or off, the grace period (admins)
  cleanup_run   {actor, role} | {scheduled}    -> delete marked copies past their grace period, leftovers
                                                  and removed catalog entries no copy is left of (admins'
                                                  Run cleanup now; scheduled: tinyguy-cleanup.timer, as root)
  copies        {login}                        -> their copy of each one on their list: branch, changes; with
                                                  Remote Control on, its session's name (running sessions
                                                  whose name should change are renamed, as them)
  clone         {login, name}                  -> gh repo clone into their ~/projects/<name>
                                                  (then Remote Control for it, if they're logged in to Claude)
  rc            {login, name, on}              -> Remote Control for their copy on / off / (on=restart) restart
  rc_status     {login, name?}                 -> Remote Control of each of their copies and groups (or of one):
                                                  on, state, session name, when its Claude started, the last
                                                  screen change, the claude.ai address when Claude Code's
                                                  files show it (lib/tinyguy/remotecontrol.py)
  rc_names      {login, name, repo_prefix?, copy_name?, group_prefix?} -> the parts of a Remote Control
                                                  session's name they set: for a copy outside a group, the
                                                  prefix of its repository's copies and its own name; for a
                                                  group, its prefix (None or "" = the default); then each
                                                  running session whose name changes is renamed, as them
  rc_names_get  {login, name}                  -> those parts, their defaults, the machine prefix, the name
                                                  the session gets and the one it has, read as them
  rc_prefix     {actor, role, prefix}          -> [remote_control] prefix in the config, the first part of
                                                  every session's name ("" = the default, from the
                                                  dashboard's address); then everyone's running sessions are
                                                  renamed (admins)
  serve         {login, name, on}              -> their copy's dev site on / off / restart (ports, route, service)
  site_log      {login, name, lines?}          -> the last `lines` (200; 1-5000) of its site's log, read as them
                                                  (journalctl --user, as the copy's Logs terminal)
  watch_sessions {actor, role=admin, unix}     -> that person's tmux sessions (to watch)
  watch_notice  {actor, role=admin, unix, session, text} -> a short note on their terminal's status line
  watch_keys    {actor, role=admin, unix, session, data, quiet} -> type into their session (help mode),
                                                  unless they typed in the last `quiet` seconds
  options_get   {login, name}                  -> their copy's options: declared, values per level, effective
  options_set   {login, name, level, key, value|null} -> set (or clear) one at repo / branch / copy level
  migrate       {login, name}                  -> run their copy's migrate script now
  checks        {login, name}                  -> their copy's checks ([checks] in its .tinyguy.toml) and
                                                  each one's last result, read as them
  checks_run    {login, name, action, check?}  -> run (every check, or `check`, as a background job, as
                                                  them; the site started first for needs = "site"), stop
  reset         {login, name}                  -> Reset data: their copy's reset command (the copy is started
                                                  first when it isn't running), then its seed marker
  seed_list     {actor, role}                  -> each repository's seed files: declared in its .tinyguy.toml
                                                  (from everyone's copies) and present on the machine (admins)
  seed_put      {actor, role, repo, name, size} + the file -> one seed file, streamed after the helper's
                                                  {"ready": true} line (admins; see serve() and request_stream)
  seed_remove   {actor, role, repo, name}      -> delete one seed file (admins)
  errors        {login, name, since_start?}    -> their copy's errors ([errors] in its .tinyguy.toml), grouped,
                                                  read now as them (`copies` has each running copy's count);
                                                  since_start: only those since the copy last started
  printers      {actor, role, action, ...}     -> add / remove / default / test a print queue (admins);
                                                  cancel a job (admins, or the job's own person) (its site's environment)
  recipe        {login, repo}                  -> how that repository runs (detected, or its .tinyguy.toml),
                                                  from their copy of it
  docker        {login}                        -> their own rootless Docker (made at account creation; this
                                                  repairs it, and sets it up for accounts made before it existed)
"""

from __future__ import annotations

import base64
import contextlib
import dataclasses
import grp
import hashlib
import json
import logging
import os
import pwd
import secrets
import shutil
import re
import socket
import socketserver
import struct
import subprocess
import sys
import tempfile
import threading
import time
from dataclasses import asdict
from pathlib import Path

from . import agentjob
from . import apitokens
from . import agents as ag
from . import cleanup
from . import config as cfg
from . import copygit
from . import dnsjob
from . import dnsprovider
from . import foldertrust as ft
from . import lists
from . import mail
from . import pluginapply as pa
from . import pluginjob
from . import plugins as pl
from . import reboot as rb
from . import remotecontrol as rcs
from . import serve as srv
from . import sshkeys
from . import users as usr

SOCKET = Path(os.environ.get("TINYGUY_PROVISION_SOCKET", "/run/tinyguy/provision.sock"))
# Served copies: each person's port slots, and the sites that are on (the edge routes).
SERVE_DB = Path(os.environ.get("TINYGUY_SERVE_DB", "/var/lib/tinyguy/serve.json"))
# Option values (settings, not secrets): per repository, per repository branch, per copy.
OPTIONS_DB = Path(os.environ.get("TINYGUY_OPTIONS_DB", "/var/lib/tinyguy/options.json"))
# Values of the secrets repositories declare ([secrets] in .tinyguy.toml): people/<account>.json
# (root, 600; folder root, 700) a person's own, shared/<owner>__<repo>.json (root:dev 640;
# folder root:dev 750) an admin's for everyone's copies. Only this helper writes them; each
# copy gets its own in its state folder (serve.SECRETS_FILE, the person's, 600).
SECRETS_DIR = Path(os.environ.get("TINYGUY_SECRETS_DIR", "/etc/tinyguy/secrets"))
# Shared GitHub tokens (an admin's, for everyone): tokens/<id> (root:dev 640) and shared.json
# (root, 600): name, owner, GitHub login, repositories it can push to, expiry.
GITHUB_DIR = Path(os.environ.get("TINYGUY_GITHUB_DIR", "/etc/tinyguy/github"))
DEV_GROUP = "dev"            # everyone with an account; shared project history later
MAX_REQUEST = 64 * 1024
# Seed files (lib/tinyguy/serve.py, seed data): the largest upload, and the free space an
# upload must leave on the disk.
SEED_MAX = 5 * 1024 ** 3
SEED_FREE = 1024 ** 3
EMAIL_RE = re.compile(r"^[^\s@<>]+@[^\s@<>]+\.[^\s@<>]+$")
NAME_RE = re.compile(r"^[^\x00-\x1f<>]{1,80}$")
REPO_RE = re.compile(r"^[A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100}$")
# Doppler tokens: personal (dp.pt.), CLI (dp.ct.), service (dp.st.), service account (dp.sa.)
# A service token names its config too: dp.st.dev.xxxx (or dp.st.dev_personal.xxxx).
DOPPLER_TOKEN_RE = re.compile(r"^dp\.(pt|ct|st|sa)\.(?:[A-Za-z0-9_-]{1,80}\.)?[A-Za-z0-9_-]{20,200}$")
TOKEN_RE = re.compile(r"^(github_pat_[A-Za-z0-9_]{20,255}|gh[pousr]_[A-Za-z0-9]{20,255})$")
GH_TID_RE = re.compile(r"^[0-9a-f]{12}$")        # a GitHub token's id: the first 12 of its SHA-256

log = logging.getLogger("tinyguy-provision")


class Refused(Exception):
    """A request we won't do; the message goes back to the person."""


def audit(action: str, detail: str, actor: str) -> None:
    log.info("%s %s by=%s", action, detail, actor or "?")
    subprocess.run(["logger", "-t", "tinyguy-users", "--", f"{action} {detail} by={actor or '?'}"],
                   check=False, timeout=5)


def user_path(home: str) -> str:
    """PATH for commands the helper runs as a person: the system's folders first, their
    ~/.local/bin (where Claude Code installs) last, so a program of theirs never stands in
    for gh, git, curl or doppler."""
    return f"/usr/local/bin:/usr/bin:/bin:{home}/.local/bin"


def as_user(unix: str, args: list[str], stdin: str | None = None, timeout: float = 120,
            extra_env: dict | None = None) -> subprocess.CompletedProcess:
    """Run a command as that person: their uid, groups and home. Directly (subprocess
    user=/group=), not through runuser/su: their PAM session modules (pam_keyinit)
    refuse to run inside this service.

    The shell is `bash --noprofile --norc`: their .bash_profile and .bashrc don't run,
    so a token passed on stdin or in extra_env reaches only the command named here. What
    remains theirs: ~/.local/bin is on PATH (last), and the commands read their own
    config files (~/.gitconfig, ~/.config/gh). Both run as them, with data that is theirs
    (their own token, their own copy), never data only root may read."""
    pw = pwd.getpwnam(unix)
    groups = [g.gr_gid for g in grp.getgrall() if unix in g.gr_mem]
    env = {"HOME": pw.pw_dir, "USER": unix, "LOGNAME": unix, "SHELL": pw.pw_shell or "/bin/bash",
           "PATH": user_path(pw.pw_dir), "LANG": "C.UTF-8",
           # their own systemd (systemctl --user), for Remote Control per copy
           "XDG_RUNTIME_DIR": f"/run/user/{pw.pw_uid}",
           "DBUS_SESSION_BUS_ADDRESS": f"unix:path=/run/user/{pw.pw_uid}/bus",
           "DOCKER_HOST": f"unix:///run/user/{pw.pw_uid}/docker.sock", **(extra_env or {})}
    return subprocess.run(["bash", "--noprofile", "--norc", "-c", " ".join(_q(a) for a in args)], input=stdin,
                          capture_output=True, text=True, timeout=timeout, check=False, cwd=pw.pw_dir, env=env,
                          user=pw.pw_uid, group=pw.pw_gid, extra_groups=groups)


def _q(s: str) -> str:
    import shlex
    return shlex.quote(s)


def clean_label(value, limit: int = 60) -> str:
    """A display name: printable characters only (no control characters, no lone surrogate
    halves), trimmed, at most `limit` characters."""
    text = "".join(ch for ch in str(value) if ch.isprintable() and not 0xD800 <= ord(ch) <= 0xDFFF)
    return text.strip()[:limit].strip()


def toml_str(value: str) -> str:
    """A TOML basic string. json.dumps with ensure_ascii writes characters outside the BMP
    (an emoji) as surrogate pairs, which TOML rejects; this writes them as themselves."""
    return json.dumps(clean_label(value, 500) if value else "", ensure_ascii=False)


# ------------------------------------------------------------------ run_as ---
# Root never opens, reads, writes, lists or links anything inside a person's home: a
# person can replace any path there with a symlink (to /etc/sudoers.d, /etc/shadow,
# another person's token) between a check and its use. Every such operation is one of
# the u_* functions below, run by run_as() in a new Python process with that person's
# uid, gid and groups, so the kernel applies their permissions to every path it touches.

class AsUserError(Exception):
    """run_as couldn't complete (the child failed to start, timed out, or raised)."""


LIB_DIR = Path(__file__).resolve().parents[1]

# The child: `python3 -I` (no PYTHON* variables, no user site-packages, no current folder
# on sys.path), so nothing in the person's environment or home is imported. It reads the
# arguments as JSON on stdin and writes {"ok": ..., "value"/"error"} on its original
# stdout; anything the function or its subprocesses print goes to stderr.
RUN_AS_CHILD = r"""
import importlib, json, os, sys
out = os.dup(1)
os.dup2(2, 1)
sys.path.insert(0, sys.argv[1])
try:
    fn = getattr(importlib.import_module(sys.argv[2]), sys.argv[3])
    res = {"ok": True, "value": fn(*json.load(sys.stdin))}
except BaseException as e:
    res = {"ok": False, "type": type(e).__name__, "error": str(e)}
os.write(out, json.dumps(res).encode())
"""


def _fn_ref(fn) -> tuple[str, str]:
    mod = fn.__module__
    if mod == "__main__":           # this file run as `python3 -m tinyguy.provision`
        spec = getattr(sys.modules["__main__"], "__spec__", None)
        mod = spec.name if spec else mod
    if "." in fn.__qualname__ or "<" in fn.__qualname__:
        raise ValueError(f"run_as needs a module-level function, not {fn.__qualname__}")
    return mod, fn.__qualname__


def run_as(unix: str, fn, *args, timeout: float = 120):
    """fn(*args) as that person; returns its JSON-able result. fn is a module-level
    function (the child imports it by name); args and result go through JSON.

    The child process gets (from subprocess, before python starts, in this order):
    setgroups(their groups), setregid(gid, gid), setreuid(uid, uid); setting the real ID
    sets the saved ID too, so no root ID remains. Then umask 077, cwd /, and an
    environment of HOME/USER/LOGNAME/LANG and a system PATH. A Refused raised in the
    child is raised here as Refused; any other failure as AsUserError."""
    pw = pwd.getpwnam(unix)
    mod, name = _fn_ref(fn)
    ids: dict = {}
    if os.geteuid() == 0:
        ids = {"user": pw.pw_uid, "group": pw.pw_gid, "extra_groups": os.getgrouplist(unix, pw.pw_gid)}
    elif os.geteuid() != pw.pw_uid:
        raise AsUserError(f"only root can run as {unix}")
    env = {"HOME": pw.pw_dir, "USER": unix, "LOGNAME": unix, "LANG": "C.UTF-8", "PATH": "/usr/local/bin:/usr/bin:/bin"}
    try:
        r = subprocess.run([sys.executable, "-I", "-c", RUN_AS_CHILD, str(LIB_DIR), mod, name],
                           input=json.dumps(list(args)), capture_output=True, text=True, timeout=timeout,
                           check=False, cwd="/", env=env, umask=0o077, **ids)
    except subprocess.TimeoutExpired:
        raise AsUserError(f"{name} as {unix} took longer than {timeout:g}s") from None
    try:
        res = json.loads(r.stdout)
    except ValueError:
        raise AsUserError(f"{name} as {unix} failed: " + (r.stderr.strip().splitlines() or ["no answer"])[-1][:300]) from None
    if res.get("ok"):
        return res.get("value")
    if res.get("type") == "Refused":
        raise Refused(res.get("error", ""))
    raise AsUserError(f"{name} as {unix}: {res.get('type')}: {res.get('error', '')}"[:400])


# The u_* functions: what run_as runs as the person. Paths are strings (JSON).

def u_kinds(paths: list[str]) -> list[str]:
    """Each path: "dir", "file", "other" or "" (missing), following links as the person."""
    import stat
    out = []
    for p in paths:
        try:
            mode = os.stat(p).st_mode
        except OSError:
            out.append("")
            continue
        out.append("dir" if stat.S_ISDIR(mode) else "file" if stat.S_ISREG(mode) else "other")
    return out


def u_read_json(path: str):
    try:
        return json.loads(Path(path).read_text())
    except (OSError, ValueError):
        return None


def u_read_text(path: str):
    try:
        return Path(path).read_text()
    except OSError:
        return None


def u_write(path: str, data: str, mode: int = 0o600, dir_mode: int = 0o700) -> None:
    """Write a file atomically (a temporary file beside it, then rename), making missing
    folders above it with dir_mode."""
    f = Path(path)
    f.parent.mkdir(mode=dir_mode, parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(dir=f.parent, prefix=f".{f.name}.")
    try:
        with os.fdopen(fd, "w") as fh:
            fh.write(data)
        os.chmod(tmp, mode)
        os.replace(tmp, f)
    except BaseException:
        os.unlink(tmp)
        raise


def u_unlink(path: str) -> None:
    Path(path).unlink(missing_ok=True)


def u_relink(d: str, want: dict, prefix: str | list) -> None:
    """Make folder d hold exactly the links in want ({name: target}) among its links whose
    target starts with prefix (or one of the prefixes): others with it are removed, real
    files are left."""
    prefixes = tuple(prefix) if isinstance(prefix, list) else (prefix,)
    folder = Path(d)
    folder.mkdir(mode=0o700, parents=True, exist_ok=True)
    for f in folder.iterdir():
        if f.is_symlink() and os.readlink(f).startswith(prefixes) and want.get(f.name) != os.readlink(f):
            f.unlink()
    for name, target in want.items():
        if "/" in name or name in ("", ".", ".."):
            continue
        link = folder / name
        if link.is_symlink() and os.readlink(link) == target:
            continue
        if link.exists() and not link.is_symlink():
            continue                    # a file of theirs: left alone
        link.unlink(missing_ok=True)
        os.symlink(target, link)


def u_read_files(d: str, pattern: str) -> list[list]:
    """The regular files (not links) in folder d matching pattern: [name, text, mtime] each."""
    folder = Path(d)
    out = []
    for f in sorted(folder.glob(pattern)) if folder.is_dir() else []:
        if f.is_symlink() or not f.is_file():
            continue
        out.append([f.name, f.read_text(errors="replace")[:10_000], int(f.stat().st_mtime)])
    return out


def u_copies(home: str, names: list[str]) -> dict:
    """For op_copies: each copy's serve recipe (for those with a .git folder) and the
    tail of its clone log (for those being cloned)."""
    out = {}
    for n in names:
        copy = Path(home) / "projects" / n
        x: dict = {}
        if (copy / ".git").is_dir():
            r = srv.detect(copy)
            x["recipe"] = {"kind": r.kind, "migrate": r.migrate, "reset": r.reset, "links": r.links,
                           "health": r.health, "secrets": list(r.secrets),
                           "doppler_secrets": srv.doppler_names(Path(home), n), "errors": bool(r.errors)}
            if r.checks:
                x["checks"] = srv.checks_state(Path(home), n, r, brief=True)
        log_file = Path(home) / "projects" / f".cloning-{n}.log"
        if log_file.is_file():
            with open(log_file, "rb") as f:
                f.seek(max(0, os.fstat(f.fileno()).st_size - 8192))
                x["clone_log"] = f.read().decode(errors="replace")
        out[n] = x
    return out


def u_checks(home: str, name: str) -> dict:
    """A copy's checks and their last results (serve.checks_state), for op_checks."""
    return srv.checks_state(Path(home), name)


def u_seed_declared(home: str, names: list[str]) -> list[list]:
    """[repository, [[file name, description], ...]] for each of these copies whose
    .tinyguy.toml declares [seed_files]."""
    out = []
    for n in names:
        copy = Path(home) / "projects" / n
        if (copy / ".git").is_dir() and (copy / srv.RECIPE_FILE).is_file():
            r = srv.detect(copy)
            repo = srv.repo_of(copy)
            if r.seed_files and repo:
                out.append([repo, r.seed_files])
    return out


def u_recipe(copy: str) -> dict:
    """detect() of one copy: what op_serve needs."""
    r = srv.detect(Path(copy))
    return {"kind": r.kind, "source": r.source, "proxy_host": r.proxy_host}


def u_copy_facts(copy: str) -> dict:
    """A copy's facts for options: is it a clone, of which repository, on which branch,
    and the options its .tinyguy.toml declares."""
    c = Path(copy)
    if not (c / ".git").is_dir():
        return {"git": False}
    declared, err = srv.declared_options(c)
    return {"git": True, "repo": srv.repo_of(c), "branch": srv.read_branch(c), "declared": declared, "error": err}


def u_doppler_refs(home: str, names: list[str]) -> dict:
    """{copy: the Doppler project/configs it reads} for each of these copies that exists."""
    out = {}
    for n in names:
        copy = Path(home) / "projects" / n
        if (copy / ".git").is_dir():
            out[n] = srv.detect(copy).doppler
    return out


def u_secret_decls(home: str, names: list[str]) -> dict:
    """{copy: {"secrets": {NAME: description}, "doppler": [names its Doppler token supplies]}}
    for each of these copies that exists and declares secrets."""
    out = {}
    for n in names:
        copy = Path(home) / "projects" / n
        if (copy / ".git").is_dir():
            r = srv.detect(copy)
            if r.secrets:
                out[n] = {"secrets": r.secrets, "doppler": srv.doppler_names(Path(home), n)}
    return out


def u_grant_containers(copy: str, unix: str, uid: int) -> bool:
    return srv.grant_containers(Path(copy), unix, uid)


def site_health(port: int, path: str, timeout: float = 1.5) -> str:
    """ok / bad: does the copy's site answer? With a health path, it must answer 2xx/3xx;
    without one, any answer below 500 counts (the site is up, whatever its home page)."""
    import http.client
    try:
        conn = http.client.HTTPConnection("127.0.0.1", port, timeout=timeout)
        conn.request("GET", path or "/", headers={"Host": f"127.0.0.1:{port}", "User-Agent": "tinyguy-health"})
        status = conn.getresponse().status
        conn.close()
    except (OSError, http.client.HTTPException):
        return "bad"
    return "ok" if (status < 400 if path else status < 500) else "bad"


def port_listeners(port: int, tables: tuple[str, ...] = ("/proc/net/tcp", "/proc/net/tcp6")) -> list[int]:
    """The uids of the sockets listening on this TCP port (any local address), from the
    kernel's socket tables. A rootless Docker container's published port is a socket of
    its person's own rootlesskit, so it shows their uid."""
    uids = []
    for t in tables:
        try:
            text = Path(t).read_text()
        except OSError:
            continue
        uids += listeners_in(text, port)
    return uids


def listeners_in(table: str, port: int) -> list[int]:
    """/proc/net/tcp text -> uids listening (state 0A) on port."""
    out = []
    for line in table.splitlines()[1:]:
        f = line.split()
        if len(f) > 7 and f[3] == "0A" and ":" in f[1]:
            try:
                if int(f[1].rsplit(":", 1)[1], 16) == port:
                    out.append(int(f[7]))
            except ValueError:
                continue
    return out


def account_exists(unix: str) -> bool:
    try:
        pwd.getpwnam(unix)
        return True
    except KeyError:
        return False


# Where Caddy keeps the certificates (the edge container's /data).
CERT_DIR = Path(os.environ.get("TINYGUY_CERT_DIR", "/var/lib/edge-caddy/data/caddy/certificates"))
# A DNS credential: printable, no spaces, and nothing that a KEY=value line, docker
# compose's env_file (which expands $) or a shell would read differently.
DNS_VALUE_RE = re.compile(r"^[\x21-\x7e]{1,512}$")
DNS_VALUE_BAD = set("=\"'`\\$#")


def _config_writer(fn):
    """Hold the config lock (config.config_lock) while <fn> reads, changes and writes the
    machine's config.toml."""
    import functools

    @functools.wraps(fn)
    def wrapped(self, *a, **kw):
        with cfg.config_lock(self.dns_config):
            return fn(self, *a, **kw)
    return wrapped


class Helper:
    def __init__(self, load_config=None, registry_path: Path | None = None, dry_run: bool = False,
                 catalog_d: Path | None = None, catalog_groups_d: Path | None = None,
                 lists_dir: Path | None = None, dns_files: dict | None = None,
                 plugin_where: "pluginjob.Where | None" = None, jobs_inline: bool = False,
                 reboot_machine: "rb.Machine | None" = None):
        self._load_config = load_config or cfg.load
        self.registry_path = registry_path
        # The catalog's files (tests: temporary ones; load_config must read them) and the lists.
        self.catalog_d = cfg.CATALOG_D if catalog_d is None else catalog_d
        self.catalog_groups_d = (catalog_groups_d if catalog_groups_d is not None
                                 else cfg.CATALOG_GROUPS_D if catalog_d is None else self.catalog_d.parent / "catalog-groups.d")
        self.lists_dir = lists.LISTS_DIR if lists_dir is None else lists_dir
        self.cleanup_settings, self.cleanup_last = cleanup.SETTINGS, cleanup.LAST    # (tests: temporary ones)
        # SSH for people: the key files' folder, the switch, the sshd drop-in, sshd (tests: fakes)
        self.ssh_keys_dir, self.ssh_settings, self.ssh_conf = sshkeys.KEYS_DIR, sshkeys.SETTINGS, sshkeys.PEOPLE_CONF
        self.api_tokens = apitokens.STORE        # personal API tokens (tests: a temporary file)
        self.sshd = sshkeys.Sshd()
        self.dry_run = dry_run      # tests: decide everything, run nothing
        # The DNS section's files (tests: temporary ones, which dns_set writes even in dry_run).
        f = dns_files or {}
        self.dns_config = Path(f.get("config", cfg.MACHINE_CONFIG))
        self.dns_env = Path(f.get("env", dnsprovider.DNS_ENV))
        self.dns_legacy = Path(f.get("legacy", dnsprovider.LEGACY_DO_ENV))
        self.dns_state = Path(f.get("state", dnsjob.STATE))
        self.mail_env = Path(f.get("mail_env", mail.MAIL_ENV))
        self.agents_state = Path(f.get("agents_state", agentjob.STATE))
        self.agents_versions = Path(f.get("agents_versions", ag.VERSIONS))
        self.fetch_latest = ag.fetch_latest       # tests: a fake one
        self.plugin_where = plugin_where or pluginjob.Where()
        self.jobs_inline = jobs_inline             # tests: run the plugins job here, not as a unit
        self.dns_writes = dns_files is not None or not dry_run
        # Restarts (lib/tinyguy/reboot.py): the machine's GRUB, kernels and state (tests: a fake one).
        self.reboot = reboot_machine or rb.Machine(dry_run=dry_run, out=log.info)

    # ----------------------------------------------------------- plumbing
    def config(self) -> cfg.Config:
        return self._load_config()

    def registry(self) -> usr.Registry:
        return usr.Registry.load(self.registry_path)

    # Operations that only read, and run often (the dashboard polls them); every other one
    # changes users.json, serve.json, options.json, tokens or groups, and runs one at a time
    # (the helper answers several connections at once), so two changes can't overwrite each
    # other's file (a revoke undone by an invite saved at the same moment).
    READ_ONLY_OPS = {"status", "my_list", "catalog", "catalog_admin", "give_people", "agents_signin_link", "repos", "repo_check", "branches",
                     "copies", "options_get", "github_list", "secrets_list",
                     "watch_sessions", "list", "recipe", "upgrade_check", "dns_get", "system_get", "mail_status",
                     "agents_get", "agents_status", "agents_session", "plugins_list", "reboot_get", "checks",
                     "errors", "copy_check", "copy_files", "copy_diff", "cleanup_get", "copies_git", "git_status", "copy_blockers",
                     # runs a plugin's handler as the person, for up to 20 s; it changes nothing of the
                     # helper's own (at most CALL_SLOTS at once)
                     "plugin_call", "plugin_file", "ssh_keys", "ssh_get", "site_log",
                     # read the person's tmux windows, as them
                     "agent_list", "agent_screen", "rc_status", "rc_names_get"}
    # Operations that change only what is their own (a copy's data, the seed folders), for
    # minutes at a time: they don't hold the change lock (op_reset takes it to start a copy).
    # cleanup_run runs for minutes: it takes the change lock for each copy it deletes.
    # agent_start and agent_prompt touch only the person's own tmux windows; a prompt waits for
    # up to AGENT_WAIT_MAX seconds. The API tokens' operations hold the token file's own lock
    # (apitokens.LOCK), never the change lock: every API call checks its token, and must not wait
    # behind a clone.
    UNLOCKED_OPS = {"reset", "seed_list", "seed_remove", "cleanup_run", "git_branch", "git_checkout", "git_pull",
                    "agent_start", "agent_prompt",
                    "api_token_check", "api_tokens", "api_token_create", "api_token_revoke"}
    _change_lock = threading.Lock()
    _cleanup_lock = threading.Lock()       # one cleanup run at a time
    _seed_lock = threading.Lock()          # one seed file upload at a time

    def handle(self, req: dict) -> dict:
        op = req.get("op", "")
        fn = getattr(self, f"op_{op}", None)
        if not callable(fn):
            raise Refused(f"unknown operation {op!r}")
        try:
            if op in self.READ_ONLY_OPS or op in self.UNLOCKED_OPS:
                return fn(req)
            with self._change_lock:
                return fn(req)
        except pl.PluginError as e:          # plugins' refusals (plugins.json unreadable, a bad manifest)
            raise Refused(str(e)) from None
        except lists.ListError as e:         # a change that would break a list's rules
            raise Refused(str(e)) from None

    def _admin(self, req: dict) -> str:
        if req.get("role") != "admin" or not req.get("actor"):
            raise Refused("admins only")
        return req["actor"]

    def _active(self, req: dict) -> usr.User:
        u = self.registry().by_login(str(req.get("login", "")))
        if u is None or u.status != "active":
            raise Refused("finish the account step first")
        return u

    # ----------------------------------------------------------- lists (lib/tinyguy/lists.py)
    def _list(self, u: usr.User | str, c: cfg.Config | None = None) -> lists.PersonalList:
        """A person's list (u: them, or an account name), from their list file. Every name a
        request gives (a copy or group) is looked up here. (c: unused; callers that have the
        config loaded pass it.)"""
        try:
            return lists.load(u if isinstance(u, str) else u.unix, self.lists_dir)
        except lists.ListError as e:
            raise Refused(f"your list doesn't load: {e}") from None

    @contextlib.contextmanager
    def _changing_list(self, u: usr.User):
        """Their list, to change: yields a one-item holder ([list]); what it holds at the end
        is saved (when it changed), all under lists/.lock."""
        with lists.locked(self.lists_dir):
            before = self._list(u)
            box = [before]
            yield box
            if box[0] != before:
                try:
                    lists.save(box[0], self.lists_dir)
                except lists.ListError as e:
                    raise Refused(str(e)) from None

    def _known_repos(self, u: usr.User | str | None, c: cfg.Config | None = None) -> list[str]:
        """The repositories this server knows for a person: the catalog's (not removed) and
        the ones on their list, sorted, each once (compared without regard to case). u None:
        the catalog only."""
        c = self.config() if c is None else c
        return sorted(lists.distinct(c.catalog_repos + (self._list(u).repos if u is not None else [])), key=str.lower)

    def _repos_in_use(self, c: cfg.Config | None = None) -> list[str]:
        """The catalog's repositories and every person's list's (lists.repos_in_use): what the
        shared GitHub tokens are checked against, and Doppler's references."""
        return lists.repos_in_use(self.config() if c is None else c, self.lists_dir)

    def op_my_list(self, req: dict) -> dict:
        """Their list. Before any admin is on the user list, the machine's owner works as the
        machine account (users.decide), and gets its list."""
        c = self.config()
        reg = self.registry()
        u = reg.by_login(str(req.get("login", "")))
        if u is not None and u.status == "active":
            return {"ok": True, **self._list(u).as_dict()}
        if not reg.has_active_admin():
            return {"ok": True, **self._list(c.admin_account).as_dict()}
        raise Refused("finish the account step first")

    # ----------------------------------------------------------- inside a person's home (run_as)
    @staticmethod
    def _home(u: usr.User | str) -> Path:
        return Path(pwd.getpwnam(u if isinstance(u, str) else u.unix).pw_dir)

    def _kinds(self, u: usr.User, paths: list[Path]) -> list[str]:
        """u_kinds as the person: "dir" / "file" / "other" / "" for each path."""
        return run_as(u.unix, u_kinds, [str(p) for p in paths], timeout=30)

    def _copies_present(self, u: usr.User, names: list[str]) -> list[str]:
        """Which of these names are clones in their ~/projects (a .git folder), as they see it."""
        if not names:
            return []
        home = self._home(u)
        kinds = self._kinds(u, [home / "projects" / n / ".git" for n in names])
        return [n for n, k in zip(names, kinds) if k == "dir"]

    # ----------------------------------------------------------- wizard
    def op_status(self, req: dict) -> dict:
        c = self.config()
        u = self.registry().by_login(str(req.get("login", "")))
        if u is None:
            raise Refused("not on this machine's user list")
        out = {"login": u.login, "account": u.unix, "role": u.role, "status": u.status,
               "dashboard": c.dashboard_fqdn, "repos": self._known_repos(u, c),
               "steps": {"account": False, "git": False, "github": False, **({"claude": False} if c.agents.claude else {})}}
        if u.status != "active" or not account_exists(u.unix) or self.dry_run:
            return out
        home = self._home(u)
        out["steps"]["account"] = True
        claude, creds = self._kinds(u, [home / ".local" / "bin" / "claude", home / ".claude" / ".credentials.json"])
        if c.agents.claude and not claude:
            out["claude_install"] = self.ensure_claude(u.unix, home)    # self-repair
        if c.agents.grok and not self._kinds(u, [home / ".grok" / "bin" / "grok"])[0]:
            out["grok_install"] = self.ensure_grok(u.unix, True, ag.wanted(ag.AGENTS["grok"], c))   # self-repair
        if c.agents.agy and not self._kinds(u, [home / ".local" / "bin" / "agy"])[0]:
            out["agy_install"] = self.ensure_agy(          # self-repair
                u.unix, True, ag.wanted(ag.AGENTS["agy"], c))
        r = as_user(u.unix, ["git", "config", "--global", "user.email"], timeout=10)
        out["steps"]["git"] = r.returncode == 0 and bool(r.stdout.strip())
        out["git_email"] = r.stdout.strip()
        out["git_name"] = as_user(u.unix, ["git", "config", "--global", "user.name"], timeout=10).stdout.strip()
        r = as_user(u.unix, ["gh", "auth", "status", "--hostname", "github.com"], timeout=20)
        own_gh = r.returncode == 0
        # The GitHub step is done with their own gh login, or when every repository on the list
        # has a token their copies use (github_list's "using"): a shared token, or their own.
        try:
            shared = self._gh_shared()
            using = self.gh_pick(self._gh_meta(u), shared)
        except (AsUserError, OSError, subprocess.SubprocessError) as e:
            log.warning("GitHub tokens of %s: %s", u.unix, e)
            shared, using = {}, {}
        repos = out["repos"]
        out["github_shared"] = [{"repo": x, "name": str(shared.get(using[x][0], {}).get("name", ""))}
                                for x in repos if x in using and using[x][1]]
        out["github_uncovered"] = [x for x in repos if x not in using]
        out["steps"]["github"] = own_gh or (bool(repos) and all(x in using for x in repos))
        if own_gh and not out.get("git_email"):
            # For the next step: their name and private GitHub address, filled in for them.
            r = as_user(u.unix, ["gh", "api", "user", "--jq", '[.login, (.id|tostring), (.name // "")] | @tsv'], timeout=20)
            parts = r.stdout.strip().split("\t") if r.returncode == 0 else []
            if len(parts) >= 2 and parts[1].isdigit():
                out["github_login"], out["github_name"] = parts[0], (parts[2] if len(parts) > 2 else "")
                out["github_noreply"] = f"{parts[1]}+{parts[0]}@users.noreply.github.com"
        if c.agents.claude:
            out["steps"]["claude"] = bool(creds)
        return out

    def op_welcome(self, req: dict) -> dict:
        c = self.config()
        reg = self.registry()
        login = str(req.get("login", "")).lower()
        u = reg.redeem(login, str(req.get("code", "")))
        if u.unix == c.admin_account or u.unix in usr.RESERVED:
            raise Refused(f"account name {u.unix} is reserved: the account name comes from the Tailscale login, so this login can't get one here (ask an admin)")
        if account_exists(u.unix):
            # Only adopt an account that this system made for this person before (a re-run
            # after a failure, or someone revoked and invited again); never someone else's
            # or a system account.
            entry = pwd.getpwnam(u.unix)
            if entry.pw_uid < 1001 or not entry.pw_gecos == f"tinyguy {u.login}":
                raise Refused(f"an account called {u.unix} already exists: the account name comes from the Tailscale login, so this login can't get one here (ask an admin)")
        steps = []
        if not self.dry_run:
            subprocess.run(["groupadd", "-f", DEV_GROUP], check=True)
            if not account_exists(u.unix):
                subprocess.run(["useradd", "--create-home", "--shell", "/bin/bash", "--groups", DEV_GROUP,
                                "--comment", f"tinyguy {u.login}", u.unix], check=True)
                steps.append(f"created account {u.unix}")
            else:
                # A revoked account (op_revoke locked it and set it to expired): its expiry
                # date cleared (their systemd user manager starts through PAM, which checks
                # it), then unlocked (usermod refuses this when there's no lock; harmless).
                subprocess.run(["usermod", "--expiredate", "", u.unix], check=False)
                subprocess.run(["usermod", "--unlock", u.unix], check=False, capture_output=True)
            home = self._home(u)
            os.chmod(home, 0o750)       # the home folder itself: root's /home holds its name
            uid = pwd.getpwnam(u.unix).pw_uid
            if not (1001 <= uid <= 1299):
                raise Refused(f"account {u.unix} got uid {uid}, outside the web terminal range (1001-1299)")
            steps += self.ensure_person_agents(u, c)
            steps.append(self.ensure_docker(u))
            as_user(u.unix, ["bash", "-c", "grep -qs '.local/bin' ~/.bashrc || "
                             "echo 'export PATH=\"$HOME/.local/bin:$PATH\"' >> ~/.bashrc"])
            subprocess.run(["systemctl", "enable", "--now", f"tinyguy-term@{u.unix}.service"], check=True)
            steps.append("started their web terminal")
            if self._gh_shared():
                try:                    # the shared GitHub tokens' links, for the repositories they cover
                    self._gh_relink(u, {})
                except (AsUserError, OSError, subprocess.SubprocessError) as e:
                    log.warning("GitHub links for %s: %s", u.unix, e)
        reg.activate(login)
        if not self.dry_run:
            reg.save()
        audit("welcome", f"login={u.login} account={u.unix} role={u.role}", u.login)
        return {"ok": True, "account": u.unix, "done": steps}

    DOCKER_SCRIPT = r"""
set -u
# Like Docker on a laptop: host.docker.internal is this machine (its loopback, where
# copies publish their ports), so one container can reach another copy's site, e.g. a
# site's dev server proxying to its app. slirp4netns maps 10.0.2.2 to the host's loopback
# once host loopback is allowed.
changed=0
dropin="$HOME/.config/systemd/user/docker.service.d/tinyguy.conf"
want=$'[Service]\nEnvironment=DOCKERD_ROOTLESS_ROOTLESSKIT_DISABLE_HOST_LOOPBACK=false\n'
if [ "$(cat "$dropin" 2>/dev/null)"$'\n' != "$want" ]; then
  mkdir -p "${dropin%/*}"; printf '%s' "$want" > "$dropin"; changed=1
fi
mkdir -p "$HOME/.config/docker"
python3 - "$HOME/.config/docker/daemon.json" <<'PY' && changed=1
import json, sys
f = sys.argv[1]
try:
    d = json.load(open(f))
except (OSError, ValueError):
    d = {}
if d.get("host-gateway-ip") == "10.0.2.2":
    sys.exit(1)
d["host-gateway-ip"] = "10.0.2.2"
json.dump(d, open(f, "w"), indent=1)
PY
# (DOCKER_HOST is set by the helper, so `docker context show` would say "default": ask Docker itself)
if systemctl --user is-active -q docker.service && docker info --format '{{.SecurityOptions}}' 2>/dev/null | grep -q rootless; then
  if [ $changed = 1 ] || pgrep -u "$(id -u)" -f -- "rootlesskit.*--disable-host-loopback" >/dev/null; then
    systemctl --user daemon-reload && systemctl --user restart docker.service && echo "updated" && exit 0
  fi
  echo "already"; exit 0
fi
dockerd-rootless-setuptool.sh install >/tmp/tinyguy-docker-setup.$$ 2>&1 || { tail -5 /tmp/tinyguy-docker-setup.$$; rm -f /tmp/tinyguy-docker-setup.$$; exit 1; }
rm -f /tmp/tinyguy-docker-setup.$$
systemctl --user enable -q docker.service
docker context use rootless >/dev/null 2>&1 || true
docker info --format '{{.SecurityOptions}}' 2>/dev/null | grep -q rootless && echo "ok" || { echo "docker isn't answering"; exit 1; }
"""

    def ensure_docker(self, u: usr.User) -> str:
        """Their own Docker (rootless): containers run as them, not as root, so it
        grants nothing beyond their own account. Its published ports are ordinary
        sockets of theirs, so the firewall applies (unlike the system Docker's)."""
        if self.dry_run:
            return "Docker ready"
        self._linger(u)
        r = as_user(u.unix, ["bash", "-c", self.DOCKER_SCRIPT], timeout=300)
        if r.returncode:
            log.warning("rootless Docker for %s failed: %s", u.unix, r.stdout.strip()[-400:])
            return "Docker didn't set up (an admin can retry: dev users docker <login>)"
        out = r.stdout.strip().splitlines()[-1:] or [""]
        return {"already": "Docker already set up", "updated": "Docker updated (restarted)"}.get(out[0], "set up your own Docker")

    def op_docker(self, req: dict) -> dict:
        """Admins for anyone; a person for themselves."""
        login = str(req.get("login", ""))
        if req.get("actor") and req.get("actor") != login:
            self._admin(req)
        u = self._active({"login": login})
        msg = self.ensure_docker(u)
        audit("docker", f"login={u.login} account={u.unix} -> {msg}", req.get("actor") or u.login)
        return {"ok": not msg.startswith("Docker didn't"), "note": msg}

    def ensure_claude(self, unix: str, home: Path | None = None, on: bool = True) -> str:
        """Claude Code in the person's own account (their own login later). The
        installer downloads; one retry covers a network hiccup, and a failure is
        logged with the installer's last words. Turned off: Remote Control off for each of
        their copies, Claude's windows closed, and its programs removed (CLAUDE_REMOVE); their
        settings and conversations (~/.claude) stay."""
        if self.dry_run:
            return "Claude Code ready" if on else "Claude Code removed"
        claude = [str((home or self._home(unix)) / ".local" / "bin" / "claude")]
        have = run_as(unix, u_kinds, claude, timeout=30)[0]
        if not on:
            if not have:
                return "Claude Code not installed"
            r = as_user(unix, ["bash", "-c", self.CLAUDE_REMOVE, "rm", str(cfg.REPO_ROOT / "bin" / "agent-window")], timeout=120)
            return "removed Claude Code" if r.returncode == 0 else "NOT OK: Claude Code wasn't removed"
        if have:
            return "Claude Code already installed"
        for attempt in (1, 2):
            r = as_user(unix, ["bash", "-c", "curl -fsSL https://claude.ai/install.sh | bash"], timeout=600)
            if r.returncode == 0 and run_as(unix, u_kinds, claude, timeout=30)[0]:
                return "installed Claude Code"
            log.warning("Claude Code install for %s failed (attempt %d): %s", unix, attempt,
                        " | ".join((r.stderr or r.stdout).strip().splitlines()[-3:]))
            time.sleep(5)
        return "Claude Code didn't install (the status check retries it)"

    # Claude Code turned off, as the person: Remote Control (it runs Claude) off for every copy,
    # each agent terminal's Claude window closed, then the programs Claude's installer put in
    # ~/.local (the claude link and the versions it points at). ~/.claude stays.
    CLAUDE_REMOVE = r"""
set -u
aw=$1
for unit in $(systemctl --user list-units --all --no-legend --plain 'tinyguy-rc@*.service' 2>/dev/null | awk '{print $1}'); do
  systemctl --user disable -q --now "$unit" 2>/dev/null || true
done
rm -rf "$HOME/.config/tinyguy/rc"
for s in $(tmux list-sessions -F '#{session_name}' 2>/dev/null | grep '^claude-'); do
  "$aw" stop "$s" claude 2>/dev/null || true
done
rm -f "$HOME/.local/bin/claude"
rm -rf "$HOME/.local/share/claude"
[ ! -e "$HOME/.local/bin/claude" ]
"""

    # ----------------------------------------------------------- coding agents (lib/tinyguy/agents.py)
    def ensure_grok(self, unix: str, on: bool, version: str = "") -> str:
        """Grok Build in the person's own account, at <version> (default: the pinned one;
        xAI's installer, run as them); removed (its programs, not their settings) when it
        is turned off."""
        version = version or ag.AGENTS["grok"].version
        if not cfg.AGENT_VERSION_RE.fullmatch(version):
            raise Refused(f"{version!r} isn't a version")
        if self.dry_run:
            return f"Grok Build {version} ready" if on else "Grok Build removed"
        home = self._home(unix)
        grok = [str(home / ".grok" / "bin" / "grok")]
        have = run_as(unix, u_kinds, grok, timeout=30)[0]
        if not on:
            if not have:
                return "Grok Build not installed"
            r = as_user(unix, ["bash", "-c", ag.GROK_REMOVE], timeout=60)
            return "removed Grok Build" if r.returncode == 0 else "NOT OK: Grok Build wasn't removed"
        if have:
            r = as_user(unix, [grok[0], "--version"], timeout=30)
            if ag.find_version(r.stdout) == version:
                return f"Grok Build {version} already installed"
        r = as_user(unix, ["bash", "-c", ag.grok_install_script(version)], timeout=600)
        if r.returncode == 0 and run_as(unix, u_kinds, grok, timeout=30)[0]:
            return f"installed Grok Build {version}"
        log.warning("Grok Build install for %s failed: %s", unix,
                    " | ".join((r.stderr or r.stdout).strip().splitlines()[-3:]))
        return "NOT OK: Grok Build didn't install"

    def ensure_agy(self, unix: str, on: bool, version: str = "") -> str:
        """Antigravity CLI in the person's own account, at <version> or newer (default: the
        pinned one). Google's installer, run as them, installs the newest published release
        and takes no version; an installed agy older than <version> is brought up with
        `agy update` (also the newest). Removed (agy and the PATH lines its installer wrote,
        not their settings or sign-in) when it is turned off."""
        a = ag.AGENTS["agy"]
        version = version or a.version
        if not cfg.AGENT_VERSION_RE.fullmatch(version):
            raise Refused(f"{version!r} isn't a version")
        if self.dry_run:
            return f"{a.label} {version} or newer ready" if on else f"{a.label} removed"
        home = self._home(unix)
        agy = [str(home / ".local" / "bin" / "agy")]
        env = dict(a.env)             # its own updater stays off while Tiny Guy runs it

        def installed() -> str:
            if not run_as(unix, u_kinds, agy, timeout=30)[0]:
                return ""
            try:
                return ag.find_version(as_user(unix, [agy[0], "--version"], timeout=60, extra_env=env).stdout) or "?"
            except subprocess.TimeoutExpired:
                return "?"

        have = installed()
        if not on:
            if not have:
                return f"{a.label} not installed"
            r = as_user(unix, ["bash", "-c", ag.AGY_REMOVE], timeout=60)
            return f"removed {a.label}" if r.returncode == 0 else f"NOT OK: {a.label} wasn't removed"
        if have and have != "?" and not ag.newer(version, have):
            return f"{a.label} {have} already installed"
        if have:
            r = as_user(unix, [agy[0], "update"], timeout=900, extra_env=env)
            what = "updated"
        else:
            r = as_user(unix, ["bash", "-c", ag.agy_install_script()], timeout=900, extra_env=env)
            what = "installed"
        now = installed()
        if r.returncode == 0 and now and now != "?" and not ag.newer(version, now):
            return f"{what} {a.label} {now}"
        log.warning("%s %s for %s failed: %s", a.label, what, unix,
                    " | ".join((r.stderr or r.stdout).strip().splitlines()[-3:]))
        if now and now != "?":
            return f"NOT OK: {a.label} is at {now}, older than {version}"
        return f"NOT OK: {a.label} didn't install"

    def sync_plugins(self, u: usr.User, c: cfg.Config) -> list[str]:
        """Their turned-on plugins' files (skills and commands for each turned-on agent)
        written, and those of plugins turned off removed: as them, in their home folder."""
        st = pl.read_state(self.plugin_where.state)
        if self.dry_run:
            return [f"plugin files: {len(pa.person_plan(c, st, u.login, self.plugin_where.root))} plugin(s)"]
        return pa.sync_person(u.unix, str(self._home(u)), u.login, c, st, run_as, self.plugin_where.root)

    def sync_update_settings(self, u: usr.User, c: cfg.Config) -> str:
        """Each turned-on agent's own update check turned off in their settings files, and
        what Tiny Guy wrote for the turned-off ones removed: as them (agents.u_update_settings)."""
        on = [a.id for a in ag.turned_on(c) if a.id in ag.UPDATE_SETTINGS]
        if self.dry_run:
            return f"agents' own update checks: turned off for {', '.join(on) or 'none'}"
        res = run_as(u.unix, ag.u_update_settings, str(self._home(u)), on, timeout=30)
        parts = []
        if res["written"]:
            parts.append(f"turned off in {', '.join('~/' + f for f in res['written'])}")
        if res["removed"]:
            parts.append(f"Tiny Guy's settings removed from {', '.join('~/' + f for f in res['removed'])}")
        if res["kept"]:
            parts.append(f"left {', '.join('~/' + f for f in res['kept'])} as it is")
        return "agents' own update checks: " + ("; ".join(parts) if parts else "up to date")

    def ensure_person_agents(self, u: usr.User, c: cfg.Config) -> list[str]:
        """The agents installed per person (Claude Code, Grok Build, Antigravity CLI), the
        plugins' files for the turned-on agents, the agents' own update checks turned off,
        and the turned-on agents' folder trust for the copies that qualify."""
        return [self.ensure_claude(u.unix, on=c.agents.claude),
                self.ensure_grok(u.unix, c.agents.grok, ag.wanted(ag.AGENTS["grok"], c)),
                self.ensure_agy(u.unix, c.agents.agy, ag.wanted(ag.AGENTS["agy"], c)),
                *self.sync_plugins(u, c), self.sync_update_settings(u, c), self.folder_trust(u, c)]

    def folder_trust(self, u: usr.User | str, c: cfg.Config, names: list[str] | None = None) -> str:
        """The turned-on agents' folder trust (Claude Code, Codex CLI, Grok Build) recorded
        for their copies and groups that qualify (lib/tinyguy/foldertrust.py), as them, in
        their home folder. <names>: only these copies and groups. One line for the output."""
        unix = u if isinstance(u, str) else u.unix
        agents = ft.agents_on(c)
        if not agents:
            return "folder trust: no turned-on agent keeps one"
        try:
            want = ft.folders(c, self._list(unix), names)
        except Refused as e:
            return f"NOT OK: folder trust: {e}"
        if self.dry_run:
            return f"folder trust: {len(want)} folder(s) for {', '.join(ft.LABELS[a] for a in agents)}"
        try:
            res = run_as(unix, ft.u_trust, str(self._home(unix)), want, agents, timeout=60)
        except (AsUserError, Refused) as e:
            return f"NOT OK: folder trust: {e}"
        return ("NOT OK: " if res["kept"] else "") + ft.summary(res)

    def agents_people_versions(self, c: cfg.Config) -> dict:
        """{login: {agent: version}} for the agents installed per person (Claude Code, and
        Grok Build and Antigravity CLI when they are on): each one's --version, run as the
        person (with the agent's own environment, Agent.env). "" where it isn't installed or
        didn't answer."""
        out: dict = {}
        if self.dry_run:
            return out
        for u in self.registry().users:
            if u.status != "active" or not account_exists(u.unix):
                continue
            home = self._home(u)
            progs = {}
            if c.agents.claude:
                progs["claude"] = str(home / ".local" / "bin" / "claude")
            if c.agents.grok:
                progs["grok"] = str(home / ".grok" / "bin" / "grok")
            if c.agents.agy:
                progs["agy"] = str(home / ".local" / "bin" / "agy")
            kinds = run_as(u.unix, u_kinds, list(progs.values()), timeout=30)
            got = {}
            for (aid, prog), kind in zip(progs.items(), kinds):
                if kind != "file":
                    got[aid] = ""
                    continue
                try:
                    got[aid] = ag.find_version(as_user(u.unix, [prog, "--version"], timeout=30,
                                                       extra_env=dict(ag.AGENTS[aid].env)).stdout)
                except subprocess.TimeoutExpired:
                    got[aid] = ""
            out[u.login] = got
        return out

    def op_agents_get(self, req: dict) -> dict:
        self._admin(req)
        from tinyguy import upgrade as up
        c = self.config()
        out = []
        for a in ag.AGENTS.values():
            d = ag.public(a, c.agents.on(a.id))
            d["wanted"], d["chosen"] = ag.wanted(a, c), c.agents.version(a.id)
            d["own_update_setting"] = ag.UPDATE_SETTINGS.get(a.id, "")
            if a.install == "machine":
                d["installed"] = "" if self.dry_run else ag.npm_installed_version(a)
            out.append(d)
        return {"ok": True, "agents": out, "auto_update": c.agents.auto_update, "legacy_keys": list(c.agents.legacy),
                "versions": ag.read_versions(self.agents_versions),
                "job": agentjob.read_state(self.agents_state),
                "busy": False if self.dry_run else bool(up.read_state().get("running") or dnsjob.running(self.dns_state))}

    def _agents_not_busy(self) -> None:
        from tinyguy import upgrade as up
        if not self.dry_run and (up.read_state().get("running") or dnsjob.running(self.dns_state)):
            raise Refused("an upgrade or a DNS change is running; try again when it has finished")
        if agentjob.running(self.agents_state, active=(lambda: True) if self.dry_run else agentjob.unit_active):
            raise Refused("the agents are being installed; try again when that has finished")
        if pluginjob.running(self.plugin_where.job, active=(lambda: True) if self.dry_run else pluginjob.unit_active):
            raise Refused("plugins are being changed; try again when that has finished")

    @_config_writer
    def _save_agents(self, change, actor: str, what: str) -> tuple[cfg.AgentsConfig, bool]:
        """[agents] in the machine's config: change(old AgentsConfig) -> the new one. The
        previous file is kept as config.toml.bak, as upgrade_settings does. Audited as
        "agents <what> ..."."""
        import dataclasses
        import tomllib
        if not self.dns_config.is_file():
            raise Refused(f"this machine has no {self.dns_config}; run install.sh once first")
        old_conf = self.dns_config.read_text()
        try:
            old = cfg.parse_agents(tomllib.loads(old_conf).get("agents"))
        except (cfg.ConfigError, tomllib.TOMLDecodeError):
            old = None
        want = change(old or cfg.AgentsConfig())
        try:
            new_conf = cfg.replace_table(old_conf, "agents", cfg.agents_toml(want))
            cfg.parse_agents(tomllib.loads(new_conf).get("agents"))
        except (cfg.ConfigError, tomllib.TOMLDecodeError) as e:
            raise Refused(f"{self.dns_config}: {e}") from None
        if self.dns_writes and new_conf != old_conf:
            self._write_root_file(self.dns_config.with_name(self.dns_config.name + ".bak"), old_conf, 0o600)
            self._write_root_file(self.dns_config, new_conf, 0o644)

        def shown(a: cfg.AgentsConfig) -> str:
            return " ".join(f"{k}={str(v).lower() if isinstance(v, bool) else v}"
                            for k, v in dataclasses.asdict(a).items() if v != "" and k != "legacy")
        audit("agents", f"{what} {shown(want)} (was {shown(old) if old else 'unreadable'})", actor)
        return want, new_conf != old_conf

    def _start_agent_job(self, actor: str, kind: str) -> None:
        """The background job (lib/tinyguy/agentjob.py) as its own transient unit."""
        if self.dry_run:
            return
        why = agentjob.start_unit(kind, self.agents_state)
        if why:
            raise Refused("saved, but installing didn't start: " + why)
        audit("agents", f"{kind} start", actor)

    def op_agents_set(self, req: dict) -> dict:
        """[agents] in the machine's config, then the background job that applies it. The
        chosen versions stay; auto_update and claude stay when the request doesn't name them."""
        import dataclasses
        actor = self._admin(req)
        vals = {k: req.get(k) for k in cfg.AGENTS_ORDER if k not in ("auto_update", "claude") or req.get(k) is not None}
        try:
            cfg.parse_agents(vals)
        except cfg.ConfigError as e:
            raise Refused(str(e)) from None
        self._agents_not_busy()
        want, changed = self._save_agents(lambda old: dataclasses.replace(old, **vals), actor, "set")
        self._start_agent_job(actor, "apply")
        return {"ok": True, **want.as_dict(), "changed": changed}

    def op_agents_check(self, req: dict) -> dict:
        """Each agent's installed and newest published version, now."""
        actor = self._admin(req)
        c = self.config()
        if self.dry_run:
            return {"ok": True, **ag.read_versions(self.agents_versions)}
        st = ag.check_versions(self, c, fetch=self.fetch_latest, path=self.agents_versions)
        audit("agents", "check " + " ".join(f"{i}={d.get('latest') or '?'}" for i, d in st["agents"].items()
                                            if d.get("on")), actor)
        return {"ok": True, **st}

    def op_agents_update(self, req: dict) -> dict:
        """Install a version (or the newest published one) of one turned-on agent, or of
        each turned-on one: [agents] <agent>_version in the config, then the background
        job. A version older than the one this release of Tiny Guy pins is refused (the
        newer of the two is what gets installed)."""
        import dataclasses
        actor = self._admin(req)
        agent, version = req.get("agent") or "", req.get("version") or ""
        if not isinstance(agent, str) or not isinstance(version, str):
            raise Refused("agent and version are text")
        c = self.config()
        if agent:
            if agent == "claude":
                raise Refused("Claude Code updates itself, for each person")
            if agent not in ag.OPTIONAL:
                raise Refused("that isn't a coding agent Tiny Guy knows")
            if not c.agents.on(agent):
                raise Refused(f"{ag.AGENTS[agent].label} isn't turned on")
            ids = [agent]
        else:
            if version:
                raise Refused("a version goes with one agent")
            ids = [i for i in ag.OPTIONAL if c.agents.on(i)]
            if not ids:
                raise Refused("no agent besides Claude Code is turned on")
        if version and not cfg.AGENT_VERSION_RE.fullmatch(version):
            raise Refused("that isn't a version (for example 1.2.3)")
        if version and not ag.AGENTS[agent].exact:
            raise Refused(f"{ag.AGENTS[agent].label}'s installer installs only the newest version: "
                          "Update installs it")
        self._agents_not_busy()
        targets, notes = {}, []
        for i in ids:
            a = ag.AGENTS[i]
            if version:
                v = version
            else:
                try:
                    v = self.fetch_latest(a)
                except (OSError, ValueError) as e:
                    raise Refused(f"couldn't read {a.label}'s newest version: {str(e)[:200]}") from None
            if ag.newer(a.version, v):
                if version:
                    raise Refused(f"{v} is older than {a.version}, the version this release of Tiny Guy installs "
                                  f"(the newer of the two is installed)")
                notes.append(f"{a.label}: the newest published version, {v}, is older than {a.version}; "
                             f"{a.version} stays")
                continue
            targets[i] = v
        if not targets:
            return {"ok": True, "versions": {}, "notes": notes, "changed": False}
        _, changed = self._save_agents(
            lambda old: dataclasses.replace(old, **{f"{i}_version": v for i, v in targets.items()}), actor, "update")
        self._start_agent_job(actor, "update")
        return {"ok": True, "versions": targets, "notes": notes, "changed": changed}

    def auto_update_agents(self, st: dict, say=print) -> dict | None:
        """The daily check's step, with [agents] auto_update = true: record the newest
        published version of each agent that has a newer one (from <st>, a
        check_versions() result), then run the job here (the timer's own process). None
        when there is nothing to install, or something else is running."""
        import dataclasses
        targets = {i: st["agents"][i]["latest"] for i in ag.updates_available(st)}
        targets = {i: v for i, v in targets.items() if cfg.AGENT_VERSION_RE.fullmatch(v or "")}
        if not targets:
            say("agents: no newer versions")
            return None
        try:
            self._agents_not_busy()
        except Refused as e:
            say(f"agents: not updated: {e}")
            return None
        actor = "daily check (auto_update)"
        self._save_agents(lambda old: dataclasses.replace(old, **{f"{i}_version": v for i, v in targets.items()}),
                          actor, "update")
        audit("agents", "update start " + " ".join(f"{i}={v}" for i, v in targets.items()), actor)
        return agentjob.run(self, self.config(), self.agents_state, kind="auto")

    def op_agents_status(self, req: dict) -> dict:
        """Their turned-on agents, each installed for them or not, and signed in or not: checked
        as them (run_as). installing: the agents job (Save on the Agents tab) is running."""
        u = self._active(req)
        c = self.config()
        on = ag.turned_on(c)
        if self.dry_run:
            signed = {}
        else:
            signed = run_as(u.unix, ag.u_signed_in, str(self._home(u)), [a.id for a in on], timeout=30)
        installed = self._agents_installed(u, on)
        job = False if self.dry_run else agentjob.running(self.agents_state)
        return {"ok": True, "installing": job,
                "agents": [{"id": a.id, "label": a.label, "signed_in": bool(signed.get(a.id)),
                            "installed": installed.get(a.id, True),
                            "untested": a.untested, "needs": a.needs} for a in on]}

    def _agents_installed(self, u: usr.User, on: list) -> dict[str, bool]:
        """{agent id: installed} for these agents: a person's own program in their home (checked
        as them), or the machine's npm install."""
        if self.dry_run:
            return {a.id: True for a in on}
        home = self._home(u)
        mine = [a.id for a in on if a.id in ag.PERSON_PROGRAMS]
        kinds = run_as(u.unix, u_kinds, [str(home / ag.PERSON_PROGRAMS[i]) for i in mine], timeout=30)
        installed = dict(zip(mine, (k == "file" for k in kinds)))
        for a in on:
            if a.install == "machine":
                installed[a.id] = ag.npm_program(a).exists()
        return installed

    def _agent_session(self, req: dict) -> tuple[usr.User, str]:
        u = self._active(req)
        try:
            s = self._list(u).session(str(req.get("name", "")))
        except KeyError:
            raise Refused("no such project or group") from None
        return u, s.tmux_session

    def op_agents_signin_link(self, req: dict) -> dict:
        """The link an agent's sign-in window shows (the newest https link on its screen, joined
        again where it was wrapped), so the dashboard can offer it whole, with Open and Copy.
        Read as the person, from their own tmux session (home, window signin-<agent>). With no
        agent: the sign-in window My terminal shows (home's current window, when it is a
        signin-<agent> window), so My terminal offers the link too. Answers the agent read."""
        u = self._active(req)
        agent = str(req.get("agent", ""))
        if agent and not re.fullmatch(r"[a-z]{1,20}", agent):
            raise Refused("no such agent")
        if self.dry_run:
            return {"ok": True, "agent": agent, "link": ""}
        if not agent:
            w = as_user(u.unix, ["tmux", "list-windows", "-t", "=home", "-F", "#{window_active} #{window_name}"], timeout=10)
            current = [ln[2:] for ln in (w.stdout or "").splitlines() if ln.startswith("1 ")] if not w.returncode else []
            m = re.fullmatch(r"signin-([a-z]{1,20})", current[0]) if current else None
            if not m:
                return {"ok": True, "agent": "", "link": ""}
            agent = m.group(1)
        r = as_user(u.unix, ["tmux", "capture-pane", "-p", "-S", "-300", "-t", f"=home:=signin-{agent}"], timeout=10)
        if r.returncode:
            return {"ok": True, "agent": agent, "link": ""}
        from tinyguy import agents as ag
        links = [x for x in ag.signin_links(r.stdout) if len(x) <= 4000]
        return {"ok": True, "agent": agent, "link": links[-1] if links else ""}

    def op_agents_session(self, req: dict) -> dict:
        """The agent terminal's state: which agents' windows run."""
        u, session = self._agent_session(req)
        if self.dry_run:
            return {"ok": True, "session": session, "running": []}
        w = as_user(u.unix, ["tmux", "list-windows", "-t", f"={session}", "-F", "#{window_name}"], timeout=10)
        from tinyguy import agents as ag
        ids = {a.id for a in ag.turned_on(self.config())}
        running = [n for n in w.stdout.split() if n in ids] if w.returncode == 0 else []
        return {"ok": True, "session": session, "running": running}

    def op_agents_close(self, req: dict) -> dict:
        """End one agent's window in a copy's (or group's) agent terminal. Claude's
        conversation stays saved; with Remote Control on, Claude's window is left running."""
        u, session = self._agent_session(req)
        agent = str(req.get("agent", ""))
        if agent not in ag.AGENTS:
            raise Refused("no such agent")
        name = str(req.get("name", ""))
        if not self.dry_run:
            if agent == "claude":
                rc = as_user(u.unix, ["systemctl", "--user", "is-active", "-q", f"tinyguy-rc@{name}.service"], timeout=10)
                if rc.returncode == 0:
                    raise Refused("Remote Control runs in this Claude window: turn Remote Control off first")
            r = as_user(u.unix, [str(cfg.REPO_ROOT / "bin" / "agent-window"), "stop", session, agent], timeout=20)
            if r.returncode:
                raise Refused("couldn't close it: " + ((r.stderr or r.stdout).strip().splitlines() or ["?"])[-1][:200])
        audit("agents", f"close {agent} session={session}", u.login)
        return {"ok": True}

    # ----------------------------------------------------------- agents through the API (dashboard/api_v1_agents.py)
    # A copy's (or group's) agent terminal is the person's tmux session claude-<name>, one window
    # per agent (bin/agent-window). Everything here runs tmux as the person (as_user).
    AGENT_QUIET = 3.0              # seconds a window's screen stays the same: the agent is done
    AGENT_POLL = 0.5               # seconds between two looks at the screen while waiting
    AGENT_WAIT_MAX = 600           # the longest a prompt waits
    AGENT_TEXT_MAX = 16000         # characters in one prompt
    AGENT_LINES_MAX = 2000
    AGENT_PASTE_DELAY = 0.3        # seconds between the paste and Enter (pluginapi.PASTE_DELAY)
    AGENT_WAITS_PER_LOGIN = 4      # prompts waiting at once, for one person
    _agent_waits: dict = {}
    _agent_waits_lock = threading.Lock()
    _clock = staticmethod(time.monotonic)
    _sleep = staticmethod(time.sleep)

    def _tmux(self, u: usr.User, args: list[str], stdin: str | None = None, timeout: float = 10):
        return as_user(u.unix, ["tmux", *args], stdin=stdin, timeout=timeout)

    def _agent_windows(self, u: usr.User, session: str) -> dict[str, int]:
        """The windows of an agent terminal: {window name: when its screen last changed (Unix
        time, tmux's window_activity)}; {} when the session isn't running."""
        r = self._tmux(u, ["list-windows", "-t", f"={session}", "-F", "#{window_name}\t#{window_activity}"])
        if r.returncode:
            return {}
        out = {}
        for line in r.stdout.splitlines():
            n, _, t = line.partition("\t")
            out[n] = int(t) if t.isdigit() else 0
        return out

    def _agent_req(self, req: dict) -> tuple[usr.User, str, str]:
        """(person, tmux session, agent) for a request that names a copy or group of theirs
        and a turned-on agent."""
        u, session = self._agent_session(req)
        agent = str(req.get("agent", ""))
        if agent not in ag.AGENTS:
            raise Refused(f"{agent!r} isn't an agent. The agents: {', '.join(ag.ORDER)}")
        if not self.config().agents.on(agent):
            raise Refused(f"{ag.AGENTS[agent].label} isn't turned on on this machine "
                          "(an admin turns it on in Settings → Agents)")
        return u, session, agent

    def _agent_running(self, u: usr.User, session: str, agent: str, name: str) -> int:
        """The agent's window's last change (Unix time); refused when it isn't running."""
        windows = self._agent_windows(u, session)
        if agent not in windows:
            raise Refused(f"{ag.AGENTS[agent].label} isn't running in {name}'s agent terminal: start it first")
        return windows[agent]

    @classmethod
    def _agent_lines(cls, req: dict, default: int = 80) -> int:
        n = req.get("lines", default)
        if n is None:
            n = default
        if isinstance(n, bool) or not isinstance(n, int) or not 0 < n <= cls.AGENT_LINES_MAX:
            raise Refused(f"lines must be a number from 1 to {cls.AGENT_LINES_MAX}")
        return n

    def _agent_capture(self, u: usr.User, target: str, lines: int = 0) -> str | None:
        """The window's text (no colors): the visible screen, or with lines, the last <lines>
        lines of its history and screen, blank lines at the end left out. None when tmux
        can't read it (the window ended)."""
        args = ["capture-pane", "-p", "-J", "-t", target]
        if lines:
            args += ["-S", f"-{lines}"]
        r = self._tmux(u, args)
        if r.returncode:
            return None
        if not lines:
            return r.stdout
        rows = [x.rstrip() for x in r.stdout.split("\n")]
        while rows and not rows[-1]:
            rows.pop()
        return "\n".join(rows[-lines:])

    def op_agent_list(self, req: dict) -> dict:
        """Each turned-on agent in a copy's or group's agent terminal: installed for them,
        its window running, and the seconds since that window's screen last changed (null
        when it isn't running)."""
        u, session = self._agent_session(req)
        on = ag.turned_on(self.config())
        installed = self._agents_installed(u, on)
        windows = {} if self.dry_run else self._agent_windows(u, session)
        now = int(time.time())
        return {"ok": True, "agents": [
            {"agent": a.id, "installed": installed.get(a.id, True), "running": a.id in windows,
             "quiet_for_seconds": max(0, now - windows[a.id]) if a.id in windows and windows[a.id] else None}
            for a in on]}

    # The person's tmux server, when an agent window is started through the helper and they have
    # none running: started in a unit of their own systemd (as tinyguy-rc@.service does), so it
    # isn't one of this helper's processes and outlives a restart of it. Its arguments are the
    # agent-window command.
    AGENT_TMUX_SERVER = r"""
u=tinyguy-tmux.service
systemctl --user stop "$u" 2>/dev/null; systemctl --user reset-failed "$u" 2>/dev/null
systemd-run --user --quiet --unit="$u" --description="Tiny Guy agent terminals (tmux)" \
  -p Type=oneshot -p RemainAfterExit=yes --setenv=LANG=C.UTF-8 --setenv=TERM=xterm-256color \
  --setenv=PATH="$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin:/opt/tinyguy/bin" "$@" \
  || exec "$@"
"""

    def op_agent_start(self, req: dict) -> dict:
        """Start an agent's window in a copy's (or group's) agent terminal, as the dashboard's
        agent tab does (bin/agent-window start); nothing changes when it runs already. A
        group's folder is made first when it isn't there. With no tmux server of theirs
        running, the server starts in AGENT_TMUX_SERVER's unit."""
        u, session, agent = self._agent_req(req)
        s = self._list(u).session(str(req.get("name", "")))
        if self.dry_run:
            return {"ok": True, "agent": agent, "started": True}
        if agent in self._agent_windows(u, session):
            return {"ok": True, "agent": agent, "started": False}
        d = self._home(u) / "projects" / s.name
        if isinstance(s, cfg.Workspace):
            names = [m.name for m in s.members]
            missing = [n for n in names if n not in self._copies_present(u, names)]
            if missing:
                raise Refused(f"get a copy of {', '.join(missing)} first")
            if self._kinds(u, [d])[0] != "dir":
                r = as_user(u.unix, ["python3", "-m", "tinyguy.render", "workspace", s.name], timeout=60,
                            extra_env={"PYTHONPATH": str(cfg.REPO_ROOT / "lib")})
                if r.returncode:
                    raise Refused("couldn't make the group's folder: " + (r.stderr.strip().splitlines() or ["?"])[-1][:200])
        elif not self._copies_present(u, [s.name]):
            raise Refused(f"you have no copy of {s.name} yet: Get my copy on the dashboard")
        aw = [str(cfg.REPO_ROOT / "bin" / "agent-window"), "start", session, str(d), s.name, agent]
        if self._tmux(u, ["list-sessions", "-F", "#{session_name}"]).returncode == 0:
            r = as_user(u.unix, aw, timeout=30, extra_env={"TERM": "xterm-256color"})   # the server makes the window
        else:
            self._linger(u)
            r = as_user(u.unix, ["bash", "-c", self.AGENT_TMUX_SERVER, "start", *aw], timeout=60)
        if r.returncode:
            raise Refused("the agent terminal didn't start: " + ((r.stderr or r.stdout).strip().splitlines() or ["?"])[-1][:200])
        audit("agents", f"start {agent} session={session}", u.login)
        return {"ok": True, "agent": agent, "started": True}

    def op_agent_screen(self, req: dict) -> dict:
        """The last <lines> lines (default 80) of an agent's window, as text, and the seconds
        since its screen last changed. Nothing is typed."""
        u, session, agent = self._agent_req(req)
        lines = self._agent_lines(req)
        if self.dry_run:
            return {"ok": True, "agent": agent, "screen": "", "quiet_for_seconds": 0}
        changed = self._agent_running(u, session, agent, str(req.get("name", "")))
        screen = self._agent_capture(u, f"={session}:={agent}", lines)
        if screen is None:
            raise Refused(f"{ag.AGENTS[agent].label}'s window ended")
        return {"ok": True, "agent": agent, "screen": screen,
                "quiet_for_seconds": max(0, int(time.time()) - changed) if changed else None}

    @contextlib.contextmanager
    def _agent_wait_slot(self, login: str):
        with self._agent_waits_lock:
            n = self._agent_waits.get(login, 0)
            if n >= self.AGENT_WAITS_PER_LOGIN:
                raise Refused(f"{n} of your prompts are waiting already: send this one without wait, "
                              "or when one of them answers")
            self._agent_waits[login] = n + 1
        try:
            yield
        finally:
            with self._agent_waits_lock:
                self._agent_waits[login] -= 1
                if not self._agent_waits[login]:
                    del self._agent_waits[login]

    def op_agent_prompt(self, req: dict) -> dict:
        """Type text into an agent's window and press Enter, as the messaging plugin does
        (pluginapi.Terminal.type_into): the text reaches tmux on stdin, through a buffer,
        pasted as a paste; each newline or other non-printable character becomes a space.
        With wait (seconds, 1 to AGENT_WAIT_MAX): look at the screen every AGENT_POLL seconds
        until it stays the same for AGENT_QUIET seconds (quiet: true) or the wait is over
        (quiet: false), then answer the last <lines> lines (default 80). The text is never
        logged; its length is."""
        u, session, agent = self._agent_req(req)
        text, wait = req.get("text"), req.get("wait") or 0
        if not isinstance(text, str) or not text.strip() or len(text) > self.AGENT_TEXT_MAX:
            raise Refused(f"text must be 1 to {self.AGENT_TEXT_MAX} characters")
        if isinstance(wait, bool) or not isinstance(wait, int) or not 0 <= wait <= self.AGENT_WAIT_MAX:
            raise Refused(f"wait must be a number of seconds from 0 to {self.AGENT_WAIT_MAX}")
        lines = self._agent_lines(req)
        line = "".join(ch if ch.isprintable() else " " for ch in text)
        if self.dry_run:
            return {"ok": True, "sent": True, "quiet": False, **({"screen": ""} if wait else {})}
        self._agent_running(u, session, agent, str(req.get("name", "")))
        target = f"={session}:={agent}"
        buf = f"tg-api-{secrets.token_hex(6)}"
        r = self._tmux(u, ["load-buffer", "-b", buf, "-"], stdin=line)
        if r.returncode == 0:
            r = self._tmux(u, ["paste-buffer", "-d", "-p", "-b", buf, "-t", target])
        if r.returncode == 0:
            self._sleep(self.AGENT_PASTE_DELAY)
            r = self._tmux(u, ["send-keys", "-t", target, "Enter"])
        if r.returncode:
            self._tmux(u, ["delete-buffer", "-b", buf])
            raise Refused("tmux didn't deliver it: " + (r.stderr.strip().splitlines() or ["?"])[-1][:200])
        audit("agents", f"prompt {agent} session={session} chars={len(text)} wait={wait}", u.login)
        if not wait:
            return {"ok": True, "sent": True, "quiet": False}
        with self._agent_wait_slot(u.login):
            quiet = False
            prev = self._agent_capture(u, target)
            end = self._clock() + wait
            same_since = self._clock()
            while prev is not None:
                now = self._clock()
                if now - same_since >= self.AGENT_QUIET:
                    quiet = True
                    break
                if now >= end:
                    break
                self._sleep(min(self.AGENT_POLL, end - now))
                cur = self._agent_capture(u, target)
                if cur is None:
                    break
                if cur != prev:
                    prev, same_since = cur, self._clock()
            screen = self._agent_capture(u, target, lines)
        return {"ok": True, "sent": True, "quiet": quiet, "screen": screen or ""}

    # ----------------------------------------------------------- plugins (lib/tinyguy/plugins.py, pluginjob.py)
    CALL_SLOTS = 8                                  # plugin handlers running at once, machine-wide
    CALLS_PER_LOGIN = 2                             # and for one person
    _call_slots = threading.BoundedSemaphore(CALL_SLOTS)
    _calls_by_login: dict = {}
    _calls_lock = threading.Lock()
    # The files route (plugin_file): a page loads many files at once, so a read waits up to
    # FILE_WAIT seconds for a slot of its own (FILE_SLOTS machine-wide, FILES_PER_LOGIN for one
    # person) instead of being refused, and never takes a slot of plugin_call's.
    FILE_SLOTS = 8
    FILES_PER_LOGIN = 4
    FILE_WAIT = 30.0
    _file_slots = threading.BoundedSemaphore(FILE_SLOTS)
    _files_by_login: dict = {}
    _files_cond = threading.Condition()

    @_config_writer
    def save_plugins_config(self, change, what: str, detail: str = "", actor: str = "plugins job") -> bool:
        """[plugins] in the machine's config: change(old PluginsConfig) -> the new one. The
        previous file is kept as config.toml.bak, as _save_agents does. Audited."""
        import tomllib
        if not self.dns_config.is_file():
            raise Refused(f"this machine has no {self.dns_config}; run install.sh once first")
        old_conf = self.dns_config.read_text()
        try:
            old = cfg.parse_plugins(tomllib.loads(old_conf).get("plugins"))
        except (cfg.ConfigError, tomllib.TOMLDecodeError):
            old = cfg.PluginsConfig()
        want = change(old)
        try:
            new_conf = cfg.replace_table(old_conf, "plugins", cfg.plugins_toml(want))
            cfg.parse_plugins(tomllib.loads(new_conf).get("plugins"))
        except (cfg.ConfigError, tomllib.TOMLDecodeError) as e:
            raise Refused(f"{self.dns_config}: {e}") from None
        if self.dns_writes and new_conf != old_conf:
            self._write_root_file(self.dns_config.with_name(self.dns_config.name + ".bak"), old_conf, 0o600)
            self._write_root_file(self.dns_config, new_conf, 0o644)
        audit("plugins", f"{what} {detail} sources={len(want.sources)} on={','.join(want.on) or '-'}".replace("  ", " "),
              actor)
        return new_conf != old_conf

    def _plugins_not_busy(self) -> None:
        """Refused while an upgrade, a DNS change, the agents' job or a plugins job runs."""
        self._agents_not_busy()

    def _start_plugin_job(self, actor: str, kind: str, pid: str = "", source: str = "", version: str = "",
                          commit: str = "") -> None:
        """The plugins job (lib/tinyguy/pluginjob.py) as its own transient unit; in tests
        (jobs_inline), here. Every argument was checked against a strict pattern first."""
        audit("plugins", f"{kind} start id={pid or '-'} version={version or '-'} commit={commit[:12] or '-'} "
                         f"source={source or '-'}", actor)
        if self.jobs_inline:
            pluginjob.run(self, self.plugin_where, kind, pid, source, version, actor, commit)
            return
        if self.dry_run:
            return
        pluginjob.write_job({"running": True, "kind": kind, "id": pid, "started": int(time.time()), "finished": 0,
                             "error": "", "output": ""}, self.plugin_where.job)
        cmd = ["systemd-run", "--quiet", "--collect", f"--unit={pluginjob.UNIT}", "--property=TimeoutStartSec=3600",
               f"--setenv=PYTHONPATH={cfg.REPO_ROOT / 'lib'}", "/usr/bin/python3", "-m", "tinyguy.pluginjob", "run",
               "--kind", kind, "--id", pid, "--source", source, "--version", version, "--commit", commit,
               "--actor", actor]
        r = subprocess.run(cmd, capture_output=True, text=True, timeout=30, check=False)
        if r.returncode:
            why = (r.stderr.strip().splitlines() or ["?"])[-1][:200]
            pluginjob.write_job({"running": False, "kind": kind, "id": pid, "finished": int(time.time()),
                                 "error": f"couldn't start: {why}", "output": ""}, self.plugin_where.job)
            raise Refused("the plugins job didn't start: " + why)

    def _plugin_id(self, req: dict, installed: bool = True) -> str:
        pid = req.get("id")
        if not isinstance(pid, str) or not pl.ID_RE.fullmatch(pid):
            raise Refused("that isn't a plugin id")
        if installed and pid not in pl.read_state(self.plugin_where.state)["installed"]:
            raise Refused(f"{pid} isn't installed")
        return pid

    def op_plugins_list(self, req: dict) -> dict:
        """Everything the Plugins tab shows; read from files, nothing fetched."""
        self._admin(req)
        from tinyguy import upgrade as up
        w = self.plugin_where
        c, st = self.config(), pl.read_state(w.state)
        index = pl.read_json(w.index)
        installed = {}
        for pid, rec in st["installed"].items():
            d = {k: rec.get(k) for k in ("version", "commit", "source", "installed", "by")}
            d["previous"] = (rec.get("previous") or {}).get("version", "")
            d["on"] = pid in c.plugins.on
            try:
                m = pl.installed_manifest(pid, rec["version"], w.root)
                d["manifest"], d["settings"] = m.summary(), pl.effective_settings(m, st["settings"].get(pid))
                d["compatible"] = pl.compatible(m)
            except pl.PluginError as e:
                d["error"] = str(e)
            installed[pid] = d
        busy = not self.dry_run and bool(up.read_state().get("running") or dnsjob.running(self.dns_state))
        return {"ok": True, "api": pl.API, "tinyguy": ".".join(map(str, pl.tinyguy_version())),
                "builtin": cfg.BUILTIN_PLUGIN_SOURCE, "sources": list(c.plugins.sources), "on": list(c.plugins.on),
                "installed": installed, "pending": st["pending"], "index": index,
                "updates": pluginjob.updates(index, st) if index else [],
                "requests": pluginjob.requests(index, st), "request_days": pl.REQUEST_DAYS,
                "blocked": st["blocked"],
                "job": pluginjob.read_job(w.job), "busy": busy}

    def op_plugins_check(self, req: dict) -> dict:
        actor = self._admin(req)
        self._plugins_not_busy()
        self._start_plugin_job(actor, "check")
        return {"ok": True}

    @staticmethod
    def _version_and_commit(req: dict) -> tuple[str, str]:
        """The version and the commit an admin chose (and saw): both required, both strict."""
        version, commit = req.get("version"), req.get("commit")
        if not isinstance(version, str) or not pl.VERSION_RE.fullmatch(version):
            raise Refused("that isn't a version (three numbers, such as 1.0.0)")
        from tinyguy import pluginstore
        if not isinstance(commit, str) or not pluginstore.COMMIT_RE.fullmatch(commit):
            raise Refused("an install names the commit shown for it (check again)")
        return version, commit

    def op_plugins_install(self, req: dict) -> dict:
        """Install one version from one of this machine's sources, at the commit the admin
        saw (the job checks the pins, the manifest and the files)."""
        actor = self._admin(req)
        pid = self._plugin_id(req, installed=False)
        try:
            source = cfg.normalize_source(req.get("source"))
        except cfg.ConfigError:
            source = ""
        if source not in self.config().plugins.sources:
            raise Refused("that isn't one of this machine's plugin sources")
        version, commit = self._version_and_commit(req)
        self._plugins_not_busy()
        self._start_plugin_job(actor, "install", pid, source, version, commit)
        return {"ok": True}

    def op_plugins_update(self, req: dict) -> dict:
        actor = self._admin(req)
        pid = self._plugin_id(req)
        version, commit = self._version_and_commit(req)
        self._plugins_not_busy()
        self._start_plugin_job(actor, "update", pid, version=version, commit=commit)
        return {"ok": True}

    def op_plugins_remove(self, req: dict) -> dict:
        actor = self._admin(req)
        pid = self._plugin_id(req)
        self._plugins_not_busy()
        self._start_plugin_job(actor, "remove", pid)
        return {"ok": True}

    def op_plugins_on(self, req: dict) -> dict:
        actor = self._admin(req)
        pid = self._plugin_id(req)
        on = req.get("on")
        if not isinstance(on, bool):
            raise Refused("on must be true or false")
        self._plugins_not_busy()
        self._start_plugin_job(actor, "on" if on else "off", pid)
        return {"ok": True, "on": on}

    def op_plugins_settings(self, req: dict) -> dict:
        """Save a plugin's settings now (checked against its manifest); when it is on, a job
        writes everyone's files again. The audit log names the keys, not the values."""
        actor = self._admin(req)
        pid = self._plugin_id(req)
        values = req.get("values")
        self._plugins_not_busy()
        try:
            with pl.locked(self.plugin_where.state, wait=False):
                saved = pluginjob.save_settings(self.plugin_where, pid, values)
        except pl.PluginError as e:
            raise Refused(str(e)) from None
        audit("plugins", f"settings id={pid} keys={','.join(sorted(values))}", actor)
        if pid in pl.on_plugins(self.config(), pl.read_state(self.plugin_where.state)):
            self._start_plugin_job(actor, "settings", pid)
        return {"ok": True, "settings": saved}

    def op_plugins_sources(self, req: dict) -> dict:
        """[plugins] sources, then a check. A source an installed or requested plugin comes
        from can't be taken out."""
        actor = self._admin(req)
        try:
            sources = list(cfg.parse_plugins({"sources": req.get("sources")}).sources)
        except cfg.ConfigError as e:
            raise Refused(str(e)) from None
        from tinyguy import pluginstore
        for url in sources:
            if url.startswith("file://"):
                pluginstore.check_file_source(url)
        st = pl.read_state(self.plugin_where.state)
        used = {r.get("source") for r in st["installed"].values()} | {r.get("source") for r in st["pending"].values()}
        missing = sorted(u for u in used if u and u not in sources)
        if missing:
            raise Refused(f"{missing[0]} has an installed or requested plugin; remove that plugin first")
        self._plugins_not_busy()
        changed = self.save_plugins_config(lambda p: dataclasses.replace(p, sources=tuple(sources)), "sources", "", actor)
        self._start_plugin_job(actor, "check")
        return {"ok": True, "sources": sources, "changed": changed}

    def op_plugin_call(self, req: dict) -> dict:
        """A panel's call: the plugin's handler, run as the person asking (their account,
        uid, groups and home; a clean environment; 20 s; a 256 KB answer). The role checked
        against the plugin's admin_actions is the person's role on the user list."""
        u = self._active(req)
        pid = self._plugin_id(req, installed=False)
        c, st = self.config(), pl.read_state(self.plugin_where.state)
        if pid not in pl.on_plugins(c, st):
            raise Refused(f"the plugin {pid} isn't on")
        rec = st["installed"][pid]
        try:
            m = pl.installed_manifest(pid, rec["version"], self.plugin_where.root)
        except pl.PluginError as e:
            raise Refused(str(e)) from None
        request = req.get("request")
        if not m.handle or not isinstance(request, dict) or len(json.dumps(request)) > pa.MAX_REQUEST:
            raise Refused("that plugin takes no such call")
        action = request.get("action")
        if not isinstance(action, str) or not pl.ACTION_RE.fullmatch(action):
            raise Refused("a call names its action (lower-case letters, digits, _ and -)")
        if action in m.admin_actions and u.role != "admin":
            raise Refused("admins only")
        payload = {"api": pl.API, "plugin": {"id": pid, "version": rec["version"]}, "request": request,
                   "context": self._call_context(u, c, m, st, req, request.get("copy"))}
        with self._call_slot(u.login):
            try:
                answer = pa.call_handler(u.unix, pid, pl.plugin_dir(pid, rec["version"], self.plugin_where.root), payload)
            except pl.PluginError as e:
                audit("plugins", f"call id={pid} action={action} failed", u.login)
                raise Refused(str(e)) from None
        if action not in {p.badge_action for p in m.panels}:      # the dashboard asks for a badge every few seconds
            audit("plugins", f"call id={pid} action={action}", u.login)
        if isinstance(answer.get("error"), str):
            return {"ok": False, "error": clean_label(answer["error"], 500)}
        return {"ok": True, "answer": answer}

    def _call_context(self, u: usr.User, c: cfg.Config, m: pl.Manifest, st: dict, req: dict, copy) -> dict:
        """What a handler is told about the call: the person, their role, the session, the copy,
        the plugin's settings and the turned-on agents. The copy ({name, label, path}): <copy>
        when it is a string (it must name a copy on the person's list), else the session's name
        when that is a copy (not a group), else None."""
        return {"login": u.login, "unix": u.unix, "role": u.role, "session": self._call_session(u, c, req),
                "copy": self._call_copy(u, copy if isinstance(copy, str) else str(req.get("name") or "")),
                "settings": pl.effective_settings(m, st["settings"].get(m.id)),
                "agents": [{"id": a.id, "label": a.label} for a in ag.turned_on(c)]}

    def _call_copy(self, u: usr.User, name: str) -> dict | None:
        """The person's copy <name> as a handler sees it ({name, label, path}); None for "" or a
        group's name; Refused for a name that is neither on their list."""
        if not name:
            return None
        lst = self._list(u)
        try:
            p = lst.copy(str(name))
        except KeyError:
            if lst.group(str(name)) is not None:
                return None
            raise Refused(f"you have no copy called {name} on your list") from None
        return {"name": p.name, "label": p.label, "path": str(self._home(u) / "projects" / p.name)}

    def op_plugin_file(self, req: dict) -> dict:
        """The files route (GET /plugins/<id>/<version>/files/<copy>/<path>): a file of the
        person's own copy, read by the plugin's handler run as them (plugin_call's rules, the
        request {action: "file", copy, path}), only for a turned-on plugin at its installed
        <version> that declares [files] serve = true. The answer is checked: a media type of
        plugins.FILE_TYPES and at most plugins.MAX_FILE bytes, in base64. A handler's refusal
        ({"error"}) is {"ok": false} (the route answers 404)."""
        u = self._active(req)
        pid = self._plugin_id(req, installed=False)
        c, st = self.config(), pl.read_state(self.plugin_where.state)
        if pid not in pl.on_plugins(c, st):
            raise Refused(f"the plugin {pid} isn't on")
        rec = st["installed"][pid]
        if req.get("version") != rec["version"]:
            raise Refused(f"{pid} {req.get('version')!s:.20} isn't the installed version")
        try:
            m = pl.installed_manifest(pid, rec["version"], self.plugin_where.root)
        except pl.PluginError as e:
            raise Refused(str(e)) from None
        if not (m.handle and m.files_serve) or pl.FILE_ACTION in m.admin_actions:
            raise Refused(f"{pid} serves no files")
        copy = req.get("copy")
        if not isinstance(copy, str) or not cfg.NAME_RE.fullmatch(copy):
            raise Refused("that isn't a copy's name")
        path = pl.file_rel(req.get("path"))
        if path is None:
            raise Refused("that isn't a file's path in a copy")
        try:
            self._list(u).copy(copy)                     # their own copy (a group's name is none)
        except KeyError:
            raise Refused(f"you have no copy called {copy} on your list") from None
        request = {"action": pl.FILE_ACTION, "copy": copy, "path": path}
        payload = {"api": pl.API, "plugin": {"id": pid, "version": rec["version"]}, "request": request,
                   "context": self._call_context(u, c, m, st, {"name": copy}, copy)}
        with self._file_slot(u.login):
            try:
                answer = pa.call_handler(u.unix, pid, pl.plugin_dir(pid, rec["version"], self.plugin_where.root),
                                         payload, cap=pl.MAX_FILE_ANSWER)
            except pl.PluginError as e:
                audit("plugins", f"file id={pid} failed", u.login)
                raise Refused(str(e)) from None
        if isinstance(answer.get("error"), str):
            return {"ok": False, "error": clean_label(answer["error"], 500)}
        ctype, data = pl.file_type(answer.get("type")), answer.get("data")
        if answer.get("ok") is not True or ctype is None or not isinstance(data, str):
            raise Refused(f"the {pid} plugin's handler answered with no file of an allowed type")
        if len(data) > (pl.MAX_FILE + 2) // 3 * 4:
            raise Refused(f"the {pid} plugin's handler answered with a file larger than 15 MB")
        try:
            size = len(base64.b64decode(data, validate=True))
        except ValueError:
            raise Refused(f"the {pid} plugin's handler answered with data that isn't base64") from None
        if size > pl.MAX_FILE:
            raise Refused(f"the {pid} plugin's handler answered with a file larger than 15 MB")
        return {"ok": True, "type": ctype, "data": data}

    @contextlib.contextmanager
    def _file_slot(self, login: str):
        """One of FILES_PER_LOGIN file reads for <login> and one of FILE_SLOTS machine-wide,
        waiting up to FILE_WAIT seconds for both; Refused when that runs out."""
        deadline = time.monotonic() + self.FILE_WAIT
        with self._files_cond:
            if not self._files_cond.wait_for(lambda: self._files_by_login.get(login, 0) < self.FILES_PER_LOGIN,
                                             self.FILE_WAIT):
                raise Refused("too many files of yours being read; try again in a moment")
            self._files_by_login[login] = self._files_by_login.get(login, 0) + 1
        try:
            if not self._file_slots.acquire(timeout=max(0.0, deadline - time.monotonic())):
                raise Refused("too many files being read; try again in a moment")
            try:
                yield
            finally:
                self._file_slots.release()
        finally:
            with self._files_cond:
                self._files_by_login[login] -= 1
                if not self._files_by_login[login]:
                    del self._files_by_login[login]
                self._files_cond.notify_all()

    @contextlib.contextmanager
    def _call_slot(self, login: str):
        """One of CALL_SLOTS handler runs, and one of CALLS_PER_LOGIN for <login>; Refused
        when either is taken."""
        with self._calls_lock:
            if self._calls_by_login.get(login, 0) >= self.CALLS_PER_LOGIN:
                raise Refused("too many plugin calls of yours at once; try again in a moment")
            if not self._call_slots.acquire(blocking=False):
                raise Refused("too many plugin calls at once; try again in a moment")
            self._calls_by_login[login] = self._calls_by_login.get(login, 0) + 1
        try:
            yield
        finally:
            with self._calls_lock:
                self._calls_by_login[login] -= 1
                if not self._calls_by_login[login]:
                    del self._calls_by_login[login]
            self._call_slots.release()

    def _call_session(self, u: usr.User, c: cfg.Config, req: dict) -> dict | None:
        """The copy's or group's agent terminal a call is about ({name, label, tmux}), or None."""
        name = req.get("name") or ""
        if not name:
            return None
        try:
            s = self._list(u, c).session(str(name))
        except KeyError:
            raise Refused("no such project or group") from None
        return {"name": s.name, "label": s.label, "tmux": s.tmux_session}

    def op_git(self, req: dict) -> dict:
        u = self._active(req)
        name, email = str(req.get("name", "")).strip(), str(req.get("email", "")).strip()
        if not NAME_RE.fullmatch(name):
            raise Refused("enter your name (up to 80 characters)")
        if not EMAIL_RE.fullmatch(email):
            raise Refused("that doesn't look like an email address")
        if not self.dry_run:
            for k, v in (("user.name", name), ("user.email", email), ("init.defaultBranch", "main")):
                r = as_user(u.unix, ["git", "config", "--global", k, v], timeout=10)
                if r.returncode:
                    raise Refused(f"git config failed: {r.stderr.strip()[:200]}")
        audit("git", f"login={u.login} account={u.unix} email={email}", u.login)
        return {"ok": True}

    # ----------------------------------------------------------- groups (each person's own)
    # A group is on its person's list: their ~/projects/<name>/ holds their copies of its
    # members (moved there by `render workspace`, run as them), with one agent terminal for
    # the group. Nobody else's copies or folders are touched.
    @staticmethod
    def group_slug(label: str) -> str:
        s = re.sub(r"[^a-z0-9]+", "-", label.lower()).strip("-")[:40].strip("-")
        return s or "group"

    def _on_disk(self, u: usr.User, base: str, keep: str = "") -> set[str]:
        """Which of <base>, <base>-2 ... <base>-40 are already something in their ~/projects
        (as they see it), apart from <keep>: free_name doesn't pick those."""
        if self.dry_run:
            return set()
        names = [base] + [f"{base}-{i}" for i in range(2, 41)]
        home = self._home(u)
        kinds = run_as(u.unix, u_kinds, [str(home / "projects" / n) for n in names], timeout=30)
        return {n for n, k in zip(names, kinds) if k and n != keep}

    def _render_as(self, u: usr.User, *args: str, timeout: int = 300) -> subprocess.CompletedProcess | None:
        """`python3 -m tinyguy.render <args>` as them (None in dry_run)."""
        if self.dry_run:
            return None
        return as_user(u.unix, ["python3", "-m", "tinyguy.render", *args], timeout=timeout,
                       extra_env={"PYTHONPATH": str(cfg.REPO_ROOT / "lib")})

    def _sync_group(self, u: usr.User, name: str) -> list[str]:
        """Their group's folder (render workspace, as them)."""
        r = self._render_as(u, "workspace", name)
        if r is None or r.returncode in (0, 3):          # 3: no copy of any member yet: made on first use
            return []
        return [(r.stderr.strip().splitlines() or ["?"])[-1][:200]]

    def _group(self, lst: lists.PersonalList, name: str) -> cfg.Workspace:
        w = lst.group(name)
        if w is None:
            raise Refused(f"no group called {name}")
        return w

    def op_group_create(self, req: dict) -> dict:
        u = self._active(req)
        label = clean_label(req.get("label", "")) or "Group"
        projects = [str(x) for x in req.get("projects") or []]
        with self._changing_list(u) as box:
            lst = box[0]
            names = {p.name for p in lst.copies}
            if len(projects) < 2 or len(set(projects)) != len(projects) or not set(projects) <= names:
                raise Refused("a group needs two or more of your copies")
            busy = {m.name: w.label for w in lst.groups for m in w.members}
            taken = [f"{p} (in {busy[p]})" for p in projects if p in busy]
            if taken:
                raise Refused("already in a group: " + ", ".join(taken))
            removed = [p for p in projects if lst.copy(p).removed_at]
            if removed:
                raise Refused("removed (Keep brings it back first): " + ", ".join(removed))
            slug = self.group_slug(label)
            name = lists.free_name(lst, slug, self._on_disk(u, slug))
            box[0] = lst.with_group(cfg.Workspace(name, label, [lst.copy(n) for n in projects]))
        audit("group", f"create {name} {projects} account={u.unix}", u.login)
        return {"ok": True, "name": name, "label": label, "notes": self._sync_group(u, name)}

    def op_group_update(self, req: dict) -> dict:
        u = self._active(req)
        add, remove = str(req.get("add", "") or ""), str(req.get("remove", "") or "")
        with self._changing_list(u) as box:
            lst = box[0]
            w = self._group(lst, str(req.get("name", "")))
            projects = [m.name for m in w.members]
            label, name, formerly = w.label, w.name, list(w.formerly)
            if req.get("label"):
                label = clean_label(req["label"]) or w.label
                slug = self.group_slug(label)
                new = lists.free_name(lst.without_group(w.name), slug,
                                      self._on_disk(u, slug, keep=w.name))
                if new != w.name:
                    formerly = [x for x in [w.name, *formerly] if x != new][:5]
                    name = new
            if add:
                if add not in {p.name for p in lst.copies}:
                    raise Refused(f"you have no copy called {add}")
                other = lst.workspace_of(add)
                if other is not None and other.name != w.name:
                    raise Refused(f"{add} is in {other.label}; take it out there first")
                if lst.copy(add).removed_at:
                    raise Refused(f"{add} is removed: Keep brings it back first")
                if add not in projects:
                    projects.append(add)
            if remove:
                if remove not in projects:
                    raise Refused(f"{remove} isn't in {w.label}")
                if len(projects) <= 1:
                    raise Refused("a group keeps at least one copy: use Ungroup instead")
                projects.remove(remove)
            box[0] = lst.with_group(cfg.Workspace(name, label, [lst.copy(n) for n in projects], formerly=tuple(formerly),
                                                  catalog=w.catalog, rc_name=w.rc_name), old_name=w.name)
        if remove and not self.dry_run:          # their copy of it moves back out of the group's folder
            as_user(u.unix, ["bash", "-c", 'g="$HOME/projects/$1" l="$HOME/projects/$2"; '
                             '[ -d "$g/$2" ] && [ -L "$l" ] || exit 0; rm "$l" && mv "$g/$2" "$l"',
                             "out", w.name, remove], timeout=60)
        audit("group", f"update {w.name} -> {name} label={label!r} add={add} remove={remove} account={u.unix}", u.login)
        return {"ok": True, "name": name, "label": label, "notes": self._sync_group(u, name)}

    def op_group_remove(self, req: dict) -> dict:
        u = self._active(req)
        w = self._group(self._list(u), str(req.get("name", "")))
        notes = []
        r = self._render_as(u, "ungroup", w.name, *[m.name for m in w.members])
        if r is not None:
            notes = [line for line in r.stdout.splitlines() if line.startswith("left ")]
        with self._changing_list(u) as box:
            box[0] = box[0].without_group(w.name)
        audit("group", f"remove {w.name} account={u.unix}", u.login)
        return {"ok": True, "notes": notes}

    # ----------------------------------------------------------- upgrades (lib/tinyguy/upgrade.py)
    def op_upgrade_check(self, req: dict) -> dict:
        self._admin(req)
        from tinyguy import upgrade as up
        if self.dry_run:
            return {"ok": True}
        return {"ok": True, **up.check()}

    def op_upgrade_start(self, req: dict) -> dict:
        """Its own background job (a transient unit), so it carries on while install.sh
        restarts this helper and the dashboard."""
        actor = self._admin(req)
        from tinyguy import upgrade as up
        to = str(req.get("to", "") or "")
        if to and not up.parse_tag(to):
            raise Refused("that isn't a release (vX.Y.Z)")
        if up.read_state().get("running"):
            raise Refused("an upgrade is already running")
        if not self.dry_run and dnsjob.running(self.dns_state):
            raise Refused("a DNS provider change is being applied; upgrade after it finishes")
        if not self.dry_run and agentjob.running(self.agents_state):
            raise Refused("coding agents are being installed; upgrade after that finishes")
        if self.dry_run:
            return {"ok": True}
        cmd = ["systemd-run", "--quiet", "--collect", "--unit=tinyguy-upgrade-run", "--property=TimeoutStartSec=3600",
               f"--setenv=PYTHONPATH={cfg.REPO_ROOT / 'lib'}", "/usr/bin/python3", "-m", "tinyguy.upgrade", "run"]
        if to:
            cmd += ["--to", to]
        r = subprocess.run(cmd, capture_output=True, text=True, timeout=30, check=False)
        if r.returncode:
            raise Refused("couldn't start the upgrade: " + (r.stderr.strip().splitlines() or ["?"])[-1][:200])
        audit("upgrade", f"start to={to or 'newest'}", actor)
        return {"ok": True}

    @_config_writer
    def op_upgrade_settings(self, req: dict) -> dict:
        """[upgrade] in the machine's config (the Settings page). The previous file is kept as
        config.toml.bak, as dns_set does."""
        actor = self._admin(req)
        import tomllib
        channel, auto = req.get("channel"), req.get("auto")
        try:
            want = cfg.parse_upgrade({"channel": channel, "auto": auto})
        except cfg.ConfigError as e:
            raise Refused(str(e)) from None
        if not self.dns_config.is_file():
            raise Refused(f"this machine has no {self.dns_config}; run install.sh once first")
        old_conf = self.dns_config.read_text()
        try:
            old_up = cfg.parse_upgrade(tomllib.loads(old_conf).get("upgrade", {}))
        except (cfg.ConfigError, tomllib.TOMLDecodeError):
            old_up = {"channel": "?", "auto": "?"}
        try:
            new_conf = cfg.replace_table(old_conf, "upgrade", f"channel = {toml_str(want['channel'])}\n"
                                                              f"auto = {'true' if want['auto'] else 'false'}\n")
            cfg.parse_upgrade(tomllib.loads(new_conf).get("upgrade", {}))
        except (cfg.ConfigError, tomllib.TOMLDecodeError) as e:
            raise Refused(f"{self.dns_config}: {e}") from None
        if self.dns_writes and new_conf != old_conf:
            self._write_root_file(self.dns_config.with_name(self.dns_config.name + ".bak"), old_conf, 0o600)
            self._write_root_file(self.dns_config, new_conf, 0o644)
        audit("upgrade", f"settings channel={want['channel']} auto={str(want['auto']).lower()} "
                         f"(was channel={old_up['channel']} auto={str(old_up['auto']).lower()})", actor)
        return {"ok": True, **want, "changed": new_conf != old_conf}

    # ----------------------------------------------------------- restarts (lib/tinyguy/reboot.py)
    def op_reboot_get(self, req: dict) -> dict:
        self._admin(req)
        return {"ok": True, **rb.status(self.reboot, self.config().reboot), "working": self._working()}

    TMUX_CLIENTS = ["tmux", "list-clients", "-F", "#{session_name}\t#{client_activity}\t#{client_readonly}"]

    def _working(self) -> list[dict]:
        """Who has a terminal attached now (tmux clients, read-only watchers left out): each
        person's login, their sessions and when they last typed. The Admin terminal is the
        machine account's."""
        if self.dry_run:
            return []
        people = [(u.login, u.unix) for u in self.registry().users if u.status == "active" and account_exists(u.unix)]
        people.append(("Admin terminal", self.config().admin_account))
        out = []
        for login, unix in people:
            try:
                r = as_user(unix, self.TMUX_CLIENTS, timeout=10)
            except (KeyError, OSError, subprocess.SubprocessError):
                continue
            sessions, last = set(), 0
            for line in r.stdout.splitlines():
                x = line.split("\t")
                if len(x) == 3 and x[2] != "1":
                    sessions.add(x[0])
                    last = max(last, int(x[1]) if x[1].isdigit() else 0)
            if sessions:
                out.append({"login": login, "account": unix, "sessions": sorted(sessions), "typed": last})
        return out

    @_config_writer
    def op_reboot_settings(self, req: dict) -> dict:
        """[reboot] in the machine's config (the Machine tab), the previous file kept as
        config.toml.bak, and the timer rewritten from it."""
        actor = self._admin(req)
        import tomllib
        try:
            want = cfg.parse_reboot({"auto": req.get("auto"), "day": req.get("day"), "time": req.get("time")})
        except cfg.ConfigError as e:
            raise Refused(str(e)) from None
        if not self.dns_config.is_file():
            raise Refused(f"this machine has no {self.dns_config}; run install.sh once first")
        old_conf = self.dns_config.read_text()
        try:
            old = cfg.parse_reboot(tomllib.loads(old_conf).get("reboot"))
            new_conf = cfg.replace_table(old_conf, "reboot", cfg.reboot_toml(want))
            cfg.parse_reboot(tomllib.loads(new_conf).get("reboot"))
        except (cfg.ConfigError, tomllib.TOMLDecodeError) as e:
            raise Refused(f"{self.dns_config}: {e}") from None
        if self.dns_writes and new_conf != old_conf:
            self._write_root_file(self.dns_config.with_name(self.dns_config.name + ".bak"), old_conf, 0o600)
            self._write_root_file(self.dns_config, new_conf, 0o644)
        done = [] if self.dry_run else rb.write_timer(self.reboot, want)
        audit("reboot", f"settings auto={str(want.auto).lower()} day={want.day} time={want.time} "
                        f"(was auto={str(old.auto).lower()} day={old.day} time={old.time})", actor)
        return {"ok": True, "auto": want.auto, "day": want.day, "time": want.time, "on_calendar": rb.on_calendar(want),
                "changed": new_conf != old_conf, "done": done}

    def op_reboot_now(self, req: dict) -> dict:
        """Reboot now: refused with the reasons when a check fails; otherwise the machine
        restarts in a minute (everyone's dashboard says when), unless an admin cancels."""
        actor = self._admin(req)
        try:
            return {"ok": True, **rb.start_now(self.reboot, actor)}
        except rb.RebootError as e:
            raise Refused(f"not restarting: {e}") from None

    def op_reboot_cancel(self, req: dict) -> dict:
        actor = self._admin(req)
        return {"ok": True, "note": rb.cancel(self.reboot, actor, undo=bool(req.get("undo")))}

    # ----------------------------------------------------------- the Settings page
    def op_system_get(self, req: dict) -> dict:
        self._admin(req)
        c = self.config()
        tailnet = ""
        if not self.dry_run:
            try:
                r = subprocess.run(["tailscale", "status", "--json", "--peers=false"], capture_output=True,
                                   text=True, timeout=10, check=False)
                tailnet = str(json.loads(r.stdout).get("Self", {}).get("DNSName", "")).rstrip(".")
            except (OSError, ValueError, AttributeError, subprocess.TimeoutExpired):
                tailnet = ""
        return {"ok": True, "domain": c.domain, "dashboard": c.dashboard_fqdn, "tailnet": tailnet,
                "config": str(self.dns_config),
                "remote_control": {"prefix": c.remote_control.prefix, "default": rcs.default_prefix(c.dashboard_fqdn)}}

    def op_mail_status(self, req: dict) -> dict:
        """What `dev mail status` reports, without the key and without asking DNS or the journal."""
        self._admin(req)
        c = self.config()
        env = mail.read_env(self.mail_env)
        ready = mail.configured(env)
        out = {"ok": True, "configured": ready, "mail_domain": c.mail_domain,
               "from": env.get("MAIL_FROM", ""), "name": env.get("MAIL_NAME", "")}
        if ready:
            out["recipients"], out["recipients_from"] = mail.recipients(env), "ALERTS_TO"
            stale = [str(p) for p, (t, _) in mail.system_files(env).items()
                     if not p.exists() or p.read_text() != t] if not self.dry_run else []
            out["system_files"] = stale
        else:
            admins = [u.login for u in self.registry().users if u.role == "admin" and u.status == "active"]
            out["recipients"], out["recipients_from"] = [a for a in admins if "@" in a], "admins"
        return out

    def op_mail_test(self, req: dict) -> dict:
        actor = self._admin(req)
        c = self.config()
        env = mail.read_env(self.mail_env)
        to = mail.recipients(env)
        if not mail.configured(env):
            raise Refused("this machine doesn't send mail yet; set it up with `dev mail setup` as the machine account")
        if not self.dry_run:
            try:
                mail.send(to, f"[{socket.getfqdn()}] test message",
                          f"This is a test from {c.dashboard_fqdn}, sent from the Settings page by {actor}.\n"
                          "Alerts (failed services, disk, certificate) and invitations come from this address.\n", env)
            except mail.MailError as e:
                raise Refused(f"the test message wasn't sent: {e}") from None
        audit("mail", f"test to={','.join(to)}", actor)
        return {"ok": True, "to": to}

    # ----------------------------------------------------------- DNS provider (the Settings page's DNS section)
    # Credentials come in, are checked or written to /etc/edge/dns.env (root, 600), and
    # never go back out: answers and the audit log name variables, never values.
    def _dns_saved(self, c: cfg.Config) -> dict[str, str]:
        """The saved credentials, for the provider in the config."""
        try:
            return dnsprovider.read_env(dnsprovider.env_file(c.dns, self.dns_env, self.dns_legacy))
        except OSError:
            return {}

    def _dns_request(self, req: dict, c: cfg.Config) -> tuple[dnsprovider.Provider, dict[str, str]]:
        """The provider and its values, validated. An empty value keeps the saved one when
        the provider is the one in the config."""
        p = dnsprovider.PROVIDERS.get(str(req.get("provider", "")))
        if p is None:
            raise Refused("pick one of the built-in DNS providers")
        vals = req.get("values")
        if not isinstance(vals, dict):
            raise Refused("values must name each variable")
        unknown = set(vals) - set(p.env)
        if unknown:
            shown = [k for k in sorted(unknown) if re.fullmatch(r"[A-Z0-9_]{1,40}", str(k))][:5]
            raise Refused(f"{p.label} doesn't use {', '.join(shown) or 'those variables'}")
        keep = self._dns_saved(c) if (p.name == c.dns.provider and not c.dns.caddy_dns) else {}
        out = {}
        for k in p.env:
            v = vals.get(k, "")
            if not isinstance(v, str):
                raise Refused(f"{k} must be text")
            v = v.strip()
            if not v:
                if keep.get(k):
                    out[k] = keep[k]
                    continue
                raise Refused(f"{k} is needed")
            if len(v) > 512:
                raise Refused(f"{k} is longer than 512 characters")
            if not DNS_VALUE_RE.fullmatch(v) or DNS_VALUE_BAD & set(v):
                raise Refused(f"{k} may contain only printable characters, without spaces, quotes, "
                              "backslashes, =, $ or #")
            out[k] = v
        return p, out

    def _cert_status(self, c: cfg.Config) -> dict:
        """The wildcard certificate Caddy holds for *.<domain>: when it expires."""
        name = f"wildcard_.{c.domain}"
        found = sorted(CERT_DIR.glob(f"*/{name}/{name}.crt"))
        if not found:
            return {"name": f"*.{c.domain}", "found": False}
        r = subprocess.run(["openssl", "x509", "-enddate", "-noout", "-in", str(found[-1])],
                           capture_output=True, text=True, timeout=10, check=False)
        try:
            expires = int(time.mktime(time.strptime(r.stdout.strip().split("=", 1)[1], "%b %d %H:%M:%S %Y %Z")))
        except (IndexError, ValueError):
            return {"name": f"*.{c.domain}", "found": True}
        return {"name": f"*.{c.domain}", "found": True, "expires": expires, "valid": expires > time.time()}

    def op_dns_get(self, req: dict) -> dict:
        self._admin(req)
        from tinyguy import upgrade as up
        c = self.config()
        d = c.dns
        p = dnsprovider.provider(d)
        saved = self._dns_saved(c)
        custom = bool(d.caddy_dns)
        return {
            "ok": True, "provider": d.provider, "label": dnsprovider.label(d), "custom": custom,
            "records": "api" if (p and p.records and not custom) else "manual",
            "variables": [{"name": v, "set": bool(saved.get(v))} for v in dnsprovider.env_vars(d)],
            "domain": c.domain, "dashboard": c.dashboard_fqdn,
            "certificate": None if self.dry_run else self._cert_status(c),
            "job": dnsjob.read_state(self.dns_state),
            "upgrading": bool(up.read_state().get("running")) and not self.dry_run,
            "providers": [{"name": x.name, "label": x.label, "env": list(x.env), "credentials": x.credentials,
                           "records": "api" if x.records else "manual"} for x in dnsprovider.PROVIDERS.values()],
        }

    def op_dns_check(self, req: dict) -> dict:
        actor = self._admin(req)
        c = self.config()
        p, env = self._dns_request(req, c)
        r = dnsprovider.check(p.name, env, c.domain)
        audit("dns", f"check provider={p.name} ok={r['ok']}", actor)
        return {"ok": True, "result": r["ok"], "message": r["message"]}

    @staticmethod
    def _write_root_file(path: Path, text: str, mode: int) -> None:
        """<path> replaced in one step (a temporary file beside it, renamed), root's, <mode>."""
        path.parent.mkdir(parents=True, exist_ok=True)
        fd, tmp = tempfile.mkstemp(dir=path.parent, prefix=f".{path.name}.")
        try:
            os.fchmod(fd, mode)
            if os.geteuid() == 0:
                os.fchown(fd, 0, 0)
            with os.fdopen(fd, "w") as fh:
                fh.write(text)
            os.replace(tmp, path)
        except BaseException:
            Path(tmp).unlink(missing_ok=True)
            raise

    @_config_writer
    def op_dns_set(self, req: dict) -> dict:
        actor = self._admin(req)
        import tomllib
        from tinyguy import upgrade as up
        c = self.config()
        p, env = self._dns_request(req, c)
        if (not self.dry_run and up.read_state().get("running")) or dnsjob.running(
                self.dns_state, active=(lambda: True) if self.dry_run else dnsjob.unit_active):
            raise Refused("an upgrade or a DNS change is running; try again when it has finished")
        if not self.dns_config.is_file():
            raise Refused(f"this machine has no {self.dns_config}; run install.sh once first")
        old_conf = self.dns_config.read_text()
        try:
            new_conf = cfg.replace_table(old_conf, "dns", f"provider = {toml_str(p.name)}\n")
            cfg.parse_dns(tomllib.loads(new_conf).get("dns"))
        except (cfg.ConfigError, tomllib.TOMLDecodeError) as e:
            raise Refused(f"{self.dns_config}: {e}") from None
        # Other lines of the credentials file (AWS_REGION beside Route 53's keys, say) stay
        # while the provider does.
        extra = []
        if p.name == c.dns.provider and self.dns_env.is_file():
            for line in self.dns_env.read_text().splitlines():
                key = line.split("=", 1)[0].strip()
                if line.strip() and key not in p.env:
                    extra.append(line + "\n")
        env_text = "".join(f"{k}={v}\n" for k, v in env.items()) + "".join(extra)
        if self.dns_writes:
            for f in (self.dns_config, self.dns_env):
                if f.is_file():                     # one step back: <file>.bak (root, 600)
                    self._write_root_file(f.with_name(f.name + ".bak"), f.read_text(), 0o600)
            self._write_root_file(self.dns_env, env_text, 0o600)
            if new_conf != old_conf:
                self._write_root_file(self.dns_config, new_conf, 0o644)
        audit("dns", f"set provider={p.name} (was {c.dns.provider})", actor)
        return {"ok": True, "provider": p.name, "label": p.label, "changed": p.name != c.dns.provider}

    def op_dns_apply(self, req: dict) -> dict:
        """install.sh as its own background job (a transient unit), so it carries on while
        install.sh restarts this helper and the dashboard."""
        actor = self._admin(req)
        from tinyguy import upgrade as up
        if self.dry_run:
            return {"ok": True}
        if up.read_state().get("running"):
            raise Refused("an upgrade is running; apply the DNS change after it finishes")
        if dnsjob.running(self.dns_state):
            raise Refused("a DNS change is already being applied")
        # Marked running before the unit starts, so the page that follows it never reads the previous job's end.
        dnsjob.write_state({"running": True, "started": int(time.time()), "finished": 0, "error": "", "output": ""},
                           self.dns_state)
        cmd = ["systemd-run", "--quiet", "--collect", f"--unit={dnsjob.UNIT}", "--property=TimeoutStartSec=1800",
               f"--setenv=PYTHONPATH={cfg.REPO_ROOT / 'lib'}", "/usr/bin/python3", "-m", "tinyguy.dnsjob", "run"]
        r = subprocess.run(cmd, capture_output=True, text=True, timeout=30, check=False)
        if r.returncode:
            why = (r.stderr.strip().splitlines() or ["?"])[-1][:200]
            dnsjob.write_state({"running": False, "finished": int(time.time()), "error": f"couldn't start: {why}",
                                "output": ""}, self.dns_state)
            raise Refused("couldn't start applying the DNS change: " + why)
        audit("dns", "apply start", actor)
        return {"ok": True}

    def op_dns_records(self, req: dict) -> dict:
        actor = self._admin(req)
        from tinyguy import dns
        c = self.config()
        p = dnsprovider.provider(c.dns)
        kind = "api" if (p and p.records and not c.dns.caddy_dns) else "manual"
        if self.dry_run:
            return {"ok": True, "records": kind, "problems": False, "lines": []}
        lines: list[str] = []
        try:
            rc = dns.run(c, True, lines.append, path=dnsprovider.env_file(c.dns, self.dns_env, self.dns_legacy))
        except SystemExit as e:              # no tailnet address, or no credentials
            raise Refused(str(e)) from None
        audit("dns", f"records provider={c.dns.provider} rc={rc}", actor)
        return {"ok": True, "records": kind, "problems": rc != 0, "lines": lines}

    # ----------------------------------------------------------- GitHub tokens
    # A fine-grained token covers one owner's repositories (an organization's, or a
    # person's own), so a person may need several. Each lives in their own account:
    # ~/.config/tinyguy/github/tokens/<id> (600) and tokens.json (name, GitHub login,
    # repositories it can push to, expiry). An admin can also add a shared token, kept for
    # the whole machine: /etc/tinyguy/github/tokens/<id> (root:dev 640, so every account
    # reads it) and /etc/tinyguy/github/shared.json (root, 600), written by this helper only.
    # repo/<owner>__<repo>.token links to the token a person's copies of that repository use:
    # their own newest token covering it (../tokens/<id>), else the newest shared one covering
    # it (/etc/tinyguy/github/tokens/<id>). git asks bin/git-credential-tinyguy first (it
    # answers from that link), then gh; copies' terminals and Claude get GH_TOKEN from it; a
    # person's first token is also gh's own login (the fallback, and the repo list).
    # $1: a token id, whose file (the person's own) this script reads as them; empty: the
    # token comes on stdin (github_add: the one being added; a shared one). Then the
    # repositories; one line out per repository: <repo> <http code>. Exit 3: no such token file.
    GH_CHECK_SCRIPT = r"""
if [ -n "${1:-}" ]; then tok=$(cat -- "$HOME/.config/tinyguy/github/tokens/$1") || exit 3
else read -r tok; fi
shift
for repo in "$@"; do
  code=$(printf 'header = "Authorization: Basic %s"\n' "$(printf 'x-access-token:%s' "$tok" | base64 -w0)" \
    | curl -s -o /dev/null -w '%{http_code}' --max-time 15 --config - "https://github.com/$repo.git/info/refs?service=git-receive-pack")
  echo "$repo $code"
done
"""

    def _gh_dir(self, u: usr.User) -> Path:
        return self._home(u) / ".config" / "tinyguy" / "github"

    def _gh_meta(self, u: usr.User) -> dict:
        """tokens.json, read as the person; entries whose id isn't a token id are dropped."""
        meta = run_as(u.unix, u_read_json, str(self._gh_dir(u) / "tokens.json"), timeout=30)
        if not isinstance(meta, dict):
            return {}
        return {k: v for k, v in meta.items() if GH_TID_RE.fullmatch(k) and isinstance(v, dict)}

    def _gh_write(self, u: usr.User, rel: str, data: str, mode: int = 0o600) -> None:
        """A file in their ~/.config/tinyguy/github, written as them."""
        run_as(u.unix, u_write, str(self._gh_dir(u) / rel), data, mode, timeout=30)

    # Shared tokens: root's files, outside every home.
    @staticmethod
    def _gs_tokens() -> Path:
        return GITHUB_DIR / "tokens"

    def _gh_shared(self) -> dict:
        """shared.json: id -> {name, login, owner, owner_unix, repos, added, expires, checked}."""
        try:
            d = json.loads((GITHUB_DIR / "shared.json").read_text())
        except (OSError, ValueError):
            return {}
        if not isinstance(d, dict):
            return {}
        return {k: v for k, v in d.items() if GH_TID_RE.fullmatch(k) and isinstance(v, dict)}

    def _gh_save_shared(self, d: dict) -> None:
        self._gh_prepare_dirs()
        f = GITHUB_DIR / "shared.json"
        tmp = f.with_suffix(".tmp")
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        with os.fdopen(fd, "w") as fh:
            fh.write(json.dumps(d, indent=1, sort_keys=True))
        os.replace(tmp, f)

    def _gh_prepare_dirs(self) -> int:
        """/etc/tinyguy/github and its tokens/: root:dev 750 (every account can open them)."""
        gid = grp.getgrnam(DEV_GROUP).gr_gid
        for d in (GITHUB_DIR, self._gs_tokens()):
            d.mkdir(mode=0o750, parents=True, exist_ok=True)
            os.chown(d, 0, gid)
            os.chmod(d, 0o750)
        return gid

    def _gh_write_shared(self, tid: str, token: str) -> None:
        """A shared token's value: root:dev 640, in place at once (a file beside it, renamed)."""
        gid = self._gh_prepare_dirs()
        f = self._gs_tokens() / tid
        tmp = f.with_name(f".{tid}.tmp")
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        with os.fdopen(fd, "w") as fh:
            fh.write(token)
        os.chown(tmp, 0, gid)
        os.chmod(tmp, 0o640)
        os.replace(tmp, f)

    def _gh_shared_value(self, tid: str) -> str:
        if not GH_TID_RE.fullmatch(tid):
            return ""
        try:
            value = (self._gs_tokens() / tid).read_text().strip()
        except OSError:
            return ""
        return value if TOKEN_RE.fullmatch(value) else ""

    def _gh_checker(self, t: dict) -> str:
        """The account a shared token's push check runs in: its owner's, else another admin's
        (both can read it: they are in the dev group). "" when there is none."""
        people = sorted([x for x in self.registry().users if x.status == "active" and account_exists(x.unix)],
                        key=lambda x: (x.unix != t.get("owner_unix"), x.role != "admin"))
        return people[0].unix if people else ""

    @staticmethod
    def gh_choose(meta: dict) -> dict[str, str]:
        """repository -> the token id its copies use: the newest token covering it."""
        out: dict[str, str] = {}
        for tid, t in sorted(meta.items(), key=lambda kv: kv[1].get("added", 0)):
            for repo in t.get("repos", []):
                out[repo] = tid
        return out

    @classmethod
    def gh_pick(cls, meta: dict, shared: dict) -> dict[str, tuple[str, bool]]:
        """repository -> (token id, shared?): the person's own newest token covering it, else
        the newest shared token covering it."""
        out = {r: (tid, True) for r, tid in cls.gh_choose(shared).items()}
        out.update({r: (tid, False) for r, tid in cls.gh_choose(meta).items()})
        return out

    def _gh_relink(self, u: usr.User, meta: dict, shared: dict | None = None) -> None:
        """repo/<owner>__<repo>.token -> ../tokens/<id> (their own) or /etc/tinyguy/github/
        tokens/<id> (shared), made as them."""
        shared = self._gh_shared() if shared is None else shared
        sdir = str(self._gs_tokens())
        want = {f"{r.replace('/', '__')}.token": f"{sdir}/{tid}" if sh else f"../tokens/{tid}"
                for r, (tid, sh) in self.gh_pick(meta, shared).items()
                if REPO_RE.fullmatch(r) and GH_TID_RE.fullmatch(tid)}
        run_as(u.unix, u_relink, str(self._gh_dir(u) / "repo"), want, ["../tokens/", sdir + "/"], timeout=30)
        if not meta and any(t.startswith(sdir + "/") for t in want.values()):
            self._gh_git_setup(u)          # nobody ran github_add for them: git's helper, for the shared links

    def _gh_relink_everyone(self, shared: dict | None = None) -> None:
        """After a shared token changed: every active person's links again."""
        if self.dry_run:
            return
        shared = self._gh_shared() if shared is None else shared
        for u in [x for x in self.registry().users if x.status == "active" and account_exists(x.unix)]:
            try:
                self._gh_relink(u, self._gh_meta(u), shared)
            except (AsUserError, OSError, subprocess.SubprocessError) as e:
                log.warning("GitHub links for %s: %s", u.unix, e)        # the others still get theirs

    GIT_SETUP_SCRIPT = r"""
key=credential.https://github.com
want=$(printf '\n%s\n%s' "$1" '!/usr/bin/gh auth git-credential')
[ "$(git config --global --get-all "$key.helper")" = "$want" ] && [ "$(git config --global "$key.useHttpPath")" = true ] && exit 0
git config --global --unset-all "$key.helper" 2>/dev/null
git config --global --add "$key.helper" ""
git config --global --add "$key.helper" "$1"
git config --global --add "$key.helper" '!/usr/bin/gh auth git-credential'
git config --global "$key.useHttpPath" true
"""

    def _gh_git_setup(self, u: usr.User) -> None:
        """git: Tiny Guy's helper first (the repository's own token), then gh's. Left as it
        is when it is already so."""
        helper = f"!{cfg.REPO_ROOT / 'bin' / 'git-credential-tinyguy'}"
        as_user(u.unix, ["bash", "-c", self.GIT_SETUP_SCRIPT, "x", helper], timeout=20)

    def _gh_is_admin(self, req: dict, u: usr.User) -> bool:
        return req.get("role") == "admin" and u.role == "admin"

    def _gh_admin(self, req: dict, u: usr.User) -> None:
        if not self._gh_is_admin(req, u):
            raise Refused("only an admin can add, share, recheck or remove a shared GitHub token")

    def _gh_identify(self, unix: str, token: str) -> tuple[str, str]:
        """(GitHub login, expiry) of a token, asked of GitHub as that account."""
        r = as_user(unix, ["gh", "api", "-i", "user"], timeout=30, extra_env={"GH_TOKEN": token})
        if r.returncode:
            raise Refused("GitHub didn't accept that token: " + (r.stderr.strip().splitlines() or ["?"])[-1][:200])
        user = expires = ""
        for line in r.stdout.splitlines():
            if line.lower().startswith("github-authentication-token-expiration:"):
                expires = line.split(":", 1)[1].strip()
            if line.strip().startswith("{"):
                try:
                    user = json.loads(r.stdout[r.stdout.index("{"):]).get("login", "")
                except ValueError:
                    pass
                break
        return user, expires

    def github_add(self, u: usr.User, token: str, name: str, shared: bool = False) -> dict:
        c = self.config()
        if not TOKEN_RE.fullmatch(token):
            raise Refused("that isn't a GitHub token (they start with github_pat_)")
        name = (name or "GitHub").strip()[:60]
        report = {"ok": False, "user": "", "repos": {}, "expires": "", "shared": shared}
        if self.dry_run:
            return {**report, "ok": True}
        report["user"], report["expires"] = self._gh_identify(u.unix, token)
        # a shared token: every repository in use (the catalog's and everyone's lists'); their own:
        # the catalog's and their list's
        report["repos"] = self._gh_cover(u, self._repos_in_use(c) if shared else self._known_repos(u, c), token=token)
        covered = [r for r, v in report["repos"].items() if v == "read and write"]
        # A token that covers none of this server's repositories yet is fine: its owner may be
        # about to add their own (Add repository), and it starts covering it then.
        tid = hashlib.sha256(token.encode()).hexdigest()[:12]
        entry = {"name": name, "login": report["user"], "repos": covered, "added": int(time.time()),
                 "expires": report["expires"]}
        if shared:
            gs = self._gh_shared()
            gs[tid] = {**entry, "owner": u.login, "owner_unix": u.unix}
            self._gh_write_shared(tid, token)
            self._gh_save_shared(gs)
            self._gh_relink_everyone(gs)
            meta = self._gh_meta(u)
            audit("github", f"login={u.login} add shared {tid} name={name} github={report['user']} repos={len(covered)}",
                  u.login)
        else:
            meta = self._gh_meta(u)
            first = not meta
            meta[tid] = entry
            self._gh_write(u, f"tokens/{tid}", token)
            self._gh_write(u, "tokens.json", json.dumps(meta, indent=1))
            self._gh_relink(u, meta)
            if first or as_user(u.unix, ["gh", "auth", "status", "--hostname", "github.com"], timeout=20).returncode:
                as_user(u.unix, ["gh", "auth", "login", "--with-token", "--hostname", "github.com"], stdin=token, timeout=60)
            self._gh_git_setup(u)
            audit("github", f"login={u.login} account={u.unix} add {tid} github={report['user']} repos={len(covered)}", u.login)
        report["ok"] = True
        report["uncovered"] = [r for r, v in report["repos"].items() if v != "read and write"
                               and r not in self.gh_pick(meta, self._gh_shared())]
        return report

    def _gh_cover(self, u: usr.User | str, repos: list[str], token: str = "", tid: str = "") -> dict[str, str]:
        """repository -> "read and write" or "no access", for a token (a push check: what
        GitHub would let it do, not what the account could). The token is given (being
        added, or a shared one), or named by id and read from their token file as them."""
        if tid and not GH_TID_RE.fullmatch(tid):
            raise Refused("no such token")
        repos = [r for r in repos if REPO_RE.fullmatch(r)]
        if not repos:
            return {}
        unix = u if isinstance(u, str) else u.unix
        chk = as_user(unix, ["bash", "-c", self.GH_CHECK_SCRIPT, "chk", tid, *repos],
                      stdin=None if tid else token + "\n", timeout=30 + 20 * len(repos))
        if chk.returncode == 3:
            raise Refused("no such token")          # its file is gone or unreadable
        codes = dict(line.split(" ", 1) for line in chk.stdout.splitlines() if " " in line)
        return {r: "read and write" if codes.get(r, "").strip() == "200" else "no access" for r in repos}

    def _gh_cover_shared(self, t: dict, tid: str, repos: list[str]) -> dict[str, str] | None:
        """_gh_cover for a shared token (root reads it, the check runs in an admin's account
        with it on stdin). None: its file is gone, or no account to run the check in."""
        value, unix = self._gh_shared_value(tid), self._gh_checker(t)
        if not value or not unix:
            return None
        return self._gh_cover(unix, repos, token=value)

    def github_recheck(self, u: usr.User, only: str = "") -> dict:
        """Test their tokens (or one) against every repository on the list again: GitHub
        permissions change (a repository granted or taken away, a token expired)."""
        meta = self._gh_meta(u)
        if only and only not in meta:
            raise Refused("no such token")
        repos = self._known_repos(u)
        changes = []
        for tid, t in meta.items():
            if only and tid != only:
                continue
            try:
                got = [r for r, v in self._gh_cover(u, repos, tid=tid).items() if v == "read and write"]
            except Refused:
                continue
            before = set(t.get("repos", []))
            if set(got) != before:
                changes.append({"id": tid, "name": t.get("name", ""), "added": sorted(set(got) - before),
                                "removed": sorted(before - set(got))})
            t["repos"], t["checked"] = got, int(time.time())
        self._gh_write(u, "tokens.json", json.dumps(meta, indent=1))
        self._gh_relink(u, meta)
        if changes:
            audit("github", f"recheck {u.login}: " + "; ".join(f"{c['name']} +{c['added']} -{c['removed']}" for c in changes), u.login)
        return {"ok": True, "changes": changes}

    def github_recheck_shared(self, only: str = "", actor: str = "tinyguy", relink: bool = True) -> dict:
        """The same for the shared tokens (or one); everyone's links again when one changed."""
        gs = self._gh_shared()
        if only and only not in gs:
            raise Refused("no such token")
        repos = self._repos_in_use()
        changes = []
        for tid, t in gs.items():
            if only and tid != only:
                continue
            res = self._gh_cover_shared(t, tid, repos)
            if res is None:
                continue
            got = [r for r, v in res.items() if v == "read and write"]
            before = set(t.get("repos", []))
            if set(got) != before:
                changes.append({"id": tid, "name": t.get("name", ""), "added": sorted(set(got) - before),
                                "removed": sorted(before - set(got)), "shared": True})
            t["repos"], t["checked"] = got, int(time.time())
        if gs:
            self._gh_save_shared(gs)
        if changes:
            if relink:
                self._gh_relink_everyone(gs)
            audit("github", "recheck shared: " + "; ".join(f"{c['name']} +{c['added']} -{c['removed']}" for c in changes),
                  actor)
        return {"ok": True, "changes": changes}

    def op_github_recheck(self, req: dict) -> dict:
        u = self._active(req)
        if req.get("shared"):
            self._gh_admin(req, u)
        if self.dry_run:
            return {"ok": True, "changes": []}
        if req.get("shared"):
            return self.github_recheck_shared(str(req.get("id", "")), actor=u.login)
        return self.github_recheck(u, str(req.get("id", "")))

    def recheck_everyone(self) -> int:
        """The daily recheck (tinyguy-github-recheck.timer): the shared tokens, then everyone's."""
        n = 0
        try:
            n += len(self.github_recheck_shared(relink=False)["changes"])
        except Exception as e:                          # people's own tokens are still checked
            log.warning("recheck shared: %s", e)
        shared = self._gh_shared()
        for u in [x for x in self.registry().users if x.status == "active" and account_exists(x.unix)]:
            try:
                if self._gh_meta(u):
                    r = self.github_recheck(u)          # relinks them, shared tokens included
                    n += len(r["changes"])
                elif shared:
                    self._gh_relink(u, {}, shared)
            except Exception as e:                  # one person's trouble doesn't stop the rest
                log.warning("recheck %s: %s", u.unix, e)
        log.info("GitHub tokens rechecked: %d changed", n)
        return n

    def gh_cover_new_repo_for(self, u: usr.User, repo: str) -> None:
        """A repository just joined <u>'s list: the shared tokens and their own tokens that can
        push to it start covering it (their copies then use the right one)."""
        if self.dry_run:
            return
        shared_changed = False
        try:
            shared_changed = self._gh_cover_new_repo_shared(repo)
        except (AsUserError, OSError, subprocess.SubprocessError, TypeError, AttributeError) as e:
            log.warning("covering %s with the shared tokens: %s", repo, e)
        try:
            self._gh_cover_new_repo_for(u, repo, relink=True)
        except (AsUserError, OSError, subprocess.SubprocessError, TypeError, AttributeError) as e:
            log.warning("covering %s for %s: %s", repo, u.unix, e)
        if shared_changed:
            self._gh_relink_everyone()

    def gh_cover_new_repo(self, repo: str) -> None:
        """A repository just joined the catalog: the shared tokens and every person's tokens
        that can push to it start covering it (their copies then use the right one)."""
        if self.dry_run:
            return
        shared_changed = False
        try:
            shared_changed = self._gh_cover_new_repo_shared(repo)
        except (AsUserError, OSError, subprocess.SubprocessError, TypeError, AttributeError) as e:
            log.warning("covering %s with the shared tokens: %s", repo, e)
        for u in [x for x in self.registry().users if x.status == "active" and account_exists(x.unix)]:
            try:
                self._gh_cover_new_repo_for(u, repo, relink=shared_changed)
            except (AsUserError, OSError, subprocess.SubprocessError, TypeError, AttributeError) as e:
                log.warning("covering %s for %s: %s", repo, u.unix, e)     # the others still get it

    def _gh_cover_new_repo_shared(self, repo: str) -> bool:
        gs = self._gh_shared()
        changed = False
        for tid, t in gs.items():
            if repo in t.get("repos", []):
                continue
            if (self._gh_cover_shared(t, tid, [repo]) or {}).get(repo) == "read and write":
                t.setdefault("repos", []).append(repo)
                changed = True
        if changed:
            self._gh_save_shared(gs)
        return changed

    def _gh_cover_new_repo_for(self, u: usr.User, repo: str, relink: bool = False) -> None:
        meta = self._gh_meta(u)
        changed = False
        for tid, t in meta.items():
            if repo in t.get("repos", []):
                continue
            try:
                covers = self._gh_cover(u, [repo], tid=tid).get(repo) == "read and write"
            except Refused:
                continue
            if covers:
                t.setdefault("repos", []).append(repo)
                changed = True
        if changed:
            self._gh_write(u, "tokens.json", json.dumps(meta, indent=1))
        if changed or relink:
            self._gh_relink(u, meta)

    def op_github(self, req: dict) -> dict:     # the welcome wizard's step
        return self.github_add(self._active(req), str(req.get("token", "")).strip(), "GitHub")

    def op_github_add(self, req: dict) -> dict:
        u = self._active(req)
        shared = bool(req.get("shared"))
        if shared:
            self._gh_admin(req, u)
        return self.github_add(u, str(req.get("token", "")).strip(), str(req.get("name", "")), shared=shared)

    def op_github_list(self, req: dict) -> dict:
        u = self._active(req)
        meta = {} if self.dry_run else self._gh_meta(u)
        if not meta and not self.dry_run:      # from before several tokens: gh's own login becomes the first
            r = as_user(u.unix, ["gh", "auth", "token", "--hostname", "github.com"], timeout=20)
            if r.returncode == 0 and TOKEN_RE.fullmatch(r.stdout.strip()):
                try:
                    self.github_add(u, r.stdout.strip(), "GitHub")
                except Refused:
                    pass
                meta = self._gh_meta(u)
        shared = self._gh_shared()
        admin = self._gh_is_admin(req, u)
        using = self.gh_pick(meta, shared)
        repos = self._known_repos(u)
        names = {**{tid: t.get("name", "") for tid, t in shared.items()}, **{tid: t.get("name", "") for tid, t in meta.items()}}
        keys = ("name", "login", "repos", "added", "expires", "checked")
        return {"ok": True, "admin": admin,
                "tokens": [{"id": tid, **t} for tid, t in sorted(meta.items(), key=lambda kv: kv[1].get("added", 0))],
                "shared": [{"id": tid, **{k: t[k] for k in keys if k in t}, "owner": t.get("owner", ""),
                            "mine": str(t.get("owner", "")).lower() == u.login.lower(),
                            "can_manage": admin, "can_unshare": admin and str(t.get("owner", "")).lower() == u.login.lower()}
                           for tid, t in sorted(shared.items(), key=lambda kv: kv[1].get("added", 0))],
                "repos": [{"repo": r, "using": using.get(r, ("", False))[0], "shared": using.get(r, ("", False))[1],
                           "name": names.get(using.get(r, ("", False))[0], "")} for r in repos]}

    def op_github_remove(self, req: dict) -> dict:
        u = self._active(req)
        tid = str(req.get("id", ""))
        if not GH_TID_RE.fullmatch(tid):
            raise Refused("no such token")
        if req.get("shared"):
            self._gh_admin(req, u)
            if self.dry_run:
                return {"ok": True}
            gs = self._gh_shared()
            if tid not in gs:
                raise Refused("no such token")
            t = gs.pop(tid)
            self._gh_save_shared(gs)
            (self._gs_tokens() / tid).unlink(missing_ok=True)
            self._gh_relink_everyone(gs)          # people fall back to their own token, or to none
            audit("github", f"login={u.login} remove shared {tid} name={t.get('name', '')} owner={t.get('owner', '')}",
                  u.login)
            return {"ok": True}
        meta = self._gh_meta(u) if not self.dry_run else {tid: {}}
        if tid not in meta:
            raise Refused("no such token")
        if not self.dry_run:
            del meta[tid]
            self._gh_write(u, "tokens.json", json.dumps(meta, indent=1))
            run_as(u.unix, u_unlink, str(self._gh_dir(u) / "tokens" / tid), timeout=30)
            self._gh_relink(u, meta)
        audit("github", f"login={u.login} remove {tid}", u.login)
        return {"ok": True}

    def op_github_share(self, req: dict) -> dict:
        """An admin's own token becomes shared (shared: true), or a shared token they own
        becomes theirs only again (shared: false). The value moves; its id, name and
        repositories stay."""
        u = self._active(req)
        self._gh_admin(req, u)
        tid = str(req.get("id", ""))
        if not GH_TID_RE.fullmatch(tid):
            raise Refused("no such token")
        share = bool(req.get("shared"))
        if self.dry_run:
            return {"ok": True, "shared": share}
        gs = self._gh_shared()
        meta = self._gh_meta(u)
        if share:
            if tid not in meta:
                raise Refused("no such token of yours")
            value = (run_as(u.unix, u_read_text, str(self._gh_dir(u) / "tokens" / tid), timeout=30) or "").strip()
            if not TOKEN_RE.fullmatch(value):
                raise Refused("that token's file is missing: remove it and add it again")
            gs[tid] = {**meta.pop(tid), "owner": u.login, "owner_unix": u.unix}
            self._gh_write_shared(tid, value)
            self._gh_save_shared(gs)
            self._gh_write(u, "tokens.json", json.dumps(meta, indent=1))
            run_as(u.unix, u_unlink, str(self._gh_dir(u) / "tokens" / tid), timeout=30)
        else:
            t = gs.get(tid)
            if t is None or str(t.get("owner", "")).lower() != u.login.lower():
                raise Refused("only the admin who owns a shared token can make it theirs only")
            value = self._gh_shared_value(tid)
            if not value:
                raise Refused("that token's file is missing: remove it and add it again")
            gs.pop(tid)
            first = not meta
            meta[tid] = {k: v for k, v in t.items() if k not in ("owner", "owner_unix")}
            self._gh_write(u, f"tokens/{tid}", value)
            self._gh_write(u, "tokens.json", json.dumps(meta, indent=1))
            self._gh_save_shared(gs)
            (self._gs_tokens() / tid).unlink(missing_ok=True)
            if first or as_user(u.unix, ["gh", "auth", "status", "--hostname", "github.com"], timeout=20).returncode:
                as_user(u.unix, ["gh", "auth", "login", "--with-token", "--hostname", "github.com"], stdin=value, timeout=60)
            self._gh_git_setup(u)
        self._gh_relink_everyone(gs)
        audit("github", f"login={u.login} {'share' if share else 'unshare'} {tid} name={(gs.get(tid) or meta.get(tid) or {}).get('name', '')}",
              u.login)
        return {"ok": True, "shared": share}

    # ----------------------------------------------------------- projects
    def _gh_ready(self, u: usr.User, repo: str = "") -> dict:
        """Can this person reach GitHub (for repo, when one is named)? {"GH_TOKEN": ...}: with
        the token their link for repo points at (repo/<owner>__<name>.token, _gh_relink: their
        own newest token covering it, else the newest shared one), so someone with no gh login
        of their own can clone a copy given to them; {}: with gh's own login. Refused: neither."""
        if self.dry_run:
            return {}
        if repo:
            pick = {r.lower(): v for r, v in self.gh_pick(self._gh_meta(u), self._gh_shared()).items()}
            tid, shared = pick.get(repo.lower(), ("", False))
            if tid:
                value = self._gh_shared_value(tid) if shared else \
                    (run_as(u.unix, u_read_text, str(self._gh_dir(u) / "tokens" / tid), timeout=30) or "").strip()
                if TOKEN_RE.fullmatch(value):
                    return {"GH_TOKEN": value}
        r = as_user(u.unix, ["gh", "auth", "status", "--hostname", "github.com"], timeout=20)
        if r.returncode:
            raise Refused("your GitHub token isn't set up yet: Settings → GitHub tokens")
        return {}

    # Which repositories the person's token was *given*. GitHub has no API for a
    # fine-grained token's own repository list, and user/repos also returns every
    # public repository (any token can read those). So: a private repository is
    # listed only if the token was granted it; a public one only if GitHub accepts a
    # push from this token (git's receive-pack check: 200 when granted with write,
    # 403 otherwise). The dashboard shows the private ones at once and checks the
    # public ones one by one (repo_check), so the list fills in as answers arrive.
    # The token stays inside their account: curl gets it on stdin, never in argv.
    LIST_SCRIPT = r"""
gh api --paginate 'user/repos?per_page=100&sort=pushed' \
  --jq '.[] | [.full_name, (.private|tostring), ((.description // "") | gsub("[\t\n]"; " "))] | @tsv'
"""
    PUSH_CHECK_SCRIPT = r"""
tok=$(gh auth token 2>/dev/null) || exit 3
printf 'header = "Authorization: Basic %s"\n' "$(printf 'x-access-token:%s' "$tok" | base64 -w0)" \
  | curl -s -o /dev/null -w '%{http_code}' --max-time 15 --config - "https://github.com/$1.git/info/refs?service=git-receive-pack"
"""

    def _repo_list(self, u: usr.User) -> list[dict]:
        if self.dry_run:
            rows = [["example-org/web", "true", "Example web app"], ["someone/public-thing", "false", ""]]
        else:
            r = as_user(u.unix, ["bash", "-c", self.LIST_SCRIPT], timeout=60)
            if r.returncode:
                raise Refused("GitHub didn't list your repositories: "
                              + (r.stderr.strip().splitlines() or ["?"])[-1][:200])
            rows = [line.split("\t") for line in r.stdout.splitlines() if line.strip()]
        return [{"repo": x[0], "private": x[1] == "true", "description": x[2] if len(x) > 2 else ""}
                for x in rows if len(x) >= 2 and REPO_RE.fullmatch(x[0])]

    def push_granted(self, u: usr.User, repo: str) -> bool:
        if self.dry_run:
            return False
        r = as_user(u.unix, ["bash", "-c", self.PUSH_CHECK_SCRIPT, "check", repo], timeout=30)
        if r.returncode == 3:
            raise Refused("your GitHub token isn't set up yet: Settings → GitHub tokens")
        return r.stdout.strip() == "200"

    def op_repos(self, req: dict) -> dict:
        """{granted: private repos (given to the token), check: public ones to repo_check}."""
        u = self._active(req)
        self._gh_ready(u)
        have: dict[str, list[str]] = {}
        for p in self._list(u).copies:
            have.setdefault(p.repo.lower(), []).append(p.name)
        granted, check = [], []
        for r in sorted(self._repo_list(u), key=lambda r: r["repo"].lower()):
            r["on_list"] = have.get(r["repo"].lower(), [])
            (granted if r["private"] else check).append(r)
        return {"ok": True, "repos": granted, "check": check}

    def op_repo_check(self, req: dict) -> dict:
        u = self._active(req)
        repo = str(req.get("repo", ""))
        if not REPO_RE.fullmatch(repo):
            raise Refused("not a repository name")
        return {"ok": True, "repo": repo, "granted": self.push_granted(u, repo)}

    @staticmethod
    def default_name(repo: str, branch: str) -> str:
        """web on its default branch; web-feature-checkout for feature/checkout."""
        base = repo.split("/")[1]
        if branch:
            base += "-" + re.sub(r"[^A-Za-z0-9._-]+", "-", branch).strip("-.")
        return base[:63].rstrip("-.") or "project"

    # All branches (paged), sorted here by their last commit: GitHub's own ordering
    # (TAG_COMMIT_DATE) doesn't apply to branches.
    BRANCHES_QUERY = """
query($owner: String!, $name: String!, $endCursor: String) {
  repository(owner: $owner, name: $name) {
    defaultBranchRef { name }
    refs(refPrefix: "refs/heads/", first: 100, after: $endCursor) {
      pageInfo { hasNextPage endCursor }
      nodes { name target { ... on Commit { committedDate author { name } } } }
    }
  }
}"""

    def op_branches(self, req: dict) -> dict:
        u = self._active(req)
        repo = str(req.get("repo", ""))
        if not REPO_RE.fullmatch(repo):
            raise Refused("not a repository name")
        env = self._gh_ready(u, repo)
        owner, name = repo.split("/")
        if self.dry_run:
            data = {"defaultBranchRef": {"name": "main"}, "refs": {"nodes": [
                {"name": "main", "target": {"committedDate": "2026-12-01T10:00:00Z", "author": {"name": "Alice"}}}]}}
        else:
            r = as_user(u.unix, ["gh", "api", "graphql", "--paginate", "-f", f"query={self.BRANCHES_QUERY}",
                                 "-f", f"owner={owner}", "-f", f"name={name}",
                                 "--jq", ".data.repository | {defaultBranchRef, nodes: .refs.nodes}"], timeout=60,
                        extra_env=env)
            if r.returncode:
                raise Refused("GitHub didn't list the branches: " + (r.stderr.strip().splitlines() or ["?"])[-1][:200])
            data = {"refs": {"nodes": []}}
            for line in r.stdout.splitlines():          # one JSON object per page
                if line.strip():
                    page = json.loads(line)
                    data["defaultBranchRef"] = page.get("defaultBranchRef")
                    data["refs"]["nodes"] += page.get("nodes") or []
        default = ((data.get("defaultBranchRef") or {}).get("name")) or ""
        used = {}
        for p in self._list(u).copies_of(repo):
            used[p.branch or default] = p.name
        out = []
        for n in (data.get("refs") or {}).get("nodes") or []:
            t = n.get("target") or {}
            out.append({"name": n.get("name", ""), "date": t.get("committedDate", ""),
                        "author": ((t.get("author") or {}).get("name")) or "",
                        "default": n.get("name") == default, "project": used.get(n.get("name"), "")})
        out.sort(key=lambda b: b["date"], reverse=True)     # ISO 8601 sorts as text
        return {"ok": True, "repo": repo, "default": default, "branches": out}

    # A repository's own spelling, when their GitHub access can read it: their gh login first,
    # then each of their own tokens (the token stays in their account: it is read there, and
    # given to gh in its environment).
    READ_SCRIPT = r"""
repo=$1
out=$(gh api "repos/$repo" --jq .full_name 2>/dev/null) && [ -n "$out" ] && { echo "$out"; exit 0; }
for f in "$HOME"/.config/tinyguy/github/tokens/*; do
  [ -f "$f" ] && [ ! -L "$f" ] || continue
  out=$(GH_TOKEN=$(cat -- "$f") gh api "repos/$repo" --jq .full_name 2>/dev/null) && [ -n "$out" ] && { echo "$out"; exit 0; }
done
exit 1
"""

    def gh_read(self, u: usr.User, repo: str) -> str:
        """<repo> as GitHub spells it, when <u>'s own GitHub access (their gh login or one of
        their tokens) can read it; Refused otherwise."""
        if self.dry_run:
            return repo
        r = as_user(u.unix, ["bash", "-c", self.READ_SCRIPT, "read", repo], timeout=90)
        name = r.stdout.strip()
        if r.returncode or not REPO_RE.fullmatch(name) or name.lower() != repo.lower():
            raise Refused(f"your GitHub access can't read {repo} (or it doesn't exist): "
                          "Settings → GitHub tokens")
        return name

    @staticmethod
    def repo_from(text: str) -> str:
        """owner/name from what someone typed: owner/name, or a GitHub address
        (https://github.com/owner/name, with .git or a path after it; github.com/owner/name;
        git@github.com:owner/name.git). "" when it is none of those."""
        t = str(text or "").strip()
        if REPO_RE.fullmatch(t):
            return t
        m = re.fullmatch(r"(?:https?://)?(?:www\.)?github\.com/([A-Za-z0-9-]{1,39})/([A-Za-z0-9._-]{1,100}?)(?:\.git)?/?"
                         r"(?:[/?#].*)?|git@github\.com:([A-Za-z0-9-]{1,39})/([A-Za-z0-9._-]{1,100}?)(?:\.git)?", t)
        if not m:
            return ""
        owner, name = (m.group(1), m.group(2)) if m.group(1) else (m.group(3), m.group(4))
        repo = f"{owner}/{name}"
        return repo if REPO_RE.fullmatch(repo) and name not in (".", "..") else ""

    # ----------------------------------------------------------- the catalog (admins keep it)
    def _catalog_public(self, e: cfg.CatalogEntry, lst: lists.PersonalList | None = None) -> dict:
        out = {"repo": e.repo, "label": e.label, "branch": e.branch, "added_by": e.added_by, "added": e.added,
               "read_only": e.read_only}
        if lst is not None:
            out["on_list"] = [p.name for p in lst.copies_of(e.repo)]
        if e.removed:
            out.update(removed_at=e.removed_at, removed_by=e.removed_by)
        return out

    def op_catalog(self, req: dict) -> dict:
        """The catalog, for Add repository: the entries not removed, each with the names of
        the person's copies of it."""
        u = self._active(req)
        c = self.config()
        lst = self._list(u)
        entries = sorted((e for e in c.catalog if not e.removed), key=lambda e: e.repo.lower())
        return {"ok": True, "entries": [self._catalog_public(e, lst) for e in entries],
                "groups": [{"name": g.name, "label": g.label, "repos": list(g.repos)} for g in c.catalog_groups]}

    def op_catalog_admin(self, req: dict) -> dict:
        """Settings → Catalog: every entry, removed ones too, and the catalog groups (each
        repository with its label, and whether it was removed from the catalog)."""
        self._admin(req)
        c = self.config()
        return {"ok": True, "entries": [self._catalog_public(e) for e in sorted(c.catalog, key=lambda e: e.repo.lower())],
                "groups": [self._catalog_group_public(g, c) for g in sorted(c.catalog_groups, key=lambda g: g.label.lower())]}

    def _catalog_admin(self, req: dict) -> usr.User:
        """The admin asking (on the user list, as an admin, with an account)."""
        actor = self._admin(req)
        u = self.registry().by_login(actor)
        if u is None or u.status != "active" or not u.is_admin:
            raise Refused("admins only")
        return u

    def _write_catalog(self, e: cfg.CatalogEntry) -> None:
        cfg.write_file(cfg.catalog_file(e.repo, self.catalog_d), cfg.catalog_toml(e))

    @staticmethod
    def _clean_branch(value) -> str:
        branch = str(value or "").strip()
        if branch and not cfg.BRANCH_RE.fullmatch(branch):
            raise Refused(f"{branch!r} isn't a git branch name")
        return branch

    def op_catalog_add(self, req: dict) -> dict:
        """A repository into the catalog, when the admin's own GitHub access reads it; then
        everyone's GitHub tokens (and the shared ones) that reach it start covering it. A
        removed one comes back."""
        u = self._catalog_admin(req)
        repo = self.repo_from(req.get("repo", ""))
        if not repo:
            raise Refused("give a repository: owner/name, or its GitHub address")
        branch = self._clean_branch(req.get("branch"))
        c = self.config()
        old = c.catalog_entry(repo, include_removed=True)
        if old is not None and not old.removed:
            raise Refused(f"{old.repo} is in the catalog already")
        if old is not None and old.read_only:
            raise Refused(f"{old.repo} is in {old.source}; change it there")
        repo = self.gh_read(u, repo)
        label = clean_label(req.get("label", "")) or (old.label if old else repo.split("/")[1])
        if not NAME_RE.fullmatch(label):
            raise Refused("the label is one line, up to 80 characters")
        e = cfg.CatalogEntry(repo, label, branch, u.login, added=int(time.time()))
        self._write_catalog(e)
        audit("catalog-add", f"repo={repo} branch={branch or '(default)'}", u.login)
        self.gh_cover_new_repo(repo)
        return {"ok": True, "entry": self._catalog_public(e)}

    def _catalog_entry(self, c: cfg.Config, repo: str) -> cfg.CatalogEntry:
        e = c.catalog_entry(str(repo or ""), include_removed=True)
        if e is None:
            raise Refused(f"{repo} isn't in the catalog")
        if e.read_only:
            raise Refused(f"{e.repo} is in {e.source}; change it there")
        return e

    def op_catalog_update(self, req: dict) -> dict:
        u = self._catalog_admin(req)
        e = self._catalog_entry(self.config(), req.get("repo", ""))
        label = clean_label(req["label"]) if "label" in req else e.label
        if not label or not NAME_RE.fullmatch(label):
            raise Refused("the label is one line, up to 80 characters")
        branch = self._clean_branch(req["branch"]) if "branch" in req else e.branch
        e = dataclasses.replace(e, label=label, branch=branch)
        self._write_catalog(e)
        audit("catalog-update", f"repo={e.repo} label={label!r} branch={branch or '(default)'}", u.login)
        return {"ok": True, "entry": self._catalog_public(e)}

    def op_catalog_remove(self, req: dict) -> dict:
        """A tombstone: the file stays, marked removed (when, by whom). Nobody can add it from
        the catalog; the copies people have, their option values and the Doppler and GitHub
        tokens applied to it stay."""
        u = self._catalog_admin(req)
        e = self._catalog_entry(self.config(), req.get("repo", ""))
        if e.removed:
            return {"ok": True, "entry": self._catalog_public(e)}
        e = dataclasses.replace(e, removed_at=int(time.time()), removed_by=u.login)
        self._write_catalog(e)
        audit("catalog-remove", f"repo={e.repo}", u.login)
        return {"ok": True, "entry": self._catalog_public(e)}

    # ----------------------------------------------------------- catalog groups (admins keep them)
    # catalog-groups.d/<name>.toml: several catalog entries worked on together. Give… on one
    # puts a copy of each entry on a person's list, with a group of their own holding those
    # copies ("catalog": <name>); from then on that group is theirs, and changing or removing
    # the catalog group changes nobody's.
    @staticmethod
    def _catalog_group_public(g: cfg.CatalogGroup, c: cfg.Config) -> dict:
        return {"name": g.name, "label": g.label, "added_by": g.added_by,
                "read_only": not g.source.startswith("catalog-groups.d/"),
                "repos": [{"repo": r, "label": e.label if e else r.split("/")[1], "removed": e is None}
                          for r in g.repos for e in [c.catalog_entry(r)]]}

    def _catalog_group(self, c: cfg.Config, name: str) -> cfg.CatalogGroup:
        g = c.catalog_group(str(name or ""))
        if g is None:
            raise Refused(f"no catalog group called {name}")
        if not g.source.startswith("catalog-groups.d/"):
            raise Refused(f"{g.label} is in {g.source}; change it there")
        return g

    @staticmethod
    def _group_repos(c: cfg.Config, repos, least: int) -> tuple[str, ...]:
        """The catalog's spelling of each repository asked for (each once); Refused unless
        each is a catalog entry not removed, and there are <least> or more."""
        if not isinstance(repos, list):
            raise Refused("repos must be a list of catalog repositories")
        out: dict[str, str] = {}
        for r in repos:
            e = c.catalog_entry(str(r))
            if e is None:
                raise Refused(f"{r} isn't in the catalog")
            out.setdefault(e.repo.lower(), e.repo)
        if len(out) < least:
            raise Refused("a group needs two or more repositories from the catalog" if least > 1
                          else "a group keeps at least one repository: use Remove instead")
        return tuple(out.values())

    def _write_catalog_group(self, g: cfg.CatalogGroup) -> None:
        cfg.write_file(cfg.catalog_group_file(g.name, self.catalog_groups_d), cfg.catalog_group_toml(g))

    def op_catalog_group_create(self, req: dict) -> dict:
        u = self._catalog_admin(req)
        c = self.config()
        label = clean_label(req.get("label", ""))
        if not label or not NAME_RE.fullmatch(label):
            raise Refused("give the group a label: one line, up to 80 characters")
        repos = self._group_repos(c, req.get("repos"), 2)
        base = self.group_slug(label)
        taken = {g.name for g in c.catalog_groups}
        name = next(n for n in [base] + [f"{base}-{i}" for i in range(2, 1000)]
                    if n not in taken and not cfg.catalog_group_file(n, self.catalog_groups_d).exists())
        g = cfg.CatalogGroup(name, label, repos, u.login, f"catalog-groups.d/{name}.toml")
        self._write_catalog_group(g)
        audit("catalog-group", f"create {name} label={label!r} repos={list(repos)}", u.login)
        return {"ok": True, "group": self._catalog_group_public(g, c)}

    def op_catalog_group_update(self, req: dict) -> dict:
        """Its label, or its repositories. The groups people were given from it stay as they are."""
        u = self._catalog_admin(req)
        c = self.config()
        g = self._catalog_group(c, req.get("name", ""))
        label = clean_label(req["label"]) if "label" in req else g.label
        if not label or not NAME_RE.fullmatch(label):
            raise Refused("the label is one line, up to 80 characters")
        repos = self._group_repos(c, req["repos"], 1) if "repos" in req else g.repos
        g = dataclasses.replace(g, label=label, repos=repos)
        self._write_catalog_group(g)
        audit("catalog-group", f"update {g.name} label={label!r} repos={list(repos)}", u.login)
        return {"ok": True, "group": self._catalog_group_public(g, c)}

    def op_catalog_group_remove(self, req: dict) -> dict:
        """Its file deleted. The groups people were given from it stay as they are."""
        u = self._catalog_admin(req)
        g = self._catalog_group(self.config(), req.get("name", ""))
        cfg.catalog_group_file(g.name, self.catalog_groups_d).unlink(missing_ok=True)
        audit("catalog-group", f"remove {g.name}", u.login)
        return {"ok": True}

    # ----------------------------------------------------------- Give… (admins)
    def _give_what(self, c: cfg.Config, req: dict) -> tuple[list[cfg.CatalogEntry], cfg.CatalogGroup | None]:
        """The catalog entries a give is about (one, or a group's that aren't removed) and the
        group, if it is one."""
        if req.get("group"):
            g = c.catalog_group(str(req["group"]))
            if g is None:
                raise Refused(f"no catalog group called {req['group']}")
            entries = [e for e in (c.catalog_entry(r) for r in g.repos) if e is not None]
            if not entries:
                raise Refused(f"every repository of {g.label} was removed from the catalog")
            return entries, g
        e = c.catalog_entry(str(req.get("repo", "") or ""))
        if e is None:
            raise Refused(f"{req.get('repo', '')} isn't in the catalog")
        return [e], None

    def _people(self) -> list[usr.User]:
        """The active people with an account, in user-list order."""
        return [x for x in self.registry().users if x.status == "active" and account_exists(x.unix)]

    def op_give_people(self, req: dict) -> dict:
        """Give…'s dialog: the active people, each with the repositories of it their list has
        a copy of already."""
        self._catalog_admin(req)
        entries, _ = self._give_what(self.config(), req)
        out = []
        for x in self._people():
            try:
                lst = self._list(x)
            except Refused:
                lst = lists.PersonalList(x.unix)
            have = [e.repo for e in entries if lst.copies_of(e.repo)]
            out.append({"login": x.login, "name": x.name, "unix": x.unix, "has": have, "has_all": len(have) == len(entries)})
        return {"ok": True, "repos": [e.repo for e in entries], "people": out}

    def op_give(self, req: dict) -> dict:
        """A copy of a catalog entry (or of each entry of a catalog group not removed) on each
        person's list, with origin given:<admin>, a name of its own on their list, and for a
        group, a group of their own holding the copies (its "catalog": the group's name); then
        each copy is cloned for them. A repository the person's list has a copy of already is
        skipped for them. Without GitHub access for it the copy stays on their list and its
        card shows the clone's failure. One result per person."""
        admin = self._catalog_admin(req)
        c = self.config()
        entries, g = self._give_what(c, req)
        asked = req.get("people")
        if not isinstance(asked, list) or not asked:
            raise Refused("pick one or more people")
        reg = self.registry()
        results = []
        for login in dict.fromkeys(str(x).lower() for x in asked):
            u = reg.by_login(login)
            if u is None or u.status != "active" or not account_exists(u.unix):
                results.append({"login": login, "ok": False, "error": "not an active person here"})
                continue
            try:
                results.append(self._give_one(admin, u, entries, g))
            except (Refused, lists.ListError) as e:      # their list doesn't load: the others still get it
                results.append({"login": u.login, "ok": False, "error": str(e)})
        return {"ok": True, "results": results}

    def _give_one(self, admin: usr.User, u: usr.User, entries: list[cfg.CatalogEntry],
                  g: cfg.CatalogGroup | None) -> dict:
        now = int(time.time())
        added: list[cfg.Project] = []
        skipped: list[str] = []
        group = ""
        with self._changing_list(u) as box:
            lst = box[0]
            for e in entries:
                if lst.copies_of(e.repo):
                    skipped.append(e.repo)
                    continue
                base = self.default_name(e.repo, "")
                p = cfg.Project(lists.free_name(lst, base, self._on_disk(u, base)), e.repo, e.label,
                                branch=e.branch, origin=f"given:{admin.login}", added=now)
                lst = lst.with_copy(p)
                added.append(p)
            if g is not None and added:
                slug = self.group_slug(g.name)
                group = lists.free_name(lst, slug, self._on_disk(u, slug))
                lst = lst.with_group(cfg.Workspace(group, g.label, added, catalog=g.name))
            box[0] = lst
        what = f"group={g.name}" if g is not None else f"repo={entries[0].repo}"
        audit("give", f"{what} to={u.login} account={u.unix} copies={[p.name for p in added]} "
                      f"group={group or '-'} skipped={skipped}", admin.login)
        out = {"login": u.login, "ok": True, "added": [p.name for p in added], "skipped": skipped, "group": group,
               "notes": []}
        for p in added:
            self.gh_cover_new_repo_for(u, p.repo)
            try:
                self.start_clone(u, p, need_gh=False)
            except Refused as e:                 # the copy stays on their list: Get my copy tries again
                out["notes"].append(f"{p.name}: {e}")
        return out

    # ----------------------------------------------------------- a person's list
    def op_project_add(self, req: dict) -> dict:
        """A copy on their list (lib/tinyguy/lists.py), cloned by the page right after:
        from "catalog" (an entry not removed), "github" (owner/name or a GitHub address their
        own GitHub access reads; only they see it) or "list" (New copy of a repository on
        their list: from an entry still in the catalog with no check, else through their own
        GitHub access). The name: given, else made from the repository and branch."""
        u = self._active(req)
        source = str(req.get("from", "") or "catalog")
        if source not in ("catalog", "github", "list"):
            raise Refused("from must be catalog, github or list")
        repo = self.repo_from(req.get("repo", ""))
        if not repo:
            raise Refused("pick a repository (owner/name, or its GitHub address)")
        branch = self._clean_branch(req.get("branch"))
        c = self.config()
        entry = c.catalog_entry(repo)
        mine = self._list(u).copies_of(repo)
        if source == "catalog":
            if entry is None:
                raise Refused(f"{repo} was removed from the catalog" if c.catalog_entry(repo, True)
                              else f"{repo} isn't in the catalog")
            repo, branch = entry.repo, branch or entry.branch
        elif source == "list":
            if not mine:
                raise Refused(f"{repo} isn't on your list")
            repo = entry.repo if entry else self.gh_read(u, mine[0].repo)
        else:
            repo = self.gh_read(u, repo)
        short = repo.split("/")[1]
        label = clean_label(req.get("label", "") or "")
        if not label:
            base = entry.label if entry else short
            label = f"{base} ({branch})" if branch and branch != (entry.branch if entry else "") else base
        if not NAME_RE.fullmatch(label):
            raise Refused("the label is one line, up to 80 characters")
        asked = str(req.get("name", "") or "").strip()
        if asked and not cfg.NAME_RE.fullmatch(asked):
            raise Refused("the name may use letters, digits, '.', '_' and '-'")
        with self._changing_list(u) as box:
            lst = box[0]
            if asked:
                if asked in lst.names:
                    raise Refused(f"there is already a copy or group called {asked} on your list")
                if self._on_disk(u, asked) & {asked}:
                    raise Refused(f"you already have ~/projects/{asked}: pick another name")
                name = asked
            else:                       # the catalog entry's own branch isn't part of the name
                base = self.default_name(repo, "" if entry and branch == entry.branch else branch)
                name = lists.free_name(lst, base, self._on_disk(u, base))
            box[0] = lst.with_copy(cfg.Project(name, repo, label, branch=branch, origin=source, added=int(time.time())))
        audit("project-add", f"name={name} repo={repo} branch={branch or '(default)'} from={source} account={u.unix}",
              u.login)
        self.gh_cover_new_repo_for(u, repo)
        return {"ok": True, "name": name, "repo": repo, "branch": branch, "label": label}

    def op_project_remove(self, req: dict) -> dict:
        """Off their list: only a copy they haven't cloned (no ~/projects/<name>), that isn't
        cloning and isn't in a group."""
        u = self._active(req)
        name = str(req.get("name", ""))
        with self._changing_list(u) as box:
            lst = box[0]
            if not any(p.name == name for p in lst.copies):
                raise Refused(f"you have no copy called {name} on your list")
            if lst.workspace_of(name) is not None:
                raise Refused(f"{name} is in a group; take it out there first")
            if not self.dry_run:
                if self._kinds(u, [self._home(u) / "projects" / name])[0]:
                    raise Refused(f"you have ~/projects/{name}: a cloned copy stays on your list")
                if subprocess.run(["systemctl", "is-active", "-q", self.clone_unit(u.unix, name)],
                                  check=False, timeout=10).returncode == 0:
                    raise Refused(f"{name} is being cloned")
            box[0] = lst.without_copy(name)
        audit("project-remove", f"name={name} account={u.unix}", u.login)
        return {"ok": True}

    COPY_SCRIPT = r"""
for n in "$@"; do
  d="$HOME/projects/$n"
  if [ ! -d "$d/.git" ] && [ -f "$d/.claude/settings.json" ]; then   # a workspace folder
    s="claude-$(printf %s "$n" | tr '.:' '__')"
    if [ ! -f "$HOME/.config/tinyguy/rc/$n" ]; then r=off
    elif tmux has-session -t "=$s" 2>/dev/null; then r=active
    else r=inactive; fi
    printf '%s\tw\t\t\t\t%s\tinactive\n' "$n" "$r"
  elif [ -d "$d/.git" ]; then
    b=$(git -C "$d" branch --show-current 2>/dev/null)
    [ -n "$b" ] || b=$(git -C "$d" rev-parse --short HEAD 2>/dev/null)
    c=$(git -C "$d" status --porcelain 2>/dev/null | wc -l)
    l=$(git -C "$d" log -1 --format='%h %s · %cr' 2>/dev/null | tr '\t' ' ')
    s="claude-$(printf %s "$n" | tr '.:' '__')"
    if [ ! -f "$HOME/.config/tinyguy/rc/$n" ]; then r=off
    elif tmux has-session -t "=$s" 2>/dev/null; then r=active
    else r=inactive; fi
    v=$(systemctl --user is-active "tinyguy-serve@$n.service" 2>/dev/null); v=${v:-inactive}
    printf '%s\t1\t%s\t%s\t%s\t%s\t%s\n' "$n" "$b" "$c" "$l" "$r" "$v"
  else
    printf '%s\t0\t\t\t\t\n' "$n"
  fi
done
"""

    def op_copies(self, req: dict) -> dict:
        u = self._active(req)
        c = self.config()
        lst = self._list(u, c)
        names = [p.name for p in lst.copies]
        out = {n: {"exists": False} for n in names}
        wss = {w.name: w for w in lst.groups}
        for w in wss.values():      # a workspace: its folder (made on first use), and its Claude
            out[w.name] = {"exists": False, "workspace": True, "members": [m.name for m in w.members], "rc": "off"}
        if names and not self.dry_run:
            r = as_user(u.unix, ["bash", "-c", self.COPY_SCRIPT, "copies", *names, *wss], timeout=30)
            for line in r.stdout.splitlines():
                x = line.split("\t")
                if len(x) >= 6 and x[0] in wss and x[1] == "w":
                    out[x[0]].update(exists=True, rc=x[5])
                    continue
                if len(x) >= 5 and x[0] in out and x[1] == "1":
                    out[x[0]] = {"exists": True, "ref": x[2], "changed": int(x[3] or 0), "commit": x[4],
                                 "rc": x[5] if len(x) > 5 else "off", "serve": x[6] if len(x) > 6 else "inactive"}
            db = self._serve_db()
            uid = pwd.getpwnam(u.unix).pw_uid
            repo_of = {p.name: p.repo for p in lst.copies}
            have: dict[str, set] = {}
            # what's in their home (serve recipes, clone logs), read as them
            facts = run_as(u.unix, u_copies, str(self._home(u)), list(out), timeout=60)
            for n, cp in out.items():
                label = next((k for k, s in db["sites"].items() if s["unix"] == u.unix and s["copy"] == n), None)
                if label:
                    cp["site"] = f"https://{label}.{c.domain}"
                    cp["ports"] = [db["sites"][label]["port"] + i for i in range(srv.PORTS_PER_COPY)]   # PORT, PORT_1, …
                if cp.get("exists") and cp.get("serve") in ("failed", "activating"):
                    cp["serve_note"] = self._serve_note(u, n)
                rcp = (facts.get(n) or {}).get("recipe")
                if cp.get("exists") and rcp and rcp.get("secrets") and n in repo_of:
                    repo = repo_of[n]
                    if repo not in have:
                        have[repo] = set(self.secret_values(u.unix, repo))
                    supplied = have[repo] | set(rcp.get("doppler_secrets") or [])
                    missing = [k for k in rcp["secrets"] if k not in supplied]
                    if missing:
                        cp["missing_secrets"] = missing
                if cp.get("exists") and rcp:
                    cp["serve_kind"], cp["migrate"], cp["reset"] = rcp["kind"], rcp["migrate"], rcp.get("reset", "")
                    cp["links"], cp["health_path"] = rcp["links"], rcp["health"]
                    if (facts.get(n) or {}).get("checks"):
                        cp["checks"] = facts[n]["checks"]
                    if label and cp.get("serve") == "active":
                        port = db["sites"][label]["port"]
                        others = sorted(set(port_listeners(port)) - {uid})
                        if others:          # someone else's program answers on this copy's port
                            cp["health"] = "taken"
                            cp["serve_note"] = (f"another account (uid {', '.join(map(str, others))}) is listening on "
                                                f"this copy's port {port}, and the site's address shows what it serves. "
                                                "Tell an admin; stop and start the site once that program is gone")
                        else:
                            cp["health"] = site_health(port, rcp["health"])
                log_tail = (facts.get(n) or {}).get("clone_log")
                if log_tail is not None:     # a clone in progress (or one that just finished / failed)
                    st = self.clone_state(u, n, log_tail)
                    if st:
                        cp["clone"] = st
            self._error_counts(u, out, facts)
            if any(cp.get("rc", "off") != "off" for cp in out.values()):
                self._rc_names_into(u, lst, c, out)
        return {"ok": True, "account": u.unix, "copies": out, "claude": self.claude_ready(u),
                "access": self.gh_access(u)}

    def _rc_names_into(self, u: usr.User, lst: lists.PersonalList, c: cfg.Config, out: dict) -> None:
        """Each copy's or group's entry with Remote Control on: "rc_name", the name its session
        has (the running one's, else the one it starts with), and "rc_name_next" while the
        running session still has another one. Running sessions are renamed here when it is safe
        (remotecontrol.u_sync, as the person). A failure leaves the entries without names."""
        try:
            sync = self._rc_sync(u, lst, c, rename=True)
        except Exception as e:      # noqa: BLE001 - the copies are shown without the names
            log.warning("Remote Control names for %s: %s", u.unix, e)
            return
        for n, s in sync.items():
            cp = out.get(n)
            if cp is None or not isinstance(s, dict) or not s.get("on") or not s.get("want"):
                continue
            cp["rc_name"] = s.get("now") or s["want"]
            if s.get("pending") or (s.get("now") and s["now"] != s["want"]):
                cp["rc_name_next"] = s["want"]

    def _error_counts(self, u: usr.User, out: dict, facts: dict) -> None:
        """Each running (or failed) copy whose repository declares [errors]: how many errors
        since it last started (cp["errors"]), read as the person (serve.error_count)."""
        declared = [n for n, cp in out.items() if cp.get("exists") and ((facts.get(n) or {}).get("recipe") or {}).get("errors")]
        for n in declared:
            out[n]["errors_declared"] = True
        names = [n for n in declared if out[n].get("serve") in ("active", "activating", "failed")]
        if not names:
            return
        try:                # the copies are shown without counts rather than not at all
            r = as_user(u.unix, ["python3", "-m", "tinyguy.serve", "error-counts", *names], timeout=60,
                        extra_env={"PYTHONPATH": str(cfg.REPO_ROOT / "lib")})
            counts = json.loads(r.stdout) if r.returncode == 0 else {}
        except (subprocess.SubprocessError, OSError, ValueError) as e:
            log.warning("error counts for %s: %s", u.unix, e)
            counts = {}
        for n, k in counts.items():
            if n in names and isinstance(k, int) and k > 0:
                out[n]["errors"] = k

    def op_errors(self, req: dict) -> dict:
        """A copy's Errors view: its errors from the sources its .tinyguy.toml's [errors] names,
        grouped, newest first, read now as the person (serve.read_errors)."""
        u = self._active(req)
        name = str(req.get("name", ""))
        if not any(p.name == name for p in self._list(u).copies):
            raise Refused(f"you have no copy called {name} on your list")
        if self.dry_run:
            return {"ok": True, "copy": name, "declared": False, "count": 0, "groups": [], "notes": [], "sources": []}
        r = as_user(u.unix, ["python3", "-m", "tinyguy.serve", "errors", name, "--json",
                             *(["--since-start"] if req.get("since_start") is True else [])], timeout=120,
                    extra_env={"PYTHONPATH": str(cfg.REPO_ROOT / "lib")})
        try:
            res = json.loads(r.stdout)
        except ValueError:
            raise Refused("couldn't read its errors: " + (r.stderr.strip().splitlines() or ["?"])[-1][:300]) from None
        return {"ok": True, **res}

    def gh_access(self, u: usr.User) -> list[str] | None:
        """The server's repositories this person's GitHub tokens can push to (the dashboard
        shows them only those, and any they already have a copy of). None: not known yet."""
        if self.dry_run or not account_exists(u.unix):
            return None
        meta = self._gh_meta(u)
        if not meta:                         # from before several tokens: their gh login becomes the first
            r = as_user(u.unix, ["gh", "auth", "token", "--hostname", "github.com"], timeout=20)
            if r.returncode == 0 and TOKEN_RE.fullmatch(r.stdout.strip()):
                try:
                    self.github_add(u, r.stdout.strip(), "GitHub")
                except Refused:
                    pass
                meta = self._gh_meta(u)
        return sorted(self.gh_pick(meta, self._gh_shared()))

    def rc_note(self, u: usr.User, name: str) -> str:
        if self.dry_run:
            return ""
        try:
            uid = pwd.getpwnam(u.unix).pw_uid
        except KeyError:
            return ""
        r = subprocess.run(["journalctl", f"_SYSTEMD_USER_UNIT=tinyguy-rc@{name}.service", f"_UID={uid}",
                            "-n", "1", "-o", "cat", "--no-pager"], capture_output=True, text=True, timeout=10, check=False)
        return r.stdout.strip().splitlines()[-1][:300] if r.stdout.strip() else ""

    # ----------------------------------------------------------- Remote Control
    def claude_ready(self, u: usr.User) -> bool:
        if self.dry_run:
            return True
        try:
            return bool(self._kinds(u, [self._home(u) / ".claude" / ".credentials.json"])[0])
        except KeyError:            # no such account (yet)
            return False

    def _linger(self, u: usr.User) -> None:
        """Their own systemd, running without a login and after a reboot."""
        if self.dry_run:
            return
        uid = pwd.getpwnam(u.unix).pw_uid
        if not Path(f"/var/lib/systemd/linger/{u.unix}").exists():
            subprocess.run(["loginctl", "enable-linger", u.unix], check=True, timeout=30)
        for _ in range(50):                     # its user manager comes up in a moment
            if Path(f"/run/user/{uid}/bus").exists():
                return
            time.sleep(0.2)
        raise Refused("your systemd user session didn't start; try again")

    RC_SWITCH = r"""
set -u
name=$1 what=$2 aw=$3
# Claude is the "claude" window of the copy's agent terminal; the other agents' windows stay.
s="claude-$(printf %s "$name" | tr '.:' '__')" unit="tinyguy-rc@$name.service" mark="$HOME/.config/tinyguy/rc/$name"
case $what in
  on)      mkdir -p "${mark%/*}"; : > "$mark"
           "$aw" stop "$s" claude 2>/dev/null        # its Claude restarts with Remote Control (--continue)
           systemctl --user enable -q "$unit" && systemctl --user restart "$unit" ;;
  off)     rm -f "$mark"
           systemctl --user disable -q --now "$unit"     # ends that Claude; Agents starts one without
           "$aw" stop "$s" claude 2>/dev/null; true ;;
  restart) "$aw" stop "$s" claude 2>/dev/null; systemctl --user restart "$unit" ;;
esac
"""

    def rc_set(self, u: usr.User, name: str, on: str) -> str:
        """One Claude per copy: Remote Control rides on the copy's terminal Claude
        (systemd/user/tinyguy-rc@.service + bin/claude-shell). Switching restarts that
        Claude, which continues the same conversation."""
        if on in ("on", "restart") and not self.config().agents.claude:
            raise Refused("Remote Control is Claude Code's, and Claude Code isn't turned on on this machine "
                          "(an admin turns it on in Settings → Agents)")
        if on in ("on", "restart") and not self.claude_ready(u):
            raise Refused("log in to Claude first: Settings → Claude")
        if self.dry_run:
            return "active" if on != "off" else "off"
        self._linger(u)
        r = as_user(u.unix, ["bash", "-c", self.RC_SWITCH, "rc", name, on, str(cfg.REPO_ROOT / "bin" / "agent-window")],
                    timeout=60)
        if r.returncode:
            raise Refused("couldn't switch it: " + (r.stderr.strip().splitlines() or ["?"])[-1][:200])
        return "active" if on != "off" else "off"

    def op_rc(self, req: dict) -> dict:
        u = self._active(req)
        name = str(req.get("name", ""))
        on = str(req.get("on", ""))
        if on not in ("on", "off", "restart"):
            raise Refused("on must be on, off or restart")
        lst = self._list(u)
        w = lst.group(name)
        if w is None and not any(p.name == name for p in lst.copies):
            raise Refused(f"no project or workspace called {name}")
        if w is not None:           # a workspace: your copies of every member, then its folder
            names = [m.name for m in w.members]
            have = names if self.dry_run else self._copies_present(u, names)
            missing = [n for n in names if n not in have]
            if missing:
                raise Refused(f"get a copy of {', '.join(missing)} first")
            if not self.dry_run and on != "off":
                r = as_user(u.unix, ["python3", "-m", "tinyguy.render", "workspace", name], timeout=60,
                            extra_env={"PYTHONPATH": str(cfg.REPO_ROOT / "lib")})
                if r.returncode:
                    raise Refused("couldn't make the workspace: " + (r.stderr.strip().splitlines() or ["?"])[-1][:200])
        elif not self.dry_run and not self._copies_present(u, [name]):
            raise Refused(f"you have no copy of {name} yet")
        if w is None and on != "off" and lst.copy(name).removed_at:
            raise Refused(f"{name} is removed: select Keep to use it again")
        state = self.rc_set(u, name, on)
        audit("rc", f"name={name} {on} -> {state}", u.login)
        return {"ok": True, "name": name, "rc": state}

    def op_rc_status(self, req: dict) -> dict:
        """Remote Control of each copy and group on their list, or of the one called name
        (remotecontrol.describe), read as them. A copy in a group carries the group's name:
        the group's Claude is that copy's. The session name is the running Claude's, else the
        one it gets (remotecontrol.u_sync, which renames nothing here: op_copies does)."""
        u = self._active(req)
        c = self.config()
        lst = self._list(u, c)
        kinds = {p.name: "copy" for p in lst.copies}
        kinds.update({w.name: "group" for w in lst.groups})
        name = str(req.get("name", "") or "")
        if name and name not in kinds:
            return {"ok": False, "code": "not_found", "error": f"you have no copy or group called {name}"}
        names = [name] if name else list(kinds)
        facts = {} if self.dry_run or not names else run_as(u.unix, rcs.u_facts, str(self._home(u)), names, timeout=30)
        try:
            sync = {} if not names else self._rc_sync(u, lst, c, rename=False)
        except Exception as e:      # noqa: BLE001 - described without the name it gets
            log.warning("Remote Control names for %s: %s", u.unix, e)
            sync = {}
        now = int(time.time())
        out = {}
        for n in names:
            g = lst.workspace_of(n) if kinds[n] == "copy" else None
            want = (sync.get(g.name if g is not None else n) or {}).get("want") or ""
            e = {"name": n, "kind": kinds[n], **rcs.describe(n, facts.get(n) or {}, now, want)}
            if g is not None:
                e["group"] = g.name
            out[n] = e
        return {"ok": True, "account": u.unix, "sessions": out}

    # Remote Control session names (lib/tinyguy/remotecontrol.py): <machine prefix> · <repository
    # prefix> · <copy name> for a copy outside a group, <machine prefix> · <group prefix> for a
    # group. The person sets the last two on their list; an admin sets the machine prefix.
    RC_PARTS = {"repo_prefix": "the repository prefix", "copy_name": "this copy's name",
                "group_prefix": "the group prefix", "prefix": "the machine prefix"}

    @classmethod
    def _rc_part(cls, req: dict, key: str) -> str:
        """req[key], a part of a session's name: None or "" is the default (""); else one line of
        up to RC_PART_MAX characters, whitespace runs made one space, the ends trimmed."""
        value = req.get(key)
        if value is None:
            return ""
        if not cfg.rc_part_ok(value) or any(0xD800 <= ord(ch) <= 0xDFFF for ch in value):
            raise Refused(f"{cls.RC_PARTS[key]} must be one line of up to {cfg.RC_PART_MAX} characters")
        return " ".join(value.split())

    def _rc_sync(self, u: usr.User, lst: lists.PersonalList, c: cfg.Config, rename: bool) -> dict:
        """remotecontrol.u_sync as the person, for every session on their list: {name: {want,
        branch?, now?, pending?, on}}; rename: running sessions whose name differs are renamed
        when it is safe. {} in a dry run."""
        spec = rcs.spec(lst, rcs.machine_prefix(c))
        if self.dry_run or not spec:
            return {}
        out = run_as(u.unix, rcs.u_sync, str(self._home(u)), spec, bool(rename), timeout=60)
        return out if isinstance(out, dict) else {}

    @staticmethod
    def _rc_target(lst: lists.PersonalList, name: str) -> str:
        """"copy" or "group": what <name> is on their list, for naming its session."""
        if lst.group(name) is not None:
            return "group"
        w = lst.workspace_of(name)
        if w is not None:
            raise Refused(f"{name} is in the group {w.label}: its Remote Control session is the group's")
        if not any(p.name == name for p in lst.copies):
            raise Refused(f"you have no copy or group called {name}")
        return "copy"

    def _rc_info(self, lst: lists.PersonalList, c: cfg.Config, name: str, s: dict) -> dict:
        """The parts of <name>'s session name, their defaults and, from u_sync's entry <s>, the
        name it gets (and has)."""
        kind = self._rc_target(lst, name)
        info: dict = {"name": name, "kind": kind, "machine": rcs.machine_prefix(c)}
        if kind == "copy":
            p = lst.copy(name)
            info.update(repo=p.repo, prefix=lst.repo_name(p.repo), prefix_default=rcs.repo_default(p.repo),
                        copy_name=p.rc_name, copy_default=s.get("branch") or name)
        else:
            w = lst.group(name)
            info.update(prefix=w.rc_name, prefix_default=w.label)
        info["title"] = s.get("want", "")
        if s.get("now"):
            info["now"] = s["now"]
        if s.get("pending"):
            info["pending"] = True
        info["on"] = bool(s.get("on"))
        return info

    def op_rc_names_get(self, req: dict) -> dict:
        u = self._active(req)
        name = str(req.get("name", "") or "")
        c = self.config()
        lst = self._list(u, c)
        self._rc_target(lst, name)
        return {"ok": True, **self._rc_info(lst, c, name, self._rc_sync(u, lst, c, rename=False).get(name) or {})}

    def op_rc_names(self, req: dict) -> dict:
        """The parts of a session's name the person sets, on their list. A copy outside a group:
        repo_prefix (for every copy of its repository on their list) and copy_name; a group:
        group_prefix. A key left out stays as it is; None or "" is the default. Then their running
        sessions are renamed, as them."""
        u = self._active(req)
        name = str(req.get("name", "") or "")
        vals = {k: self._rc_part(req, k) for k in ("repo_prefix", "copy_name", "group_prefix") if k in req}
        c = self.config()
        with self._changing_list(u) as box:
            lst = box[0]
            kind = self._rc_target(lst, name)
            wrong = sorted(set(vals) - ({"repo_prefix", "copy_name"} if kind == "copy" else {"group_prefix"}))
            if wrong:
                raise Refused(f"a {kind} has no {' or '.join(self.RC_PARTS[k] for k in wrong)}")
            if "repo_prefix" in vals:
                lst = lst.with_repo_name(lst.copy(name).repo, vals["repo_prefix"])
            if "copy_name" in vals:
                lst = lst.with_rc_name(name, vals["copy_name"])
            if "group_prefix" in vals:
                lst = lst.with_rc_name(name, vals["group_prefix"])
            box[0] = lst
        audit("rc", f"names {name} " + " ".join(f"{k}={v!r}" for k, v in vals.items()) + f" account={u.unix}",
              u.login)
        try:
            s = self._rc_sync(u, lst, c, rename=True).get(name) or {}
        except (AsUserError, Refused, KeyError) as e:   # saved; renamed on the copies list's next look
            log.warning("Remote Control names for %s: %s", u.unix, e)
            s = {}
        return {"ok": True, **self._rc_info(lst, c, name, s)}

    @_config_writer
    def _save_rc_prefix(self, prefix: str) -> tuple[str, bool]:
        """[remote_control] prefix in the machine's config, the previous file kept as
        config.toml.bak. A file without the table gets none for the default. (the old prefix,
        whether the file changed)"""
        import tomllib
        if not self.dns_config.is_file():
            raise Refused(f"this machine has no {self.dns_config}; run install.sh once first")
        old_conf = self.dns_config.read_text()
        try:
            raw = tomllib.loads(old_conf)
            old = cfg.parse_remote_control(raw.get("remote_control"))
            if "remote_control" not in raw and not prefix:
                new_conf = old_conf
            else:
                new_conf = cfg.replace_table(old_conf, "remote_control",
                                             cfg.remote_control_toml(cfg.RemoteControlConfig(prefix)))
            if cfg.parse_remote_control(tomllib.loads(new_conf).get("remote_control")).prefix != prefix:
                raise cfg.ConfigError("the prefix didn't read back as written")
        except (cfg.ConfigError, tomllib.TOMLDecodeError) as e:
            raise Refused(f"{self.dns_config}: {e}") from None
        if self.dns_writes and new_conf != old_conf:
            self._write_root_file(self.dns_config.with_name(self.dns_config.name + ".bak"), old_conf, 0o600)
            self._write_root_file(self.dns_config, new_conf, 0o644)
        return old.prefix, new_conf != old_conf

    def op_rc_prefix(self, req: dict) -> dict:
        """The machine prefix of every Remote Control session's name (Settings → Machine); then
        each active person's running sessions are renamed, as them. One person's failure doesn't
        stop the rest: "failed" counts them."""
        actor = self._admin(req)
        prefix = self._rc_part(req, "prefix")
        old, changed = self._save_rc_prefix(prefix)
        audit("rc", f"prefix {prefix!r} (was {old!r})", actor)
        c = self.config()
        renamed = pending = failed = 0
        if changed and not self.dry_run:
            for x in self._people():
                try:
                    sync = self._rc_sync(x, self._list(x, c), c, rename=True)
                except Exception as e:      # noqa: BLE001 - one person's trouble doesn't stop the rest
                    log.warning("Remote Control names for %s: %s", x.unix, e)
                    failed += 1
                    continue
                for s in sync.values():
                    if isinstance(s, dict) and s.get("on") and s.get("pending"):
                        pending += 1
                    elif isinstance(s, dict) and s.get("on") and s.get("now") and s.get("now") == s.get("want"):
                        renamed += 1
        default = rcs.default_prefix(c.dashboard_fqdn)
        return {"ok": True, "prefix": c.remote_control.prefix, "default": default, "effective": rcs.machine_prefix(c),
                "renamed": renamed, "pending": pending, "failed": failed}

    # Get my copy runs as its own background job (a transient systemd unit, as the
    # person), so it survives a closed tab, a reload, and a restart of this helper. It
    # clones into ~/projects/.cloning-<name>, sets the branch up, and only then moves
    # it to ~/projects/<name>, so a half-done copy never looks finished. git's own
    # progress goes to ~/projects/.cloning-<name>.log, which `copies` reads (as them) for
    # the card. The script opens that log itself, as the person: no root process (systemd
    # included) ever opens a path in their home.
    CLONE_SCRIPT = r"""
set -uo pipefail
repo=$1 name=$2 branch=$3 ref=$4
mkdir -p "$HOME/projects"
exec >>"$HOME/projects/.cloning-$name.log" 2>&1 || exit 1
# The token for this repository: theirs that covers it, else a shared one (else gh's own login).
tf="$HOME/.config/tinyguy/github/repo/${repo/\//__}.token"
if [ -r "$tf" ]; then GH_TOKEN=$(cat "$tf"); export GH_TOKEN; fi
work="$HOME/projects/.cloning-$name" final="$HOME/projects/$name"
fail() { echo "TINYGUY-FAILED $*"; rm -rf "$work"; exit 1; }
mkdir -p "$HOME/projects"; rm -rf "$work"
echo "TINYGUY-PHASE Connecting to GitHub"
if [ -n "$ref" ]; then
  gh repo clone "$repo" "$work" -- --progress --reference-if-able "$HOME/projects/$ref" --dissociate || fail "git clone failed"
else
  gh repo clone "$repo" "$work" -- --progress || fail "git clone failed"
fi
cd "$work" || fail "no clone"
if [ -n "$branch" ]; then
  echo "TINYGUY-PHASE Switching to $branch"
  if git ls-remote --exit-code --heads origin "$branch" >/dev/null 2>&1; then
    git switch -q -c "$branch" --track "origin/$branch" 2>/dev/null || git switch -q "$branch" || fail "couldn't switch to $branch"
  else
    git switch -q -c "$branch" || fail "couldn't make branch $branch"
    echo "TINYGUY-NOTE new branch $branch, made from the default branch: push it when ready"
  fi
fi
cd "$HOME"
[ ! -e "$final" ] || fail "$final appeared meanwhile"
mv "$work" "$final" || fail "couldn't move it into place"
# A new copy has no seed marker (lib/tinyguy/serve.py): its first start seeds it.
rm -f "$HOME/.config/tinyguy/serve/$name/seeded"
# The agents' folder trust for it, when it qualifies (lib/tinyguy/foldertrust.py), before
# anything starts an agent in it.
PYTHONPATH="${TINYGUY_REPO:-}/lib" python3 -m tinyguy.foldertrust mine "$name" >/dev/null 2>&1 \
  || echo "TINYGUY-NOTE the agents' folder trust wasn't recorded, so each agent asks whether you trust this folder"
# In a group: the copy joins the group's folder, and the group's Claude is its Claude.
grp=$(PYTHONPATH="${TINYGUY_REPO:-}/lib" python3 -c 'import sys
from tinyguy import lists
w = lists.load_mine().workspace_of(sys.argv[1]); print(w.name if w else "")' "$name" 2>/dev/null)
if [ -n "$grp" ]; then
  echo "TINYGUY-PHASE Joining its group"
  PYTHONPATH="$TINYGUY_REPO/lib" python3 -m tinyguy.render workspace "$grp" >/dev/null 2>&1 || true
fi
if [ -z "$grp" ] && [ -f "$HOME/.claude/.credentials.json" ] && [ -S "${XDG_RUNTIME_DIR:-/nonexistent}/bus" ]; then
  echo "TINYGUY-PHASE Starting Remote Control"
  mkdir -p "$HOME/.config/tinyguy/rc" && : > "$HOME/.config/tinyguy/rc/$name"
  { systemctl --user enable -q "tinyguy-rc@$name.service" && systemctl --user restart "tinyguy-rc@$name.service"; } >/dev/null 2>&1 \
    || echo "TINYGUY-NOTE Remote Control didn't start; turn it on from the card"
fi
echo "TINYGUY-DONE"
"""

    @staticmethod
    def clone_unit(unix: str, name: str) -> str:
        # "_" after the account: account names can't contain it, so one person's jobs
        # (tinyguy-clone-bob_*) never match another's (tinyguy-clone-bob-x_*).
        return f"tinyguy-clone-{unix}_{name}.service"

    @staticmethod
    def clone_progress(log_tail: str) -> dict:
        """What the card shows, from the end of a clone log (git writes progress with \r)."""
        text = log_tail.replace("\r", "\n")
        lines = [l.strip() for l in text.splitlines() if l.strip()]
        out: dict = {"phase": "Starting", "pct": None}
        last_error = ""
        for l in lines:
            if l.startswith("TINYGUY-FAILED"):
                out = {"failed": l[len("TINYGUY-FAILED"):].strip() or "failed"}
            elif l.startswith("TINYGUY-DONE"):
                out = {"done": True}
            elif l.startswith("TINYGUY-PHASE"):
                out = {"phase": l[len("TINYGUY-PHASE"):].strip(), "pct": None}
            elif l.startswith("TINYGUY-NOTE"):
                out["note"] = l[len("TINYGUY-NOTE"):].strip()
            elif "failed" not in out and "done" not in out:
                m = re.match(r"(remote: )?(Enumerating objects|Counting objects|Compressing objects|Receiving objects"
                             r"|Resolving deltas|Updating files|Checking out files)[^0-9]*(\d+)%", l)
                if m:
                    out.update(phase=m.group(2), pct=int(m.group(3)))
                elif l.startswith(("fatal:", "error:", "remote: error", "GraphQL:", "HTTP ")):
                    last_error = l[:300]
        if "failed" in out and last_error:
            out["failed"] += f": {last_error}"
        return out

    def clone_state(self, u: usr.User, name: str, tail: str) -> dict | None:
        """From the end of the clone log (read as them, u_copies): {cloning, pct, phase} /
        {failed} / {done}."""
        if self.dry_run:
            return None
        st = self.clone_progress(tail)
        running = subprocess.run(["systemctl", "is-active", "-q", self.clone_unit(u.unix, name)],
                                 check=False, timeout=10).returncode == 0
        if st.get("done"):
            run_as(u.unix, u_unlink, str(self._home(u) / "projects" / f".cloning-{name}.log"), timeout=30)
            return {"done": True, "note": st.get("note", "")}
        if "failed" in st:
            return {"failed": st["failed"]}
        if not running:
            return {"failed": "the clone stopped before it finished"}
        return {"cloning": True, "phase": st.get("phase", ""), "pct": st.get("pct")}

    def op_clone(self, req: dict) -> dict:
        u = self._active(req)
        name = str(req.get("name", ""))
        p = next((x for x in self._list(u).copies if x.name == name), None)
        if p is None:
            raise Refused(f"you have no copy called {name} on your list")
        return self.start_clone(u, p)

    def start_clone(self, u: usr.User, p: cfg.Project, need_gh: bool = True) -> dict:
        """The clone job for their copy <p> (on their list). need_gh: refused unless they can
        reach GitHub for it (their gh login, or a shared token covering it); without it (a
        copy an admin gave them), the job runs and its card shows a failure."""
        name = p.name
        lst = self._list(u)
        try:
            if self._gh_ready(u, p.repo):           # a shared token: their link to it (and git's helper), now
                self._gh_relink(u, self._gh_meta(u))
        except Refused:
            if need_gh:
                raise
        if self.dry_run:
            return {"ok": True, "started": True}
        pw = pwd.getpwnam(u.unix)
        home = Path(pw.pw_dir)
        if self._kinds(u, [home / "projects" / name])[0]:
            raise Refused(f"you already have ~/projects/{name}")
        unit = self.clone_unit(u.unix, name)
        if subprocess.run(["systemctl", "is-active", "-q", unit], check=False, timeout=10).returncode == 0:
            return {"ok": True, "started": False, "note": "already cloning"}
        # Another copy of the same repository already here: clone from it (local, fast),
        # with its objects copied in (--dissociate), so this copy stands alone.
        same = [x.name for x in lst.copies_of(p.repo) if x.name != name]
        ref = next(iter(self._copies_present(u, same)), "")
        if self.claude_ready(u):
            try:
                self._linger(u)                  # so the job can turn Remote Control on at the end
            except (Refused, subprocess.SubprocessError, OSError):
                pass
        # An empty log (as them), so the card shows "Starting" and not the last clone's end.
        as_user(u.unix, ["bash", "-c", 'mkdir -p "$HOME/projects" && : > "$HOME/projects/.cloning-$1.log"', "log", name],
                timeout=10)
        env = {"HOME": str(home), "USER": u.unix, "LOGNAME": u.unix, "LANG": "C.UTF-8",
               "PATH": user_path(str(home)),
               "XDG_RUNTIME_DIR": f"/run/user/{pw.pw_uid}",
               "DBUS_SESSION_BUS_ADDRESS": f"unix:path=/run/user/{pw.pw_uid}/bus"}
        cmd = ["systemd-run", "--quiet", "--collect", f"--unit={unit}", f"--uid={pw.pw_uid}", f"--gid={pw.pw_gid}",
               f"--working-directory={home}", "--property=RuntimeMaxSec=3600",
               *[f"--setenv={k}={v}" for k, v in env.items()],
               f"--setenv=TINYGUY_REPO={cfg.REPO_ROOT}",
               "/bin/bash", "-c", self.CLONE_SCRIPT, "clone", p.repo, name, p.branch, ref]
        r = subprocess.run(cmd, capture_output=True, text=True, timeout=30, check=False)
        if r.returncode:
            raise Refused("couldn't start the clone: " + (r.stderr.strip().splitlines() or ["?"])[-1][:200])
        audit("clone", f"name={name} repo={p.repo} branch={p.branch or '(default)'} account={u.unix}", u.login)
        return {"ok": True, "started": True}

    # ----------------------------------------------------------- serve
    def _serve_db(self) -> dict:
        try:
            d = json.loads(SERVE_DB.read_text())
        except (OSError, ValueError):
            d = {}
        d.setdefault("slots", {})
        d.setdefault("sites", {})
        return d

    def _save_serve_db(self, d: dict) -> None:
        if self.dry_run:
            return
        SERVE_DB.parent.mkdir(parents=True, exist_ok=True)
        tmp = SERVE_DB.with_suffix(".tmp")
        tmp.write_text(json.dumps(d, indent=1, sort_keys=True))
        os.replace(tmp, SERVE_DB)

    @staticmethod
    def port_base(uid: int, slot: int) -> int:
        base = srv.BASE_PORT + (uid - 1001) * srv.SLOTS_PER_ACCOUNT * srv.PORTS_PER_COPY + slot * srv.PORTS_PER_COPY
        if not (1024 < base and base + srv.PORTS_PER_COPY < 65536):
            raise Refused("no ports left for this account")
        return base

    def _slot(self, d: dict, unix: str, copy: str) -> int:
        mine = d["slots"].setdefault(unix, {})
        if copy in mine:
            return mine[copy]
        used = set(mine.values())
        free = next((i for i in range(srv.SLOTS_PER_ACCOUNT) if i not in used), None)
        if free is None:
            raise Refused(f"you can serve at most {srv.SLOTS_PER_ACCOUNT} copies at once")
        mine[copy] = free
        return free

    def routes_file(self, c: cfg.Config) -> Path:
        return Path(pwd.getpwnam(c.admin_account).pw_dir) / ".local" / "state" / "tinyguy" / "copies.caddy"

    # Identity headers: only the dashboard's /auth sets them (edge/Caddyfile, dashboard_routes).
    IDENTITY_HEADERS = ("X-Tailnet-User", "X-Tailnet-Device", "X-Tinyguy-User", "X-Tinyguy-Role", "X-Tinyguy-Actor")

    @classmethod
    def site_block(cls, label: str, s: dict, domain: str) -> str:
        """One served copy's Caddy routes. One `route`, so the steps run in this order: drop
        identity headers the browser sent, ask the dashboard's /auth (route=site: any
        active person) and copy its answer onto the request, then proxy to the copy."""
        m = "@copy_" + re.sub(r"[^A-Za-z0-9_]", "_", label)
        port = int(s["port"])
        proxy = (f"\t\treverse_proxy 127.0.0.1:{port} {{\n\t\t\theader_up Host {{upstream_hostport}}\n\t\t}}\n"
                 if s.get("proxy_host") else f"\t\treverse_proxy 127.0.0.1:{port}\n")
        return (f"\n# {s['copy']} ({s['unix']})\n{m} host {label}.{domain}\nhandle {m} {{\n\troute {{\n"
                + "".join(f"\t\trequest_header -{h}\n" for h in cls.IDENTITY_HEADERS)
                + "\t\tforward_auth {$DASH_UPSTREAM} {\n\t\t\turi /auth?route=site\n"
                  "\t\t\tcopy_headers X-Tailnet-User X-Tinyguy-User X-Tinyguy-Role\n\t\t}\n"
                # Apps behind the box's https often build http:// links (they see plain http):
                # the browser upgrades those subresources instead of blocking them.
                + "\t\theader Content-Security-Policy \"upgrade-insecure-requests\"\n"
                + proxy + "\t}\n}")

    def write_routes(self, c: cfg.Config, d: dict) -> None:
        """The edge web server's routes for every served copy (imported in its
        *.<domain> site, edge/Caddyfile), then a reload. The file is in the machine
        account's home, so it is written as that account."""
        lines = ["# Written by tinyguy-provision (lib/tinyguy/provision.py): served project copies.",
                 "# Each person's copy, on that person's ports. Tailnet only, like every dev site, and",
                 "# only for people on this machine's user list (the dashboard's /auth, route=site)."]
        for label, s in sorted(d["sites"].items()):
            if not re.fullmatch(r"[a-z0-9-]{1,63}", label) or not usr.UNIX_RE.fullmatch(str(s.get("unix", ""))):
                continue
            lines.append(self.site_block(label, s, c.domain))
        text = "\n".join(lines) + "\n"
        if self.dry_run:
            self.last_routes = text
            return
        f = self.routes_file(c)
        if run_as(c.admin_account, u_read_text, str(f), timeout=30) == text:
            return
        run_as(c.admin_account, u_write, str(f), text, 0o644, 0o755, timeout=30)
        r = subprocess.run(["docker", "compose", "-f", str(cfg.REPO_ROOT / "edge" / "compose.yml"), "exec", "-T",
                            "caddy", "caddy", "reload", "--config", "/etc/caddy/Caddyfile"],
                           capture_output=True, text=True, timeout=60, check=False)
        if r.returncode:
            log.warning("caddy reload failed: %s", (r.stderr or r.stdout).strip()[-300:])

    def _serve_note(self, u: usr.User, name: str) -> str:
        if self.dry_run:
            return ""
        try:
            uid = pwd.getpwnam(u.unix).pw_uid
        except KeyError:
            return ""
        r = subprocess.run(["journalctl", f"_SYSTEMD_USER_UNIT=tinyguy-serve@{name}.service", f"_UID={uid}",
                            "-n", "30", "-o", "cat", "--no-pager"], capture_output=True, text=True, timeout=10, check=False)
        lines = [l for l in r.stdout.splitlines() if l.strip()]
        # the runner's own explanation (SystemExit text) is the most useful line
        for l in reversed(lines):
            if not l.startswith("tinyguy:") and not l.startswith("  "):
                return l[:300]
        return lines[-1][:300] if lines else ""

    SERVE_SWITCH = r"""
set -u
name=$1 what=$2 unit="tinyguy-serve@$1.service"
case $what in
  on)      systemctl --user reset-failed "$unit" 2>/dev/null
           systemctl --user enable -q "$unit" && systemctl --user restart --no-block "$unit" ;;
  off)     systemctl --user disable -q --now "$unit" ;;
  restart) systemctl --user reset-failed "$unit" 2>/dev/null; systemctl --user restart --no-block "$unit" ;;
esac
"""

    def op_serve(self, req: dict) -> dict:
        u = self._active(req)
        c = self.config()
        name = str(req.get("name", ""))
        on = str(req.get("on", ""))
        if on not in ("on", "off", "restart"):
            raise Refused("on must be on, off or restart")
        lst = self._list(u, c)
        if not any(p.name == name for p in lst.copies):
            raise Refused(f"no project called {name}")
        if on != "off" and lst.copy(name).removed_at:
            raise Refused(f"{name} is removed: select Keep to use it again")
        try:
            pw = pwd.getpwnam(u.unix)
        except KeyError:
            raise Refused("finish the account step first") from None
        copy = Path(pw.pw_dir) / "projects" / name
        if not self.dry_run and not self._copies_present(u, [name]):
            raise Refused(f"you have no copy of {name} yet")
        d = self._serve_db()
        label = srv.host_label(name, u.unix)
        site = d["sites"].get(label)
        if site and (site.get("unix"), site.get("copy")) != (u.unix, name):
            # e.g. copy web-x of alice and copy web of x-alice are both web-x-alice
            raise Refused(f"the site name {label}.{c.domain} is already used by {site.get('unix')}'s copy "
                          f"{site.get('copy')}: add this project again under another name to serve it")
        if on == "off":
            if site:
                d["sites"].pop(label)
        else:
            recipe = ({"kind": "command", "source": "", "proxy_host": False} if self.dry_run
                      else run_as(u.unix, u_recipe, str(copy), timeout=60))
            if recipe["kind"] == "none":
                raise Refused(f"nothing to serve: {recipe['source']}")
            if not self.dry_run:          # any kind: dev servers' scripts may run containers too
                # As them, so setfacl changes only files they own. Files their containers
                # made (owned by their subordinate IDs) keep the permissions they have.
                run_as(u.unix, u_grant_containers, str(copy), u.unix, pw.pw_uid, timeout=600)
            proj = lst.copy(name)
            self.write_options_env(u, proj, copy)                 # the options it starts with
            self.write_secrets_env(u, proj.repo, name)            # and its secrets' values
            port = self.port_base(pw.pw_uid, self._slot(d, u.unix, name))
            d["sites"][label] = {"unix": u.unix, "copy": name, "port": port, "proxy_host": bool(recipe["proxy_host"])}
            env = "".join(f"PORT{'' if i == 0 else '_' + str(i)}={port + i}\n" for i in range(srv.PORTS_PER_COPY))
            env += f"SITE_HOST={label}.{c.domain}\nSITE_URL=https://{label}.{c.domain}\n"
            if not self.dry_run:
                sd = srv.state_dir(Path(pw.pw_dir), name)
                as_user(u.unix, ["bash", "-c", 'mkdir -p "$1" && cat > "$1/ports.env"', "w", str(sd)], stdin=env, timeout=10)
        self._save_serve_db(d)
        self.write_routes(c, d)
        if not self.dry_run:
            self._linger(u)
            r = as_user(u.unix, ["bash", "-c", self.SERVE_SWITCH, "serve", name, on], timeout=60)
            if r.returncode:
                raise Refused("couldn't switch it: " + (r.stderr.strip().splitlines() or ["?"])[-1][:200])
        audit("serve", f"name={name} {on} site={label}", u.login)
        return {"ok": True, "name": name, "site": f"https://{label}.{c.domain}" if on != "off" else ""}

    SITE_LOG_LINES = 200, 5000          # the default, the most

    def op_site_log(self, req: dict) -> dict:
        """The end of a copy's site log (its tinyguy-serve@ unit, in their own journal), read
        as them: what the copy's Logs terminal starts with."""
        u = self._active(req)
        name = str(req.get("name", ""))
        lines = req.get("lines", self.SITE_LOG_LINES[0])
        if isinstance(lines, bool) or not isinstance(lines, int) or not 1 <= lines <= self.SITE_LOG_LINES[1]:
            raise Refused(f"lines must be a whole number from 1 to {self.SITE_LOG_LINES[1]}")
        if not any(p.name == name for p in self._list(u).copies):
            raise Refused(f"no project called {name}")
        if self.dry_run:
            return {"ok": True, "name": name, "log": ""}
        r = as_user(u.unix, ["journalctl", "--user", "-u", f"tinyguy-serve@{name}.service", "-n", str(lines),
                             "-o", "short", "--no-pager", "--quiet"], timeout=30)
        if r.returncode:
            raise Refused("couldn't read its log: " + (r.stderr.strip().splitlines() or ["?"])[-1][:300])
        return {"ok": True, "name": name, "log": r.stdout}

    def op_migrate(self, req: dict) -> dict:
        u = self._active(req)
        name = str(req.get("name", ""))
        if not any(p.name == name for p in self._list(u).copies):
            raise Refused(f"no project called {name}")
        if self.dry_run:
            return {"ok": True, "output": ""}
        r = as_user(u.unix, ["python3", "-m", "tinyguy.serve", "migrate", name], timeout=900,
                    extra_env={"PYTHONPATH": str(cfg.REPO_ROOT / "lib")})
        out = (r.stdout + r.stderr).strip()
        audit("migrate", f"name={name} exit={r.returncode}", u.login)
        tail = "\n".join(out.splitlines()[-40:])
        if r.returncode:
            raise Refused(f"migrate failed (exit {r.returncode}): " + (out.splitlines() or ["?"])[-1][:300])
        return {"ok": True, "output": tail}

    # ----------------------------------------------------------- checks
    # Run checks is a background job (a transient systemd unit, as the person, like Get my
    # copy): `python3 -m tinyguy.serve check <copy>`, which runs each check as them, in a
    # process group of its own, enforces its timeout, and keeps the results in their copy's
    # state folder (serve.check). RuntimeMaxSec is only a backstop for a stuck runner.
    @staticmethod
    def checks_unit(unix: str, name: str) -> str:
        return f"tinyguy-checks-{unix}_{name}.service"      # "_": as clone_unit

    def op_checks(self, req: dict) -> dict:
        """The copy's checks and their last results (read-only: the panel reads it while they run)."""
        return self.op_checks_run({**req, "action": "get"})

    def op_checks_run(self, req: dict) -> dict:
        u = self._active(req)
        name = str(req.get("name", ""))
        action = str(req.get("action", ""))
        only = str(req.get("check", ""))
        if not any(p.name == name for p in self._list(u).copies):
            raise Refused(f"no project called {name}")
        if action not in ("get", "run", "stop"):
            raise Refused("action must be get, run or stop")
        if only and not srv.CHECK_NAME_RE.fullmatch(only):
            raise Refused(f"no check called {only}")
        if self.dry_run:
            return {"ok": True, "checks": [], "running": False, "started": action == "run"}
        if not self._copies_present(u, [name]):
            raise Refused(f"you have no copy of {name} yet")
        unit = self.checks_unit(u.unix, name)
        if action == "stop":
            subprocess.run(["systemctl", "stop", unit], capture_output=True, timeout=60, check=False)
            audit("checks", f"name={name} stop", u.login)
            return {"ok": True}
        home = self._home(u)
        st = run_as(u.unix, u_checks, str(home), name, timeout=60)
        if action == "get":
            return {"ok": True, **st}
        if st.get("error"):
            raise Refused(f".tinyguy.toml: {st['error']}")
        names = [x["name"] for x in st["checks"]]
        if not names:
            raise Refused("this repository has no checks ([checks] in its .tinyguy.toml)")
        if only and only not in names:
            raise Refused(f"no check called {only} (its checks: {', '.join(names)})")
        running = subprocess.run(["systemctl", "is-active", "-q", unit], check=False, timeout=10).returncode == 0
        if running or st.get("running"):
            raise Refused("checks are already running for this copy")
        sel = [x for x in st["checks"] if not only or x["name"] == only]
        if any(x["needs"] == "site" for x in sel):
            state = as_user(u.unix, ["systemctl", "--user", "is-active", f"tinyguy-serve@{name}.service"], timeout=20)
            if state.stdout.strip() not in ("active", "activating", "reloading"):
                self.op_serve({**req, "on": "on"})          # its ports and address; the job waits for health
        pw = pwd.getpwnam(u.unix)
        env = {"HOME": str(home), "USER": u.unix, "LOGNAME": u.unix, "LANG": "C.UTF-8", "PATH": user_path(str(home)),
               "XDG_RUNTIME_DIR": f"/run/user/{pw.pw_uid}",
               "DBUS_SESSION_BUS_ADDRESS": f"unix:path=/run/user/{pw.pw_uid}/bus",
               "DOCKER_HOST": f"unix:///run/user/{pw.pw_uid}/docker.sock",
               "PYTHONPATH": str(cfg.REPO_ROOT / "lib")}
        limit = sum(x["timeout"] for x in sel) + srv.SITE_WAIT + 600
        cmd = ["systemd-run", "--quiet", "--collect", f"--unit={unit}", f"--uid={pw.pw_uid}", f"--gid={pw.pw_gid}",
               f"--working-directory={home}", f"--property=RuntimeMaxSec={limit}",
               *[f"--setenv={k}={v}" for k, v in env.items()],
               "/bin/bash", "-c", 'exec python3 -m tinyguy.serve check "$@" --quiet', "check", name,
               *([only] if only else [])]
        r = subprocess.run(cmd, capture_output=True, text=True, timeout=30, check=False)
        if r.returncode:
            raise Refused("couldn't start the checks: " + (r.stderr.strip().splitlines() or ["?"])[-1][:200])
        audit("checks", f"name={name} run={only or 'all'} account={u.unix}", u.login)
        return {"ok": True, "started": True}

    def op_reset(self, req: dict) -> dict:
        """Reset data: the copy's `reset` (lib/tinyguy/serve.py reset), as the person. A copy
        that isn't running is started first, and the reset waits for its start."""
        u = self._active(req)
        name = str(req.get("name", ""))
        if not any(p.name == name for p in self._list(u).copies):
            raise Refused(f"no project called {name}")
        if self.dry_run:
            return {"ok": True, "output": ""}
        if not self._copies_present(u, [name]):
            raise Refused(f"you have no copy of {name} yet")
        state = as_user(u.unix, ["bash", "-c", 'systemctl --user is-active "tinyguy-serve@$1.service"', "st", name],
                        timeout=30).stdout.strip()
        wait = state not in ("active", "activating", "reloading")
        if wait:
            sd = srv.state_dir(self._home(u), name)
            run_as(u.unix, u_unlink, str(sd / srv.START_STATE), timeout=30)
            with self._change_lock:
                self.op_serve({"login": u.login, "name": name, "on": "on"})
        r = as_user(u.unix, ["python3", "-m", "tinyguy.serve", "reset", name, *(["--wait"] if wait else [])],
                    timeout=2 * 3600, extra_env={"PYTHONPATH": str(cfg.REPO_ROOT / "lib")})
        out = (r.stdout + r.stderr).strip()
        audit("reset", f"name={name} started={wait} exit={r.returncode}", u.login)
        if r.returncode:
            raise Refused(f"reset failed (exit {r.returncode}): " + (out.splitlines() or ["?"])[-1][:300])
        return {"ok": True, "started": wait, "output": "\n".join(out.splitlines()[-40:])}

    # ----------------------------------------------------------- seed files (admins)
    # One folder per repository, srv.seed_dir(repo): srv.SEED_ROOT is root:dev 750 (the dev
    # group can reach it, other accounts can't), each repository's folder 755 and its files
    # 644, so a database image's own user reads them through a bind mount. Only this helper
    # writes them.
    def _seed_root(self) -> Path:
        root = srv.SEED_ROOT
        root.mkdir(mode=0o750, parents=True, exist_ok=True)
        try:
            gid = grp.getgrnam(DEV_GROUP).gr_gid
        except KeyError:            # no dev group (a test machine): root's only
            gid = 0
        if os.geteuid() == 0:
            os.chown(root, 0, gid)
        os.chmod(root, 0o750)
        return root

    def _seed_declared(self, c: cfg.Config) -> dict:
        """{owner__repo (lower case): {"repo", "files": {name: description}}} for the repositories
        in use (the catalog's and everyone's lists') whose .tinyguy.toml declares [seed_files],
        from everyone's copies (as each person, the copies on their list). Two copies on
        different branches may declare different files: both count."""
        repos = {r.lower(): r for r in self._repos_in_use(c)}
        out: dict = {}
        if self.dry_run or not repos:
            return out
        for u in [x for x in self.registry().users if x.status == "active" and account_exists(x.unix)]:
            names = [p.name for p in self._list(u, c).copies]
            if not names:
                continue
            try:
                found = run_as(u.unix, u_seed_declared, str(self._home(u)), names, timeout=60)
            except (AsUserError, Refused) as e:
                log.warning("seed files: couldn't read %s's copies: %s", u.unix, e)
                continue
            for repo, files in found:
                if repo.lower() not in repos:
                    continue
                key = srv.seed_dir(repo).name
                x = out.setdefault(key, {"repo": repos[repo.lower()], "files": {}})
                for n, desc in files:
                    if srv.seed_name_ok(n):
                        x["files"].setdefault(n, desc)
        return out

    def op_seed_list(self, req: dict) -> dict:
        self._admin(req)
        c = self.config()
        declared = self._seed_declared(c)
        repos = {srv.seed_dir(r).name: r for r in self._repos_in_use(c)}
        out = []
        for key in sorted(set(declared) | {d.name for d in (srv.SEED_ROOT.iterdir() if srv.SEED_ROOT.is_dir() else [])
                                           if d.is_dir() and not d.is_symlink()}):
            decl = declared.get(key, {}).get("files", {})
            folder = srv.SEED_ROOT / key
            files = []
            for n, desc in decl.items():
                files.append({"name": n, "description": desc, "declared": True})
            for f in sorted(folder.iterdir()) if folder.is_dir() else []:
                if f.name.startswith(".") or f.name in decl:
                    continue
                files.append({"name": f.name, "description": "", "declared": False})
            for x in files:
                f = folder / x["name"]
                st = f.lstat() if f.exists() or f.is_symlink() else None
                x["present"] = bool(st) and f.is_file() and not f.is_symlink()
                if x["present"]:
                    x["size"], x["mtime"] = st.st_size, int(st.st_mtime)
            if files:
                out.append({"repo": declared.get(key, {}).get("repo") or repos.get(key) or key.replace("__", "/"),
                            "dir": str(folder), "on_list": key in repos, "files": files})
        free = shutil.disk_usage(srv.SEED_ROOT if srv.SEED_ROOT.is_dir() else srv.SEED_ROOT.parent
                                 if srv.SEED_ROOT.parent.is_dir() else "/").free
        return {"ok": True, "repos": out, "max": SEED_MAX, "free": max(0, free - SEED_FREE)}

    def _seed_target(self, req: dict) -> tuple[str, Path, str]:
        """(the repository, its seed folder, the file name) of a seed_put / seed_remove, or Refused."""
        actor = self._admin(req)
        repo, name = str(req.get("repo", "")), str(req.get("name", ""))
        c = self.config()
        match = next((r for r in self._repos_in_use(c) if r.lower() == repo.lower()), None)
        if not match:
            raise Refused(f"{repo} isn't on this server's list")
        if not srv.seed_name_ok(name):
            raise Refused(f"{name!r} isn't a valid seed file name")
        return actor, srv.seed_dir(match), name

    def seed_put(self, req: dict, stream, ready) -> dict:
        """One seed file, `size` bytes read from stream (the dashboard passes the upload through
        as it arrives) into a temporary file in the repository's folder, then renamed over the
        old one. ready() tells the dashboard to start sending; nothing is read before it."""
        actor, folder, name = self._seed_target(req)
        size = req.get("size")
        if isinstance(size, bool) or not isinstance(size, int) or not 0 < size <= SEED_MAX:
            raise Refused(f"a seed file is 1 byte to {SEED_MAX // 1024 ** 3} GB")
        declared = self._seed_declared(self.config())
        if name not in declared.get(folder.name, {}).get("files", {}):
            raise Refused(f"{name} isn't in the repository's [seed_files]")
        if not self._seed_lock.acquire(blocking=False):
            raise Refused("another seed file is uploading; try again when it has finished")
        tmp = None
        try:
            self._seed_root()
            folder.mkdir(mode=0o755, exist_ok=True)
            if folder.is_symlink() or not folder.is_dir():
                raise Refused(f"{folder} isn't a folder")
            os.chmod(folder, 0o755)
            free = shutil.disk_usage(folder).free
            if free - size < SEED_FREE:
                raise Refused(f"not enough free disk space: {free // 1024 ** 2} MB free, and an upload must leave "
                              f"{SEED_FREE // 1024 ** 3} GB")
            tmp = folder / f".upload-{secrets.token_hex(6)}"
            fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
            ready()
            got = 0
            with os.fdopen(fd, "wb") as out:
                while got < size:
                    chunk = stream.read(min(1024 * 1024, size - got))
                    if not chunk:
                        break
                    out.write(chunk)
                    got += len(chunk)
                out.flush()
                os.fsync(out.fileno())
            if got < size:
                raise Refused(f"the upload stopped after {got} of {size} bytes; the file wasn't saved")
            os.chmod(tmp, 0o644)
            os.replace(tmp, folder / name)
            tmp = None
        finally:
            if tmp is not None:
                tmp.unlink(missing_ok=True)
            self._seed_lock.release()
        audit("seed-put", f"repo={req.get('repo')} name={name} size={size}", actor)
        return {"ok": True, "name": name, "size": size}

    def op_seed_remove(self, req: dict) -> dict:
        actor, folder, name = self._seed_target(req)
        f = folder / name
        if f.is_symlink() or f.is_file():
            f.unlink()
        audit("seed-remove", f"repo={req.get('repo')} name={name}", actor)
        return {"ok": True}

    # ----------------------------------------------------------- live help (admins)
    def _watched(self, req: dict) -> usr.User:
        self._admin(req)
        unix = str(req.get("unix", ""))
        u = next((x for x in self.registry().users if x.unix == unix and x.status == "active"), None)
        if u is None:
            raise Refused("no active person with that account")
        return u

    def op_watch_sessions(self, req: dict) -> dict:
        u = self._watched(req)
        if self.dry_run:
            return {"ok": True, "sessions": []}
        r = as_user(u.unix, ["tmux", "list-sessions", "-F", "#{session_name}\t#{session_attached}\t#{session_activity}"],
                    timeout=10)
        sessions = []
        for line in r.stdout.splitlines():
            x = line.split("\t")
            if len(x) == 3:
                sessions.append({"name": x[0], "attached": int(x[1] or 0), "activity": int(x[2] or 0)})
        sessions.sort(key=lambda s: -s["activity"])
        return {"ok": True, "account": u.unix, "login": u.login, "sessions": sessions}

    WATCH_NOTICE = r"""
s=$1 text=$2
if [ -n "$s" ]; then clients=$(tmux list-clients -t "=$s" -F '#{client_name} #{client_readonly}' 2>/dev/null)
else clients=$(tmux list-clients -F '#{client_name} #{client_readonly}' 2>/dev/null); fi
printf '%s\n' "$clients" | while read -r c ro; do
  [ -n "$c" ] && [ "$ro" != 1 ] && tmux display-message -c "$c" -d 4000 "$text" 2>/dev/null
done
exit 0
"""

    def op_watch_notice(self, req: dict) -> dict:
        u = self._watched(req)
        session = str(req.get("session", ""))
        text = re.sub(r"[^\w@.\- ()]", "", str(req.get("text", "")))[:80]
        if not self.dry_run:
            as_user(u.unix, ["bash", "-c", self.WATCH_NOTICE, "notice", session, text], timeout=10)
        return {"ok": True}

    WATCH_KEYS = r"""
s=$1 quiet=$2
now=$(date +%s)
last=$(tmux list-clients -t "=$s" -F '#{client_activity} #{client_readonly}' 2>/dev/null | awk '$2 != 1 {print $1}' | sort -n | tail -1)
if [ -n "$last" ] && [ $(( now - last )) -lt "$quiet" ]; then echo paused; exit 0; fi
# The keys arrive on stdin and go through a tmux buffer, so they never appear in a
# process's arguments (which every account can list with ps). -r keeps them as typed.
b="tg-keys-$$"
tmux load-buffer -b "$b" - && tmux paste-buffer -d -r -b "$b" -t "=$s:" && echo sent
"""

    def op_watch_keys(self, req: dict) -> dict:
        u = self._watched(req)
        session = str(req.get("session", ""))
        data = req.get("data")
        if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]{0,80}", session) or not isinstance(data, str) or not 0 < len(data) <= 2000:
            raise Refused("bad session or keys")
        quiet = max(1, min(10, int(float(req.get("quiet", 2)) + 0.999)))
        if self.dry_run:
            return {"ok": True, "paused": False}
        r = as_user(u.unix, ["bash", "-c", self.WATCH_KEYS, "keys", session, str(quiet)], stdin=data, timeout=10)
        if r.returncode:
            raise Refused("couldn't type into that session: " + (r.stderr.strip().splitlines() or ["?"])[-1][:200])
        return {"ok": True, "paused": r.stdout.strip() == "paused"}

    # ----------------------------------------------------------- printers (docs/PRINTERS.md)
    def op_printers(self, req: dict) -> dict:
        from tinyguy import printers as pr
        action = str(req.get("action", ""))
        try:
            if action == "cancel":
                job = str(req.get("job", ""))
                if req.get("role") != "admin":
                    me = self._active(req)
                    if pr.job_owner(job) != me.unix:
                        raise Refused("you can cancel only your own print jobs")
                if not self.dry_run:
                    pr.cancel(job)
                audit("printers", f"cancel {job}", str(req.get("actor") or req.get("login")))
                return {"ok": True}
            actor = self._admin(req)
            name = str(req.get("name", ""))
            if self.dry_run:
                return {"ok": True}
            if action == "add":
                pr.add(name, str(req.get("uri", "")), bool(req.get("default")), str(req.get("info", "")),
                       str(req.get("location", "")))
            elif action == "remove":
                pr.remove(name)
            elif action == "default":
                pr.set_default(name)
            elif action == "test":
                out = pr.test_page(name)
                audit("printers", f"test {name}", actor)
                return {"ok": True, "job": out}
            else:
                raise Refused("unknown printer action")
        except pr.PrintError as e:
            raise Refused(str(e)) from None
        audit("printers", f"{action} {name}", actor)
        return {"ok": True}

    # ----------------------------------------------------------- options
    def _options(self) -> dict:
        try:
            d = json.loads(OPTIONS_DB.read_text())
        except (OSError, ValueError):
            d = {}
        for k in ("repo", "branch", "copy"):
            d.setdefault(k, {})
        return d

    def _save_options(self, d: dict) -> None:
        if self.dry_run:
            self.saved_options = d
            return
        OPTIONS_DB.parent.mkdir(parents=True, exist_ok=True)
        tmp = OPTIONS_DB.with_suffix(".tmp")
        tmp.write_text(json.dumps(d, indent=1, sort_keys=True))
        os.chmod(tmp, 0o600)
        os.replace(tmp, OPTIONS_DB)

    @staticmethod
    def repo_key(table: dict, repo: str) -> str:
        """The key <repo> has in an options table (repositories compared without regard to
        case): the one already there, else <repo>."""
        return next((k for k in table if k.lower() == repo.lower()), repo)

    @classmethod
    def option_levels(cls, d: dict, repo: str, branch: str, unix: str, copy_name: str) -> list[tuple[str, dict]]:
        by_branch = d["branch"].get(cls.repo_key(d["branch"], repo), {})
        return [("repository", d["repo"].get(cls.repo_key(d["repo"], repo), {})),
                (f"branch {branch}" if branch else "branch", by_branch.get(branch, {}) if branch else {}),
                ("copy", d["copy"].get(unix, {}).get(copy_name, {}))]

    @staticmethod
    def origin_matches(facts: dict, p: cfg.Project) -> bool:
        """Is the copy's folder a clone of the repository its list entry names (its origin,
        compared without regard to case)?"""
        return bool(facts.get("git")) and (facts.get("repo") or "").lower() == p.repo.lower()

    def _copy_facts(self, u: usr.User, copy: Path) -> dict:
        """u_copy_facts as the person: git, repo, branch, declared, error."""
        f = run_as(u.unix, u_copy_facts, str(copy), timeout=60)
        if f.get("git") and not cfg.BRANCH_RE.fullmatch(f.get("branch") or "x"):
            f["branch"] = ""                         # not a branch name: no branch level
        return f

    def _copy_and_project(self, req: dict) -> tuple[usr.User, cfg.Project, Path, dict]:
        u = self._active(req)
        name = str(req.get("name", ""))
        p = next((x for x in self._list(u).copies if x.name == name), None)
        if p is None:
            raise Refused(f"no project called {name}")
        if self.dry_run:
            return u, p, Path("/nonexistent") / name, {"git": True, "repo": p.repo, "branch": str(req.get("branch", "")),
                                                       "declared": {}, "error": ""}
        copy = self._home(u) / "projects" / name
        facts = self._copy_facts(u, copy)
        if not facts.get("git"):
            raise Refused(f"you have no copy of {name} yet")
        return u, p, copy, facts

    def write_options_env(self, u: usr.User, p: cfg.Project, copy: Path, d: dict | None = None,
                          facts: dict | None = None) -> dict:
        """The copy's effective options -> ~/.config/tinyguy/serve/<copy>/options.env (theirs)."""
        if self.dry_run:
            return {}
        d = self._options() if d is None else d
        facts = self._copy_facts(u, copy) if facts is None else facts
        declared = facts.get("declared") or {}
        levels = self.option_levels(d, p.repo, facts.get("branch", ""), u.unix, p.name)
        # Repository and branch values reach everyone's copies of the repository: a copy takes
        # only those its own repository file declares, and only when its folder is a clone of
        # that repository (its origin): a list entry naming one repository over a clone of
        # another gets none of the first one's values. Its own copy level may hold any variable.
        shared_ok = self.origin_matches(facts, p)
        levels = [(n, {k: v for k, v in vals.items() if n == "copy" or (shared_ok and k in declared)})
                  for n, vals in levels]
        eff = srv.effective_options(declared, levels)
        eff = {k: v for k, v in eff.items() if srv.option_allowed(k) and srv.option_value_ok(str(v["value"]))}
        body = "# Written by tinyguy (options): repository / branch / copy values over the defaults.\n" + \
            "".join(f"{k}={v['value']}\n" for k, v in sorted(eff.items()))
        sd = srv.state_dir(self._home(u), p.name)
        run_as(u.unix, u_write, str(sd / "options.env"), body, 0o600, timeout=30)
        return eff

    def op_options_get(self, req: dict) -> dict:
        u, p, copy, facts = self._copy_and_project(req)
        d = self._options()
        declared, err, branch = facts.get("declared") or {}, facts.get("error", ""), facts.get("branch", "")
        levels = self.option_levels(d, p.repo, branch, u.unix, p.name)
        return {"ok": True, "repo": p.repo, "branch": branch, "declared": declared, "error": err,
                "levels": dict(zip(("repo", "branch", "copy"), (vals for _, vals in levels))),
                "effective": srv.effective_options(declared, levels),
                "may_set_shared": self._may_set_shared(u, p)}

    @staticmethod
    def _may_set_shared(u: usr.User, p: cfg.Project) -> bool:
        """Repository and branch values reach everyone's copies of the repository (every
        project made from it, whoever added it): admins only."""
        return u.is_admin

    def op_options_set(self, req: dict) -> dict:
        u, p, copy, facts = self._copy_and_project(req)
        level = str(req.get("level", ""))
        key = str(req.get("key", "")).strip()
        value = req.get("value")
        if level not in ("repo", "branch", "copy"):
            raise Refused("level must be repo, branch or copy")
        if not srv.option_name_ok(key):
            raise Refused("names are UPPER_CASE letters, digits and _ (and not one Tiny Guy sets itself, like PORT)")
        if not srv.option_allowed(key):
            raise Refused(f"{key} changes how programs start (a loader, hook or tool setting), so it can't be an option")
        declared = facts.get("declared") or {}
        if level != "copy":
            if not self._may_set_shared(u, p):
                raise Refused("repository and branch values reach everyone's copies: admins set them")
            if key not in declared:
                raise Refused(f"{key} isn't declared in the repository's .tinyguy.toml [options]; "
                              "set undeclared variables on your own copy")
            if (facts.get("repo") or "").lower() != p.repo.lower():
                raise Refused(f"your copy of {p.name} isn't a clone of {p.repo} (its origin is "
                              f"{facts.get('repo') or 'not set'})")
        if value is not None:
            value = str(value)
            if not srv.option_value_ok(value):
                raise Refused("a value is one line of text, up to 500 characters, with no control characters")
            o = declared.get(key)
            if o and o["type"] in ("bool", "choice") and value not in o["choices"]:
                raise Refused(f"{key} is one of: {', '.join(o['choices'])}")
        d = self._options()
        branch = facts.get("branch", "")
        if level == "repo":
            bucket = d["repo"].setdefault(self.repo_key(d["repo"], p.repo), {})
        elif level == "branch":
            if not branch:
                raise Refused("this copy isn't on a branch")
            bucket = d["branch"].setdefault(self.repo_key(d["branch"], p.repo), {}).setdefault(branch, {})
        else:
            bucket = d["copy"].setdefault(u.unix, {}).setdefault(p.name, {})
        if value is None:
            bucket.pop(key, None)
        else:
            bucket[key] = value
        self._save_options(d)
        # every copy whose options this changes: yours, or (repo / branch) everyone's copies of
        # it; each read and written as its person
        if not self.dry_run:
            for other in self.registry().users:
                if other.status != "active" or not account_exists(other.unix) or (level == "copy" and other.unix != u.unix):
                    continue
                home = self._home(other)
                try:
                    theirs = self._list(other).copies_of(p.repo)
                except Refused as e:
                    log.warning("options for %s: %s", other.unix, e)
                    continue
                for q in theirs:
                    if level == "copy" and q.name != p.name:
                        continue
                    c2 = home / "projects" / q.name
                    try:
                        f2 = self._copy_facts(other, c2)
                        if f2.get("git") and (level != "branch" or f2.get("branch") == branch):
                            self.write_options_env(other, q, c2, d, f2)
                    except (AsUserError, Refused, OSError) as e:
                        log.warning("options for %s/%s: %s", other.unix, q.name, e)
        # the key only: values can be private
        audit("option", f"{level}={p.repo}{'@' + branch if level == 'branch' else ''}{'/' + p.name if level == 'copy' else ''} "
                        f"{key} {'cleared' if value is None else 'set'}", u.login)
        restart = (declared.get(key) or {}).get("restart", "")
        return {"ok": True, "restart": restart}

    def op_recipe(self, req: dict) -> dict:
        """How a repository runs, from the person's own copy of it (any of them)."""
        u = self._active(req)
        repo = str(req.get("repo", ""))
        c = self.config()
        if repo.lower() not in {r.lower() for r in self._known_repos(u, c)}:
            raise Refused(f"{repo} isn't on this server's list")
        names = [p.name for p in self._list(u, c).copies_of(repo)]
        if self.dry_run:
            return {"ok": True, "repo": repo, "from": names[0] if names else "",
                    "describe": srv.describe(Path("/nonexistent"))}
        have = self._copies_present(u, names)
        if not have:
            return {"ok": True, "repo": repo, "from": "", "note": "Get a copy first: the settings are worked out from it."}
        r = as_user(u.unix, ["python3", "-m", "tinyguy.serve", "describe", have[0]], timeout=90,
                    extra_env={"PYTHONPATH": str(cfg.REPO_ROOT / "lib")})
        try:
            d = json.loads(r.stdout)
        except ValueError:
            raise Refused("couldn't read its settings: " + (r.stderr.strip().splitlines() or ["?"])[-1][:200]) from None
        return {"ok": True, "repo": repo, "from": have[0], "describe": d, "doppler": self.doppler_repo_state(c, u, repo)}

    # ----------------------------------------------------------- admin
    # ----------------------------------------------------------- Doppler tokens
    # A token is its own thing: a name, an owner, private or shared, and the
    # repositories it's applied to (any on the list). Values live in
    # /etc/tinyguy/doppler/tokens/<id>: a private one is readable by its owner only,
    # a shared one by the dev group (every account). Each person's account has a link
    # per repository, ~/.config/tinyguy/doppler/<owner>__<repo>.token, pointing at the
    # token their copies use: their own token applied to it (newest first), else a
    # shared one (newest first). Copies, Claude and terminals just read that link.
    def _tdir(self) -> Path:
        return srv.DOPPLER_DIR / "tokens"

    def _tmeta(self) -> Path:
        return srv.DOPPLER_DIR / "tokens.json"

    def _tokens(self) -> dict:
        try:
            d = json.loads(self._tmeta().read_text())
        except (OSError, ValueError):
            d = {}
        return d if isinstance(d, dict) else {}

    def _save_tokens(self, d: dict) -> None:
        f = self._tmeta()
        f.parent.mkdir(parents=True, exist_ok=True)
        tmp = f.with_suffix(".tmp")
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        with os.fdopen(fd, "w") as fh:
            fh.write(json.dumps(d, indent=1, sort_keys=True))
        os.replace(tmp, f)

    def _prepare_dirs(self) -> int:
        gid = grp.getgrnam(DEV_GROUP).gr_gid
        for d in (srv.DOPPLER_DIR, self._tdir()):
            d.mkdir(mode=0o750, parents=True, exist_ok=True)
            os.chown(d, 0, gid)
            os.chmod(d, 0o750)
        return gid

    def _write_value(self, tid: str, value: str, shared: bool, owner_unix: str) -> None:
        """The token's value file: shared -> root:dev 640; private -> owner, 600."""
        gid = self._prepare_dirs()
        f = self._tdir() / tid
        if value:
            tmp = f.with_suffix(".tmp")
            fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
            with os.fdopen(fd, "w") as fh:
                fh.write(value.strip() + "\n")
            os.replace(tmp, f)
        if shared:
            os.chown(f, 0, gid)
            os.chmod(f, 0o640)
        else:
            pw = pwd.getpwnam(owner_unix)
            os.chown(f, pw.pw_uid, pw.pw_gid)
            os.chmod(f, 0o600)

    def _resolve(self, tokens: dict, login: str, repo: str) -> str:
        mine = [t for t in tokens.values() if repo in t["repos"] and t["owner"].lower() == login.lower()]
        shared = [t for t in tokens.values() if repo in t["repos"] and t["shared"] and t["owner"].lower() != login.lower()]
        for group in (mine, shared):
            if group:
                return max(group, key=lambda t: t["created"])["id"]
        return ""

    def _relink(self, c: cfg.Config, tokens: dict | None = None) -> None:
        """Point every active person's per-repository links at the token their copies use."""
        if self.dry_run:
            return
        tokens = self._tokens() if tokens is None else tokens
        tdir = str(self._tdir())
        for u in self.registry().users:
            if u.status != "active" or not account_exists(u.unix):
                continue
            want = {}
            for repo in self._known_repos(u, c):
                tid = self._resolve(tokens, u.login, repo)
                if tid:
                    want[repo.replace("/", "__") + ".token"] = f"{tdir}/{tid}"
            try:                        # their ~/.config/tinyguy/doppler, as them
                run_as(u.unix, u_relink, str(self._home(u) / ".config" / "tinyguy" / "doppler"), want, tdir + "/",
                       timeout=30)
            except AsUserError as e:
                log.warning("Doppler links for %s: %s", u.unix, e)

    def _migrate_doppler(self, c: cfg.Config) -> dict:
        """Tokens kept the earlier way (one per person per repository, or one shared per
        repository) become tokens like any other, once."""
        tokens = self._tokens()
        if self.dry_run:
            return tokens
        changed = False
        reg = self.registry()
        in_use = self._repos_in_use(c)
        for old in sorted(srv.DOPPLER_DIR.glob("*__*.token")):          # shared per repository
            repo = old.name[:-6].replace("__", "/", 1)
            try:
                meta = json.loads(old.with_suffix(".json").read_text())
            except (OSError, ValueError):
                meta = {}
            owner = meta.get("by") or next((u.login for u in reg.users if u.role == "admin"), "")
            ou = reg.by_login(owner)
            tid = secrets.token_hex(6)
            tokens[tid] = {"id": tid, "name": f"{repo.split('/')[1]} (shared)", "owner": owner,
                           "owner_unix": ou.unix if ou else c.admin_account, "shared": True, "repos": [repo],
                           "created": int(meta.get("at", time.time()))}
            self._write_value(tid, old.read_text(), True, "")
            old.unlink()
            old.with_suffix(".json").unlink(missing_ok=True)
            changed = True
        for u in reg.users:                                                # each person's own
            if u.status != "active" or not account_exists(u.unix):
                continue
            known = set(in_use)
            # read as them: only files they can read themselves
            d = self._home(u) / ".config" / "tinyguy" / "doppler"
            try:
                found = run_as(u.unix, u_read_files, str(d), "*__*.token", timeout=30)
            except AsUserError as e:
                log.warning("Doppler tokens of %s: %s", u.unix, e)
                continue
            for fname, value, mtime in found:
                repo = fname[:-6].replace("__", "/", 1)
                if repo not in known or not DOPPLER_TOKEN_RE.fullmatch(value.strip()):
                    continue
                tid = secrets.token_hex(6)
                tokens[tid] = {"id": tid, "name": repo.split("/")[1], "owner": u.login, "owner_unix": u.unix,
                               "shared": False, "repos": [repo], "created": int(mtime)}
                self._write_value(tid, value, False, u.unix)
                run_as(u.unix, u_unlink, str(d / fname), timeout=30)
                changed = True
        if changed:
            self._save_tokens(tokens)
            audit("doppler-migrate", f"tokens={len(tokens)}", "tinyguy")
        return tokens

    def _repo_refs(self, c: cfg.Config) -> dict:
        """Each repository in use on this machine (lists.repos_in_use) -> the Doppler
        project/configs it reads: from any copy of it on any person's list (the machine
        account's too), each person's read as them."""
        out: dict[str, list[str]] = {r: [] for r in self._repos_in_use(c)}
        key = {r.lower(): r for r in out}
        accounts = [u.unix for u in self.registry().users if u.status == "active" and account_exists(u.unix)]
        if account_exists(c.admin_account):
            accounts.append(c.admin_account)
        for unix in accounts:
            if all(out.values()):
                break
            try:
                todo = [p for p in self._list(unix).copies if p.repo.lower() in key and not out[key[p.repo.lower()]]]
            except Refused as e:
                log.warning("Doppler references in %s's copies: %s", unix, e)
                continue
            if not todo:
                continue
            try:
                refs = run_as(unix, u_doppler_refs, str(self._home(unix)), [p.name for p in todo], timeout=60)
            except AsUserError as e:
                log.warning("Doppler references in %s's copies: %s", unix, e)
                continue
            for p in todo:
                r = key[p.repo.lower()]
                if not out[r] and refs.get(p.name):
                    out[r] = [x for x in refs[p.name] if isinstance(x, str)]
        return out

    def _check(self, u: usr.User, value: str, repos: list[str], refs: dict) -> dict:
        """Can this token read what each repository reads? {repo: {ref: can read | no access}}."""
        out = {}
        for repo in repos:
            res = {}
            for ref in refs.get(repo, []):
                proj, conf = ref.split("/", 1)
                r = as_user(u.unix, ["doppler", "secrets", "--project", proj, "--config", conf, "--only-names",
                                     "--json", "--no-check-version"], timeout=30, extra_env={"DOPPLER_TOKEN": value})
                res[ref] = "can read" if r.returncode == 0 else "no access"
            out[repo] = res
        return out

    def _public(self, t: dict, login: str, role: str) -> dict:
        mine = t["owner"].lower() == login.lower()
        return {k: t[k] for k in ("id", "name", "owner", "shared", "repos", "created")} | {
            "mine": mine, "can_edit": mine, "can_delete": mine or role == "admin"}

    def op_doppler_list(self, req: dict) -> dict:
        c = self.config()
        u = self._active(req)
        role = "admin" if req.get("role") == "admin" else u.role
        tokens = self._migrate_doppler(c)
        self._relink(c, tokens)
        visible = [self._public(t, u.login, role) for t in tokens.values()
                   if t["shared"] or t["owner"].lower() == u.login.lower() or role == "admin"]
        visible.sort(key=lambda t: (not t["mine"], t["name"].lower()))
        refs = self._repo_refs(c) if not self.dry_run else {}
        using = {repo: self._resolve(tokens, u.login, repo) for repo in self._known_repos(u, c)}
        return {"ok": True, "tokens": visible, "repos": [{"repo": r, "doppler": refs.get(r, []), "using": using[r]}
                                                         for r in sorted(using)]}

    def _clean_repos(self, c: cfg.Config, u: usr.User, repos, keep=()) -> list[str]:
        """The repositories a token is applied to: each one this server knows for them (or
        already in <keep>, the token's own: a repository since removed from the catalog
        stays), in its known spelling."""
        known = {r.lower(): r for r in [*keep, *self._known_repos(u, c)]}
        if not isinstance(repos, list):
            raise Refused("repos must be a list")
        out = []
        for r in repos:
            k = str(r).lower()
            if k not in known:
                raise Refused(f"{r} isn't on this server's list")
            if known[k] not in out:
                out.append(known[k])
        return out

    def op_doppler_add(self, req: dict) -> dict:
        c = self.config()
        u = self._active(req)
        name = str(req.get("name", "")).strip()
        value = str(req.get("token", "")).strip()
        shared = bool(req.get("shared"))
        if not NAME_RE.fullmatch(name) or len(name) > 60:
            raise Refused("give it a name (one line, up to 60 characters)")
        if not DOPPLER_TOKEN_RE.fullmatch(value):
            raise Refused("that isn't a Doppler token (a service token starts with dp.st.)")
        repos = self._clean_repos(c, u, req.get("repos", []))
        if self.dry_run:
            return {"ok": True, "id": "dry", "check": {}}
        r = as_user(u.unix, ["doppler", "me", "--json", "--no-check-version"], timeout=30, extra_env={"DOPPLER_TOKEN": value})
        if r.returncode:
            raise Refused("Doppler didn't accept that token: " + (r.stderr.strip().splitlines() or ["?"])[-1][:200])
        check = self._check(u, value, repos, self._repo_refs(c))
        bad = [f"{repo}: {ref}" for repo, res in check.items() for ref, v in res.items() if v != "can read"]
        if bad:
            raise Refused("that token can't read " + "; ".join(bad))
        tokens = self._migrate_doppler(c)
        tid = secrets.token_hex(6)
        tokens[tid] = {"id": tid, "name": name, "owner": u.login, "owner_unix": u.unix, "shared": shared,
                       "repos": repos, "created": int(time.time())}
        self._write_value(tid, value, shared, u.unix)
        self._save_tokens(tokens)
        self._relink(c, tokens)
        audit("doppler-add", f"id={tid} name={name} shared={shared} repos={','.join(repos)}", u.login)
        return {"ok": True, "id": tid, "check": check}

    def op_doppler_update(self, req: dict) -> dict:
        c = self.config()
        u = self._active(req)
        tokens = self._migrate_doppler(c)
        t = tokens.get(str(req.get("id", "")))
        if not t:
            raise Refused("no such token")
        if t["owner"].lower() != u.login.lower():
            raise Refused("only its owner can change a token")
        check = {}
        if "name" in req:
            name = str(req["name"]).strip()
            if not NAME_RE.fullmatch(name) or len(name) > 60:
                raise Refused("give it a name (one line, up to 60 characters)")
            t["name"] = name
        if "repos" in req:
            repos = self._clean_repos(c, u, req["repos"], keep=t["repos"])
            added = [r for r in repos if r not in t["repos"]]
            if added and not self.dry_run:
                value = (self._tdir() / t["id"]).read_text().strip()
                check = self._check(u, value, added, self._repo_refs(c))
                bad = [f"{repo}: {ref}" for repo, res in check.items() for ref, v in res.items() if v != "can read"]
                if bad:
                    raise Refused("that token can't read " + "; ".join(bad))
            t["repos"] = repos
        if "shared" in req and bool(req["shared"]) != t["shared"]:
            t["shared"] = bool(req["shared"])
            if not self.dry_run:
                self._write_value(t["id"], "", t["shared"], t["owner_unix"])
        if not self.dry_run:
            self._save_tokens(tokens)
            self._relink(c, tokens)
        audit("doppler-update", f"id={t['id']} name={t['name']} shared={t['shared']} repos={','.join(t['repos'])}", u.login)
        return {"ok": True, "check": check}

    def op_doppler_delete(self, req: dict) -> dict:
        c = self.config()
        u = self._active(req)
        tokens = self._migrate_doppler(c)
        t = tokens.get(str(req.get("id", "")))
        if not t:
            raise Refused("no such token")
        if t["owner"].lower() != u.login.lower() and req.get("role") != "admin":
            raise Refused("only its owner or an admin can delete a token")
        tokens.pop(t["id"])
        if not self.dry_run:
            (self._tdir() / t["id"]).unlink(missing_ok=True)
            self._save_tokens(tokens)
            self._relink(c, tokens)
        audit("doppler-delete", f"id={t['id']} name={t['name']} owner={t['owner']}", u.login)
        return {"ok": True}

    def doppler_repo_state(self, c: cfg.Config, u: usr.User, repo: str) -> dict:
        """What the repository reads from Doppler, and which token this person's copies use."""
        if self.dry_run:
            return {"refs": [], "using": None}
        names = [p.name for p in self._list(u, c).copies_of(repo)]
        found = run_as(u.unix, u_doppler_refs, str(self._home(u)), names, timeout=60)
        refs = next((found[n] for n in names if n in found), [])
        tokens = self._migrate_doppler(c)
        tid = self._resolve(tokens, u.login, repo)
        t = tokens.get(tid)
        return {"refs": refs, "using": {"id": t["id"], "name": t["name"], "owner": t["owner"], "shared": t["shared"],
                                        "mine": t["owner"].lower() == u.login.lower()} if t else None}

    # ----------------------------------------------------------- secrets
    # The values of the secrets a repository's .tinyguy.toml declares ([secrets]). A person's
    # own values: SECRETS_DIR/people/<account>.json (root, 600, in a folder only root opens).
    # Shared values, set by admins for everyone's copies of a repository:
    # SECRETS_DIR/shared/<owner>__<repo>.json (root:dev 640). A copy uses yours, else the shared
    # one. Each copy gets its repository's in its state folder (serve.SECRETS_FILE, written as
    # the person, 600) when its site starts and whenever a value changes. Folders are made
    # when first used. Values are never logged, listed or shown again.
    @staticmethod
    def _sec_key(repo: str) -> str:
        return repo.replace("/", "__")

    def _sec_mine_file(self, unix: str) -> Path:
        return SECRETS_DIR / "people" / f"{unix}.json"

    def _sec_shared_file(self, repo: str) -> Path:
        return SECRETS_DIR / "shared" / f"{self._sec_key(repo)}.json"

    @staticmethod
    def _sec_read(f: Path) -> dict:
        try:
            d = json.loads(f.read_text())
        except (OSError, ValueError):
            return {}
        return d if isinstance(d, dict) else {}

    def _sec_prepare(self) -> int:
        """SECRETS_DIR and shared/: root:dev 750; people/: root, 700."""
        gid = grp.getgrnam(DEV_GROUP).gr_gid
        for d, group, mode in ((SECRETS_DIR, gid, 0o750), (SECRETS_DIR / "shared", gid, 0o750),
                               (SECRETS_DIR / "people", 0, 0o700)):
            d.mkdir(mode=mode, parents=True, exist_ok=True)
            os.chown(d, 0, group)
            os.chmod(d, mode)
        return gid

    def _sec_write(self, f: Path, d: dict, shared: bool) -> None:
        """Replace the file at once (a file beside it, renamed): shared root:dev 640, a
        person's root 600. An empty one is removed."""
        gid = self._sec_prepare()
        if not d:
            f.unlink(missing_ok=True)
            return
        tmp = f.with_name(f".{f.name}.tmp")
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        with os.fdopen(fd, "w") as fh:
            fh.write(json.dumps(d, indent=1, sort_keys=True))
        os.chown(tmp, 0, gid if shared else 0)
        os.chmod(tmp, 0o640 if shared else 0o600)
        os.replace(tmp, f)

    def secret_values(self, unix: str, repo: str) -> dict[str, str]:
        """What a person's copies of a repository get: the shared values, then their own over them."""
        out = {k: v.get("value", "") for k, v in self._sec_read(self._sec_shared_file(repo)).items()
               if isinstance(v, dict)}
        mine = self._sec_read(self._sec_mine_file(unix)).get(repo) or {}
        out.update({k: v.get("value", "") for k, v in mine.items() if isinstance(v, dict)})
        return {k: v for k, v in out.items() if srv.option_allowed(k) and isinstance(v, str) and srv.secret_value_ok(v)}

    def write_secrets_env(self, u: usr.User, repo: str, copy_name: str) -> None:
        """The values for the copy's repository -> its state folder (theirs, 600). copy_env
        takes only the names the copy's own .tinyguy.toml declares."""
        if self.dry_run:
            return
        values = self.secret_values(u.unix, repo)
        body = "# Written by tinyguy (secrets): your values for this repository, else the shared ones.\n" + \
            "".join(f"{k}={v}\n" for k, v in sorted(values.items()))
        run_as(u.unix, u_write, str(srv.state_dir(self._home(u), copy_name) / srv.SECRETS_FILE), body, 0o600,
               timeout=30)

    def _sec_apply(self, repo: str, only: usr.User | None = None) -> None:
        """Write the copies' values again: one person's copies of the repository, or everyone's."""
        if self.dry_run:
            return
        c = self.config()
        for other in self.registry().users:
            if other.status != "active" or not account_exists(other.unix) or (only and other.unix != only.unix):
                continue
            names = [p.name for p in self._list(other, c).copies_of(repo)]
            try:
                for n in self._copies_present(other, names):
                    self.write_secrets_env(other, repo, n)
            except (AsUserError, Refused, OSError) as e:
                log.warning("secrets for %s/%s: %s", other.unix, repo, e)

    def _sec_declared(self, u: usr.User, c: cfg.Config) -> dict:
        """{repo: {"secrets": {NAME: description}, "doppler": {names your Doppler token supplies}}}
        for the repositories this server knows for you: from your copies, read as you; for a
        repository you have no copy of, from someone else's."""
        out: dict[str, dict] = {}
        if self.dry_run:
            return out
        known = {r.lower() for r in self._known_repos(u, c)}
        accounts = [u] + [x for x in self.registry().users if x.unix != u.unix and x.status == "active"]
        for who in accounts:
            by_repo: dict[str, list[str]] = {}
            for p in self._list(who, c).copies:
                if p.repo.lower() in known and p.repo not in out:
                    by_repo.setdefault(p.repo, []).append(p.name)
            todo = [n for names in by_repo.values() for n in names]
            if not todo or not account_exists(who.unix):
                continue
            try:
                found = run_as(who.unix, u_secret_decls, str(self._home(who)), todo, timeout=60)
            except AsUserError as e:
                log.warning("secrets declared in %s's copies: %s", who.unix, e)
                continue
            for repo, names in by_repo.items():
                for n in names:
                    x = found.get(n)
                    if not isinstance(x, dict) or not isinstance(x.get("secrets"), dict):
                        continue
                    d = out.setdefault(repo, {"secrets": {}, "doppler": set()})
                    for k, v in x["secrets"].items():
                        d["secrets"].setdefault(k, str(v))
                    if who.unix == u.unix:          # yours only: what your token supplies
                        d["doppler"] |= {k for k in x.get("doppler") or [] if isinstance(k, str)}
        return out

    def op_secrets_list(self, req: dict) -> dict:
        u = self._active(req)
        c = self.config()
        admin = self._gh_is_admin(req, u)
        declared = self._sec_declared(u, c)
        mine = self._sec_read(self._sec_mine_file(u.unix))
        repos = []
        for repo in sorted(declared):
            shared = self._sec_read(self._sec_shared_file(repo))
            own = mine.get(repo) or {}
            items = []
            for name, desc in declared[repo]["secrets"].items():
                m, s = own.get(name), shared.get(name)
                m = {"at": m.get("at", 0)} if isinstance(m, dict) else None
                s = {"at": s.get("at", 0), "by": s.get("by", ""),
                     "mine": str(s.get("by", "")).lower() == u.login.lower()} if isinstance(s, dict) else None
                dop = name in declared[repo]["doppler"]
                items.append({"name": name, "description": desc, "mine": m, "shared": s, "doppler": dop,
                              "using": "mine" if m else "shared" if s else "doppler" if dop else ""})
            repos.append({"repo": repo, "secrets": items})
        return {"ok": True, "admin": admin, "repos": repos}

    def _sec_request(self, req: dict) -> tuple[usr.User, str, str, bool]:
        """(you, the repository, the secret's name, shared): the name must be one the
        repository declares, and shared values are for admins."""
        u = self._active(req)
        c = self.config()
        shared = bool(req.get("shared"))
        if shared and not self._gh_is_admin(req, u):
            raise Refused("shared values reach everyone's copies: admins set them")
        known = {r.lower(): r for r in self._known_repos(u, c)}
        repo = known.get(str(req.get("repo", "")).lower())
        if not repo:
            raise Refused(f"{req.get('repo', '')} isn't on this server's list")
        name = str(req.get("name", "")).strip()
        if not srv.option_allowed(name):
            raise Refused(f"{name} isn't a secret's name")
        if not self.dry_run and name not in (self._sec_declared(u, c).get(repo) or {}).get("secrets", {}):
            raise Refused(f"{repo} doesn't declare {name} in its .tinyguy.toml [secrets]")
        return u, repo, name, shared

    def _sec_change(self, u: usr.User, repo: str, name: str, shared: bool, entry: dict | None) -> None:
        """Set (entry) or remove (None) one value, then write the copies it reaches."""
        if shared:
            f = self._sec_shared_file(repo)
            d = self._sec_read(f)
            if entry is None:
                d.pop(name, None)
            else:
                d[name] = entry
        else:
            f = self._sec_mine_file(u.unix)
            d = self._sec_read(f)
            vals = d.setdefault(repo, {})
            if entry is None:
                vals.pop(name, None)
            else:
                vals[name] = entry
            if not vals:
                d.pop(repo)
        self._sec_write(f, d, shared)
        self._sec_apply(repo, None if shared else u)

    def op_secrets_set(self, req: dict) -> dict:
        u, repo, name, shared = self._sec_request(req)
        value = str(req.get("value", "")).strip()
        if not srv.secret_value_ok(value):
            raise Refused("a value is one line, 1 to 4096 characters, with no control characters "
                          "(encode a multi-line value, e.g. base64)")
        if not self.dry_run:
            entry = {"value": value, "at": int(time.time())}
            self._sec_change(u, repo, name, shared, {**entry, "by": u.login} if shared else entry)
        audit("secret", f"set repo={repo} name={name} {'shared' if shared else 'own'}", u.login)
        return {"ok": True}

    def op_secrets_remove(self, req: dict) -> dict:
        u, repo, name, shared = self._sec_request(req)
        if not self.dry_run:
            self._sec_change(u, repo, name, shared, None)
        audit("secret", f"remove repo={repo} name={name} {'shared' if shared else 'own'}", u.login)
        return {"ok": True}

    def op_secrets_share(self, req: dict) -> dict:
        """shared: your own value becomes the shared one (replacing any), else the shared
        value you set becomes yours only. Admins only."""
        u, repo, name, _ = self._sec_request({**req, "shared": True})
        to_shared = bool(req.get("shared"))
        if not self.dry_run:
            mine = (self._sec_read(self._sec_mine_file(u.unix)).get(repo) or {}).get(name)
            have = self._sec_read(self._sec_shared_file(repo)).get(name)
            if to_shared:
                if not isinstance(mine, dict):
                    raise Refused(f"you have no value of your own for {name}")
                self._sec_change(u, repo, name, True, {"value": mine.get("value", ""), "at": int(time.time()),
                                                       "by": u.login})
                self._sec_change(u, repo, name, False, None)
            else:
                if not isinstance(have, dict) or str(have.get("by", "")).lower() != u.login.lower():
                    raise Refused("only the admin who set a shared value can make it theirs only")
                self._sec_change(u, repo, name, False, {"value": have.get("value", ""), "at": int(time.time())})
                self._sec_change(u, repo, name, True, None)
        audit("secret", f"{'share' if to_shared else 'unshare'} repo={repo} name={name}", u.login)
        return {"ok": True}

    def op_list(self, req: dict) -> dict:
        self._admin(req)
        reg = self.registry()
        return {"users": [{k: v for k, v in asdict(u).items() if k != "invite_hash"} for u in reg.users],
                "mail": self.mail_ready()}

    def mail_ready(self) -> bool:
        return False if self.dry_run else mail.configured()

    def op_invite(self, req: dict) -> dict:
        actor = self._admin(req)
        c = self.config()
        reg = self.registry()
        u, code = reg.invite(str(req.get("login", "")), "",       # the account is always derived from the login
                             "admin" if req.get("admin") else "member", c.admin_account)
        if not self.dry_run:
            reg.save()
        audit("invite", f"login={u.login} account={u.unix} role={u.role}", actor)
        text = usr.invitation_text(c.dashboard_fqdn, u.login, code, expires=u.invite_expires)
        out = {"ok": True, "login": u.login, "account": u.unix, "role": u.role, "expires": u.invite_expires,
               "invitation": text, "mailed": False}
        if req.get("email"):
            if not EMAIL_RE.fullmatch(u.login):
                out["mail_error"] = f"{u.login} isn't an email address; copy the invitation instead"
            elif not self.mail_ready():
                out["mail_error"] = "this machine doesn't send mail yet (dev mail setup); copy the invitation instead"
            else:
                try:
                    mail.send([u.login], f"Your invitation to {c.dashboard_fqdn}",
                              text + f"\n(Sent for {actor} from {c.dashboard_fqdn}.)\n")
                    out["mailed"] = True
                    audit("invite-mailed", f"login={u.login}", actor)
                except mail.MailError as e:
                    out["mail_error"] = f"email failed: {e}"
        return out

    def op_set_role(self, req: dict) -> dict:
        actor = self._admin(req)
        reg = self.registry()
        u = reg.set_role(str(req.get("login", "")), str(req.get("new_role", "")))
        if not self.dry_run:
            reg.save()
        audit("role", f"login={u.login} role={u.role}", actor)
        return {"ok": True}

    def op_revoke(self, req: dict) -> dict:
        actor = self._admin(req)
        reg = self.registry()
        u = reg.revoke(str(req.get("login", "")))
        if not self.dry_run:
            reg.save()
        done = self.stop_person(u)
        audit("revoke", f"login={u.login} account={u.unix}: {'; '.join(done)}", actor)
        return {"ok": True, "done": done,
                "note": f"{u.unix}'s files are kept; their account is locked and nothing of theirs is running."}

    def stop_person(self, u: usr.User) -> list[str]:
        """A revoked person: their sites come off the edge, their shared Doppler tokens
        become private (other people's copies stop using them), and their account is
        locked with everything it runs stopped: the web terminal, clone jobs, lingering,
        their systemd user manager (Remote Control, sites, rootless Docker) and any other
        process. Invited and welcomed again (op_welcome), the account is unlocked and its
        user manager starts its enabled services; each site is routed again when started
        from the dashboard."""
        done = []
        c = self.config()
        d = self._serve_db()
        gone = sorted(k for k, s in d["sites"].items() if s.get("unix") == u.unix)
        if gone:
            for k in gone:
                d["sites"].pop(k)
            self._save_serve_db(d)
            self.write_routes(c, d)
            done.append(f"sites off: {', '.join(gone)}")
        tokens = self._tokens()
        shared = [t for t in tokens.values() if t.get("shared") and str(t.get("owner", "")).lower() == u.login.lower()]
        if shared:
            for t in shared:
                t["shared"] = False
            if not self.dry_run:
                for t in shared:
                    try:
                        self._write_value(t["id"], "", False, t["owner_unix"])
                    except (KeyError, OSError) as e:
                        log.warning("Doppler token %s: %s", t["id"], e)
                self._save_tokens(tokens)
                self._relink(c, tokens)
            done.append(f"Doppler tokens made private: {', '.join(t['name'] for t in shared)}")
        keys = sshkeys.read_keys(u.unix, self.ssh_keys_dir)
        if keys:
            sshkeys.write_keys(u.unix, [], self.ssh_keys_dir)
            audit("ssh-key", f"remove account={u.unix} " + " ".join(k.fingerprint for k in keys) + " (revoked)",
                  "revoke")
            done.append(f"SSH keys deleted: {len(keys)}")
        problem = self.ssh_sync("revoke")
        if problem:
            done.append(f"SSH: {problem}")
        with apitokens.LOCK:
            data = apitokens.load(self.api_tokens)
            gone = apitokens.forget_person(data, u.unix)
            if gone:
                apitokens.save(data, self.api_tokens)
                audit("api-token", f"revoke account={u.unix} " + " ".join(t["id"] for t in gone) + " (revoked)",
                      "revoke")
                done.append(f"API tokens deleted: {len(gone)}")
        if self.dry_run or not account_exists(u.unix):
            return done
        uid = pwd.getpwnam(u.unix).pw_uid
        for cmd in (["usermod", "--lock", "--expiredate", "1", u.unix],          # PAM refuses every later start
                    ["systemctl", "disable", "--now", f"tinyguy-term@{u.unix}.service"],
                    ["systemctl", "stop", f"tinyguy-clone-{u.unix}_*.service"],
                    ["systemctl", "stop", f"tinyguy-checks-{u.unix}_*.service"],
                    ["loginctl", "disable-linger", u.unix],
                    ["systemctl", "stop", f"user@{uid}.service"],
                    ["pkill", "-KILL", "-u", u.unix]):
            subprocess.run(cmd, check=False, capture_output=True, timeout=120)
        done.append("account locked; terminal, clone and check jobs, user services and processes stopped")
        return done

    # ----------------------------------------------------------- SSH for people (lib/tinyguy/sshkeys.py)
    def ssh_should(self) -> list[str]:
        """The accounts sshd should let in besides the machine account and root: while SSH for
        people is on, each active person with at least one key."""
        if not sshkeys.read_settings(self.ssh_settings).people:
            return []
        have = set(sshkeys.accounts_with_keys(self.ssh_keys_dir))
        return sorted(u.unix for u in self.registry().users if u.status == "active" and u.unix in have)

    def ssh_sync(self, actor: str) -> str:
        """30-tinyguy-people.conf written again for ssh_should(), checked, and sshd reloaded
        (sshkeys.apply). Returns "" or what went wrong (the previous file is then in place)."""
        want = self.ssh_should()
        before = sshkeys.current(self.ssh_conf)
        try:
            changed = sshkeys.apply(want, self.config().admin_account, self.sshd, self.ssh_conf, self.ssh_keys_dir)
        except sshkeys.SshdError as e:
            audit("ssh-allow", f"failed want={','.join(want) or '-'}: {e}", actor)
            return str(e)
        except OSError as e:
            audit("ssh-allow", f"failed want={','.join(want) or '-'}: {e}", actor)
            return f"the SSH settings weren't written: {e}"
        if changed:
            audit("ssh-allow", f"accounts={','.join(want) or '-'} before={','.join(before) or '-'}", actor)
        return ""

    def _ssh_host(self) -> str:
        """The host people log in to: the dashboard's name, which is the machine's tailnet address."""
        return self.config().dashboard_fqdn

    # ----------------------------------------------------------- personal API tokens (lib/tinyguy/apitokens.py)
    @staticmethod
    def _api_refusal(e: "apitokens.Refusal") -> dict:
        return {"ok": False, "code": e.code, "error": e.message}

    def op_api_token_check(self, req: dict) -> dict:
        """Every API call: whose token it is, and who the call runs as (Act-As). Each Act-As
        call is recorded in the audit log and in the person's "acted as you" list."""
        what = clean_label(req.get("what", ""), 200)
        with apitokens.LOCK:
            try:
                data = apitokens.load(self.api_tokens)
                out, rec = apitokens.check(data, req.get("token"), self.registry().users,
                                           str(req.get("act_as") or "")[:200],
                                           account_exists=(lambda unix: True) if self.dry_run else account_exists)
            except apitokens.Refusal as e:
                return self._api_refusal(e)
            changed = apitokens.touch(rec)
            a = out.get("acting_as")
            if a:
                apitokens.note_acted(data, a["account"], out["login"], what, rec["name"])
                changed = True
                text = f"api as={a['login']} op={what} by={out['login']} via token {rec['name']}"
                log.info("%s", text)
                subprocess.run(["logger", "-t", "tinyguy-users", "--", text], check=False, timeout=5)
            if changed:
                apitokens.save(data, self.api_tokens)
        return {"ok": True, **out}

    def op_api_tokens(self, req: dict) -> dict:
        """Settings → Personal → API tokens: their tokens (never a hash), and the last calls an
        admin made as them."""
        u = self._active(req)
        with apitokens.LOCK:
            try:
                data = apitokens.load(self.api_tokens)
            except apitokens.Refusal as e:
                return self._api_refusal(e)
        return {"ok": True, "tokens": apitokens.mine(data, u.unix), "acted": apitokens.acted(data, u.unix),
                "scopes": [s for s in apitokens.SCOPES if s != "admin" or u.is_admin],
                "default_days": apitokens.DEFAULT_DAYS, "max_days": apitokens.MAX_DAYS}

    def op_api_token_create(self, req: dict) -> dict:
        """A token for them: shown in this answer, once; only its hash is kept."""
        u = self._active(req)
        with apitokens.LOCK:
            try:
                data = apitokens.load(self.api_tokens)
                token, rec = apitokens.create(data, u.login, u.unix, u.is_admin, req.get("name"),
                                              req.get("scopes"), req.get("days"))
            except apitokens.Refusal as e:
                return self._api_refusal(e)
            apitokens.save(data, self.api_tokens)
        audit("api-token", f"create account={u.unix} id={rec['id']} name={clean_label(rec['name'])} "
                           f"scopes={','.join(rec['scopes'])} expires={rec['expires']}", u.login)
        return {"ok": True, "token": token, "info": apitokens.public(rec)}

    def op_api_token_revoke(self, req: dict) -> dict:
        u = self._active(req)
        with apitokens.LOCK:
            try:
                data = apitokens.load(self.api_tokens)
                rec = apitokens.revoke(data, u.unix, str(req.get("id", "")))
            except apitokens.Refusal as e:
                return self._api_refusal(e)
            apitokens.save(data, self.api_tokens)
        audit("api-token", f"revoke account={u.unix} id={rec['id']} name={clean_label(rec['name'])}", u.login)
        return {"ok": True}

    def op_ssh_keys(self, req: dict) -> dict:
        u = self._active(req)
        return {"ok": True, "enabled": sshkeys.read_settings(self.ssh_settings).people,
                "login": {"account": u.unix, "host": self._ssh_host()},
                "keys": [k.public() for k in sshkeys.read_keys(u.unix, self.ssh_keys_dir)]}

    def op_ssh_key_add(self, req: dict) -> dict:
        u = self._active(req)
        try:
            key = sshkeys.parse(req.get("key", ""), int(time.time()))
        except sshkeys.KeyError_ as e:
            raise Refused(str(e)) from None
        mine = sshkeys.read_keys(u.unix, self.ssh_keys_dir)
        owner = sshkeys.owner_of(key, self.ssh_keys_dir)
        if owner == u.unix:
            raise Refused("You added this key already. To log in from another device, make a key on that "
                          "device and paste its .pub file.")
        if owner:
            raise Refused("This key is on another person's account here. Each person logs in with a key of their "
                          "own: make a new key (Make a key, below) and paste its .pub file.")
        if len(mine) >= sshkeys.MAX_KEYS:
            raise Refused(f"You have {sshkeys.MAX_KEYS} keys, the most one person can have. Remove one you don't "
                          "use, then add this one.")
        sshkeys.write_keys(u.unix, [*mine, key], self.ssh_keys_dir)
        audit("ssh-key", f"add account={u.unix} {key.fingerprint} type={key.type}", u.login)
        out = {"ok": True, "key": key.public()}
        problem = self.ssh_sync(u.login)
        if problem:
            out["warning"] = f"The key is saved, but sshd's settings couldn't be changed to let you in: {problem}"
        return out

    def _ssh_remove(self, unix: str, kid: str, actor: str) -> dict:
        keys = sshkeys.read_keys(unix, self.ssh_keys_dir)
        gone = [k for k in keys if k.id == kid]
        if not gone:
            raise Refused("That key isn't there: it was removed already.")
        rest = [k for k in keys if k.id != kid]
        sshkeys.write_keys(unix, rest, self.ssh_keys_dir)
        audit("ssh-key", f"remove account={unix} {gone[0].fingerprint}", actor)
        out = {"ok": True}
        problem = self.ssh_sync(actor)
        if problem:
            out["warning"] = f"The key is removed, but sshd's settings couldn't be changed: {problem}"
        return out

    def op_ssh_key_remove(self, req: dict) -> dict:
        u = self._active(req)
        return self._ssh_remove(u.unix, str(req.get("id", "")), u.login)

    def op_ssh_get(self, req: dict) -> dict:
        """Settings → Machine → SSH for people: the switch, everyone's keys (each active person,
        and anyone else with a key file), and who sshd lets in now."""
        self._catalog_admin(req)        # an admin on the user list, not only in the request
        s = sshkeys.read_settings(self.ssh_settings)
        have = set(sshkeys.accounts_with_keys(self.ssh_keys_dir))
        allowed = sshkeys.current(self.ssh_conf)
        people = [{"login": u.login, "account": u.unix, "status": u.status, "allowed": u.unix in allowed,
                   "keys": [k.public() for k in sshkeys.read_keys(u.unix, self.ssh_keys_dir)]}
                  for u in sorted(self.registry().users, key=lambda x: x.login)
                  if u.status == "active" or u.unix in have]
        out = {"ok": True, "enabled": s.people, "changed_by": s.changed_by, "changed_at": s.changed_at,
               "host": self._ssh_host(), "allowed": allowed, "people": people}
        should = self.ssh_should()
        if allowed != should:
            out["problem"] = (f"sshd lets in {', '.join(allowed) or 'none of the people'}; it should let in "
                              f"{', '.join(should) or 'none of them'}. Saving the switch writes sshd's settings again.")
        return out

    def op_ssh_settings(self, req: dict) -> dict:
        actor = self._catalog_admin(req).login
        on = req.get("enabled")
        if not isinstance(on, bool):
            raise Refused("enabled must be true or false")
        before = sshkeys.read_settings(self.ssh_settings)
        sshkeys.write_settings(sshkeys.Settings(people=on, changed_by=actor, changed_at=int(time.time())),
                               self.ssh_settings)
        problem = self.ssh_sync(actor)
        if problem and on:            # nobody was let in: the switch goes back
            sshkeys.write_settings(before, self.ssh_settings)
            audit("ssh-settings", f"people=True refused: {problem}", actor)
            raise Refused(f"SSH for people stays {'on' if before.people else 'off'}: {problem}")
        audit("ssh-settings", f"people={on}", actor)
        out = {"ok": True, "enabled": on, "allowed": sshkeys.current(self.ssh_conf)}
        if problem:
            out["warning"] = problem
        return out

    def op_ssh_remove(self, req: dict) -> dict:
        actor = self._catalog_admin(req).login
        unix = str(req.get("account", ""))
        if not usr.UNIX_RE.fullmatch(unix):
            raise Refused("there is no such account")
        return self._ssh_remove(unix, str(req.get("id", "")), actor)

    # ----------------------------------------------------------- removing a copy, and cleanup
    # lib/tinyguy/cleanup.py: what blocks removing a copy and what it would lose (read as the
    # person, never kept), the teardown (as the person), the settings. Here: the requests, the
    # helper's own files (serve.json, options.json, the lists, the catalog, tokens, secrets).
    def _my_copy(self, req: dict) -> tuple[usr.User, cfg.Project, lists.PersonalList]:
        u = self._active(req)
        lst = self._list(u)
        name = str(req.get("name", ""))
        try:
            return u, lst.copy(name), lst
        except KeyError:
            raise Refused(f"you have no copy called {name} on your list") from None

    def _cleanup_public(self, removed_at: int = 0) -> dict:
        """Cleanup's settings for a person, and when it deletes a copy removed at
        <removed_at> (0: one removed now)."""
        s = cleanup.read_settings(self.cleanup_settings)
        due = cleanup.delete_on(removed_at or int(time.time()), s)
        return {"on": s.on, "grace_days": s.grace_days, "delete_on": due, "delete_day": cleanup.day(due)}

    def op_copy_check(self, req: dict) -> dict:
        """Remove my copy's dialog: what removing it would lose, read as them now (nothing is
        kept). Grouped by copy (one), then working folder, each branch, the stash."""
        u, p, lst = self._my_copy(req)
        w = lst.workspace_of(p.name)
        if self.dry_run:
            d = {"exists": True, "git": True, "blocked": False, "working": {"count": 0, "files": [], "truncated": False},
                 "branches": [], "stash": []}
        else:
            d = run_as(u.unix, cleanup.u_details, str(self._home(u)), p.name, timeout=180)
        copy = {"name": p.name, "repo": p.repo, "label": p.label, "group": w.label if w else "",
                "removed_at": p.removed_at, **d}
        return {"ok": True, "copies": [copy], "blocked": bool(d.get("blocked")),
                "cleanup": self._cleanup_public(p.removed_at)}

    def op_copy_blockers(self, req: dict) -> dict:
        """What blocks removing my copy, as counts only (cleanup.blockers): the API's answer to
        a refused removal, which an admin acting as them may see."""
        u, p, _ = self._my_copy(req)
        if self.dry_run:
            return {"ok": True, "exists": True, "git": True, "working": 0, "branches": {}, "stash": 0, "blocked": False}
        return {"ok": True, **run_as(u.unix, cleanup.u_blockers, str(self._home(u)), p.name, timeout=180)}

    def _git_item(self, req: dict, kinds: tuple[str, ...]) -> tuple[usr.User, cfg.Project, str, str]:
        u, p, _ = self._my_copy(req)
        kind, ref = str(req.get("kind", "")), str(req.get("ref", ""))
        if kind not in kinds:
            raise Refused(f"kind must be {' or '.join(kinds)}")
        if kind == "commit" and not cleanup.HASH_RE.fullmatch(ref) or kind == "stash" and not cleanup.STASH_RE.fullmatch(ref):
            raise Refused(f"{ref!r} isn't a {kind}")
        return u, p, kind, ref

    def op_copy_files(self, req: dict) -> dict:
        """A commit's (not on a remote) or a stash entry's files, read as them."""
        u, p, kind, ref = self._git_item(req, ("commit", "stash"))
        if self.dry_run:
            return {"ok": True, "files": [], "count": 0, "truncated": False}
        r = run_as(u.unix, cleanup.u_item_files, str(self._home(u)), p.name, kind, ref, timeout=120)
        if r.get("error"):
            raise Refused(r["error"])
        return {"ok": True, **r}

    def op_copy_diff(self, req: dict) -> dict:
        """One file's diff, read as them (at most cleanup.DIFF_LIMIT bytes; a binary file: its size)."""
        u, p, kind, ref = self._git_item(req, ("working", "commit", "stash"))
        path = str(req.get("path", ""))
        if self.dry_run:
            return {"ok": True, "path": path, "diff": "", "truncated": False}
        r = run_as(u.unix, cleanup.u_file_diff, str(self._home(u)), p.name, kind, ref, path, timeout=120)
        if r.get("error"):
            raise Refused(r["error"])
        return {"ok": True, **r}

    def _stop_copy_site(self, u: usr.User, name: str) -> None:
        """The copy's site off: its route, its service (whose stop takes its containers down),
        and its compose project's containers when the service wasn't running. Its port slot
        stays until cleanup deletes the copy."""
        c = self.config()
        d = self._serve_db()
        gone = [k for k, s in d["sites"].items() if s.get("unix") == u.unix and s.get("copy") == name]
        for k in gone:
            d["sites"].pop(k)
        if gone:
            self._save_serve_db(d)
            self.write_routes(c, d)
        if self.dry_run:
            return
        unit = f"tinyguy-serve@{name}.service"
        running = as_user(u.unix, ["systemctl", "--user", "is-active", "-q", unit], timeout=30).returncode == 0
        as_user(u.unix, ["bash", "-c", self.SERVE_SWITCH, "serve", name, "off"], timeout=240)
        if not running:
            as_user(u.unix, ["python3", "-m", "tinyguy.serve", "stop", name], timeout=300,
                    extra_env={"PYTHONPATH": str(cfg.REPO_ROOT / "lib")})

    def op_copy_remove(self, req: dict) -> dict:
        """Remove my copy: refused while anything in it would be lost (cleanup.blockers, read
        as them); else its site stops and the copy is marked on their list (removed_at).
        Cleanup deletes it once the grace period has passed; Keep unmarks it."""
        u, p, lst = self._my_copy(req)
        if p.removed_at:
            return {"ok": True, "removed_at": p.removed_at, "cleanup": self._cleanup_public(p.removed_at)}
        w = lst.workspace_of(p.name)
        if w is not None:
            raise Refused(f"{p.name} is in the group {w.label}: take it out of the group first")
        if not self.dry_run:
            home = self._home(u)
            if not self._kinds(u, [home / "projects" / p.name])[0]:
                raise Refused(f"you have no ~/projects/{p.name}: Remove from my list takes it off your list")
            b = run_as(u.unix, cleanup.u_blockers, str(home), p.name, timeout=180)
            if b.get("blocked"):
                return {"ok": False, "blocked": True,
                        "error": f"{p.name} has work that isn't on GitHub: check again to see it"}
        self._stop_copy_site(u, p.name)
        now = int(time.time())
        with self._changing_list(u) as box:
            box[0] = box[0].with_removed(p.name, now)
        audit("copy-remove", f"name={p.name} repo={p.repo} account={u.unix}", u.login)
        return {"ok": True, "removed_at": now, "cleanup": self._cleanup_public(now)}

    def op_copy_keep(self, req: dict) -> dict:
        """Keep: the removed mark comes off; the copy is theirs as before (its site starts
        again when they start it)."""
        u, p, _ = self._my_copy(req)
        if p.removed_at:
            with self._changing_list(u) as box:
                box[0] = box[0].with_removed(p.name, 0)
            audit("copy-keep", f"name={p.name} account={u.unix}", u.login)
        return {"ok": True}

    # ----------------------------------------------------------- a copy's git (lib/tinyguy/copygit.py), as the person
    def _git_copy(self, req: dict) -> tuple[usr.User, cfg.Project]:
        u, p, _ = self._my_copy(req)
        if p.removed_at:
            raise Refused(f"{p.name} is removed: Keep it first")
        if not self.dry_run and not self._kinds(u, [self._home(u) / "projects" / p.name / ".git"])[0]:
            raise Refused(f"you have no cloned ~/projects/{p.name}")
        return u, p

    @staticmethod
    def _git_result(r: dict) -> dict:
        if r.get("error"):
            raise Refused(r["error"])
        return {"ok": True, **r}

    def op_copies_git(self, req: dict) -> dict:
        u = self._active(req)
        if self.dry_run:
            return {"ok": True, "copies": {}}
        names = [p.name for p in self._list(u).copies]
        return {"ok": True, "copies": run_as(u.unix, copygit.u_overview, str(self._home(u)), names, timeout=120)}

    def op_git_status(self, req: dict) -> dict:
        u, p = self._git_copy(req)
        if self.dry_run:
            return {"ok": True, "branch": "main", "detached": False, "upstream": "", "ahead": 0, "behind": 0, "files": [],
                    "changed": 0, "truncated": False, "unpushed": {}, "stash": 0, "last_commit": {}}
        return self._git_result(run_as(u.unix, copygit.u_status, str(self._home(u)), p.name, timeout=60))

    def op_git_branch(self, req: dict) -> dict:
        u, p = self._git_copy(req)
        branch, start = str(req.get("branch", "")), str(req.get("from", "") or "")
        if self.dry_run:
            return {"ok": True, "branch": branch}
        r = self._git_result(run_as(u.unix, copygit.u_branch_create, str(self._home(u)), p.name, branch, start, timeout=130))
        audit("git-branch", f"name={p.name} branch={branch} from={start or '(here)'} account={u.unix}", u.login)
        return r

    def op_git_checkout(self, req: dict) -> dict:
        u, p = self._git_copy(req)
        branch = str(req.get("branch", ""))
        if self.dry_run:
            return {"ok": True, "branch": branch}
        r = self._git_result(run_as(u.unix, copygit.u_checkout, str(self._home(u)), p.name, branch, timeout=130))
        audit("git-checkout", f"name={p.name} branch={branch} account={u.unix}", u.login)
        return r

    def op_git_pull(self, req: dict) -> dict:
        u, p = self._git_copy(req)
        if self.dry_run:
            return {"ok": True, "branch": "main", "output": "", "changed": False}
        token = self._gh_ready(u, p.repo).get("GH_TOKEN", "")
        r = self._git_result(run_as(u.unix, copygit.u_pull, str(self._home(u)), p.name, token, timeout=620))
        audit("git-pull", f"name={p.name} account={u.unix}", u.login)
        return r

    def op_cleanup_get(self, req: dict) -> dict:
        """Settings → Machine → Cleanup: on or off, the grace period, the last run, and the
        copies waiting (account, copy, repository and when each is deleted; nothing of what
        the copies hold)."""
        self._admin(req)
        s = cleanup.read_settings(self.cleanup_settings)
        waiting = sorted(({"account": lst.unix, "copy": p.name, "repo": p.repo, "removed_at": p.removed_at,
                           "delete_on": cleanup.delete_on(p.removed_at, s),
                           "delete_day": cleanup.day(cleanup.delete_on(p.removed_at, s))}
                          for lst in lists.every_list(self.lists_dir) for p in lst.removed),
                         key=lambda x: (x["delete_on"], x["account"], x["copy"]))
        return {"ok": True, "on": s.on, "grace_days": s.grace_days, "default_grace_days": cleanup.GRACE_DAYS,
                "max_grace_days": cleanup.MAX_GRACE_DAYS, "changed_by": s.changed_by, "changed_at": s.changed_at,
                "waiting": waiting, "last": cleanup.read_last(self.cleanup_last)}

    def op_cleanup_settings(self, req: dict) -> dict:
        actor = self._admin(req)
        s = cleanup.read_settings(self.cleanup_settings)
        on = s.on if req.get("on") is None else req["on"]
        days = s.grace_days if req.get("grace_days") is None else req["grace_days"]
        if not isinstance(on, bool):
            raise Refused("on must be true or false")
        if not isinstance(days, int) or isinstance(days, bool) or not 1 <= days <= cleanup.MAX_GRACE_DAYS:
            raise Refused(f"the grace period is 1 to {cleanup.MAX_GRACE_DAYS} days")
        new = cleanup.Settings(on=on, grace_days=days, changed_by=actor, changed_at=int(time.time()))
        cleanup.write_settings(new, self.cleanup_settings)
        audit("cleanup-settings", f"on={on} grace_days={days}", actor)
        return {"ok": True, "on": on, "grace_days": days}

    def op_cleanup_run(self, req: dict) -> dict:
        """Run cleanup now (an admin), or the daily run (tinyguy-cleanup.timer, connecting as
        root; only while cleanup is on). One run at a time."""
        scheduled = bool(req.get("scheduled"))
        if scheduled:
            if req.get("_peer_uid") != 0:
                raise Refused("only the daily cleanup timer starts a scheduled run")
            actor = "daily cleanup"
        else:
            actor = self._admin(req)
        if not self._cleanup_lock.acquire(blocking=False):
            raise Refused("cleanup is running already")
        try:
            report = self.cleanup_run(actor, scheduled)
        finally:
            self._cleanup_lock.release()
        return {"ok": True, "report": report}

    def cleanup_run(self, actor: str, scheduled: bool = False, now: int | None = None) -> dict:
        """Marked copies past their grace period, then leftovers, then removed catalog entries
        no copy is left of. The report names accounts, copies and repositories, never what
        the copies held; it is kept in cleanup.LAST for the Cleanup section."""
        s = cleanup.read_settings(self.cleanup_settings)
        now = int(time.time()) if now is None else now
        report: dict = {"started": int(time.time()), "by": actor, "scheduled": scheduled, "on": s.on,
                        "grace_days": s.grace_days, "removed": [], "kept": [], "waiting": [], "leftovers": [],
                        "catalog": [], "errors": []}
        if scheduled and not s.on:
            report["off"] = True
        else:
            for lst in lists.every_list(self.lists_dir):
                for p in lst.removed:
                    due = cleanup.delete_on(p.removed_at, s)
                    if due > now:
                        report["waiting"].append({"account": lst.unix, "copy": p.name, "repo": p.repo,
                                                  "delete_on": due, "delete_day": cleanup.day(due)})
                        continue
                    with self._change_lock:
                        self._collect(lst.unix, p.name, report, actor)
            self._leftovers(report, actor)
            with self._change_lock:
                self._tombstones(report, actor)
        report["finished"] = int(time.time())
        cleanup.write_last(report, self.cleanup_last)
        audit("cleanup-run", cleanup.summary(report), actor)
        return report

    def _teardown(self, unix: str, name: str, others: list[str], recheck: bool) -> dict:
        """cleanup.teardown as the person (their systemd running first, for their units and
        Docker), then the helper's own records of the copy (_release) once it is gone."""
        if self.dry_run:
            res = {"ok": True, "done": ["(dry run)"], "problems": []}
        else:
            try:
                self._linger(usr.User("", unix, "member", "active"))
            except (Refused, subprocess.SubprocessError, OSError) as e:
                log.warning("cleanup: %s's systemd: %s", unix, e)
            try:
                res = run_as(unix, cleanup.u_teardown, str(self._home(unix)), name, others, recheck, timeout=3600)
            except AsUserError as e:
                res = {"ok": False, "done": [], "problems": [str(e)]}
        if res.get("ok"):
            res["done"] = res.get("done", []) + self._release(unix, name)
        return res

    def _release(self, unix: str, name: str) -> list[str]:
        """The helper's own records of a deleted copy: its route and port slot (serve.json),
        its per-copy option values (options.json), its clone and checks jobs."""
        done = []
        d = self._serve_db()
        sites = [k for k, s in d["sites"].items() if s.get("unix") == unix and s.get("copy") == name]
        for k in sites:
            d["sites"].pop(k)
        slot = (d["slots"].get(unix) or {}).pop(name, None)
        if unix in d["slots"] and not d["slots"][unix]:
            d["slots"].pop(unix)
        if sites or slot is not None:
            self._save_serve_db(d)
            done.append("route and port slot released" if sites else "port slot released")
            if sites:
                self.write_routes(self.config(), d)
        o = self._options()
        if name in (o["copy"].get(unix) or {}):
            o["copy"][unix].pop(name)
            if not o["copy"][unix]:
                o["copy"].pop(unix)
            self._save_options(o)
            done.append("its option values deleted")
        if not self.dry_run:
            for unit in (self.clone_unit(unix, name), self.checks_unit(unix, name)):
                subprocess.run(["systemctl", "stop", unit], check=False, capture_output=True, timeout=60)
        return done

    def _collect(self, unix: str, name: str, report: dict, actor: str) -> None:
        """One marked copy past its grace period (the change lock held): checked again as its
        person, then deleted and taken off their list, or unmarked when work appeared."""
        try:
            lst = self._list(unix)
            p = lst.copy(name)
        except (Refused, KeyError):
            return
        if not p.removed_at:            # Keep, meanwhile
            return
        item = {"account": unix, "copy": name, "repo": p.repo}
        w = lst.workspace_of(name)
        if w is not None:
            report["errors"].append({**item, "error": f"it is in the group {w.label}"})
            return
        if unix not in self._working_accounts():
            report["errors"].append({**item, "error": f"{unix} isn't an active account here"})
            return
        res = self._teardown(unix, name, [x.name for x in lst.copies if x.name != name], recheck=True)
        if res.get("blocked"):
            with lists.locked(self.lists_dir):
                now = self._list(unix)
                if any(x.name == name and x.removed_at for x in now.copies):
                    lists.save(now.with_removed(name, 0), self.lists_dir)
            why = self.blocked_text(res["blocked"])
            report["kept"].append({**item, "reason": why})
            audit("cleanup-keep", f"account={unix} copy={name}: unmarked, {why}", actor)
            return
        if not res.get("ok"):
            report["errors"].append({**item, "error": "; ".join(res.get("problems") or ["it couldn't be deleted"])})
            return
        self._off_list(unix, name)
        report["removed"].append({**item, "done": res["done"]})
        audit("cleanup", f"account={unix} copy={name} repo={p.repo}: {'; '.join(res['done'])}", actor)

    def _working_accounts(self) -> list[str]:
        """The accounts cleanup works in: everyone active on the user list, and the machine
        account, whose Linux account exists. (A revoked person's account is locked and
        nothing of theirs runs; cleanup leaves it as it is.)"""
        names = [u.unix for u in self.registry().users if u.status == "active"] + [self.config().admin_account]
        return [n for n in dict.fromkeys(names) if self.dry_run or account_exists(n)]

    def _off_list(self, unix: str, name: str) -> None:
        with lists.locked(self.lists_dir):
            lst = self._list(unix)
            if any(x.name == name for x in lst.copies):
                lists.save(lst.without_copy(name), self.lists_dir)

    @staticmethod
    def blocked_text(b: dict) -> str:
        """What blocks deleting a copy, counted (no file names or commit subjects)."""
        parts = []
        if not b.get("git", True):
            parts.append("its folder isn't a git repository")
        if b.get("working"):
            parts.append(f"{b['working']} changed files")
        for br, n in (b.get("branches") or {}).items():
            parts.append(f"{n} commits on {br} not on GitHub")
        if b.get("stash"):
            parts.append(f"{b['stash']} stash entries")
        return "work appeared: " + ", ".join(parts) if parts else "work appeared"

    def _leftovers(self, report: dict, actor: str) -> None:
        """Copies whose ~/projects/<name> is gone but which still have a route, a port slot,
        a site or Remote Control unit, a state folder (and through it containers and volumes):
        cleaned with no grace period. A copy on its person's list stays there unless it is
        marked removed. Names of their groups are left alone."""
        db = self._serve_db()
        found: dict[str, dict[str, list[str]]] = {}
        for unix, slots in db["slots"].items():
            for n in slots or {}:
                found.setdefault(unix, {}).setdefault(n, []).append("port slot")
        for s in db["sites"].values():
            found.setdefault(str(s.get("unix", "")), {}).setdefault(str(s.get("copy", "")), []).append("route")
        working = self._working_accounts()
        for unix in working:
            if self.dry_run:
                continue
            try:
                r = run_as(unix, cleanup.u_leftover_names, str(self._home(unix)), timeout=60)
            except AsUserError as e:
                report["errors"].append({"account": unix, "copy": "", "error": f"leftovers: {e}"})
                continue
            for n, what in (r.get("names") or {}).items():
                found.setdefault(unix, {}).setdefault(n, []).extend(what)
        for unix, names in sorted(found.items()):
            names = {n: w for n, w in names.items() if cfg.NAME_RE.fullmatch(n)}
            if not names or not usr.UNIX_RE.fullmatch(unix):
                continue
            if not self.dry_run and not account_exists(unix):       # no account: only the helper's records
                with self._change_lock:
                    for n, what in sorted(names.items()):
                        done = self._release(unix, n)
                        if done:
                            report["leftovers"].append({"account": unix, "copy": n, "had": what,
                                                        "done": done + [f"there is no account {unix}"]})
                continue
            if unix not in working:            # a revoked person's: left as it is
                continue
            try:
                lst = self._list(unix)
            except Refused as e:
                report["errors"].append({"account": unix, "copy": "", "error": str(e)})
                continue
            groups = {w.name for w in lst.groups}
            todo = [n for n in sorted(names) if n not in groups]
            if not todo:
                continue
            present = set(todo) if self.dry_run else set(
                run_as(unix, cleanup.u_present, str(self._home(unix)), todo, timeout=60))
            for n in todo:
                if n in present:
                    continue
                if not self.dry_run and subprocess.run(["systemctl", "is-active", "-q", self.clone_unit(unix, n)],
                                                       check=False, timeout=10).returncode == 0:
                    continue
                item = {"account": unix, "copy": n, "had": sorted(set(names[n]))}
                with self._change_lock:
                    res = self._teardown(unix, n, [x.name for x in lst.copies if x.name != n], recheck=False)
                    if not res.get("ok"):
                        report["errors"].append({**item, "error": "; ".join(res.get("problems") or ["not cleaned"])})
                        continue
                    on_list = next((x for x in self._list(unix).copies if x.name == n), None)
                    if on_list is not None and on_list.removed_at:
                        self._off_list(unix, n)
                        res["done"].append("taken off the list (it was removed)")
                report["leftovers"].append({**item, "done": res["done"]})
                audit("cleanup-leftover", f"account={unix} copy={n} had={','.join(item['had'])}: {'; '.join(res['done'])}",
                      actor)

    def _tombstones(self, report: dict, actor: str) -> None:
        """Each removed catalog entry no copy is left of (not in lists.repos_in_use, read
        from every list; a list that can't be read stops this step): its machine-level
        settings, then its catalog.d file. Doppler and GitHub tokens stay; the repository
        comes off their repositories."""
        c = self.config()
        try:
            in_use = {r.lower() for r in lists.repos_in_use(c, self.lists_dir, strict=True)}
        except lists.ListError as e:
            report["errors"].append({"account": "", "copy": "", "error": f"removed catalog entries not cleaned: {e}"})
            return
        for e in c.catalog:
            if not e.removed or e.read_only or e.repo.lower() in in_use:
                continue
            done = self.forget_repo(e.repo)
            cfg.catalog_file(e.repo, self.catalog_d).unlink(missing_ok=True)
            done.append("its catalog entry deleted")
            report["catalog"].append({"repo": e.repo, "done": done})
            audit("catalog-forget", f"repo={e.repo}: {'; '.join(done)}", actor)

    def forget_repo(self, repo: str) -> list[str]:
        """A repository nothing on the machine is for any more: its repository and branch
        option values, its shared secret values and everyone's own values for it, and the
        repository off every Doppler and GitHub token's repositories (the tokens stay)."""
        low = repo.lower()
        done = []
        o = self._options()
        dropped = [(lvl, k) for lvl in ("repo", "branch") for k in list(o[lvl]) if k.lower() == low]
        for lvl, k in dropped:
            o[lvl].pop(k)
        if dropped:
            self._save_options(o)
            done.append("repository and branch option values deleted")

        def off(entries: dict) -> bool:
            changed = False
            for t in entries.values():
                rs = t.get("repos") if isinstance(t, dict) else None
                if isinstance(rs, list) and any(str(r).lower() == low for r in rs):
                    t["repos"] = [r for r in rs if str(r).lower() != low]
                    changed = True
            return changed
        if self.dry_run:
            return done
        tokens = self._tokens()
        if off(tokens):
            self._save_tokens(tokens)
            done.append("taken off Doppler tokens' repositories")
        gs = self._gh_shared()
        if off(gs):
            self._gh_save_shared(gs)
            done.append("taken off shared GitHub tokens' repositories")
        mine = 0
        for u in [x for x in self.registry().users if x.status == "active" and account_exists(x.unix)]:
            try:
                meta = self._gh_meta(u)
                if off(meta):
                    self._gh_write(u, "tokens.json", json.dumps(meta, indent=1))
                    mine += 1
            except (AsUserError, OSError) as e:
                log.warning("cleanup: GitHub tokens of %s: %s", u.unix, e)
        if mine:
            done.append(f"taken off {mine} people's own GitHub tokens' repositories")
        shared = self._sec_shared_file(repo)
        if shared.exists():
            shared.unlink()
            done.append("shared secret values deleted")
        people = 0
        for f in sorted((SECRETS_DIR / "people").glob("*.json")) if (SECRETS_DIR / "people").is_dir() else []:
            d = self._sec_read(f)
            keys = [k for k in d if str(k).lower() == low]
            if keys:
                for k in keys:
                    d.pop(k)
                self._sec_write(f, d, False)
                people += 1
        if people:
            done.append(f"{people} people's own secret values for it deleted")
        return done


# ------------------------------------------------------------------ server ---

def peer_uid(sock: socket.socket) -> int:
    creds = sock.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, struct.calcsize("3i"))
    return struct.unpack("3i", creds)[1]


def serve(helper: Helper, allowed_uid: int, path: Path = SOCKET) -> None:
    class H(socketserver.StreamRequestHandler):
        def handle(self):
            uid = peer_uid(self.request)
            if uid not in (allowed_uid, 0):
                log.warning("refused a connection from uid %s", uid)
                return
            raw = self.rfile.readline(MAX_REQUEST)
            try:
                req = json.loads(raw)
                if not isinstance(req, dict):
                    raise ValueError("not an object")
                req["_peer_uid"] = uid      # who connected (root: a timer of Tiny Guy's), never the request's
                if req.get("op") == "seed_put":     # a file follows the request line, after {"ready": true}
                    self.request.settimeout(600)     # a stalled upload ends
                    try:
                        resp = helper.seed_put(req, self.rfile,
                                               lambda: self.wfile.write(b'{"ok": true, "ready": true}\n'))
                    except (TimeoutError, ConnectionError) as e:
                        log.warning("a seed file upload stopped: %s", e)
                        return
                else:
                    resp = helper.handle(req)
            except (Refused, usr.UsersError) as e:
                resp = {"ok": False, "error": str(e)}
            except (ValueError, json.JSONDecodeError) as e:
                resp = {"ok": False, "error": f"bad request: {e}"}
            except Exception as e:  # noqa: BLE001 - report, keep serving
                log.exception("operation failed")
                resp = {"ok": False, "error": f"the helper hit an error ({type(e).__name__}); see journalctl -u tinyguy-provision"}
            self.wfile.write((json.dumps(resp) + "\n").encode())

    class S(socketserver.ThreadingUnixStreamServer):
        daemon_threads = True

    path.parent.mkdir(parents=True, exist_ok=True)
    if path.exists():
        path.unlink()
    srv = S(str(path), H)
    gid = pwd.getpwuid(allowed_uid).pw_gid
    os.chown(path, 0, gid)
    os.chmod(path, 0o660)
    log.info("listening on %s for uid %s", path, allowed_uid)
    srv.serve_forever()


def request(payload: dict, path: Path = SOCKET, timeout: float = 900) -> dict:
    """Client side (the dashboard): one request, one answer."""
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as s:
        s.settimeout(timeout)
        s.connect(str(path))
        s.sendall((json.dumps(payload) + "\n").encode())
        buf = bytearray()           # an answer can be megabytes (plugin_file): not copied for every piece
        while not buf.endswith(b"\n"):
            chunk = s.recv(65536)
            if not chunk:
                break
            buf += chunk
    return json.loads(bytes(buf) or b'{"ok": false, "error": "no answer from the helper"}')


def request_stream(payload: dict, src, size: int, path: Path = SOCKET, timeout: float = 600) -> dict:
    """Client side of seed_put: the request, then (after the helper's {"ready": true}) size
    bytes read from src in 1 MB pieces, then the answer. Nothing is held in memory but one
    piece. A src that ends early: the helper gets what came, sees the end, and says so."""
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as s:
        s.settimeout(timeout)
        s.connect(str(path))
        s.sendall((json.dumps(payload) + "\n").encode())
        answers = s.makefile("rb")
        first = json.loads(answers.readline() or b'{"ok": false, "error": "no answer from the helper"}')
        if not first.get("ready"):
            return first
        left = size
        while left:
            chunk = src.read(min(1024 * 1024, left))
            if not chunk:
                break
            s.sendall(chunk)
            left -= len(chunk)
        if left:
            s.shutdown(socket.SHUT_WR)
        return json.loads(answers.readline() or b'{"ok": false, "error": "no answer from the helper"}')


def main() -> int:
    logging.basicConfig(level=logging.INFO, format="%(levelname)s %(message)s")
    if os.geteuid() != 0:
        print("tinyguy-provision runs as root (systemd/tinyguy-provision.service).", file=sys.stderr)
        return 2
    if sys.argv[1:] == ["github-recheck"]:       # tinyguy-github-recheck.timer
        Helper().recheck_everyone()
        return 0
    if sys.argv[1:] == ["routes"]:               # install.sh: the copy sites' Caddy routes, rewritten
        h = Helper()
        h.write_routes(cfg.load(), h._serve_db())
        return 0
    c = cfg.load()
    h = Helper()
    problem = h.ssh_sync("tinyguy-provision start")      # sshd's list of people, from the files
    if problem:
        log.warning("SSH for people: %s", problem)
    serve(h, pwd.getpwnam(c.admin_account).pw_uid)
    return 0


if __name__ == "__main__":
    sys.exit(main())

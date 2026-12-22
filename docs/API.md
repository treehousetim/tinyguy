# API and MCP

Tiny Guy has a REST API and an MCP server, so scripts and coding agents can do what you do on
the dashboard: list your copies, make a branch, start a site, run checks, read errors, start a
coding agent in a copy, send it a prompt and read its screen.

- **REST API:** `https://<dashboard_host>/api/v1/`, JSON in and out.
- **MCP:** `https://<dashboard_host>/mcp` (streamable HTTP). Each MCP tool calls the same code
  as its REST endpoint, with the same sign-in, scopes and Act-As.

Both cover your own copies, branches, sites, checks, errors and agents. Admins can also act as
another person, one call at a time (Act-As, below). Admin endpoints (the catalog, users,
upgrades) aren't part of the API.

The OpenAPI description of every endpoint is `spec/api-v1.openapi.json` in this repository.

## Who can reach it

**A device on the tailnet.** The API and MCP are on the dashboard's address, which only the
tailnet reaches (the same rule as the dashboard: SECURITY.md). The program making the calls
has to run on a device on the tailnet. The token, not the device's Tailscale login, decides
whom a call runs as.

So these MCP clients work:

- **Claude Code**, **Codex CLI** and **Cursor** on a computer on the tailnet, or in a
  terminal on the Tiny Guy machine itself.
- **Claude Desktop**, through a local MCP server on the same computer (`mcp-remote`, below),
  with the computer on the tailnet.

These don't: **claude.ai connectors** and the **Claude mobile app's connectors**, and Claude
Desktop's own connectors (Settings → Connectors). Their MCP calls come from Anthropic's
servers, which aren't on your tailnet.

## Tokens

Every call carries a personal API token:

```
Authorization: Bearer tg_…
```

**Make one** on Settings → Personal → **API tokens** (`/settings#api-tokens`): give it a name
(where you'll use it, say `laptop claude code`), pick its scopes and its expiry, and select
**Make token**. The token is shown once, when it's made. Copy it then: Tiny Guy keeps only a
hash of it, and can't show it again.

- **Expiry:** 90 days unless you pick another; at most 1 year. An expired token is refused.
- **Last used:** the list shows when each token was last used.
- **Revoke** removes a token at once. Calls with it are refused from then on.
- A token works only while its person's account is active: revoking a person refuses their
  tokens.

### Scopes

A token has one or more scopes. A call needs the scope its endpoint names.

| Scope | Allows |
|---|---|
| `read` | Everything that only reads: your copies, their status and branches, sites, logs, checks, errors, Remote Control, agents and their screens, jobs, `GET /me`. |
| `control` | Changing copies and sites: making a copy, removing one, making and switching branches, pulling, starting and stopping a site, migrating, resetting, running checks, Remote Control. |
| `agents` | Starting and stopping coding agents, and sending them prompts. |
| `admin` | Admins only. No endpoint uses it yet. |

A token for an agent that only reports on your copies needs `read`. One that works on them
needs `read`, `control` and `agents`. A scope missing from the token gets `403 forbidden`.

## Examples

Set these once:

```sh
TG=https://dev.example.com/api/v1          # your dashboard's address
AUTH="Authorization: Bearer tg_…"           # your token
```

**Who the token is:**

```sh
curl -s -H "$AUTH" $TG/me
```
```json
{"login": "alice@example.com", "unix": "alice", "role": "member",
 "token": {"name": "laptop", "scopes": ["read", "control", "agents"], "expires": 1804636800,
           "login": "alice@example.com"}}
```

**List your copies:**

```sh
curl -s -H "$AUTH" $TG/copies
```
```json
{"copies": [{"name": "shop", "repo": "acme/shop", "label": "", "branch": "main", "cloned": true,
             "dirty": 2, "ahead": 1,
             "last_commit": {"hash": "4f1c2ab", "subject": "Cart totals", "when": "2026-12-09T16:02:11Z"},
             "site": {"state": "active", "url": "https://shop-alice.dev.example.com"}}]}
```

**Make a branch** (from the current one, or `from`) and switch to it. Refused while the copy
has uncommitted changes:

```sh
curl -s -H "$AUTH" -H 'Content-Type: application/json' \
  -d '{"branch": "fix-totals"}' $TG/copies/shop/branches
```

**Start the copy's site** (`start`, `stop` or `restart`), then read its state:

```sh
curl -s -H "$AUTH" -H 'Content-Type: application/json' \
  -d '{"action": "start"}' $TG/copies/shop/site
curl -s -H "$AUTH" $TG/copies/shop/site
```

**Send a prompt to Claude Code and wait for it:**

```sh
curl -s -H "$AUTH" -H 'Content-Type: application/json' \
  -d '{"text": "Run the tests and fix what fails", "wait": 300}' \
  $TG/copies/shop/agents/claude/prompt
```
```json
{"sent": true, "quiet": true, "screen": "…the last 80 lines of the agent's window…"}
```

The text is typed into the agent's window in the copy's agent terminal, followed by Enter, as
if you typed it. With `wait`, the call returns once the window has been quiet for a moment or
after `wait` seconds (at most 600), whichever comes first, with the last `lines` lines of the
screen (80 unless you send another number). `quiet` says which: `true` when the window went
quiet, `false` when the time ran out. Without `wait`, the call returns once the text is typed.
The agent has to be running: start it first with
`POST /copies/shop/agents/claude {"action": "start"}`.

**Read an agent's screen:**

```sh
curl -s -H "$AUTH" "$TG/copies/shop/agents/claude/screen?lines=120"
```

A group's agent terminal uses the same endpoints, with the group's name in place of the copy's.

## Endpoints

All under `/api/v1`. The scope each needs is in brackets.

| | |
|---|---|
| `GET /me` [read] | whom the call runs as: login, account (`unix`), role, `acting_as`, and the token's name, scopes, expiry (seconds since 1970) and person |
| `GET /identify` [read] | which Tiny Guy this is: `dashboard` (its address), `domain`, `hostname`, `version` and `mcp_name` (the name to give its MCP server) |
| `GET /jobs/{id}` [read] | a long job's state (Jobs, below) |
| `GET /copies` [read] | `{"copies": [...]}`: repository, branch, uncommitted changes, commits not pushed, the last commit, the site, the group, Remote Control (`remote_control`, the fields of `GET /copies/{name}/rc`), and when a removed one was removed (the agents: `GET /copies/{name}/agents`) |
| `GET /copies/{name}` [read] | one copy, with more detail |
| `POST /copies` [control] | add a copy to your list and clone it: `{"from": "catalog"\|"list"\|"github", "repo", "branch"?, "name"?}`; a job |
| `DELETE /copies/{name}` [control] | remove your copy (the same as **Remove my copy**: only when nothing in it would be lost): `{"removed": true, "delete_on"}`, or `409` with what blocks it |
| `GET /copies/{name}/status` [read] | changed files, commits not pushed on each branch, the stash count |
| `GET /copies/{name}/branches` [read] | the copy's branches |
| `POST /copies/{name}/branches` [control] | `{"branch", "from"?}`: make a branch and switch to it |
| `POST /copies/{name}/checkout` [control] | `{"branch"}`: switch branches |
| `POST /copies/{name}/pull` [control] | pull the current branch |
| `POST /copies/{name}/update` [control] | get the branch's commits from GitHub, by fast-forward: `{"updated", "commits", "skipped"}`; `skipped` says why a copy was left alone (changed files, commits of its own, an agent at work in it, a file git ignores where GitHub's version adds one) |
| `POST /copies/{name}/send` [control] | `{"message"}`: commit every changed file (not a repository of its own inside the copy) and push the branch, with your GitHub access; `message` is needed only when files have changed |
| `POST /copies/{name}/note` [control] | set the copy's note (`note`, up to 80 characters; "" removes it), the title it has on the dashboard |
| `GET /copies/{name}/site` [read] | the site's state, address, health and ports |
| `POST /copies/{name}/site` [control] | `{"action": "start"\|"stop"\|"restart"}` |
| `GET /copies/{name}/logs` [read] | the site's log, `?lines=200` |
| `POST /copies/{name}/migrate` [control] | run the repository's migrations |
| `POST /copies/{name}/reset` [control] | reset the copy's data: `{"confirm": "<copy name>"}` |
| `GET /copies/{name}/checks` [read] | the copy's checks and their last results |
| `POST /copies/{name}/checks/run` [control] | `{"check"?}`: run one check, or all of them; a job |
| `GET /copies/{name}/errors` [read] | the site's errors, `?since_start=true` for those since it last started |
| `GET /copies/{name}/rc` [read] | a copy's or group's Remote Control (Remote Control, below) |
| `POST /copies/{name}/rc` [control] | `{"on": true\|false}`: Claude Code's Remote Control |
| `GET /remote-control` [read] | `{"sessions": [...]}`: every Remote Control of yours that is on, copies and groups |
| `GET /copies/{name}/agents` [read] | each agent turned on: installed, running, seconds its window has been quiet |
| `POST /copies/{name}/agents/{agent}` [agents] | `{"action": "start"\|"stop"}` |
| `POST /copies/{name}/agents/{agent}/prompt` [agents] | `{"text", "wait"?, "lines"?}` (above) |
| `GET /copies/{name}/agents/{agent}/screen` [read] | the last lines of the agent's window, `?lines=80` |
| `POST /copies/{name}/chat-history` [control] | an upload address for a coding chat's conversations (Chat history, below) |
| `POST /copies/{name}/resume` [control] | `{"session", "restart"?}`: resume one imported conversation when the copy's Claude starts (Chat history, below) |
| `PUT /chat-import/{token}` | the upload itself: no token header, the address is the credential |

`{agent}` is `claude`, `codex`, `grok` or `agy`, among those an admin turned on.

## Chat history

Claude Code's conversations for a project on your own computer can be moved to a copy on
this machine, so `claude --resume` in the copy lists them. The MCP tool `import_chat_history`
is for the agent in that chat to call:

1. Make the copy with `create_copy` (a new checkout of the repository, on the branch the
   chat worked on) and wait for its job to be done.
2. `POST /copies/{name}/chat-history` answers `201` with `upload_url`, `method` (`PUT`),
   `expires_in` (600 seconds), `max_bytes` (1 GiB) and a `command`. The address works once,
   for that copy and that person. A person holds at most five at a time.
3. Send the conversations to the address: a gzipped tar of the one folder of
   `~/.claude/projects` Claude Code named for the project's path on that computer.

```sh
COPYFILE_DISABLE=1 tar czf - -C ~/.claude/projects -Users-pat-dev-web | curl -fsS -T - "$UPLOAD_URL"
```

The answer is `{"name", "sessions", "files", "folder", "conversations", "notes"}`.
`conversations` lists each one imported, newest first, as `{"id", "title", "modified"}`: its id
(what `claude --resume` takes), its title (the name it was given with `/rename`, else its first
message, up to 80 characters) and when it was last written on the other computer (seconds
since 1970). The conversations' folder paths are changed to the copy's. Links and devices in the archive are left out. When a
conversation of the same name is already in the copy, nothing is imported and the answer
says which. The upload is kept only while it is imported.

**Choosing the conversation.** The copy's Claude starts with `--continue`, the most recent
conversation in the folder, which may not be the one that was moved. `resume_chat`
(`POST /copies/{name}/resume`, `{"session": "<id>", "restart"?: true}`) makes the next start
of that copy's Claude resume the conversation with that id instead, once; the start after it
continues the most recent again. With `restart` and Remote Control on, the copy's Claude is
restarted at once, under Remote Control, and the work in it ends. Without Remote Control on,
nothing restarts it by itself: the answer says so, and the id is used when Claude next
starts. The answer is `{"name", "session", "restarted", "note"?}`. The id has to be one of
the copy's conversations (import it first).

The copy is a clone from GitHub: commits and changes on the other computer that aren't on
GitHub are not in it, although the conversations may discuss them. Conversations can hold
keys and other secrets that were pasted or printed in them.

## Remote Control

Remote Control runs a copy's (or group's) Claude so the Claude app and claude.ai/code show
it. `GET /copies/{name}/rc` takes a copy's or a group's name:

```sh
curl -s -H "$AUTH" $TG/copies/shop/rc
```
```json
{"on": true, "state": "idle", "session_name": "example · shop · main", "agent": "claude",
 "started_at": 1765380000, "last_activity": 1765383600,
 "url": "https://claude.ai/code/session_01AbC…"}
```

| Field | |
|---|---|
| `on` | Remote Control is turned on for it |
| `state` | `connected`: Claude runs with Remote Control and its screen changed in the last 5 minutes. `idle`: it runs and its screen hasn't changed for 5 minutes or more. `offline`: Remote Control is on and no Claude runs in the agent terminal (it is starting, restarting after an exit, or stopped). `local`: Remote Control is on, and the Claude in the agent terminal runs without it (its person left the start script and ran `claude --resume` there, for one): the Claude app can't reach it, and `session_name` is the name Claude Code recorded for it. `off`: Remote Control is off |
| `session_name` | the session's name in the Claude app: the running Claude's; with none running, the name its next start gives |
| `agent` | `claude` |
| `started_at` | when the running Claude started (seconds since 1970); left out when none runs |
| `last_activity` | when Claude's window last changed on screen (seconds since 1970); left out when the window isn't there |
| `url` | the session on claude.ai, read from Claude Code's own files for the folder; left out when they don't show it for the running Claude |
| `group` | for a copy in a group: the group, whose Claude is this copy's Claude |

`state` says whether Claude runs, and how recently its screen changed. Whether the Claude app or
claude.ai has the session open isn't known on the machine.

**Session names** are `<machine prefix> · <repository prefix> · <copy name>` for a copy and
`<machine prefix> · <group prefix>` for a group, at most 64 characters; an empty part is
left out. Defaults: the machine prefix comes from the dashboard address (`tinyguy.example.com`
gives `example`), the repository prefix is the repository's name, the copy name is the
copy's checked-out branch, the group prefix is the group's name. An admin sets the machine
prefix in Settings → Machine; you set the others from the card's Remote Control menu →
**Name…**. When two of your sessions would have the same name, each gets its copy or group
name added at the end. Claude takes the name when it starts, and keeps it: saving a setting changes
the name of a session that starts after it. `session_name` is the running Claude's name, read
each time it is asked for, and it is the name its person gave it with `/rename` in the chat
when they did. With none running, it is the name its next start gives. Tiny Guy reports the
name and never types one into a session.

`GET /remote-control` lists every copy and group of yours with Remote Control on, each with
its `name`, `kind` (`copy` or `group`) and the fields above. It lists only your own; an admin
sees another person's with Act-As.

## Jobs

Work that can take minutes (cloning a copy, running checks) answers `202` with a job:

```json
{"job": "8c41d0e2b7a95f13"}
```

Ask for it until it's done:

```sh
curl -s -H "$AUTH" $TG/jobs/8c41d0e2b7a95f13
```
```json
{"id": "8c41d0e2b7a95f13", "kind": "checks_run", "state": "running", "started": 1765380000,
 "finished": null, "output_tail": "…the last lines of its output…", "result": null}
```

`state` is `running`, `done` or `failed`. `result` is the job's result once it's done; a failed
job's `result` is an error body (Errors, below). Only the person a job ran as can read it. A
job is kept for an hour after it ends, and not across a restart of the dashboard.

## Errors

A refused or failed call has an HTTP status and a body like this:

```json
{"error": {"code": "not_found", "message": "no copy named shop2 on your list"}}
```

| Status | `code` | |
|---|---|---|
| 400 | `bad_request` | a field is missing or has the wrong type |
| 401 | `unauthorized` | no token, or a token that is unknown, expired or revoked |
| 403 | `forbidden` | the token lacks the endpoint's scope, or Act-As isn't allowed |
| 404 | `not_found` | no such endpoint, copy, agent or job |
| 405 | `bad_request` | the endpoint doesn't take this method |
| 409 | `conflict` | the copy's state doesn't allow it (removing a copy that holds unpushed work answers `blocked`, with the counts of what blocks it) |
| 400 | `refused` | the account helper refused it; `message` is its reason, as it gave it |
| 503 | `unavailable` | a part of the machine the call needs isn't running |
| 500 | `internal` | a fault in Tiny Guy; the dashboard's log has the details |

## Act-As (admins)

An admin's token can run one call as another person: send `Act-As: <their login>` with a REST
call, or the argument `act_as` with an MCP tool call. That call runs exactly as if the person
made it, with their copies and their account. Nothing is remembered between calls: the next
call without `Act-As` runs as you.

```sh
curl -s -H "$AUTH" -H "Act-As: bob@example.com" $TG/copies
```

- **Admins only.** A token whose person isn't an admin on the user list gets `403`. Act-As
  needs no scope of its own: the call needs the scope of its endpoint.
- **Refused** (`403`): acting as another admin, as a revoked person, or as a login without an
  account.
- **What stays the person's own.** The same things the dashboard's **Impersonate** leaves out:
  SSH keys, API tokens, GitHub tokens, setting secret values, and what Remove my copy's dialog shows (the changed files, commits
  and diffs, `copy_check`, `copy_files`, `copy_diff`). `DELETE /copies/{name}` under Act-As
  answers `409` with the counts only.
- **On the record.** Every call is written to the audit log
  (`journalctl -t tinyguy-users`): `as=<person> op=<what> by=<admin> via token <name>`.
- **The person sees it.** Their Settings → Personal → API tokens shows when an admin last acted
  as them, who, with which token, and what was called (`GET /copies`), and the 9 calls before
  it.
- The dashboard's **Impersonate** (View as) follows the same rule: it refuses another admin.
- Each response to a call that ran as someone carries `"acting_as": "<login>"`.

## MCP

The MCP server is `https://<dashboard_host>/mcp`: streamable HTTP, protocol versions
`2025-06-18` and `2025-03-26`, answered as plain JSON. It takes the same token, in the same
`Authorization: Bearer` header; without one it answers `401` with `WWW-Authenticate: Bearer`.

The tool list holds only the tools the token's scopes allow. Each tool takes the endpoint's
path, query and body fields as its arguments, plus `act_as` (a login) for an admin's token.

Each Tiny Guy introduces itself when an agent connects: its server title is `Tiny Guy · <dashboard
address>` and its instructions begin with the address and host name. The tool `identify` says it
again, so an agent with several Tiny Guys connected can tell which one answered.
A tool's result is the endpoint's JSON as text, starting with `(acting as <login>)` when
`act_as` applied; an error comes back as a tool error with the error's message.

### Claude Code

```sh
claude mcp add --transport http tinyguy https://<dashboard_host>/mcp \
  --header "Authorization: Bearer tg_…"
```

Add `--scope user` to have it in every folder, not only the current project. `claude mcp list`
shows whether it connects.

### Codex CLI

In `~/.codex/config.toml`, with the token in an environment variable:

```toml
[mcp_servers.tinyguy]
url = "https://<dashboard_host>/mcp"
bearer_token_env_var = "TINYGUY_TOKEN"
```

```sh
export TINYGUY_TOKEN=tg_…
```

### Cursor

In `~/.cursor/mcp.json` (every project) or `.cursor/mcp.json` (one project):

```json
{
  "mcpServers": {
    "tinyguy": {
      "url": "https://<dashboard_host>/mcp",
      "headers": {"Authorization": "Bearer tg_…"}
    }
  }
}
```

### Claude Desktop

Claude Desktop runs local MCP servers itself, from your computer. `mcp-remote` (Node.js) is a
local server that passes each call on to Tiny Guy. In Claude Desktop's
`claude_desktop_config.json` (Settings → Developer → Edit Config):

```json
{
  "mcpServers": {
    "tinyguy": {
      "command": "npx",
      "args": ["-y", "mcp-remote", "https://<dashboard_host>/mcp",
               "--header", "Authorization:${TINYGUY_AUTH}"],
      "env": {"TINYGUY_AUTH": "Bearer tg_…"}
    }
  }
}
```

Restart Claude Desktop after changing it.

### Tools

| Tool | Endpoint | Scope |
|---|---|---|
| `whoami` | `GET /me` | read |
| `identify` | `GET /identify` | read |
| `get_job` | `GET /jobs/{id}` | read |
| `list_copies` | `GET /copies` | read |
| `get_copy` | `GET /copies/{name}` | read |
| `create_copy` | `POST /copies` | control |
| `remove_copy` | `DELETE /copies/{name}` | control |
| `get_status` | `GET /copies/{name}/status` | read |
| `list_branches` | `GET /copies/{name}/branches` | read |
| `create_branch` | `POST /copies/{name}/branches` | control |
| `checkout` | `POST /copies/{name}/checkout` | control |
| `pull` | `POST /copies/{name}/pull` | control |
| `update_copy` | `POST /copies/{name}/update` | control |
| `send_to_github` | `POST /copies/{name}/send` | control |
| `set_note` | `POST /copies/{name}/note` | control |
| `get_site` | `GET /copies/{name}/site` | read |
| `set_site` | `POST /copies/{name}/site` | control |
| `get_logs` | `GET /copies/{name}/logs` | read |
| `migrate` | `POST /copies/{name}/migrate` | control |
| `reset_data` | `POST /copies/{name}/reset` | control |
| `get_checks` | `GET /copies/{name}/checks` | read |
| `run_checks` | `POST /copies/{name}/checks/run` | control |
| `get_errors` | `GET /copies/{name}/errors` | read |
| `get_remote_control` | `GET /copies/{name}/rc` | read |
| `set_remote_control` | `POST /copies/{name}/rc` | control |
| `list_remote_control` | `GET /remote-control` | read |
| `list_agents` | `GET /copies/{name}/agents` | read |
| `start_stop_agent` | `POST /copies/{name}/agents/{agent}` | agents |
| `prompt_agent` | `POST /copies/{name}/agents/{agent}/prompt` | agents |
| `read_agent_screen` | `GET /copies/{name}/agents/{agent}/screen` | read |
| `import_chat_history` | `POST /copies/{name}/chat-history` | control |
| `resume_chat` | `POST /copies/{name}/resume` | control |

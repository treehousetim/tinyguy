# Golden fixtures

These files record what the Python Tiny Guy does, call by call, so the Go port can be
checked against it. Each area folder has a `record.py` that ran the Python code and wrote
the JSON files beside it. The Go tests read the JSON. They never run Python.

There are 8,758 cases in 11 areas.

| Area | Python source | Files (cases) | Total |
|---|---|---|---|
| `config` | lib/tinyguy/config.py, version.py | config (591), version (26) | 617 |
| `lists-users` | lib/tinyguy/lists.py, users.py | lists (206), users (155) | 361 |
| `remotecontrol` | lib/tinyguy/remotecontrol.py, plus the Remote Control parts of config.py and lists.py | names (122), screens (101), lists_rc (49), branch_titles (46), config_rc (42), describe (39), facts (39), sync (20), spec (15), main (11), machine_prefix (10) | 494 |
| `serve-render` | lib/tinyguy/serve.py, errorlog.py, render.py | serve-names (275), serve-file (186), errorlog (134), serve-state (89), serve-detect (77), render (53) | 814 |
| `plugins` | lib/tinyguy/plugins.py, pluginstore.py, pluginapply.py, pluginapi.py, pluginjob.py | plugins (341), pluginstore (110), pluginapply (91), pluginjob (88), pluginapi (86) | 716 |
| `agents` | lib/tinyguy/agents.py, agentjob.py, foldertrust.py, copygit.py | agents (354), foldertrust (121), copygit (80), agentjob (44) | 599 |
| `dns-mail` | lib/tinyguy/dns.py, dnsprovider.py, dnsjob.py, mail.py | dnsprovider (268), mail (137), dns (65), dnsprovider_clients (59), dnsjob (38) | 567 |
| `upgrade-reboot-cleanup` | lib/tinyguy/upgrade.py, reboot.py, cleanup.py | reboot (262), cleanup (209), upgrade (122) | 593 |
| `small` | lib/tinyguy/sshkeys.py, apitokens.py, printers.py, markdown.py | sshkeys (215), printers (179), markdown (145), apitokens (132) | 671 |
| `helper-ops` | lib/tinyguy/provision.py: every `op_*` through `Helper.handle` | copies (462), agents (102), catalog (98), secrets (96), system (84), access (79), github (70), plugins (68), users (51), groups (40), dns (33), misc (27); `skipped.json` | 1210 |
| `dashboard` | dashboard/server.py, api_v1*.py, mcp.py | server_pure (831), server_http (354), server_auth (254), api_v1 (232), mcp (200), api_v1_routes (166), api_v1_parts (79) | 2116 |

## What each area covers

These are short summaries. Each `record.py` docstring has the full rules, and the
`notes`/`note`/`conventions` field at the top of each JSON file explains its encoding.

- **config:** every compiled pattern on edge inputs, the constants and dataclass defaults,
  and the parse functions: DNS, agents, plugins, reboot, upgrade, projects, workspaces and
  catalog entries and groups. Also the whole-config `parse`, the TOML writers, `replace_table`
  and the other table rewrites, load and config_path (every branch), write_file, the agents and
  catalog migrations, and `main`. For version.py, `parse_describe` and `current()` are run
  against throwaway git repos.
- **lists-users:** every PersonalList accessor and change method, every `check()` refusal,
  parse, dumps, load and save, free_name, every_list and repos_in_use, the legacy import, and
  `main`. Also the users registry (load, save, add, invite, redeem, activate, set_role, revoke,
  decide) and `users.main`.
- **remotecontrol:** session naming (prefixes, `_cut`, folder_key, session_url, rc_arg),
  describe states, branch and title building, spec and machine_prefix, and the screen parser
  (`prompt_empty`, `_cells`). Also `u_facts` and `u_sync` with tmux and /proc faked, and `main`.
- **serve-render:** errorlog parsing and grouping, the `.tinyguy.toml` file parser and every
  refusal it gives, project detection (rules 1 to 5), names and small helpers, a copy's state
  and errors, the refusals a runner gives before it runs a command, and the serve CLI. Also
  render's Caddy snippets, sync, ungroup and `main`.
- **plugins:** the manifest parser, store and fetch on local `file://` git sources, apply
  (marks, links, handlers), the pluginapi helpers with a fake tmux, and `pluginjob.run` for
  every job kind, including the refusals and an update rollback.
- **agents:** the agent registry and constants, install and update planning with fake npm and
  a fake HTTP opener, agentjob state and run with a fake account helper, foldertrust, and
  copygit on real local repos.
- **dns-mail:** every DNS provider's records client, with the exact HTTP requests sent and
  the scripted answers. Also dns plan, check and run, dnsjob, and mail (build, send, setup,
  alerts, and the system file texts).
- **upgrade-reboot-cleanup:** release parsing and fetch (fake opener), migrations (real child
  processes), and `upgrade.run` with every refusal. Also reboot against tests/test_reboot.py's
  FakeMachine, covering checks, restart, boot_check, scheduling and setup. Also cleanup
  settings, and blockers and diffs on real git repos.
- **small:** sshkeys (parse, fingerprint, apply against a stand-in sshd), apitokens, printers
  (every command faked), and markdown.
- **helper-ops:** each op sent as five callers (anon, member, admin, invited, stranger), with
  each request key varied in turn. Only distinct outcomes are kept, up to 60 per op, and every
  op runs with `dry_run=True`. `files_changed` shows what the op wrote under `<DIR>`.
  `skipped.json` (a plain list, not a fixture) names the two cases dropped because they
  reached subprocess.
- **dashboard:** pure server functions and tables, real HTTP requests to `server.Handler` over
  a loopback socket (status, headers, body, and the exact helper payload sent), `/auth` for
  every route and role, the `/api/v1` routing, auth and every route, and MCP JSON-RPC.

## Format

Each fixture file is one JSON object:

```json
{
  "module": "tinyguy.config",
  "notes": "... encoding rules for this file ...",
  "cases": [
    {
      "name": "parse_dns manual",
      "fn": "parse_dns",
      "args": [ ... ],
      "kwargs": { },
      "setup": { ... },
      "result": ...
    }
  ]
}
```

- `name` is unique within a file. `fn` names the Python callable, and `args`/`kwargs` are
  its arguments as JSON. All 8,758 cases have `kwargs`, often `{}`.
- Each case has exactly one of `result` or `error`, with one exception: the hash-only
  markdown cases described below.
- `error` is `{type, message}`, where `type` is the Python exception class name (`ConfigError`,
  `Refused`, `KeyError`, `SystemExit`, and so on) and `message` is `str(e)` copied exactly.
  Some areas add fields: `code` (small), `key` (lists-users KeyError), and `status`/`detail`
  (dns-mail DnsApiError).
- `setup` describes, as data, the state the recorder built before the call: files, patched
  module globals, environment, fake command output, fake HTTP answers, a fixed clock and so on.
  Its keys differ by area. The area's `record.py` docstring and the file's notes define them.
- Side effects are recorded in keys beside `result`: `after`, `files_changed`, `stdout`,
  `stderr`, `said`, `calls`, `requests`, `output`, `state`, `versions`, `sendmail_calls`,
  `written_env`, `sent`, `branch_after`, `auto_update_called`. A Go test should check those it
  can produce and ignore the rest.
- `note` on a case flags something odd about it, such as a Python-library message or a
  machine-specific value. Read it before writing a strict comparison.

### Differences between areas

The 11 areas were recorded separately, so some encodings differ.

| Area | Placeholders | Bytes | `fn` style | Constants |
|---|---|---|---|---|
| config | `<TMP>` `<PROJECTS>` `<HERMETIC>` `<ROOT>` | none | bare (`parse_dns`, `Config.dashboard_fqdn`), dataclass args typed by `args_types` | `constants`, `NAME_RE.fullmatch` |
| lists-users | `<DIR>` | none | `lists.parse`, `users.Registry.redeem` (args[0] is the object for methods) | none |
| remotecontrol | `$HOME` `$DIR` `$LIST` `$CONFIG` `$RC` `$PROCS` `$KEY(...)` | none | `remotecontrol.describe`, `config.rc_part_ok` | `constants` |
| serve-render | `$HOME` `$COPY` `$TMP` `$REPO` `$TIME`; arg markers `$path` `$str` `$recipe` ... | none | `serve.detect`, `render.main` | none |
| plugins | `<TMP>` `<REPO>` `<PYTHON>` `<USER>` `<UID>` `<PID>` `<TIME>` `<HASH16>` `<COMMIT:label>` `<COMMIT12:label>` `<FOLDER>` | none (tar inputs as text or `{repeat, size}`) | `plugins.version_tuple` | `constants` |
| agents | `<home>` `<tmp>` `<prefix>` `<repo>` | none | `tinyguy.agents.machine` | `const:NAME` |
| dns-mail | `$TMP` `$REPO` | `{"base64": ...}` | `dns.plan`, `DigitalOcean.zones` | `constant` |
| upgrade-reboot-cleanup | `<root>` `<hermetic>` `<repo>` `<time>` | `{"base64": ...}` | bare (`parse_tag`, `boot_check`) | named cases |
| small | `<dir>` | `{"base64": ...}` | `sshkeys.parse` | `sshkeys.<constants>` |
| helper-ops | `<DIR>` | none | always `Helper.handle`; the op is in `op` and `args[0].op` | none |
| dashboard | per-case placeholders for time, host numbers and Content-Length | `{"$bytes_b64": ...}`, `{"$bytes_repeat": [char, n]}`; large bodies as `{sha256, length}` | `server.Handler.http`, `api_v1.dispatch`, `mcp.handle` | `server.SECURITY_HEADERS` and others |

**Placeholders:** a Go test substitutes its own temporary folder (and so on) for the
placeholder, both when it builds the inputs and when it compares results.

**Hash-only markdown cases:** the seven `markdown.render` cases for README.md and docs/*.md
have `input_sha256` and `result_sha256` in place of `result`, because those files name real
public hosts. The test reads the repo file, skips the case if its sha256 is not
`input_sha256`, renders it, and compares the sha256 of the UTF-8 output to `result_sha256`.

**Repeatable values:** every recorder fixes the clock (each area uses its own value, given
in setup or notes), sets TZ=UTC, stubs random tokens, and fixes git author, committer and
dates. config, lists-users, serve-render, plugins, upgrade-reboot-cleanup, small, helper-ops
and dashboard were each run at least twice and gave byte-identical output. The agents,
dns-mail and remotecontrol recorders did not report a second run.

## Regenerating

From the tinyguy-go root:

```sh
python3.12 testdata/golden/<area>/record.py
```

- Each recorder imports `tests/hermetic.py` before Tiny Guy, so every `TINYGUY_*` path points
  into a temporary folder. None needs root, network or systemd, and none touches the real home.
- Most recorders use the Python source in this repository (`lib/`, `dashboard/`, `tests/`).
- **remotecontrol is different:** it takes the Python repo as its first argument and defaults
  to `~/development/tinyguy`:
  `python3.12 testdata/golden/remotecontrol/record.py [path-to-python-repo]`.
- `plugins` takes about 35 seconds. The others take a few seconds or less.
- Diff text in `cleanup` and git messages in `copygit` come from git 2.50.1 (Apple). Another
  git version may word them differently.
- Python is 3.12. argparse usage text and json, tomllib and expat error wording are 3.12's.

Re-record an area when its Python source changes, and review the JSON diff before committing.

## What was not recorded

Each area's notes list what it skipped and why. Most of it falls into these groups:

- **Root, systemd and real accounts:** `unit_active`, systemctl, scopes, chown and setfacl,
  `run_as` as another person, the `main` paths that need root, and the account helper's
  root-only branches. helper-ops runs every op in dry-run as a non-root user.
- **Real programs:** docker, tmux, nsenter, sshd, CUPS and SANE, npm, bash scripts
  (install.sh, base.sh), sudo, logger. These are faked where a caller needed them. Where
  nothing faked them, they are skipped.
- **Network:** live DNS provider APIs, Resend, GitHub, https plugin fetches, TLS checks
  (`cert_days_left`), site health waits.
- **Real machine state:** /proc parsing (`_procs`, `_boot_time`, the `/proc/<pid>/stat`
  fields), the real passwd and group files, kernel and grub on the host, `/etc/...`
  defaults read at import, sysmon.py, `/api/reboot`, `/api/version`, the printer and scanner
  routes.
- **Concurrency:** lock contention between processes or threads (config_lock, apitokens.LOCK).
  Only the lock file each one creates is recorded.
- **Not expressible as JSON:** a lone-surrogate string for `clean_comment`.

The Go port needs its own tests for these, written against fakes of its own.

## Using them from Go

Write one table-driven test per Python module. It loads the module's JSON, maps each `fn`
name to the Go function that replaces it, and runs every case through that mapping:

```go
type golden struct {
	Module string          `json:"module"`
	Cases  []goldenCase    `json:"cases"`
}

type goldenCase struct {
	Name   string            `json:"name"`
	Fn     string            `json:"fn"`
	Args   []json.RawMessage `json:"args"`
	Kwargs map[string]json.RawMessage `json:"kwargs"`
	Setup  json.RawMessage   `json:"setup"`
	Result json.RawMessage   `json:"result"`
	Error  *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
	Note string `json:"note"`
}

var configFns = map[string]func(t *testing.T, c goldenCase) (any, error){
	"parse_dns":    func(t *testing.T, c goldenCase) (any, error) { /* decode c.Args, call config.ParseDNS */ },
	"normalize_source": ...,
}

func TestConfigGolden(t *testing.T) {
	g := loadGolden(t, "../../testdata/golden/config/config.json")
	for _, c := range g.Cases {
		t.Run(c.Name, func(t *testing.T) {
			run, ok := configFns[c.Fn]
			if !ok {
				t.Skipf("no Go mapping for %s yet", c.Fn)
			}
			dir := applySetup(t, c.Setup)        // builds files and fakes; returns the <TMP> stand-in
			got, err := run(t, c)
			compare(t, c, placeholders(dir), got, err)
		})
	}
}
```

- **Unmapped `fn` names:** skip them with `t.Skipf`, so the skip list shows what is still
  unported. A Go-only test can check that every `fn` in the file is mapped once the module is
  done.
- **Results:** compare as JSON values, after replacing placeholders and encoding the Go result
  the way the area does: dataclasses as field objects, tuples as lists, bytes as that area's
  base64 wrapper, and computed properties under `_props` in config.
- **Errors:** map each Python exception type to a Go error (for example `ConfigError` to
  `*config.Error`, `Refused` to `refused.Error`) and compare the message text exactly.
- **Loose matches:** a few messages quote Python's own libraries: tomllib (cases marked
  `"tomllib_message": true` in config, and `note` elsewhere), the json module ("Expecting
  value: line 1 column 1 (char 0)"), expat, OSError text ("[Errno 21] Is a directory"),
  Python `!r` quoting, and argparse usage. For these, compare only the part Tiny Guy writes,
  which is the prefix before the library's text. Keep a short per-case allowlist in the Go
  test rather than loosening every comparison.
- **Python crashes:** some recorded errors are Python crashes, not refusals. Examples are
  `AttributeError: 'NoneType' ...` in dnsprovider for the manual provider,
  `KeyError 'MAIL_FROM'` in mail.build, `TypeError` in upgrade.progress and
  users.Registry.load, `binascii.Error` in sshkeys.fingerprint, and a few in reboot and
  pluginapply. Decide per case whether Go copies the failure (any error) or fixes it, and
  write the decision in the test's allowlist.
- **Python-specific behavior:** a few cases record Python behavior that Go would not get by
  default. remotecontrol's `describe` treats `true` as the int 1. sshkeys accepts
  non-canonical base64 padding, which Go's strict decoder would refuse.
  `PersonalList.from_dict` keeps numeric names as strings. Each one needs a deliberate choice.
- **Side-effect keys:** where the Go code produces the same effect, check `after` and
  `files_changed` (file text and mode) and `requests` or `calls` (the exact commands or HTTP
  requests). The fakes described in `setup` (command output, HTTP answers, tmux screens) are
  what the Go test's fakes should return.
- **helper-ops:** build the same world (record.py's docstring describes it) with the Go
  helper in dry-run, send `args[0]` as the request, and compare the result or `Refused`
  message and `files_changed`.
- **dashboard HTTP cases:** drive the Go handler with `httptest`. Compare status, headers
  (Date is dropped) and body, and compare the helper payloads and timeouts the case says
  were sent.

## Known issue: version skew between areas

The fixtures were not all recorded from the same Python version:

- `remotecontrol` was recorded from `~/development/tinyguy` at 04cf3b5, which adds Remote
  Control session names.
- Every other area was recorded from this repository's copy of the Python source, which is
  one commit behind at 6099369.

The commit changes config.py (`rc_name`, `RemoteControlConfig`, `[remote_control]`), lists.py
(`rc_name`, `repo_names`), provision.py (the ops `rc_names`, `rc_names_get` and `rc_prefix`;
125 ops against the 122 recorded), dashboard/server.py (the `/api/projects/rc-names*` and
`/api/admin/rc-prefix` posts) and api_v1_sites.py. So `config`, `lists-users`, `helper-ops`
and `dashboard` do not show those fields, ops and routes, while `remotecontrol` does.
Update this repository's Python copy to the same commit and re-record those four areas
before using them as the reference for those modules.

# Tiny Guy in Go: the port's contract

Tiny Guy moves from Python (lib/tinyguy, dashboard, tools, migrations) to Go, one module at
this repository's root. The Python source stays in place as the reference until the port is
done: behavior parity is the goal, file by file. Read AGENTS.md first; its rules apply here
too (American English, no change-talk, no AI attribution in commits, security rules).

This file is the contract every porting unit works to: the layout, the conventions, the
shared APIs, and who owns which files.

## 1. Ground rules for every unit

- Work only in this worktree (branch `go-port`). Never push. Commit only when your task says so.
- Edit only the files your unit owns (section 9). Another unit's package missing something you
  need: code against what this file specifies, and report the gap (section 8 says how to keep
  compiling meanwhile).
- Behavior parity: the same request and answer JSON, the same file formats and paths, the
  same validation and error wording, the same security rules (root helper, run-as-person,
  CSP, path checks). Keep the Python's comments that explain why, in Go form.
- Standard library first. The only dependencies are the ones in go.mod
  (`github.com/BurntSushi/toml`, `golang.org/x/sys`). Needing another: report it; don't add it.
- Check your own packages only, while others work:
  `go vet ./internal/<yours>/... && go test ./internal/<yours>/...`. Linux is the target and
  macOS the development machine: both must build (`GOOS=linux go vet ./internal/<yours>/...`).
- No real hostnames, box addresses or secrets anywhere; fixtures use example.com.

## 2. Layout

```
go.mod                       module github.com/treehousetim/tinyguy, go 1.27
cmd/tinyguy/main.go          the one binary: imports every package (blank imports), runs cli.Std()
internal/
  cli/          the command table: "tinyguy <command> args" (was "python3 -m tinyguy.<command>")
  pyjson/       JSON written exactly as Python's json.dumps writes it; Ordered (a Python dict)
  pystr/        Python's string rules: isspace, strip, splitlines, repr, str(), truthiness
  pwd/          /etc/passwd and /etc/group (Python's pwd and grp)
  refused/      Refused: a refusal with a message for the person (a leaf package)
  audit/        the journal records (tag tinyguy-users)
  person/       run as a person: AsUser (as_user), RunAs/Call (run_as) and the core u_* functions
  config/       config.py
  users/        users.py
  lists/        lists.py
  version/      version.py
  helper/       the root helper's core: Helper, Request, op registry, dispatch, socket, my_list
  helper/<section>/   the helper's operations, one package per section of provision.py
  helperclient/ the helper's client (provision.request, request_stream)
  dashboard/    dashboard/server.py (foundation: access rules, /auth, plumbing)
  testenv/      tests' isolation from the machine's files (tests/hermetic.py)
  <module>/     one package per remaining Python module (serve, render, agents, plugins, ...)
```

Each Python module `lib/tinyguy/X.py` becomes `internal/X` (dashboard modules too:
`dashboard/api_v1*.py` -> `internal/apiv1`, `mcp.py` -> `internal/mcp`, `sysmon.py` ->
`internal/sysmon`; `tools/openapi.py` -> `internal/openapi`; `migrations/` -> `internal/migrations`).
Every package exists already with a `doc.go` naming its owner.

The installed binary is `<checkout>/bin/tinyguy` (gitignored; `go build -o bin/tinyguy ./cmd/tinyguy`).
`config.RepoRoot` is the checkout: `$TINYGUY_REPO`, else the folder above `bin/` of the running
binary, else (tests) the nearest folder above the working directory with this module's go.mod.

## 3. Processes and how they map

| Python | Go |
|---|---|
| `python3 -m tinyguy.provision` (root, tinyguy-provision.service) | `tinyguy provision` |
| `python3 -m tinyguy.provision github-recheck` / `routes` | `tinyguy provision github-recheck` / `routes` (`helper.RegisterCommand`) |
| `python3 dashboard/server.py` (the machine account) | `tinyguy dashboard` (dashboard-server unit) |
| `python3 -m tinyguy.<X> args` (bin/ scripts, systemd units, install.sh, jobs) | `tinyguy <X> args` |
| run_as's child `python3 -I -c RUN_AS_CHILD lib mod fn` | `tinyguy __person <name>` (hidden) |
| a migration's `run(ctx)` in its own process | `tinyguy migrate run NNNN` (migrations unit; section 10) |

The bash scripts in bin/ stay bash and call `tinyguy <X>` where they called `python3 -m tinyguy.<X>`.
The static dashboard files (dashboard/static) are served as they are.

## 4. Conventions

### Errors
- A refusal (Python `Refused`): `refused.New(msg)` / `refused.Errorf(...)`, or `helper.Refused(msg)`.
  The socket answers `{"ok": false, "error": msg}`. Refusals cross the run-as boundary: a
  person-side function that returns one makes RunAs return one.
- `users.Error` (UsersError) and `lists.Error` (ListError) are answered as refusals too.
- Another package's error type that the Python's handle() turned into Refused (PluginError):
  give it a method `Refusal()` (interface `helper.Refusal`); the helper answers it as one.
- The Python's ValueError out of an operation: `&helper.BadRequest{Msg}` ("bad request: ...").
- Anything else: logged; the person gets "the helper hit an error (<kind>); see journalctl -u
  tinyguy-provision". An error may name its kind with `TypeName() string`.
- `config.Error` (ConfigError), `person.Error` (AsUserError), `person.TimeoutError`
  (subprocess.TimeoutExpired), `lists.ErrNoCopy` (KeyError) keep the Python's meaning.
- Messages are the Python's, word for word. Python's `{x!r}` is `pystr.Repr(x)` (or
  `pystr.ReprAny` for a decoded value); `str(x)` of a decoded value is `pystr.Str(x)`;
  `bool(x)` is `pystr.Truthy(x)`.

### Logging
`log/slog` to stderr (journald takes it): `slog.Info`, `slog.Warn`, `slog.Error`, with the
Python's message text. Change records: `audit.Log(action, detail, actor)` (the helper's
audit()), `audit.Line(text)` (a whole record). Tests capture with `audit.Capture`.

### JSON
- Wire and files keep the Python's field names (snake_case) and shapes. Struct fields carry
  `json:"..."` tags; a Python dict whose key order shows (files people read, answers tests
  compare) is a struct or a `*pyjson.Ordered`. A `map[string]any` is written with sorted keys.
- Write with `pyjson.Dumps(v, opts)`: `pyjson.Default` is `json.dumps(v)` (", " and ": ",
  ensure_ascii); `Options{Indent: N}` is `indent=N`; `ASCII: false` is `ensure_ascii=False`;
  `SortKeys`. A float with a whole-number value is written as an integer (Go's encoder loses
  the difference); keep such values integers.
- Read requests and the helper's files with numbers as `json.Number` (`helper.DecodeRequest`,
  `helper.DecodeDict`), so an integer is told from a float the way Python's isinstance(x, int)
  does; `helper.AsInt(v)` gives an integer only for a whole JSON number.

### Python behaviors that Go does differently
- Go's regexp has no lookahead: write those checks as code (`config.BranchOK`,
  `config.PluginSourceOK`).
- Go's `\s` is ASCII; Python's is Unicode whitespace: use `pystr.IsSpace` / `pystr.HasSpace` /
  `pystr.Strip` / `pystr.Split` where the Python validates or trims text.
- Python's `$` also matches before a final "\n" (in re.match / re.search, not fullmatch):
  where that matters, allow `\n?` before `$`.
- `str.splitlines` splits on more than "\n": `pystr.SplitLines`. Slicing counts characters:
  `pystr.Head`, `pystr.Tail`, `pystr.Len`.
- `str.lower() == other.lower()` on repository names and logins: `strings.EqualFold` /
  `strings.ToLower` (they are ASCII).
- `sorted(x, key=str.lower)`: `lists.SortFold`.
- `secrets.token_urlsafe(n)`: `users.TokenURLSafe(n)`.
- Times shown to people: Python's strftime formats, written with Go's layout ("%a %b %-d, %H:%M %Z"
  is "Mon Jan 2, 15:04 MST").

### Paths and test seams
- A module-level path of the Python (`X = Path(os.environ.get("TINYGUY_X", "/default"))`) is a
  package-level `var X = ...` read from the same environment variable at start, which tests set.
- What the Python tests patch (as_user, run_as, audit, subprocess runners, HTTP openers, clocks)
  is a package-level function variable in Go (`person.AsUser`, `person.RunAs`, `lists.People`,
  `version.Git`, `dashboard.Run`, `helper.HTTPGet`, ...): tests assign a fake and restore it.
- The helper's seams are `helper.Helper` fields (its `__init__` arguments): a path field left
  "" means the owning package's default; the typed seams owned by a unit (`Sshd`,
  `FetchLatest`, `PluginWhere`, `RebootMachine`) are `any` fields the owner type-asserts.
  `DryRun`: decide everything, run nothing (tests).
- No package's `init` does I/O beyond reading environment variables: init functions only
  register (the run-as child runs every init too).

### Commands (`internal/cli`)
```go
func init() {
	cli.Register(cli.Command{Name: "serve", Help: "...", Run: Main})
}
func Main(args []string, stdout, stderr io.Writer) int { ... }   // the exit status
```
Parse with `fs := cli.NewFlags(name, stderr)` and `pos, err := cli.Parse(fs, args)` (flags
anywhere, as argparse); `cli.Choice` writes argparse's "invalid choice" message. Usage errors
return 2, as argparse. Output text is the Python's.

### Helper operations (`internal/helper`)
```go
func init() {
	helper.Register("catalog_add", helper.Changes, opCatalogAdd)    // ReadOnly / Unlocked / Changes
}
func opCatalogAdd(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)                                       // _admin
	...
	return helper.Ok("note", "..."), nil                             // {"ok": true, "note": ...}
}
```
- Mode: the Python's READ_ONLY_OPS -> `ReadOnly`, UNLOCKED_OPS -> `Unlocked`, the rest ->
  `Changes` (runs under `helper.ChangeLock`, one at a time). An Unlocked op that takes the change
  lock itself (op_reset) locks `helper.ChangeLock`.
- seed_put streams a file after its request line: `helper.RegisterStream`.
- Core API (the Python Helper's plumbing): `h.Config()`, `h.Registry()`, `h.Admin(req)`,
  `h.Active(req)`, `h.List(unix)`, `h.ChangeList(unix, func(l) (l, error))` (_changing_list),
  `h.KnownRepos(unix, c)`, `h.ReposInUse(c)`, `h.Home(unix)`, `h.Kinds(unix, paths)`,
  `h.CopiesPresent(unix, names)`, `h.WithConfigLock(fn)` (@_config_writer), `h.ConfigPath()`,
  `h.CatalogDir()`, `h.CatalogGroupsDir()`; `helper.WriteRootFile` (_write_root_file),
  `helper.CleanLabel` (clean_label), `helper.TOMLStr` (toml_str), `helper.SiteHealth`,
  `helper.PortListeners`, `helper.ListenersIn`, `helper.AccountExists`, `helper.Ok`,
  `helper.Fail`. Request accessors: `req.Str` (str(req.get(k, ""))), `req.String` (isinstance str),
  `req.Bool` (truthiness), `req.IsBool`, `req.Int`, `req.List`, `req.Strings`, `req.Map`,
  `req.Has`, `req.PeerUID`.
- Other entry points: `helper.RegisterCommand(name, fn)` (`tinyguy provision <name>`),
  `helper.OnStart(fn)` (before the helper listens: ssh_sync).
- The socket protocol is the Python's, unchanged: one JSON object and "\n" in, one out; the
  peer's uid must be the dashboard's account or root (SO_PEERCRED); `_peer_uid` is set on the
  request by the socket; requests longer than 64 KiB are refused. Clients use
  `helperclient.Request(payload, "", timeout)` / `RequestStream`.

### Cross-section calls inside the helper
The Python Helper is one class; in Go each section is its own package under internal/helper,
and the calls between sections go through each section's `api.go` (already written, as stubs
returning `helper.NotPorted`). The owner replaces the bodies and keeps the signatures; a
signature that must change is reported, not changed. The import order (no cycles):

```
helper (core)
  <- github, groups, system, dnsmail
  <- secrets (github), rcclone (github)
  <- options (secrets)
  <- sites (secrets, options, rcclone)
  <- projects (secrets, github, groups, rcclone, sites)
  <- copies (secrets, github, options, rcclone, sites)
  <- agentops (rcclone)
  <- sshapi (projects), pluginops (agentops)
  <- accounts (agentops, secrets, github, rcclone, sites, sshapi)
```

### Person-side functions (`internal/person`)
Root never opens, reads, writes, lists or links anything inside a person's home. Every such
operation is a registered function run in a child process as the person:

```go
func init() {
	person.Register("cleanup.u_blockers", func(a []json.RawMessage) (any, error) {
		var home, name string
		if err := person.Args(a, &home, &name); err != nil { return nil, err }
		return blockers(home, name)        // a refused.Error comes back to the caller as one
	})
}
// the caller (as root):
res, err := person.Call[Blockers](u.Unix, "cleanup.u_blockers", 60*time.Second, home, name)
```
- Name: `"<python module>.<python function>"` (provision.py's own u_* are "provision.u_*").
- RunAs starts `tinyguy __person <name>` with the person's groups, gid and uid (setgroups,
  setgid, setuid, in that order: no root ID remains), cwd "/", the environment
  HOME/USER/LOGNAME/LANG=C.UTF-8/PATH=/usr/local/bin:/usr/bin:/bin; the child sets umask 077
  first, moves its stdout to stderr, and writes one JSON answer {"ok", "value"/"type","error"}
  on the original stdout. Timeout: the Python's per call (default 120 s).
- Core functions with typed wrappers: `person.Kinds`, `ReadText`, `ReadJSON`, `Write`, `Unlink`,
  `Relink` (u_kinds, u_read_text, u_read_json, u_write, u_unlink, u_relink); `u_read_files` is
  "provision.u_read_files". provision.py's u_* that call serve.py (u_copies, u_checks,
  u_seed_declared, u_recipe, u_copy_facts, u_doppler_refs, u_secret_decls, u_grant_containers)
  are registered by internal/serve under "provision.<name>".
- Commands as a person: `person.AsUser(unix, args, person.Opts{Stdin, Timeout, ExtraEnv})`
  -> `person.Result{Code, Stdout, Stderr}` (as_user: `bash --noprofile --norc -c` with the
  arguments quoted, their uid, groups and home, the person's PATH from `person.UserPath`).
- Tests: `person.RunAs = person.Inline` runs the function in the test process through JSON (the
  Python tests' inline_run_as); `person.AsUser = fake`. A test of the real child process makes
  its test binary answer `__person` in TestMain (see internal/person/person_test.go).

### Hooks into lower packages
A lower package that needs a step from a higher one declares a function variable the higher
one sets in its init (no import cycle): `users.Hooks.Docker` and `users.Hooks.StopPerson`
(set by helper/accounts), `dashboard.APIDispatch` / `APIMaxBody` (set by apiv1),
`dashboard.MCPHandle` / `MCPMaxBody` (set by mcp), `dashboard.SettingsPage` (set by the
dashboard-server unit). A unit that needs another such hook declares it in its own package.

### The dashboard (`internal/dashboard`)
Foundation files: access.go (PathRules, CanonicalPath, PathAllowed, IsAPIPath, SameOrigin,
HasTerminal, Access), identity.go (Identity, Whois), auth.go (/auth, the API's /auth, Target),
server.go (Server, Ctx, routes, Send/JSON/Refuse/NotFound, Helper (the Python's _helper),
JSONBody, HelperPost (a POSTS-table route, with OWN_POSTS), the API entry, ServeStatic,
ContentType, IsSiteHost, Listen with at most 256 requests at once). The dashboard-server unit
writes the routes against it:

```go
s := dashboard.NewServer(dashboard.NewIdentity(), dashboard.NewAccess(id))
s.Hub, s.State = hub, state                     // its own types, implementing dashboard.Hub / StateCache
s.GET("/api/state", func(c *dashboard.Ctx) { c.JSON(state.Get(c.Header("X-Tinyguy-User"), c.Login()), 200) })
s.HelperPost("/api/groups/remove", "", func(c *dashboard.Ctx, b map[string]any) map[string]any {
	return map[string]any{"op": "group_remove", "login": c.Login(), "name": strOr(b["name"])}
})
s.Listen(os.Getenv("TINYGUY_DASHBOARD_LISTEN"))  // default unix:/run/tinyguy-dashboard/dashboard.sock
```
Every answer gets the Python's SECURITY_HEADERS; panel and file CSPs are set per answer
(`Send`'s extra headers win).

## 5. Test conventions
- Port the Python tests of your area to Go tests in your packages (`*_test.go`, package-internal
  where they need internals). Same cases, same expectations; a case that can't hold in Go is
  noted in the test with why.
- Isolation: in each package's TestMain call `testenv.Isolate()` and point that package's own
  path variables into `testenv.Root`; no test reads or writes /etc, /var/lib or a home.
- Accounts: tests point `pwd.PasswdFile` / `pwd.GroupFile` at files of their own.
- Helper operations: build a `helper.Helper` with `LoadConfig`, `RegistryPath`, `ListsDir`,
  `CatalogD`, `HomeOf` set to temporary ones, `DryRun` where the Python test used dry_run, and
  call `h.Handle(helper.Request{...})`; `helper.Answer(h.Handle(req))` gives the socket's answer.
- Unix sockets in tests: a short folder under /tmp (macOS limits a socket path's length).
- Node-run tests of static JavaScript (test_termbar, test_sshguide) stay as they are (the
  dashboard-server unit decides how CI runs them).

## 6. Shared types (foundation)
- `config.Config` (Domain, Catalog []CatalogEntry, CatalogGroups []CatalogGroup, DashboardHost,
  AdminAccount, MailDomain, DNS, Agents, Plugins, Reboot, Upgrade) with DashboardFQDN(),
  DashboardInWildcard(), CatalogEntryFor(repo, includeRemoved), CatalogRepos(),
  CatalogGroupFor(name). `config.Project` (a copy), `config.Workspace` (a group, Members
  []Project), `AgentsConfig` (Switch/SetSwitch/On/Version/SetVersion/AsDict/Versions/Equal),
  `PluginsConfig`, `RebootConfig`, `DNSConfig`, `Upgrade`.
- `config.Load()`, `LoadWith(LoadOptions{Path, CatalogD, CatalogGroupsD})`, `Path()`,
  `Parse(raw, catalogFiles, groupFiles)`, `LoadLegacy`, `ReadTOML`, `LoadsTOML`, the table
  parsers and writers (`ParseDNS`, `ParseAgents`/`AgentsTOML`, `ParsePlugins`/`PluginsTOML`,
  `ParseReboot`/`RebootTOML`, `ParseUpgrade`), `ReplaceTable`, `MigrateAgents(Text)`,
  `StripLegacyListText`, `LegacyListMissing`, `MigrateCatalog`, `CatalogFile`, `CatalogGroupFile`,
  `CatalogTOML`, `CatalogGroupTOML`, `TOMLString`, `WriteFile`, `FileLock`, `ConfigLock`,
  `NormalizeSource`, `CatalogFromProjects`, `TmuxSession`; the name rules `NameRE`, `RepoRE`,
  `HostRE`, `BranchOK`, `PluginIDRE`, `PluginSourceOK`, `AgentVersionRE`, `RebootTimeRE`,
  `DomainOK`; the lists `AgentIDs`, `AgentSwitches`, `AgentsOrder`, `AgentsVersionKeys`,
  `AgentsRetired`, `LegacyAgentKeys`, `RebootDays`.
- `users.Registry` (Load, Save, ByLogin, ByUnix, HasActiveAdmin, Add, Invite, Redeem,
  Activate, SetRole, Revoke), `users.User`, `users.Access`, `users.Decide`,
  `users.InvitationText`, `users.Validate`, `users.SuggestUnix`, `users.HashCode`.
- `lists.PersonalList` (Copy, Group, WorkspaceOf, Sessions/SessionFor (a `lists.Session`:
  Project or Workspace), Repos, Names, CopiesOf, WithCopy, WithRemoved, Removed, WithoutCopy,
  WithGroup, WithoutGroup, Dict (as_dict), Equal), `FromDict`, `Parse`, `Dumps`, `Check`,
  `Load`, `LoadMine`, `Save`, `Locked`, `File`, `FreeName`, `EveryList`, `ReposInUse`,
  `Distinct`, `OwnGroup`, `ImportLegacy`.
- `version.Current()` -> `version.Info` (JSON as the Python's dict), `version.ParseDescribe`.

## 7. Releases and migrations (decide before the first Go release)
The previous release's upgrader runs the new release's migrations, then setup/base.sh and
install.sh (lib/tinyguy/upgrade.py). The first Go release is installed by a Python upgrader:
it switches the checkout, runs `migrations/NNNN-*.py` with python3 (each defines `run(ctx)`),
then base.sh and install.sh. So:
- `migrations/NNNN-*.py` stay, as small Python files whose `run(ctx)` runs
  `<checkout>/bin/tinyguy migrate run NNNN` and returns its note; the migration's work is Go
  (internal/migrations). Releases after the first run migrations through the Go upgrader,
  which runs each in its own process from the new checkout's binary.
- The binary must exist in the new checkout before its migrations run, which is before
  install.sh. How it gets there is Tim's decision, not made yet. The two options:
  - Proposed, and what go-port does now: built on the machine. setup/build-tinyguy.sh builds
    bin/tinyguy from the checkout with Debian's golang-go (setup/base.sh installs it; the
    script installs it itself when run as root without one). When golang-go is older than the
    Go that go.mod names, GOTOOLCHAIN fetches that version, checked against sum.golang.org as
    the modules in go.sum are. The Go upgrader runs the script after switching the checkout;
    for the Python upgrader that installs the first Go release, migrations/_program.py runs it
    before the first migration. Why: nothing to publish or sign per release, the program is
    built from the exact commit the upgrade checked out (`go version -m` records it, so an
    up-to-date build is skipped), and any architecture Debian ships works. Cost: a Go
    toolchain and module cache on every machine, a build during each upgrade, and fetches
    from proxy.golang.org.
  - The alternative: a release asset per architecture, built by CI, fetched by the upgrader
    and checked against a checksum published with the release. No toolchain on the machine,
    but a release pipeline, a trust path for the checksum, and a fallback for an architecture
    without an asset.
- A failed upgrade goes back to the previous release, which may be the Python one: every file
  format stays readable by it (section 4's JSON rules, the config rules in AGENTS.md).

Plugins: plugin programs import the Python plugin API (lib/tinyguy/pluginapi.py, which imports
config, lists, agents and plugins). It stays Python and stays shipped, unchanged, as plugin API
v1; the Go port keeps every file it reads in the same format. The plugins unit confirms or
reports otherwise.

## 8. Working in parallel
- Your package needs a function another unit hasn't written yet: if it is in a section's
  api.go, call the stub (it compiles; it fails at run time). Otherwise add the missing
  declaration as a stub in a new file `internal/<their pkg>/zz_pending_<your unit>.go`
  (signature as the Python suggests, body returning an error or panicking "not ported yet"),
  and report it. The owner implements every declaration found in zz_pending_* files with that
  signature and deletes those files (a duplicate declaration is theirs to resolve).
- Never edit another unit's files otherwise. The foundation's packages are done; a gap in them
  is reported.
- cmd/tinyguy/main.go imports every package already; a new package is reported to the
  integration unit.

## 9. Units

| id | Python | Go (owned) |
|---|---|---|
| helper-accounts | provision.py: status, welcome, docker, git, list, invite, set_role, revoke, stop_person, mail_ready | internal/helper/accounts |
| helper-credentials | provision.py: GitHub tokens, repos, branches (2583-3245); options, recipe (4582-4783); Doppler and secrets (4784-5306) | internal/helper/github, internal/helper/secrets, internal/helper/options |
| helper-projects | provision.py: groups (2082-2191); catalog, give, projects, copies, errors (3246-3729); Remote Control and clone (3730-4031) | internal/helper/groups, internal/helper/projects, internal/helper/rcclone |
| helper-sites | provision.py: serve db, routes, serve, site_log, migrate, checks, reset, seed files, watch, printers op (4032-4581) | internal/helper/sites |
| copies-cleanup | cleanup.py, copygit.py; provision.py copies, git and cleanup ops (5623-6138) | internal/cleanup, internal/copygit, internal/helper/copies |
| ssh-api | sshkeys.py, apitokens.py, printers.py, markdown.py; provision.py SSH and API token ops (5427-5622) | internal/sshkeys, internal/apitokens, internal/printers, internal/markdown, internal/helper/sshapi |
| agents | agents.py, agentjob.py, remotecontrol.py, foldertrust.py; provision.py agents ops (999-1706) | internal/agents, internal/agentjob, internal/remotecontrol, internal/foldertrust, internal/helper/agentops |
| plugins | plugins.py, pluginstore.py, pluginapply.py, pluginjob.py; provision.py plugins ops (1707-2061) | internal/plugins, internal/pluginstore, internal/pluginapply, internal/pluginjob, internal/helper/pluginops |
| dns-mail | dns.py, dnsjob.py, dnsprovider.py, mail.py; provision.py mail and DNS ops (2343-2582) | internal/dns, internal/dnsjob, internal/dnsprovider (not names.go), internal/mail, internal/helper/dnsmail |
| upgrade-reboot | upgrade.py, reboot.py; provision.py upgrade, reboot, system_get (2192-2342) | internal/upgrade, internal/reboot, internal/helper/system |
| serve-render | serve.py, render.py, errorlog.py; provision.py's serve-backed u_* functions | internal/serve, internal/render, internal/errorlog |
| dashboard-server | dashboard/server.py (all but the foundation's parts), sysmon.py | internal/dashboard (all files but access.go, identity.go, auth.go, server.go, access_test.go), internal/sysmon |
| api-mcp | dashboard/api_v1.py, api_v1_copies.py, api_v1_sites.py, api_v1_agents.py, mcp.py | internal/apiv1, internal/mcp |
| migrations-openapi | migrations/*.py, tools/openapi.py | internal/migrations, internal/openapi, migrations/*.py (the shims) |
| integration | bin/*, install.sh, setup/*, systemd/*, edge/*, Makefile, .github/workflows/ci.yml, tests/container/* | those files, cmd/tinyguy, .gitignore |

The foundation (done) owns go.mod/go.sum, PORT.md and internal/{cli, pyjson, pystr, pwd,
refused, audit, person, config, users, lists, version, helper (core files), helperclient,
testenv, dnsprovider/names.go}, internal/helper/*/doc.go and api.go signatures, and
internal/dashboard/{access, identity, auth, server}.go.

Python tests by unit: test_core.py is split by class (each unit ports the classes that test
its code; the config, users and lists classes are done); test_lists.py's HelperListTests and
dashboard /api/state parts go to helper-projects and dashboard-server; test_agents,
test_agent_close, test_foldertrust, test_signin_links, test_remotecontrol -> agents (rc ops'
parts -> helper-projects); test_api_v1*, test_mcp -> api-mcp; test_openapi, test_spec,
test_migrations_replay, test_migration_process, test_gemini_to_agy_migration ->
migrations-openapi (test_spec's parser cases -> serve-render); test_checks, test_errors ->
serve-render (their helper ops -> helper-sites, helper-projects); test_cleanup ->
copies-cleanup; test_dns -> dns-mail; test_plugins -> plugins; test_reboot, test_system ->
upgrade-reboot (test_system's mail parts -> dns-mail); test_secrets -> helper-credentials;
test_ssh, test_sshguide, test_markdown_inline -> ssh-api; test_termbar -> dashboard-server.

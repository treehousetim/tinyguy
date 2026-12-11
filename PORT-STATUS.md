# Go port: where it stands (2026-12-11)

Branch `go-port`. PORT.md is the port's contract (layout, conventions, units); this file is
what is done, what is checked, and what isn't. Nothing here has run on a Debian machine yet.

## What is ported

Everything Tiny Guy runs is Go, in one program, `bin/tinyguy` (cmd/tinyguy):

- The root helper: all 125 operations provision.py has (`tinyguy provision`), with the same
  request and answer JSON, refusals and audit lines, peer-credential checks and
  run-as-person calls (internal/helper, internal/person).
- The dashboard: every route server.py serves (142 /api paths), the /auth check Caddy asks,
  the live hub, the static pages (unchanged files in dashboard/static), API v1 and MCP
  (internal/dashboard, internal/apiv1, internal/mcp).
- The commands: agentjob, agents, cleanup, config, dns, dnsjob, foldertrust, lists, mail,
  migrate, openapi, pluginjob, printers, provision, reboot, remotecontrol, render, serve,
  upgrade, users, version (`tinyguy help`).
- Migrations: the work is Go (internal/migrations); `migrations/NNNN-*.py` are shims that run
  `bin/tinyguy migrate run NNNN`, so the last Python upgrader can install the first Go release.
- Main's latest change, Remote Control session names (04cf3b5), is in both the Python
  reference and the Go, carried as file changes (see Risks).

The machine side builds and runs the Go program, not `python3 -m tinyguy.*`:

- setup/build-tinyguy.sh builds bin/tinyguy from the checkout (Debian's golang-go;
  GOTOOLCHAIN fetches go.mod's version when that is older). setup/base.sh installs golang-go
  and runs it; install.sh and setup/install-tinyguy.sh build before anything else;
  migrations/_program.py runs it before the first migration of a Python-to-Go upgrade.
- Every systemd unit runs `@REPO@/bin/tinyguy ...`; bin/claude-shell asks
  `bin/tinyguy remotecontrol title`. install.sh, base.sh and the container tests use jq
  for JSON, not inline python3.
- Makefile: `make build`, `make test`, `make check` (gofmt, vet for this machine and Linux,
  the Linux build, render check on the config template, bash -n, shellcheck and actionlint
  when installed, and the Python that stays). CI does the same on ubuntu-24.04 and builds
  for linux/amd64 and linux/arm64.

### Python that stays

- The plugin API (lib/tinyguy/pluginapi.py and the modules it imports: config, lists,
  agents, plugins) stays Python as plugin API v1: plugin programs import it. python3 (3.11+)
  stays required on machines for that. tests/test_pluginapi.py checks it against the file
  formats Tiny Guy writes; CI runs it.
- The rest of lib/tinyguy, dashboard/*.py, tools/ and tests/test_*.py stay in the tree as the
  reference until Tim decides to remove them. Nothing runs them on a machine; CI runs only
  test_pluginapi, test_termbar and test_sshguide (the last two run the dashboard's
  JavaScript in node). At cutover, the reference and its tests go, in one change, so there
  is never a second codebase (PORT.md section 1).

## What tests check

- `go build ./...`, `go vet ./...` (and GOOS=linux, and the containertest tag), `go test
  ./...`: all pass on macOS (Go 1.27.5). 53 packages with tests, about 1,000 test functions,
  ported from the Python tests unit by unit (PORT.md section 9 maps them), plus golden
  files recorded from the Python (cleanup, copygit, helper copies).
- Byte-for-byte checks of JSON the Python writes: helper answers in the helper's key order,
  config.toml rewrites, lists/<account>.json, plugins.json, the OpenAPI spec
  (`tinyguy openapi --check` matches spec/api-v1.openapi.json from main).
- The dashboard's JavaScript runs in node (termbar, the plugin panel host, the agent
  buttons); CI requires node, so those don't skip there.
- shellcheck (warning level) and actionlint are clean; every shell script passes bash -n.
- The Python reference's own tests for the newest change (test_rcnames*, test_remotecontrol:
  64 tests) and test_pluginapi (8) pass with python3.12.

Skipped on this Mac, run in CI or nowhere: sysmon's /proc tests (Linux only, CI runs them);
the docker compose and running-Docker tests in internal/serve (need Docker); the real-tmux
API test skips where tmux can't start.

## Not tested

- No Debian machine has run any of it: not install.sh, setup/base.sh, the systemd units,
  the root helper over its socket as root, run-as-person with real accounts, Caddy's /auth,
  ttyd, or the dashboard behind Caddy.
- No container run (tests/container/run.sh, ssh.sh, plugins.sh) since the port. They are
  the next check: they exercise base.sh and install.sh on Debian, including the new jq lines
  (the host running them needs jq).
- The upgrade from the last Python release to the first Go release: the Python upgrader
  switching the checkout, _program.py building bin/tinyguy as root, the migrations through
  the shims, then base.sh and install.sh. Nor going back from Go to Python after a failure.
- The plugin API against files written by the Go code (its test lays the files out from
  Python, in the same formats).
- Real GitHub, DNS provider, Resend, Doppler, Tailscale and Claude Remote Control
  services; only fakes.

## Known gaps and risks

1. The release mechanism isn't decided (PORT.md section 7): building on the machine
   (what go-port does now) or CI-built release assets with checksums. Needed before the
   first Go release.
2. Main's 04cf3b5 is on go-port as file changes, not a merge. Before merging main into
   go-port again, record it (`git merge -s ours 04cf3b5`) or resolve bin/claude-shell in
   favor of go-port; otherwise git applies 04cf3b5 a second time.
3. A lone UTF-16 surrogate (\ud800) in a Remote Control name: the Python refuses it, Go
   accepts it (Go's JSON decoder makes it U+FFFD first).
4. Regex word boundaries: Go's `\b` is ASCII. The places that matter use errorlog.HasWord
   and SearchAtWord (Python's Unicode `\b`); errorlog's leading-time pattern still has an
   ASCII `\b` after a time zone, so "UTCé" differs. A new `\b` must go through those
   helpers.
5. `upgrade auto`'s order test sees the upgrade's run at its first step (geteuid), not
   through a seam that replaces the whole run as the Python test does.
6. tests/test_termbar.py duplicates internal/dashboard/termbar_test.go and still runs in CI
   and `make js`; it can go once the port is accepted. tests/test_sshguide.py has no Go port
   and stays in CI. The original PluginApiTests, PanelHostTests and AgentButtonsTests in
   test_plugins.py and test_agents.py go when those files are retired.
7. `make check` needs Python 3.10 or newer first on PATH (tests/hermetic.py); macOS's
   /usr/bin/python3 is too old.
8. Every machine needs a Go toolchain and its module cache, and builds during each upgrade
   (if the build-on-machine option stays).

## How to try it

On a Mac or Linux checkout of go-port:

    make check                       # gofmt, vet, builds, render check, scripts, Python, tests
    make dashboard                   # bin/tinyguy dashboard on 127.0.0.1:18801
    bin/tinyguy help

In containers (Docker, and jq on the host):

    tests/container/run.sh           # base.sh and install.sh on Debian
    tests/container/ssh.sh
    tests/container/plugins.sh

On a spare machine (not one people use): a fresh Debian 13 install, clone this
repository, `git checkout go-port`, then `sudo setup/base.sh` and `./install.sh` as in
README.md. To test the upgrade path, install the last Python release first, then upgrade to
a go-port tag.

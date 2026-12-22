# `.tinyguy.toml`: how a repository is served

This page is the specification for `.tinyguy.toml`, spec 1. Tiny Guy is its reference
implementation. Other hosts that serve repositories from this file follow this page, and
propose changes to it in this repository,
[treehousetim/tinyguy](https://github.com/treehousetim/tinyguy). Settings for one host
only go in names that start with `x-<host>` ([Spec version and other hosts' settings](#spec-version-and-other-hosts-settings)).
The same rules, as files a program can check, are in [`spec/`](#machine-readable-files).

A Tiny Guy serves a repository's copies (a dev site per copy, per person) as the
repository's own `.tinyguy.toml` says. Without one, a short list of plain rules (below)
covers the common setups; any other repository is code only: people can clone it, work on
it and run Claude in it, and it has no site. The file lives at the repository's top level
and is committed like any other file, so every Tiny Guy, for every organization, runs that
repository the same way.

## Without a file: the rules

The first that matches:

1. **`.tinyguy.toml`**: as written (the rest of this page).
2. **A compose file and an `up` / `up.sh` script in the same folder** (the top level, or
   `docker/`): `kind = "scripts"` with those scripts; `down` / `down.sh` if there is one,
   else `docker compose down`. A compose project name the `up` script sets is read from it
   (see [One Docker, two copies](#one-docker-two-copies)), and Doppler `project/config` pairs
   from `doppler … --project X --config Y` lines in that folder's scripts (and one level
   below). An `install` / `install.sh` script in that folder runs before `up` on every start (dependencies, e.g. `composer install`), and a
   `migrate` / `migrate.sh` script after `up`, and from **Run migrations** in the copy's ⋯ menu. Without an
   `install` script, a **Composer project** (`composer.json` at the top level or in `src/`) gets
   `composer install` before `up` when its `vendor/` is missing: through a `composer` script in
   that folder if there is one, else Composer's official image (`composer:2`).
3. **A compose file** (the top level, or `docker/`): `docker compose up -d` / `docker compose down`,
   and `install` / `migrate` scripts beside it, as in rule 2.
4. **A `package.json` with a `dev` script** (the top level, or `src/`): install from its
   lockfile (`npm ci`, `pnpm install --frozen-lockfile`, `yarn install --frozen-lockfile`)
   when `node_modules` is missing, then `<pm> run dev` with `-p $PORT -H 127.0.0.1` for
   Next.js and `--port $PORT --host 127.0.0.1` otherwise; `proxy_host = true`.
5. **Otherwise**: code only.

Compose file names: `compose.yaml`, `compose.yml`, `docker-compose.yaml`, `docker-compose.yml`.
The site service, when the file doesn't name one: the service publishing port 80 or 443,
else the first (by name) that publishes a port.

When a rule does not fit, or something more is needed (a build step, a different site
service), commit a `.tinyguy.toml`; the repository card's gear shows the file that
matches what the rule found, as a starting point.

The dashboard shows the file's settings under the repository card's gear. It refuses a
file with mistakes (unknown keys, wrong types, missing required keys) and shows the error.

At the top level, a file has `spec`, `[serve]`, `[links]`, `[env]`, `[options]`,
`[checks]`, `[secrets]`, `[seed_files]`, `[errors]` and `[pr_review]`, each optional, and names that start with
`x-`. Any other top-level key or table is an error.

## What a copy gets

| | |
|---|---|
| Ports | A block of 10: `$PORT`, `$PORT_1` … `$PORT_9`, the copy's own. The site is on `$PORT`. |
| Address | `https://<copy>-<person>.<domain>`, e.g. `https://web-alice.example.com`. Tailnet only. |
| Environment | `PORT`, `PORT_1`…`PORT_9`, `SITE_HOST` (`web-alice.example.com`), `SITE_URL` (`https://…`), `SEED_DIR` when the file has `[seed_files]`, `DOPPLER_TOKEN` when the person has added one for this repository, and the values of its [`[secrets]`](#secrets-values-the-repository-needs-and-doesnt-hold). |
| Docker | The person's own rootless Docker. For `compose` and `scripts`, an override file the Tiny Guy writes maps every port the compose files publish to the copy's ports on `127.0.0.1`, and, when the copy's project name is its own, resets `container_name` (`!reset`) for every service that sets one, so Docker names those containers by the copy's project. The repository's compose files are not changed. |
| Compose project | The copy's own: `COMPOSE_PROJECT_NAME` is the copy's name in compose's form (`web-PROJ-116` → `web-proj-116`), for every command (`prepare`, `up`, `migrate`, `down`) and for the logs. When a script sets the name itself, every copy uses that name (see [One Docker, two copies](#one-docker-two-copies)). |
| Runs as | The person, as a service (`tinyguy-serve@<copy>`), with logs in the dashboard. |

## A standard file

Most repositories need only a few lines. This one is for an API (a Docker stack started by
its own scripts):

```toml
[serve]
up = "./up.sh"
down = "./down.sh"
prepare = "./build-images"
doppler = ["api/dev_local"]
health = "/api/health"

[links]
"/api/swagger/" = "API docs (Swagger)"
"/riverui/" = "Job queue (River UI)"
"/api/health" = "API health"
```

A repository the built-in rules already serve can leave the rest out: a `[serve]` with only
`health`, `notes`, `seed` and `reset` keeps the rules for how it runs.

Every file should have a **`health`** path and **`[links]`**: they're how the dashboard knows
the site works and where to send people.

## `[serve]`: how a copy starts

What kind of setup it is comes from the keys:

| You write | It is | Tiny Guy runs |
|---|---|---|
| `command` | a dev server | `command` in the foreground, listening on `127.0.0.1:$PORT` |
| `static` | plain files | serves that folder (inside `dir`) on `$PORT`, after `prepare` (e.g. a build) |
| `up` (and `down`) | the repository's own scripts | `up` (must return once the stack is up, containers detached), then follows `docker compose logs`; `down` to stop |
| neither | Docker Compose | `docker compose up -d` / `docker compose down` |

| Key | |
|---|---|
| `command` / `up` / `down` | As above. `down` defaults to `docker compose down`. |
| `health` | A path on the site that answers **200–399** when it's working, e.g. `"/api/health"`. The dashboard shows *running* only while it does, else *not responding*. Without it, any answer below 500 counts. |
| `prepare` | Runs before starting: a build, dependencies. **When:** Docker setups, on every start (the build cache makes an unchanged rebuild quick, and the build includes code changes); a Node dev server, when `node_modules` is missing; otherwise every start. |
| `migrate` | Runs after `up` on every start (a failure fails the start), and from **Run migrations** in the copy's ⋯ menu. |
| `seed` | Fills a copy's data the first time it starts: after `migrate` (after `up` when there is no `migrate`), on a start when the copy has no seed marker. See Seed data, below. |
| `reset` | Puts the copy's data back to how it was just after `seed`, only when someone asks (**Reset data** in the copy's ⋯ menu). |
| `doppler` | `["project/config", …]` its scripts read; each person adds a token for them under **Doppler tokens**. |
| `dir` | The folder the commands run in, inside the repository (default `.`). |
| `notes` | `["…"]`: shown on the repository card. |

Rarely needed; each is worked out when not set:

| Key | |
|---|---|
| `compose_files` | The compose files, from the repository's top level. Default: `compose.yaml` / `docker-compose.yml` (or `.yml`/`.yaml`) in `dir`. |
| `site_service` | The compose service that serves the site (its first published port goes on `$PORT`). Default: the one publishing 80 or 443, else the first that publishes a port. |
| `proxy_host` | `true` sends `Host: 127.0.0.1:<port>` upstream: dev servers that refuse unknown host names (Vite, Astro). |
| `prepare_when` | `always`, `never`, `images` (only when an image the compose files use isn't built yet), or `missing:<path>`. |
| `kind` | `command`, `scripts` or `compose`, to set the kind explicitly. |
| `needs` | `docker`, `node`, `doppler`: worked out from the setup; checked before starting. |

Unknown keys are an error, except names that start with `x-` ([other hosts' settings](#spec-version-and-other-hosts-settings)).
`project_name` is accepted and hosts ignore it: it named a compose project that the
repository's scripts set, and hosts read that name from the scripts
([One Docker, two copies](#one-docker-two-copies)). The gear says it isn't used.
All paths are inside the repository (no `/…`, no `..`).

Every command gets, as environment variables, and so do the copy's terminal and its Claude:

- `PORT` and `PORT_1`, `PORT_2`, … (the copy's own ports), `SITE_HOST` and `SITE_URL` (its address);
- `SEED_DIR`, the folder with the repository's seed files, when the file has `[seed_files]`;
- `COPY_<COPY>_URL` and `COPY_<COPY>_PORT` for each of **the same person's** served copies
  (`shop-site` → `COPY_SHOP_SITE_URL`), so repositories that talk to each other
  can find each other. Each person's copies get only that person's copies;
- `DOPPLER_TOKEN`, when the person has a token for it;
- the repository's **`[env]`** (below), then the person's **options**, which take precedence;
- the repository's [**`[secrets]`**](#secrets-values-the-repository-needs-and-doesnt-hold), with the values the host has. A name appears in only one
  of `[env]`, options and `[secrets]`, so their order only sets the reading order.

## One Docker, two copies

A person can have two copies of one repository (two branches, say), and both run on that
person's one Docker. A file must be able to run twice on one Docker daemon: no fixed
`container_name` it depends on, no fixed host ports, no project name hard-coded in scripts.
Hosts warn when a script hard-codes a project name.

- **Ports**: the override file maps every published port to the copy's own ports.
- **Container names**: the override file resets `container_name`, so a copy's containers are
  named `<project>-<service>-1`. Scripts reach a container with `docker compose exec <service>`
  (or `docker compose ps -q <service>`), not by a fixed name.
- **Project name**: Tiny Guy sets `COMPOSE_PROJECT_NAME` to the copy's name. A script that passes
  `--project-name X` or `-p X` to `docker compose`, or sets `COMPOSE_PROJECT_NAME=X`, overrides it:
  every copy then shares project `X`, and starting one copy replaces the containers of the other.
  Tiny Guy uses `X` for the copy's logs and Stop, leaves `container_name` as the compose files set
  it, and warns on the repository card's gear and in the copy's start log. It reads the name from
  the `up` and `down` commands and the scripts they run. A name from a
  variable (`-p "${COMPOSE_PROJECT_NAME:-web}"`) isn't a hard-coded one.

A copy that an earlier Tiny Guy started has its containers under the project name compose chose
then. Its next Start, Stop or Migrate finds them (by the copy's override file) and keeps using
that name for the copy, so Stop and Restart stop them and its volumes stay.

**A copy is its compose project and its folder.** When the host deletes a copy, it runs
`docker compose --project-name <the copy's project> down -v --remove-orphans`, removes any
container, volume or network still labeled with that project, then deletes the copy's folder.
There is no separate teardown command: data a copy keeps anywhere else (a bind mount outside
its folder, a database on another host) isn't deleted with it. When the project name is
hard-coded and another of the person's copies uses it too, the host leaves that project as it is.

## `[env]`: fixed settings

Settings every copy gets, the same for everyone. A value may use `${NAME}` for any of the
above, and `${HOME}`:

```toml
[env]
APP_URL = "${SITE_URL}"
SITE_ORIGIN = "${COPY_SHOP_SITE_URL}"
LOG_LEVEL = "info"
```

Names are `UPPER_CASE`, and can't be Tiny Guy's own. `COMPOSE_PROFILES` can't be an `[env]`
name either: it is an option only ([Optional services](#optional-services)). The values are committed with the
repository, so put secrets in [`[secrets]`](#secrets-values-the-repository-needs-and-doesnt-hold).

A repository's defaults are for development: safe to run with nothing sent outside (mail, SMS,
chat and payment calls off or pointed at sandboxes), and working when the host sets none of its
variables, as on a laptop. Put them in the app's own config, or in the compose file as
`${NAME:-default}` so a host or a person can override them. A plain value under `environment:`
can't be overridden, and compose interpolation reads the shell environment and compose's `.env`,
not files listed in `env_file:`. A host adds only its own values (`PORT`, `SITE_HOST`,
`SITE_URL`, secrets, …), and a repository doesn't behave differently depending on which host it
is on: a copy on any host runs the way a developer's does.

## `[links]`: where to go on the site

The pages people open, in order, each with a description. Paths are on the copy's own site,
so every copy and every person gets working links. The dashboard shows them on the copy's
Site line; the address itself opens the first one. Without `[links]`, the address opens `/`.

```toml
[links]
"/" = "Home"
"/admin/" = "Admin"
```

`[links]` works without `[serve]` too (the rules then decide how it's served).

## Options: settings a copy starts with

A repository can declare **options**: named settings that its copies' sites start with, as
environment variables. People pick values in the dashboard (a copy's Options button) for
**one copy**, **every copy on a branch**, or **the whole repository** (everyone's copies).
The most specific value applies: copy, then branch, then repository, then the file's `default`.
Values are kept on the Tiny Guy, never written into the repository; the file only says what
exists. A file with only `[options]` (no `[serve]`) lets the rules decide how it's served.

```toml
[options.PHP_DEPRECATIONS]
label = "Show PHP deprecation notices"
choices = ["on", "off"]   # a dropdown; default = true/false makes an on/off; else text
default = "on"
restart = "php"           # shown after a change: the compose service to restart (default: the site)
help = "Off hides E_DEPRECATED until the libraries are upgraded."
```

`type` (`choice`, `bool` or `text`) can be written, but is worked out: `choices` means a
dropdown, a `default` of `true` or `false` means on/off, anything else is text.

The values reach the copy's `prepare`, `install`, `up`, `migrate`, `down` and `command` as
environment variables (beside `PORT`, `SITE_URL`, …). The repository decides how to use
them, e.g. in a compose file:

```yaml
    volumes:
      - ./etc/php/deprecations-${PHP_DEPRECATIONS:-on}.ini:/usr/local/etc/php/conf.d/zz-deprecations.ini:ro
```

Names are `UPPER_CASE` (letters, digits, `_`). Tiny Guy's own variables can't be options
(`PORT`, `PORT_*`, `SITE_HOST`, `SITE_URL`, `SEED_DIR`, `DOPPLER_TOKEN`, `COMPOSE_*`, `TINYGUY_*`, `PATH`, …).
The one `COMPOSE_` name that can be an option is `COMPOSE_PROFILES` ([Optional services](#optional-services)).
Variables that start programs or change how they load code can't be options either, at any
level: `NODE_OPTIONS` and other `NODE_*` (except `NODE_ENV`), `GIT_*`, `PYTHON*`, `PERL*`,
`RUBY*`, `LD_*`, `NPM_CONFIG_*`, `SSH_*`, `GH_*`, `GITHUB_*`, names ending in `_OPTIONS` or
`_OPTS`, `PROMPT_COMMAND`, `BASH_ENV`, `HOME`, `SHELL`, and others (the full list:
`DENIED_OPTIONS` in `lib/tinyguy/serve.py`).

Who sets what:

- **Your copy**: you, for declared options and for **undeclared** variables you add from the
  dashboard.
- **A branch or the whole repository** (everyone's copies): admins, for options the
  repository declares. A copy applies only the values its own repository file declares.
  Everyone sees those values.

A change takes effect the next time the site starts (Restart). Values are visible to the
people on the machine, so put secrets in [`[secrets]`](#secrets-values-the-repository-needs-and-doesnt-hold).

## `[secrets]`: values the repository needs and doesn't hold

The secrets a copy needs (API keys, passwords for outside services), listed by name. The file
says what each one is for. The values come from the host and are never written into the
repository.

```toml
[secrets]
STRIPE_SECRET_KEY = "Stripe test-mode secret key (sk_test_…), from the Stripe dashboard"
MAIL_API_TOKEN = "Sending token for the mail service's sandbox"
```

| | |
|---|---|
| Name | `UPPER_CASE` (letters, digits, `_`), as for `[env]`. Not a name the host sets itself (`PORT`, `SITE_URL`, `SEED_DIR`, `COMPOSE_*`, …), not `COMPOSE_PROFILES` (an option only) and not one on the denied list (`DENIED_OPTIONS`). A name can't also be in `[env]` or `[options]`. |
| Value | A description: one line, not empty, saying what the secret is and where it comes from. People read it when they supply the value. |

**Where the values come from.** The host keeps them outside the repository, and decides how
people supply them. Doppler is one way: a host may read the values from a Doppler config. A
host doesn't write a value into the copy's folder, its logs or its dashboard.

**Where they go.** Each value is in the environment of every command the host runs for the
copy (`prepare`, `install`, `up`, `migrate`, `seed`, `reset`, `down`, `command`), of every
check, and of the copy's terminal and its Claude, the same as `[env]` and options. Anything
run there can read them, so declare only values a person working on the copy may see: sandbox
and test-mode keys, never production ones. A Docker setup passes each one into the containers
that need it, as it does for options:

```yaml
services:
  app:
    environment:
      - STRIPE_SECRET_KEY
      - MAIL_API_TOKEN
```

**A missing value.** A copy with a secret the host has no value for still starts. The variable
is unset (not empty) in its commands, and the host shows which secrets are missing, by name,
on the copy. The repository decides what its site does without one.

Names inside `[secrets]` that start with `x-` are skipped, as everywhere else
([other hosts' settings](#spec-version-and-other-hosts-settings)).

The errors that refuse the file:

| | |
|---|---|
| `[secrets]` isn't a table | `[secrets] must be a table of NAME = "description"` |
| A name that isn't `UPPER_CASE`, is the host's own or is denied | `secrets: stripe_key isn't allowed (UPPER_CASE, and not one the host sets itself)` |
| A description that isn't one line of text, or is empty | `secrets: STRIPE_SECRET_KEY must have a one-line description` |
| A name also in `[env]` or `[options]` | `secrets: STRIPE_SECRET_KEY is also in [env]` (or `[options]`) |

### On a Tiny Guy

- **Supplying values.** Each person sets their own under **Settings → Personal → Secrets**,
  which lists every repository that declares secrets, with each name, its description and
  whether your copies have a value. A value isn't shown again after it's saved: the page shows
  that it is set, and when. An admin can set a **shared** value for a repository, or share
  their own: everyone's copies of it use the shared value unless they set their own. Your own
  value comes first, then the shared one.
- **Where they're kept.** Outside every home folder: your own values in
  `/etc/tinyguy/secrets/people/<account>.json` (root, 600), shared ones in
  `/etc/tinyguy/secrets/shared/<owner>__<repo>.json` (root:dev 640, so anyone with an account
  on the machine can read them). Each copy's values are written to
  `~/.config/tinyguy/serve/<copy>/secrets.env` (yours, 600) when its site starts and whenever
  a value changes. Its commands, terminal and Claude read them from there into their
  environment, never onto a command line.
- **Doppler.** Tiny Guy doesn't read values from Doppler itself. It gives the copy's commands
  its Doppler token (`DOPPLER_TOKEN`), and a repository that reads Doppler runs its commands
  under `doppler run`, which sets every name in the config over the environment (unless the
  command passes `--preserve-env`). So a command run under `doppler run` gets Doppler's value
  for every name the copy's Doppler token supplies, whatever is set on the Tiny Guy; anything
  outside `doppler run` (the terminal, Claude) gets the value set on the Tiny Guy. A declared
  secret that the token supplies isn't shown as missing: at each Start, Tiny Guy asks Doppler
  which names the configs the repository reads have (`doppler secrets --only-names`, names
  only).
- **Missing.** The copy's card shows "Missing secrets: NAME, NAME", linked to Settings, and
  its start log names them. The repository card's gear lists the secrets it declares, with
  their descriptions.
- **Values** are one line, up to 4,096 characters, with no control characters: encode a
  multi-line value (a key file) with base64.

## Optional services

A service in a profile doesn't start unless the copy's COMPOSE_PROFILES option turns it on.
Compose files put services that not every copy needs in
[profiles](https://docs.docker.com/compose/how-tos/profiles/):

```yaml
services:
  web:
    build: .
    ports: ["80"]
  search:
    image: opensearchproject/opensearch:2
    profiles: [search]
  webhooks:
    build: .
    command: ./bin/webhook-worker
    profiles: [webhooks]
```

and the repository declares the option, so people pick them per copy, branch or repository:

```toml
[options.COMPOSE_PROFILES]
label = "Optional services"
choices = ["", "search", "webhooks", "search,webhooks"]
default = ""
help = "search starts OpenSearch; webhooks starts the webhook worker."
```

A person can also set `COMPOSE_PROFILES` on their own copy when the repository doesn't declare
it. Its value is a comma-separated list of profile names, as `docker compose` reads it. Tiny Guy
passes it to every command it runs for the copy (`prepare`, `install`, `up`, `migrate`, the
logs) and to the copy's Claude, so `docker compose` in those starts and shows the profiles'
services. Stop runs `down` with `COMPOSE_PROFILES=*`, so it stops every profile's services the
copy started, also after the option has changed. `COMPOSE_PROFILES` is the one `COMPOSE_` name
an option may have, and it is an option only: `[env]` and `[secrets]` refuse it with the same
error as Tiny Guy's own names (`env: COMPOSE_PROFILES isn't allowed …`). Tiny Guy sets
`COMPOSE_FILE` and `COMPOSE_PROJECT_NAME` itself. Tiny Guy releases v0.18.19 to v0.18.24 accept
`COMPOSE_PROFILES` in `[env]` and `[secrets]`.

**Without compose** (a `command` dev server, or scripts that start their own processes), a
plain option does the same: declare it, and have the start script read it.

```toml
[serve]
command = "./dev.sh"

[options.START_WORKER]
label = "Start the webhook worker"
default = false
```

```sh
#!/bin/sh
# dev.sh
if [ "${START_WORKER:-false}" = true ]; then
  ./bin/webhook-worker &
fi
exec ./bin/server --port "$PORT"
```

## `[checks]`: tests and other checks

Commands that say whether a copy's code works: its tests, a linter, a type check. A host
runs them when asked (a person's button, an agent finishing a piece of work) and shows which
passed.

```toml
[checks.test]
run = "docker compose exec -T app vendor/bin/pest --log-junit build/junit.xml"
needs = "site"
report = "build/junit.xml"
required = true
timeout = 900

[checks.lint]
run = "npm run lint"
```

`test` is the conventional name for the repository's main test run.

| Key | |
|---|---|
| `run` | Required. The command: one line, run in `dir` (from `[serve]`, default `.`). Exit 0 passes; any other exit fails. |
| `needs` | `"site"` or `"none"` (default). `"site"`: before running, the host starts the copy if it isn't running and waits until `health` answers. `"none"`: the check runs whether the copy is running or not, and doesn't depend on it. |
| `report` | A JUnit XML file the check writes, as a path inside the repository, relative to `dir`. The host shows the tests in it, each passed or failed. |
| `required` | `true` or `false` (default). Whether the check must pass for the copy's work to count as ready. |
| `timeout` | How long the check may run, in whole seconds, 1 or higher. Without it, the host's default applies (Tiny Guy: 1800). A host may set a lower ceiling of its own. |

Unknown keys are an error, except names that start with `x-`.

**Names.** A check's name is lowercase letters, digits, `-` and `_`, starting with a letter:
`test`, `lint`, `e2e`, `type-check`. A name that starts with `x-` is a check for one host and
is skipped by the others.

**What a check gets.** The same environment as every command: the copy's ports, `SITE_HOST`
and `SITE_URL`, `[env]`, options and secrets. A `"site"` check reaches the site at `SITE_URL`
or `127.0.0.1:$PORT`, or runs inside its containers with `docker compose exec -T`.

**Running.** The host runs a copy's checks one at a time, in the order the file lists them,
or only the ones a person asks for. One check failing doesn't stop the others.

**Results.** Each check ends as one of:

- **passed**: it exited 0.
- **failed**: it exited with anything else.
- **timed out**: it ran for `timeout` seconds. The host stops it and everything it started,
  and counts it as failed.
- **not run**: `needs = "site"` and the site didn't answer `health` within the host's own
  limit on the wait. Counts as failed.

The exit code alone decides passed or failed. `report` adds detail and never changes the
result. Before running, the host removes any existing file at that path, so results from an
earlier run are never shown. After the check ends, whatever the result, the host reads the
file if it's there. A report that is missing, or isn't JUnit XML, is noted beside the result.

**Required checks.** A host that decides whether a copy's work is ready (for example, before
marking a pull request ready for review) requires every check with `required = true` to
pass. The other checks are shown and don't decide. A file with no required checks lets
nothing block on checks.

### Checks on a Tiny Guy

- **Running them.** A copy's **Checks** button (the checklist icon) opens its checks: **Run
  checks** runs every check in order, and each check has its own **Run**. The run is a
  background job that carries on if the page is closed; **Stop** ends it. In a terminal, and
  for the copy's Claude, `dev check <copy>` runs them all and `dev check <copy> <name>` one;
  both record the result the dashboard shows. One run at a time per copy.
- **How.** Each check runs as the person, as `bash -lc <run>` in `dir`, with the environment
  the copy's `migrate` gets (for Docker setups also `COMPOSE_FILE` and `COMPOSE_PROJECT_NAME`),
  in a process group of its own. At `timeout` the whole group gets SIGTERM, then SIGKILL 10
  seconds later; anything the check leaves running in its group when it ends is stopped too.
  The default timeout is 1800 seconds and the ceiling 3600: a longer `timeout` is lowered to
  3600, and the repository card's gear says so. A `"site"` check starts the copy's site if it
  isn't running and waits up to 10 minutes for `health`. `dev check` can start only a site
  that was started once before (it has its ports); **Run checks** also starts one that never
  was, as **Start** does.
- **Results.** Each check's last result (passed, failed with its exit code, timed out, or not
  run), how long it took, the last 80 lines of its output, and the failed tests from its
  `report` are kept per copy in `~/.config/tinyguy/serve/<copy>/checks.json`, with its whole
  output in `checks/<name>.log` beside it. A stopped run leaves the checks it didn't finish
  with the result they had before.
- **On the copy.** Nothing while every required check passes, or hasn't run. When a required
  check failed on its last result: "Required check failed: test", with a link to the result.
  While checks run: which one is running.
- **The copy's Claude** gets the list of checks, which are required, and the `dev check`
  commands in its system prompt (`--append-system-prompt`), and every coding agent gets
  `TINYGUY_CHECKS`, e.g. `test (required): ./test; lint: npm run lint`.
- **The gear** lists the checks with their settings.

Tiny Guy releases before v0.18.21 refuse a file with a `[checks]` table (an unknown top-level
table).

## Seed data: `seed`, `reset` and `[seed_files]`

A copy's database starts empty. `seed` fills it the first time; `reset` puts it back.

```toml
[serve]
up = "./up.sh"
migrate = "docker compose exec -T app ./migrate"
seed = "docker compose exec -T app ./seed"
reset = "docker compose exec -T app ./reset"

[seed_files]
"accounts.sql.gz" = "Anonymized accounts and orders (about 40 MB), from the nightly export"
```

| Key (in `[serve]`) | |
|---|---|
| `seed` | Fills a copy's data the first time it starts. It runs after `migrate` (after `up` when there is no `migrate`), on a start when the copy has no seed marker. A failure fails the start, and the next start runs it again, so it must be safe to run twice. |
| `reset` | Puts the copy's data back to how it was just after `seed`. It runs only when a person or a host action asks for it, never on a start. The host starts the copy first if it isn't running. Without `reset`, the host offers no reset. `reset` without `seed` is allowed (a database image that seeds itself, below). |

**The seed marker.** The host records, per copy, that seeding finished. The marker is never in
the repository. The host sets it after the first start that runs `seed` successfully or, with no
`seed` command, after the first start that succeeds. The host clears it when it removes the
copy's data (its volumes) or the copy, so the next start seeds again. `reset` leaves it set.

`seed` is what the host runs on a copy's first start, and `reset` is what it runs when asked.
People and agents can run any other data commands in the copy themselves, with the copy's
environment, and the host doesn't track them: `reset` discards that data, and data every copy
should have belongs in `seed` or a seed file. A repository whose copies need fresh data on demand
provides `reset`; without it, a copy's data starts over only when the host removes the copy's
data (its volumes).

Setup that isn't data and must happen before `up` (an `.env` file, an app key, folder
permissions) goes in `prepare` or `install`, written so that running it again changes nothing.

A full start runs `prepare`, `install`, `up` and `migrate`, then `seed` when the copy has no
marker.

### `[seed_files]`: files that aren't in the repository

Data too large, or too private, to commit: a database dump, uploaded files. The file names them,
each with a description. The host keeps the files and provides them, the same set for every copy
of the repository.

| | |
|---|---|
| Name | A file name: letters, digits, `.`, `-` and `_`, not starting with `.`. No folders. |
| Value | A description: one line, not empty, saying what the file is and where it comes from. People read it when they supply the file. |

The host puts the files in one folder outside the repository and gives its path as `SEED_DIR` to
every command (as it does `PORT`), so a compose file can use `${SEED_DIR}` when the copy starts.
The folder and its files are read-only to the copy.

Before a start that would seed (the copy has no marker), the host checks that every file in
`[seed_files]` is in `SEED_DIR`. When one isn't, the start fails without running anything and
names it: `seed files missing: accounts.sql.gz (Anonymized accounts and orders …)`. A copy that
is already seeded starts without them.

**Without a `seed` command.** A database image that runs the files in
`/docker-entrypoint-initdb.d` when its data folder is empty (MariaDB, MySQL, PostgreSQL) can take
them directly:

```yaml
services:
  db:
    image: mariadb:12
    volumes:
      - ${SEED_DIR}:/docker-entrypoint-initdb.d:ro
      - db-data:/var/lib/mysql
```

The image loads them on the copy's first start, and skips them once its volume has data, which
matches the seed marker's rule. A `reset` for this setup removes the volume and starts the copy
again. Here only the database's container and volume, so the rest of the copy keeps running:

```toml
[serve]
reset = 'docker compose rm -s -f db && docker volume rm "${COMPOSE_PROJECT_NAME}_db-data" && docker compose up -d db'

[seed_files]
"accounts.sql.gz" = "Anonymized accounts and orders (about 40 MB), from the nightly export"
```

`SEED_DIR` is the host's own variable: it can't be an `[env]` name, an option or a secret.

### On a Tiny Guy

- **The marker** is the file `seeded` in the copy's state folder,
  `~/.config/tinyguy/serve/<copy>/seeded`, in the person's own account. A copy cloned again
  starts without it. A dev server (`command`) seeds before its command starts.
- **The files** are machine-wide, one folder per repository:
  `/var/lib/tinyguy/seed/<owner>__<repo>/` (in lower case), readable by everyone with an
  account (the `dev` group) and by their containers, and written only by Tiny Guy's account
  helper.
- **Admins upload them** on the Settings page, **Machine** tab, under **Seed files**: each
  repository whose `.tinyguy.toml` (in anyone's copy) has `[seed_files]`, each file with its
  description and whether it is on the machine (its size and date), with **Upload**,
  **Replace** and **Remove**. A file can be up to 5 GB, and an upload must leave 1 GB of disk
  free. It goes to the disk as it arrives, and replaces the old file only once all of it is
  there.
- **Reset data** is in the copy's ⋯ menu when the file has `reset`. It asks
  for the copy's name in the page, saying that the copy's data is replaced; then it starts the
  copy if it isn't running, runs `reset`, and sets the marker.

Tiny Guy releases before v0.18.23 refuse a file with a `[seed_files]` table (an unknown
top-level table) or a `seed` or `reset` key in `[serve]` (an unknown key).

## `[errors]`: where errors appear

Where a copy's errors are written: log files in the repository, and the output of compose
services. A host reads them, picks out the error entries by their format, and groups repeats.

```toml
[errors]
files = ["storage/logs/app.log"]   # paths inside the repository
services = ["php", "nginx"]        # compose services whose output to read
format = "php-fpm"                 # php-fpm, nginx, json-lines or plain
```

| Key | |
|---|---|
| `files` | Log files, from the repository's top level (inside it: no `/…`, no `..`). |
| `services` | Compose services whose output (`docker compose logs`) is read. |
| `format` | How entries are picked out of the sources that don't name their own format. Default: `plain`. |

At least one file or service. A source with a format of its own is a table:
`{ path = "…", format = "…" }` in `files`, `{ service = "…", format = "…" }` in `services`. A
PHP application whose own log is plain text, with PHP-FPM and nginx in compose:

```toml
[serve]
up = "./up"
down = "./down"
health = "/login/"

[errors]
files = ["storage/logs/laravel.log", { path = "storage/logs/worker.jsonl", format = "json-lines" }]
services = [{ service = "php", format = "php-fpm" }, { service = "nginx", format = "nginx" }]
format = "plain"
```

| Format | Error entries |
|---|---|
| `php-fpm` | PHP's `Fatal error`, `Parse error`, `Recoverable fatal error` and `Warning` lines (an `error_log` file, or `PHP message:` lines in PHP-FPM's output), with the stack trace after them; PHP-FPM's own `WARNING`, `ERROR`, `ALERT` and `EMERG` lines; and slowlog entries (below). |
| `nginx` | The error log's `[error]`, `[crit]`, `[alert]` and `[emerg]` lines. |
| `json-lines` | One JSON object per line whose `level`, `severity` or `levelname` is error or higher: `error`, `err`, `severe`, `critical`, `crit`, `alert`, `fatal`, `emergency`, `emerg` or `panic` (any case), or a number from 50 to 99 (pino, Bunyan) or of 400 and more (Monolog). The message is `message` or `msg`, followed by `err.message` or `error` when there is one; the time is `time`, `timestamp`, `@timestamp`, `ts`, `datetime`, `date` or `asctime` (a number is seconds, or milliseconds when it is over 10¹¹); the stack trace is `stack`, `stack_trace`, `exc_info`, `err.stack`, `error.stack` or `exception`. |
| `plain` | Lines containing `ERROR`, `FATAL`, `CRITICAL` or `Exception`, and the stack-trace lines after them (indented lines, `#0 …`, `[stacktrace]`, `Caused by:`); a Python traceback is one entry, with its last line as the message. |

**PHP-FPM's slowlog.** With `request_slowlog_timeout` set, PHP-FPM writes an entry to its
`slowlog` for each request still running after that time: a header line, the script, then the
PHP frames running at that moment, innermost first.

```
[08-Dec-2026 20:52:14]  [pool www] pid 7
script_filename = /var/www/html/slow.php
[0x0000ffff8fc15150] usleep() /var/www/html/slow.php:3
[0x0000ffff8fc150f0] wait_for_gateway() /var/www/html/slow.php:8
[0x0000ffff8fc15080] charge() /var/www/html/slow.php:11
```

The `php-fpm` format reads each one as a warning, `still running after request_slowlog_timeout:
/var/www/html/slow.php`, with the frames as its stack trace, and groups repeats as it does other
entries. A slowlog file is a source of its own in `files` (`slowlog = /proc/self/fd/2` in the pool
puts the entries in the service's output instead).

### Levels

Each entry is `fatal`, `error` or `warning`. Every host gives a line the same level:

| Format | `fatal` | `error` | `warning` |
|---|---|---|---|
| `php-fpm` | `PHP Fatal error` and `PHP Parse error`; PHP-FPM's `ALERT` and `EMERG` lines; a pool's line that a child `exited on signal`, or that a request timed out and its child is `terminating` | `PHP Recoverable fatal error`; PHP-FPM's `ERROR` lines | `PHP Warning`; PHP-FPM's other `WARNING` lines; a slowlog entry (`script_filename = …`) |
| `nginx` | `[emerg]`, `[alert]` and `[crit]` | `[error]` | none |
| `json-lines` | `fatal`, `panic`, `emergency`, `emerg`, `alert`, `critical` and `crit`; a number from `60` to `99` (pino, Bunyan), or of `500` and more (Monolog) | `error`, `err` and `severe`; a number from `50` to `59`, or from `400` to `499` | none |
| `plain` | Lines containing `FATAL` or `CRITICAL` | Lines containing `ERROR` or `Exception`; a Python traceback on its own (`Traceback (most recent call last):`) | none |

A line that matches more than one level takes the highest (`ERROR … CRITICAL` is `fatal`). A
group shows the level of its latest entry.

### What an app sends to `ERRORS_URL`

A host may give a copy `ERRORS_URL` and `ERRORS_TOKEN`, for the app to send its own errors to.
This is the request an app sends; Tiny Guy doesn't set `ERRORS_URL` or receive anything.

```
POST $ERRORS_URL
Authorization: Bearer $ERRORS_TOKEN
Content-Type: application/json

{"errors": [
  {
    "event_id": "0b7d4c55-9a1e-4c55-9a1e-2b3c4d5e6f70",
    "occurred_at": "2026-12-08T20:19:36.978Z",
    "level": "fatal",
    "message": "Uncaught RuntimeException: Payment gateway timeout for order 1042",
    "kind": "RuntimeException",
    "file": "/var/www/html/app/Payments.php",
    "line": 3,
    "trace": [
      {"file": "/var/www/html/app/Checkout.php", "line": 41, "function": "charge",
       "class": "App\\Payments"}
    ],
    "source": "server",
    "request": {"method": "POST", "url": "/checkout"}
  }
]}
```

The body is `{"errors": [report, …]}`: at most 50 reports, and at most 1 MB. Any 2xx response
means the host accepted them.

| Field | |
|---|---|
| `event_id` | **Required.** Text, unique to this error. A retry with the same `event_id` does nothing. |
| `occurred_at` | **Required.** When it happened: ISO 8601, in UTC (`2026-12-08T20:19:36.978Z`). |
| `level` | **Required.** `fatal`, `error`, `warning` or `notice`. |
| `message` | **Required.** Text. |
| `kind` | The exception class or error type (`RuntimeException`, `TypeError`). |
| `file`, `line` | Where it was raised: text, and a whole number. |
| `trace` | A list of frames, `{file, line, function, class}`, innermost first. No arguments. |
| `previous` | The exceptions that caused it: a list of `{kind, message, file, line, trace}`. |
| `source` | `server`, `cli` or `browser`. |
| `request`, `user`, `context` | Objects. The app redacts secrets (passwords, tokens, cookies) from them before sending. |

A host may accept more fields, and ignores fields it doesn't know. When `ERRORS_URL` or
`ERRORS_TOKEN` is unset or empty, the app sends nothing and keeps working.
[`spec/errors-report.schema.json`](https://github.com/treehousetim/tinyguy/blob/main/spec/errors-report.schema.json)
is the request body as JSON Schema.

`ERRORS_URL` and `ERRORS_TOKEN` are the host's own: they can't be options, `[env]` names or
secrets. A host that sets `ERRORS_URL` may leave out a `php-fpm` source's `PHP message:` lines,
which the app reports itself.

### On a Tiny Guy

A copy's **Errors** button, on its Site line, opens a list it reads from the sources at that
moment, as the person whose copy it is: the last 2 MB of each file, and of each service's output.
Repeats are grouped: the same message once numbers, ids and hex values are taken out (a file's
line number, `index.php:3`, stays). Each group shows the latest message, its level and source,
when it was last seen and how many times it appears, newest first; a time without a zone is read
as UTC. Nothing reads the logs in the background. While the copy's site is running, or has
failed, the copy shows **Errors: N since it started** when there were errors since it last
started, and nothing when there were none.

The copy's Claude, and anyone in a terminal, reads the same list with `dev errors <copy>`
(`--since-start`: only since the site last started; `--json`: the list as JSON). Claude is
told at its start where the copy's errors are written and about `dev errors`, beside its checks.

Tiny Guy doesn't set `ERRORS_URL` or `ERRORS_TOKEN`.

Tiny Guy releases before v0.18.24 refuse a file with an `[errors]` table (an unknown top-level
table). Tiny Guy v0.18.24 gives `critical` as a fourth level (nginx's `[crit]`, PHP-FPM's
`ALERT` and `EMERG`, and `critical`, `crit`, `alert` and Monolog's 500 to 599 in JSON lines),
reads a pool's line about a killed child as `warning`, and doesn't read slowlog entries or
`CRITICAL` in `plain`.

## `[pr_review]`: reviewing a pull request

Which of the repository's agent commands reviews a pull request, and which one fixes what a
review found. A host that reviews pull requests runs them; a host that doesn't checks the
table and uses nothing in it. Nothing here makes a host merge or approve a pull request.

```toml
[pr_review]
command = "pr-review {pr}"
fix     = "pr-review {pr} --fix"
fix_on  = ["nonblocking", "blocking"]
```

| Key | |
|---|---|
| `command` | Required. The command that reviews a pull request. It doesn't change code. |
| `fix` | The command that fixes what a review of the same pull request found. |
| `fix_on` | `["nonblocking"]`, `["blocking"]` or both: the review results after which a host that fixes unattended runs `fix`. Without it, or with `[]`, the host only reports. |

Unknown keys are an error, except names that start with `x-`.

**A command** (`command` and `fix`) is one of the repository's own agent commands and its
arguments, as a person types it after the slash: `pr-review {pr}` for
`.claude/commands/pr-review.md`, `frontend:review {pr}` for a namespaced one.

- The name comes first: letters, digits, `-` and `_`, with `:` between its parts, 64
  characters at most. No leading `/`, no path.
- Arguments follow one space after the name. The whole value is one line of 500 characters at
  most, with no control characters (so no tab).
- `{pr}` is replaced with the pull request's number, wherever it appears. It is the only
  placeholder: any other `{…}` (`{branch}`, `{}`) is an error.

**Results.** A review ends in exactly one of:

- **passed**: nothing worth acting on.
- **nonblocking**: things worth fixing that need not stop the work.
- **blocking**: something that should stop it.
- **failed**: the command couldn't do its job.

How a host learns the result from the agent is the host's own business.

**Fixing.** `fix` runs after a review of the same pull request. It fixes what has a clear
fix, leaves what needs a person's decision, and ends in one of the same four results, which
describes what is still open.

**`fix_on`.** Each of `nonblocking` and `blocking` at most once; `passed` and `failed` can't
be named. A file with `fix_on` and no `fix` is an error, also when the list is empty.

### On a Tiny Guy

Tiny Guy doesn't review pull requests. It checks the table as above, refuses a file that
breaks these rules, and uses nothing in it. Tiny Guy releases before v0.19.27 refuse a file
with `[pr_review]` as an unknown key.

## Examples

A Node dev server (an Astro site in `src/`):

```toml
[serve]
dir = "src"
prepare = "npm ci"
command = "npm run dev -- --host 127.0.0.1 --port $PORT"
proxy_host = true
health = "/"

[links]
"/" = "Home"
```

A plain Docker Compose stack, with a migration step:

```toml
[serve]
migrate = "docker compose exec -T app ./migrate"
health = "/healthz"

[links]
"/" = "App"
"/admin/" = "Admin"
```

A PHP application `web` (its own `docker/up` and `docker/down`) with an option:

```toml
[serve]
dir = "docker"
up = "./up"
down = "./down"
migrate = "./migrate"
doppler = ["web/dev"]
health = "/login/"

[links]
"/login/" = "Sign in"

[options.PHP_DEPRECATIONS]
label = "Show PHP deprecation notices"
choices = ["on", "off"]
default = "on"
restart = "php"
```

## Spec version and other hosts' settings

```toml
spec = 1
```

`spec` is the version of this specification the file was written for: a whole number, at the
top level. Without it, the file is read as spec 1. A host refuses a file written for a newer
spec than it reads, and says which. Tiny Guy reads up to spec 1, and refuses `spec = 2` with:

```
.tinyguy.toml: written for spec 2; this Tiny Guy reads up to spec 1 (upgrade Tiny Guy)
```

A `spec` that isn't a whole number of 1 or higher (`spec = "1"`, `spec = 0`, `spec = 1.0`)
is an error: `spec must be a whole number, 1 or higher`.

**`x-` names** hold settings for one host that other hosts don't read. A key or table whose
name starts with `x-` (lowercase), at any level, is skipped, whatever its value: no error and
no warning. That covers top-level tables, keys inside `[serve]`, `[links]`, `[env]`,
`[secrets]` and `[options.NAME]`, and option names in `[options]`. Every other unknown key or table is an
error that refuses the file. A host's own names start with the host's name, for example Toby's:

```toml
[x-toby]
preview = true

[x-toby.env]
PREVIEW_MODE = "1"

[serve]
up = "./up.sh"
x-toby-timeout = 900

[options.PHP_DEPRECATIONS]
choices = ["on", "off"]
default = "on"
x-toby-hidden = true
```

`[env]`, `[options]` and `[secrets]` never read an `x-` name as a variable: names there are `UPPER_CASE`.
Names are case-sensitive: `X-toby` is an unknown key. The repository card's gear
lists the names it skipped, dotted from the top level: "For other hosts (not used here):
x-toby, serve.x-toby-timeout, options.PHP_DEPRECATIONS.x-toby-hidden".

Tiny Guy releases before v0.18.18 refuse a file with an `x-` key in `[serve]`, `[links]` or
`[env]` as an unknown key, leave out an option with one, and skip a top-level `spec` or `x-`
table without reading it.

## Machine-readable files

The [`spec/`](https://github.com/treehousetim/tinyguy/tree/main/spec) folder of this
repository has spec 1 as files a program can check:

- [`spec/schema.json`](https://github.com/treehousetim/tinyguy/blob/main/spec/schema.json):
  JSON Schema (draft 2020-12) for the file read from TOML (tables as objects): every table,
  key, type and allowed value, which keys are required, and `x-` names at every level. What
  depends on the repository's other files (a compose file in `dir`) or on the host (names an
  option can't have, `DENIED_OPTIONS` in `lib/tinyguy/serve.py`) isn't in it, and neither is
  the difference between a TOML integer and a float (`spec = 1.0` is refused).
- [`spec/examples/`](https://github.com/treehousetim/tinyguy/tree/main/spec/examples): files,
  each `NAME.toml` with its expected result in `NAME.json`. A file that is read:
  `{"valid": true, "ignored": ["x-toby", "serve.x-toby-timeout"]}`, where `ignored` lists its
  `x-` names, dotted from the top level, in any order. A file that is refused:
  `{"valid": false, "error_contains": "unknown key"}`, where the error message includes that
  text (Tiny Guy's wording). Each example is checked with a compose file in its `dir`.
- [`spec/errors-report.schema.json`](https://github.com/treehousetim/tinyguy/blob/main/spec/errors-report.schema.json):
  JSON Schema (draft 2020-12) for the body an app sends to `ERRORS_URL`
  (What an app sends to `ERRORS_URL`, under [`[errors]`](#errors-where-errors-appear)), with a valid and an
  invalid body in
  [`spec/errors-report-examples/`](https://github.com/treehousetim/tinyguy/tree/main/spec/errors-report-examples).
  The 1 MB limit on the body isn't in it.

Tiny Guy's tests read every example with Tiny Guy's own parser and check its result, and
check that the schema and the parser have the same keys. They check the two error report bodies
against `spec/errors-report.schema.json` (its required fields, types and allowed values).

## Writing one for a repository

1. Find the command a developer uses to start it on their own computer; that is `command` or `up`.
2. Make it listen on `$PORT` (`command`), or, for Docker, let the service publishing 80/443
   serve the site (or name it in `site_service`).
3. Add `health` (a page that answers 200 when it works) and `[links]` (where people go).
4. Commit `.tinyguy.toml`, then on the dashboard: the copy's **Restart** (or **Start**).
   The repository card's gear shows exactly what the Tiny Guy read, and a ready-made file
   when the repository has none.

# Plugins

A plugin adds to Tiny Guy, for everyone on the machine: commands in everyone's terminal, a
skill or slash commands for the coding agents, and panels on the dashboard. Only admins
install plugins and turn them on. Agent messaging (`tg-ask`, `tg-tell`, the agents' `/ask`
and `/tell`, the Messages panel) is a plugin: **messaging**.

How to write one is in the
[tinyguy-plugins README](https://github.com/treehousetim/tinyguy-plugins#writing-a-plugin):
the layout, the manifest, the plugin API, the panel messages, tests and releases. What a
plugin can and can't do on a machine is in [SECURITY.md](../SECURITY.md).

## Where plugins come from

A **plugin source** is a git repository with a `catalog.toml` and one folder per plugin; each
version of a plugin is a tag `<plugin>/vX.Y.Z` (such as `messaging/v1.0.0`). The built-in
source is [treehousetim/tinyguy-plugins](https://github.com/treehousetim/tinyguy-plugins).
Admins can add others laid out the same way (an `https://` address, or `file:///` for a
repository on the machine itself).

The sources and the plugins turned on are kept in `/etc/tinyguy/config.toml`:

```toml
[plugins]
sources = ["https://github.com/treehousetim/tinyguy-plugins.git"]
on = ["messaging"]
```

The Settings page's Plugins page writes this table (keeping `config.toml.bak`). Without the
table, the built-in source is the only one and nothing is on.

## Settings → Plugins

- **Check now** fetches every source and lists its plugins and versions. The tab does the
  same by itself when it is shown and the last check is over a minute old, then every 5
  minutes while it is shown and the page is visible. The daily check
  (`tinyguy-upgrade.timer`, after Tiny Guy's own upgrade and the agents' check) does it too.
- **Install** installs the newest version this machine can run: the card lists what the
  plugin does on this machine when it is on. A version that needs a newer Tiny Guy, or whose
  tag points to a different commit than when this machine first saw it, is skipped.
- **Turn on** / **Turn off**: for everyone. Turning on links its commands into
  `/opt/tinyguy/bin`, writes its skills and commands for each turned-on agent in each person's
  home folder (as the person) and shows its panels. Turning off undoes each of these.
- **Settings**: the plugin's own settings (switches, choices, short text). Everyone on the
  machine can read them, so they hold no secrets.
- **Update to X.Y.Z** (shown when a newer version this Tiny Guy can run exists): installs it
  and, when the plugin is on, applies it. The previous version is kept until the new one has
  been applied without a failure; when applying fails, the previous one is put back and the
  page says why.
- **Remove**: turns it off, then deletes it.
- **Sources**: add or remove one. A source that an installed or requested plugin came from
  can't be removed.

Each change runs as a background job; the page shows its output and follows it to the end.
The ☰ menu's dot counts plugin updates with Tiny Guy's and the agents'.

A plugin can be **requested**. The installer's `--agent-messaging` (or its question) requests
the messaging plugin, and so does the upgrade to the release that made messaging a plugin, on
a machine where messaging was on (migration 0001; that upgrade checks the sources right after
its migrations and says what it found). The Plugins tab shows a request as **Requested:
install <plugin> <version>** with the commit it would install and an **Install** button (which
also turns it on), or says that the source has no release of it yet; the ☰ menu's dot and the
upgrade banner count it. A plugin is installed only when an admin clicks Install: neither the
daily check nor an upgrade installs or updates one, whatever `[upgrade] auto` says. A request
expires after 30 days. As root, `python3 -m tinyguy.pluginjob request <id> [--source <url>]` (with
`PYTHONPATH=lib`) makes one.

Installing or updating always uses the commit the page showed: if the version's tag points to
another commit by then, or points elsewhere than when this machine first saw it, or the plugin
moved to another folder of its source, it is refused. A `file:///` source must be root's, in
every folder of its path, and writable by no one else.

## For everyone

A turned-on plugin's panels appear on the dashboard:

- **Beside the agent terminal**: a button in the agent tab row (after the agents' tabs) opens
  the panel beside the terminal, the whole screen on a phone. A number on the button counts
  what waits for you there (for messaging: asks not answered yet).
- **On a copy's card**: a button under the agent buttons opens the panel over the page.
- **Settings**: a page of its own, for admins.

A panel's page is the plugin's, shown in a sandboxed frame: it can't read the dashboard or
reach the network, and it acts only through Tiny Guy (its plugin's handler runs as you, for at
most 20 seconds per call).

A panel can open itself full screen: over the whole page, in the same tab. Esc, its ✕ and,
on a phone, the back gesture close it; **Open in a new tab** opens the same panel on a page of
its own (`/plugins/view/<id>?copy=<copy>&panel=<index>`).

A plugin that reads files from copies (`[files] serve = true`, below) shows files of your own
copies only, read as you by its handler, in a sandboxed frame inside its panel.

A plugin's commands (such as `tg-ask`) run as you, in your own account. They are in
`/opt/tinyguy/bin`, at the end of your PATH (login shells, your terminals and agent terminals);
root and the machine account don't have it. Its skills and slash
commands are files in your home folder, each with the line `tinyguy:<plugin>`; a file of
yours at the same path is left as it is, and turning the plugin off removes only the files
with that line.

## Files from copies and full screen (plugin API)

These are part of plugin API 1; the rest of the API is in the tinyguy-plugins README.

**`[files]`** in `plugin.toml` (optional):

```toml
[files]
serve = true          # the handler's "file" action is served at /plugins/<id>/<version>/files/<copy>/<path>
google_fonts = true   # its panels and the files it serves may load fonts.googleapis.com / fonts.gstatic.com
```

`serve = true` needs `[handle]`, and `file` can't be one of its `admin_actions`. The Plugins
tab lists both before Install ("Reads files from people's copies", "Loads fonts from Google
Fonts").

**The files route.** `GET /plugins/<id>/<version>/files/<copy>/<path>` (members and admins)
answers only for a plugin that is on, at its installed version, with `serve = true`, and only
for a copy on the asking person's own list. `<path>` (%-decoded) is relative: no leading `/`,
no backslash, no empty, `.` or `..` part, no part starting with a dot, no control characters,
at most 1024 characters and 32 parts. Tiny Guy runs the handler as the person with the
request `{"action": "file", "copy": "<copy>", "path": "<path>"}`; it answers
`{"ok": true, "type": "<media type>", "data": "<base64>"}`, or `{"error": "..."}` (404). The
type must be one of: `text/html`, `text/css`, `text/javascript` (or `application/javascript`),
`application/json`, `text/markdown`, `text/plain`, `image/svg+xml`, `image/png`,
`image/jpeg`, `image/gif`, `image/webp`, `image/avif`, `font/woff2`, `font/woff`, `font/ttf`,
`font/otf`, `video/mp4`, `video/webm`, `application/pdf`; text types are sent with
`charset=utf-8`. A file is at most 15 MB. Anything else is a 404. A person has at most 4
files read at once (a fifth waits, up to 30 seconds). The file is sent with
`X-Content-Type-Options: nosniff`, `Cache-Control: private, max-age=10` and this
Content-Security-Policy (the Google hosts only with `google_fonts`):

```
default-src 'none'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline' [https://fonts.googleapis.com];
font-src 'self' data: [https://fonts.gstatic.com]; img-src 'self' data: blob:; media-src 'self'; connect-src 'none';
frame-src 'self'; base-uri 'self'; form-action 'none'; sandbox allow-scripts
```

A panel of a plugin with `serve = true` may frame these files (`frame-src 'self'`) and show
them as images (`img-src 'self' data:`); with `google_fonts`, its style-src and font-src also
allow the two Google hosts. Every other plugin's panel keeps the panel CSP as it is.

**The handler's context** has `copy`: `{name, label, path}` (`path` is the copy's folder,
`~/projects/<name>`) for the copy the call is about: the request's `copy` when it is a string
(a name that isn't a copy on the person's list is refused before the handler runs), else the
panel's session when that is a copy; `null` for a group or no session.

**Panel messages** (tg.v1) add `{type: "fullscreen", state?}`: `state` is text of at most 200
characters, no control characters. The dashboard opens the same panel for the same copy full
screen and loads its page with `#<state>` (escaped as `encodeURI` does, `#` as `%23`: read it
with `decodeURIComponent(location.hash.slice(1))`). A panel already full screen gets an error
reply. `context` adds `copy` (the copy's name; `null` on a group's card or terminal and in
Settings) and `view` (`"card"`, `"agent-terminal"`, `"system-tab"` or `"full"`).
`/api/plugins/panels` gives each panel's `index`: its place in the manifest's `[[panels]]`,
which `/plugins/view/<id>?panel=` takes.

The panel client (`panel/tg.js` in the plugins repository) has `tg.fullscreen(state)`, which
sends the fullscreen message, and `tg.filesUrl(path, copy)`, which gives
`/plugins/<id>/<version>/files/<copy>/<path>` (each part %-escaped) from the last context it
read (`copy` defaults to the context's copy; `""` until `tg.context()` has answered or when
there is no copy).

## Where things are

| Path | What |
|---|---|
| `/opt/tinyguy/plugins/<id>/<version>/` | an installed version (root's) |
| `/opt/tinyguy/plugins/<id>/current` | a link to the version in use |
| `/opt/tinyguy/core` | a link to this Tiny Guy checkout: plugins find `lib/tinyguy/pluginapi.py` there |
| `/opt/tinyguy/bin` | plugins' commands (links), at the end of people's PATH (`/etc/profile.d/tinyguy-plugins.sh`) |
| `/var/lib/tinyguy/plugins.json` | installed plugins (id, version, commit, source), settings, requests, the commit first seen for each tag |
| `/var/lib/tinyguy/plugins-index.json` | the last look at every source |
| `/var/lib/tinyguy/plugins-job.json` | the last plugins job: its output and result |
| `/var/lib/tinyguy/plugin-sources/` | a bare clone of each source (root's, never checked out) |

The code: `lib/tinyguy/plugins.py` (the manifest, the catalog, the records),
`pluginstore.py` (sources and installed copies), `pluginapply.py` (extension points, the
handler), `pluginjob.py` (the background job and the daily step), `pluginapi.py` (the plugin
API for plugins' own code), and the root helper's `plugins_*`, `plugin_call`
and `plugin_file` operations (`provision.py`). The dashboard side is `dashboard/server.py` (the
panel files, the files route and their CSPs), `dashboard/static/plugins.js` (the sandboxed
frames, their messages and the full-screen view), `plugin-view.js` (a panel on a page of its
own) and `admin-plugins.js` (the Plugins tab).

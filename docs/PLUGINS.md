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

The System page's Plugins tab writes this table (keeping `config.toml.bak`). Without the
table, the built-in source is the only one and nothing is on.

## System settings → Plugins

- **Check now** fetches every source and lists its plugins and versions. The daily check
  (`tinyguy-upgrade.timer`, after Tiny Guy's own upgrade and the agents' check) does the
  same.
- **Install** a version: the page first lists what the plugin does on this machine when it
  is on. A version that needs a newer Tiny Guy, or whose tag points to a different commit
  than when this machine first saw it, can't be installed.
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
- **System settings**: a tab of its own, for admins.

A panel's page is the plugin's, shown in a sandboxed frame: it can't read the dashboard or
reach the network, and it acts only through Tiny Guy (its plugin's handler runs as you, for at
most 20 seconds per call).

A plugin's commands (such as `tg-ask`) run as you, in your own account. They are in
`/opt/tinyguy/bin`, at the end of your PATH (login shells, your terminals and agent terminals);
root and the machine account don't have it. Its skills and slash
commands are files in your home folder, each with the line `tinyguy:<plugin>`; a file of
yours at the same path is left as it is, and turning the plugin off removes only the files
with that line.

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
API for plugins' own code), and the root helper's `plugins_*` and `plugin_call` operations
(`provision.py`). The dashboard side is `dashboard/static/plugins.js` (the sandboxed frames and
their messages) and `admin-plugins.js` (the Plugins tab).

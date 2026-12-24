package dashboard

import "github.com/treehousetim/tinyguy/internal/pystr"

// OwnPosts are changes only the person makes, never an admin viewing the dashboard as them
// (View as): what the refusal says they can't do.
var OwnPosts = map[string]string{"/api/ssh/keys/add": "add or remove their SSH keys", "/api/ssh/keys/remove": "add or remove their SSH keys",
	"/api/tokens/create": "make or revoke their API tokens", "/api/tokens/revoke": "make or revoke their API tokens",
	"/api/projects/send": "send this copy's work to GitHub", "/api/projects/push": "send this copy's work to GitHub",
	"/api/projects/combine": "combine this copy's work with GitHub's", "/api/projects/resolve": "combine this copy's work with GitHub's",
	"/api/changes/read": "see what this copy holds", "/api/changes/do": "change what this copy holds"}

// b.get(k, def): the body's value as sent.
func bget(b map[string]any, k string, def any) any {
	if v, ok := b[k]; ok {
		return v
	}
	return def
}

func bs(b map[string]any, k string) any   { return bget(b, k, "") }
func bnil(b map[string]any, k string) any { return bget(b, k, nil) }
func bbool(b map[string]any, k string) bool {
	return pystr.Truthy(b[k])
}

// present copies the keys the body has ({k: b[k] for k in keys if k in b}).
func present(m map[string]any, b map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		if v, ok := b[k]; ok {
			m[k] = v
		}
	}
	return m
}

type postMake func(c *Ctx, b map[string]any) map[string]any

// posts is the requests the dashboard passes to the account helper (server.py's POSTS):
// the body read, the helper's request made from it.
func posts() map[string]postMake {
	mine := func(op string, keys ...string) postMake { // {"op", "login", k: b.get(k, "")...}
		return func(c *Ctx, b map[string]any) map[string]any {
			m := map[string]any{"op": op, "login": c.Login()}
			for _, k := range keys {
				m[k] = bs(b, k)
			}
			return m
		}
	}
	admin := func(op string, keys ...string) postMake { // {"op", actor, role, k: b.get(k, "")...}
		return func(c *Ctx, b map[string]any) map[string]any {
			m := with(c.Actor(), "op", op)
			for _, k := range keys {
				m[k] = bs(b, k)
			}
			return m
		}
	}
	// {"op", actor, role, "login", k: b.get(k, "")..., "shared": bool(b.get("shared"))}
	shared := func(op string, keys ...string) postMake {
		return func(c *Ctx, b map[string]any) map[string]any {
			m := with(c.Actor(), "op", op, "login", c.Login(), "shared", bbool(b, "shared"))
			for _, k := range keys {
				m[k] = bs(b, k)
			}
			return m
		}
	}
	return map[string]postMake{
		"/api/welcome/account": func(c *Ctx, b map[string]any) map[string]any {
			return map[string]any{"op": "welcome", "login": c.Login(), "code": bs(b, "code")}
		},
		"/api/welcome/git":    mine("git", "name", "email"),
		"/api/welcome/github": mine("github", "token"),
		// GitHub tokens: a person's own; shared ones (shared: true) are added, rechecked, removed by admins
		"/api/github/add":     shared("github_add", "token", "name"),
		"/api/github/remove":  shared("github_remove", "id"),
		"/api/github/recheck": shared("github_recheck", "id"),
		"/api/github/share":   shared("github_share", "id"),
		// Groups: each person's own, of their own copies.
		"/api/groups/create": func(c *Ctx, b map[string]any) map[string]any {
			return map[string]any{"op": "group_create", "login": c.Login(), "label": bs(b, "label"), "projects": bget(b, "projects", []any{})}
		},
		"/api/groups/update": mine("group_update", "name", "label", "add", "remove"),
		"/api/groups/remove": mine("group_remove", "name"),
		// The catalog (Settings → Catalog): admins.
		"/api/admin/catalog/add": admin("catalog_add", "repo", "label", "branch"),
		"/api/admin/catalog/update": func(c *Ctx, b map[string]any) map[string]any {
			return present(with(c.Actor(), "op", "catalog_update", "repo", bs(b, "repo")), b, "label", "branch")
		},
		"/api/admin/catalog/remove": admin("catalog_remove", "repo"),
		"/api/admin/catalog/groups/create": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "catalog_group_create", "label", bs(b, "label"), "repos", bget(b, "repos", []any{}))
		},
		"/api/admin/catalog/groups/update": func(c *Ctx, b map[string]any) map[string]any {
			return present(with(c.Actor(), "op", "catalog_group_update", "name", bs(b, "name")), b, "label", "repos")
		},
		"/api/admin/catalog/groups/remove": admin("catalog_group_remove", "name"),
		"/api/admin/catalog/give": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "give", "repo", bs(b, "repo"), "group", bs(b, "group"), "people", bget(b, "people", []any{}))
		},
		// Doppler tokens: their own things (named, owned, private or shared, applied to repositories)
		"/api/doppler/add": func(c *Ctx, b map[string]any) map[string]any {
			return map[string]any{"op": "doppler_add", "login": c.Login(), "name": bs(b, "name"), "token": bs(b, "token"),
				"shared": bbool(b, "shared"), "repos": bget(b, "repos", []any{})}
		},
		"/api/doppler/update": func(c *Ctx, b map[string]any) map[string]any {
			return present(map[string]any{"op": "doppler_update", "login": c.Login(), "id": bs(b, "id")}, b, "name", "shared", "repos")
		},
		"/api/secrets/set":    shared("secrets_set", "repo", "name", "value"),
		"/api/secrets/remove": shared("secrets_remove", "repo", "name"),
		"/api/secrets/share":  shared("secrets_share", "repo", "name"),
		"/api/doppler/delete": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "doppler_delete", "login", c.Login(), "id", bs(b, "id"))
		},
		"/api/admin/invite": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "invite", "login", bs(b, "login"), "admin", bbool(b, "admin"), "email", bbool(b, "email"))
		},
		"/api/admin/role": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "set_role", "login", bs(b, "login"), "new_role", bs(b, "role"))
		},
		"/api/admin/revoke": admin("revoke", "login"),
		// Their list: anyone with an account, as themselves (their own GitHub login).
		"/api/projects/add":         mine("project_add", "from", "repo", "branch", "name", "label"),
		"/api/projects/new":         mine("project_new", "repo_name", "description", "private", "name"),
		"/api/projects/remove":      mine("project_remove", "name"),
		"/api/projects/remove-copy": mine("copy_remove", "name"),
		"/api/projects/keep":        mine("copy_keep", "name"),
		"/api/projects/rename-copy": mine("copy_rename", "name", "to"),
		"/api/projects/note":        mine("copy_note", "name", "note"),
		"/api/projects/update":      mine("git_update", "name"),
		"/api/projects/combine":     mine("git_combine", "name", "message"),
		"/api/projects/resolve":     mine("git_resolve", "name"),
		"/api/projects/send":        mine("git_send", "name", "message"),
		"/api/projects/push":        mine("git_push", "name"),
		"/api/projects/fetch": func(c *Ctx, b map[string]any) map[string]any {
			return map[string]any{"op": "git_fetch", "login": c.Login(), "name": bs(b, "name"), "now": bbool(b, "now")}
		},
		// The Changes page.
		"/api/changes/read": func(c *Ctx, b map[string]any) map[string]any {
			return map[string]any{"op": "changes_read", "login": c.Login(), "name": bs(b, "name"), "what": bs(b, "what"), "ask": bnil(b, "ask")}
		},
		"/api/changes/do": func(c *Ctx, b map[string]any) map[string]any {
			return map[string]any{"op": "changes_do", "login": c.Login(), "name": bs(b, "name"), "do": bs(b, "do"), "ask": bnil(b, "ask")}
		},
		"/api/admin/cleanup/settings": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "cleanup_settings", "on", bnil(b, "on"), "grace_days", bnil(b, "grace_days"))
		},
		"/api/admin/cleanup/run": admin("cleanup_run"),
		// SSH keys: each person's own (not while an admin views the page as them); admins: the
		// switch, and anyone's key out
		"/api/tokens/create": func(c *Ctx, b map[string]any) map[string]any {
			return map[string]any{"op": "api_token_create", "login": c.Login(), "name": bs(b, "name"),
				"scopes": bnil(b, "scopes"), "days": bnil(b, "days")}
		},
		"/api/tokens/revoke":   mine("api_token_revoke", "id"),
		"/api/ssh/keys/add":    mine("ssh_key_add", "key"),
		"/api/ssh/keys/remove": mine("ssh_key_remove", "id"),
		"/api/admin/ssh/settings": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "ssh_settings", "enabled", bnil(b, "enabled"))
		},
		"/api/admin/ssh/remove":    admin("ssh_remove", "account", "id"),
		"/api/projects/clone":      mine("clone", "name"),
		"/api/projects/repo-check": mine("repo_check", "repo"),
		"/api/projects/rc":         mine("rc", "name", "on"),
		// A Remote Control session's name: the repository prefix (every copy of that repository
		// on the list), this copy's name or a group's prefix. Only the keys in the body change.
		"/api/projects/rc-names": func(c *Ctx, b map[string]any) map[string]any {
			return present(map[string]any{"op": "rc_names", "login": c.Login(), "name": bs(b, "name")}, b,
				"repo_prefix", "copy_name", "group_prefix", "full_name")
		},
		"/api/projects/rc-names/get": mine("rc_names_get", "name"),
		"/api/projects/serve":        mine("serve", "name", "on"),
		"/api/projects/migrate":      mine("migrate", "name"),
		"/api/projects/checks":       mine("checks_run", "name", "action", "check"),
		"/api/projects/reset":        mine("reset", "name"),
		"/api/admin/seed/remove":     admin("seed_remove", "repo", "name"),
		"/api/admin/upgrade":         admin("upgrade_start", "to"),
		"/api/admin/upgrade/check":   admin("upgrade_check"),
		"/api/admin/upgrade/settings": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "upgrade_settings", "channel", bnil(b, "channel"), "auto", bnil(b, "auto"))
		},
		"/api/admin/mail/test": admin("mail_test"),
		"/api/admin/reboot/settings": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "reboot_settings", "auto", bnil(b, "auto"), "day", bnil(b, "day"), "time", bnil(b, "time"))
		},
		"/api/admin/rc-prefix": admin("rc_prefix", "prefix"),
		// Memory per person: each value a percentage or a size, "" or missing for the default.
		"/api/admin/limits": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "limits_settings", "memory_high", bnil(b, "memory_high"), "memory_max",
				bnil(b, "memory_max"), "memory_swap_max", bnil(b, "memory_swap_max"))
		},
		"/api/admin/reboot/now": admin("reboot_now"),
		// the machine's package updates: apt-get update and upgrade, as its own unit
		"/api/admin/updates/install": admin("updates_install"),
		// USB drives and the home drive (Settings → Machine)
		"/api/admin/usb/contents": admin("usb_contents", "volume"),
		"/api/admin/usb/home/start": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "usb_home_start", "device", bs(b, "device"), "serial", bs(b, "serial"),
				"size", bnil(b, "size"), "erase", bbool(b, "erase"), "volume", bs(b, "volume"), "delete", bbool(b, "delete"),
				"people", bget(b, "people", []any{}))
		},
		"/api/admin/usb/home/back": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "usb_home_back", "delete", bbool(b, "delete"), "people", bget(b, "people", []any{}))
		},
		"/api/admin/usb/original/delete": admin("usb_original_delete", "login"),
		"/api/admin/usb/home/cancel":     admin("usb_home_cancel"),
		// a USB drive's partitions: erased, made anew, or one formatted
		"/api/admin/usb/disk/erase": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "usb_disk_erase", "device", bs(b, "device"), "serial", bs(b, "serial"), "size", bnil(b, "size"))
		},
		"/api/admin/usb/disk/partition": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "usb_disk_partition", "device", bs(b, "device"), "serial", bs(b, "serial"), "size", bnil(b, "size"),
				"parts", bget(b, "parts", []any{}))
		},
		"/api/admin/usb/volume/format": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "usb_volume_format", "device", bs(b, "device"), "serial", bs(b, "serial"), "size", bnil(b, "size"),
				"volume", bs(b, "volume"), "fstype", bs(b, "fstype"), "label", bs(b, "label"))
		},
		"/api/admin/reboot/cancel": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "reboot_cancel", "undo", bbool(b, "undo"))
		},
		// DNS provider: the credentials in these bodies go to the helper only; neither this
		// log (request lines) nor the helper's audit log has them.
		"/api/admin/dns/check": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "dns_check", "provider", bs(b, "provider"), "values", bget(b, "values", map[string]any{}))
		},
		"/api/admin/dns/set": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "dns_set", "provider", bs(b, "provider"), "values", bget(b, "values", map[string]any{}))
		},
		"/api/admin/dns/apply": admin("dns_apply"),
		"/api/admin/agents/set": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "agents_set", "claude", bnil(b, "claude"), "codex", bnil(b, "codex"), "grok", bnil(b, "grok"), "agy", bnil(b, "agy"),
				"auto_update", bnil(b, "auto_update"), "guide", bnil(b, "guide"))
		},
		"/api/admin/agents/check":  admin("agents_check"),
		"/api/admin/agents/update": admin("agents_update", "agent", "version"),
		"/api/plugins/call": func(c *Ctx, b map[string]any) map[string]any {
			return map[string]any{"op": "plugin_call", "login": c.Login(), "id": bs(b, "plugin"), "name": bs(b, "name"),
				"request": bnil(b, "request")}
		},
		"/api/admin/plugins/check": admin("plugins_check"),
		// install and update name the version and the commit the admin was shown (the helper refuses without both)
		"/api/admin/plugins/install": admin("plugins_install", "id", "source", "version", "commit"),
		"/api/admin/plugins/update":  admin("plugins_update", "id", "version", "commit"),
		"/api/admin/plugins/remove":  admin("plugins_remove", "id"),
		"/api/admin/plugins/on": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "plugins_on", "id", bs(b, "id"), "on", bnil(b, "on"))
		},
		"/api/admin/plugins/settings": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "plugins_settings", "id", bs(b, "id"), "values", bnil(b, "values"))
		},
		"/api/admin/plugins/sources": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "plugins_sources", "sources", bnil(b, "sources"))
		},
		"/api/agents/close":      mine("agents_close", "name", "agent"),
		"/api/admin/dns/records": admin("dns_records"),
		"/api/admin/printers": func(c *Ctx, b map[string]any) map[string]any {
			req := with(c.Actor(), "op", "printers", "action", bs(b, "action"), "name", bs(b, "name"), "uri", bs(b, "uri"),
				"default", bbool(b, "default"), "info", bs(b, "info"), "location", bs(b, "location"))
			if as := bs(b, "as"); as != "" { // the AirPrint name
				req["as"] = as
			}
			return req
		},
		"/api/printers/cancel": func(c *Ctx, b map[string]any) map[string]any {
			return with(c.Actor(), "op", "printers", "login", c.Login(), "action", "cancel", "job", bs(b, "job"))
		},
		"/api/projects/option": func(c *Ctx, b map[string]any) map[string]any {
			return map[string]any{"op": "options_set", "login": c.Login(), "name": bs(b, "name"), "level": bs(b, "level"),
				"key": bs(b, "key"), "value": bnil(b, "value")}
		},
	}
}

func (r *Routes) postRoutes() {
	for path, make := range posts() {
		r.S.HelperPost(path, OwnPosts[path], make)
	}
}

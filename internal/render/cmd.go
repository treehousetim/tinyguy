package render

// `tinyguy render <what> [name] [members...]` (was `python3 -m tinyguy.render`): `dev sync`,
// the installer's questions about the config (domain, dashboard-host, dns-*), and a
// person's group folders (workspace, groups, ungroup).

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/dnsprovider"
	"github.com/treehousetim/tinyguy/internal/foldertrust"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

func init() {
	cli.Register(cli.Command{Name: "render", Help: "dev sync's files, the config's answers, a person's group folders", Run: Main})
}

const prog = "tinyguy-render"

var whats = []string{"sync", "dashboard", "check", "domain", "dashboard-host", "path", "users", "workspace",
	"groups", "ungroup", "tls-dns", "dns-provider", "dns-module", "dns-env-file", "dns-env-vars", "dns-providers"}

func usage(stderr io.Writer) {
	fmt.Fprintf(stderr, "usage: %s [-h]\n                      {%s}\n                      [name] [members ...]\n",
		prog, strings.Join(whats, ","))
}

// trust records the agents' folder trust for a group's folder and its copies, where they
// move or are made (internal/foldertrust); a line when something was recorded or left.
func trust(c *config.Config, mine lists.PersonalList, names []string, stdout, stderr io.Writer) {
	res, err := foldertrust.Mine(c, mine, names)
	if err != nil {
		fmt.Fprintf(stderr, "folder trust: %v\n", err)
		return
	}
	written := false
	for _, n := range res.Written {
		written = written || n > 0
	}
	if len(res.Kept) > 0 || written {
		fmt.Fprintln(stdout, foldertrust.Summary(res))
	}
}

func hasGit(w config.Workspace) bool {
	for _, m := range w.Members {
		if isDir(filepath.Join(m.Path(), ".git")) {
			return true
		}
	}
	return false
}

func printLines(w io.Writer, lines []string) {
	for _, l := range lines {
		fmt.Fprintln(w, l)
	}
}

// Main is the command.
func Main(args []string, stdout, stderr io.Writer) int {
	fs := cli.NewFlags("render", stderr)
	pos, err := cli.Parse(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) == 0 {
		usage(stderr)
		fmt.Fprintf(stderr, "%s: error: the following arguments are required: what\n", prog)
		return 2
	}
	what := pos[0]
	if !cli.Choice(io.Discard, prog, "what", what, whats...) {
		usage(stderr)
		cli.Choice(stderr, prog, "what", what, whats...)
		return 2
	}
	name, members := "", []string{}
	if len(pos) > 1 {
		name, members = pos[1], pos[2:]
	}
	if what == "dns-providers" { // the built-in providers, for the installer's menu (no config needed)
		for _, p := range dnsprovider.Providers {
			kind := "manual"
			if p.Records != nil {
				kind = "api"
			}
			fmt.Fprintf(stdout, "%s\t%s\t%s\n", p.Name, p.Label, kind)
		}
		return 0
	}
	path, err := config.Path("", "")
	var c *config.Config
	if err == nil {
		c, err = config.LoadWith(config.LoadOptions{Path: path, CatalogD: config.CatalogD,
			CatalogGroupsD: config.CatalogGroupsD})
	}
	if err != nil {
		fmt.Fprintf(stderr, "config: %v\n", err)
		return 2
	}
	var mine lists.PersonalList
	if what == "workspace" || what == "groups" { // the groups on the list of the account it runs as
		if mine, err = lists.LoadMine(""); err != nil {
			fmt.Fprintf(stderr, "your list: %v\n", err)
			return 2
		}
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "%s: %v\n", prog, err)
		return 1
	}
	switch what {
	case "ungroup": // name and its members given (the definition may be gone already)
		lines, err := Ungroup(name, members)
		printLines(stdout, lines)
		if err != nil {
			return fail(err)
		}
		if l, err := lists.LoadMine(""); err == nil { // the copies, back in ~/projects
			trust(c, l, members, stdout, stderr)
		}
		return 0
	case "groups": // every group you have a member copy of (after a clone)
		for _, w := range mine.Groups {
			if hasGit(w) {
				lines, err := SyncWorkspace(w, "")
				printLines(stdout, lines)
				if err != nil {
					return fail(err)
				}
				trust(c, mine, []string{w.Name}, stdout, stderr)
			}
		}
		return 0
	case "workspace":
		// One workspace's folder in the running account's ~/projects (each person makes
		// their own, from their own copies of its members).
		w := mine.Group(name)
		if w == nil {
			fmt.Fprintf(stderr, "no workspace called %s\n", pystr.Repr(name))
			return 2
		}
		if !hasGit(*w) {
			var ns []string
			for _, m := range w.Members {
				ns = append(ns, m.Name)
			}
			fmt.Fprintf(stderr, "get a copy of %s first\n", strings.Join(ns, " or "))
			return 3
		}
		lines, err := SyncWorkspace(*w, "")
		printLines(stdout, lines)
		if err != nil {
			return fail(err)
		}
		trust(c, mine, []string{w.Name}, stdout, stderr)
		return 0
	case "check":
		fmt.Fprintf(stdout, "ok: %s: %d repositories in the catalog, domain %s, dashboard %s, DNS %s\n",
			filepath.Base(path), len(c.CatalogRepos()), c.Domain, c.DashboardFQDN(), c.DNS.Provider)
		if len(c.Agents.Legacy) > 0 {
			fmt.Fprintf(stdout, "note: [agents] still uses %s (agy's earlier name, read as agy); "+
				"install.sh renames it at the end of an upgrade\n", strings.Join(c.Agents.Legacy, ", "))
		}
	case "path":
		fmt.Fprintln(stdout, path)
	case "domain":
		fmt.Fprintln(stdout, c.Domain)
	case "dashboard-host":
		fmt.Fprintln(stdout, c.DashboardFQDN())
	case "users":
		// "true <machine account>": every box is multi-user; the first word stays for
		// scripts that read both (bin/dev on a machine not yet upgraded, etc.).
		fmt.Fprintf(stdout, "true %s\n", c.AdminAccount)
	case "dashboard":
		fmt.Fprint(stdout, DashboardCaddy(c))
	case "tls-dns":
		fmt.Fprint(stdout, TLSDNSCaddy(c))
	case "dns-provider":
		fmt.Fprintln(stdout, c.DNS.Provider)
	case "dns-module": // edge/.env DNS_MODULE: what xcaddy builds in
		fmt.Fprintln(stdout, dnsprovider.Module(dnsprovider.DNS(c.DNS)))
	case "dns-env-file": // edge/.env DNS_ENV_FILE: the credentials compose passes to Caddy
		fmt.Fprintln(stdout, dnsprovider.EnvFile(dnsprovider.DNS(c.DNS), "", ""))
	case "dns-env-vars": // what that file must set (install.sh checks)
		fmt.Fprintln(stdout, strings.Join(dnsprovider.EnvVars(dnsprovider.DNS(c.DNS)), " "))
	default:
		lines, err := Sync(c, "", "")
		if err != nil {
			printLines(stdout, lines)
			return fail(err)
		}
		if len(lines) == 0 {
			lines = []string{"nothing changed"}
		}
		printLines(stdout, lines)
	}
	return 0
}

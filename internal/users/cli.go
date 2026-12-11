package users

import (
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

// Hooks are the steps `dev users` shares with the account helper, which sits above this
// package: the accounts unit (internal/helper/accounts) sets them in its init. Unset, the
// commands that need them say so.
var Hooks struct {
	// Docker sets up (or repairs) login's rootless Docker: the helper's op_docker.
	Docker func(login string) (ok bool, note string)
	// StopPerson stops a revoked person's sites, services and sessions: the helper's
	// stop_person; each line is printed.
	StopPerson func(u *User) []string
}

func init() {
	cli.Register(cli.Command{Name: "users", Help: "list | invite | role | revoke | docker (dev users)", Run: Main})
}

// Main is `dev users ...` (bin/dev runs the changing commands through sudo: root owns the
// file).
func Main(args []string, stdout, stderr io.Writer) int {
	fs := cli.NewFlags("users", stderr)
	asJSON := fs.Bool("json", false, "JSON")
	admin := fs.Bool("admin", false, "make them an admin")
	pos, err := cli.Parse(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) == 0 {
		pos = []string{"list"}
	}
	cmd := pos[0]
	if !cli.Choice(stderr, "dev users", "cmd", cmd, "list", "invite", "role", "revoke", "docker") {
		return 2
	}
	need := map[string]int{"list": 1, "invite": 2, "role": 3, "revoke": 2, "docker": 2}[cmd]
	if len(pos) != need {
		fmt.Fprintf(stderr, "usage: dev users %s\n", map[string]string{"list": "list [--json]",
			"invite": "invite LOGIN [--admin] [--json]", "role": "role LOGIN {admin,member}", "revoke": "revoke LOGIN",
			"docker": "docker LOGIN"}[cmd])
		return 2
	}
	if cmd == "role" && !cli.Choice(stderr, "dev users role", "role", pos[2], Roles...) {
		return 2
	}
	c, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "config: %s\n", err)
		return 2
	}
	reg, err := Load("")
	if err != nil {
		fmt.Fprintf(stderr, "✗ %s\n", err)
		return 1
	}
	if cmd == "list" {
		if *asJSON {
			out := []*pyjson.Ordered{}
			for _, u := range reg.Users {
				out = append(out, pyjson.NewOrdered("login", u.Login, "unix", u.Unix, "role", u.Role, "status", u.Status,
					"name", u.Name, "invite_expires", u.InviteExpires, "created", u.Created))
			}
			b, _ := pyjson.Dumps(out, pyjson.Options{Indent: 2, ASCII: true})
			fmt.Fprintln(stdout, string(b))
		} else if len(reg.Users) == 0 {
			fmt.Fprintln(stdout, "The list is empty. While no admin is listed, only the machine's Tailscale owner gets in (as admin).")
		} else {
			fmt.Fprintf(stdout, "%-32s %-16s %-7s STATUS\n", "LOGIN", "ACCOUNT", "ROLE")
			us := append([]*User(nil), reg.Users...)
			sort.SliceStable(us, func(i, j int) bool {
				ai, aj := us[i].Status != "active", us[j].Status != "active"
				if ai != aj {
					return !ai
				}
				return us[i].Login < us[j].Login
			})
			for _, u := range us {
				extra := ""
				if u.Status == "invited" {
					if time.Now().Unix() > u.InviteExpires {
						extra = " (expired)"
					} else {
						extra = time.Unix(u.InviteExpires, 0).Local().Format(" until Jan 2 15:04")
					}
				}
				fmt.Fprintf(stdout, "%-32s %-16s %-7s %s%s\n", u.Login, u.Unix, u.Role, u.Status, extra)
			}
		}
		return 0
	}
	if os.Geteuid() != 0 {
		fmt.Fprintln(stderr, "Changing the user list needs root (dev users runs it through sudo).")
		return 2
	}
	unlock := func() {}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "✗ %s\n", err)
		return 1
	}
	if cmd != "docker" {
		// The list is loaded again under its lock, held until it is saved: the account
		// helper's writes wait, and this one never saves over theirs.
		lock, err := Locked("")
		if err != nil {
			return fail(err)
		}
		defer lock.Unlock() // (a second Unlock does nothing)
		if reg, err = Load(""); err != nil {
			return fail(err)
		}
		unlock = lock.Unlock
	}
	switch cmd {
	case "invite":
		role := "member"
		if *admin {
			role = "admin"
		}
		u, code, err := reg.Invite(pos[1], "", role, c.AdminAccount, 0)
		if err != nil {
			return fail(err)
		}
		if err := reg.Save(); err != nil {
			return fail(err)
		}
		audit.Line(fmt.Sprintf("invite login=%s account=%s role=%s by=%s", u.Login, u.Unix, u.Role, audit.Actor()))
		text := InvitationText(c.DashboardFQDN(), u.Login, code, "", u.InviteExpires)
		if *asJSON {
			fmt.Fprintln(stdout, pyjson.String(pyjson.NewOrdered("login", u.Login, "account", u.Unix, "role", u.Role,
				"expires", u.InviteExpires, "code", code, "invitation", text)))
		} else {
			fmt.Fprintln(stdout, text)
		}
	case "role":
		u, err := reg.SetRole(pos[1], pos[2])
		if err != nil {
			return fail(err)
		}
		if err := reg.Save(); err != nil {
			return fail(err)
		}
		audit.Line(fmt.Sprintf("role login=%s role=%s by=%s", u.Login, u.Role, audit.Actor()))
		fmt.Fprintf(stdout, "%s (%s): role set to %s.\n", u.Login, u.Unix, u.Role)
	case "docker":
		if Hooks.Docker == nil {
			fmt.Fprintln(stderr, "✗ the account helper's steps aren't in this binary")
			return 1
		}
		ok, note := Hooks.Docker(pos[1])
		mark := "✓ "
		if !ok {
			mark = "✗ "
		}
		fmt.Fprintln(stdout, mark+note)
		if !ok {
			return 1
		}
	case "revoke":
		u, err := reg.Revoke(pos[1])
		if err != nil {
			return fail(err)
		}
		if err := reg.Save(); err != nil {
			return fail(err)
		}
		unlock() // the list is saved; StopPerson doesn't change it
		audit.Line(fmt.Sprintf("revoke login=%s account=%s by=%s", u.Login, u.Unix, audit.Actor()))
		if Hooks.StopPerson != nil {
			for _, line := range Hooks.StopPerson(u) {
				fmt.Fprintf(stdout, "  %s\n", line)
			}
			fmt.Fprintf(stdout, "%s (%s) is revoked and can't get in. Their files stay.\n", u.Login, u.Unix)
		} else {
			fmt.Fprintf(stdout, "%s (%s) is revoked and can't get in. Their files stay; their sessions end at "+
				"the next check. Their account, sites and services keep running: run this with sudo to stop them.\n", u.Login, u.Unix)
		}
	}
	return 0
}

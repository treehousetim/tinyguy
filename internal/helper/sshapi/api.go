package sshapi

// The functions other sections call (PORT.md, "Cross-section API").

import (
	"errors"
	"log/slog"
	"sort"
	"strings"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/sshkeys"
)

func init() {
	// sshd's list of people, from the files, before the helper listens.
	helper.OnStart(func(h *helper.Helper) {
		if problem := SSHSync(h, "tinyguy-provision start"); problem != "" {
			slog.Warn("SSH for people: " + problem)
		}
	})
}

// sshd is the helper's sshd controller: its Sshd seam when set (tests: a fake), else the
// machine's.
func sshd(h *helper.Helper) sshkeys.Sshd {
	if s, ok := h.Sshd.(sshkeys.Sshd); ok && s != nil {
		return s
	}
	return sshkeys.RealSshd{}
}

// SSHShould is ssh_should: the accounts sshd should let in besides the machine account and
// root: while SSH for people is on, each active person with at least one key.
func SSHShould(h *helper.Helper) ([]string, error) {
	out := []string{}
	if !sshkeys.ReadSettings(h.SSHSettings).People {
		return out, nil
	}
	have, err := sshkeys.AccountsWithKeys(h.SSHKeysDir)
	if err != nil {
		return nil, err
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	for _, u := range reg.Users {
		if u.Status == "active" && contains(have, u.Unix) {
			out = append(out, u.Unix)
		}
	}
	sort.Strings(out)
	return out, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func orDash(list []string) string {
	if len(list) == 0 {
		return "-"
	}
	return strings.Join(list, ",")
}

// SSHSync is ssh_sync: 30-tinyguy-people.conf written again, checked, and sshd reloaded.
// It returns "" or what went wrong (the previous file is then in place).
func SSHSync(h *helper.Helper, actor string) string {
	// Reading who should be let in, the file as it is, or the config failing: the Python
	// raised (the request failed); here it is reported like a file that couldn't be written,
	// since this function answers with text only.
	want, err := SSHShould(h)
	if err != nil {
		return "the SSH settings weren't written: " + err.Error()
	}
	before, err := sshkeys.Current(h.SSHConf)
	if err != nil {
		return "the SSH settings weren't written: " + err.Error()
	}
	c, err := h.Config()
	if err != nil {
		return "the SSH settings weren't written: " + err.Error()
	}
	changed, err := sshkeys.Apply(want, c.AdminAccount, sshd(h), h.SSHConf, h.SSHKeysDir)
	if err != nil {
		audit.Log("ssh-allow", "failed want="+orDash(want)+": "+err.Error(), actor)
		var se *sshkeys.SshdError
		if errors.As(err, &se) {
			return se.Msg
		}
		return "the SSH settings weren't written: " + err.Error()
	}
	if changed {
		audit.Log("ssh-allow", "accounts="+orDash(want)+" before="+orDash(before), actor)
	}
	return ""
}

// sshHost is _ssh_host: the host people log in to: the dashboard's name, which is the
// machine's tailnet address.
func sshHost(h *helper.Helper) (string, error) {
	c, err := h.Config()
	if err != nil {
		return "", err
	}
	return c.DashboardFQDN(), nil
}

package config

import (
	"regexp"
	"strings"
)

// Project names become directory names, systemd instance names and tmux session names,
// so they are held to a strict set of characters.
var NameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

// RepoRE is a GitHub repository, owner/name (the config's [[project]] repo key has always
// taken this).
var RepoRE = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$`)

// HostRE is one DNS label.
var HostRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

var branchChars = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)

// BranchOK is BRANCH_RE: a git branch name, held to what git allows (git check-ref-format)
// and no more. (Go's regexp has no lookahead, so the Python pattern's (?!...) parts are
// checks here.)
func BranchOK(b string) bool {
	if !branchChars.MatchString(b) {
		return false
	}
	return !strings.HasPrefix(b, "-") && !strings.Contains(b, "..") && !strings.Contains(b, "//") &&
		!strings.Contains(b, "@{") && !strings.HasSuffix(b, ".lock") && !strings.HasSuffix(b, "/") &&
		!strings.HasSuffix(b, ".")
}

// PluginIDRE is a plugin's id: its directory in /opt/tinyguy/plugins, its marker, its
// commands' prefix.
var PluginIDRE = regexp.MustCompile(`^[a-z][a-z0-9-]{1,40}$`)

var pluginSourceBody = regexp.MustCompile(
	`^(?:https://[A-Za-z0-9](?:[A-Za-z0-9.-]{0,252})(?::[0-9]{1,5})?(?:/[A-Za-z0-9._~+-]+)+/?` +
		`|file:///[A-Za-z0-9._+-]+(?:/[A-Za-z0-9._+-]+)*/?)$`)
var dotSegment = regexp.MustCompile(`/\.\.?(?:/|$)`)

// PluginSourceOK is PLUGIN_SOURCE_RE: a git repository over https, or a local one
// (file://, for testing and for machines that keep their own copy). Nothing that git or a
// shell would read as an option, another transport (ext::, ssh) or a path outside the
// folder named.
func PluginSourceOK(s string) bool {
	n := len([]rune(s))
	if n < 1 || n > 300 || strings.Contains(s, "\n") {
		return false
	}
	return !dotSegment.MatchString(s) && pluginSourceBody.MatchString(s)
}

// AgentVersionRE is an agent's version: three numbers, and an optional pre-release part
// (1.2.3-beta.1). The same shape Grok Build's installer accepts; nothing a shell or npm
// would read as more.
var AgentVersionRE = regexp.MustCompile(`^[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}(?:-[0-9A-Za-z][0-9A-Za-z._]{0,39})?$`)

// RebootTimeRE is [reboot] time: "HH:MM", 24-hour.
var RebootTimeRE = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

var domainRE = regexp.MustCompile(`^[a-z0-9.-]+\.[a-z]{2,}$`)
var accountRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// DomainOK is the config's domain rule (domain, dashboard_host, mail_domain).
func DomainOK(s string) bool { return domainRE.MatchString(s) }

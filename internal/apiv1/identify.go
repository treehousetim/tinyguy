package apiv1

// Which Tiny Guy this is. A person can run several and connect an agent to more than one
// of their MCP servers: identify answers with the address, domain, host name and version,
// and the MCP server's own introduction (internal/mcp, initialize) names the same address.

import (
	"os"
	"regexp"
	"strings"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/version"
)

// MachineInfo is what names this Tiny Guy: the dashboard's address, the domain its copies'
// sites are under, and the machine's host name ("" for one that can't be read).
type MachineInfo struct {
	Dashboard string
	Domain    string
	Hostname  string
}

// Machine reads them (tests replace it).
var Machine = func() MachineInfo {
	var m MachineInfo
	if c, err := config.Load(); err == nil {
		m.Dashboard, m.Domain = c.DashboardFQDN(), c.Domain
	}
	m.Hostname, _ = os.Hostname()
	return m
}

var notNameChar = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// ServerName is the name to give this Tiny Guy's MCP server in an agent: tinyguy- and the
// dashboard's address, without a leading tinyguy label, its dots as dashes.
func (m MachineInfo) ServerName() string {
	host := strings.TrimPrefix(strings.ToLower(m.Dashboard), "tinyguy.")
	name := strings.Trim(notNameChar.ReplaceAllString("tinyguy-"+host, "-"), "-")
	if host == "" || name == "" {
		return "tinyguy"
	}
	return name
}

func identify(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	m := Machine()
	return 200, pyjson.NewOrdered("dashboard", m.Dashboard, "domain", m.Domain, "hostname", m.Hostname,
		"version", version.Current().Version, "mcp_name", m.ServerName()), nil
}

func registerIdentify() {
	MustAdd(Route{Method: "GET", Path: "/identify", Scope: "read", MCP: "identify",
		Summary: "Which Tiny Guy this is: its address (dashboard), domain, host name and version, and the name " +
			"to give its MCP server. With more than one Tiny Guy connected, call it to tell them apart.",
		Fn: identify})
}

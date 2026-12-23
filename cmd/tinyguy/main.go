// Command tinyguy is Tiny Guy as one program: every "python3 -m tinyguy.<module> args" of
// the Python release is "tinyguy <module> args" here, and the long-running parts are its
// commands too (tinyguy provision: the root helper; tinyguy dashboard: the dashboard).
// Each package registers its commands (internal/cli), its helper operations
// (internal/helper) and its person-side functions (internal/person) in init functions;
// importing every package here puts them all in the binary. A new package is added to
// this list.
package main

import (
	"github.com/treehousetim/tinyguy/internal/cli"

	_ "github.com/treehousetim/tinyguy/cmd/tinyguy/scripts"
	_ "github.com/treehousetim/tinyguy/internal/agentjob"
	_ "github.com/treehousetim/tinyguy/internal/agentnote"
	_ "github.com/treehousetim/tinyguy/internal/agents"
	_ "github.com/treehousetim/tinyguy/internal/apitokens"
	_ "github.com/treehousetim/tinyguy/internal/apiv1"
	_ "github.com/treehousetim/tinyguy/internal/aptjob"
	_ "github.com/treehousetim/tinyguy/internal/audit"
	_ "github.com/treehousetim/tinyguy/internal/changes"
	_ "github.com/treehousetim/tinyguy/internal/cleanup"
	_ "github.com/treehousetim/tinyguy/internal/config"
	_ "github.com/treehousetim/tinyguy/internal/copygit"
	_ "github.com/treehousetim/tinyguy/internal/dashboard"
	_ "github.com/treehousetim/tinyguy/internal/diskscan"
	_ "github.com/treehousetim/tinyguy/internal/dns"
	_ "github.com/treehousetim/tinyguy/internal/dnsjob"
	_ "github.com/treehousetim/tinyguy/internal/dnsprovider"
	_ "github.com/treehousetim/tinyguy/internal/errorlog"
	_ "github.com/treehousetim/tinyguy/internal/foldertrust"
	_ "github.com/treehousetim/tinyguy/internal/helper"
	_ "github.com/treehousetim/tinyguy/internal/helper/accounts"
	_ "github.com/treehousetim/tinyguy/internal/helper/agentops"
	_ "github.com/treehousetim/tinyguy/internal/helper/copies"
	_ "github.com/treehousetim/tinyguy/internal/helper/dnsmail"
	_ "github.com/treehousetim/tinyguy/internal/helper/github"
	_ "github.com/treehousetim/tinyguy/internal/helper/groups"
	_ "github.com/treehousetim/tinyguy/internal/helper/options"
	_ "github.com/treehousetim/tinyguy/internal/helper/pluginops"
	_ "github.com/treehousetim/tinyguy/internal/helper/projects"
	_ "github.com/treehousetim/tinyguy/internal/helper/rcclone"
	_ "github.com/treehousetim/tinyguy/internal/helper/secrets"
	_ "github.com/treehousetim/tinyguy/internal/helper/sites"
	_ "github.com/treehousetim/tinyguy/internal/helper/sshapi"
	_ "github.com/treehousetim/tinyguy/internal/helper/system"
	_ "github.com/treehousetim/tinyguy/internal/helperclient"
	_ "github.com/treehousetim/tinyguy/internal/jobqueue"
	_ "github.com/treehousetim/tinyguy/internal/lists"
	_ "github.com/treehousetim/tinyguy/internal/mail"
	_ "github.com/treehousetim/tinyguy/internal/markdown"
	_ "github.com/treehousetim/tinyguy/internal/mcp"
	_ "github.com/treehousetim/tinyguy/internal/memstop"
	_ "github.com/treehousetim/tinyguy/internal/migrations"
	_ "github.com/treehousetim/tinyguy/internal/openapi"
	_ "github.com/treehousetim/tinyguy/internal/person"
	_ "github.com/treehousetim/tinyguy/internal/pluginapply"
	_ "github.com/treehousetim/tinyguy/internal/pluginjob"
	_ "github.com/treehousetim/tinyguy/internal/plugins"
	_ "github.com/treehousetim/tinyguy/internal/pluginstore"
	_ "github.com/treehousetim/tinyguy/internal/pprofenv"
	_ "github.com/treehousetim/tinyguy/internal/printers"
	_ "github.com/treehousetim/tinyguy/internal/pwd"
	_ "github.com/treehousetim/tinyguy/internal/pyjson"
	_ "github.com/treehousetim/tinyguy/internal/pystr"
	_ "github.com/treehousetim/tinyguy/internal/reboot"
	_ "github.com/treehousetim/tinyguy/internal/refused"
	_ "github.com/treehousetim/tinyguy/internal/remotecontrol"
	_ "github.com/treehousetim/tinyguy/internal/render"
	_ "github.com/treehousetim/tinyguy/internal/scans"
	_ "github.com/treehousetim/tinyguy/internal/serve"
	_ "github.com/treehousetim/tinyguy/internal/sshkeys"
	_ "github.com/treehousetim/tinyguy/internal/sysmon"
	_ "github.com/treehousetim/tinyguy/internal/upgrade"
	_ "github.com/treehousetim/tinyguy/internal/usbdrive"
	_ "github.com/treehousetim/tinyguy/internal/users"
	_ "github.com/treehousetim/tinyguy/internal/version"
)

func main() {
	cli.Std()
}

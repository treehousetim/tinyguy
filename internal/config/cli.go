package config

import (
	"fmt"
	"io"

	"github.com/treehousetim/tinyguy/internal/cli"
)

func init() {
	cli.Register(cli.Command{Name: "config", Help: "migrate-agents | migrate-catalog [--check] (install.sh's last steps)", Run: Main})
}

// Main is `tinyguy config migrate-agents|migrate-catalog [--check]`.
func Main(args []string, stdout, stderr io.Writer) int {
	fs := cli.NewFlags("config", stderr)
	check := fs.Bool("check", false, "say what would change; change nothing")
	pos, err := cli.Parse(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 1 || !cli.Choice(stderr, "tinyguy-config", "what", pos[0], "migrate-agents", "migrate-catalog") {
		if len(pos) != 1 {
			fmt.Fprintln(stderr, "usage: tinyguy config {migrate-agents,migrate-catalog} [--check]")
		}
		return 2
	}
	var note string
	if pos[0] == "migrate-agents" {
		note, err = MigrateAgents("", *check)
	} else {
		note, err = MigrateCatalog("", *check, "", "")
	}
	if err != nil {
		fmt.Fprintf(stderr, "NOT OK: %s\n", err)
		return 1
	}
	if note != "" {
		fmt.Fprintln(stdout, note)
	}
	return 0
}

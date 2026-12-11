package pluginjob

import (
	"fmt"
	"io"
	"os"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

func init() {
	cli.Register(cli.Command{Name: "pluginjob", Help: "the plugins job (run|daily|requests|status|request)", Run: Main})
}

// Geteuid is os.Geteuid (a variable: tests replace it).
var Geteuid = os.Geteuid

// Main is `tinyguy pluginjob run|daily|requests|status|request ...`.
func Main(args []string, stdout, stderr io.Writer) int {
	const prog = "tinyguy-pluginjob"
	fs := cli.NewFlags("pluginjob", stderr)
	kind := fs.String("kind", "check", "the job's kind")
	id := fs.String("id", "", "the plugin")
	source := fs.String("source", "", "the plugin source")
	version := fs.String("version", "", "the version")
	actor := fs.String("actor", "", "who asked")
	commit := fs.String("commit", "", "the commit the admin saw")
	pos, err := cli.Parse(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) == 0 {
		fmt.Fprintf(stderr, "%s: error: the following arguments are required: what\n", prog)
		return 2
	}
	if len(pos) > 2 {
		fmt.Fprintf(stderr, "%s: error: unrecognized arguments: %s\n", prog, pos[2])
		return 2
	}
	what, plugin := pos[0], ""
	if len(pos) > 1 {
		plugin = pos[1]
	}
	if !cli.Choice(stderr, prog, "what", what, "run", "daily", "requests", "status", "request") ||
		!cli.Choice(stderr, prog, "--kind", *kind, Kinds...) {
		return 2
	}
	if what == "status" {
		b, _ := pyjson.Dumps(ReadJob(""), pyjson.Options{Indent: 1, ASCII: true})
		fmt.Fprintln(stdout, string(b))
		return 0
	}
	if Geteuid() != 0 {
		fmt.Fprintf(stderr, "pluginjob %s is for root (the root helper and the daily timer start it)\n", what)
		return 2
	}
	say := func(text string) { fmt.Fprintln(stdout, text) }
	switch what {
	case "request":
		src, by := *source, *actor
		if src == "" {
			src = config.BuiltinPluginSource
		}
		if by == "" {
			by = "installer"
		}
		if err := Request(DefaultWhere(), plugin, src, true, by); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintf(stdout, "requested %s: Settings → Plugins offers it to install once its source has a "+
			"release this Tiny Guy can run\n", plugin)
		return 0
	case "daily", "requests": // requests: right after an upgrade's migrations
		if _, err := Daily(helper.New(), DefaultWhere(), say); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	st := Run(nil, nil, *kind, *id, *source, *version, *actor, *commit)
	if s, _ := st["error"].(string); s != "" {
		return 1
	}
	return 0
}

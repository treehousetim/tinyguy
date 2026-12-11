package cleanup

import (
	"fmt"
	"io"
	"time"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/helperclient"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

func init() {
	cli.Register(cli.Command{Name: "cleanup", Help: "cleanup's daily run (tinyguy-cleanup.timer), a fresh install's settings, its status",
		Run: Main})
}

// Request is the helper's client (tests replace it).
var Request = helperclient.Request

const prog = "tinyguy cleanup"

// Main is `tinyguy cleanup daily|fresh|status`.
func Main(args []string, stdout, stderr io.Writer) int {
	fs := cli.NewFlags("cleanup", stderr)
	pos, err := cli.Parse(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) == 0 {
		fmt.Fprintf(stderr, "usage: %s [-h] {daily,fresh,status}\n%s: error: the following arguments are required: what\n", prog, prog)
		return 2
	}
	if len(pos) > 1 {
		fmt.Fprintf(stderr, "usage: %s [-h] {daily,fresh,status}\n%s: error: unrecognized arguments: %s\n", prog, prog, pos[1])
		return 2
	}
	choices := []string{"daily", "fresh", "status"}
	if !contains(choices, pos[0]) { // argparse: its usage line, then the error
		fmt.Fprintf(stderr, "usage: %s [-h] {daily,fresh,status}\n", prog)
	}
	if !cli.Choice(stderr, prog, "what", pos[0], choices...) {
		return 2
	}
	switch pos[0] {
	case "fresh": // install.sh, where it creates /etc/tinyguy/config.toml
		wrote, err := FreshInstall("")
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if wrote {
			fmt.Fprintln(stdout, "cleanup: on (a fresh install)")
		} else {
			fmt.Fprintln(stdout, "cleanup: settings kept")
		}
		return 0
	case "status":
		s := ReadSettings("")
		fmt.Fprintln(stdout, string(pyjson.MustDumps(pyjson.NewOrdered("settings", s, "last", ReadLast("")),
			pyjson.Options{Indent: 1, ASCII: true})))
		return 0
	}
	if !ReadSettings("").On { // tinyguy-cleanup.timer: nothing to do while it is off
		fmt.Fprintln(stdout, "cleanup is off (Settings → Machine → Cleanup)")
		return 0
	}
	r, err := Request(map[string]any{"op": "cleanup_run", "scheduled": true}, "", 6*time.Hour)
	if err != nil {
		fmt.Fprintf(stderr, "NOT OK: the account helper didn't answer: %s\n", err)
		return 1
	}
	if !pystr.Truthy(r["ok"]) {
		fmt.Fprintf(stderr, "NOT OK: %s\n", pystr.Str(r["error"]))
		return 1
	}
	report, _ := r["report"].(map[string]any)
	if report == nil {
		report = map[string]any{}
	}
	fmt.Fprintln(stdout, Summary(report))
	return 0
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

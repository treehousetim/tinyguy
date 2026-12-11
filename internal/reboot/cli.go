package reboot

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

func init() {
	cli.Register(cli.Command{Name: "reboot", Help: "restarts into a newer kernel (setup | scheduled | now | boot-check | status)", Run: Main})
}

const prog = "tinyguy-reboot"
const usage = "usage: tinyguy-reboot [-h] [--check] [--dry-run] {setup,scheduled,now,boot-check,status}\n"

// geteuid is the process's user (tests replace it).
var geteuid = os.Geteuid

// Main is `tinyguy reboot setup [--check] | scheduled [--dry-run] | now | boot-check
// [--dry-run] | status`.
func Main(args []string, stdout, stderr io.Writer) int {
	fs := cli.NewFlags("reboot", stderr)
	check := fs.Bool("check", false, "setup: report only")
	dryRun := fs.Bool("dry-run", false, "print what would be done; change nothing")
	pos, err := cli.Parse(fs, args)
	if err != nil {
		return 2
	}
	switch {
	case len(pos) == 0:
		fmt.Fprint(stderr, usage)
		fmt.Fprintf(stderr, "%s: error: the following arguments are required: what\n", prog)
		return 2
	case len(pos) > 1:
		fmt.Fprint(stderr, usage)
		fmt.Fprintf(stderr, "%s: error: unrecognized arguments: %s\n", prog, strings.Join(pos[1:], " "))
		return 2
	}
	what := pos[0]
	if !cli.Choice(stderr, prog, "what", what, "setup", "scheduled", "now", "boot-check", "status") {
		return 2
	}
	if geteuid() != 0 && what != "status" && !(*dryRun || *check) {
		fmt.Fprintln(stderr, "tinyguy reboot runs as root (its units, the root helper, setup/base.sh).")
		return 2
	}
	say := func(s string) { fmt.Fprintln(stdout, s) }
	m := NewMachine(DefaultWhere(), *dryRun, say)
	switch what {
	case "setup":
		lines, err := Setup(m, *check)
		for _, line := range lines {
			say(line)
		}
		if err != nil {
			fmt.Fprintf(stderr, "reboot setup: %s\n", err)
			return 1
		}
	case "status":
		b, err := pyjson.Dumps(Status(m, nil), pyjson.Options{Indent: 1, ASCII: true})
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		say(string(b))
	case "scheduled":
		say(Scheduled(m))
	case "now":
		say(RebootNowDue(m))
	default:
		say(BootCheck(m))
	}
	return 0
}

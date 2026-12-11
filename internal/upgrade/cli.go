package upgrade

import (
	"fmt"
	"io"
	"strings"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

func init() {
	cli.Register(cli.Command{Name: "upgrade", Help: "find newer releases, and install one (check | status | run [--to vX.Y.Z] | auto)", Run: Main})
}

const prog = "tinyguy-upgrade"
const usage = "usage: tinyguy-upgrade [-h] [--to TO] {check,status,run,auto}\n"

// Main is `tinyguy upgrade check | status | run [--to vX.Y.Z] | auto`.
func Main(args []string, stdout, stderr io.Writer) int {
	fs := cli.NewFlags("upgrade", stderr)
	to := fs.String("to", "", "run: this release (vX.Y.Z) instead of the newest")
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
	if !cli.Choice(stderr, prog, "what", pos[0], "check", "status", "run", "auto") {
		return 2
	}
	say := lineWriter(stdout)
	err = func() error {
		switch pos[0] {
		case "check":
			st, err := Check(nil)
			if err != nil {
				return err
			}
			cur := "?"
			if v, ok := st.Get("current"); ok {
				cur = pystr.Str(v)
			}
			latest := "?"
			if v := get(st, "latest"); truthy(v) {
				latest = pystr.Str(v)
			}
			n := 0
			if a, ok := get(st, "available").([]any); ok {
				n = len(a)
			}
			line := fmt.Sprintf("%s; newest release %s; %d newer", cur, latest, n)
			if v := get(st, "check_error"); truthy(v) {
				line += "; check failed: " + pystr.Str(v)
			}
			say(line)
		case "status":
			b, err := pyjson.Dumps(ReadState(), pyjson.Options{Indent: 1, ASCII: true})
			if err != nil {
				return err
			}
			say(string(b))
		case "auto": // the daily timer: check, and install when [upgrade] auto = true
			defer func() {
				AgentsDaily(say)
				PluginsDaily(say)
			}()
			st, err := Check(nil)
			if err != nil {
				return err
			}
			if a, _ := get(st, "available").([]any); settingsFn().Auto && len(a) > 0 {
				if _, err := Run("", say); err != nil {
					return err
				}
			}
		default:
			if _, err := Run(*to, say); err != nil {
				return err
			}
		}
		return nil
	}()
	if err != nil { // an *Error, or a file that couldn't be written (a traceback in the Python)
		fmt.Fprintf(stderr, "upgrade: %s\n", err)
		return 1
	}
	return 0
}

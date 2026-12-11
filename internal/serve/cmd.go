package serve

// `tinyguy serve <what> <copy> [names...]` (was `python3 -m tinyguy.serve`): the runner the
// site's unit starts (start, stop), the dashboard's buttons (migrate, reset, check, describe,
// errors, error-counts) and claude-shell's (env, prompt).

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

func init() {
	cli.Register(cli.Command{Name: "serve", Help: "a copy's dev site: start, stop, migrate, reset, check, errors", Run: Main})
}

const serveProg = "tinyguy-serve"

var serveWhat = []string{"start", "stop", "migrate", "reset", "describe", "env", "check", "prompt", "errors",
	"error-counts"}

var copyNameOK = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

const serveUsage = "usage: tinyguy-serve [-h] [--quiet] [--wait] [--json] [--since-start]\n" +
	"                     {start,stop,migrate,reset,describe,env,check,prompt,errors,error-counts}\n" +
	"                     copy [names ...]\n"

func usageError(stderr io.Writer, msg string) int {
	fmt.Fprint(stderr, serveUsage)
	fmt.Fprintf(stderr, "%s: error: %s\n", serveProg, msg)
	return 2
}

// Main is the command.
func Main(args []string, stdout, stderr io.Writer) int {
	fs := cli.NewFlags("serve", stderr)
	quiet := fs.Bool("quiet", false, "check: don't print the checks' output")
	wait := fs.Bool("wait", false, "reset: the copy was just started; wait for its start")
	asJSON := fs.Bool("json", false, "errors: as JSON")
	sinceStart := fs.Bool("since-start", false, "errors: only those since the copy last started")
	pos, err := cli.Parse(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) == 0 {
		return usageError(stderr, "the following arguments are required: what, copy")
	}
	if !has(serveWhat, pos[0]) {
		fmt.Fprint(stderr, serveUsage)
		cli.Choice(stderr, serveProg, "what", pos[0], serveWhat...)
		return 2
	}
	if len(pos) < 2 {
		return usageError(stderr, "the following arguments are required: copy")
	}
	what, copyName, names := pos[0], pos[1], pos[2:]
	if len(names) > 0 && what != "check" && what != "error-counts" {
		return usageError(stderr, "only check takes check names")
	}
	oldOut, oldErr := Stdout, Stderr
	Stdout, Stderr = stdout, stderr
	defer func() { Stdout, Stderr = oldOut, oldErr }()
	rc, err := run(what, copyName, names, *quiet, *wait, *asJSON, *sinceStart, stdout)
	if err != nil {
		// SystemExit(message): the message, exit 1; anything else stops the command too.
		var ex *exitError
		if errors.As(err, &ex) {
			fmt.Fprintln(stderr, ex.msg)
		} else {
			fmt.Fprintf(stderr, "%s: %v\n", serveProg, err)
		}
		return 1
	}
	return rc
}

func run(what, copyName string, names []string, quiet, wait, asJSON, sinceStart bool, stdout io.Writer) (int, error) {
	home := Home()
	switch what {
	case "error-counts": // for the dashboard: {copy: errors since it last started}
		out := pyjson.NewOrdered()
		for _, n := range append([]string{copyName}, names...) {
			if copyNameOK.MatchString(n) {
				out.Set(n, ErrorCount(home, n))
			}
		}
		fmt.Fprintln(stdout, pyjson.String(out))
		return 0, nil
	case "errors": // `dev errors <copy>`: the copy's errors, for people and its Claude
		res := ReadErrors(home, copyName, sinceStart)
		if asJSON {
			fmt.Fprintln(stdout, pyjson.String(res))
		} else {
			fmt.Fprint(stdout, ErrorsText(res))
		}
		return 0, nil
	case "reset":
		return Reset(copyName, wait)
	case "start":
		if err := Start(copyName); err != nil {
			return 0, err
		}
		return 0, nil
	case "stop":
		return Stop(copyName)
	case "migrate":
		return Migrate(copyName)
	case "check":
		return RunChecks(copyName, names, !quiet)
	case "prompt": // for claude-shell: what the copy's Claude is told about its checks and errors
		copy := copyPath(home, copyName)
		if isFile(filepath.Join(copy, RecipeFile)) {
			r := Detect(copy)
			var parts []string
			for _, t := range []string{ChecksPrompt(copyName, r), ErrorsPrompt(copyName, r)} {
				if t != "" {
					parts = append(parts, t)
				}
			}
			if text := strings.Join(parts, "\n\n"); text != "" {
				fmt.Fprintln(stdout, text)
			}
		}
		return 0, nil
	case "env": // for claude-shell and `dev env`: NAME=value lines
		env := CopyEnv(home, copyName)
		copy := copyPath(home, copyName)
		if isFile(filepath.Join(copy, RecipeFile)) { // the agents' list of the copy's checks
			if checks := Detect(copy).Checks; len(checks) > 0 {
				env["TINYGUY_CHECKS"] = ChecksSummary(checks)
			}
		}
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(stdout, "%s=%s\n", k, env[k])
		}
		return 0, nil
	}
	copy := copyPath(home, copyName)
	if strings.Contains(copyName, "/") {
		copy = copyName
	}
	fmt.Fprintln(stdout, pyjson.String(Describe(copy)))
	return 0, nil
}

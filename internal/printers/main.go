package printers

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

func init() {
	cli.Register(cli.Command{Name: "printers", Help: "print queues and scanners: queues | jobs | discover | scanners | add | remove | default | test | cancel | airprint | scan", Run: Main})
	cli.Register(cli.Command{Name: "airprint-bridge", Help: "the AirPrint service (tinyguy-airprint.service)", Hidden: true, Run: bridgeMain})
}

func bridgeMain(_ []string, _, stderr io.Writer) int {
	fmt.Fprintf(stderr, "airprint: %v\n", ServeBridge())
	return 1
}

const prog = "tinyguy-printers"

var whats = []string{"queues", "jobs", "discover", "scanners", "add", "remove", "default", "test", "cancel", "airprint", "scan"}

const usage = "usage: tinyguy-printers [-h] [--default] [--info INFO] [--location LOCATION] [--mode MODE]\n" +
	"                        [--resolution RESOLUTION] [--format FORMAT]\n" +
	"                        {queues,jobs,discover,scanners,add,remove,default,test,cancel,airprint,scan} [args ...]\n"

// errIndex is the Python's IndexError when an argument is missing (its message is what
// the Python prints).
type errIndex struct{}

func (errIndex) Error() string { return "list index out of range" }

// Main is `tinyguy printers <what> [args] [options]`.
func Main(args []string, stdout, stderr io.Writer) int {
	fs := cli.NewFlags("printers", stderr)
	fs.Usage = func() { fmt.Fprint(stderr, usage) }
	isDefault := fs.Bool("default", false, "")
	info := fs.String("info", "", "")
	location := fs.String("location", "", "")
	mode := fs.String("mode", "Color", "")
	res := fs.String("resolution", "300", "")
	format := fs.String("format", "pdf", "")
	pos, err := cli.Parse(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) == 0 {
		fmt.Fprint(stderr, usage)
		fmt.Fprintf(stderr, "%s: error: the following arguments are required: what\n", prog)
		return 2
	}
	if !cli.Choice(stderr, prog, "what", pos[0], whats...) {
		return 2
	}
	resolution, err := strconv.Atoi(strings.TrimSpace(*res))
	if err != nil {
		fmt.Fprint(stderr, usage)
		fmt.Fprintf(stderr, "%s: error: argument --resolution: invalid int value: '%s'\n", prog, *res)
		return 2
	}
	what, rest := pos[0], pos[1:]
	arg := func(i int) (string, error) {
		if i < len(rest) {
			return rest[i], nil
		}
		return "", errIndex{}
	}
	err = func() error {
		switch what {
		case "queues", "jobs", "discover", "scanners":
			var v any
			var err error
			switch what {
			case "queues":
				v, err = Queues()
			case "jobs":
				v, err = Jobs(8)
			case "discover":
				v, err = Discover(5)
			default:
				v, err = Scanners(false)
			}
			if err != nil {
				return err
			}
			b, err := pyjson.Dumps(v, pyjson.Options{Indent: 1, ASCII: true})
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(b))
		case "add":
			name, err := arg(0)
			if err != nil {
				return err
			}
			uri, err := arg(1)
			if err != nil {
				return err
			}
			if err := Add(name, uri, *isDefault, *info, *location); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "added %s\n", name)
		case "remove", "default", "test", "cancel":
			name, err := arg(0)
			if err != nil {
				return err
			}
			switch what {
			case "remove":
				if err := Remove(name); err != nil {
					return err
				}
				fmt.Fprintf(stdout, "removed %s\n", name)
			case "default":
				if err := SetDefault(name); err != nil {
					return err
				}
				fmt.Fprintf(stdout, "%s is the default\n", name)
			case "test":
				said, err := TestPage(name)
				if err != nil {
					return err
				}
				fmt.Fprintln(stdout, said)
			default:
				if err := Cancel(name); err != nil {
					return err
				}
				fmt.Fprintf(stdout, "canceled %s\n", name)
			}
		case "airprint":
			if len(rest) == 0 {
				on, err := AirPrintOn()
				if err != nil {
					return err
				}
				for _, n := range on {
					fmt.Fprintln(stdout, n)
				}
				return nil
			}
			to, err := arg(1)
			if err != nil {
				return err
			}
			if to != "on" && to != "off" {
				return fail("say on or off: printers airprint <name> on")
			}
			as := ""
			if len(rest) > 2 {
				as = rest[2]
			}
			if err := SetAirPrint(rest[0], to == "on", as, os.Getenv("SUDO_USER")); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "AirPrint is %s for %s\n", to, rest[0])
			if to == "on" {
				fmt.Fprintln(stdout, "Anyone on this machine's local network can find it and print to it, without signing in.")
			}
		default: // scan
			device, err := arg(0)
			if err != nil {
				return err
			}
			data, err := Scan(device, *mode, resolution, *format)
			if err != nil {
				return err
			}
			if _, err := stdout.Write(data); err != nil {
				return err
			}
		}
		return nil
	}()
	if err != nil {
		msg := err.Error()
		if msg == "" {
			msg = "missing argument"
		}
		fmt.Fprintf(stderr, "printers: %s\n", msg)
		return 1
	}
	return 0
}

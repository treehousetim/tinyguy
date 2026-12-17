package usbdrive

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/treehousetim/tinyguy/internal/cli"
)

func init() {
	cli.Register(cli.Command{Name: "usbdrive", Help: "USB drives and the home drive (list | status | run … | run --back … | finish | delete-original --people A)", Run: Main})
}

// Geteuid is os.Geteuid (tests replace it).
var Geteuid = os.Geteuid

// Main is `tinyguy usbdrive list | status | run --actor LOGIN --device NAME [--erase] [--delete-originals] --people A,B |
// run --back --actor LOGIN [--delete-originals] --people A,B | hold | finish | release | delete-original --people A,B`.
func Main(args []string, stdout, stderr io.Writer) int {
	const prog = "tinyguy-usbdrive"
	fs := cli.NewFlags("usbdrive", stderr)
	actor := fs.String("actor", "", "who asked")
	device := fs.String("device", "", "the drive's name (sdb)")
	people := fs.String("people", "", "accounts whose home folders move, comma-separated")
	erase := fs.Bool("erase", false, "erase the drive and make it the home drive")
	del := fs.Bool("delete-originals", false, "delete each original home folder once its copy has been compared (with --back: the drive's copy)")
	back := fs.Bool("back", false, "move the people off the home drive, back onto the internal disk")
	pos, err := cli.Parse(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 1 {
		fmt.Fprintf(stderr, "usage: %s {list,status,run,hold,finish,release,delete-original}\n", prog)
		return 2
	}
	if !cli.Choice(stderr, prog, "what", pos[0], "list", "status", "run", "hold", "finish", "release", "delete-original") {
		return 2
	}
	show := func(v any) int {
		b, _ := json.MarshalIndent(v, "", " ")
		fmt.Fprintln(stdout, string(b))
		return 0
	}
	switch pos[0] {
	case "status":
		return show(map[string]any{"move": ReadMove(), "drive": ReadMarker(), "health": Check()})
	case "list":
		ds, err := List()
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return show(ds)
	}
	if Geteuid() != 0 {
		fmt.Fprintf(stderr, "usbdrive %s is for root (the root helper starts it)\n", pos[0])
		return 2
	}
	if pos[0] == "delete-original" { // --people: whose original, kept on the internal disk, is deleted
		code := 0
		for _, p := range strings.Split(*people, ",") {
			if p = strings.TrimSpace(p); p == "" {
				continue
			}
			if err := DeleteOriginal(p); err != nil {
				fmt.Fprintln(stderr, err)
				code = 1
			}
		}
		return code
	}
	var st Move
	switch pos[0] {
	case "hold":
		st = Hold()
	case "finish":
		st = Finish()
	case "release":
		Release()
		return 0
	default:
		var who []string
		for _, p := range strings.Split(*people, ",") {
			if p = strings.TrimSpace(p); p != "" {
				who = append(who, p)
			}
		}
		if *back {
			st = RunBack(*actor, *del, who)
			break
		}
		if *device == "" {
			fmt.Fprintln(stderr, "run needs --device")
			return 2
		}
		st = Run(*actor, *device, *erase, *del, who)
	}
	if st.Error != "" {
		fmt.Fprintln(stderr, st.Error)
		return 1
	}
	return 0
}

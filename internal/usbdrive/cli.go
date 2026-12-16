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
	cli.Register(cli.Command{Name: "usbdrive", Help: "USB drives and the home drive (list | status | run … | finish)", Run: Main})
}

// Geteuid is os.Geteuid (tests replace it).
var Geteuid = os.Geteuid

// Main is `tinyguy usbdrive list | status | run --actor LOGIN --device NAME [--erase] --people A,B | finish`.
func Main(args []string, stdout, stderr io.Writer) int {
	const prog = "tinyguy-usbdrive"
	fs := cli.NewFlags("usbdrive", stderr)
	actor := fs.String("actor", "", "who asked")
	device := fs.String("device", "", "the drive's name (sdb)")
	people := fs.String("people", "", "accounts whose home folders move, comma-separated")
	erase := fs.Bool("erase", false, "erase the drive and make it the home drive")
	pos, err := cli.Parse(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 1 {
		fmt.Fprintf(stderr, "usage: %s {list,status,run,finish}\n", prog)
		return 2
	}
	if !cli.Choice(stderr, prog, "what", pos[0], "list", "status", "run", "finish") {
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
	var st Move
	if pos[0] == "finish" {
		st = Finish()
	} else {
		if *device == "" {
			fmt.Fprintln(stderr, "run needs --device")
			return 2
		}
		var who []string
		for _, p := range strings.Split(*people, ",") {
			if p = strings.TrimSpace(p); p != "" {
				who = append(who, p)
			}
		}
		st = Run(*actor, *device, *erase, who)
	}
	if st.Error != "" {
		fmt.Fprintln(stderr, st.Error)
		return 1
	}
	return 0
}

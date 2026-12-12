package helper

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pprofenv"
	"github.com/treehousetim/tinyguy/internal/pwd"
)

// The helper's other entry points and start-up steps, which the sections own and
// register here (the Python's main() calls them by name):
//
//	tinyguy provision github-recheck   tinyguy-github-recheck.timer (the GitHub section)
//	tinyguy provision routes           install.sh: the copy sites' Caddy routes (the sites section)
//	at start: sshd's list of people, from the files (the SSH section's ssh_sync)
var (
	hooksMu  sync.Mutex
	commands = map[string]func(h *Helper) error{}
	onStart  []func(h *Helper)
)

// RegisterCommand adds `tinyguy provision <name>`, run as root with a default Helper.
func RegisterCommand(name string, fn func(h *Helper) error) {
	hooksMu.Lock()
	defer hooksMu.Unlock()
	if _, dup := commands[name]; dup {
		panic("helper: command registered twice: " + name)
	}
	commands[name] = fn
}

// OnStart adds a step the helper runs before it listens (each logs its own problems).
func OnStart(fn func(h *Helper)) {
	hooksMu.Lock()
	defer hooksMu.Unlock()
	onStart = append(onStart, fn)
}

func init() {
	cli.Register(cli.Command{Name: "provision", Help: "the root helper (tinyguy-provision.service); github-recheck | routes", Run: Main})
}

// Main is `tinyguy provision [github-recheck | routes]`.
func Main(args []string, stdout, stderr io.Writer) int {
	slog.SetDefault(slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))
	if os.Geteuid() != 0 {
		fmt.Fprintln(stderr, "tinyguy-provision runs as root (systemd/tinyguy-provision.service).")
		return 2
	}
	h := New()
	if len(args) > 0 {
		hooksMu.Lock()
		fn, ok := commands[args[0]]
		var names []string
		for n := range commands {
			names = append(names, n)
		}
		hooksMu.Unlock()
		if !ok || len(args) != 1 {
			sort.Strings(names)
			fmt.Fprintf(stderr, "usage: tinyguy provision [%s]\n", strings.Join(names, " | "))
			return 2
		}
		if err := fn(h); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	c, err := config.Load()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	pprofenv.Start(os.Getenv(pprofenv.Env))
	hooksMu.Lock()
	steps := append([]func(*Helper){}, onStart...)
	hooksMu.Unlock()
	for _, step := range steps {
		step(h)
	}
	p, err := pwd.ByName(c.AdminAccount)
	if err != nil {
		fmt.Fprintf(stderr, "no account %s\n", c.AdminAccount)
		return 1
	}
	if err := h.Serve(p.UID, ""); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

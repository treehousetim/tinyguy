// Package cli is the multi-call binary's command table. Each "python3 -m tinyguy.<module>
// args..." of the Python release is "tinyguy <module> args..." here: the package that
// ports <module> registers a command of that name in an init function, and cmd/tinyguy
// imports every package, so every command is in the one binary.
//
// A command gets its arguments (without the command's own name) and returns the process's
// exit status, as the Python main() functions do. Commands write to os.Stdout and
// os.Stderr; tests call Run with their own writers.
package cli

import (
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
)

// Func runs a command: its arguments, and where to write; it returns the exit status.
type Func func(args []string, stdout, stderr io.Writer) int

// Command is one entry of the table.
type Command struct {
	Name   string
	Help   string // one line, for `tinyguy help`
	Run    Func
	Hidden bool // internal entry points (the run-as-person child): not listed
}

var (
	mu       sync.Mutex
	commands = map[string]Command{}
)

// Register adds a command; a second command of the same name is a programming error.
func Register(c Command) {
	mu.Lock()
	defer mu.Unlock()
	if _, dup := commands[c.Name]; dup {
		panic("cli: command registered twice: " + c.Name)
	}
	commands[c.Name] = c
}

// Lookup returns the command called name.
func Lookup(name string) (Command, bool) {
	mu.Lock()
	defer mu.Unlock()
	c, ok := commands[name]
	return c, ok
}

// Names are the visible commands, sorted.
func Names() []string {
	mu.Lock()
	defer mu.Unlock()
	var out []string
	for n, c := range commands {
		if !c.Hidden {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// Main runs the command args[0] names (os.Args[1:]).
func Main(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(stderr, "usage: tinyguy <command> [args...]")
		for _, n := range Names() {
			c, _ := Lookup(n)
			fmt.Fprintf(stderr, "  %-14s %s\n", n, c.Help)
		}
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	c, ok := Lookup(args[0])
	if !ok {
		fmt.Fprintf(stderr, "tinyguy: no command %q (tinyguy help lists them)\n", args[0])
		return 2
	}
	return c.Run(args[1:], stdout, stderr)
}

// Parse parses flags anywhere among the arguments, as Python's argparse does
// ("import-legacy --check" and "--check import-legacy" alike), and returns the
// positional arguments. "--" ends the flags. On an error the FlagSet (ContinueOnError)
// has printed it and its usage; the caller returns 2.
func Parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return pos, nil
		}
		if len(args) > 0 && len(rest) < len(args) && args[len(args)-len(rest)-1] == "--" {
			return append(pos, rest...), nil
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

// NewFlags is a FlagSet that reports errors (instead of exiting) to stderr, with the
// command's name in its usage line.
func NewFlags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("tinyguy "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

// Choice checks a positional argument against its choices, as argparse's choices= does,
// writing argparse's message when it isn't one. The choices are listed bare, as Python
// 3.12's argparse does (before 3.12 each was quoted): the goldens were recorded with 3.12+
// and the machines run a newer python3.
func Choice(stderr io.Writer, prog, what string, value string, choices ...string) bool {
	for _, c := range choices {
		if c == value {
			return true
		}
	}
	fmt.Fprintf(stderr, "%s: error: argument %s: invalid choice: '%s' (choose from %s)\n", prog, what, value,
		strings.Join(choices, ", "))
	return false
}

// Std runs Main with the process's own streams and exits with its status.
func Std() {
	os.Exit(Main(os.Args[1:], os.Stdout, os.Stderr))
}

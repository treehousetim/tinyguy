// Package audit writes the change records: one line per change in the system journal
// (tag tinyguy-users), with what, to whom, and by whom. The account helper's audit(), the
// dashboard's live-help records and `dev users` all write through here, so a test can
// catch every record (Capture) instead of calling logger.
package audit

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"sync"
	"time"
)

// Tag is the journal's tag for every record.
const Tag = "tinyguy-users"

var (
	mu   sync.Mutex
	sink func(line string) // set by Capture (tests)
)

// Log is the helper's audit(action, detail, actor): "<action> <detail> by=<actor>" (actor
// "" is "?"), to the service's log and to the journal.
func Log(action, detail, actor string) {
	if actor == "" {
		actor = "?"
	}
	slog.Info(action + " " + detail + " by=" + actor)
	Line(action + " " + detail + " by=" + actor)
}

// Line writes one record to the journal as it is (`logger -t tinyguy-users -- <line>`).
func Line(line string) {
	mu.Lock()
	s := sink
	mu.Unlock()
	if s != nil {
		s(line)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "logger", "-t", Tag, "--", line)
	cmd.Stdout, cmd.Stderr = nil, nil
	_ = cmd.Run() // no logger (a test machine): the service's own log still has it
}

// Actor is who ran a command line tool: $TINYGUY_ACTOR, $SUDO_USER, $USER, or "?".
func Actor() string {
	for _, k := range []string{"TINYGUY_ACTOR", "SUDO_USER", "USER"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return "?"
}

// Capture sends every record to fn instead of the journal until the returned function is
// called (tests).
func Capture(fn func(line string)) (restore func()) {
	mu.Lock()
	old := sink
	sink = fn
	mu.Unlock()
	return func() {
		mu.Lock()
		sink = old
		mu.Unlock()
	}
}

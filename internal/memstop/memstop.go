// Package memstop is the record of a program Tiny Guy stopped because its person's account
// was stuck at its memory slow-down point: the account helper writes it, the dashboard
// shows it to that person. One file per person, /run/tinyguy/memory/<uid>.json, in a folder
// only root and the dashboard's account can open; a restart of the machine clears it. The
// same record is a note for the person's own coding agents (package agentnote), in a file
// only that person can read.
package memstop

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Dir is the records' folder.
var Dir = "/run/tinyguy/memory"

// NoteDir is the notes' folder.
var NoteDir = "/run/tinyguy/notes"

// TellFor is how long an agent is told about a record.
const TellFor = time.Hour

// ShowFor is how long the dashboard shows a record.
const ShowFor = 24 * time.Hour

// Record is the last time a person's account was stuck.
type Record struct {
	At      int64  `json:"at"`      // Unix seconds
	Program string `json:"program"` // the program stopped ("" when nothing was)
	Folder  string `json:"folder"`  // the folder of ~/projects it worked in ("" for none)
	Size    int64  `json:"size"`    // the memory it used, swap included, in bytes
}

// Path is uid's record.
func Path(uid int) string { return filepath.Join(Dir, fmt.Sprintf("%d.json", uid)) }

// NotePath is uid's note.
func NotePath(uid int) string { return filepath.Join(NoteDir, fmt.Sprintf("%d.json", uid)) }

// Read is uid's record; false when there is none to show at now.
func Read(uid int, now time.Time) (Record, bool) { return read(Path(uid), now, ShowFor) }

// ReadNote is uid's note; false when there is none to tell at now.
func ReadNote(uid int, now time.Time) (Record, bool) { return read(NotePath(uid), now, TellFor) }

func read(path string, now time.Time, keep time.Duration) (Record, bool) {
	var r Record
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &r) != nil || r.At <= 0 {
		return Record{}, false
	}
	return r, now.Sub(time.Unix(r.At, 0)) < keep
}

// WriteNote writes uid's note, as root: a file of theirs in a folder only root can change.
func WriteNote(uid int, rec Record) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(NoteDir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(NoteDir, ".note.") // 0600
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	if err == nil && os.Geteuid() == 0 {
		err = f.Chown(uid, -1)
	}
	err = errors.Join(err, f.Close())
	if err == nil {
		err = os.Rename(f.Name(), NotePath(uid))
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

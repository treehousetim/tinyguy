// Package memstop is the record of a program Tiny Guy stopped because its person's account
// was stuck at its memory slow-down point: the account helper writes it, the dashboard
// shows it to that person. One file per person, /run/tinyguy/memory/<uid>.json, in a folder
// only root and the dashboard's account can open; a restart of the machine clears it.
package memstop

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Dir is the records' folder.
var Dir = "/run/tinyguy/memory"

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

// Read is uid's record; false when there is none to show at now.
func Read(uid int, now time.Time) (Record, bool) {
	var r Record
	b, err := os.ReadFile(Path(uid))
	if err != nil || json.Unmarshal(b, &r) != nil || r.At <= 0 {
		return Record{}, false
	}
	return r, now.Sub(time.Unix(r.At, 0)) < ShowFor
}

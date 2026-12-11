package pluginops

import (
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/helper"
)

const (
	// CallSlots: plugin handlers running at once, machine-wide; CallsPerLogin: for one
	// person.
	CallSlots     = 8
	CallsPerLogin = 2
	// The files route (plugin_file): a page loads many files at once, so a read waits up to
	// FileWait for a slot of its own (FileSlots machine-wide, FilesPerLogin for one person)
	// instead of being refused, and never takes a slot of plugin_call's.
	FileSlots     = 8
	FilesPerLogin = 4
)

// FileWait is how long a file read waits for a slot (a variable: tests shorten it).
var FileWait = 30 * time.Second

var (
	callsMu      sync.Mutex
	callsByLogin = map[string]int{}
	callSlots    = make(chan struct{}, CallSlots)

	filesMu      sync.Mutex
	filesByLogin = map[string]int{}
	filesChanged = make(chan struct{}) // closed (and replaced) whenever a file slot is released
	fileSlots    = make(chan struct{}, FileSlots)
)

// callSlot takes one of CallSlots handler runs, and one of CallsPerLogin for login;
// refused when either is taken. The returned function gives them back.
func callSlot(login string) (func(), error) {
	callsMu.Lock()
	defer callsMu.Unlock()
	if callsByLogin[login] >= CallsPerLogin {
		return nil, helper.Refused("too many plugin calls of yours at once; try again in a moment")
	}
	select {
	case callSlots <- struct{}{}:
	default:
		return nil, helper.Refused("too many plugin calls at once; try again in a moment")
	}
	callsByLogin[login]++
	return func() {
		callsMu.Lock()
		callsByLogin[login]--
		if callsByLogin[login] == 0 {
			delete(callsByLogin, login)
		}
		callsMu.Unlock()
		<-callSlots
	}, nil
}

// fileSlot takes one of FilesPerLogin file reads for login and one of FileSlots
// machine-wide, waiting up to FileWait for both; refused when that runs out. The returned
// function gives them back.
func fileSlot(login string) (func(), error) {
	deadline := time.Now().Add(FileWait)
	filesMu.Lock()
	for filesByLogin[login] >= FilesPerLogin {
		ch := filesChanged
		filesMu.Unlock()
		left := time.Until(deadline)
		if left <= 0 {
			return nil, helper.Refused("too many files of yours being read; try again in a moment")
		}
		t := time.NewTimer(left)
		select {
		case <-ch:
		case <-t.C:
		}
		t.Stop()
		filesMu.Lock()
	}
	filesByLogin[login]++
	filesMu.Unlock()
	done := func() {
		filesMu.Lock()
		filesByLogin[login]--
		if filesByLogin[login] == 0 {
			delete(filesByLogin, login)
		}
		close(filesChanged)
		filesChanged = make(chan struct{})
		filesMu.Unlock()
	}
	t := time.NewTimer(max(0, time.Until(deadline)))
	defer t.Stop()
	select {
	case fileSlots <- struct{}{}:
	case <-t.C:
		done()
		return nil, helper.Refused("too many files being read; try again in a moment")
	}
	return func() {
		<-fileSlots
		done()
	}, nil
}

package copies

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helper/agentops"
	"github.com/treehousetim/tinyguy/internal/helper/github"
	"github.com/treehousetim/tinyguy/internal/helper/options"
	"github.com/treehousetim/tinyguy/internal/helper/rcclone"
	"github.com/treehousetim/tinyguy/internal/helper/secrets"
	"github.com/treehousetim/tinyguy/internal/helper/sites"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

// The other sections' functions this one calls: variables, so tests stand in for them
// (the Python tests patch SERVE_DB, OPTIONS_DB, write_routes, _linger, account_exists).
var (
	serveDB       = sites.ServeDB
	saveServeDB   = sites.SaveServeDB
	writeRoutes   = sites.WriteRoutes
	checksUnit    = sites.ChecksUnit
	serveOp       = sites.Serve
	rcOp          = rcclone.RC
	folderTrust   = agentops.FolderTrust
	loadOptions   = options.Options
	saveOptions   = options.SaveOptions
	linger        = rcclone.Linger
	cloneUnit     = rcclone.CloneUnit
	ghReady       = github.GhReady
	ghMeta        = github.GhMeta
	ghWrite       = github.GhWrite
	ghShared      = github.GhShared
	ghSaveShared  = github.GhSaveShared
	tokens        = secrets.Tokens
	saveTokens    = secrets.SaveTokens
	secRead       = secrets.SecRead
	secWrite      = secrets.SecWrite
	secSharedFile = secrets.SecSharedFile
	secPeopleDir  = secrets.SecPeopleDir
	accountExists = helper.AccountExists
	now           = func() int64 { return time.Now().Unix() }

	// systemctl runs root's systemctl (stopping a copy's jobs, asking whether one runs):
	// its exit status.
	systemctl = func(timeout time.Duration, args ...string) int {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, "systemctl", args...)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		cmd.WaitDelay = 5 * time.Second
		err := cmd.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		if err != nil {
			return -1
		}
		return 0
	}
)

// tinyguyBin is this checkout's binary (the person's `tinyguy serve stop` runs it).
func tinyguyBin() string { return filepath.Join(config.RepoRoot, "bin", "tinyguy") }

// ---------------------------------------------------------------- answers from the person

// answer is a person-side function's JSON object, its keys in their order (a Python dict
// merged into the helper's answer with **).
type answer struct {
	keys []string
	vals map[string]json.RawMessage
}

func decodeAnswer(raw json.RawMessage) (*answer, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := t.(json.Delim); !ok || d != '{' {
		return nil, fmt.Errorf("the answer isn't an object")
	}
	a := &answer{vals: map[string]json.RawMessage{}}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		key := fmt.Sprint(k)
		if _, seen := a.vals[key]; !seen {
			a.keys = append(a.keys, key)
		}
		a.vals[key] = v
	}
	return a, nil
}

// get is answer.get(key): the decoded value (nil when missing).
func (a *answer) get(key string) any {
	raw, ok := a.vals[key]
	if !ok {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return nil
	}
	return v
}

// into is {**o, **a}: a's keys set on o, in a's order.
func (a *answer) into(o *pyjson.Ordered) *pyjson.Ordered {
	for _, k := range a.keys {
		o.Set(k, a.vals[k])
	}
	return o
}

// call runs a person-side function as unix; its answer.
func call(unix, fn string, timeout time.Duration, args ...any) (*answer, error) {
	raw, err := person.RunAs(unix, fn, args, timeout)
	if err != nil {
		return nil, err
	}
	a, err := decodeAnswer(raw)
	if err != nil {
		return nil, &person.Error{Msg: fmt.Sprintf("%s as %s: its answer doesn't read: %v", fn, unix, err)}
	}
	return a, nil
}

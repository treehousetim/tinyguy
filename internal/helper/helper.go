// Package helper is the root helper's core: tinyguy-provision.service
// (lib/tinyguy/provision.py's Helper class, its plumbing and its socket).
//
// The dashboard runs as the admin account and never as root. What needs root (creating
// someone's Linux account, writing the user list, setting up a person's git identity and
// GitHub login inside their own account) goes through this helper, over
// /run/tinyguy/provision.sock: one JSON request per connection, one JSON answer. Only the
// dashboard's account can connect (socket mode 0660, group = that account; the peer's uid
// is checked too).
//
// Every operation is fixed and validated here; nothing passes a command through. The
// dashboard says who is asking (their Tailscale login and role, from /auth); the admin
// operations also require role == "admin". Each change is logged to the journal (tag
// tinyguy-users) with who asked. Secrets (a GitHub token) are passed to `gh` on stdin and
// never logged.
//
// The operations themselves live in the packages under internal/helper/ (one per section
// of provision.py); each registers its operations here in an init function (Register).
// The operation list with each one's request and answer is provision.py's module
// docstring, which stays the reference.
package helper

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/users"
)

// Refused is a request the helper won't do; the message goes back to the person.
func Refused(msg string) error { return refused.New(msg) }

// Refusedf is Refused with a formatted message.
func Refusedf(format string, a ...any) error { return refused.Errorf(format, a...) }

// BadRequest is the Python's ValueError out of an operation: answered as
// {"ok": false, "error": "bad request: <msg>"}.
type BadRequest struct{ Msg string }

func (e *BadRequest) Error() string { return e.Msg }

// Refusal lets another package's error type be answered as a refusal (its message to the
// person) without the helper importing that package: the Python's handle() turns
// PluginError and ListError into Refused. Implement it with `func (e *X) Refusal() {}`.
type Refusal interface{ Refusal() }

// Helper holds what the operations share: where the files are and the test seams (the
// Python Helper's __init__ arguments). A path left "" means the owning package's default
// (each section reads its own default when the field is "").
type Helper struct {
	// LoadConfig loads the machine's config (tests: their own file and catalog).
	LoadConfig func() (*config.Config, error)
	// RegistryPath is users.json ("" = users.File).
	RegistryPath string
	// The catalog's folders and the lists' folder ("" = config.CatalogD, CatalogGroupsD,
	// lists.Dir).
	CatalogD, CatalogGroupsD, ListsDir string
	// HomeOf is a person's home folder (tests: a temporary one).
	HomeOf func(unix string) (string, error)

	// Cleanup's settings and last-run files ("" = internal/cleanup's defaults).
	CleanupSettings, CleanupLast string
	// SSH for people: the key files' folder, the switch, the sshd drop-in
	// ("" = internal/sshkeys's defaults); Sshd is the sshd controller (an sshkeys type;
	// nil = the real one).
	SSHKeysDir, SSHSettings, SSHConf string
	Sshd                             any
	// APITokens is the personal API tokens' store ("" = internal/apitokens's default).
	APITokens string

	// DryRun: decide everything, run nothing (tests).
	DryRun bool
	// The DNS section's files ("" = defaults: config.MachineConfig, dnsprovider's DNS_ENV
	// and LEGACY_DO_ENV, dnsjob's STATE); DNSWrites: dns_set writes them (true unless
	// DryRun without test files).
	DNSConfig, DNSEnv, DNSLegacy, DNSState string
	DNSWrites                              bool
	// MailEnv is mail.env ("" = internal/mail's default).
	MailEnv string
	// The agents job's state and the version check's file ("" = defaults).
	AgentsState, AgentsVersions string
	// FetchLatest is the agents' newest-version lookup (an agents type; nil = the real one).
	FetchLatest any
	// PluginWhere is the plugins job's paths (a pluginjob type; nil = the real ones).
	PluginWhere any
	// JobsInline runs the plugins job here, not as a unit (tests).
	JobsInline bool
	// RebootMachine is the machine's GRUB, kernels and state (a reboot type; nil = real).
	RebootMachine any
}

// New is a Helper for this machine: every path its default.
func New() *Helper {
	return &Helper{DNSWrites: true}
}

// Config loads the machine's config.
func (h *Helper) Config() (*config.Config, error) {
	if h.LoadConfig != nil {
		return h.LoadConfig()
	}
	return config.Load()
}

// Registry loads the user list.
func (h *Helper) Registry() (*users.Registry, error) { return users.Load(h.RegistryPath) }

// ConfigPath is the machine's config.toml the config-writing operations change.
func (h *Helper) ConfigPath() string {
	if h.DNSConfig != "" {
		return h.DNSConfig
	}
	return config.MachineConfig
}

// CatalogDir and CatalogGroupsDir are the catalog's folders.
func (h *Helper) CatalogDir() string {
	if h.CatalogD != "" {
		return h.CatalogD
	}
	return config.CatalogD
}

func (h *Helper) CatalogGroupsDir() string {
	switch {
	case h.CatalogGroupsD != "":
		return h.CatalogGroupsD
	case h.CatalogD != "":
		return filepath.Join(filepath.Dir(h.CatalogD), "catalog-groups.d")
	}
	return config.CatalogGroupsD
}

// ---------------------------------------------------------------- requests

// Request is one request: the JSON object the dashboard sent, decoded with json.Number
// for numbers so that an integer is told from a float (Python's isinstance(x, int)).
type Request map[string]any

// DecodeRequest reads one request line.
func DecodeRequest(line []byte) (Request, error) {
	dec := json.NewDecoder(strings.NewReader(string(line)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("not an object")
	}
	return Request(m), nil
}

// Get is req.get(key) (nil when missing).
func (r Request) Get(key string) any { return r[key] }

// Has reports whether the request names key.
func (r Request) Has(key string) bool {
	_, ok := r[key]
	return ok
}

// Str is str(req.get(key, "")): "" when missing; a non-string the way Python's str()
// writes it ("None" for null, "True", "3").
func (r Request) Str(key string) string {
	v, ok := r[key]
	if !ok {
		return ""
	}
	return pystr.Str(v)
}

// String is the value when it is a JSON string; ok false for anything else (Python's
// isinstance(x, str)).
func (r Request) String(key string) (string, bool) {
	s, ok := r[key].(string)
	return s, ok
}

// Bool is bool(req.get(key)): Python's truthiness.
func (r Request) Bool(key string) bool { return pystr.Truthy(r[key]) }

// IsBool reports whether the value is a JSON true or false (isinstance(x, bool)).
func (r Request) IsBool(key string) (value, ok bool) {
	b, ok := r[key].(bool)
	return b, ok
}

// Int is the value when it is a whole JSON number (isinstance(x, int) and not a bool).
func (r Request) Int(key string) (int64, bool) { return AsInt(r[key]) }

// AsInt is a decoded JSON value as an integer when it is one.
func AsInt(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		if strings.ContainsAny(string(x), ".eE") {
			return 0, false
		}
		n, err := x.Int64()
		return n, err == nil
	case int:
		return int64(x), true
	case int64:
		return x, true
	case float64: // a Request built in Go (tests), not decoded
		if x == float64(int64(x)) {
			return int64(x), true
		}
	}
	return 0, false
}

// List is the value when it is a JSON array.
func (r Request) List(key string) ([]any, bool) {
	l, ok := r[key].([]any)
	return l, ok
}

// Strings is the value when it is a JSON array of strings.
func (r Request) Strings(key string) ([]string, bool) {
	l, ok := r[key].([]any)
	if !ok {
		if ss, ok := r[key].([]string); ok {
			return ss, true
		}
		return nil, false
	}
	out := make([]string, 0, len(l))
	for _, x := range l {
		s, ok := x.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// Map is the value when it is a JSON object.
func (r Request) Map(key string) (map[string]any, bool) {
	m, ok := r[key].(map[string]any)
	return m, ok
}

// PeerUID is who connected (root: a timer of Tiny Guy's), set by the socket, never the
// request's own.
func (r Request) PeerUID() (int, bool) {
	n, ok := AsInt(r["_peer_uid"])
	return int(n), ok
}

// ---------------------------------------------------------------- operations

// Mode says whether an operation runs under the change lock.
type Mode int

const (
	// Changes: the operation changes users.json, serve.json, options.json, tokens or
	// groups, and runs one at a time (the helper answers several connections at once), so
	// two changes can't overwrite each other's file (a revoke undone by an invite saved at
	// the same moment).
	Changes Mode = iota
	// ReadOnly: the operation only reads, and runs often (the dashboard polls it).
	ReadOnly
	// Unlocked: the operation changes only what is its own (a copy's data, the seed
	// folders, a person's own tmux windows, the API token file under its own lock), for
	// minutes at a time; it doesn't hold the change lock (it may take it itself, as
	// op_reset does to start a copy).
	Unlocked
)

// OpFunc is one operation: the request, and the answer (anything JSON-able: a map, a
// *pyjson.Ordered, a struct with json tags) or an error (a refusal is answered with its
// message).
type OpFunc func(h *Helper, req Request) (any, error)

type op struct {
	fn   OpFunc
	mode Mode
}

var (
	opsMu sync.RWMutex
	ops   = map[string]op{}
	// ChangeLock is held by every Changes operation (provision.py's _change_lock).
	ChangeLock sync.Mutex
)

// Register adds an operation; call it from an init function. A name registered twice is
// a programming error.
func Register(name string, mode Mode, fn OpFunc) {
	opsMu.Lock()
	defer opsMu.Unlock()
	if _, dup := ops[name]; dup {
		panic("helper: operation registered twice: " + name)
	}
	ops[name] = op{fn, mode}
}

// Ops is every registered operation's name, sorted.
func Ops() []string {
	opsMu.RLock()
	defer opsMu.RUnlock()
	out := make([]string, 0, len(ops))
	for n := range ops {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// ModeOf is an operation's mode; ok false for an unknown one.
func ModeOf(name string) (Mode, bool) {
	opsMu.RLock()
	defer opsMu.RUnlock()
	o, ok := ops[name]
	return o.mode, ok
}

// Handle runs one request's operation (provision.py's handle()). A list's or a plugin's
// error (lists.Error, a Refusal) comes back as a refusal.
func (h *Helper) Handle(req Request) (any, error) {
	name := req.Str("op")
	opsMu.RLock()
	o, ok := ops[name]
	opsMu.RUnlock()
	if !ok {
		return nil, Refusedf("unknown operation %s", pystr.Repr(name))
	}
	if o.mode == Changes {
		ChangeLock.Lock()
		defer ChangeLock.Unlock()
	}
	resp, err := o.fn(h, req)
	if err != nil {
		var r Refusal
		if lists.IsError(err) || errors.As(err, &r) {
			return nil, refused.New(err.Error())
		}
		return nil, err
	}
	return resp, nil
}

// ---------------------------------------------------------------- who is asking

// Admin is the actor of an admin-only request; refused unless role == "admin" and an
// actor is named.
func (h *Helper) Admin(req Request) (string, error) {
	if req.Str("role") != "admin" || !pystr.Truthy(req["actor"]) {
		return "", Refused("admins only")
	}
	return req.Str("actor"), nil
}

// Active is the request's login, when it is an active person; refused otherwise.
func (h *Helper) Active(req Request) (*users.User, error) {
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	u := reg.ByLogin(req.Str("login"))
	if u == nil || u.Status != "active" {
		return nil, Refused("finish the account step first")
	}
	return u, nil
}

// ---------------------------------------------------------------- lists

// List is a person's list (unix: their account), from their list file. Every name a
// request gives (a copy or group) is looked up here.
func (h *Helper) List(unix string) (lists.PersonalList, error) {
	l, err := lists.Load(unix, h.ListsDir)
	if err != nil {
		return l, Refusedf("your list doesn't load: %s", err)
	}
	return l, nil
}

// ChangeList is their list, to change: change gets it and returns the list to keep; that
// is saved (when it changed), all under lists/.lock. An error from change saves nothing.
func (h *Helper) ChangeList(unix string, change func(lists.PersonalList) (lists.PersonalList, error)) error {
	lock, err := lists.Locked(h.ListsDir)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	before, err := h.List(unix)
	if err != nil {
		return err
	}
	after, err := change(before)
	if err != nil {
		return err
	}
	if !after.Equal(before) {
		if _, err := lists.Save(after, h.ListsDir); err != nil {
			return Refused(err.Error())
		}
	}
	return nil
}

// KnownRepos is the repositories this server knows for a person: the catalog's (not
// removed) and the ones on their list, sorted, each once (compared without regard to
// case). unix "": the catalog only. c nil loads the config.
func (h *Helper) KnownRepos(unix string, c *config.Config) ([]string, error) {
	if c == nil {
		var err error
		if c, err = h.Config(); err != nil {
			return nil, err
		}
	}
	repos := c.CatalogRepos()
	if unix != "" {
		l, err := h.List(unix)
		if err != nil {
			return nil, err
		}
		repos = append(repos, l.Repos()...)
	}
	out := lists.Distinct(repos)
	lists.SortFold(out)
	return out, nil
}

// ReposInUse is the catalog's repositories and every person's list's (lists.ReposInUse):
// what the shared GitHub tokens are checked against, and Doppler's references.
func (h *Helper) ReposInUse(c *config.Config) ([]string, error) {
	if c == nil {
		var err error
		if c, err = h.Config(); err != nil {
			return nil, err
		}
	}
	return lists.ReposInUse(c, h.ListsDir, false)
}

// ---------------------------------------------------------------- inside a person's home

// Home is a person's home folder.
func (h *Helper) Home(unix string) (string, error) {
	if h.HomeOf != nil {
		return h.HomeOf(unix)
	}
	p, err := pwd.ByName(unix)
	if err != nil {
		return "", fmt.Errorf("no account %s", unix)
	}
	return p.Dir, nil
}

// CopiesPresent is which of these names are clones in their ~/projects (a .git folder),
// as they see it.
func (h *Helper) CopiesPresent(unix string, names []string) ([]string, error) {
	if len(names) == 0 {
		return []string{}, nil
	}
	home, err := h.Home(unix)
	if err != nil {
		return nil, err
	}
	paths := make([]string, len(names))
	for i, n := range names {
		paths[i] = filepath.Join(home, "projects", n, ".git")
	}
	kinds, err := h.Kinds(unix, paths)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for i, k := range kinds {
		if k == "dir" && i < len(names) {
			out = append(out, names[i])
		}
	}
	return out, nil
}

// WriteRootFile replaces path in one step (a temporary file beside it, renamed), root's
// (when this is root), mode.
func WriteRootFile(path, text string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".")
	if err != nil {
		return err
	}
	tmp := f.Name()
	err = f.Chmod(mode)
	if err == nil && os.Geteuid() == 0 {
		err = f.Chown(0, 0)
	}
	if err == nil {
		_, err = f.WriteString(text)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// WithConfigLock runs fn holding the config lock beside the machine's config.toml
// (config.ConfigLock): the Python's @_config_writer, for every operation that reads,
// changes and writes config.toml.
func (h *Helper) WithConfigLock(fn func() (any, error)) (any, error) {
	lock, err := config.ConfigLock(h.ConfigPath())
	if err != nil {
		return nil, err
	}
	defer lock.Unlock()
	return fn()
}

// Dict is a JSON object as the Python's dicts read from the helper's own files
// (tokens.json, shared.json, serve.json, options.json): decode them with json.Number
// (DecodeDict) so that integers stay integers.
type Dict = map[string]any

// DecodeDict reads a JSON object with json.Number numbers; an empty Dict when b isn't one.
func DecodeDict(b []byte) Dict {
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	var d Dict
	if dec.Decode(&d) != nil || d == nil {
		return Dict{}
	}
	return d
}

// ErrNotPorted is what a cross-section stub returns until its owner ports it (see
// PORT.md). Nothing on a machine may reach one: the integration unit checks none is left.
type ErrNotPorted struct{ Name string }

func (e *ErrNotPorted) Error() string { return "not ported yet: " + e.Name }

// NotPorted is the stub's error for name ("github.GhMeta").
func NotPorted(name string) error { return &ErrNotPorted{name} }

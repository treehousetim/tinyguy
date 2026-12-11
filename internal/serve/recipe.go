package serve

// Serving a project copy: its own dev site, https://<copy>-<person>.<domain>.
//
// How a repository is served (the spec: docs/REPO-CONFIG.md): its own `.tinyguy.toml`
// when it has one; otherwise the first of a short list of plain rules (Rules below, the
// same list as the spec). Nothing repository-specific: a setup the rules don't cover gets
// a .tinyguy.toml.
//
// Ports: every copy gets a block of PortsPerCopy ports. For Docker setups, a generated
// override file (~/.config/tinyguy/serve/<copy>/compose.override.yml) republishes every
// port the repository's compose files publish on 127.0.0.1:<one of the copy's ports>, the
// file's `site_service` first ($PORT); COMPOSE_FILE points docker compose (also when the
// repository's own scripts run it) at the repository's compose files plus that override,
// so the repository is never changed. The override also resets the compose files'
// container_name, and COMPOSE_PROJECT_NAME is the copy's own (see "compose project names"
// in compose.go), so two copies of one repository run side by side on the person's one
// Docker.
//
// Runs as the person (systemd/user/tinyguy-serve@.service -> `tinyguy serve start
// <copy>`), with their own rootless Docker. The account helper gives out the ports and
// writes the edge web server's routes.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/treehousetim/tinyguy/internal/pyjson"
)

const (
	RecipeFile      = ".tinyguy.toml"
	Spec            = 1     // the newest spec version of the file this Tiny Guy reads (spec/schema.json)
	PortsPerCopy    = 10    // PORTS_PER_COPY
	BasePort        = 20000 // BASE_PORT: the copies' port blocks start here
	SlotsPerAccount = 20    // SLOTS_PER_ACCOUNT: copies served at once per person
)

var (
	Kinds       = []string{"command", "compose", "scripts"}
	PrepareWhen = []string{"always", "images", "never"} // or "missing:<path>"
	Needs       = []string{"docker", "doppler", "node"}
)

// OMap is a Python dict: its keys keep the order they were added in (a repository's
// file's order shows on the dashboard and in the file Tiny Guy shows).
type OMap[V any] struct {
	Keys []string
	M    map[string]V
}

// NewOMap is an empty OMap.
func NewOMap[V any]() *OMap[V] { return &OMap[V]{M: map[string]V{}} }

// Set adds or replaces a key (a replaced key keeps its place).
func (o *OMap[V]) Set(k string, v V) {
	if o.M == nil {
		o.M = map[string]V{}
	}
	if _, ok := o.M[k]; !ok {
		o.Keys = append(o.Keys, k)
	}
	o.M[k] = v
}

// Get is o[k].
func (o *OMap[V]) Get(k string) (V, bool) {
	if o == nil {
		var zero V
		return zero, false
	}
	v, ok := o.M[k]
	return v, ok
}

// Has is k in o.
func (o *OMap[V]) Has(k string) bool {
	if o == nil {
		return false
	}
	_, ok := o.M[k]
	return ok
}

// Len is len(o).
func (o *OMap[V]) Len() int {
	if o == nil {
		return 0
	}
	return len(o.Keys)
}

// Names is list(o): the keys in order (never nil).
func (o *OMap[V]) Names() []string {
	if o == nil {
		return []string{}
	}
	return append([]string{}, o.Keys...)
}

// MarshalJSON writes the keys in order.
func (o *OMap[V]) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	if o != nil {
		for i, k := range o.Keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			buf.Write(kb)
			buf.WriteByte(':')
			vb, err := json.Marshal(o.M[k])
			if err != nil {
				return nil, err
			}
			buf.Write(vb)
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// UnmarshalJSON reads an object, keeping its keys' order.
func (o *OMap[V]) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	t, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := t.(json.Delim); !ok || d != '{' {
		return fmt.Errorf("not an object")
	}
	*o = OMap[V]{M: map[string]V{}}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return err
		}
		var v V
		if err := dec.Decode(&v); err != nil {
			return err
		}
		o.Set(kt.(string), v)
	}
	_, err = dec.Token()
	return err
}

// Check is one [checks.NAME] table (parse_checks).
type Check struct {
	Name     string `json:"name"`
	Run      string `json:"run"`
	Needs    string `json:"needs"`
	Report   string `json:"report"`
	Required bool   `json:"required"`
	Timeout  int    `json:"timeout"` // 0: the host's default
}

// ErrorSource is one [errors] source: {"file": path, "format": f} or {"service": name,
// "format": f}.
type ErrorSource struct {
	File    string
	Service string
	Format  string
}

// IsFile says whether the source is a file (else a service).
func (s ErrorSource) IsFile() bool { return s.Service == "" }

// MarshalJSON is the Python dict: {"file" | "service": name, "format": f}.
func (s ErrorSource) MarshalJSON() ([]byte, error) {
	if s.IsFile() {
		return pyjson.NewOrdered("file", s.File, "format", s.Format).MarshalJSON()
	}
	return pyjson.NewOrdered("service", s.Service, "format", s.Format).MarshalJSON()
}

// Recipe is one repository's [serve] table (docs/REPO-CONFIG.md); Source says where it
// came from. The JSON is the Python dataclass's asdict(), in its field order.
type Recipe struct {
	Kind         string           `json:"kind"`          // command | compose | scripts | none (not served)
	Source       string           `json:"source"`        // for people: the file, or why it isn't served
	Dir          string           `json:"dir"`           // where the commands run, inside the copy
	Up           string           `json:"up"`            // compose/scripts: start, detached
	Down         string           `json:"down"`          // compose/scripts: stop
	Prepare      string           `json:"prepare"`       // run first when prepare_when says so
	PrepareWhen  string           `json:"prepare_when"`  // always | images | never | missing:<path>
	Command      string           `json:"command"`       // command: the dev server, in the foreground, on $PORT
	Migrate      string           `json:"migrate"`       // compose/scripts: run after up (and from the Migrate button)
	Seed         string           `json:"seed"`          // once per copy (no seed marker yet): after migrate, or before command
	Reset        string           `json:"reset"`         // on request only (Reset data): the data back to just after seed
	ComposeFiles []string         `json:"compose_files"` // relative to the copy
	ProjectName  string           `json:"project_name"`  // rule 2: the name its up script hard-codes; in the file: accepted, not used
	SiteService  string           `json:"site_service"`  // compose/scripts: the service serving the site
	ProxyHost    bool             `json:"proxy_host"`    // send Host: 127.0.0.1:<port> (dev servers that check Host)
	Needs        []string         `json:"needs"`         // docker, doppler, node
	Doppler      []string         `json:"doppler"`       // "project/config" it reads
	Notes        []string         `json:"notes"`
	Health       string           `json:"health"` // a path on the site that answers 2xx/3xx when it's working
	Static       string           `json:"static"` // serve this folder (inside dir) as plain files, after prepare
	Env          *OMap[string]    `json:"env"`     // [env]: fixed settings, ${NAME} expanded
	Secrets      *OMap[string]    `json:"secrets"` // [secrets]: NAME -> description (values: on the host)
	Links        [][]string       `json:"links"`   // [[path, description], ...] from [links]
	Checks       []Check          `json:"checks"`  // [checks.NAME], in the file's order (parse_checks)
	SeedFiles    [][]string       `json:"seed_files"` // [[file name, description], ...] from [seed_files]
	Errors       []ErrorSource    `json:"errors"`     // [errors]
	Implied      []string         `json:"implied"`    // keys worked out, not written (left out of ToTOML)
	Ignored      []string         `json:"ignored"`    // x- names in the file (other hosts' settings), dotted
	Error        string           `json:"error"`      // why the file is refused ("" when it isn't)
}

// newRecipe is Recipe(kind, source) with the dataclass's defaults.
func newRecipe(kind, source string) Recipe {
	return Recipe{Kind: kind, Source: source, Dir: "."}
}

// MarshalJSON writes empty lists and tables as [] and {} (as asdict does), never null.
func (r Recipe) MarshalJSON() ([]byte, error) {
	type plain Recipe
	x := plain(r)
	for _, p := range []*[]string{&x.ComposeFiles, &x.Needs, &x.Doppler, &x.Notes, &x.Implied, &x.Ignored} {
		if *p == nil {
			*p = []string{}
		}
	}
	if x.Links == nil {
		x.Links = [][]string{}
	}
	if x.SeedFiles == nil {
		x.SeedFiles = [][]string{}
	}
	if x.Checks == nil {
		x.Checks = []Check{}
	}
	if x.Errors == nil {
		x.Errors = []ErrorSource{}
	}
	if x.Env == nil {
		x.Env = NewOMap[string]()
	}
	if x.Secrets == nil {
		x.Secrets = NewOMap[string]()
	}
	return json.Marshal(x)
}

func has(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func dumps(v any) string { return pyjson.String(v) }

// ToTOML is the .tinyguy.toml that pins this down: only what can't be worked out, plus a
// health path (standard: say which page answers when the site works).
func (r Recipe) ToTOML() string {
	out := []string{"[serve]"}
	type kv struct {
		k string
		v any
	}
	for _, x := range []kv{{"dir", r.Dir}, {"static", r.Static}, {"command", r.Command}, {"up", r.Up}, {"down", r.Down},
		{"prepare", r.Prepare}, {"prepare_when", r.PrepareWhen}, {"migrate", r.Migrate}, {"seed", r.Seed},
		{"reset", r.Reset}, {"compose_files", r.ComposeFiles}, {"site_service", r.SiteService},
		{"proxy_host", r.ProxyHost}, {"doppler", r.Doppler}} {
		empty := false
		switch v := x.v.(type) {
		case string:
			empty = v == ""
		case []string:
			empty = len(v) == 0
		case bool:
			empty = !v
		}
		if empty || has(r.Implied, x.k) || (x.k == "dir" && x.v == ".") {
			continue
		}
		v := x.v
		if l, ok := v.([]string); ok && l == nil {
			v = []string{}
		}
		out = append(out, x.k+" = "+dumps(v))
	}
	if r.Health != "" {
		out = append(out, "health = "+dumps(r.Health))
	} else {
		out = append(out, `health = "/"`+"                 # change to a page that answers 200 when the site works")
	}
	if r.Env.Len() > 0 {
		out = append(out, "", "[env]")
		for _, k := range r.Env.Keys {
			out = append(out, k+" = "+dumps(r.Env.M[k]))
		}
	}
	if r.Secrets.Len() > 0 {
		out = append(out, "", "[secrets]")
		for _, k := range r.Secrets.Keys {
			out = append(out, k+" = "+pyjson.Quote(r.Secrets.M[k], false))
		}
	}
	if len(r.Links) > 0 {
		out = append(out, "", "[links]")
		for _, l := range r.Links {
			out = append(out, dumps(l[0])+" = "+dumps(l[1]))
		}
	} else {
		out = append(out, "", "[links]", `"/" = "Home"`)
	}
	for _, c := range r.Checks {
		out = append(out, "", "[checks."+c.Name+"]", "run = "+dumps(c.Run))
		if c.Needs == "site" {
			out = append(out, `needs = "site"`)
		}
		if c.Report != "" {
			out = append(out, "report = "+dumps(c.Report))
		}
		if c.Required {
			out = append(out, "required = true")
		}
		if c.Timeout != 0 {
			out = append(out, fmt.Sprintf("timeout = %d", c.Timeout))
		}
	}
	if len(r.SeedFiles) > 0 {
		out = append(out, "", "[seed_files]")
		for _, s := range r.SeedFiles {
			out = append(out, dumps(s[0])+" = "+dumps(s[1]))
		}
	}
	if len(r.Errors) > 0 {
		out = append(out, "", "[errors]")
		var files, services []string
		for _, s := range r.Errors {
			if s.IsFile() {
				files = append(files, "{ path = "+dumps(s.File)+", format = "+dumps(s.Format)+" }")
			} else {
				services = append(services, "{ service = "+dumps(s.Service)+", format = "+dumps(s.Format)+" }")
			}
		}
		if len(files) > 0 {
			out = append(out, "files = ["+strings.Join(files, ", ")+"]")
		}
		if len(services) > 0 {
			out = append(out, "services = ["+strings.Join(services, ", ")+"]")
		}
	}
	return strings.Join(out, "\n") + "\n"
}

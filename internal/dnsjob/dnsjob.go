package dnsjob

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/dnsprovider"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/upgrade"
)

// State is the job's state file.
var State = func() string {
	if v := os.Getenv("TINYGUY_DNS_APPLY_STATE"); v != "" {
		return v
	}
	return "/var/lib/tinyguy/dns-apply.json"
}()

const (
	// Unit is the job's transient systemd unit.
	Unit = "tinyguy-dns-apply"
	// OutputTail is how many characters of output the state file keeps.
	OutputTail = 8000
)

func init() {
	cli.Register(cli.Command{Name: "dnsjob", Help: "apply a DNS provider change (install.sh in the background)", Run: Main})
}

// ReadState is the state file (path "" = State) as it is written, its keys in order; an
// empty object when it can't be read.
func ReadState(path string) *pyjson.Ordered {
	if path == "" {
		path = State
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return pyjson.NewOrdered()
	}
	o, ok := decodeOrdered(b)
	if !ok {
		return pyjson.NewOrdered()
	}
	return o
}

// decodeOrdered reads a JSON object keeping its keys' order (a Python dict); the values
// are decoded with json.Number numbers.
func decodeOrdered(b []byte) (*pyjson.Ordered, bool) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, false
	}
	o := pyjson.NewOrdered()
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key, _ := k.(string)
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, false
		}
		o.Set(key, v)
	}
	if _, err := dec.Token(); err != nil {
		return nil, false
	}
	return o, true
}

// WriteState writes the state file (path "" = State), mode 644 (the dashboard reads it),
// in one step.
func WriteState(d *pyjson.Ordered, path string) error {
	if path == "" {
		path = State
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := pyjson.Dumps(d, pyjson.Options{Indent: 1, ASCII: true})
	if err != nil {
		return err
	}
	tmp := strings.TrimSuffix(path, filepath.Ext(path)) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// UnitActive says whether the job's unit is there (systemctl is-active).
var UnitActive = func() bool {
	return exec.Command("systemctl", "is-active", "--quiet", Unit+".service").Run() == nil
}

// Running says whether a job is running: the state says so and its unit is still there (a
// job that died without writing its end doesn't count). active nil is UnitActive.
func Running(path string, active func() bool) bool {
	if active == nil {
		active = UnitActive
	}
	v, _ := ReadState(path).Get("running")
	return pystr.Truthy(v) && active()
}

// Secrets are the credential values to keep out of the output: every value in the
// credentials file (path "": dnsprovider.DNSEnv and the older DigitalOcean file), longest
// first.
func Secrets(path string) []string {
	files := []string{path}
	if path == "" {
		files = []string{dnsprovider.DNSEnv, dnsprovider.LegacyDOEnv}
	}
	set := map[string]bool{}
	for _, f := range files {
		env, err := dnsprovider.ReadEnv(f)
		if err != nil {
			continue
		}
		for _, v := range env {
			if pystr.Len(v) >= 4 {
				set[v] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if li, lj := pystr.Len(out[i]), pystr.Len(out[j]); li != lj {
			return li > lj
		}
		return out[i] < out[j]
	})
	return out
}

// Scrub replaces each value in text with "[hidden]".
func Scrub(text string, values []string) string {
	for _, v := range values {
		text = strings.ReplaceAll(text, v, "[hidden]")
	}
	return text
}

// scanLines splits as Python's text mode reads lines: at "\n", "\r\n" and "\r".
func scanLines(data []byte, atEOF bool) (int, []byte, error) {
	for i, c := range data {
		switch c {
		case '\n':
			return i + 1, data[:i], nil
		case '\r':
			if i+1 < len(data) {
				if data[i+1] == '\n' {
					return i + 2, data[:i], nil
				}
				return i + 1, data[:i], nil
			}
			if atEOF {
				return i + 1, data[:i], nil
			}
			return 0, nil, nil // a "\n" may follow
		}
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func defaultCmd() ([]string, error) {
	fi, err := os.Stat(config.RepoRoot)
	if err != nil {
		return nil, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, fmt.Errorf("no owner for %s", config.RepoRoot)
	}
	owner, err := pwd.ByUID(int(st.Uid))
	if err != nil {
		return nil, err
	}
	return []string{"sudo", "-u", owner.Name, "-H", "bash", "-lc", "cd " + config.RepoRoot + " && ./install.sh"}, nil
}

// Run runs install.sh as the machine account (the owner of the checkout), keeping the
// state file up to date as it goes. state "": State; cmd nil: install.sh; hidden nil: the
// credentials file's values.
func Run(state string, cmd []string, hidden []string) *pyjson.Ordered {
	if hidden == nil {
		hidden = Secrets("")
	}
	st := pyjson.NewOrdered("running", true, "started", time.Now().Unix(), "finished", 0, "error", "", "output", "")
	WriteState(st, state)
	var lines []string
	tail := func() string { return pystr.Tail(strings.Join(lines, "\n"), OutputTail) }
	rc := -1
	err := func() error {
		if cmd == nil {
			var err error
			if cmd, err = defaultCmd(); err != nil {
				return err
			}
		}
		c := exec.Command(cmd[0], cmd[1:]...)
		pr, pw := io.Pipe()
		c.Stdout, c.Stderr = pw, pw
		if err := c.Start(); err != nil {
			pw.Close()
			return err
		}
		waited := make(chan error, 1)
		go func() {
			waited <- c.Wait()
			pw.Close()
		}()
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
		sc.Split(scanLines)
		var last time.Time
		for sc.Scan() {
			line := strings.ToValidUTF8(sc.Text(), "�")
			lines = append(lines, Scrub(upgrade.StripANSI(line), hidden))
			if time.Since(last) > 2*time.Second {
				st.Set("output", tail())
				WriteState(st, state)
				last = time.Now()
			}
		}
		io.Copy(io.Discard, pr)
		<-waited
		rc = c.ProcessState.ExitCode()
		// Killed by a signal: Popen's returncode is minus the signal's number.
		if ws, ok := c.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			rc = -int(ws.Signal())
		}
		return nil
	}()
	if err != nil {
		rc = -1
		lines = append(lines, fmt.Sprintf("couldn't run install.sh: %s", err))
	}
	st.Set("running", false)
	st.Set("finished", time.Now().Unix())
	st.Set("output", tail())
	if rc == 0 {
		st.Set("error", "")
	} else {
		st.Set("error", fmt.Sprintf("install.sh reported a problem (exit %d); the output's NOT OK lines say what", rc))
	}
	WriteState(st, state)
	return st
}

// Main is `tinyguy dnsjob run|status`.
func Main(args []string, stdout, stderr io.Writer) int {
	fs := cli.NewFlags("dnsjob", stderr)
	pos, err := cli.Parse(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) == 0 {
		fmt.Fprintln(stderr, "tinyguy-dnsjob: error: the following arguments are required: what")
		return 2
	}
	if len(pos) > 1 {
		fmt.Fprintf(stderr, "tinyguy-dnsjob: error: unrecognized arguments: %s\n", strings.Join(pos[1:], " "))
		return 2
	}
	if !cli.Choice(stderr, "tinyguy-dnsjob", "what", pos[0], "run", "status") {
		return 2
	}
	if pos[0] == "status" {
		b, _ := pyjson.Dumps(ReadState(""), pyjson.Options{Indent: 1, ASCII: true})
		fmt.Fprintln(stdout, string(b))
		return 0
	}
	if os.Geteuid() != 0 {
		fmt.Fprintln(stderr, "dnsjob run is for root (the account helper starts it)")
		return 2
	}
	if v, _ := Run("", nil, nil).Get("error"); pystr.Truthy(v) {
		return 1
	}
	return 0
}

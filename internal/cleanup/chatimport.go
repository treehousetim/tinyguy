package cleanup

// Importing a project's Claude Code conversations from another machine, as the person: a
// gzipped tar of one folder of ~/.claude/projects is unpacked into the folder Claude Code
// keeps the copy's conversations in, and the folder paths in them are changed to the
// copy's, so `claude --resume` in the copy lists them.

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/person"
)

// The largest import: files in the archive, and all their bytes unpacked.
const (
	ChatMaxFiles = 50000
	ChatMaxBytes = 4 << 30
)

// ChatImportResult is {ok, error (why nothing was imported), sessions (conversations
// imported), files, folder (where Claude Code keeps them), conversations (each one's id,
// title and time), notes}.
type ChatImportResult struct {
	OK            bool               `json:"ok"`
	Error         string             `json:"error"`
	Sessions      int                `json:"sessions"`
	Files         int                `json:"files"`
	Folder        string             `json:"folder"`
	Conversations []ChatConversation `json:"conversations"`
	Notes         []string           `json:"notes"`
}

// ChatConversation is one imported conversation: its id (what `claude --resume` takes), its
// title (the name it was given, else its first message) and when it was last written (Unix
// time, on the computer it came from).
type ChatConversation struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Modified int64  `json:"modified"`
}

// UChatImport unpacks the archive (a gzipped tar with one folder in it: the folder of
// ~/.claude/projects the conversations were kept in) as the conversations of the copy name
// in home. Nothing already there is replaced: when a conversation of the same name is
// there, nothing is imported.
func UChatImport(home, name, archive string) (ChatImportResult, error) {
	res := ChatImportResult{Notes: []string{}, Conversations: []ChatConversation{}}
	if !config.NameRE.MatchString(name) {
		res.Error = fmt.Sprintf("%q isn't a name", name)
		return res, nil
	}
	dst := filepath.Join(home, "projects", name)
	if fi, err := os.Lstat(dst); err != nil || !fi.IsDir() {
		res.Error = "you have no ~/projects/" + name
		return res, nil
	}
	root := filepath.Join(home, ".claude", "projects")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return res, err
	}
	stage, err := os.MkdirTemp(root, ".import-")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(stage)

	mtimes := map[string]time.Time{}
	skipped, err := unpackChat(archive, stage, &res, mtimes)
	if err != nil {
		res.Error = err.Error()
		return res, nil
	}
	if skipped > 0 {
		res.Notes = append(res.Notes, fmt.Sprintf("%d entries that aren't files or folders were left out", skipped))
	}
	sessions := 0
	entries, err := os.ReadDir(stage)
	if err != nil {
		return res, err
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
			sessions++
		}
	}
	if sessions == 0 {
		res.Error = "the archive has no conversations (*.jsonl files)"
		return res, nil
	}
	target := filepath.Join(root, claudeFolder(dst))
	var clash []string
	for _, e := range entries {
		if _, err := os.Lstat(filepath.Join(target, e.Name())); err == nil {
			clash = append(clash, e.Name())
		}
	}
	if len(clash) > 0 {
		sort.Strings(clash)
		if len(clash) > 5 {
			clash = append(clash[:5], fmt.Sprintf("and %d more", len(clash)-5))
		}
		res.Error = "already there, and left as they are: " + strings.Join(clash, ", ")
		return res, nil
	}
	changed, err := rewriteCwd(stage, dst)
	if err != nil {
		return res, err
	}
	for rest, t := range mtimes { // the rewrite made them new: keep when each was last written
		if !t.IsZero() {
			os.Chtimes(filepath.Join(stage, filepath.FromSlash(rest)), t, t)
		}
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
			c := ChatConversation{ID: strings.TrimSuffix(e.Name(), ".jsonl"), Title: chatTitle(filepath.Join(stage, e.Name()))}
			if fi, err := os.Stat(filepath.Join(stage, e.Name())); err == nil {
				c.Modified = fi.ModTime().Unix()
			}
			res.Conversations = append(res.Conversations, c)
		}
	}
	sort.Slice(res.Conversations, func(i, j int) bool { return res.Conversations[i].Modified > res.Conversations[j].Modified })
	if changed == 0 {
		res.Notes = append(res.Notes, "no folder paths were found in the conversations to change")
	}
	if err := os.MkdirAll(target, 0o700); err != nil {
		return res, err
	}
	for _, e := range entries {
		if err := os.Rename(filepath.Join(stage, e.Name()), filepath.Join(target, e.Name())); err != nil {
			return res, err
		}
	}
	res.OK, res.Sessions, res.Folder = true, sessions, target
	return res, nil
}

// unpackChat writes the archive's files and folders under dir, with the archive's one
// top folder taken off; it counts what it wrote in res and returns how many entries of
// another kind (links, devices) it left out.
func unpackChat(archive, dir string, res *ChatImportResult, mtimes map[string]time.Time) (int, error) {
	f, err := os.Open(archive)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(bufio.NewReader(f))
	if err != nil {
		return 0, errors.New("the upload isn't a gzipped tar (tar czf)")
	}
	tr := tar.NewReader(zr)
	top, skipped := "", 0
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, errors.New("the upload isn't a readable tar archive")
		}
		raw := strings.TrimPrefix(h.Name, "./")
		for _, part := range strings.Split(raw, "/") {
			if part == ".." {
				return 0, fmt.Errorf("the archive has a path that leaves its folder: %q", h.Name)
			}
		}
		clean := path.Clean(raw)
		if clean == "." {
			continue
		}
		if path.IsAbs(clean) {
			return 0, fmt.Errorf("the archive has a path that leaves its folder: %q", h.Name)
		}
		first, rest, _ := strings.Cut(clean, "/")
		if top == "" {
			top = first
		} else if first != top {
			return 0, errors.New("the archive holds more than one folder: send the one folder of ~/.claude/projects")
		}
		if rest == "" { // the top folder itself
			continue
		}
		if strings.HasPrefix(path.Base(rest), "._") { // macOS's tar adds these beside each file
			continue
		}
		out := filepath.Join(dir, filepath.FromSlash(rest))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(out, 0o700); err != nil {
				return 0, err
			}
		case tar.TypeReg:
			res.Files++
			total += h.Size
			if res.Files > ChatMaxFiles || total > ChatMaxBytes || h.Size < 0 {
				return 0, errors.New("the archive is larger than an import takes")
			}
			if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
				return 0, err
			}
			w, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return 0, fmt.Errorf("the archive has %q twice or under a file", rest)
			}
			_, cerr := io.Copy(w, io.LimitReader(tr, h.Size))
			if err := w.Close(); cerr == nil {
				cerr = err
			}
			if cerr != nil {
				return 0, cerr
			}
			mtimes[rest] = h.ModTime
		default:
			skipped++
		}
	}
	if top == "" {
		return 0, errors.New("the archive is empty")
	}
	return skipped, nil
}

// chatTitle is a conversation's name: the last one given with /rename, else its first
// message (cut to 80 characters); "" when there is neither.
func chatTitle(p string) string {
	var named, first string
	n := 0
	eachLine(p, func(line []byte) error {
		n++
		if n > 5000 {
			return io.EOF
		}
		isTitle := bytes.Contains(line, []byte(`"custom-title"`))
		if !isTitle && (first != "" || !bytes.Contains(line, []byte(`"type":"user"`))) {
			return nil
		}
		var d struct {
			Type    string `json:"type"`
			Title   string `json:"customTitle"`
			IsMeta  bool   `json:"isMeta"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &d) != nil {
			return nil
		}
		switch {
		case d.Type == "custom-title" && strings.TrimSpace(d.Title) != "":
			named = d.Title
		case d.Type == "user" && !d.IsMeta && first == "":
			first = firstText(d.Message.Content)
		}
		return nil
	})
	t := strings.Join(strings.Fields(named), " ")
	if t == "" {
		t = strings.Join(strings.Fields(first), " ")
	}
	if r := []rune(t); len(r) > 80 {
		t = string(r[:80])
	}
	return t
}

// firstText is the text of a user message's content (a string, or a list with text parts);
// "" for what isn't a person's words (a tool's result, a command's wrapper).
func firstText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if strings.HasPrefix(strings.TrimSpace(s), "<") {
			return ""
		}
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		for _, p := range parts {
			if p.Type == "text" && !strings.HasPrefix(strings.TrimSpace(p.Text), "<") {
				return p.Text
			}
		}
	}
	return ""
}

var cwdKey = []byte(`"cwd":"`)

// jsonString is s as the inside of a JSON string, the way Claude Code writes it.
func jsonString(s string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	out := bytes.TrimSpace(b.Bytes())
	return out[1 : len(out)-1]
}

// cwdIn is the "cwd" value of a conversation line, still escaped as JSON ("" when there
// is none).
func cwdIn(line []byte) []byte {
	i := bytes.Index(line, cwdKey)
	if i < 0 {
		return nil
	}
	s := line[i+len(cwdKey):]
	for j := 0; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case '"':
			return s[:j]
		}
	}
	return nil
}

// rewriteCwd changes the folder paths in the conversation files under dir: the shortest
// "cwd" in them is the project's folder on the machine they came from, and each "cwd" that
// is that folder or inside it becomes the same under to. It returns how many files it
// changed.
func rewriteCwd(dir, to string) (int, error) {
	var files []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".jsonl") {
			files = append(files, p)
		}
		return err
	})
	if err != nil {
		return 0, err
	}
	var from []byte
	for _, p := range files {
		err := eachLine(p, func(line []byte) error {
			if c := cwdIn(line); c != nil && (from == nil || len(c) < len(from)) {
				from = append(from[:0], c...)
			}
			return nil
		})
		if err != nil {
			return 0, err
		}
	}
	if len(from) == 0 {
		return 0, nil
	}
	old := append(append([]byte{}, cwdKey...), from...)
	repl := append(append([]byte{}, cwdKey...), jsonString(to)...)
	changed := 0
	for _, p := range files {
		tmp := p + ".tmp"
		w, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return changed, err
		}
		bw := bufio.NewWriter(w)
		did := false
		err = eachLine(p, func(line []byte) error {
			out := replaceCwd(line, old, repl)
			if !bytes.Equal(out, line) {
				did = true
			}
			_, err := bw.Write(out)
			return err
		})
		if err == nil {
			err = bw.Flush()
		}
		if cerr := w.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(tmp)
			return changed, err
		}
		if !did {
			os.Remove(tmp)
			continue
		}
		if err := os.Rename(tmp, p); err != nil {
			return changed, err
		}
		changed++
	}
	return changed, nil
}

// replaceCwd is line with each `"cwd":"<from>` that ends there or continues in a folder of
// it as repl.
func replaceCwd(line, old, repl []byte) []byte {
	if !bytes.Contains(line, old) {
		return line
	}
	var out bytes.Buffer
	rest := line
	for {
		i := bytes.Index(rest, old)
		if i < 0 {
			out.Write(rest)
			return out.Bytes()
		}
		after := rest[i+len(old):]
		if len(after) > 0 && (after[0] == '"' || after[0] == '/') {
			out.Write(rest[:i])
			out.Write(repl)
		} else {
			out.Write(rest[:i+len(old)])
		}
		rest = after
	}
}

// eachLine calls fn with each line of the file, its newline kept (lines can be many
// megabytes: a tool's whole output is one).
func eachLine(p string, fn func([]byte) error) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			if ferr := fn(line); ferr != nil {
				return ferr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func init() {
	person.Register("cleanup.u_chat_import", func(a []json.RawMessage) (any, error) {
		var home, name, archive string
		if err := person.Args(a, &home, &name, &archive); err != nil {
			return nil, err
		}
		return UChatImport(home, name, archive)
	})
}

var sessionIDRE = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)

// ResumeResult is {ok, error}.
type ResumeResult struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

// UResumeSet, as the person, makes the next start of the copy's Claude resume the
// conversation id (once): ~/.config/tinyguy/resume/<name> holds the id, which bin/claude-shell
// reads and removes. The conversation has to be one Claude Code keeps for the copy's folder.
func UResumeSet(home, name, id string) (ResumeResult, error) {
	var res ResumeResult
	switch {
	case !config.NameRE.MatchString(name):
		res.Error = fmt.Sprintf("%q isn't a name", name)
	case !sessionIDRE.MatchString(id):
		res.Error = "that isn't a conversation id"
	default:
		file := filepath.Join(home, ".claude", "projects", claudeFolder(filepath.Join(home, "projects", name)), id+".jsonl")
		if fi, err := os.Lstat(file); err != nil || !fi.Mode().IsRegular() {
			res.Error = "the copy has no conversation " + id + " (import it first)"
			return res, nil
		}
		dir := filepath.Join(home, ".config", "tinyguy", "resume")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return res, err
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(id+"\n"), 0o600); err != nil {
			return res, err
		}
		res.OK = true
	}
	return res, nil
}

func init() {
	person.Register("cleanup.u_resume_set", func(a []json.RawMessage) (any, error) {
		var home, name, id string
		if err := person.Args(a, &home, &name, &id); err != nil {
			return nil, err
		}
		return UResumeSet(home, name, id)
	})
}

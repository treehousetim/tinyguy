package person

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// The person-side functions every part of the helper uses (provision.py's u_kinds,
// u_read_json, u_read_text, u_write, u_unlink, u_relink, u_read_files). Paths are strings
// (JSON). Each has a typed wrapper below that runs it as a person through RunAs.

func init() {
	Register("provision.u_kinds", func(a []json.RawMessage) (any, error) {
		var paths []string
		if err := Args(a, &paths); err != nil {
			return nil, err
		}
		return UKinds(paths), nil
	})
	Register("provision.u_read_json", func(a []json.RawMessage) (any, error) {
		var path string
		if err := Args(a, &path); err != nil {
			return nil, err
		}
		return UReadJSON(path)
	})
	Register("provision.u_read_text", func(a []json.RawMessage) (any, error) {
		var path string
		if err := Args(a, &path); err != nil {
			return nil, err
		}
		if s, ok, err := UReadText(path); err != nil || ok {
			return s, err
		}
		return nil, nil
	})
	Register("provision.u_write", func(a []json.RawMessage) (any, error) {
		var path, data string
		mode, dirMode := 0o600, 0o700
		if err := Args(a, &path, &data, &mode, &dirMode); err != nil {
			return nil, err
		}
		return nil, UWrite(path, data, os.FileMode(mode), os.FileMode(dirMode))
	})
	Register("provision.u_unlink", func(a []json.RawMessage) (any, error) {
		var path string
		if err := Args(a, &path); err != nil {
			return nil, err
		}
		return nil, UUnlink(path)
	})
	Register("provision.u_relink", func(a []json.RawMessage) (any, error) {
		var d string
		var want map[string]string
		var prefix json.RawMessage
		if err := Args(a, &d, &want, &prefix); err != nil {
			return nil, err
		}
		var prefixes []string
		var one string
		if json.Unmarshal(prefix, &one) == nil {
			prefixes = []string{one}
		} else if err := json.Unmarshal(prefix, &prefixes); err != nil {
			return nil, err
		}
		return nil, URelink(d, want, prefixes)
	})
	Register("provision.u_read_files", func(a []json.RawMessage) (any, error) {
		var d, pattern string
		if err := Args(a, &d, &pattern); err != nil {
			return nil, err
		}
		return UReadFiles(d, pattern), nil
	})
}

// UKinds is each path's kind: "dir", "file", "other" or "" (missing), following links.
func UKinds(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		st, err := os.Stat(p)
		switch {
		case err != nil:
			out = append(out, "")
		case st.IsDir():
			out = append(out, "dir")
		case st.Mode().IsRegular():
			out = append(out, "file")
		default:
			out = append(out, "other")
		}
	}
	return out
}

// UReadJSON is a JSON file's value, or nil when it can't be read or isn't JSON. A file
// larger than MaxRead bytes is an error.
func UReadJSON(path string) (any, error) {
	b, err := readLimited(path, MaxRead)
	if err != nil {
		var big tooLarge
		if errors.As(err, &big) {
			return nil, err
		}
		return nil, nil
	}
	var v any
	if json.Unmarshal(b, &v) != nil {
		return nil, nil
	}
	return v, nil
}

// UReadText is a file's text; ok false when it can't be read. Bytes that aren't UTF-8 are
// an error (Python's read_text raises on them, and u_read_text fails), and so is a file
// larger than MaxRead bytes.
func UReadText(path string) (text string, ok bool, err error) {
	b, rerr := readLimited(path, MaxRead)
	if rerr != nil {
		var big tooLarge
		if errors.As(rerr, &big) {
			return "", false, rerr
		}
		return "", false, nil
	}
	if !utf8.Valid(b) {
		return "", false, decodeError{path}
	}
	return string(b), true, nil
}

type decodeError struct{ path string }

func (e decodeError) Error() string    { return e.path + ": not UTF-8 text" }
func (e decodeError) TypeName() string { return "UnicodeDecodeError" }

// UWrite writes a file atomically (a temporary file beside it, then rename), making the
// missing folders above it (the last with dirMode).
func UWrite(path, data string, mode, dirMode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(filepath.Dir(dir), 0o777); err != nil {
		return err
	}
	if err := os.Mkdir(dir, dirMode); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.WriteString(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, mode)
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// UUnlink removes a file; a missing one is fine.
func UUnlink(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// URelink makes folder d hold exactly the links in want ({name: target}) among its links
// whose target starts with one of prefixes: others with it are removed, real files are
// left.
func URelink(d string, want map[string]string, prefixes []string) error {
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	has := func(target string) bool {
		for _, p := range prefixes {
			if strings.HasPrefix(target, p) {
				return true
			}
		}
		return false
	}
	entries, err := os.ReadDir(d)
	if err != nil {
		return err
	}
	for _, e := range entries {
		f := filepath.Join(d, e.Name())
		if e.Type()&fs.ModeSymlink == 0 {
			continue
		}
		target, err := os.Readlink(f)
		if err != nil {
			continue
		}
		if w, ok := want[e.Name()]; has(target) && (!ok || w != target) {
			if err := os.Remove(f); err != nil {
				return err
			}
		}
	}
	names := make([]string, 0, len(want))
	for n := range want {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		target := want[name]
		if strings.Contains(name, "/") || name == "" || name == "." || name == ".." {
			continue
		}
		link := filepath.Join(d, name)
		if st, err := os.Lstat(link); err == nil {
			if st.Mode()&fs.ModeSymlink != 0 {
				if cur, _ := os.Readlink(link); cur == target {
					continue
				}
			} else {
				continue // a file of theirs: left alone
			}
		}
		if err := UUnlink(link); err != nil {
			return err
		}
		if err := os.Symlink(target, link); err != nil {
			return err
		}
	}
	return nil
}

// UReadFiles is the regular files (not links) in folder d matching pattern: [name, text,
// mtime] each, the text at most 10,000 characters (bytes that aren't UTF-8 replaced).
func UReadFiles(d, pattern string) [][]any {
	out := [][]any{}
	st, err := os.Stat(d)
	if err != nil || !st.IsDir() {
		return out
	}
	matches, _ := filepath.Glob(filepath.Join(d, pattern))
	sort.Strings(matches)
	for _, f := range matches {
		lst, err := os.Lstat(f)
		if err != nil || !lst.Mode().IsRegular() {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		text := strings.ToValidUTF8(string(b), "�")
		if r := []rune(text); len(r) > 10_000 {
			text = string(r[:10_000])
		}
		out = append(out, []any{filepath.Base(f), text, lst.ModTime().Unix()})
	}
	return out
}

// Kinds runs UKinds as the person.
func Kinds(unix string, paths []string, timeout time.Duration) ([]string, error) {
	return Call[[]string](unix, "provision.u_kinds", timeout, paths)
}

// ReadText runs UReadText as the person: the text, or ok false.
func ReadText(unix, path string) (text string, ok bool, err error) {
	v, err := Call[*string](unix, "provision.u_read_text", 0, path)
	if err != nil || v == nil {
		return "", false, err
	}
	return *v, true, nil
}

// ReadJSON runs UReadJSON as the person, decoding the value into out; ok false when the
// file can't be read or isn't JSON.
func ReadJSON(unix, path string, out any) (ok bool, err error) {
	raw, err := RunAs(unix, "provision.u_read_json", []any{path}, 0)
	if err != nil {
		return false, err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

// Write runs UWrite as the person.
func Write(unix, path, data string, mode, dirMode os.FileMode) error {
	_, err := RunAs(unix, "provision.u_write", []any{path, data, int(mode), int(dirMode)}, 0)
	return err
}

// Unlink runs UUnlink as the person.
func Unlink(unix, path string) error {
	_, err := RunAs(unix, "provision.u_unlink", []any{path}, 0)
	return err
}

// Relink runs URelink as the person.
func Relink(unix, d string, want map[string]string, prefixes []string) error {
	_, err := RunAs(unix, "provision.u_relink", []any{d, want, prefixes}, 0)
	return err
}

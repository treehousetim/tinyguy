package sshkeys

// SSH for people, with keys only: the keys each person adds on Settings → Personal → SSH
// keys, the machine-wide switch on Settings → Machine, and the sshd drop-in that lets
// people in.
//
// Who may log in over SSH:
//   - the machine account and root, always, with their own ~/.ssh/authorized_keys
//     (setup/base.sh's 20-hardening-extra.conf: AllowUsers <admin> root; this package never
//     changes it);
//   - while an admin has turned "SSH for people" on: each active person with at least one key.
//
// Files (each written only by the account helper, as root):
//
//	KeysDir/<account>   /etc/tinyguy/ssh/<account>: that person's keys, root:root 644, in a
//	                    folder root:root 755. One key a line, each after a "# added <epoch>"
//	                    line. sshd reads this file for them, and never their own
//	                    ~/.ssh/authorized_keys, so the dashboard is the only way a key gets in,
//	                    and removing a key (or revoking the person) takes it out.
//	SettingsFile        /var/lib/tinyguy/ssh.json (root, 644): {"people": bool, changed_by,
//	                    changed_at}. No file is off. It isn't config.toml, so turning SSH for
//	                    people on never gives config.toml a key the release before doesn't know.
//	PeopleConf          /etc/ssh/sshd_config.d/30-tinyguy-people.conf: written while someone is
//	                    let in, deleted when nobody is. setup/base.sh doesn't write it. It names
//	                    the people twice: AllowUsers (sshd adds every AllowUsers line together,
//	                    so the base file's admin and root stay listed), and a Match block for
//	                    them alone that sets their key file and refuses every login method but
//	                    a key. The machine account and root don't match it, so their settings
//	                    are the ones they had.
//
// Key rules (Parse): one line, "<type> <base64> [comment]", nothing in front of the type (no
// options such as command= or from=). The types are the plain key types sshd accepts on this
// machine (setup/files/ssh/05-no-rsa.conf, PubkeyAcceptedAlgorithms, without certificates):
// ssh-ed25519, ecdsa-sha2-nistp256 / 384 / 521, sk-ssh-ed25519@openssh.com and
// sk-ecdsa-sha2-nistp256@openssh.com. RSA and DSA are refused (the machine retired its RSA
// host key; 05-no-rsa.conf). The base64 must decode to a well-formed key of the type the line
// names. A key is the same key whatever its comment: the SHA-256 fingerprint of its key data
// decides.

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

var (
	// KeysDir is the folder of everyone's key files.
	KeysDir = env("TINYGUY_SSH_KEYS", "/etc/tinyguy/ssh")
	// SettingsFile is the switch (ssh.json).
	SettingsFile = env("TINYGUY_SSH", "/var/lib/tinyguy/ssh.json")
	// PeopleConf is sshd's drop-in for the people let in.
	PeopleConf = env("TINYGUY_SSH_PEOPLE_CONF", "/etc/ssh/sshd_config.d/30-tinyguy-people.conf")
)

const (
	MaxKeys    = 20   // a person's keys
	MaxInput   = 8192 // the pasted text
	MaxComment = 100
)

// KeyType is a plain key type: its curve (ecdsa) and whether it is a security key's (sk-).
type KeyType struct {
	Curve string
	SK    bool
}

// Types are the key types this machine accepts.
var Types = map[string]KeyType{
	"ssh-ed25519":                        {"", false},
	"ecdsa-sha2-nistp256":                {"nistp256", false},
	"ecdsa-sha2-nistp384":                {"nistp384", false},
	"ecdsa-sha2-nistp521":                {"nistp521", false},
	"sk-ssh-ed25519@openssh.com":         {"", true},
	"sk-ecdsa-sha2-nistp256@openssh.com": {"nistp256", true},
}

// TypeOrder is Types's keys in the Python's order (tests go through every type).
var TypeOrder = []string{"ssh-ed25519", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521",
	"sk-ssh-ed25519@openssh.com", "sk-ecdsa-sha2-nistp256@openssh.com"}

// PointSize is an uncompressed EC point's size (0x04, X, Y) on each curve.
var PointSize = map[string]int{"nistp256": 65, "nistp384": 97, "nistp521": 133}

// Options are the options an authorized_keys line can start with (sshd(8), AUTHORIZED_KEYS
// FILE FORMAT).
var Options = map[string]bool{"agent-forwarding": true, "cert-authority": true, "command": true,
	"environment": true, "expiry-time": true, "from": true, "no-agent-forwarding": true,
	"no-port-forwarding": true, "no-pty": true, "no-user-rc": true, "no-x11-forwarding": true,
	"no-touch-required": true, "permitlisten": true, "permitopen": true, "port-forwarding": true,
	"principals": true, "pty": true, "restrict": true, "tunnel": true, "user-rc": true,
	"verify-required": true, "x11-forwarding": true}

var optionRE = regexp.MustCompile(`^([A-Za-z-]+)(=|,|$)`)

// KeyError is a pasted text that isn't a key this machine accepts; the message says what
// to paste (the Python's KeyError_, a ValueError).
type KeyError struct{ Msg string }

func (e *KeyError) Error() string { return e.Msg }

// How is what to paste.
const How = "Paste one public key: the contents of the file that ends in .pub, one line that starts with ssh-ed25519, ecdsa-sha2- or sk-."

// Key is one public key.
type Key struct {
	Type    string
	Data    string // the base64 key data, as sshd reads it
	Comment string
	Added   int64
}

// Fingerprint is ssh-keygen -l's SHA256 fingerprint.
func (k Key) Fingerprint() string { return Fingerprint(k.Data) }

// ID is the fingerprint without "SHA256:": the key's id on the page and in requests.
func (k Key) ID() string {
	_, id, _ := strings.Cut(k.Fingerprint(), ":")
	return id
}

// Line is the key's authorized_keys line.
func (k Key) Line() string {
	if k.Comment != "" {
		return k.Type + " " + k.Data + " " + k.Comment
	}
	return k.Type + " " + k.Data
}

// PublicKey is a key as the page shows it.
type PublicKey struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	Comment     string `json:"comment"`
	Fingerprint string `json:"fingerprint"`
	Added       int64  `json:"added"`
}

// Public is the key as the page shows it.
func (k Key) Public() PublicKey {
	return PublicKey{ID: k.ID(), Type: k.Type, Comment: k.Comment, Fingerprint: k.Fingerprint(), Added: k.Added}
}

// Fingerprint is ssh-keygen -l's SHA256 fingerprint of a key's base64 data.
func Fingerprint(data string) string {
	raw, _ := base64.StdEncoding.DecodeString(data)
	digest := sha256.Sum256(raw)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(digest[:])
}

// CleanComment is a key's comment: printable characters, runs of spaces made one, at most
// MaxComment.
func CleanComment(text string) string {
	var b strings.Builder
	for _, r := range text {
		if pystr.IsPrintable(r) && !(r >= 0xD800 && r <= 0xDFFF) {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	return pystr.Strip(pystr.Head(strings.Join(pystr.Split(b.String()), " "), MaxComment))
}

var errShort = errors.New("short")

// wireStrings is the SSH wire format's strings (a 4-byte length, then that many bytes), all
// of the blob.
func wireStrings(blob []byte) ([][]byte, error) {
	var out [][]byte
	i := 0
	for i < len(blob) {
		if i+4 > len(blob) {
			return nil, errShort
		}
		n := binary.BigEndian.Uint32(blob[i : i+4])
		i += 4
		if uint64(n) > uint64(len(blob)-i) {
			return nil, errShort
		}
		out = append(out, blob[i:i+int(n)])
		i += int(n)
	}
	return out, nil
}

// checkBlob: the key data is a well-formed key of ktype; else an error.
func checkBlob(ktype string, blob []byte) error {
	parts, err := wireStrings(blob)
	if err != nil {
		return err
	}
	t := Types[ktype]
	if len(parts) == 0 || string(parts[0]) != ktype {
		return errors.New("its data is of another type")
	}
	want := 2
	if t.Curve != "" {
		want++
	}
	if t.SK {
		want++
	}
	if len(parts) != want {
		return errors.New("wrong number of fields")
	}
	if t.Curve != "" {
		if string(parts[1]) != t.Curve || len(parts[2]) != PointSize[t.Curve] || parts[2][0] != 4 {
			return errors.New("bad point")
		}
	} else if len(parts[1]) != 32 {
		return errors.New("bad ed25519 key")
	}
	if t.SK {
		app := parts[len(parts)-1]
		if len(app) < 1 || len(app) > 256 {
			return errors.New("bad application")
		}
		for _, c := range app {
			if !(c > 0x20 && c < 0x7f) {
				return errors.New("bad application")
			}
		}
	}
	return nil
}

var b64RE = regexp.MustCompile(`^[A-Za-z0-9+/]*={0,2}$`)

// b64decode is Python's base64.b64decode(data, validate=True): only the alphabet and up to
// two "=" at the end, and the padding right.
func b64decode(data string) ([]byte, error) {
	if !b64RE.MatchString(data) {
		return nil, errors.New("Non-base64 digit found")
	}
	return base64.StdEncoding.DecodeString(data)
}

// splitN3 is Python's s.split(None, 2) of a stripped text.
func splitN3(s string) []string {
	var out []string
	for len(out) < 2 {
		s = pystr.LStrip(s)
		if s == "" {
			return out
		}
		i := strings.IndexFunc(s, pystr.IsSpace)
		if i < 0 {
			return append(out, s)
		}
		out = append(out, s[:i])
		s = s[i:]
	}
	if s = pystr.LStrip(s); s != "" {
		out = append(out, s)
	}
	return out
}

// Parse is the key in a pasted text, or a *KeyError with what was wrong and what to paste
// instead.
func Parse(text string, added int64) (Key, error) {
	refuse := func(msg string) (Key, error) { return Key{}, &KeyError{msg} }
	if pystr.Len(text) > MaxInput {
		return refuse("That is too long for a public key. " + How)
	}
	s := pystr.Strip(text)
	if s == "" {
		return refuse(How)
	}
	if strings.Contains(s, "PRIVATE KEY") || strings.HasPrefix(s, "-----BEGIN") || strings.Contains(s, "PuTTY-User-Key-File") {
		return refuse("That is a private key. It must stay on your device, and it was shown here, so " +
			"don't use it: make a new key (Make a key, below) and paste its public key, the file " +
			"that ends in .pub.")
	}
	if strings.HasPrefix(s, "---- BEGIN SSH2 PUBLIC KEY") {
		return refuse("That is a public key in PuTTY's format. In PuTTYgen, copy the text in the box \"Public key " +
			"for pasting into OpenSSH authorized_keys file\" instead: one line that starts with " +
			"ssh-ed25519.")
	}
	n := 0
	for _, x := range pystr.SplitLines(s, false) {
		if pystr.Strip(x) != "" {
			n++
		}
	}
	if n > 1 {
		return refuse("That is more than one line. Paste one key at a time: one line from the .pub file, " +
			"starting with its type (ssh-ed25519 …). If the line was split when you copied it, " +
			"copy it again from the file.")
	}
	words := splitN3(s)
	first := words[0]
	if _, ok := Types[first]; ok {
		if len(words) < 2 {
			return refuse("That is only the key's type, without the key. " + How)
		}
		data, comment := words[1], ""
		if len(words) > 2 {
			comment = words[2]
		}
		blob, err := b64decode(data)
		if err == nil {
			err = checkBlob(first, blob)
		}
		if err != nil {
			return refuse("That key is incomplete or was changed. Copy the whole line from the .pub file " +
				"again.")
		}
		return Key{first, base64.StdEncoding.EncodeToString(blob), CleanComment(comment), added}, nil
	}
	if first == "ssh-rsa" || first == "rsa-sha2-256" || first == "rsa-sha2-512" || strings.HasPrefix(first, "ssh-rsa-cert") {
		return refuse("RSA keys aren't accepted on this machine. Make an Ed25519 key (Make a key, below) " +
			"and paste its .pub file.")
	}
	if first == "ssh-dss" || strings.HasPrefix(first, "ssh-dss-cert") {
		return refuse("DSA keys aren't accepted on this machine. Make an Ed25519 key (Make a key, below) " +
			"and paste its .pub file.")
	}
	if strings.Contains(first, "-cert-v01@openssh.com") {
		return refuse("That is an SSH certificate. Paste the public key itself: the .pub file without " +
			"-cert in its name.")
	}
	if m := optionRE.FindStringSubmatch(first); m != nil && Options[strings.ToLower(m[1])] {
		return refuse("Paste the key alone, starting with its type (ssh-ed25519 …). Options in front of " +
			"the key, such as command= or from=, aren't accepted.")
	}
	return refuse("That isn't an SSH public key. " + How)
}

// ParseAny is Parse of a request's value: anything but a string is refused with How.
func ParseAny(v any, added int64) (Key, error) {
	s, ok := v.(string)
	if !ok {
		return Key{}, &KeyError{How}
	}
	return Parse(s, added)
}

// ---------------------------------------------------------------- a person's key file

const header = "# SSH keys for %[1]s: written by Tiny Guy's account helper from Settings → Personal → SSH keys.\n" +
	"# sshd reads this file for %[1]s (30-tinyguy-people.conf). Changes made here are overwritten.\n"

var addedRE = regexp.MustCompile(`^#\s*added\s+(\d{1,12})\s*$`)

func dirOr(base string) string {
	if base == "" {
		return KeysDir
	}
	return base
}

// KeysFile is a person's key file (base "" = KeysDir).
func KeysFile(account, base string) string { return filepath.Join(dirOr(base), account) }

// missing is Python's FileNotFoundError or NotADirectoryError.
func missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// ReadKeys is a person's keys, in the order added; none when they have none. A line that
// isn't a key this machine accepts is skipped.
func ReadKeys(account, base string) ([]Key, error) {
	b, err := os.ReadFile(KeysFile(account, base))
	if err != nil {
		if missing(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Key
	var added int64
	for _, raw := range pystr.SplitLines(string(b), false) {
		line := pystr.Strip(raw)
		if m := addedRE.FindStringSubmatch(line); m != nil {
			added, _ = strconv.ParseInt(m[1], 10, 64)
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, err := Parse(line, added); err == nil {
			out = append(out, k)
		}
		added = 0
	}
	return out, nil
}

// RenderKeys is a person's key file's text.
func RenderKeys(account string, keys []Key) string {
	var b strings.Builder
	fmt.Fprintf(&b, header, account)
	for _, k := range keys {
		fmt.Fprintf(&b, "# added %d\n%s\n", k.Added, k.Line())
	}
	return b.String()
}

// replace writes path in one step (a temporary file beside it, renamed), root's when run as
// root.
func replace(path, text string, mode os.FileMode) error {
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

// PrepareDir makes the keys folder root:root 755 (sshd refuses a key file in a folder others
// can write).
func PrepareDir(base string) (string, error) {
	d := dirOr(base)
	if err := os.MkdirAll(d, 0o777); err != nil {
		return d, err
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(d, 0, 0); err != nil {
			return d, err
		}
	}
	return d, os.Chmod(d, 0o755)
}

// WriteKeys writes their key file (root:root 644), or deletes it when they have no keys.
func WriteKeys(account string, keys []Key, base string) error {
	f := KeysFile(account, base)
	if len(keys) == 0 {
		if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if _, err := PrepareDir(base); err != nil {
		return err
	}
	return replace(f, RenderKeys(account, keys), 0o644)
}

// AccountsWithKeys is every account with a key file that has a key, sorted.
func AccountsWithKeys(base string) ([]string, error) {
	d := dirOr(base)
	entries, err := os.ReadDir(d)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		st, err := os.Stat(filepath.Join(d, e.Name())) // is_file follows a link
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	var out []string
	for _, n := range names {
		keys, err := ReadKeys(n, base)
		if err != nil {
			return nil, err
		}
		if len(keys) > 0 {
			out = append(out, n)
		}
	}
	return out, nil
}

// OwnerOf is the account that has this key already, or "".
func OwnerOf(key Key, base string) (string, error) {
	accounts, err := AccountsWithKeys(base)
	if err != nil {
		return "", err
	}
	for _, a := range accounts {
		keys, err := ReadKeys(a, base)
		if err != nil {
			return "", err
		}
		for _, k := range keys {
			if k.Data == key.Data {
				return a, nil
			}
		}
	}
	return "", nil
}

// ---------------------------------------------------------------- the switch

// Settings is the switch: SSH for people on or off, and who changed it when.
type Settings struct {
	People    bool
	ChangedBy string
	ChangedAt int64
}

func settingsOr(path string) string {
	if path == "" {
		return SettingsFile
	}
	return path
}

// ReadSettings is SSH for people: off when there is no file or it can't be read.
func ReadSettings(path string) Settings {
	b, err := os.ReadFile(settingsOr(path))
	if err != nil {
		return Settings{}
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil || dec.More() {
		return Settings{}
	}
	d, ok := v.(map[string]any)
	if !ok {
		return Settings{}
	}
	s := Settings{People: d["people"] == true}
	if by, ok := d["changed_by"]; ok {
		s.ChangedBy = pystr.Head(pystr.Str(by), 200)
	}
	if n, ok := d["changed_at"].(json.Number); ok {
		if at, err := strconv.ParseInt(n.String(), 10, 64); err == nil && at >= 0 {
			s.ChangedAt = at
		}
	}
	return s
}

// WriteSettings writes the switch's file.
func WriteSettings(s Settings, path string) error {
	f := settingsOr(path)
	if err := os.MkdirAll(filepath.Dir(f), 0o777); err != nil {
		return err
	}
	text, err := pyjson.Dumps(map[string]any{"version": 1, "people": s.People, "changed_by": s.ChangedBy,
		"changed_at": s.ChangedAt}, pyjson.Options{Indent: 1, ASCII: true, SortKeys: true})
	if err != nil {
		return err
	}
	return replace(f, string(text)+"\n", 0o644)
}

// ---------------------------------------------------------------- sshd

// PeopleConfText is 30-tinyguy-people.conf for these accounts (at least one).
func PeopleConfText(accounts []string, base string) string {
	d := dirOr(base)
	return "# SSH for people (Settings → Machine): written by Tiny Guy's account helper; setup/base.sh doesn't\n" +
		"# change it. Changes made here are overwritten. The people listed log in only with the keys in\n" +
		"# " + d + "/<account>, written from Settings → Personal → SSH keys.\n" +
		"AllowUsers " + strings.Join(accounts, " ") + "\n" +
		"Match User " + strings.Join(accounts, ",") + "\n" +
		"  AuthorizedKeysFile " + d + "/%u\n" +
		"  AuthorizedKeysCommand none\n" +
		"  AuthorizedPrincipalsFile none\n" +
		"  AuthenticationMethods publickey\n" +
		"  PubkeyAuthentication yes\n" +
		"  PasswordAuthentication no\n" +
		"  KbdInteractiveAuthentication no\n" +
		"  HostbasedAuthentication no\n" +
		// -L only: -R would let them open ports on the machine's own addresses, and Unix
		// socket forwarding and tunnels give nothing their terminal needs.
		"  AllowTcpForwarding local\n" +
		"  AllowStreamLocalForwarding no\n" +
		"  PermitTunnel no\n" +
		"Match all\n"
}

// PersonSetting is one of sshd's settings for a person (sshd -T -C user=<them>) that
// 30-tinyguy-people.conf sets, as sshd -T prints it ({d}: the keys folder).
type PersonSetting struct{ Key, Value string }

// PersonSettings are those settings, in the order they are checked.
var PersonSettings = []PersonSetting{
	{"authorizedkeysfile", "{d}/%u"}, {"authorizedkeyscommand", "none"},
	{"authorizedprincipalsfile", "none"}, {"authenticationmethods", "publickey"},
	{"pubkeyauthentication", "yes"}, {"passwordauthentication", "no"},
	{"kbdinteractiveauthentication", "no"}, {"hostbasedauthentication", "no"},
	{"trustedusercakeys", "none"}, {"allowtcpforwarding", "local"},
	{"allowstreamlocalforwarding", "no"}, {"permittunnel", "no"},
}

// Want is a setting's value with the keys folder filled in.
func (p PersonSetting) Want(base string) string {
	return strings.ReplaceAll(p.Value, "{d}", dirOr(base))
}

// PersonProblems is what, in sshd's settings for a person (sshd -T -C user=<them>), differs
// from what 30-tinyguy-people.conf sets: anything that would let them in other than with a
// key from their key file, or forward more than -L.
func PersonProblems(eff map[string][]string, base string) []string {
	var out []string
	for _, p := range PersonSettings {
		v := p.Want(base)
		got, ok := eff[p.Key]
		if ok && len(got) == 1 && got[0] == v {
			continue
		}
		if !ok {
			got = []string{"(unset)"}
		}
		out = append(out, p.Key+" is "+strings.Join(got, " "))
	}
	return out
}

// ParseEffective is sshd -T's output: each keyword (lower case) with its value; a keyword
// listed on several lines (allowusers) gets their words together.
func ParseEffective(text string) map[string][]string {
	out := map[string][]string{}
	for _, line := range pystr.SplitLines(text, false) {
		k, v, _ := strings.Cut(pystr.Strip(line), " ")
		if k == "" {
			continue
		}
		switch k {
		case "allowusers", "allowgroups", "denyusers", "denygroups":
			out[k] = append(out[k], pystr.Split(v)...)
			if out[k] == nil {
				out[k] = []string{}
			}
		default:
			out[k] = []string{v}
		}
	}
	return out
}

// Sshd is the machine's sshd, as the account helper uses it (tests: a fake one).
type Sshd interface {
	// Test is "" when sshd -t accepts the settings; else what it said.
	Test() (string, error)
	// Effective is sshd -T -C user=<user>, parsed.
	Effective(user string) (map[string][]string, error)
	// Reload reloads (or restarts) sshd.
	Reload() error
}

// SshdError is the sshd settings written failing a check; the previous ones were put back.
type SshdError struct{ Msg string }

func (e *SshdError) Error() string { return e.Msg }

// TypeName names the error as the Python does.
func (e *SshdError) TypeName() string { return "SshdError" }

// Apply writes 30-tinyguy-people.conf for accounts (none: the file deleted), checks it, then
// reloads sshd. Checked: sshd -t; with people listed, every account sshd's own AllowUsers
// lets in is still let in (sshd needs one: an AllowUsers line with only people would shut
// everyone else out), and each person's settings let them in with a key from their key file
// only. A failed check puts the previous file back and returns a *SshdError. Returns whether
// the file changed. conf "" = PeopleConf, base "" = KeysDir.
func Apply(accounts []string, admin string, sshd Sshd, conf, base string) (bool, error) {
	f := conf
	if f == "" {
		f = PeopleConf
	}
	var want *string
	if len(accounts) > 0 {
		t := PeopleConfText(accounts, base)
		want = &t
	}
	var before *string
	if b, err := os.ReadFile(f); err == nil {
		t := string(b)
		before = &t
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if (want == nil && before == nil) || (want != nil && before != nil && *want == *before) {
		return false, nil
	}
	// Who sshd lets in without this file: AllowUsers lines add up, so each of them must still
	// be let in afterwards. (The machine account may not be one of them on a machine whose SSH
	// settings were written by hand; it couldn't log in before, and it isn't shut out now.)
	peopleBefore, err := Current(f)
	if err != nil {
		return false, err
	}
	var others []string
	if len(accounts) > 0 {
		eff, err := sshd.Effective("root")
		if err != nil {
			return false, err
		}
		for _, u := range eff["allowusers"] {
			if !contains(peopleBefore, u) {
				others = append(others, u)
			}
		}
	}
	if want == nil {
		if err := os.Remove(f); err != nil {
			return false, err
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(f), 0o777); err != nil {
			return false, err
		}
		if err := replace(f, *want, 0o644); err != nil {
			return false, err
		}
	}
	if err := check(accounts, admin, sshd, others, base); err != nil {
		if before == nil {
			os.Remove(f)
		} else {
			replace(f, *before, 0o644)
		}
		var se *SshdError
		if errors.As(err, &se) {
			return false, se
		}
		return false, &SshdError{err.Error()}
	}
	if err := sshd.Reload(); err != nil {
		return true, err
	}
	return true, nil
}

func check(accounts []string, admin string, sshd Sshd, others []string, base string) error {
	said, err := sshd.Test()
	if err != nil {
		return err
	}
	if said != "" {
		return &SshdError{"sshd -t refused the settings: " + said}
	}
	if len(accounts) == 0 {
		return nil
	}
	if len(others) == 0 {
		return &SshdError{"sshd has no AllowUsers line of its own, so a list of people would shut out " +
			"everyone else (" + admin + ", root): setup/base.sh writes one in 20-hardening-extra.conf"}
	}
	eff, err := sshd.Effective("root")
	if err != nil {
		return err
	}
	var lost []string
	for _, u := range others {
		if !contains(eff["allowusers"], u) {
			lost = append(lost, u)
		}
	}
	if len(lost) > 0 {
		return &SshdError{"sshd would stop letting in " + strings.Join(lost, ", ")}
	}
	for _, a := range accounts {
		eff, err := sshd.Effective(a)
		if err != nil {
			return err
		}
		if bad := PersonProblems(eff, base); len(bad) > 0 {
			return &SshdError{"sshd's settings for " + a + " aren't the ones 30-tinyguy-people.conf sets (" +
				strings.Join(bad, "; ") + "); another file in /etc/ssh/sshd_config.d sets them first"}
		}
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Current is the accounts 30-tinyguy-people.conf lets in (conf "" = PeopleConf).
func Current(conf string) ([]string, error) {
	if conf == "" {
		conf = PeopleConf
	}
	b, err := os.ReadFile(conf)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []string{}, nil
		}
		return nil, err
	}
	for _, line := range pystr.SplitLines(string(b), false) {
		if strings.HasPrefix(line, "AllowUsers ") {
			return pystr.Split(line)[1:], nil
		}
	}
	return []string{}, nil
}

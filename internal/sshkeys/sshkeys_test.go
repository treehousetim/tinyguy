package sshkeys

// tests/test_ssh.py's ParseTests, FileTests and ApplyTests (the helper's operations are
// internal/helper/sshapi's tests).

import (
	"encoding/base64"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/testenv"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	KeysDir = filepath.Join(testenv.Root, "ssh")
	SettingsFile = filepath.Join(testenv.Root, "ssh.json")
	PeopleConf = filepath.Join(testenv.Root, "sshd_config.d", "30-tinyguy-people.conf")
	code := m.Run()
	done()
	os.Exit(code)
}

func s(b []byte) []byte {
	out := make([]byte, 4, 4+len(b))
	binary.BigEndian.PutUint32(out, uint32(len(b)))
	return append(out, b...)
}

func rep(b byte, n int) []byte { return []byte(strings.Repeat(string([]byte{b}), n)) }

func cat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// Blob is a well-formed key of ktype (made-up key material).
func Blob(ktype string, seed byte) []byte {
	t := Types[ktype]
	if ktype == "ssh-rsa" {
		return cat(s([]byte("ssh-rsa")), s([]byte{1, 0, 1}), s(append([]byte{0}, rep(seed, 256)...)))
	}
	parts := [][]byte{s([]byte(ktype))}
	if t.Curve != "" {
		parts = append(parts, s([]byte(t.Curve)), s(append([]byte{4}, rep(seed, PointSize[t.Curve]-1)...)))
	} else {
		parts = append(parts, s(rep(seed, 32)))
	}
	if t.SK {
		parts = append(parts, s([]byte("ssh:")))
	}
	return cat(parts...)
}

// Line is a key's line, as a .pub file has it.
func Line(ktype string, seed byte, comment string) string {
	l := ktype + " " + base64.StdEncoding.EncodeToString(Blob(ktype, seed))
	if comment != "" {
		l += " " + comment
	}
	return l
}

func mustParse(t *testing.T, text string, added int64) Key {
	t.Helper()
	k, err := Parse(text, added)
	if err != nil {
		t.Fatalf("parse %q: %v", text, err)
	}
	return k
}

func TestTheAcceptedTypes(t *testing.T) {
	for _, ty := range TypeOrder {
		k := mustParse(t, Line(ty, 3, "a key"), 0)
		if k.Type != ty || k.Comment != "a key" {
			t.Errorf("%s: %+v", ty, k)
		}
		if !strings.HasPrefix(k.Fingerprint(), "SHA256:") || k.ID() != k.Fingerprint()[7:] {
			t.Errorf("%s: fingerprint %s id %s", ty, k.Fingerprint(), k.ID())
		}
		if k.Line() != Line(ty, 3, "a key") {
			t.Errorf("%s: line %s", ty, k.Line())
		}
	}
}

func TestSpacesLineEndsAndComments(t *testing.T) {
	if k := mustParse(t, "  "+Line("ssh-ed25519", 1, "")+"\r\n", 0); k.Comment != "" {
		t.Error(k.Comment)
	}
	if k := mustParse(t, Line("ssh-ed25519", 1, "pat  on\tthe\x07 laptop ")+"\n", 0); k.Comment != "pat on the laptop" {
		t.Errorf("%q", k.Comment)
	}
	if k := mustParse(t, Line("ssh-ed25519", 1, strings.Repeat("x", 500)), 0); len(k.Comment) != MaxComment {
		t.Error(len(k.Comment))
	}
}

func TestTheFingerprintIsSSHKeygens(t *testing.T) {
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("no ssh-keygen")
	}
	f := filepath.Join(t.TempDir(), "k")
	if out, err := exec.Command(keygen, "-q", "-t", "ed25519", "-N", "", "-C", "me@phone", "-f", f).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	out, err := exec.Command(keygen, "-lf", f+".pub").Output()
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Fields(string(out))[1]
	pub, _ := os.ReadFile(f + ".pub")
	k := mustParse(t, string(pub), 0)
	if k.Fingerprint() != want || k.Comment != "me@phone" {
		t.Errorf("%s %s, want %s", k.Fingerprint(), k.Comment, want)
	}
	// what ssh-keygen makes from a private key is refused, with what to do
	priv, _ := os.ReadFile(f)
	if _, err := Parse(string(priv), 0); err == nil || !strings.Contains(err.Error(), "make a new key") {
		t.Error(err)
	}
}

func refused(t *testing.T, text string, words ...string) {
	t.Helper()
	_, err := Parse(text, 0)
	var ke *KeyError
	if err == nil || !asKeyError(err, &ke) {
		t.Errorf("%q: not refused (%v)", text, err)
		return
	}
	for _, w := range words {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("%q: %q doesn't say %q", text, err, w)
		}
	}
}

func asKeyError(err error, ke **KeyError) bool {
	k, ok := err.(*KeyError)
	*ke = k
	return ok
}

func TestRefusalsSayWhatWasWrongAndWhatToPaste(t *testing.T) {
	refused(t, Line("ssh-rsa", 1, "pat@laptop"), "RSA", "Ed25519", ".pub")
	refused(t, "ssh-dss AAAAB3NzaC1kc3MAAACBAP1 x", "DSA")
	refused(t, "ssh-ed25519-cert-v01@openssh.com "+base64.StdEncoding.EncodeToString(rep('x', 40)), "certificate")
	for _, opts := range []string{`command="/bin/date"`, `from="10.0.0.1"`, "restrict", "no-pty,no-port-forwarding",
		`environment="A=b"`, "cert-authority"} {
		refused(t, opts+" "+Line("ssh-ed25519", 1, "pat@laptop"), "Options in front of the key", "ssh-ed25519")
	}
	refused(t, `command="echo hi" `+Line("ssh-ed25519", 1, "pat@laptop"), "Options")
	refused(t, Line("ssh-ed25519", 1, "pat@laptop")+"\n"+Line("ssh-ed25519", 2, "pat@laptop"), "more than one line", "one key at a time")
	refused(t, "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----\n",
		"private key", "make a new key", ".pub")
	refused(t, "-----BEGIN RSA PRIVATE KEY-----\nMIIEow\n-----END RSA PRIVATE KEY-----", "private key")
	refused(t, "PuTTY-User-Key-File-3: ssh-ed25519\nEncryption: none", "private key")
	refused(t, "---- BEGIN SSH2 PUBLIC KEY ----\nComment: \"x\"\nAAAAC3Nza\n---- END SSH2 PUBLIC KEY ----",
		"PuTTY", "authorized_keys")
	for _, junk := range []string{"hello", "hello world ssh-ed25519", "github_pat_11ABCDEFG", "{}", "AAAAC3NzaC1lZDI1NTE5AAAAI"} {
		refused(t, junk, "isn't an SSH public key", ".pub")
	}
	refused(t, "", "Paste one public key")
	refused(t, "   \n ", "Paste one public key")
	refused(t, "ssh-ed25519", "only the key's type")
	refused(t, strings.Repeat("x", MaxInput+1), "too long")
	if _, err := ParseAny(42, 0); err == nil || err.Error() != How {
		t.Error(err)
	}
}

func TestDamagedKeyDataIsRefused(t *testing.T) {
	good := Blob("ssh-ed25519", 1)
	b64 := base64.StdEncoding.EncodeToString
	sk := "sk-ssh-ed25519@openssh.com"
	bad := [][2]string{
		{"ssh-ed25519", "!!notbase64!!"},
		{"ssh-ed25519", b64(good[:len(good)-3])},             // cut short
		{"ssh-ed25519", b64(cat(good, s([]byte("extra"))))},  // a field too many
		{"ssh-ed25519", b64(Blob("ecdsa-sha2-nistp256", 1))}, // another type's data
		{"ssh-ed25519", b64(cat(s([]byte("ssh-ed25519")), s(rep(1, 31))))},
		{"ecdsa-sha2-nistp256", b64(cat(s([]byte("ecdsa-sha2-nistp256")), s([]byte("nistp384")), s(append([]byte{4}, rep(1, 64)...))))},
		{"ecdsa-sha2-nistp256", b64(cat(s([]byte("ecdsa-sha2-nistp256")), s([]byte("nistp256")), s(append([]byte{2}, rep(1, 64)...))))},
		{sk, b64(cat(s([]byte(sk)), s(rep(1, 32)), s(nil)))}, // no application
		{sk, b64(cat(s([]byte(sk)), s(rep(1, 32))))},
	}
	for _, c := range bad {
		_, err := Parse(c[0]+" "+c[1]+" x", 0)
		if err == nil || !strings.Contains(err.Error(), "incomplete or was changed") {
			t.Errorf("%s %.24s: %v", c[0], c[1], err)
		}
	}
}

func TestAKeyIsTheSameWhateverItsComment(t *testing.T) {
	a, b := mustParse(t, Line("ssh-ed25519", 1, "one"), 0), mustParse(t, Line("ssh-ed25519", 1, "two"), 0)
	if a.ID() != b.ID() || a.ID() == mustParse(t, Line("ssh-ed25519", 2, "x"), 0).ID() {
		t.Error("ids")
	}
}

func mode(t *testing.T, p string) os.FileMode {
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func TestAKeyFile(t *testing.T) {
	base := filepath.Join(t.TempDir(), "ssh")
	keys := []Key{mustParse(t, Line("ssh-ed25519", 1, "laptop"), 1_800_000_000),
		mustParse(t, Line("sk-ssh-ed25519@openssh.com", 2, "yubikey"), 1_800_000_100)}
	if err := WriteKeys("pat", keys, base); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(base, "pat")
	if mode(t, f) != 0o644 || mode(t, base) != 0o755 {
		t.Error(mode(t, f), mode(t, base))
	}
	b, _ := os.ReadFile(f)
	text := string(b)
	if !strings.HasPrefix(text, "# SSH keys for pat: written by Tiny Guy's account helper") {
		t.Error(text)
	}
	if !strings.Contains(text, "# added 1800000000\n"+keys[0].Line()+"\n# added 1800000100\n"+keys[1].Line()+"\n") {
		t.Error(text)
	}
	if got, _ := ReadKeys("pat", base); !reflect.DeepEqual(got, keys) {
		t.Errorf("%+v", got)
	}
	if got, _ := AccountsWithKeys(base); !reflect.DeepEqual(got, []string{"pat"}) {
		t.Error(got)
	}
	if o, _ := OwnerOf(mustParse(t, Line("ssh-ed25519", 1, ""), 0), base); o != "pat" {
		t.Error(o)
	}
	if o, _ := OwnerOf(mustParse(t, Line("ssh-ed25519", 9, "x"), 0), base); o != "" {
		t.Error(o)
	}
	// a line sshd would read with options, or that isn't a key, isn't one of theirs
	os.WriteFile(f, []byte(text+`command="x" `+Line("ssh-ed25519", 7, "pat@laptop")+"\nnonsense\n"), 0o644)
	if got, _ := ReadKeys("pat", base); len(got) != 2 {
		t.Error(got)
	}
	if err := WriteKeys("pat", nil, base); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f); err == nil {
		t.Error("still there")
	}
	if got, _ := ReadKeys("pat", base); len(got) != 0 {
		t.Error(got)
	}
	if got, _ := AccountsWithKeys(base); len(got) != 0 {
		t.Error(got)
	}
}

func TestTheSwitch(t *testing.T) {
	f := filepath.Join(t.TempDir(), "ssh.json")
	if ReadSettings(f).People { // no file: off (an upgraded machine)
		t.Error("on")
	}
	if err := WriteSettings(Settings{People: true, ChangedBy: "alice@example.com", ChangedAt: 5}, f); err != nil {
		t.Fatal(err)
	}
	if got := ReadSettings(f); got != (Settings{true, "alice@example.com", 5}) {
		t.Error(got)
	}
	if mode(t, f) != 0o644 {
		t.Error(mode(t, f))
	}
	b, _ := os.ReadFile(f)
	if string(b) != "{\n \"changed_at\": 5,\n \"changed_by\": \"alice@example.com\",\n \"people\": true,\n \"version\": 1\n}\n" {
		t.Errorf("%q", b)
	}
	os.WriteFile(f, []byte(`{"people": "yes"}`), 0o644)
	if ReadSettings(f).People {
		t.Error("yes is on")
	}
	os.WriteFile(f, []byte("not json"), 0o644)
	if ReadSettings(f).People {
		t.Error("not json is on")
	}
}

func TestTheFile(t *testing.T) {
	want := "# SSH for people (Settings → Machine): written by Tiny Guy's account helper; setup/base.sh doesn't\n" +
		"# change it. Changes made here are overwritten. The people listed log in only with the keys in\n" +
		"# /etc/tinyguy/ssh/<account>, written from Settings → Personal → SSH keys.\n" +
		"AllowUsers alice pat\n" +
		"Match User alice,pat\n" +
		"  AuthorizedKeysFile /etc/tinyguy/ssh/%u\n" +
		"  AuthorizedKeysCommand none\n" +
		"  AuthorizedPrincipalsFile none\n" +
		"  AuthenticationMethods publickey\n" +
		"  PubkeyAuthentication yes\n" +
		"  PasswordAuthentication no\n" +
		"  KbdInteractiveAuthentication no\n" +
		"  HostbasedAuthentication no\n" +
		"  AllowTcpForwarding local\n" +
		"  AllowStreamLocalForwarding no\n" +
		"  PermitTunnel no\n" +
		"Match all\n"
	if got := PeopleConfText([]string{"alice", "pat"}, "/etc/tinyguy/ssh"); got != want {
		t.Errorf("%s", got)
	}
}

type applyFixture struct {
	conf, base string
	sshd       *FakeSshd
}

func newApply(t *testing.T) *applyFixture {
	root := t.TempDir()
	conf, base := filepath.Join(root, "sshd_config.d", "30-tinyguy-people.conf"), filepath.Join(root, "keys")
	return &applyFixture{conf, base, NewFakeSshd(conf, base, "tinyguy")}
}

func (f *applyFixture) apply(t *testing.T, accounts ...string) (bool, error) {
	return Apply(accounts, "tinyguy", f.sshd, f.conf, f.base)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func cur(t *testing.T, conf string) []string {
	got, err := Current(conf)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestWrittenCheckedReloadedAndDeleted(t *testing.T) {
	f := newApply(t)
	if ch, err := f.apply(t); ch || err != nil { // nobody, and no file: nothing to do
		t.Fatal(ch, err)
	}
	if f.sshd.Reloads != 0 || len(f.sshd.Tested) != 0 {
		t.Error(f.sshd.Reloads, f.sshd.Tested)
	}
	if ch, err := f.apply(t, "pat"); !ch || err != nil {
		t.Fatal(ch, err)
	}
	if !reflect.DeepEqual(cur(t, f.conf), []string{"pat"}) || mode(t, f.conf) != 0o644 || f.sshd.Reloads != 1 {
		t.Error(cur(t, f.conf), f.sshd.Reloads)
	}
	if ch, _ := f.apply(t, "pat"); ch || f.sshd.Reloads != 1 { // the same: sshd isn't reloaded
		t.Error(ch, f.sshd.Reloads)
	}
	if ch, err := f.apply(t, "alice", "pat"); !ch || err != nil {
		t.Fatal(ch, err)
	}
	if !reflect.DeepEqual(cur(t, f.conf), []string{"alice", "pat"}) {
		t.Error(cur(t, f.conf))
	}
	if ch, err := f.apply(t); !ch || err != nil { // nobody: the file is deleted
		t.Fatal(ch, err)
	}
	if exists(f.conf) || f.sshd.Reloads != 3 {
		t.Error(exists(f.conf), f.sshd.Reloads)
	}
}

func TestSshdTRefusingPutsThePreviousFileBack(t *testing.T) {
	f := newApply(t)
	f.apply(t, "pat")
	before, _ := os.ReadFile(f.conf)
	f.sshd.Refuse = "line 4: Bad configuration option"
	_, err := f.apply(t, "alice", "pat")
	if _, ok := err.(*SshdError); !ok || !strings.Contains(err.Error(), "Bad configuration option") {
		t.Fatal(err)
	}
	if now, _ := os.ReadFile(f.conf); string(now) != string(before) {
		t.Error("not put back")
	}
	if _, err := f.apply(t); err == nil {
		t.Fatal("not refused")
	}
	if now, _ := os.ReadFile(f.conf); string(now) != string(before) { // not deleted either
		t.Error("deleted")
	}
	if f.sshd.Reloads != 1 {
		t.Error(f.sshd.Reloads)
	}
}

func TestAFailedFirstFileLeavesNone(t *testing.T) {
	f := newApply(t)
	f.sshd.Refuse = "no"
	if _, err := f.apply(t, "pat"); err == nil {
		t.Fatal("not refused")
	}
	if exists(f.conf) || f.sshd.Reloads != 0 {
		t.Error("left")
	}
}

func TestPeopleAreNeverLetInWhenTheAdminOrRootWouldBeShutOut(t *testing.T) {
	// a hand-written 20-hardening-extra.conf without AllowUsers: a people-only list would shut them out
	f := newApply(t)
	f.sshd.BaseAllow = nil
	_, err := f.apply(t, "pat")
	if err == nil || !strings.Contains(err.Error(), "no AllowUsers line of its own") {
		t.Fatal(err)
	}
	if exists(f.conf) || f.sshd.Reloads != 0 {
		t.Error("left")
	}
}

func TestAHandWrittenAllowListWithoutTheMachineAccount(t *testing.T) {
	// the personal box: AllowUsers <someone> root print (written by hand, no tinyguy); the
	// machine account couldn't log in before, so people are let in and nobody is shut out
	f := newApply(t)
	f.sshd.BaseAllow = []string{"someone", "root", "print"}
	if ch, err := f.apply(t, "pat"); !ch || err != nil {
		t.Fatal(ch, err)
	}
	if !reflect.DeepEqual(cur(t, f.conf), []string{"pat"}) || f.sshd.Reloads != 1 {
		t.Error("not let in")
	}
}

func TestPeopleAreNeverLetInWhenSomeoneWouldLoseAccess(t *testing.T) {
	f := newApply(t)
	f.sshd.Shrink = func(eff map[string][]string) { // a file that would drop an account the base lets in
		if exists(f.conf) {
			var keep []string
			for _, u := range eff["allowusers"] {
				if u != "root" {
					keep = append(keep, u)
				}
			}
			eff["allowusers"] = keep
		}
	}
	_, err := f.apply(t, "pat")
	if err == nil || !strings.Contains(err.Error(), "stop letting in root") {
		t.Fatal(err)
	}
	if exists(f.conf) {
		t.Error("left")
	}
}

func TestPeopleAreLetInOnlyWithTheSettingsThisFileSets(t *testing.T) {
	for _, kv := range [][2]string{{"authorizedkeysfile", ".ssh/authorized_keys"}, {"passwordauthentication", "yes"},
		{"authenticationmethods", "any"}, {"allowtcpforwarding", "yes"},
		{"allowstreamlocalforwarding", "all"}, {"permittunnel", "yes"}, {"trustedusercakeys", "/etc/ca"}} {
		f := newApply(t)
		f.sshd.Override = map[string][]string{kv[0]: {kv[1]}}
		_, err := f.apply(t, "pat")
		if err == nil || !strings.Contains(err.Error(), kv[0]+" is "+kv[1]) {
			t.Errorf("%s: %v", kv[0], err)
		}
		if exists(f.conf) {
			t.Error("left")
		}
	}
}

func TestParseEffective(t *testing.T) {
	eff := ParseEffective("port 22\nallowusers tinyguy\nallowusers root\nallowusers pat\n" +
		"authorizedkeysfile .ssh/authorized_keys .ssh/authorized_keys2\n")
	if !reflect.DeepEqual(eff["allowusers"], []string{"tinyguy", "root", "pat"}) {
		t.Error(eff["allowusers"])
	}
	if !reflect.DeepEqual(eff["authorizedkeysfile"], []string{".ssh/authorized_keys .ssh/authorized_keys2"}) {
		t.Error(eff["authorizedkeysfile"])
	}
}

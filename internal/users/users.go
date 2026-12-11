// Package users is who may use this machine, and as whom: /etc/tinyguy/users.json
// (lib/tinyguy/users.py).
//
// Every Tiny Guy uses it (all boxes are multi-user). Identity is the Tailscale login
// (`tailscale whois` on the connecting address); no passwords. Each login maps to a Linux
// account and a role:
//
//	admin    their own account ("My terminal"), plus the machine's admin_account
//	         ("Admin terminal": for managing the box, not for development work)
//	member   their own account only
//
// Status: "active", "invited" (may only see the welcome wizard) or "revoked".
//
// The file lives on the machine, not in git: it names people. It holds no secrets: an
// invite is stored as the SHA-256 of its code. Root writes it (`dev users ...`, the
// provisioning helper); the dashboard only reads it.
//
// Bootstrap: with no file, or no active admin in it, the login that owns the machine in
// Tailscale is the only one let in, as admin, so a new box can't lock its owner out.
package users

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// File is the user list's path (tests set it, or pass their own to Load).
var File = func() string {
	if v := os.Getenv("TINYGUY_USERS_FILE"); v != "" {
		return v
	}
	return "/etc/tinyguy/users.json"
}()

// UnixRE is a Linux account name people may have.
var UnixRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)

// LoginOK is LOGIN_RE (^[^\s@]+@[^\s@]+$): Tailscale logins look like email addresses (or
// user@github). Python's \s is Unicode whitespace.
func LoginOK(login string) bool {
	local, domain, ok := strings.Cut(login, "@")
	return ok && local != "" && domain != "" && !strings.Contains(domain, "@") && !pystr.HasSpace(login)
}

var (
	Roles    = []string{"admin", "member"}
	Statuses = []string{"active", "invited", "revoked"}
)

// InviteTTL is how long an invite works, in seconds.
const InviteTTL = 48 * 3600

// Reserved are the accounts nobody may claim, whatever the login: system names and the
// admin account.
var Reserved = map[string]bool{}

func init() {
	for _, n := range strings.Fields("root daemon bin sys sync games man lp mail news uucp proxy www-data backup list irc " +
		"nobody systemd-network systemd-resolve messagebus sshd docker admin sudo print tinyguy") {
		Reserved[n] = true
	}
}

// Error is UsersError; its message is for the person.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func errorf(format string, a ...any) error { return &Error{fmt.Sprintf(format, a...)} }

// IsError reports whether err is a users Error.
func IsError(err error) bool {
	var e *Error
	return errors.As(err, &e)
}

// User is one entry of the list; the JSON names and order are the file's.
type User struct {
	Login         string `json:"login"` // Tailscale login, lower-case
	Unix          string `json:"unix"`  // Linux account name
	Role          string `json:"role"`
	Status        string `json:"status"`
	Name          string `json:"name"`        // display name (from Tailscale), informational
	InviteHash    string `json:"invite_hash"` // sha256 of the invite code, while status == "invited"
	InviteExpires int64  `json:"invite_expires"`
	Created       int64  `json:"created"`
}

// NewUser is User(login, unix) with the Python defaults: member, invited, created now.
func NewUser(login, unix string) *User {
	return &User{Login: login, Unix: unix, Role: "member", Status: "invited", Created: time.Now().Unix()}
}

// IsAdmin: an active admin.
func (u *User) IsAdmin() bool { return u.Role == "admin" && u.Status == "active" }

var notNameChars = regexp.MustCompile(`[^a-z0-9-]+`)

// SuggestUnix is alice.smith@example.com -> alice-smith, trimmed to a valid Linux name.
func SuggestUnix(login string) string {
	local := strings.ToLower(strings.SplitN(login, "@", 2)[0])
	name := strings.Trim(notNameChars.ReplaceAllString(local, "-"), "-")
	if name == "" || !(name[0] >= 'a' && name[0] <= 'z') {
		name = "u-" + name
	}
	return strings.TrimRight(pystr.Head(name, 31), "-")
}

// Validate checks a user against the rules; adminAccount is reserved too.
func Validate(u *User, adminAccount string) error {
	if !LoginOK(u.Login) || u.Login != strings.ToLower(u.Login) {
		return errorf("%s isn't a Tailscale login (lower-case, like name@example.com)", pystr.Repr(u.Login))
	}
	if !UnixRE.MatchString(u.Unix) {
		return errorf("%s isn't a valid account name (a-z, 0-9, '-', starting with a letter)", pystr.Repr(u.Unix))
	}
	if Reserved[u.Unix] || (adminAccount != "" && u.Unix == adminAccount) {
		return errorf("%s is reserved", pystr.Repr(u.Unix))
	}
	if !contains(Roles, u.Role) {
		return errorf("role must be one of %s", strings.Join(Roles, ", "))
	}
	if !contains(Statuses, u.Status) {
		return errorf("status must be one of %s", strings.Join(Statuses, ", "))
	}
	return nil
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// Registry is the user list, as read from its file.
type Registry struct {
	Users []*User
	Path  string
}

// Load reads the list at path ("" is File). A missing file is an empty list.
func Load(path string) (*Registry, error) {
	if path == "" {
		path = File
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &Registry{Path: path}, nil
	}
	if err != nil {
		return nil, errorf("%s: %s", path, err)
	}
	var raw struct {
		Users []map[string]json.RawMessage `json:"users"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, errorf("%s: %s", path, err)
	}
	reg := &Registry{Path: path}
	for _, d := range raw.Users {
		u := NewUser("", "")
		// Only the keys a User has (a later release's keys are left out).
		known, _ := json.Marshal(d)
		if err := json.Unmarshal(known, u); err != nil {
			return nil, errorf("%s: %s", path, err)
		}
		reg.Users = append(reg.Users, u)
	}
	return reg, nil
}

// Locked takes the lock beside the list at path ("" is File): .users.lock, an flock.
// Every load-change-save of the list holds it from before the load until after the save
// (the account helper's operations and `dev users`, each its own process), so one writer
// never saves over another's change: a revoke is never undone by a write that loaded the
// list before it. Release it with Unlock.
func Locked(path string) (*config.Lock, error) {
	if path == "" {
		path = File
	}
	return config.FileLock(filepath.Join(filepath.Dir(path), ".users.lock"))
}

// Save writes the list at once (a file beside it, renamed), 644: the dashboard reads it;
// nothing secret is in it.
func (r *Registry) Save() error {
	if err := os.MkdirAll(filepath.Dir(r.Path), 0o755); err != nil {
		return err
	}
	users := r.Users
	if users == nil {
		users = []*User{}
	}
	text, err := pyjson.Dumps(map[string]any{"users": users}, pyjson.Options{Indent: 2, ASCII: true})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(r.Path), ".users.")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(append(text, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, 0o644)
	}
	if err == nil {
		err = os.Rename(tmp, r.Path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// ByLogin is the user with this login (compared in lower case), or nil.
func (r *Registry) ByLogin(login string) *User {
	login = strings.ToLower(login)
	for _, u := range r.Users {
		if u.Login == login {
			return u
		}
	}
	return nil
}

// ByUnix is the user with this account, or nil.
func (r *Registry) ByUnix(unix string) *User {
	for _, u := range r.Users {
		if u.Unix == unix {
			return u
		}
	}
	return nil
}

// HasActiveAdmin: anyone on the list is an active admin.
func (r *Registry) HasActiveAdmin() bool {
	for _, u := range r.Users {
		if u.IsAdmin() {
			return true
		}
	}
	return false
}

func (r *Registry) admins() int {
	n := 0
	for _, u := range r.Users {
		if u.IsAdmin() {
			n++
		}
	}
	return n
}

// Add validates u and puts it on the list.
func (r *Registry) Add(u *User, adminAccount string) (*User, error) {
	if err := Validate(u, adminAccount); err != nil {
		return nil, err
	}
	if r.ByLogin(u.Login) != nil {
		return nil, errorf("%s is already listed", u.Login)
	}
	if r.ByUnix(u.Unix) != nil {
		return nil, errorf("account %s is already taken", u.Unix)
	}
	r.Users = append(r.Users, u)
	return u, nil
}

// TokenURLSafe is Python's secrets.token_urlsafe(n): n random bytes, base64url, no padding.
func TokenURLSafe(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// HashCode is the SHA-256 of an invite code, in hex.
func HashCode(code string) string {
	h := sha256.Sum256([]byte(code))
	return hex.EncodeToString(h[:])
}

// Invite makes a new invite (or a fresh code for an existing one). It returns the user and
// the code; only the code's hash is kept, so the code is shown once. now 0 is the current
// time; unix "" is SuggestUnix(login); role "" is member.
func (r *Registry) Invite(login, unix, role, adminAccount string, now int64) (*User, string, error) {
	if now == 0 {
		now = time.Now().Unix()
	}
	if role == "" {
		role = "member"
	}
	login = strings.ToLower(pystr.Strip(login))
	code := TokenURLSafe(24)
	u := r.ByLogin(login)
	if u == nil {
		if unix == "" {
			unix = SuggestUnix(login)
		}
		nu := NewUser(login, unix)
		nu.Role = role
		var err error
		if u, err = r.Add(nu, adminAccount); err != nil {
			return nil, "", err
		}
	} else if u.Status == "active" {
		return nil, "", errorf("%s is already set up (%s)", login, u.Unix)
	} else {
		// invited again (an open or expired invite, or revoked): the role given now
		if !contains(Roles, role) {
			return nil, "", errorf("role must be one of %s", strings.Join(Roles, ", "))
		}
		u.Role = role
	}
	u.Status = "invited"
	u.InviteHash = HashCode(code)
	u.InviteExpires = now + InviteTTL
	return u, code, nil
}

// Redeem checks an invite code for the login that is using it (the wizard's first step).
func (r *Registry) Redeem(login, code string, now int64) (*User, error) {
	if now == 0 {
		now = time.Now().Unix()
	}
	u := r.ByLogin(login)
	if u == nil || u.Status != "invited" || u.InviteHash == "" {
		return nil, errorf("there's no open invite for this login")
	}
	if now > u.InviteExpires {
		return nil, errorf("this invite has expired; ask an admin for a new one")
	}
	if subtle.ConstantTimeCompare([]byte(u.InviteHash), []byte(HashCode(code))) != 1 {
		return nil, errorf("that invite code isn't right")
	}
	return u, nil
}

// Activate marks an invited person set up.
func (r *Registry) Activate(login string) (*User, error) {
	u := r.ByLogin(login)
	if u == nil {
		return nil, errorf("%s isn't listed", login)
	}
	u.Status, u.InviteHash, u.InviteExpires = "active", "", 0
	return u, nil
}

// SetRole makes someone admin or member; the last admin stays one.
func (r *Registry) SetRole(login, role string) (*User, error) {
	u := r.ByLogin(login)
	if u == nil {
		return nil, errorf("%s isn't listed", login)
	}
	if !contains(Roles, role) {
		return nil, errorf("role must be one of %s", strings.Join(Roles, ", "))
	}
	if u.IsAdmin() && role != "admin" && r.admins() == 1 {
		return nil, errorf("that's the last admin; make someone else admin first")
	}
	u.Role = role
	return u, nil
}

// Revoke takes someone's access away; the last admin stays.
func (r *Registry) Revoke(login string) (*User, error) {
	u := r.ByLogin(login)
	if u == nil {
		return nil, errorf("%s isn't listed", login)
	}
	if u.IsAdmin() && r.admins() == 1 {
		return nil, errorf("that's the last admin; make someone else admin first")
	}
	u.Status, u.InviteHash, u.InviteExpires = "revoked", "", 0
	return u, nil
}

// Access is what one visitor may do, decided from their Tailscale login.
type Access struct {
	Allowed bool
	Login   string
	Unix    string // their own account ("My terminal")
	Role    string // "admin", "member", or "invited"
	Reason  string
}

// IsAdmin: allowed, as an admin.
func (a Access) IsAdmin() bool { return a.Allowed && a.Role == "admin" }

// InvitationText is what an admin copies and sends (chat or email). Step 2 is the admin's
// part: nobody reaches this machine before they are on its Tailscale network.
func InvitationText(dashboardHost, login, code, team string, expires int64) string {
	if team == "" {
		team = dashboardHost
	}
	when := "48 hours"
	if expires != 0 {
		when = time.Unix(expires, 0).Local().Format("Mon Jan 2, 15:04 MST")
	}
	url := fmt.Sprintf("https://%s/welcome?code=%s", dashboardHost, code)
	return fmt.Sprintf(`You're invited to the %s development server (%s).

1. Install Tailscale (it's what connects you to the server; free):
     Mac:      https://tailscale.com/download/mac   (or the Mac App Store)
     Windows:  https://tailscale.com/download/windows
     iPhone:   App Store, "Tailscale"   ·   Android: Play Store, "Tailscale"
     Linux:    https://tailscale.com/download/linux
   Open it and sign in. Use this login: %s

2. Tell your administrator you've signed in, so they can add you to the
   %s Tailscale network. You'll see the network in the Tailscale app once
   they have. (Until then the link below won't open.)

3. On that device, open:
     %s
   It sets up your account step by step: your name and email for commits,
   your own GitHub token (it shows you exactly which settings), and your own
   Claude login. About 10 minutes.

This invitation works once, only for %s, until %s.
`, team, dashboardHost, login, team, url, login, when)
}

// Decide is the access rule: the user list, or the machine's owner until an admin is
// listed.
func Decide(login string, reg *Registry, owner, adminAccount string) Access {
	login = strings.ToLower(login)
	if login == "" {
		return Access{Reason: "no Tailscale login"}
	}
	if !reg.HasActiveAdmin() {
		// Bootstrap: only the machine's owner, as admin, until an admin is listed.
		if owner != "" && login == strings.ToLower(owner) {
			return Access{true, login, adminAccount, "admin", "owner (no admin listed yet)"}
		}
		return Access{Login: login, Reason: "no users are set up yet; only the machine's owner can get in"}
	}
	u := reg.ByLogin(login)
	if u == nil {
		return Access{Login: login, Reason: "not on this machine's user list"}
	}
	switch u.Status {
	case "revoked":
		return Access{Login: login, Reason: "access revoked"}
	case "invited":
		return Access{true, login, u.Unix, "invited", "invited"}
	}
	return Access{true, login, u.Unix, u.Role, "ok"}
}

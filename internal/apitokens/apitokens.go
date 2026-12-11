package apitokens

// Personal API tokens for the API (/api/v1) and MCP (/mcp): the token file and its rules.
//
// A token is "tg_" and 43 characters of randomness (secrets.token_urlsafe(32)). It is shown
// once, when it is made; the file keeps only its SHA-256.
//
// File (written only by the account helper, as root):
//
//	Store   /var/lib/tinyguy/api/tokens.json (root:root 600, in a folder root:root 700):
//	        {"tokens": [{id, hash, login, account, name, scopes, created, expires, last_used}],
//	         "acted": {<account>: [{by, at, what, token}, ...]}}
//	        "acted" is the last ActedKeep calls an admin made as that person (Act-As), newest
//	        first, for the person's Settings → Personal.
//
// Rules (Check): the token is in the file, not expired, and its person is active on the user
// list; their role is read from the user list at that moment, never kept with the token. A
// token that names Act-As must be an admin's (on the user list); the person acted as must be
// active, not an admin, and have an account. Each scope is separate: a route needs its own.

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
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
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/users"
)

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// Store is the token file.
var Store = env("TINYGUY_API_TOKENS", "/var/lib/tinyguy/api/tokens.json")

const (
	Prefix        = "tg_"
	DefaultDays   = 90
	MaxDays       = 365
	MaxTokens     = 20 // a person's tokens
	ActedKeep     = 10
	LastUsedEvery = 60 // last_used is written at most once a minute per token
)

// Scopes are the scopes a token can have, in their order.
var Scopes = []string{"read", "control", "agents", "admin"}

// AdminScopes: only an admin's token may have these.
var AdminScopes = map[string]bool{"admin": true}

var (
	TokenRE = regexp.MustCompile(`^tg_[A-Za-z0-9_-]{43}$`)
	IDRE    = regexp.MustCompile(`^[0-9a-f]{12}$`)
)

// Lock is the helper's threads' lock: one change to the file at a time (the Python's LOCK).
// The api_token_* operations hold it instead of the helper's change lock: every API call
// checks its token, and must not wait behind a long change.
var Lock sync.Mutex

// Locked holds Lock and the file lock beside the store (path "" = Store): .tokens.lock, an
// flock. Every load-change-save of the file holds it, so a writer in another process never
// saves over this one's change, nor this one over theirs. Call unlock to release both.
func Locked(path string) (unlock func(), err error) {
	p := storeOr(path)
	Lock.Lock()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		Lock.Unlock()
		return nil, err
	}
	l, err := config.FileLock(filepath.Join(filepath.Dir(p), ".tokens.lock"))
	if err != nil {
		Lock.Unlock()
		return nil, err
	}
	return func() { l.Unlock(); Lock.Unlock() }, nil
}

// Refusal is a token or Act-As refused: Code (unauthorized / forbidden / bad_request /
// not_found / conflict / unavailable) and the message the caller is shown.
type Refusal struct {
	Code    string
	Message string
}

func (e *Refusal) Error() string { return e.Message }

func refuse(code, msg string) *Refusal { return &Refusal{code, msg} }

// HashToken is a token's SHA-256, in hex.
func HashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// NewToken is a new token.
func NewToken() string { return Prefix + users.TokenURLSafe(32) }

// ------------------------------------------------------------------ the file

// Token is a token's record (never the token itself).
type Token struct {
	ID       string   `json:"id"`
	Hash     string   `json:"hash"`
	Login    string   `json:"login"`
	Account  string   `json:"account"`
	Name     string   `json:"name"`
	Scopes   []string `json:"scopes"`
	Created  int64    `json:"created"`
	Expires  int64    `json:"expires"`
	LastUsed int64    `json:"last_used"`
}

// Acted is one call an admin made as someone (Act-As).
type Acted struct {
	By    string `json:"by"`
	At    int64  `json:"at"`
	What  string `json:"what"`
	Token string `json:"token"`
}

// Data is the token file.
type Data struct {
	Tokens []*Token
	Acted  map[string][]Acted
	// other is any other top-level key the file has, kept as it was.
	other map[string]json.RawMessage
}

// MarshalJSON writes the file's object (its keys are sorted when it is saved).
func (d *Data) MarshalJSON() ([]byte, error) {
	m := map[string]any{}
	for k, v := range d.other {
		m[k] = v
	}
	tokens := d.Tokens
	if tokens == nil {
		tokens = []*Token{}
	}
	acted := d.Acted
	if acted == nil {
		acted = map[string][]Acted{}
	}
	m["tokens"], m["acted"] = tokens, acted
	return json.Marshal(m)
}

// Empty is a file with no tokens.
func Empty() *Data { return &Data{Tokens: []*Token{}, Acted: map[string][]Acted{}} }

func storeOr(path string) string {
	if path == "" {
		return Store
	}
	return path
}

// Load reads the file (path "" = Store); no file is no tokens.
func Load(path string) (*Data, error) {
	b, err := os.ReadFile(storeOr(path))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Empty(), nil
		}
		return nil, refuse("unavailable", "the API token file can't be read: "+err.Error())
	}
	var top any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&top); err != nil {
		return nil, refuse("unavailable", "the API token file can't be read: "+err.Error())
	}
	if _, ok := top.(map[string]any); !ok {
		return Empty(), nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, refuse("unavailable", "the API token file can't be read: "+err.Error())
	}
	d := Empty()
	for k, v := range raw {
		switch k {
		case "tokens":
			err = json.Unmarshal(v, &d.Tokens)
		case "acted":
			err = json.Unmarshal(v, &d.Acted)
		default:
			if d.other == nil {
				d.other = map[string]json.RawMessage{}
			}
			d.other[k] = v
		}
		if err != nil {
			return nil, refuse("unavailable", "the API token file can't be read: "+err.Error())
		}
	}
	if d.Tokens == nil {
		d.Tokens = []*Token{}
	}
	if d.Acted == nil {
		d.Acted = map[string][]Acted{}
	}
	return d, nil
}

// Save replaces the file in one step (root:root 600, in a folder root:root 700).
func Save(data *Data, path string) error {
	p := storeOr(path)
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return err
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(dir, 0, 0); err != nil {
			return err
		}
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	text, err := pyjson.Dumps(data, pyjson.Options{Indent: 1, ASCII: true, SortKeys: true})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(p)+".")
	if err != nil {
		return err
	}
	tmp := f.Name()
	err = f.Chmod(0o600)
	if err == nil && os.Geteuid() == 0 {
		err = f.Chown(0, 0)
	}
	if err == nil {
		_, err = f.Write(text)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, p)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// ------------------------------------------------------------------ what people see

// PublicToken is a token as its person sees it: never its hash.
type PublicToken struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Scopes   []string `json:"scopes"`
	Created  int64    `json:"created"`
	Expires  int64    `json:"expires"`
	LastUsed int64    `json:"last_used"`
}

// Public is a token as its person sees it.
func Public(t *Token) PublicToken {
	return PublicToken{ID: t.ID, Name: t.Name, Scopes: append([]string{}, t.Scopes...), Created: t.Created,
		Expires: t.Expires, LastUsed: t.LastUsed}
}

// Mine is their tokens, newest first, expired ones included (marked by their expiry).
func Mine(data *Data, account string) []PublicToken {
	var theirs []*Token
	for _, t := range data.Tokens {
		if t.Account == account {
			theirs = append(theirs, t)
		}
	}
	sort.SliceStable(theirs, func(i, j int) bool { return theirs[i].Created > theirs[j].Created })
	out := []PublicToken{}
	for _, t := range theirs {
		out = append(out, Public(t))
	}
	return out
}

// ActedOn is the last calls an admin made as this person (the Python's acted()).
func ActedOn(data *Data, account string) []Acted {
	return append([]Acted{}, data.Acted[account]...)
}

// ------------------------------------------------------------------ changes

func isScope(s string) bool {
	for _, x := range Scopes {
		if x == s {
			return true
		}
	}
	return false
}

// CleanScopes is a request's scopes, checked, in Scopes's order. scopes is a decoded JSON
// value ([]any) or a []string.
func CleanScopes(scopes any, isAdmin bool) ([]string, error) {
	var list []string
	switch x := scopes.(type) {
	case []string:
		list = x
	case []any:
		for _, v := range x {
			s, ok := v.(string)
			if !ok {
				return nil, refuse("bad_request", "Choose at least one scope: read, control or agents.")
			}
			list = append(list, s)
		}
	}
	if len(list) == 0 {
		return nil, refuse("bad_request", "Choose at least one scope: read, control or agents.")
	}
	var unknown []string
	seen := map[string]bool{}
	for _, s := range list {
		if !isScope(s) && !seen[s] {
			unknown = append(unknown, s)
		}
		seen[s] = true
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, refuse("bad_request", fmt.Sprintf("Unknown scope %s: the scopes are %s.", pystr.Repr(unknown[0]),
			strings.Join(Scopes, ", ")))
	}
	for s := range seen {
		if AdminScopes[s] && !isAdmin {
			return nil, refuse("forbidden", "Only an admin's token can have the admin scope.")
		}
	}
	out := []string{}
	for _, s := range Scopes {
		if seen[s] {
			out = append(out, s)
		}
	}
	return out, nil
}

// nameOK is NAME_RE (^[^\x00-\x1f<>]{1,60}$): 1 to 60 characters, none a control character
// or < >.
func nameOK(name string) bool {
	n := 0
	for _, r := range name {
		if r < 0x20 || r == '<' || r == '>' {
			return false
		}
		n++
	}
	return n >= 1 && n <= 60
}

// whole is Python's isinstance(x, int) (and not bool) for a decoded JSON value or a Go
// integer.
func whole(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case json.Number:
		if n, err := strconv.ParseInt(x.String(), 10, 64); err == nil {
			return n, true
		}
	}
	return 0, false
}

func nowOr(now *float64) float64 {
	if now != nil {
		return *now
	}
	return float64(time.Now().UnixNano()) / 1e9
}

// Create makes a token for this person: the token (shown once) and its record. Checked
// first. name, scopes and days are the request's values (days nil: DefaultDays); now nil
// is the time now.
func Create(data *Data, login, account string, isAdmin bool, name, scopes, days any, now *float64) (string, *Token, error) {
	at := int64(nowOr(now))
	n := ""
	if s, ok := name.(string); ok {
		n = pystr.Strip(s)
	}
	if !nameOK(n) {
		return "", nil, refuse("bad_request", "Give the token a name of 1 to 60 characters (where it is used, for example).")
	}
	for _, t := range data.Tokens {
		if t.Account == account && strings.ToLower(t.Name) == strings.ToLower(n) {
			return "", nil, refuse("conflict", fmt.Sprintf("You have a token named %s already. Choose another name.", pystr.Repr(n)))
		}
	}
	sc, err := CleanScopes(scopes, isAdmin)
	if err != nil {
		return "", nil, err
	}
	d := int64(DefaultDays)
	if days != nil {
		v, ok := whole(days)
		if !ok || v < 1 || v > MaxDays {
			return "", nil, refuse("bad_request", fmt.Sprintf("The expiry is 1 to %d days.", MaxDays))
		}
		d = v
	}
	count := 0
	for _, t := range data.Tokens {
		if t.Account == account {
			count++
		}
	}
	if count >= MaxTokens {
		return "", nil, refuse("conflict", fmt.Sprintf("You have %d tokens, the most one person can have. "+
			"Revoke one you don't use, then make this one.", MaxTokens))
	}
	token := NewToken()
	id := make([]byte, 6)
	if _, err := rand.Read(id); err != nil {
		return "", nil, err
	}
	rec := &Token{ID: hex.EncodeToString(id), Hash: HashToken(token), Login: login, Account: account, Name: n,
		Scopes: sc, Created: at, Expires: at + d*86400, LastUsed: 0}
	data.Tokens = append(data.Tokens, rec)
	return token, rec, nil
}

// Revoke takes one of their tokens out of the file: its record.
func Revoke(data *Data, account, id string) (*Token, error) {
	for i, t := range data.Tokens {
		if t.Account == account && t.ID == id {
			data.Tokens = append(data.Tokens[:i:i], data.Tokens[i+1:]...)
			return t, nil
		}
	}
	return nil, refuse("not_found", "That token isn't there: it was revoked already.")
}

// ForgetPerson takes every token of a revoked person out of the file.
func ForgetPerson(data *Data, account string) []*Token {
	var gone []*Token
	keep := []*Token{}
	for _, t := range data.Tokens {
		if t.Account == account {
			gone = append(gone, t)
		} else {
			keep = append(keep, t)
		}
	}
	data.Tokens = keep
	return gone
}

// NoteActed records a call an admin made as this person, newest first, the last ActedKeep.
func NoteActed(data *Data, account, by, what, token string, now *float64) {
	e := Acted{By: by, At: int64(nowOr(now)), What: pystr.Head(what, 200), Token: token}
	list := append([]Acted{e}, data.Acted[account]...)
	if len(list) > ActedKeep {
		list = list[:ActedKeep]
	}
	if data.Acted == nil {
		data.Acted = map[string][]Acted{}
	}
	data.Acted[account] = list
}

// ------------------------------------------------------------------ the check

// Person is an entry of the user list as the check reads it.
type Person struct {
	Login, Unix, Role, Status string
}

// People is the user list's people.
func People(list []*users.User) []Person {
	out := make([]Person, 0, len(list))
	for _, u := range list {
		out = append(out, Person{u.Login, u.Unix, u.Role, u.Status})
	}
	return out
}

// person is an entry of the user list by login or account name, or nil.
func person(people []Person, key string) *Person {
	key = strings.ToLower(pystr.Strip(key))
	if key == "" {
		return nil
	}
	for _, u := range people {
		if key == strings.ToLower(u.Login) || key == u.Unix {
			p := u
			if p.Role == "" {
				p.Role = "member"
			}
			if p.Status == "" {
				p.Status = "invited"
			}
			return &p
		}
	}
	return nil
}

// TokenInfo is the token in a check's answer.
type TokenInfo struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Scopes  []string `json:"scopes"`
	Expires int64    `json:"expires"`
}

// Who is a person in a check's answer (acting_as).
type Who struct {
	Login   string `json:"login"`
	Account string `json:"account"`
	Role    string `json:"role"`
}

// Checked is whose token it is, and who the call runs as.
type Checked struct {
	Login    string    `json:"login"`
	Account  string    `json:"account"`
	Role     string    `json:"role"`
	Token    TokenInfo `json:"token"`
	ActingAs *Who      `json:"acting_as,omitempty"`
}

// Check is whose token this is, and who the call runs as, with the token's record; a
// *Refusal when the token or Act-As is refused. token is the request's value; now nil is
// the time now; accountExists nil is "every account exists".
func Check(data *Data, token any, people []Person, actAs string, now *float64,
	accountExists func(unix string) bool) (*Checked, *Token, error) {
	t := nowOr(now)
	tok, ok := token.(string)
	if !ok || !TokenRE.MatchString(tok) {
		return nil, nil, refuse("unauthorized", "That isn't a Tiny Guy API token (they start with tg_). "+
			"Make one in Settings → Personal → API tokens.")
	}
	h := HashToken(tok)
	var rec *Token
	for _, r := range data.Tokens {
		if subtle.ConstantTimeCompare([]byte(r.Hash), []byte(h)) == 1 {
			rec = r
			break
		}
	}
	if rec == nil {
		return nil, nil, refuse("unauthorized", "This API token isn't valid: it was revoked, or never made here.")
	}
	if float64(rec.Expires) <= t {
		return nil, nil, refuse("unauthorized", fmt.Sprintf("This API token (%s) expired. Make a new one in "+
			"Settings → Personal → API tokens.", rec.Name))
	}
	owner := person(people, rec.Login)
	if owner == nil || owner.Status != "active" || owner.Unix != rec.Account {
		return nil, nil, refuse("unauthorized", "This API token's person isn't active on this machine.")
	}
	out := &Checked{Login: owner.Login, Account: owner.Unix, Role: owner.Role,
		Token: TokenInfo{ID: rec.ID, Name: rec.Name, Scopes: append([]string{}, rec.Scopes...), Expires: rec.Expires}}
	actAs = pystr.Strip(actAs)
	if actAs != "" {
		if owner.Role != "admin" {
			return nil, nil, refuse("forbidden", "Only an admin's token can act as someone (Act-As).")
		}
		p := person(people, actAs)
		if p == nil {
			return nil, nil, refuse("forbidden", fmt.Sprintf("Nobody on this machine's user list is %s.", pystr.Repr(actAs)))
		}
		if strings.ToLower(p.Login) != strings.ToLower(owner.Login) {
			if p.Role == "admin" {
				return nil, nil, refuse("forbidden", p.Login+" is an admin. Admins can't act as another admin.")
			}
			if p.Status == "revoked" {
				return nil, nil, refuse("forbidden", p.Login+" is revoked.")
			}
			if p.Status != "active" || (accountExists != nil && !accountExists(p.Unix)) {
				return nil, nil, refuse("forbidden", p.Login+" has no account here yet (invited, not set up).")
			}
			out.ActingAs = &Who{p.Login, p.Unix, p.Role}
		}
	}
	return out, rec, nil
}

// Touch sets last_used to now when the one kept is older than LastUsedEvery: whether it
// changed.
func Touch(rec *Token, now *float64) bool {
	at := int64(nowOr(now))
	if at-rec.LastUsed < LastUsedEvery {
		return false
	}
	rec.LastUsed = at
	return true
}

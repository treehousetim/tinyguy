package serve

// Options: named settings a copy's site starts with, as environment variables. A
// repository may declare them in its .tinyguy.toml ([options.NAME]: label, type bool |
// choice | text, choices, default, restart); values are set on the box per repository,
// branch or copy (the account helper) and never written into the repository. Undeclared
// names work too (free-form variables) on a person's own copy; repository and branch values
// (everyone's copies) are only for declared names.

import (
	"crypto/sha1"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/treehousetim/tinyguy/internal/pystr"
)

// OptionNameRE is OPTION_NAME_RE.
var OptionNameRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// ReservedOptions: what Tiny Guy itself sets, or what would change how commands run: not
// options.
var ReservedOptions = setOf("PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "PWD", "PORT", "SITE_HOST", "SITE_URL",
	"SEED_DIR", "DOPPLER_TOKEN", "DOCKER_HOST", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "LD_PRELOAD",
	"LD_LIBRARY_PATH", "PYTHONPATH", "BASH_ENV", "ENV",
	// a host may set these for an app to post its errors to (Tiny Guy doesn't)
	"ERRORS_URL", "ERRORS_TOKEN")

// ReservedPrefixes is RESERVED_PREFIXES.
var ReservedPrefixes = []string{"PORT_", "COMPOSE_", "TINYGUY_"}

// Unreserved: the one COMPOSE_ name a copy may set: which of the compose files' profiles
// start (up, migrate, the logs). Stop stops every profile's containers (COMPOSE_PROFILES=*
// for down). An option only: [env] and [secrets] refuse it (EnvNameOK).
var Unreserved = setOf("COMPOSE_PROFILES")

// Variables that make a shell, an interpreter, a loader or a tool run other code or read
// other settings (NODE_OPTIONS=--require, PYTHONSTARTUP, PROMPT_COMMAND, GIT_CONFIG_*,
// LD_PRELOAD, ...). An option's value reaches other people's sites and Claude sessions, so
// these are never options (a repository's own [env] may still set them).
var deniedOptions = setOf("PATH", "HOME", "SHELL", "USER", "LOGNAME", "ENV", "BASH_ENV", "PROMPT_COMMAND", "PS0", "PS1",
	"PS2", "PS4", "IFS", "CDPATH", "GLOBIGNORE", "SHELLOPTS", "BASHOPTS", "EDITOR", "VISUAL", "PAGER",
	"MANPAGER", "BROWSER", "LESSOPEN", "LESSCLOSE", "TMPDIR", "TERM", "TERMINFO", "GCONV_PATH",
	"LOCPATH", "NLSPATH", "HOSTALIASES", "RESOLV_HOST_CONF", "GLIBC_TUNABLES", "KUBECONFIG",
	"PHPRC", "PHP_INI_SCAN_DIR", "RUSTC_WRAPPER", "GOFLAGS", "CC", "CXX", "LDFLAGS", "CFLAGS",
	"CPPFLAGS", "MAKEFLAGS",
	"GOPROXY", "GOTOOLCHAIN", "GOPATH", "GOROOT", "GOPRIVATE", "GONOSUMDB", "GOSUMDB",
	"GOINSECURE", "GOENV", "GONOPROXY", "GOEXPERIMENT", "SSLKEYLOGFILE")
var deniedPrefixes = []string{"NODE_", "NPM_CONFIG_", "YARN_", "PNPM_", "GIT_", "PYTHON", "PERL", "RUBY", "GEM_", "BUNDLE_",
	"LD_", "DYLD_", "SSH_", "GH_", "GITHUB_", "DOCKER_", "BASH_", "XDG_", "CLAUDE_", "ANTHROPIC_",
	"DOPPLER_", "COMPOSER_", "CARGO_", "JAVA_", "JDK_", "MAVEN_", "GRADLE_", "MALLOC_", "SUDO_",
	"LC_", "LANG",
	"SSL_", "OPENSSL_", "CURL_", "REQUESTS_", "PIP_", "UV_", "COPY_", "HTTP_", "HTTPS_",
	"ALL_", "NO_PROXY", "FTP_", "GODEBUG"}
var deniedSuffixes = []string{"_OPTIONS", "_OPTS", "_PRELOAD", "_PATH", "_HOOK", "_HOOKS",
	// where a program fetches code or trusts certificates: a value pointing these
					// elsewhere intercepts tokens or loads other code
					"_PROXY", "_CA_BUNDLE", "_INDEX_URL", "_REGISTRY"}
var allowedOptions = setOf("NODE_ENV") // a NODE_ name that only selects a mode

func setOf(xs ...string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

func hasAnyPrefix(s string, ps []string) bool {
	for _, p := range ps {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func hasAnySuffix(s string, ps []string) bool {
	for _, p := range ps {
		if strings.HasSuffix(s, p) {
			return true
		}
	}
	return false
}

// OptionNameOK is option_name_ok.
func OptionNameOK(name string) bool {
	return OptionNameRE.MatchString(name) && !ReservedOptions[name] &&
		(Unreserved[name] || !hasAnyPrefix(name, ReservedPrefixes))
}

// EnvNameOK is env_name_ok: a name in [env] or [secrets]: an option's name, except the
// Unreserved ones, which are options only (an option, or a person's own variable on their
// copy).
func EnvNameOK(name string) bool {
	return OptionNameOK(name) && !Unreserved[name]
}

// OptionAllowed is option_allowed: may this name be an option (declared, or set at any
// level)?
func OptionAllowed(name string) bool {
	if !OptionNameOK(name) {
		return false
	}
	if allowedOptions[name] {
		return true
	}
	return !deniedOptions[name] && !hasAnyPrefix(name, deniedPrefixes) && !hasAnySuffix(name, deniedSuffixes)
}

// OptionValueOK is option_value_ok: one line of printable text, up to 500 characters.
func OptionValueOK(value string) bool {
	return utf8.RuneCountInString(value) <= 500 && !hasBadChar(value)
}

// SecretValueOK is secret_value_ok: a secret's value: one line of printable text, 1 to
// 4096 characters (no line breaks: encode a multi-line value, e.g. base64).
func SecretValueOK(value string) bool {
	n := utf8.RuneCountInString(value)
	return n > 0 && n <= 4096 && !hasBadChar(value)
}

// Option is one declared option (declared_options' values).
type Option struct {
	Label   string   `json:"label"`
	Help    string   `json:"help"`
	Type    string   `json:"type"`
	Choices []string `json:"choices"`
	Default string   `json:"default"`
	Restart string   `json:"restart"`
}

var restartRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// DeclaredOptions is {NAME: Option} from the repository's file, and an error message (""
// when fine). A mistake in one option leaves the rest usable.
func DeclaredOptions(copy string) (*OMap[Option], string) {
	out := NewOMap[Option]()
	f := filepath.Join(copy, RecipeFile)
	if !isFile(f) {
		return out, ""
	}
	doc, _, err := loadFile(read(f))
	if err != nil {
		return out, RecipeFile + ": " + err.Error()
	}
	raw, _ := doc.get("options")
	opts, _ := raw.(*tbl)
	if opts == nil {
		return out, ""
	}
	var errs []string
	for _, name := range opts.keys {
		o, isT := opts.m[name].(*tbl)
		if !OptionNameOK(name) || !isT {
			errs = append(errs, "options."+name+": names are UPPER_CASE and not reserved")
			continue
		}
		if !OptionAllowed(name) {
			errs = append(errs, "options."+name+": changes how programs start (a loader, hook or tool setting): "+
				"not an option (set it in [env])")
			continue
		}
		unknown := unknownKeys(o, OptionKeys)
		// type: as written, else worked out (choices -> a dropdown, true/false -> on/off, else text)
		typV, _ := o.get("type")
		var typ any = typV
		if !truthy(tomlTruthy(typV)) {
			defV, _ := o.get("default")
			switch {
			case o.has("choices"):
				typ = "choice"
			case isBool(defV):
				typ = "bool"
			default:
				typ = "text"
			}
		}
		choicesV, hasChoices := o.get("choices")
		if !hasChoices {
			if typ == "bool" {
				choicesV = []any{"true", "false"}
			} else {
				choicesV = []any{}
			}
		}
		defV, hasDef := o.get("default")
		if !hasDef {
			defV = ""
		}
		if b, ok := defV.(bool); ok {
			if b {
				defV = "true"
			} else {
				defV = "false"
			}
		}
		if len(unknown) > 0 {
			sort.Strings(unknown)
			errs = append(errs, "options."+name+": unknown key(s) "+strings.Join(unknown, ", "))
			continue
		}
		typS, _ := typ.(string)
		if typS != "bool" && typS != "choice" && typS != "text" {
			errs = append(errs, "options."+name+": type must be bool, choice or text")
			continue
		}
		var wrong []string
		for _, k := range []string{"label", "help", "restart"} {
			if v, ok := o.get(k); ok {
				if _, isStr := v.(string); !isStr {
					wrong = append(wrong, k)
				}
			}
		}
		if len(wrong) > 0 {
			errs = append(errs, "options."+name+": "+strings.Join(wrong, ", ")+" must be text")
			continue
		}
		choices, choicesOK := strList(choicesV)
		if hasChoices && !choicesOK {
			errs = append(errs, "options."+name+": choices must be a list of text")
			continue
		}
		if typS == "choice" && !(choicesOK && len(choices) > 0) {
			errs = append(errs, "options."+name+": a choice needs choices")
			continue
		}
		def, isVal := tomlStr(defV)
		if !isVal {
			errs = append(errs, "options."+name+": default must be a value")
			continue
		}
		if (typS == "bool" || typS == "choice") && def != "" && !has(choices, def) {
			errs = append(errs, "options."+name+": default "+pystr.Repr(def)+" isn't one of its choices")
			continue
		}
		restart := ""
		if v, ok := o.get("restart"); ok {
			restart, _ = v.(string)
		}
		if restart != "" && !restartRE.MatchString(restart) {
			errs = append(errs, "options."+name+": restart must be a compose service name")
			continue
		}
		label := name
		if v, ok := o.get("label"); ok {
			label, _ = v.(string)
		}
		help := ""
		if v, ok := o.get("help"); ok {
			help, _ = v.(string)
		}
		if choices == nil {
			choices = []string{}
		}
		out.Set(name, Option{Label: pystr.Head(label, 120), Help: pystr.Head(help, 300), Type: typS,
			Choices: choices, Default: def, Restart: restart})
	}
	return out, strings.Join(errs, "; ")
}

func isBool(v any) bool { _, ok := v.(bool); return ok }

// tomlTruthy maps a TOML value to what truthy reads (Python's `o.get("type") or ...`).
func tomlTruthy(v any) any {
	switch x := v.(type) {
	case *tbl:
		return len(x.keys) > 0
	case int64:
		return x != 0
	}
	return v
}

// OptionValue is one effective option: its value and the level it comes from.
type OptionValue struct {
	Value  string `json:"value"`
	Source string `json:"source"`
}

// Level is one level of option values (repository, branch <name>, copy), in order.
type Level struct {
	Name   string
	Values *OMap[string]
}

// EffectiveOptions is {NAME: {value, source}}: the declared default, then each level in
// order (repository, branch, copy), the last one that sets a name wins. Undeclared names
// are included.
func EffectiveOptions(declared *OMap[Option], levels []Level) *OMap[OptionValue] {
	out := NewOMap[OptionValue]()
	if declared != nil {
		for _, n := range declared.Keys {
			out.Set(n, OptionValue{declared.M[n].Default, "default"})
		}
	}
	for _, l := range levels {
		if l.Values == nil {
			continue
		}
		for _, n := range l.Values.Keys {
			out.Set(n, OptionValue{l.Values.M[n], l.Name})
		}
	}
	return out
}

// ReadBranch is read_branch: the copy's branch from .git/HEAD ("" when detached).
func ReadBranch(copy string) string {
	head := pystr.Strip(read(filepath.Join(copy, ".git", "HEAD")))
	if strings.HasPrefix(head, "ref: refs/heads/") {
		return head[16:]
	}
	return ""
}

// StateDir is state_dir: <home>/.config/tinyguy/serve/<copy>.
func StateDir(home, copyName string) string {
	return filepath.Join(home, ".config", "tinyguy", "serve", copyName)
}

var labelJunk = regexp.MustCompile(`[^a-z0-9-]+`)

// HostLabel is host_label: the copy's site name, a DNS label (<= 63): web-alice,
// web-proj-116-remove-…-1a2b-alice.
func HostLabel(copyName, account string) string {
	slug := strings.Trim(labelJunk.ReplaceAllString(strings.ToLower(copyName), "-"), "-")
	if slug == "" {
		slug = "copy"
	}
	label := slug + "-" + account
	if utf8.RuneCountInString(label) > 63 {
		sum := sha1.Sum([]byte(copyName))
		h := hex.EncodeToString(sum[:])[:4]
		label = strings.TrimRight(pySliceTo(slug, 63-utf8.RuneCountInString(account)-6), "-") + "-" + h + "-" + account
	}
	return label
}

// pySliceTo is s[:n] with Python's meaning for a negative n (from the end).
func pySliceTo(s string, n int) string {
	if n < 0 {
		n += len(s)
		if n < 0 {
			n = 0
		}
	}
	if n > len(s) {
		n = len(s)
	}
	return s[:n]
}

// RepoOf is repo_of: owner/name from the copy's origin (read from .git/config; no git call).
func RepoOf(copy string) string {
	m := repoOriginRE.FindStringSubmatch(read(filepath.Join(copy, ".git", "config")))
	if m == nil {
		return ""
	}
	m2 := repoNameRE.FindStringSubmatch(m[1])
	if m2 == nil {
		return ""
	}
	return m2[1] + "/" + m2[2]
}

var (
	repoOriginRE = pyre(`\[remote "origin"\][^\[]*?url\s*=\s*(\S+)`)
	repoNameRE   = regexp.MustCompile(`[:/]([^/:]+)/([^/]+?)(?:\.git)?/?$`)
)

// DopplerDir is DOPPLER_DIR: the Doppler tokens' values and metadata (the account helper's).
var DopplerDir = envOr("TINYGUY_DOPPLER_DIR", "/etc/tinyguy/doppler")

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// DopplerTokenFile is the token this person's copies of a repository use: a link the
// account helper keeps pointing at the right one (their own token for it, else a shared
// one).
func DopplerTokenFile(home, repo string) string {
	return filepath.Join(home, ".config", "tinyguy", "doppler", strings.ReplaceAll(repo, "/", "__")+".token")
}

// DopplerToken is the token's value, or "".
func DopplerToken(home, repo string) string {
	b, err := os.ReadFile(DopplerTokenFile(home, repo))
	if err != nil {
		return ""
	}
	return pystr.Strip(decodeReplace(b))
}

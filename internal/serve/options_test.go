package serve

// tests/test_core.py's OptionTests (the parts that are serve's: declared options, their
// precedence and the name and value rules; options_set and options_get are the
// helper-credentials unit's), DopplerRepoTests, CopyEnvTests and ContainerAccessTests.

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func copyWith(t *testing.T, d, toml string) string {
	c := filepath.Join(d, "web")
	write(t, filepath.Join(c, ".git", "HEAD"), "ref: refs/heads/PROJ-297\n")
	if toml != "" {
		write(t, filepath.Join(c, RecipeFile), toml)
	}
	return c
}

func TestOptionsDeclared(t *testing.T) {
	d := t.TempDir()
	c := copyWith(t, d, "[options.PHP_DEPRECATIONS]\nlabel = \"Show PHP deprecation notices\"\n"+
		"type = \"choice\"\nchoices = [\"on\", \"off\"]\ndefault = \"on\"\nrestart = \"php\"\n"+
		"[options.DEBUG]\ntype = \"bool\"\ndefault = false\n"+
		"[options.PORT]\ndefault = \"1\"\n"+ // reserved
		"[options.BAD]\ntype = \"choice\"\nchoices = [\"a\"]\ndefault = \"b\"\n")
	opts, err := DeclaredOptions(c)
	eq(t, sortedCopy(opts.Names()), []string{"DEBUG", "PHP_DEPRECATIONS"})
	eq(t, opts.M["PHP_DEPRECATIONS"].Restart, "php")
	eq(t, []any{opts.M["DEBUG"].Choices, opts.M["DEBUG"].Default}, []any{[]string{"true", "false"}, "false"})
	contains(t, err, "options.PORT")
	contains(t, err, "options.BAD")
	eq(t, ReadBranch(c), "PROJ-297")
	c2 := copyWith(t, filepath.Join(d, "b"), "[options.A]\nchoices = [\"x\", \"y\"]\ndefault = \"x\"\n[options.B]\ndefault = true\n[options.C]\n")
	o2, _ := DeclaredOptions(c2)
	eq(t, []string{o2.M["A"].Type, o2.M["B"].Type, o2.M["C"].Type}, []string{"choice", "bool", "text"}) // worked out
	eq(t, Detect(c).Kind, "none")                                                                       // only [options]: the rules decide serving
}

func omap(kv ...string) *OMap[string] {
	o := NewOMap[string]()
	for i := 0; i < len(kv); i += 2 {
		o.Set(kv[i], kv[i+1])
	}
	return o
}

func TestOptionsPrecedence(t *testing.T) {
	declared := NewOMap[Option]()
	declared.Set("A", Option{Default: "on"})
	declared.Set("B", Option{Default: "1"})
	eff := EffectiveOptions(declared, []Level{{"repository", omap("A", "off", "FREE", "x")},
		{"branch PROJ-297", omap("A", "on")}, {"copy", omap("B", "2")}})
	eq(t, eff.M["A"], OptionValue{"on", "branch PROJ-297"})
	eq(t, eff.M["B"], OptionValue{"2", "copy"})
	eq(t, eff.M["FREE"].Source, "repository") // undeclared names work too
	eq(t, dumps(eff.M["A"]), `{"value": "on", "source": "branch PROJ-297"}`)
}

func TestOptionsNames(t *testing.T) {
	for _, bad := range []string{"PORT", "PORT_DB", "COMPOSE_FILE", "COMPOSE_PROJECT_NAME", "COMPOSE_PROFILES_X", "COMPOSE_",
		"LD_PRELOAD", "lower", "1X", "TINYGUY_X", "PATH"} {
		if OptionNameOK(bad) {
			t.Error(bad)
		}
	}
	for _, good := range []string{"PHP_DEPRECATIONS", "COMPOSE_PROFILES"} {
		if !OptionNameOK(good) || !OptionAllowed(good) {
			t.Error(good)
		}
	}
	c := copyWith(t, t.TempDir(), "[options.COMPOSE_PROFILES]\nchoices = [\"\", \"search\", \"search,webhooks\"]\ndefault = \"\"\n"+
		"[options.COMPOSE_FILE]\ndefault = \"x.yml\"\n")
	opts, err := DeclaredOptions(c)
	eq(t, sortedCopy(opts.Names()), []string{"COMPOSE_PROFILES"})
	contains(t, err, "options.COMPOSE_FILE")
}

func TestOptionsAllowedNamesAndValues(t *testing.T) {
	for _, bad := range []string{"OPENSSL_CONF", "HTTPS_PROXY", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "PIP_INDEX_URL",
		"GOPROXY", "COPY_WEB_URL", "NO_PROXY"} {
		if OptionAllowed(bad) {
			t.Error(bad)
		}
	}
	for _, v := range []string{"x\rOPENSSL_CONF=/tmp/e", "a b", "a\x0bb", "a\u0085b", strings.Repeat("x", 501)} {
		if OptionValueOK(v) {
			t.Errorf("%q", v)
		}
	}
	if !OptionValueOK("on") {
		t.Error("on")
	}
	for _, bad := range []string{"NODE_OPTIONS", "PYTHONSTARTUP", "GIT_SSH_COMMAND", "LD_AUDIT", "BASH_ENV", "JAVA_TOOL_OPTIONS",
		"NPM_CONFIG_PREFIX", "GH_HOST", "SSH_AUTH_SOCK", "PERL5OPT", "RUBYOPT", "PATH"} {
		if OptionAllowed(bad) {
			t.Error(bad)
		}
	}
	for _, good := range []string{"NODE_ENV", "PHP_DEPRECATIONS", "DEBUG", "FEATURE_X"} {
		if !OptionAllowed(good) {
			t.Error(good)
		}
	}
}

func TestRepoOfACopy(t *testing.T) {
	d := t.TempDir()
	for _, x := range [][2]string{{"https://github.com/example-org/web.git", "example-org/web"},
		{"git@github.com:example-org/api.git", "example-org/api"}, {"https://github.com/alice/blog", "alice/blog"}} {
		write(t, filepath.Join(d, ".git", "config"), fmt.Sprintf("[core]\n\tbare = false\n[remote \"origin\"]\n\turl = %s\n"+
			"\tfetch = +refs/heads/*:refs/remotes/origin/*\n", x[0]))
		eq(t, RepoOf(d), x[1])
	}
	eq(t, DopplerTokenFile("/home/pat", "example-org/web"), "/home/pat/.config/tinyguy/doppler/example-org__web.token")
}

func TestCopyEnvLayers(t *testing.T) {
	home := t.TempDir()
	for _, x := range []struct {
		name string
		port int
	}{{"shop-app", 20000}, {"shop-site", 20010}} {
		write(t, filepath.Join(StateDir(home, x.name), "ports.env"),
			fmt.Sprintf("PORT=%d\nPORT_1=%d\nSITE_URL=https://%s-pat.x\n", x.port, x.port+1, x.name))
	}
	write(t, filepath.Join(home, "projects", "shop-app", RecipeFile), "[serve]\nup = \"./up\"\ncompose_files = [\"c.yml\"]\n\n[env]\n"+
		"APP_URL = \"${SITE_URL}\"\nSITE_ORIGIN = \"${COPY_SHOP_SITE_URL}\"\n"+
		"LOG_LEVEL = \"info\"\nCFG = \"${HOME}/.config/x\"\n")
	write(t, filepath.Join(StateDir(home, "shop-app"), "options.env"), "# x\nLOG_LEVEL=debug\n")
	e := CopyEnv(home, "shop-app")
	eq(t, []string{e["PORT"], e["SITE_URL"]}, []string{"20000", "https://shop-app-pat.x"})
	eq(t, e["COPY_SHOP_SITE_URL"], "https://shop-site-pat.x") // your other copy
	eq(t, e["COPY_SHOP_SITE_PORT"], "20010")
	eq(t, e["APP_URL"], "https://shop-app-pat.x") // ${...} expanded
	eq(t, e["SITE_ORIGIN"], "https://shop-site-pat.x")
	eq(t, e["LOG_LEVEL"], "debug") // options win over [env]
	eq(t, e["CFG"], home+"/.config/x")
	eq(t, CopyKey("web-PROJ-116.x"), "WEB_PROJ_116_X")
}

func TestStaticAndEnvRules(t *testing.T) {
	c := t.TempDir()
	r := detectText(t, c, "[serve]\nprepare = \"npm run build\"\nstatic = \"dist\"\nhealth = \"/\"\n")
	eq(t, []string{r.Kind, r.Static, r.PrepareWhen}, []string{"command", "dist", "always"})
	contains(t, r.Command, `http.server "$PORT" --bind 127.0.0.1 --directory "dist"`)
	contains(t, r.ToTOML(), `static = "dist"`)
	if strings.Contains(r.ToTOML(), "http.server") { // worked out, not written
		t.Fatal(r.ToTOML())
	}
	for _, bad := range []string{"[serve]\nstatic = \"../x\"\n", "[serve]\nstatic = \"d\"\ncommand = \"x\"\n",
		"[env]\nPORT = \"1\"\n", "[env]\nlower = \"1\"\n", "[env]\nA = [\"x\"]\n"} {
		if k := detectText(t, c, bad).Kind; k != "none" {
			t.Error(bad)
		}
	}
}

func TestACLSpecMapsContainerUsersIntoThePersonsRange(t *testing.T) {
	spec := ACLSpec(1001, 165536)
	for _, s := range []string{"u:165617:rwX", // www-data (82, Alpine) -> 165536 + 82 - 1
		"u:165636:rwX",                           // nginx (101)
		"u:166534:rwX",                           // mysql (999)
		"u:1001:rwX",                             // and the person keeps access to what they create
		fmt.Sprintf("u:%d:rwX", 165536+1001-1)} { // "as me" inside a container (docker run --user $(id -u))
		contains(t, spec, s)
	}
	if !strings.HasSuffix(spec, "m::rwX") { // a file's own mode (say 600) can't cancel it
		t.Fatal(spec)
	}
}

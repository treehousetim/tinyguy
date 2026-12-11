package serve

// provision.py's serve-backed person functions (u_copies, u_checks, u_seed_declared,
// u_recipe, u_copy_facts, u_doppler_refs, u_secret_decls, u_grant_containers), called as
// the helper calls them: through person.RunAs (here inline, through JSON).

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/person"
)

func inline(t *testing.T, fn string, args ...any) any {
	t.Helper()
	raw, err := person.Inline("pat", fn, args, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestPersonFunctions(t *testing.T) {
	home := t.TempDir()
	web := filepath.Join(home, "projects", "web")
	write(t, filepath.Join(web, ".git", "config"), "[remote \"origin\"]\n\turl = https://github.com/Acme/Shop.git\n")
	write(t, filepath.Join(web, ".git", "HEAD"), "ref: refs/heads/main\n")
	write(t, filepath.Join(web, "compose.yaml"), "services: {}\n")
	write(t, filepath.Join(web, RecipeFile), "[serve]\nmigrate = \"./m\"\ndoppler = [\"shop/dev\"]\n"+
		"[secrets]\nSTRIPE_KEY = \"Stripe's test key\"\n[links]\n\"/admin\" = \"Admin\"\n"+
		"[checks.test]\nrun = \"./t\"\nrequired = true\n[seed_files]\n\"a.sql\" = \"Accounts\"\n"+
		"[options.DEBUG]\ndefault = false\n[errors]\nservices = [\"web\"]\n")
	write(t, filepath.Join(StateDir(home, "web"), DopplerNamesFile), `["STRIPE_KEY"]`)
	write(t, filepath.Join(home, "projects", ".cloning-new.log"), "Cloning into 'new'...\n")
	mkdir(t, filepath.Join(home, "projects", "plain"))

	got := inline(t, "provision.u_copies", home, []string{"web", "new", "plain"}).(map[string]any)
	eq(t, got["new"], map[string]any{"clone_log": "Cloning into 'new'...\n"})
	eq(t, got["plain"], map[string]any{})
	w := got["web"].(map[string]any)
	eq(t, w["recipe"], map[string]any{"kind": "compose", "migrate": "./m", "reset": "", "links": []any{[]any{"/admin", "Admin"}},
		"health": "", "secrets": []any{"STRIPE_KEY"}, "doppler_secrets": []any{"STRIPE_KEY"}, "errors": true})
	checks := w["checks"].(map[string]any)["checks"].([]any)
	eq(t, checks[0], map[string]any{"name": "test", "required": true, "needs": "none", "result": nil})

	st := inline(t, "provision.u_checks", home, "web").(map[string]any)
	eq(t, st["checks"].([]any)[0].(map[string]any)["timeout"], float64(CheckTimeout))

	eq(t, inline(t, "provision.u_seed_declared", home, []string{"web", "plain"}),
		[]any{[]any{"Acme/Shop", []any{[]any{"a.sql", "Accounts"}}}})
	eq(t, inline(t, "provision.u_recipe", web), map[string]any{"kind": "compose", "source": ".tinyguy.toml", "proxy_host": false})

	facts := inline(t, "provision.u_copy_facts", web).(map[string]any)
	eq(t, []any{facts["git"], facts["repo"], facts["branch"], facts["error"]}, []any{true, "Acme/Shop", "main", ""})
	eq(t, facts["declared"].(map[string]any)["DEBUG"].(map[string]any)["type"], "bool")
	eq(t, inline(t, "provision.u_copy_facts", filepath.Join(home, "projects", "plain")), map[string]any{"git": false})

	eq(t, inline(t, "provision.u_doppler_refs", home, []string{"web", "plain", "gone"}), map[string]any{"web": []any{"shop/dev"}})
	eq(t, inline(t, "provision.u_secret_decls", home, []string{"web", "plain"}),
		map[string]any{"web": map[string]any{"secrets": map[string]any{"STRIPE_KEY": "Stripe's test key"}, "doppler": []any{"STRIPE_KEY"}}})

	old := GrantContainers
	GrantContainers = func(copy, user string, uid int) bool { return copy == web && user == "pat" && uid == 1002 }
	defer func() { GrantContainers = old }()
	eq(t, inline(t, "provision.u_grant_containers", web, "pat", 1002), true)
}

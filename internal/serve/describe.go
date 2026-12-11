package serve

import (
	"path/filepath"
	"sort"
)

// Describe is describe(copy): what the dashboard shows: the recipe, and for Docker setups
// the services and the port plan. The recipe operation's dry run calls it with
// "/nonexistent", as the Python does.
func Describe(copy string) any {
	r := Detect(copy)
	toml := ""
	if r.Kind != "none" {
		toml = r.ToTOML()
	}
	checks := []any{}
	for _, c := range r.Checks {
		checks = append(checks, newObj("name", c.Name, "run", c.Run, "needs", c.Needs, "report", c.Report,
			"required", c.Required, "timeout", CheckTimeoutOf(c), "timeout_written", c.Timeout))
	}
	ignored := r.Ignored
	if ignored == nil {
		ignored = []string{}
	}
	out := newObj("recipe", r, "toml", toml, "configured", r.Kind != "none", "from_file", r.Source == RecipeFile,
		"rules", append([]string{}, Rules...), "ignored", ignored,
		"project_name_unused", r.Source == RecipeFile && r.ProjectName != "",
		"checks", checks, "check_timeout", newObj("default", CheckTimeout, "max", CheckTimeoutMax))
	name := filepath.Base(copy)
	if r.Seed != "" || r.Reset != "" || len(r.SeedFiles) > 0 {
		repo := RepoOf(copy)
		dir := ""
		if repo != "" && len(r.SeedFiles) > 0 {
			dir = SeedDir(repo)
		}
		out.Set("seed", newObj("dir", dir, "seeded", Seeded(Home(), name)))
	}
	if r.Kind == "compose" || r.Kind == "scripts" {
		info := ComposeServices(copy, r)
		services := info.Services
		if services == nil {
			services = NewOMap[Service]()
		}
		nets := info.ExternalNetworks
		if nets == nil {
			nets = []string{}
		}
		site := SiteService(services, r.SiteService)
		pname, shared := ProjectName(Home(), name, copy, r, nil)
		ports := []any{}
		for _, p := range PortPlan(services, site, 0) {
			ports = append(ports, newObj("service", p.Service, "target", p.Target, "offset", p.Host))
		}
		warning := ""
		if shared != "" {
			warning = SharedProjectWarning(pname, shared)
		}
		containers := map[string]string{} // written with sorted keys, as the Python sorts them
		if shared == "" {
			names := services.Names()
			sort.Strings(names)
			for _, n := range names {
				if c := services.M[n].Container; c != "" {
					containers[n] = c
				}
			}
		}
		out.Set("services", services)
		out.Set("site_service", site)
		out.Set("external_networks", nets)
		out.Set("ports", ports)
		out.Set("compose_project", newObj("name", pname, "shared", shared, "warning", warning))
		out.Set("container_names", containers)
	}
	return out
}

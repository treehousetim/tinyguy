// Package testenv keeps tests off the machine's own files (tests/hermetic.py).
//
// The packages read their paths from TINYGUY_* variables when the program starts, and
// fall back to the machine's own files (/etc/tinyguy/config.toml, users.json,
// /var/lib/tinyguy/...). On a Tiny Guy machine those exist, so a test that reaches one of
// them would read that machine's projects and people. Isolate points the foundation's
// paths at the template config or at an empty temporary folder; each package's TestMain
// calls it and then points its own package's path variables into Root as well:
//
//	func TestMain(m *testing.M) {
//		done := testenv.Isolate()
//		serve.SeedRoot = filepath.Join(testenv.Root, "seed")
//		code := m.Run()
//		done()
//		os.Exit(code)
//	}
//
// It can't be imported by the foundation's own packages' tests (config, users, lists: an
// import cycle); those use explicit paths.
package testenv

import (
	"os"
	"path/filepath"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helperclient"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/scans"
	"github.com/treehousetim/tinyguy/internal/users"
)

// Root is the temporary folder Isolate made ("" before it runs).
var Root string

// Isolate sets the foundation's paths to the template config and empty folders in a new
// temporary folder, and the variables child processes read (TINYGUY_*) to the same. The
// returned function removes the folder.
func Isolate() (done func()) {
	d, err := os.MkdirTemp("", "tinyguy-test-")
	if err != nil {
		panic(err)
	}
	Root = d
	set := func(env string, p *string, path string) {
		*p = path
		os.Setenv(env, path)
	}
	set("TINYGUY_CONFIG", new(string), config.TemplateConfig)
	set("TINYGUY_MACHINE_CONFIG", &config.MachineConfig, filepath.Join(d, "config.toml"))
	set("TINYGUY_MACHINE_FILE", &config.MachineFile, filepath.Join(d, "machine"))
	set("TINYGUY_PROJECTS_D", &config.ProjectsD, filepath.Join(d, "projects.d"))
	set("TINYGUY_GROUPS_D", &config.GroupsD, filepath.Join(d, "groups.d"))
	set("TINYGUY_CATALOG_D", &config.CatalogD, filepath.Join(d, "catalog.d"))
	set("TINYGUY_CATALOG_GROUPS_D", &config.CatalogGroupsD, filepath.Join(d, "catalog-groups.d"))
	set("TINYGUY_PROJECTS", &config.ProjectsDir, filepath.Join(d, "projects"))
	set("TINYGUY_USERS_FILE", &users.File, filepath.Join(d, "users.json"))
	set("TINYGUY_LISTS_DIR", &lists.Dir, filepath.Join(d, "lists"))
	set("TINYGUY_SCANS", &scans.Dir, filepath.Join(d, "scans"))
	set("TINYGUY_PROVISION_SOCKET", &helperclient.Socket, filepath.Join(d, "provision.sock"))
	return func() { os.RemoveAll(d) }
}

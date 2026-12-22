package copygit_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/cleanup/cleanuptest"
	"github.com/treehousetim/tinyguy/internal/copygit"
	"github.com/treehousetim/tinyguy/internal/remotecontrol"
)

// elsewhere pushes a commit to app's main from a second clone.
func elsewhere(t *testing.T, home, text string) {
	other := filepath.Join(home, "other")
	if _, err := os.Stat(other); err != nil {
		cleanuptest.Git(t, home, "clone", "-q", filepath.Join(home, "projects", ".origins", "app.git"), other)
	}
	cleanuptest.Write(t, filepath.Join(other, "a"), text)
	cleanuptest.Git(t, other, "commit", "-qam", "from elsewhere")
	cleanuptest.Git(t, other, "push", "-q", "origin", "HEAD:main")
}

func noAgents(t *testing.T) {
	was := remotecontrol.AgentPanes
	remotecontrol.AgentPanes = func() map[string]map[string]int { return nil }
	t.Cleanup(func() { remotecontrol.AgentPanes = was })
}

func update(t *testing.T, home string) string {
	t.Helper()
	r, err := copygit.UUpdate(home, "app", "", "app", map[string]string{"codex": "Codex CLI"})
	if err != nil {
		t.Fatal(err)
	}
	return str(r)
}

func TestFetchCountsWhatIsBehindAndWaits(t *testing.T) {
	home, c := setup(t)
	elsewhere(t, home, "2\n")
	if r, err := copygit.UFetch(home, map[string]string{"app": "", "missing": ""}, 600); err != nil || len(r) != 1 || r["missing"] == "" {
		t.Fatal(r, err)
	}
	if s := status(t, home, "app"); s.Behind != 1 {
		t.Fatalf("%+v", s)
	}
	if _, err := os.Stat(filepath.Join(c, ".git", "FETCH_HEAD")); err == nil {
		t.Fatal("FETCH_HEAD was written")
	}
	elsewhere(t, home, "3\n")
	copygit.UFetch(home, map[string]string{"app": ""}, 600)
	if s := status(t, home, "app"); s.Behind != 1 {
		t.Fatal("fetched again within its time")
	}
	copygit.UFetch(home, map[string]string{"app": ""}, 0)
	if s := status(t, home, "app"); s.Behind != 2 {
		t.Fatalf("%+v", s)
	}
}

func TestUpdateFastForwardsOrSaysWhyNot(t *testing.T) {
	noAgents(t)
	home, c := setup(t)
	if r := update(t, home); r != `{"updated": false, "commits": 0, "skipped": ""}` {
		t.Fatal(r)
	}
	elsewhere(t, home, "2\n")
	if r := update(t, home); r != `{"updated": true, "commits": 1, "skipped": ""}` {
		t.Fatal(r)
	}
	if b, _ := os.ReadFile(filepath.Join(c, "a")); string(b) != "2\n" {
		t.Fatal(string(b))
	}
	elsewhere(t, home, "3\n")
	cleanuptest.Write(t, filepath.Join(c, "b"), "x\n")
	if r := update(t, home); !strings.Contains(r, "it has 1 changed file") {
		t.Fatal(r)
	}
	cleanuptest.Git(t, c, "add", "b")
	cleanuptest.Git(t, c, "commit", "-qm", "mine")
	if r := update(t, home); !strings.Contains(r, "it has 1 commit that GitHub doesn't have") {
		t.Fatal(r)
	}
	cleanuptest.Git(t, c, "switch", "-qc", "side")
	if r := update(t, home); !strings.Contains(r, "its branch side isn't on GitHub") {
		t.Fatal(r)
	}
}

func combine(t *testing.T, home, message string) string {
	t.Helper()
	r, err := copygit.UCombine(home, "app", "", message, "app", nil)
	if err != nil {
		t.Fatal(err)
	}
	return str(r)
}

func TestCombine(t *testing.T) {
	noAgents(t)
	home, c := setup(t)
	if r := combine(t, home, ""); !strings.Contains(r, `"combined": false, "commits": 0, "committed": 0, "conflicts": [], "skipped": ""`) {
		t.Fatal(r)
	}
	elsewhere(t, home, "2\n")
	cleanuptest.Write(t, filepath.Join(c, "b"), "x\n")
	if r := combine(t, home, " "); !strings.Contains(r, "write a short message") {
		t.Fatal(r)
	}
	if r := combine(t, home, "Mine"); !strings.Contains(r, `"combined": true, "commits": 1, "committed": 1, "conflicts": []`) {
		t.Fatal(r)
	}
	if b, _ := os.ReadFile(filepath.Join(c, "a")); string(b) != "2\n" {
		t.Fatal(string(b))
	}
	if s := status(t, home, "app"); s.Behind != 0 || s.Ahead != 2 {
		t.Fatalf("%+v", s)
	}
	// both changed the same line: the copy's files and branch stay as they are
	elsewhere(t, home, "3\n")
	cleanuptest.Write(t, filepath.Join(c, "a"), "mine\n")
	if r := combine(t, home, "Mine too"); !strings.Contains(r, `"combined": false, "commits": 0, "committed": 1, "conflicts": ["a"]`) {
		t.Fatal(r)
	}
	if b, _ := os.ReadFile(filepath.Join(c, "a")); string(b) != "mine\n" || copygit.Merging(c) {
		t.Fatal(string(b))
	}
}

func TestMergesOfWorkThatIsOnGitHubAreDropped(t *testing.T) {
	noAgents(t)
	home, c := setup(t)
	// the copy merged a branch that is on GitHub, and main then got the same work
	merged := func(edit bool) {
		cleanuptest.Git(t, c, "switch", "-qC", "side", "origin/main")
		cleanuptest.Write(t, filepath.Join(c, "side"), time.Now().String())
		cleanuptest.Git(t, c, "add", "side")
		cleanuptest.Git(t, c, "commit", "-qm", "side")
		cleanuptest.Git(t, c, "push", "-q", "origin", "side:main")
		cleanuptest.Git(t, c, "switch", "-q", "main")
		cleanuptest.Git(t, c, "merge", "-q", "--no-ff", "-m", "Merge side", "side")
		if edit {
			cleanuptest.Write(t, filepath.Join(c, "side"), "by hand\n")
			cleanuptest.Git(t, c, "commit", "-qa", "--amend", "--no-edit")
		}
	}
	merged(false)
	cleanuptest.Git(t, filepath.Dir(c), "clone", "-q", filepath.Join(home, "projects", ".origins", "app.git"), filepath.Join(home, "other"))
	elsewhere(t, home, "2\n")
	if r := update(t, home); r != `{"updated": true, "commits": 1, "skipped": ""}` {
		t.Fatal(r)
	}
	if s := status(t, home, "app"); s.Ahead != 0 || s.Behind != 0 {
		t.Fatalf("%+v", s)
	}
	merged(true) // a merge edited by hand holds work of its own
	cleanuptest.Git(t, filepath.Join(home, "other"), "pull", "-q")
	elsewhere(t, home, "3\n")
	if r := update(t, home); !strings.Contains(r, "it has 1 commit that GitHub doesn't have") {
		t.Fatal(r)
	}
}

func TestUpdateLeavesACopyAnAgentWorksIn(t *testing.T) {
	home, _ := setup(t)
	elsewhere(t, home, "2\n")
	noAgents(t)
	remotecontrol.AgentPanes = func() map[string]map[string]int { return map[string]map[string]int{"claude-app": {"claude": 10}} }
	procs, argv := remotecontrol.Procs, remotecontrol.Argv
	t.Cleanup(func() { remotecontrol.Procs, remotecontrol.Argv = procs, argv })
	remotecontrol.Procs = func() map[int]remotecontrol.ProcInfo {
		return map[int]remotecontrol.ProcInfo{10: {PPID: 1}, 11: {PPID: 10}}
	}
	remotecontrol.Argv = func(pid int) []string {
		if pid == 11 {
			return []string{"/home/pat/.local/bin/claude"}
		}
		return []string{"bash"}
	}
	record := filepath.Join(home, ".claude", "sessions", "11.json")
	cleanuptest.Write(t, record, `{"pid": 11, "status": "busy"}`)
	if r := update(t, home); !strings.Contains(r, "Claude is working in it") {
		t.Fatal(r)
	}
	cleanuptest.Write(t, record, `{"pid": 11, "status": "idle"}`)
	if r := update(t, home); !strings.Contains(r, `"updated": true`) {
		t.Fatal(r)
	}
}

func TestSendCommitsAndPushes(t *testing.T) {
	home, c := setup(t)
	origin := filepath.Join(home, "projects", ".origins", "app.git")
	cleanuptest.Write(t, filepath.Join(c, "a"), "2\n")
	cleanuptest.Write(t, filepath.Join(c, "b"), "x\n")
	if r, _ := copygit.USend(home, "app", "", "  "); !strings.Contains(str(r), "write a short message") {
		t.Fatal(str(r))
	}
	if r, err := copygit.USend(home, "app", "", "Two files"); err != nil || str(r) != `{"branch": "main", "committed": 2}` {
		t.Fatal(str(r), err)
	}
	if got := cleanuptest.Git(t, origin, "log", "-1", "--format=%s", "main"); got != "Two files\n" {
		t.Fatal(got)
	}
	// a branch made from origin/main goes to its own name, never to main
	cleanuptest.Git(t, c, "switch", "-qc", "side", "--track", "origin/main")
	cleanuptest.Write(t, filepath.Join(c, "a"), "3\n")
	if r, err := copygit.USend(home, "app", "", "Side"); err != nil || str(r) != `{"branch": "side", "committed": 1}` {
		t.Fatal(str(r), err)
	}
	if got := cleanuptest.Git(t, origin, "log", "-1", "--format=%s", "main"); got != "Two files\n" {
		t.Fatal(got)
	}
	if s := status(t, home, "app"); s.Upstream != "origin/side" || s.Ahead != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestSendSaysWhenGitHubHasMore(t *testing.T) {
	home, c := setup(t)
	elsewhere(t, home, "2\n")
	cleanuptest.Write(t, filepath.Join(c, "b"), "x\n")
	r, err := copygit.USend(home, "app", "", "Mine")
	if err != nil || !strings.Contains(str(r), "1 file committed in this copy, but not sent. GitHub has commits on main") {
		t.Fatal(str(r), err)
	}
}

func TestAFailedFetchIsRemembered(t *testing.T) {
	noAgents(t)
	home, _ := setup(t)
	origin := filepath.Join(home, "projects", ".origins", "app.git")
	os.Rename(origin, origin+"-away")
	fetch := func(maxAge int) string {
		r, err := copygit.UFetch(home, map[string]string{"app": ""}, maxAge)
		if err != nil {
			t.Fatal(err)
		}
		return r["app"]
	}
	first := fetch(0)
	if first == "" || fetch(600) != first {
		t.Fatal(first, fetch(600))
	}
	os.Rename(origin+"-away", origin)
	if again := fetch(0) + fetch(600); again != "" {
		t.Fatal(again)
	}
}

func TestUpdateSaysWhenTheBranchIsGoneFromGitHub(t *testing.T) {
	noAgents(t)
	home, c := setup(t)
	cleanuptest.Git(t, c, "switch", "-qc", "side")
	cleanuptest.Git(t, c, "push", "-qu", "origin", "side")
	cleanuptest.Git(t, filepath.Join(home, "projects", ".origins", "app.git"), "branch", "-D", "side")
	cleanuptest.Git(t, c, "fetch", "-q", "--prune")
	if r := update(t, home); !strings.Contains(r, "its branch side isn't on GitHub") {
		t.Fatal(r)
	}
}

func TestACallKeepsToItsTime(t *testing.T) {
	home, _ := setup(t)
	elsewhere(t, home, "2\n")
	was := copygit.CallTime
	t.Cleanup(func() { copygit.CallTime = was })
	copygit.CallTime = time.Nanosecond
	if r, err := copygit.UFetch(home, map[string]string{"app": ""}, 0); err != nil || len(r) != 0 {
		t.Fatal(r, err)
	}
	if s := status(t, home, "app"); s.Behind != 0 {
		t.Fatal("fetched with no time left")
	}
	copygit.CallTime = was
	copygit.UFetch(home, map[string]string{"app": ""}, 600)
	if s := status(t, home, "app"); s.Behind != 1 {
		t.Fatal("a copy left for the next call wasn't fetched by it")
	}
}

func TestUpdateKeepsAFileGitIgnores(t *testing.T) {
	noAgents(t)
	home, c := setup(t)
	elsewhere(t, home, "2\n")
	other := filepath.Join(home, "other")
	cleanuptest.Write(t, filepath.Join(other, ".env"), "theirs\n")
	cleanuptest.Git(t, other, "add", "-f", ".env")
	cleanuptest.Git(t, other, "commit", "-qm", "settings")
	cleanuptest.Git(t, other, "push", "-q", "origin", "HEAD:main")
	cleanuptest.Write(t, filepath.Join(c, ".git", "info", "exclude"), ".env\n")
	cleanuptest.Write(t, filepath.Join(c, ".env"), "mine\n")
	if r := update(t, home); !strings.Contains(r, "GitHub's version adds .env") {
		t.Fatal(r)
	}
	if b, _ := os.ReadFile(filepath.Join(c, ".env")); string(b) != "mine\n" {
		t.Fatal(string(b))
	}
}

func TestUpdateFromAnotherRemote(t *testing.T) {
	noAgents(t)
	home, c := setup(t)
	origin := filepath.Join(home, "projects", ".origins", "app.git")
	fork := filepath.Join(home, "projects", ".origins", "fork.git")
	cleanuptest.Git(t, home, "clone", "-q", "--bare", origin, fork)
	cleanuptest.Git(t, c, "remote", "add", "fork", fork)
	cleanuptest.Git(t, c, "fetch", "-q", "fork")
	cleanuptest.Git(t, c, "branch", "-q", "-u", "fork/main")
	elsewhere(t, home, "2\n")
	cleanuptest.Git(t, filepath.Join(home, "other"), "push", "-q", fork, "HEAD:main")
	if r := update(t, home); r != `{"updated": true, "commits": 1, "skipped": ""}` {
		t.Fatal(r)
	}
}

func TestAFetchThatWasStoppedIsTriedAgain(t *testing.T) {
	home, c := setup(t)
	elsewhere(t, home, "2\n")
	mark := filepath.Join(c, ".git", "tinyguy-fetched")
	cleanuptest.Write(t, mark, "fetching")
	if r, err := copygit.UFetch(home, map[string]string{"app": ""}, 600); err != nil || len(r) != 0 || status(t, home, "app").Behind != 0 {
		t.Fatal("fetched while another fetch runs", r, err)
	}
	was := time.Now().Add(-2 * time.Minute)
	os.Chtimes(mark, was, was)
	copygit.UFetch(home, map[string]string{"app": ""}, 600)
	if s := status(t, home, "app"); s.Behind != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestSendLeavesOutARepositoryInsideTheCopy(t *testing.T) {
	home, c := setup(t)
	inside := filepath.Join(c, "tools", "x")
	cleanuptest.Write(t, filepath.Join(inside, "f"), "1\n")
	cleanuptest.Git(t, inside, "init", "-q")
	cleanuptest.Git(t, inside, "add", "f")
	cleanuptest.Git(t, inside, "commit", "-qm", "f")
	if r, err := copygit.USend(home, "app", "", "Mine"); err != nil || !strings.Contains(str(r), "a repository of its own inside this copy (tools/x)") {
		t.Fatal(str(r), err)
	}
	cleanuptest.Write(t, filepath.Join(c, "a"), "2\n")
	if r, err := copygit.USend(home, "app", "", "Mine"); err != nil || str(r) != `{"branch": "main", "committed": 1}` {
		t.Fatal(str(r), err)
	}
	if got := cleanuptest.Git(t, c, "ls-files"); strings.Contains(got, "tools") {
		t.Fatal(got)
	}
}

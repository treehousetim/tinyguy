package github

import (
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/users"
)

// Which repositories the person's token was *given*. GitHub has no API for a
// fine-grained token's own repository list, and user/repos also returns every
// public repository (any token can read those). So: a private repository is
// listed only if the token was granted it; a public one only if GitHub accepts a
// push from this token (git's receive-pack check: 200 when granted with write,
// 403 otherwise). The dashboard shows the private ones at once and checks the
// public ones one by one (repo_check), so the list fills in as answers arrive.
// The token stays inside their account: curl gets it on stdin, never in argv.
const listScript = `
gh api --paginate 'user/repos?per_page=100&sort=pushed' \
  --jq '.[] | [.full_name, (.private|tostring), ((.description // "") | gsub("[\t\n]"; " "))] | @tsv'
`

const pushCheckScript = `
tok=$(gh auth token 2>/dev/null) || exit 3
printf 'header = "Authorization: Basic %s"\n' "$(printf 'x-access-token:%s' "$tok" | base64 -w0)" \
  | curl -s -o /dev/null -w '%{http_code}' --max-time 15 --config - "https://github.com/$1.git/info/refs?service=git-receive-pack"
`

// A repository's own spelling, when their GitHub access can read it: their gh login first,
// then each of their own tokens (the token stays in their account: it is read there, and
// given to gh in its environment).
const readScript = `
repo=$1
out=$(gh api "repos/$repo" --jq .full_name 2>/dev/null) && [ -n "$out" ] && { echo "$out"; exit 0; }
for f in "$HOME"/.config/tinyguy/github/tokens/*; do
  [ -f "$f" ] && [ ! -L "$f" ] || continue
  out=$(GH_TOKEN=$(cat -- "$f") gh api "repos/$repo" --jq .full_name 2>/dev/null) && [ -n "$out" ] && { echo "$out"; exit 0; }
done
exit 1
`

// All branches (paged), sorted here by their last commit: GitHub's own ordering
// (TAG_COMMIT_DATE) doesn't apply to branches.
const branchesQuery = `
query($owner: String!, $name: String!, $endCursor: String) {
  repository(owner: $owner, name: $name) {
    defaultBranchRef { name }
    refs(refPrefix: "refs/heads/", first: 100, after: $endCursor) {
      pageInfo { hasNextPage endCursor }
      nodes { name target { ... on Commit { committedDate author { name } } } }
    }
  }
}`

type repoRow struct {
	Repo        string
	Private     bool
	Description string
}

func repoList(h *helper.Helper, u *users.User) ([]repoRow, error) {
	var rows [][]string
	if h.DryRun {
		rows = [][]string{{"example-org/web", "true", "Example web app"}, {"someone/public-thing", "false", ""}}
	} else {
		r, err := person.AsUser(u.Unix, []string{"bash", "-c", listScript}, person.Opts{Timeout: 60 * time.Second})
		if err != nil {
			return nil, err
		}
		if r.Code != 0 {
			return nil, helper.Refused("GitHub didn't list your repositories: " + LastLine(r.Stderr))
		}
		for _, line := range pystr.SplitLines(r.Stdout, false) {
			if pystr.Strip(line) != "" {
				rows = append(rows, strings.Split(line, "\t"))
			}
		}
	}
	out := []repoRow{}
	for _, x := range rows {
		if len(x) >= 2 && RepoRE.MatchString(x[0]) {
			row := repoRow{Repo: x[0], Private: x[1] == "true"}
			if len(x) > 2 {
				row.Description = x[2]
			}
			out = append(out, row)
		}
	}
	return out, nil
}

// pushGranted is push_granted: does GitHub accept a push to repo from their gh login?
func pushGranted(h *helper.Helper, u *users.User, repo string) (bool, error) {
	if h.DryRun {
		return false, nil
	}
	r, err := person.AsUser(u.Unix, []string{"bash", "-c", pushCheckScript, "check", repo}, person.Opts{Timeout: 30 * time.Second})
	if err != nil {
		return false, err
	}
	if r.Code == 3 {
		return false, helper.Refused("your GitHub token isn't set up yet: Settings → GitHub tokens")
	}
	return pystr.Strip(r.Stdout) == "200", nil
}

// opRepos: {granted: private repos (given to the token), check: public ones to repo_check}.
func opRepos(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	if _, err := GhReady(h, u, ""); err != nil {
		return nil, err
	}
	l, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	have := map[string][]string{}
	for _, p := range l.Copies {
		k := strings.ToLower(p.Repo)
		have[k] = append(have[k], p.Name)
	}
	rows, err := repoList(h, u)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(rows, func(i, j int) bool { return strings.ToLower(rows[i].Repo) < strings.ToLower(rows[j].Repo) })
	granted, check := []*pyjson.Ordered{}, []*pyjson.Ordered{}
	for _, r := range rows {
		on := have[strings.ToLower(r.Repo)]
		if on == nil {
			on = []string{}
		}
		o := pyjson.NewOrdered("repo", r.Repo, "private", r.Private, "description", r.Description, "on_list", on)
		if r.Private {
			granted = append(granted, o)
		} else {
			check = append(check, o)
		}
	}
	return helper.Ok("repos", granted, "check", check), nil
}

func opRepoCheck(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	repo := req.Str("repo")
	if !RepoRE.MatchString(repo) {
		return nil, helper.Refused("not a repository name")
	}
	granted, err := pushGranted(h, u, repo)
	if err != nil {
		return nil, err
	}
	return helper.Ok("repo", repo, "granted", granted), nil
}

func opBranches(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	repo := req.Str("repo")
	if !RepoRE.MatchString(repo) {
		return nil, helper.Refused("not a repository name")
	}
	env, err := GhReady(h, u, repo)
	if err != nil {
		return nil, err
	}
	owner, name, _ := strings.Cut(repo, "/")
	var defaultRef any
	var nodes []any
	if h.DryRun {
		defaultRef = map[string]any{"name": "main"}
		nodes = []any{map[string]any{"name": "main", "target": map[string]any{"committedDate": "2026-12-01T10:00:00Z",
			"author": map[string]any{"name": "Alice"}}}}
	} else {
		r, err := person.AsUser(u.Unix, []string{"gh", "api", "graphql", "--paginate", "-f", "query=" + branchesQuery,
			"-f", "owner=" + owner, "-f", "name=" + name,
			"--jq", ".data.repository | {defaultBranchRef, nodes: .refs.nodes}"}, person.Opts{Timeout: 60 * time.Second, ExtraEnv: env})
		if err != nil {
			return nil, err
		}
		if r.Code != 0 {
			return nil, helper.Refused("GitHub didn't list the branches: " + LastLine(r.Stderr))
		}
		for _, line := range pystr.SplitLines(r.Stdout, false) { // one JSON object per page
			if pystr.Strip(line) == "" {
				continue
			}
			var page map[string]any
			if err := json.Unmarshal([]byte(line), &page); err != nil {
				return nil, &helper.BadRequest{Msg: err.Error()}
			}
			defaultRef = page["defaultBranchRef"]
			if ns, ok := page["nodes"].([]any); ok {
				nodes = append(nodes, ns...)
			}
		}
	}
	def := Str(Map(defaultRef)["name"])
	l, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	used := map[string]string{}
	for _, p := range l.CopiesOf(repo) {
		b := p.Branch
		if b == "" {
			b = def
		}
		used[b] = p.Name
	}
	type branch struct {
		o    *pyjson.Ordered
		date string
	}
	out := []branch{}
	for _, x := range nodes {
		n := Map(x)
		t := Map(n["target"])
		bname := getOr(n, "name", "")
		date := getOr(t, "committedDate", "")
		author := Str(Map(t["author"])["name"])
		bs, isStr := n["name"].(string)
		project := ""
		if isStr {
			project = used[bs]
		}
		out = append(out, branch{pyjson.NewOrdered("name", bname, "date", date, "author", author,
			"default", isStr && bs == def, "project", project), pystr.Str(date)})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].date > out[j].date }) // ISO 8601 sorts as text
	branches := make([]*pyjson.Ordered, len(out))
	for i, b := range out {
		branches[i] = b.o
	}
	return helper.Ok("repo", repo, "default", def, "branches", branches), nil
}

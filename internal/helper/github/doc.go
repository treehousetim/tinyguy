// Package github is the account helper's operations from provision.py: the GitHub tokens section, repos, repo_check, default_name, branches, gh_read, repo_from (lines 2583-3245); recheck_everyone is `tinyguy provision github-recheck` (helper.RegisterCommand).
//
// Owner: the "helper-credentials" unit (PORT.md). Each operation registers itself in an init function
// with helper.Register (the name, the Python's READ_ONLY_OPS / UNLOCKED_OPS mode, the
// function).
package github

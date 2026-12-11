package options

// The functions other sections call (PORT.md, "Cross-section API"). Until this section is
// ported they are stubs returning helper.NotPorted; the owner replaces each body, keeping
// its signature (a change is reported, not made).

import (
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/users"
)

// Options is _options: options.json.
func Options(h *helper.Helper) (helper.Dict, error) {
	return nil, helper.NotPorted("options.Options")
}

// SaveOptions is _save_options.
func SaveOptions(h *helper.Helper, d helper.Dict) error {
	return helper.NotPorted("options.SaveOptions")
}

// WriteOptionsEnv is write_options_env: the copy's effective options ->
// ~/.config/tinyguy/serve/<copy>/options.env (theirs). d and facts nil are read.
func WriteOptionsEnv(h *helper.Helper, u *users.User, p config.Project, copyPath string, d, facts helper.Dict) (helper.Dict, error) {
	return nil, helper.NotPorted("options.WriteOptionsEnv")
}

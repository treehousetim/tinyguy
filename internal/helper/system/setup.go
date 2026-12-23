package system

import (
	"encoding/json"
	"time"

	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/mail"
)

// keyExpiry is when this machine's Tailscale key expires: "" when expiry is turned off, nil
// when Tailscale can't tell.
var keyExpiry = func() any {
	_, stdout, _, err := run(10*time.Second, "tailscale", "status", "--json", "--peers=false")
	if err != nil {
		return nil
	}
	return parseKeyExpiry(stdout)
}

func parseKeyExpiry(status string) any {
	var st struct {
		Self *struct{ KeyExpiry string }
	}
	if json.Unmarshal([]byte(status), &st) != nil || st.Self == nil {
		return nil
	}
	return st.Self.KeyExpiry
}

// opSetupGet is what is still to do on a machine after its installation (the front page's
// list, for admins).
func opSetupGet(h *helper.Helper, req helper.Request) (any, error) {
	if _, err := h.Admin(req); err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	var expires any
	if !h.DryRun {
		expires = keyExpiry()
	}
	return helper.Ok("admin", reg.HasActiveAdmin(), "key_expires", expires,
		"mail", mail.Configured(mail.ReadEnv(h.MailEnv)), "catalog", len(c.Catalog) > 0), nil
}

package system

import (
	"os"
	"testing"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

func TestSetupGet(t *testing.T) {
	h, _, _ := setup(t, CONF, nil)
	if _, err := h.Handle(req(member, "op", "setup_get")); !isRefused(err) {
		t.Fatal(err)
	}
	r, err := h.Handle(req(admin, "op", "setup_get"))
	if err != nil {
		t.Fatal(err)
	}
	if got := pyjson.String(r); got != `{"ok": true, "admin": false, "key_expires": null, "mail": false, "catalog": false}` {
		t.Fatal(got)
	}
	h, _, _ = setup(t, CONF, nil)
	load := h.LoadConfig
	h.LoadConfig = func() (*config.Config, error) {
		c, err := load()
		if err == nil {
			c.Catalog = []config.CatalogEntry{{Repo: "example/app"}}
		}
		return c, err
	}
	os.WriteFile(h.MailEnv, []byte("RESEND_API_KEY=x\nMAIL_FROM=a@example.com\nALERTS_TO=b@example.com\n"), 0o600)
	os.WriteFile(h.RegistryPath, []byte(`{"users": [{"login": "pat@example.com", "unix": "pat", "role": "admin", "status": "active"}]}`), 0o600)
	r, err = h.Handle(req(admin, "op", "setup_get"))
	if err != nil {
		t.Fatal(err)
	}
	if got := pyjson.String(r); got != `{"ok": true, "admin": true, "key_expires": null, "mail": true, "catalog": true}` {
		t.Fatal(got)
	}
}

func TestParseKeyExpiry(t *testing.T) {
	for status, want := range map[string]any{
		`{"Self": {"KeyExpiry": "2027-06-01T10:00:00Z"}}`: "2027-06-01T10:00:00Z",
		`{"Self": {"DNSName": "tinyguy."}}`:               "", // expiry turned off: the key is absent
		`{"Self": null}`:                                  nil,
		`not json`:                                        nil,
	} {
		if got := parseKeyExpiry(status); got != want {
			t.Errorf("%s: %v", status, got)
		}
	}
}

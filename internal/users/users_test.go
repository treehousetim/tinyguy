package users

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSuggestAndValidate(t *testing.T) {
	if SuggestUnix("Alice.Smith@example.com") != "alice-smith" || SuggestUnix("9lives@x.com") != "u-9lives" {
		t.Fatal(SuggestUnix("Alice.Smith@example.com"), SuggestUnix("9lives@x.com"))
	}
	bad := []*User{{Login: "not-a-login", Unix: "pat", Role: "member", Status: "invited"},
		{Login: "pat@x.com", Unix: "Pat", Role: "member", Status: "invited"},
		{Login: "pat@x.com", Unix: "root", Role: "member", Status: "invited"},
		{Login: "pat@x.com", Unix: "tinyguy", Role: "member", Status: "invited"},
		{Login: "pat@x.com", Unix: "pat", Role: "god", Status: "invited"},
		{Login: "pat @x.com", Unix: "pat", Role: "member", Status: "invited"}}
	for _, u := range bad {
		if err := Validate(u, "tinyguy"); !IsError(err) {
			t.Errorf("accepted %+v", u)
		}
	}
	if err := Validate(&User{Login: "pat@x.com", Unix: "pat", Role: "member", Status: "active"}, "tinyguy"); err != nil {
		t.Fatal(err)
	}
}

func TestInviteRedeemActivateAndSave(t *testing.T) {
	reg := &Registry{}
	u, code, err := reg.Invite("Pat@example.com", "", "", "tinyguy", 1000)
	if err != nil || u.Login != "pat@example.com" || u.Unix != "pat" || u.Status != "invited" {
		t.Fatal(u, err)
	}
	if len(code) != 32 || strings.Contains(u.InviteHash, code) {
		t.Fatal("only the hash is kept")
	}
	if _, err := reg.Redeem("pat@example.com", "wrong", 1001); err == nil {
		t.Fatal("wrong code")
	}
	if _, err := reg.Redeem("pat@example.com", code, 1000+InviteTTL+1); err == nil {
		t.Fatal("expired")
	}
	if _, err := reg.Redeem("someone@else.org", code, 1001); err == nil {
		t.Fatal("bound to the login")
	}
	if got, err := reg.Redeem("pat@example.com", code, 1001); err != nil || got != u {
		t.Fatal(err)
	}
	reg.Activate("pat@example.com")
	if u.Status != "active" || u.InviteHash != "" {
		t.Fatal("activate")
	}
	if _, _, err := reg.Invite("pat@example.com", "", "", "", 0); err == nil {
		t.Fatal("already set up")
	}
	reg.Path = filepath.Join(t.TempDir(), "users.json")
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(reg.Path)
	if !strings.HasPrefix(string(b), "{\n  \"users\": [\n    {\n      \"login\": \"pat@example.com\",\n      \"unix\": \"pat\",") {
		t.Fatalf("the file's shape: %s", b)
	}
	again, err := Load(reg.Path)
	if err != nil || again.ByLogin("PAT@example.com").Unix != "pat" {
		t.Fatal(err)
	}
	if empty, err := Load(filepath.Join(t.TempDir(), "none.json")); err != nil || len(empty.Users) != 0 {
		t.Fatal("a missing file is an empty list")
	}
}

func TestLastAdminIsProtected(t *testing.T) {
	reg := &Registry{Users: []*User{{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"}}}
	if _, err := reg.Revoke("alice@example.com"); err == nil {
		t.Fatal("revoke")
	}
	if _, err := reg.SetRole("alice@example.com", "member"); err == nil {
		t.Fatal("role")
	}
}

func TestDecide(t *testing.T) {
	reg := &Registry{Users: []*User{
		{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"},
		{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active"},
		{Login: "new@example.com", Unix: "new", Role: "member", Status: "invited"},
		{Login: "gone@example.com", Unix: "gone", Role: "member", Status: "revoked"},
	}}
	d := func(login string) Access { return Decide(login, reg, "alice@example.com", "tinyguy") }
	if a := d("ALICE@example.com"); a.Role != "admin" || a.Unix != "alice" {
		t.Fatal(a)
	}
	if a := d("pat@example.com"); a.Role != "member" || a.Unix != "pat" {
		t.Fatal(a)
	}
	if d("new@example.com").Role != "invited" || d("gone@example.com").Allowed || d("stranger@x.org").Allowed || d("").Allowed {
		t.Fatal("invited, revoked, stranger, nobody")
	}
	empty := &Registry{}
	if a := Decide("alice@example.com", empty, "Alice@example.com", "tinyguy"); !a.Allowed || a.Unix != "tinyguy" || a.Role != "admin" {
		t.Fatal("bootstrap owner", a)
	}
	if Decide("pat@example.com", empty, "alice@example.com", "tinyguy").Allowed {
		t.Fatal("bootstrap: only the owner")
	}
}

func TestInvitationText(t *testing.T) {
	text := InvitationText("tinyguy.example.com", "pat@example.com", "CODE", "", 0)
	if !strings.Contains(text, "https://tinyguy.example.com/welcome?code=CODE") || !strings.Contains(text, "until 48 hours.") {
		t.Fatal(text)
	}
}

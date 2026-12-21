package apiv1_test

import (
	"testing"

	"github.com/treehousetim/tinyguy/internal/apiv1"
)

func TestIdentifyNamesThisTinyGuy(t *testing.T) {
	a := newCopiesAPI(t)
	old := apiv1.Machine
	apiv1.Machine = func() apiv1.MachineInfo {
		return apiv1.MachineInfo{Dashboard: "tinyguy.example.com", Domain: "example.com", Hostname: "tinyguy"}
	}
	t.Cleanup(func() { apiv1.Machine = old })
	st, out := a.call(t, "GET", "/identify", nil, "", "")
	if st != 200 || out["dashboard"] != "tinyguy.example.com" || out["domain"] != "example.com" ||
		out["hostname"] != "tinyguy" || out["mcp_name"] != "tinyguy-example-com" || out["version"] == "" {
		t.Fatal(st, out)
	}
	ro := a.tb.Token("a@x.com", []string{"read"}, "ro", "", 0)
	if st, _ := a.call(t, "GET", "/identify", nil, ro, ""); st != 200 {
		t.Fatal("a read token may ask", st)
	}
}

func TestServerName(t *testing.T) {
	for in, want := range map[string]string{"tinyguy.example.com": "tinyguy-example-com", "box.example.org": "tinyguy-box-example-org",
		"tinyguy.tail1234.ts.net": "tinyguy-tail1234-ts-net", "": "tinyguy"} {
		if got := (apiv1.MachineInfo{Dashboard: in}).ServerName(); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

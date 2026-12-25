package dashboard

// The Printers page's JavaScript (static/printers.js) run in node.

import (
	"os"
	"testing"
)

// The page refreshes its queues every 15 seconds. A form being typed in stays on the page,
// and an error is shown in the form it is about.
func TestAirPrintFormStaysWhileTyping(t *testing.T) {
	dom, err := os.ReadFile("testdata/dom.js")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Opened, Typing, Left, Closed bool
		Value, Error                 string
	}
	runNode(t, string(dom)+`
const location = { hostname: "tinyguy.example.com" };
const queues = [{ name: "Office", info: "", device: "ipp://192.0.2.30/ipp/print", state: "idle", default: true, shared: true, location: "" }];
let down = false;
const fetch = async (path, opts) => {
  const a = path === "/api/printers" && down ? { ok: false, error: "no answer" } : path === "/api/printers" ? { ok: true, manage: true, me: "pat", queues, airprint: [], airprint_names: { Office: "Office @ tinyguy" }, jobs: { active: [], recent: [] } }
    : path === "/api/admin/printers" ? { ok: false, error: "no driver" } : { ok: false, scanners: [] };
  return { ok: a.ok, status: a.ok ? 200 : 400, json: async () => a };
};
const panel = new Node_("section");
panel.setAttribute("id", "printers");
document.body.append(panel);
`+readStatic(t, "accounts.js")+readStatic(t, "printers.js")+`
(async () => {
  await settle();
  const button = (text) => panel.querySelectorAll("button").find((b) => b.textContent === text);
  const refresh = async () => { for (const f of intervals) f(); await settle(); };
  button("Turn on AirPrint").click();
  await settle();
  const form = panel.querySelector("form"), name = form.querySelector("input"), out = {};
  out.Opened = form.isConnected && document.activeElement === name;
  name.value = "Front desk";
  await refresh();
  down = true;
  await refresh();
  down = false;
  out.Typing = form.isConnected;
  form.fire("submit");
  await settle();
  out.Error = form.querySelector(".msg")?.textContent || "";
  document.activeElement = document.body;
  await refresh();
  out.Left = form.isConnected;
  out.Value = name.value;
  button("Cancel").click();
  await settle();
  out.Closed = !form.isConnected;
  console.log(JSON.stringify(out));
})();`, &got)
	if !got.Opened || !got.Typing || !got.Left || !got.Closed || got.Value != "Front desk" || got.Error != "no driver" {
		t.Errorf("%+v", got)
	}
}

package printers

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeCUPS answers as CUPS does and keeps what it was asked.
type fakeCUPS struct {
	asked []*ippMessage
	docs  []string
}

func (f *fakeCUPS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	br := bufio.NewReader(r.Body)
	m, err := readIPP(br)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	doc, _ := io.ReadAll(br)
	f.asked, f.docs = append(f.asked, m), append(f.docs, string(doc))
	ans := ippNew(m.Version, 0, m.ID)
	switch m.Code {
	case ippGetJobAttrs:
		p := map[string]string{"ipp://localhost/jobs/7": "Office", "ipp://localhost/jobs/8": "Private"}[m.text("job-uri")]
		if m.find("job-id") != nil {
			p = "Office"
		}
		if p == "" {
			ans.Code = ippNotFound
			break
		}
		ans.Groups = append(ans.Groups, ippGroup{Tag: groupJob, Attrs: []ippAttr{ippText(tagURI, "job-printer-uri", "ipp://localhost:631/printers/"+p)}})
	case ippGetPrinterAttrs:
		ans.Groups = append(ans.Groups, ippGroup{Tag: 0x04, Attrs: officeAttrs()})
	}
	writeIPP(w, ans, nil)
}

func officeAttrs() []ippAttr {
	return []ippAttr{
		ippText(tagURI, "printer-uri-supported", "ipp://localhost:631/printers/Office"),
		ippText(tagURI, "printer-icons", "http://localhost:631/icons/Office.png"),
		ippText(tagURI, "printer-uuid", "urn:uuid:01234567-89ab-cdef-0123-456789abcdef"),
		ippText(tagMIME, "document-format-supported", "application/octet-stream", "application/pdf", "application/postscript", "image/urf"),
		{Name: "operations-supported", Values: []ippValue{{tagEnum, []byte{0, 0, 0, 2}}, {tagEnum, []byte{0, 0, 0x40, 1}}}},
		ippText(tagKeyword, "urf-supported", "V1.4", "W8", "RS300"),
		ippText(tagKeyword, "sides-supported", "one-sided"),
		ippText(0x41, "printer-info", "R&D <printer>"),
		ippText(0x41, "printer-make-and-model", "Example 100"),
		{Name: "color-supported", Values: []ippValue{{tagBoolean, []byte{0}}}},
	}
}

func newBridge(t *testing.T) (*fakeCUPS, func(path string, m *ippMessage, doc string) *ippMessage) {
	t.Helper()
	f := &fakeCUPS{}
	cups := httptest.NewServer(f)
	t.Cleanup(cups.Close)
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return net.Dial("tcp", cups.Listener.Addr().String())
	}}}
	b := httptest.NewServer(&Bridge{CUPS: c, Enabled: func() ([]string, error) { return []string{"Office"}, nil },
		Named: func(string) string { return "Den printer" }})
	t.Cleanup(b.Close)
	return f, func(path string, m *ippMessage, doc string) *ippMessage {
		t.Helper()
		req, _ := http.NewRequest("POST", b.URL+path, strings.NewReader(string(m.bytes())+doc))
		req.Header.Set("Content-Type", "application/ipp")
		req.Host = "box.local:8631"
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatal(resp.Status)
		}
		ans, err := readIPP(bufio.NewReader(resp.Body))
		if err != nil {
			t.Fatal(err)
		}
		return ans
	}
}

func TestBridgePrints(t *testing.T) {
	f, ask := newBridge(t)
	m := ippNew(0x0200, ippPrintJob, 42, ippText(tagURI, "printer-uri", "ipp://box.local:8631/printers/Private"),
		ippText(tagName, "requesting-user-name", "root"), ippText(tagMIME, "document-format", "image/urf"))
	m.Groups = append(m.Groups, ippGroup{Tag: groupJob, Attrs: []ippAttr{ippInt(tagInteger, "copies", 2)}})
	if ans := ask("/printers/Office", m, "UNIRAST document"); ans.Code != 0 || ans.ID != 42 {
		t.Fatal(ans)
	}
	got := f.asked[0]
	if got.text("printer-uri") != "ipp://localhost/printers/Office" || got.text("requesting-user-name") != "airprint-root" ||
		got.find("copies") == nil || f.docs[0] != "UNIRAST document" {
		t.Fatal(got, f.docs)
	}
}

func TestBridgeRefuses(t *testing.T) {
	urf := ippText(tagMIME, "document-format", "image/urf")
	ps := ippText(tagMIME, "document-format", "application/postscript")
	extra := func(m *ippMessage, g ippGroup) *ippMessage { m.Groups = append(m.Groups, g); return m }
	for name, c := range map[string]struct {
		path string
		m    *ippMessage
		want uint16
	}{
		"a printer AirPrint is off for": {"/printers/Private", ippNew(0x0200, ippPrintJob, 1, urf), ippNotFound},
		"no printer":                    {"/", ippNew(0x0200, ippGetPrinterAttrs, 1), ippNotFound},
		"an admin operation":            {"/printers/Office", ippNew(0x0200, 0x4003, 1), ippBadOp},
		"Print-URI":                     {"/printers/Office", ippNew(0x0200, 0x0003, 1), ippBadOp},
		"PostScript":                    {"/printers/Office", ippNew(0x0200, ippPrintJob, 1, ps), ippBadFormat},
		"no format":                     {"/printers/Office", ippNew(0x0200, ippPrintJob, 1), ippBadFormat},
		"a format of another type":      {"/printers/Office", ippNew(0x0200, ippPrintJob, 1, ippText(tagName, "document-format", "image/urf")), ippBadFormat},
		"two formats":                   {"/printers/Office", ippNew(0x0200, ippPrintJob, 1, urf, ps), ippBadRequest},
		"a format in capitals":          {"/printers/Office", ippNew(0x0200, ippPrintJob, 1, ippText(tagMIME, "Document-Format", "application/postscript"), urf), ippBadRequest},
		"a format in the job's group": {"/printers/Office", extra(ippNew(0x0200, ippCreateJob, 1),
			ippGroup{Tag: groupJob, Attrs: []ippAttr{ps}}), ippBadRequest},
		"a subscription": {"/printers/Office", extra(ippNew(0x0200, ippPrintJob, 1, urf),
			ippGroup{Tag: 0x06, Attrs: []ippAttr{ippText(tagURI, "notify-recipient-uri", "rss://192.0.2.1/x")}}), ippBadRequest},
		"a job on another printer": {"/", ippNew(0x0200, ippCancelJob, 1, ippInt(tagInteger, "job-id", 8)), ippNotFound},
		"no such job":              {"/", ippNew(0x0200, ippCancelJob, 1, ippInt(tagInteger, "job-id", 9)), ippNotFound},
		"no job":                   {"/", ippNew(0x0200, ippCancelJob, 1), ippBadRequest},
	} {
		f, ask := newBridge(t)
		if ans := ask(c.path, c.m, ""); ans.Code != c.want {
			t.Errorf("%s: 0x%04x, want 0x%04x", name, ans.Code, c.want)
		}
		for _, m := range f.asked {
			if m.Code != ippGetJobAttrs {
				t.Errorf("%s: reached CUPS", name)
			}
		}
	}
}

func TestBridgeJobs(t *testing.T) {
	f, ask := newBridge(t)
	if ans := ask("/jobs/7", ippNew(0x0200, ippCancelJob, 1, ippText(tagURI, "job-uri", "ipp://box.local:8631/jobs/7"),
		ippText(tagName, "requesting-user-name", "Pat's phone")), ""); ans.Code != 0 {
		t.Fatal(ans)
	}
	got := f.asked[len(f.asked)-1]
	if got.Code != ippCancelJob || got.find("job-uri") != nil || !bytes.Equal(got.find("job-id").Values[0].Data, []byte{0, 0, 0, 7}) ||
		got.text("requesting-user-name") != "airprint-Pat-s-phone" {
		t.Fatal(got)
	}
}

func TestBridgeAnswer(t *testing.T) {
	_, ask := newBridge(t)
	ans := ask("/printers/Office", ippNew(0x0200, ippGetPrinterAttrs, 1), "")
	if u := ans.text("printer-uri-supported"); u != "ipp://box.local:8631/printers/Office" {
		t.Error(u)
	}
	if n := ans.text("printer-info"); n != "Den printer" {
		t.Error(n)
	}
	if u := ans.text("printer-icons"); u != "http://box.local:8631/icons/Office.png" {
		t.Error(u)
	}
	if fs := ans.texts("document-format-supported"); !slices.Equal(fs, []string{"application/pdf", "image/urf"}) {
		t.Error(fs)
	}
	if n := len(ans.find("operations-supported").Values); n != 1 {
		t.Error(n)
	}
}

func TestBridgeOnlyIPP(t *testing.T) {
	b := &Bridge{}
	for _, r := range []*http.Request{httptest.NewRequest("GET", "/admin", nil), httptest.NewRequest("POST", "/admin/conf", nil)} {
		w := httptest.NewRecorder()
		b.ServeHTTP(w, r)
		if w.Code != 404 {
			t.Error(r.Method, r.URL, w.Code)
		}
	}
	r := httptest.NewRequest("POST", "/printers/Office", strings.NewReader("\x02\x00\x00\x02\x00\x00\x00\x01\x01\x47\xff\xff"))
	r.Header.Set("Content-Type", "application/ipp")
	w := httptest.NewRecorder()
	if b.ServeHTTP(w, r); w.Code != 400 {
		t.Error(w.Code)
	}
}

func TestOnLocalNetwork(t *testing.T) {
	old := localNets
	defer func() { localNets = old }()
	cidr := func(s string) []*net.IPNet { _, n, _ := net.ParseCIDR(s); return []*net.IPNet{n} }
	localNets = func() []localNet {
		return []localNet{{Name: "eth0", Nets: cidr("192.0.2.0/24")}, {Name: "docker0", Nets: cidr("172.17.0.0/16")},
			{Name: "tailscale0", Nets: cidr("100.64.0.0/10")}, {Name: "wg0", PTP: true, Nets: cidr("10.9.0.0/24")}}
	}
	for ip, want := range map[string]bool{"192.0.2.9": true, "127.0.0.1": true, "::ffff:192.0.2.9": true, "198.51.100.1": false,
		"172.17.0.2": false, "100.64.0.5": false, "10.9.0.2": false} {
		if onLocalNetwork(net.ParseIP(ip)) != want {
			t.Error(ip, !want)
		}
	}
}

func TestSetAirPrint(t *testing.T) {
	dir := t.TempDir()
	oldFile, oldDir, oldAttrs, oldUp, oldHost, oldExec, oldLook := AirPrintFile, AvahiDir, printerAttrs, bridgeUp, Hostname, Exec, LookPath
	defer func() {
		AirPrintFile, AvahiDir, printerAttrs, bridgeUp, Hostname, Exec, LookPath = oldFile, oldDir, oldAttrs, oldUp, oldHost, oldExec, oldLook
	}()
	AirPrintFile, AvahiDir = filepath.Join(dir, "airprint.json"), dir
	Hostname = func() (string, error) { return "box.example.com", nil }
	printerAttrs = func(string) (*ippMessage, error) {
		return &ippMessage{Groups: []ippGroup{{Tag: 0x04, Attrs: officeAttrs()}}}, nil
	}
	up := false
	bridgeUp = func() bool { return up }
	var ran []string
	LookPath = func(n string) (string, bool) { return "/usr/bin/" + n, true }
	Exec = func(path string, args []string, _ time.Duration) (Result, error) {
		ran = append(ran, filepath.Base(path)+" "+strings.Join(args, " "))
		return Result{}, nil
	}
	file := filepath.Join(dir, "tinyguy-airprint-Office.service")
	on := func() []string {
		l, err := AirPrintOn()
		if err != nil {
			t.Fatal(err)
		}
		return l
	}

	// The service doesn't start: nothing is left on.
	if err := SetAirPrint("Office", true, "", "alice"); err == nil || len(on()) != 0 {
		t.Fatal(err, on())
	}
	if _, err := os.Stat(file); err == nil || !strings.Contains(ran[len(ran)-1], "disable --now tinyguy-airprint.service") {
		t.Fatal("still announced", ran)
	}
	up, ran = true, nil
	if err := SetAirPrint("Office", true, "", "alice"); err != nil || !slices.Equal(on(), []string{"Office"}) {
		t.Fatal(err, on())
	}
	all := strings.Join(ran, "\n")
	if !strings.Contains(all, "enable --now tinyguy-airprint.service") ||
		!strings.Contains(all, "ufw allow proto tcp from 192.168.0.0/16 to any port 8631 comment tinyguy AirPrint") {
		t.Fatal(all)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var svc struct {
		Name    string `xml:"name"`
		Service struct {
			Port string   `xml:"port"`
			TXT  []string `xml:"txt-record"`
		} `xml:"service"`
	}
	if err := xml.Unmarshal(b, &svc); err != nil {
		t.Fatal(err)
	}
	if svc.Name != "R&D <printer> @ box" || svc.Service.Port != "8631" {
		t.Fatal(svc)
	}
	for _, want := range []string{"rp=printers/Office", "URF=V1.4,W8,RS300", "Color=F", "Duplex=F", "UUID=01234567-89ab-cdef-0123-456789abcdef"} {
		if !slices.Contains(svc.Service.TXT, want) {
			t.Error(want, svc.Service.TXT)
		}
	}
	// Names: kept while off, one printer each, checked, and gone with the queue.
	if err := SetAirPrint("Office", true, " Den & printer ", "alice"); err != nil || announcedName("Office") != "Den & printer" {
		t.Fatal(err, announcedName("Office"))
	}
	if err := SetAirPrint("Lab", true, "den & PRINTER", "alice"); err == nil || !slices.Equal(on(), []string{"Office"}) {
		t.Fatal(err, on())
	}
	for _, bad := range []string{strings.Repeat("x", 64), "two\nlines"} {
		if _, ok := SetAirPrint("Office", true, bad, "alice").(*PrintError); !ok || announcedName("Office") != "Den & printer" {
			t.Error(bad)
		}
	}
	ran = nil
	if err := SetAirPrint("Office", false, "", "alice"); err != nil || len(on()) != 0 {
		t.Fatal(err, on())
	}
	all = strings.Join(ran, "\n")
	if _, err := os.Stat(file); err == nil || !strings.Contains(all, "ufw delete allow proto tcp from fc00::/7 to any port 8631") ||
		!strings.Contains(all, "disable --now tinyguy-airprint.service") {
		t.Fatal(all)
	}
	qs := []Queue{{Name: "Office", Info: "R&D"}, {Name: "Lab"}}
	if n, err := AirPrintNames(qs); err != nil || n["Office"] != "Den & printer" || n["Lab"] != "Lab @ box" {
		t.Fatal(n, err)
	}
	if err := SetAirPrint("Office", true, "", "alice"); err != nil || announcedName("Office") != "Den & printer" {
		t.Fatal(err, announcedName("Office"))
	}
	if err := Remove("Office"); err != nil || len(on()) != 0 || announcedName("Office") != "" {
		t.Fatal(err, on())
	}
	if n, _ := AirPrintNames(qs); n["Office"] != "R&D @ box" {
		t.Fatal(n)
	}
}

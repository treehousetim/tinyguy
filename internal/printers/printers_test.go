package printers

// tests/test_core.py's PrinterTests (the parsers, the checks before anything runs); the
// helper's printers operation is internal/helper/sites's.

import (
	"bytes"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/testenv"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	code := m.Run()
	done()
	os.Exit(code)
}

func TestParsers(t *testing.T) {
	if got := ParseLpstatV("device for Office: ipp://192.0.2.20/ipp/print\n"); !reflect.DeepEqual(got,
		map[string]string{"Office": "ipp://192.0.2.20/ipp/print"}) {
		t.Error(got)
	}
	p := ParseLpstatP("printer Office is idle.  enabled since Thu\n\tDescription: Office printer\n\tLocation: Home\n" +
		"printer Lab now printing Lab-12.  enabled since x\nprinter Old disabled since Mon -\n")
	if *p["Office"] != (State{"idle", "Office printer", "Home"}) || p["Lab"].State != "printing" || p["Old"].State != "disabled" {
		t.Error(p["Office"], p["Lab"], p["Old"])
	}
	j := ParseJobs("Office-7          unknown          184320   Thu 26 Nov 2026 03:23:36 PM CST\n")
	if len(j) != 1 || j[0].ID != "Office-7" || j[0].Queue != "Office" || j[0].User != "unknown" || j[0].Size != 184320 ||
		j[0].When != "Thu 26 Nov 2026 03:23:36 PM CST" {
		t.Error(j)
	}
	f := ParseIppfind("ipp://office-printer.local:631/ipp/print\tOffice printer\toffice-printer.local.\n" +
		"ipp://x;rm -rf /\tEvil\th\n")
	if len(f) != 1 || f[0].URI != "ipp://office-printer.local:631/ipp/print" || f[0].Host != "office-printer.local" {
		t.Error(f)
	}
	s := ParseScanners("device `airscan:e0:Office' is a eSCL Office ip=192.0.2.20\n")
	if !reflect.DeepEqual(s, []Scanner{{"airscan:e0:Office", "eSCL Office ip=192.0.2.20"}}) {
		t.Error(s)
	}
	if got := SuggestedName("HP OfficeJet Pro 9010 series"); got != "HP_OfficeJet_Pro_9010" {
		t.Error(got)
	}
	if got := SuggestedName("!!"); got != "Printer" {
		t.Error(got)
	}
}

// noRun fails the test when anything would run.
func noRun(t *testing.T) func() {
	old := Exec
	Exec = func(path string, args []string, timeout time.Duration) (Result, error) {
		t.Errorf("ran %s %v", path, args)
		return Result{}, nil
	}
	return func() { Exec = old }
}

func TestChecksBeforeRunningAnything(t *testing.T) {
	defer noRun(t)()
	for _, bad := range [][2]string{{"bad name!", "ipp://x/p"}, {"Office", "http://x/p"}, {"Office", "ipp://x/p;reboot"}} {
		if _, ok := Add(bad[0], bad[1], false, "", "").(*PrintError); !ok {
			t.Error(bad)
		}
	}
	for _, job := range []string{"x", "Office-1; rm", ""} {
		if _, ok := Cancel(job).(*PrintError); !ok {
			t.Error(job)
		}
	}
	oldLook := LookPath
	LookPath = func(string) (string, bool) { return "", false }
	defer func() { LookPath = oldLook }()
	sbin = nil
	if _, err := Scan("airscan:x", "Color", 300, "exe"); err == nil {
		t.Error("scanned")
	}
	if _, err := Scan("bad`dev", "Color", 300, "pdf"); err == nil || err.Error() != "no such scanner (is it on?)" {
		t.Error(err)
	}
}

func TestAddRunsLpadmin(t *testing.T) {
	var ran [][]string
	oldExec, oldLook := Exec, LookPath
	defer func() { Exec, LookPath = oldExec, oldLook }()
	LookPath = func(n string) (string, bool) { return "/usr/bin/" + n, true }
	Exec = func(path string, args []string, timeout time.Duration) (Result, error) {
		if strings.HasSuffix(path, "/lpstat") {
			return Result{}, nil
		}
		ran = append(ran, append([]string{path}, args...))
		if strings.HasSuffix(path, "/lp") {
			return Result{Code: 1, Stderr: []byte("lp: one\nlp: The printer or class does not exist.\n")}, nil
		}
		return Result{}, nil
	}
	if err := Add("Office", "ipp://192.0.2.20/ipp/print", true, "Office printer", ""); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"/usr/bin/lpadmin", "-p", "Office", "-E", "-v", "ipp://192.0.2.20/ipp/print", "-m", "everywhere", "-o",
			"printer-is-shared=true", "-D", "Office printer"},
		{"/usr/bin/cupsenable", "Office"}, {"/usr/bin/cupsaccept", "Office"}, {"/usr/bin/lpadmin", "-d", "Office"}}
	if !reflect.DeepEqual(ran, want) {
		t.Error(ran)
	}
	if _, err := TestPage("Office"); err == nil || err.Error() != "lp: The printer or class does not exist." {
		t.Error(err)
	}
}

// An older printer: no driverless format, PCL on port 9100.
const pclPrinter = `+;eth0;IPv4;Example\032100;PDL Printer;local
=;eth0;IPv4;Other;PDL Printer;local;other.local;192.0.2.31;9100;"pdl=application/vnd.hp-PCL,image/urf" "txtvers=1"
=;eth0;IPv4;Example\032100;PDL Printer;local;example-100.local;192.0.2.30;9100;"ty=Example 100" "pdl=application/postscript,application/vnd.hp-PCL" "qtotal=1"
=;eth0;IPv4;Laser;PDL Printer;local;ps.local;192.0.2.32;9100;"pdl=application/postscript"
`

func TestParsePCL(t *testing.T) {
	for host, want := range map[string]string{"example-100.local": "socket://example-100.local:9100", "Example-100.local.": "socket://Example-100.local:9100",
		"192.0.2.30": "socket://192.0.2.30:9100", "other.local": "", "ps.local": "", "none.local": "", "": ""} {
		if got := ParsePCL(pclPrinter, host); got != want {
			t.Error(host, got)
		}
	}
}

func TestAddWithoutDriverless(t *testing.T) {
	oldExec, oldLook := Exec, LookPath
	defer func() { Exec, LookPath = oldExec, oldLook }()
	LookPath = func(n string) (string, bool) { return "/usr/bin/" + n, true }
	var ran []string
	Exec = func(path string, args []string, timeout time.Duration) (Result, error) {
		cmd := strings.TrimPrefix(path, "/usr/bin/") + " " + strings.Join(args, " ")
		switch {
		case cmd == "lpstat -v":
			return Result{Stdout: []byte("device for Lab: ipp://192.0.2.40/ipp/print\n")}, nil
		case strings.HasPrefix(cmd, "lpstat"), strings.HasPrefix(cmd, "lpoptions"):
			return Result{}, nil
		case strings.HasPrefix(cmd, "avahi-browse"):
			return Result{Stdout: []byte(pclPrinter)}, nil
		}
		ran = append(ran, cmd)
		if strings.Contains(cmd, "everywhere") {
			return Result{Code: 1, Stderr: []byte("lpadmin: Printer does not support required IPP attributes or document formats.\n")}, nil
		}
		return Result{}, nil
	}
	if err := Add("Old", "ipp://example-100.local:631/abc", false, "", ""); err != nil {
		t.Fatal(err)
	}
	want := []string{"lpadmin -p Old -E -v ipp://example-100.local:631/abc -m everywhere -o printer-is-shared=true", "lpadmin -x Old",
		"lpadmin -p Old -E -v socket://example-100.local:9100 -m drv:///sample.drv/generpcl.ppd -o printer-is-shared=true",
		"cupsenable Old", "cupsaccept Old"}
	if !reflect.DeepEqual(ran, want) {
		t.Error(ran)
	}
	// Neither driverless nor PCL: CUPS's reason, and no queue left behind.
	ran = nil
	if err := Add("PS", "ipp://ps.local:631/abc", false, "", ""); err == nil || !strings.Contains(err.Error(), "does not support") ||
		len(ran) != 2 || ran[1] != "lpadmin -x PS" {
		t.Error(err, ran)
	}
	// A queue that is already there is left alone.
	ran = nil
	if err := Add("lab", "ipp://example-100.local:631/abc", false, "", ""); err == nil || len(ran) != 0 {
		t.Error(err, ran)
	}
}

func TestCommand(t *testing.T) {
	defer noRun(t)()
	var out, errb bytes.Buffer
	if code := Main([]string{"nope"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "invalid choice: 'nope'") {
		t.Error(code, errb.String())
	}
	errb.Reset()
	if code := Main([]string{"add"}, &out, &errb); code != 1 || errb.String() != "printers: list index out of range\n" {
		t.Error(code, errb.String())
	}
	errb.Reset()
	if code := Main([]string{"cancel", "x"}, &out, &errb); code != 1 || errb.String() != "printers: no such job\n" {
		t.Error(code, errb.String())
	}
	errb.Reset()
	if code := Main([]string{"scan", "x", "--resolution", "lots"}, &out, &errb); code != 2 ||
		!strings.Contains(errb.String(), "invalid int value: 'lots'") {
		t.Error(code, errb.String())
	}
}

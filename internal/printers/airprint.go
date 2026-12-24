package printers

// AirPrint on the local network, a switch for each printer, off until an admin turns it on.
//
// AirPrintFile (root, 644) lists the printers it is on for and their names; no file is none. It isn't
// config.toml, so turning it on never gives config.toml a key the release before doesn't
// know. While the list has a printer, the machine has:
//
//	tinyguy-airprint.service        the bridge (bridge.go), on BridgePort
//	a ufw rule for each of lanRanges   lets private addresses reach that port
//	AvahiDir/tinyguy-airprint-<name>.service   announces the printer (one file a printer)
//
// Turning the last printer off stops the service and deletes the rules and the files.

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

var (
	// AirPrintFile lists the printers AirPrint is on for.
	AirPrintFile = env("TINYGUY_AIRPRINT", "/var/lib/tinyguy/airprint.json")
	// AvahiDir is where Avahi reads the services it announces.
	AvahiDir = env("TINYGUY_AVAHI_SERVICES", "/etc/avahi/services")
	// CUPSSocket is CUPS's socket on this machine.
	CUPSSocket = env("TINYGUY_CUPS_SOCKET", "/run/cups/cups.sock")
)

const (
	bridgeUnit  = "tinyguy-airprint.service"
	avahiPrefix = "tinyguy-airprint-"
)

// lanRanges are the addresses the firewall lets reach the bridge: private and link-local
// ones. The bridge also checks that the address is on a network the machine is on.
var lanRanges = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fe80::/10", "fc00::/7"}

var airPrintMu sync.Mutex

type airPrintState struct {
	Printers  []string          `json:"printers"`
	Names     map[string]string `json:"names,omitempty"` // the AirPrint names admins chose, kept while it is off
	ChangedBy string            `json:"changed_by,omitempty"`
	ChangedAt int64             `json:"changed_at,omitempty"`
}

func readAirPrint() (airPrintState, error) {
	st := airPrintState{Printers: []string{}, Names: map[string]string{}}
	b, err := os.ReadFile(AirPrintFile)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	var in airPrintState
	if err := json.Unmarshal(b, &in); err != nil {
		return st, fmt.Errorf("%s: %w", AirPrintFile, err)
	}
	for _, n := range in.Printers {
		if QueueRE.MatchString(n) {
			st.Printers = append(st.Printers, n)
		}
	}
	for q, as := range in.Names {
		st.Names[q] = as
	}
	return st, nil
}

// AirPrintOn is the printers AirPrint is on for.
func AirPrintOn() ([]string, error) {
	st, err := readAirPrint()
	return st.Printers, err
}

// AirPrintNames is the name each queue has, or would have, on AirPrint.
func AirPrintNames(qs []Queue) (map[string]string, error) {
	st, err := readAirPrint()
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, q := range qs {
		if out[q.Name] = st.Names[q.Name]; out[q.Name] == "" {
			if out[q.Name], err = defaultAirPrintName(q.Name, q.Info); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// airPrintNameMax is the most bytes Bonjour takes in a name.
const airPrintNameMax = 63

// defaultAirPrintName is a printer's name until an admin gives it another: its description
// and the machine.
func defaultAirPrintName(name, info string) (string, error) {
	if info == "" {
		info = name
	}
	host, err := Hostname()
	if err != nil {
		return "", err
	}
	host, _, _ = strings.Cut(host, ".")
	at := clip(" @ "+host, airPrintNameMax)
	return clip(info, airPrintNameMax-len(at)) + at, nil
}

func checkAirPrintName(as string) error {
	if len(as) > airPrintNameMax {
		return fail("an AirPrint name is at most 63 characters (fewer with accents or emoji)")
	}
	if !utf8.ValidString(as) || strings.ContainsFunc(as, unicode.IsControl) {
		return fail("an AirPrint name is one line of text")
	}
	return nil
}

// writeRoot writes a file others can read, in one step.
func writeRoot(path string, data []byte) error {
	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func writeAirPrint(st airPrintState) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return writeRoot(AirPrintFile, append(b, '\n'))
}

// SetAirPrint turns AirPrint on or off for a printer (root). as is the name it is announced
// under; "" keeps the one it has. Turning it on again changes the name. A printer that can't
// be turned on leaves everything as it was.
func SetAirPrint(name string, on bool, as, by string) error {
	if _, err := queue(name); err != nil {
		return err
	}
	as = strings.TrimSpace(as)
	if err := checkAirPrintName(as); err != nil {
		return err
	}
	airPrintMu.Lock()
	defer airPrintMu.Unlock()
	was, err := readAirPrint()
	if err != nil {
		return err
	}
	st := airPrintState{Names: maps.Clone(was.Names), ChangedBy: by, ChangedAt: time.Now().Unix(),
		Printers: slices.DeleteFunc(slices.Clone(was.Printers), func(n string) bool { return n == name })}
	if !on {
		return airPrintOff(name, st)
	}
	info, err := printerAttrs(name)
	if err != nil {
		return err
	}
	def, err := defaultAirPrintName(name, info.text("printer-info"))
	if err != nil {
		return err
	}
	if as == "" {
		as = st.Names[name]
	}
	if as == "" || as == def {
		as = def
		delete(st.Names, name)
	} else {
		st.Names[name] = as
	}
	for _, n := range st.Printers {
		if strings.EqualFold(announcedName(n), as) {
			return fail("AirPrint is already on for another printer with that name (" + n + ")")
		}
	}
	text, err := avahiService(name, as, info)
	if err != nil {
		return err
	}
	if st, err := os.Stat(AvahiDir); err != nil || !st.IsDir() {
		return fail("Avahi isn't installed (dev upgrade installs it)")
	}
	st.Printers = append(st.Printers, name)
	slices.Sort(st.Printers)
	if err := writeAirPrint(st); err != nil {
		return err
	}
	if err = openBridge(); err == nil {
		err = writeRoot(avahiFile(name), text) // announced once it can be reached
	}
	if err != nil {
		undo := writeAirPrint(was)
		if len(was.Printers) == 0 {
			undo = errors.Join(undo, closeBridge())
		}
		if undo != nil {
			slog.Error("airprint: " + undo.Error())
		}
	}
	return err
}

// airPrintOff stops announcing a printer; st is the list without it.
func airPrintOff(name string, st airPrintState) error {
	if err := writeAirPrint(st); err != nil {
		return err
	}
	if err := os.Remove(avahiFile(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if len(st.Printers) == 0 {
		return closeBridge()
	}
	return nil
}

// forgetAirPrint turns AirPrint off for a queue that was removed, and drops its name.
func forgetAirPrint(name string) error {
	airPrintMu.Lock()
	defer airPrintMu.Unlock()
	st, err := readAirPrint()
	if err != nil {
		return err
	}
	on := slices.Contains(st.Printers, name)
	if !on && st.Names[name] == "" {
		return nil
	}
	delete(st.Names, name)
	if !on {
		return writeAirPrint(st)
	}
	st.Printers = slices.DeleteFunc(st.Printers, func(n string) bool { return n == name })
	return airPrintOff(name, st)
}

// announcedName is the name a printer is announced under, or "" when it isn't.
func announcedName(name string) string {
	b, err := os.ReadFile(avahiFile(name))
	if err != nil {
		return ""
	}
	var svc struct {
		Name string `xml:"name"`
	}
	if xml.Unmarshal(b, &svc) != nil {
		return ""
	}
	return svc.Name
}

func avahiFile(name string) string { return filepath.Join(AvahiDir, avahiPrefix+name+".service") }

func ufwRule(from string) []string {
	return []string{"allow", "proto", "tcp", "from", from, "to", "any", "port", strconv.Itoa(BridgePort)}
}

// bridgeUp waits until the bridge answers (tests: a fake).
var bridgeUp = func() bool {
	for range 25 {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", BridgePort), time.Second)
		if err == nil {
			c.Close()
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

func openBridge() error {
	if _, err := run([]string{"systemctl", "enable", "--now", bridgeUnit}, 60*time.Second, true); err != nil {
		return err
	}
	if !bridgeUp() {
		return fail("the AirPrint service didn't start (journalctl -u " + bridgeUnit + ")")
	}
	if _, err := tool("ufw"); err != nil {
		return nil // no firewall to open
	}
	for _, from := range lanRanges {
		// ufw refuses an IPv6 rule on a machine where it is set to IPv4 only.
		if _, err := run(append(append([]string{"ufw"}, ufwRule(from)...), "comment", "tinyguy AirPrint"), 30*time.Second,
			!strings.Contains(from, ":")); err != nil {
			return err
		}
	}
	return nil
}

func closeBridge() error {
	var errs []error
	if _, err := tool("ufw"); err == nil {
		for _, from := range lanRanges {
			_, err := run(append([]string{"ufw", "delete"}, ufwRule(from)...), 30*time.Second, !strings.Contains(from, ":"))
			errs = append(errs, err)
		}
	}
	_, err := run([]string{"systemctl", "disable", "--now", bridgeUnit}, 60*time.Second, true)
	return errors.Join(append(errs, err)...)
}

// printerAttrs asks CUPS about a printer (tests: a fake).
var printerAttrs = func(name string) (*ippMessage, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	m, _, closer, err := askCUPS(ctx, cupsClient(), "/printers/"+name, ippNew(0x0101, ippGetPrinterAttrs, 1,
		ippText(tagURI, "printer-uri", cupsPrinterURI(name))), nil)
	if err != nil {
		return nil, fail("CUPS didn't answer: " + err.Error())
	}
	closer.Close()
	if m.Code == ippNotFound {
		return nil, fail("there is no print queue called " + name)
	}
	if m.Code >= 0x0100 {
		return nil, fail(fmt.Sprintf("CUPS refused to describe the printer (0x%04x)", m.Code))
	}
	return m, nil
}

// Hostname is this machine's name (tests: a fake).
var Hostname = os.Hostname

// avahiService is the file that announces a printer as an AirPrint printer called as: Bonjour's
// _ipp._tcp with the _universal subtype phones look for.
func avahiService(name, as string, p *ippMessage) ([]byte, error) {
	urf := strings.Join(p.texts("urf-supported"), ",")
	if urf == "" || !slices.Contains(p.texts("document-format-supported"), "image/urf") {
		return nil, fail("CUPS can't convert AirPrint documents for this printer")
	}
	model := p.text("printer-make-and-model")
	tf := func(b bool) string {
		if b {
			return "T"
		}
		return "F"
	}
	txt := []string{"txtvers=1", "qtotal=1", "rp=printers/" + name, "ty=" + as, "note=" + p.text("printer-location"),
		"product=(" + model + ")", "pdl=" + strings.Join(bridgeFormats, ","), "URF=" + urf,
		"Color=" + tf(p.yes("color-supported")), "Duplex=" + tf(slices.Contains(p.texts("sides-supported"), "two-sided-long-edge")),
		"UUID=" + strings.TrimPrefix(p.text("printer-uuid"), "urn:uuid:")}
	var b bytes.Buffer
	esc := func(s string, most int) string {
		var e bytes.Buffer
		xml.EscapeText(&e, []byte(clip(s, most)))
		return e.String()
	}
	b.WriteString("<?xml version=\"1.0\" standalone=\"no\"?>\n<!DOCTYPE service-group SYSTEM \"avahi-service.dtd\">\n")
	b.WriteString("<!-- Written by Tiny Guy while AirPrint is on for this printer (docs/PRINTERS.md). -->\n<service-group>\n")
	fmt.Fprintf(&b, "  <name>%s</name>\n", esc(as, airPrintNameMax))
	fmt.Fprintf(&b, "  <service>\n    <type>_ipp._tcp</type>\n    <subtype>_universal._sub._ipp._tcp</subtype>\n    <port>%d</port>\n", BridgePort)
	for _, t := range txt {
		fmt.Fprintf(&b, "    <txt-record>%s</txt-record>\n", esc(t, 255))
	}
	b.WriteString("  </service>\n</service-group>\n")
	return b.Bytes(), nil
}

// clip is s in at this many bytes, without a partial character.
func clip(s string, most int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= most {
		return s
	}
	for most > 0 && !utf8.RuneStart(s[most]) {
		most--
	}
	return s[:most]
}

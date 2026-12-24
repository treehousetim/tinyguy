package printers

// The AirPrint bridge (tinyguy-airprint.service, `tinyguy airprint-bridge`): the one part of
// Tiny Guy the local network reaches, and only while AirPrint is on for a printer
// (airprint.go). CUPS itself answers only the tailnet. The bridge:
//
//   - closes a connection from any address that isn't on one of the machine's local networks
//     (Tailscale's and Docker's interfaces don't count);
//   - knows only the printers AirPrint is on for, and only the operations a phone or computer
//     needs to print (bridgeOps); anything else is refused and never reaches CUPS;
//   - takes only the document formats in bridgeFormats, so nobody on the local network can
//     send a PostScript program or have CUPS guess a file's type;
//   - refuses a request CUPS could read differently (plainRequest);
//   - replaces the printer address and the sender's name in every request. The name is
//     "airprint-" and the one the device gave, so a device can't pass for someone with an
//     account here;
//   - answers about a job, or cancels it, only when it is on such a printer. CUPS then lets
//     only the job's sender cancel it; the name is what the device says it is.
//
// It runs without root, as an account systemd makes for it.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
)

// BridgePort is the port the bridge listens on.
const BridgePort = 8631

// bridgeMaxBody is the most a request may send.
const bridgeMaxBody = 512 << 20

var bridgeOps = map[uint16]bool{ippPrintJob: true, ippValidateJob: true, ippCreateJob: true, ippSendDocument: true,
	ippCancelJob: true, ippGetJobAttrs: true, ippGetJobs: true, ippGetPrinterAttrs: true, ippCloseJob: true}

// jobOps name a job rather than a printer.
var jobOps = map[uint16]bool{ippSendDocument: true, ippCancelJob: true, ippGetJobAttrs: true, ippCloseJob: true}

var bridgeFormats = []string{"application/pdf", "image/jpeg", "image/pwg-raster", "image/urf"}

var (
	printerPathRE = regexp.MustCompile(`^/printers/([A-Za-z0-9][A-Za-z0-9_-]{0,62})$`)
	jobURIRE      = regexp.MustCompile(`^ipps?://[^/]+/jobs/([0-9]{1,9})$`)
	hostRE        = regexp.MustCompile(`^([A-Za-z0-9.-]{1,253}|\[[0-9A-Fa-f:.]{2,45}\])(:[0-9]{1,5})?$`)
	localURIRE    = regexp.MustCompile(`^(ipp|http)s?://localhost(:[0-9]+)?(/.*)?$`)
	senderRE      = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
)

// Bridge passes print requests on to CUPS.
type Bridge struct {
	CUPS    *http.Client             // reaches CUPS whatever the address (cupsClient)
	Enabled func() ([]string, error) // the printers AirPrint is on for
	Named   func(string) string      // the name one is announced under
}

// cupsClient talks to CUPS over its socket on this machine.
func cupsClient() *http.Client {
	return &http.Client{Transport: &http.Transport{DisableCompression: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", CUPSSocket)
		}}}
}

// askCUPS sends a message, with a document after it if doc isn't nil, and reads the answer's
// attributes; the caller reads the rest from the body and closes it.
func askCUPS(ctx context.Context, c *http.Client, path string, m *ippMessage, doc io.Reader) (*ippMessage, *bufio.Reader, io.Closer, error) {
	var body io.Reader = bytes.NewReader(m.bytes())
	if doc != nil {
		body = io.MultiReader(body, doc)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost"+path, body)
	if err != nil {
		return nil, nil, nil, err
	}
	req.Header.Set("Content-Type", "application/ipp")
	resp, err := c.Do(req)
	if err != nil {
		return nil, nil, nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, nil, nil, fmt.Errorf("CUPS answered %s", resp.Status)
	}
	br := bufio.NewReader(resp.Body)
	ans, err := readIPP(br)
	if err != nil {
		resp.Body.Close()
		return nil, nil, nil, err
	}
	return ans, br, resp.Body, nil
}

func cupsPrinterURI(name string) string { return "ipp://localhost/printers/" + name }

func (b *Bridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/ipp" {
		http.NotFound(w, r)
		return
	}
	body := bufio.NewReader(http.MaxBytesReader(w, r.Body, bridgeMaxBody))
	m, err := readIPP(body)
	if err != nil || len(m.Groups) == 0 || m.Groups[0].Tag != groupOperation {
		http.Error(w, "not an IPP request", http.StatusBadRequest)
		return
	}
	refuse := func(status uint16) { writeIPP(w, ippNew(m.Version, status, m.ID), nil) }
	if !plainRequest(m) {
		refuse(ippBadRequest)
		return
	}
	if !bridgeOps[m.Code] {
		refuse(ippBadOp)
		return
	}
	on, err := b.Enabled()
	if err != nil {
		slog.Error("airprint: " + err.Error())
		refuse(ippInternal)
		return
	}
	op := &m.Groups[0]
	sender := bridgeSender(opText(op, "requesting-user-name"))
	name := ""
	if p := printerPathRE.FindStringSubmatch(r.URL.Path); p != nil {
		name = p[1]
	}
	attrs := []ippAttr{}
	if jobOps[m.Code] {
		job, ok := requestJob(op)
		if !ok {
			refuse(ippBadRequest)
			return
		}
		of, err := b.jobPrinter(r.Context(), job)
		if err != nil {
			slog.Error("airprint: " + err.Error())
			refuse(ippUnavailable)
			return
		}
		if of == "" || (name != "" && name != of) {
			refuse(ippNotFound)
			return
		}
		name = of
		attrs = append(attrs, ippInt(tagInteger, "job-id", job))
	}
	if name == "" || !slices.Contains(on, name) {
		refuse(ippNotFound)
		return
	}
	var doc io.Reader
	if m.Code == ippPrintJob || m.Code == ippSendDocument {
		doc = body
	}
	if format := opAttr(op, "document-format"); (format == nil && doc != nil) || (format != nil &&
		(len(format.Values) != 1 || format.Values[0].Tag != tagMIME || !slices.Contains(bridgeFormats, format.Values[0].text()))) {
		refuse(ippBadFormat)
		return
	}
	// CUPS reads the first attribute of a name, so these come first, right after the charset
	// and the language.
	out := ippNew(m.Version, m.Code, m.ID, append([]ippAttr{ippText(tagURI, "printer-uri", cupsPrinterURI(name))},
		append(attrs, ippText(tagName, "requesting-user-name", sender))...)...)
	for _, a := range op.Attrs {
		switch a.Name {
		case "attributes-charset", "attributes-natural-language", "printer-uri", "job-uri", "job-id", "requesting-user-name", "requesting-user-uri":
		default:
			out.Groups[0].Attrs = append(out.Groups[0].Attrs, a)
		}
	}
	out.Groups = append(out.Groups, m.Groups[1:]...)
	ans, rest, closer, err := askCUPS(r.Context(), b.CUPS, "/printers/"+name, out, doc)
	if err != nil {
		slog.Error("airprint: " + err.Error())
		refuse(ippUnavailable)
		return
	}
	defer closer.Close()
	if doc != nil || m.Code == ippCreateJob {
		slog.Info("airprint", "printer", name, "operation", fmt.Sprintf("0x%04x", m.Code), "status", fmt.Sprintf("0x%04x", ans.Code),
			"from", r.RemoteAddr, "sender", sender)
	}
	bridgeAnswer(ans, bridgeHost(r), b.Named(name))
	writeIPP(w, ans, rest)
}

func writeIPP(w http.ResponseWriter, m *ippMessage, rest io.Reader) {
	w.Header().Set("Content-Type", "application/ipp")
	w.Write(m.bytes())
	if rest != nil {
		io.Copy(w, rest)
	}
}

// plainRequest says whether a request is one group about the operation and at most one about
// the job, with each name once and in lower case. CUPS ignores case and may read a later
// attribute of the same name, so anything else could mean one thing here and another there.
// A subscription group could make CUPS send notices to an address the device chose.
func plainRequest(m *ippMessage) bool {
	if len(m.Groups) > 2 || (len(m.Groups) == 2 && m.Groups[1].Tag != groupJob) {
		return false
	}
	seen := map[string]bool{}
	for i, g := range m.Groups {
		for _, a := range g.Attrs {
			if seen[a.Name] || a.Name != strings.ToLower(a.Name) || strings.HasPrefix(a.Name, "notify-") ||
				(i > 0 && a.Name == "document-format") {
				return false
			}
			seen[a.Name] = true
		}
	}
	return true
}

func opAttr(g *ippGroup, name string) *ippAttr {
	for i := range g.Attrs {
		if g.Attrs[i].Name == name {
			return &g.Attrs[i]
		}
	}
	return nil
}

func opText(g *ippGroup, name string) string {
	if a := opAttr(g, name); a != nil {
		return a.Values[0].text()
	}
	return ""
}

// requestJob is the job a request names, by number or by address.
func requestJob(g *ippGroup) (uint32, bool) {
	if a := opAttr(g, "job-id"); a != nil && a.Values[0].Tag == tagInteger && len(a.Values[0].Data) == 4 {
		n := binary.BigEndian.Uint32(a.Values[0].Data)
		return n, n > 0
	}
	if u := jobURIRE.FindStringSubmatch(opText(g, "job-uri")); u != nil {
		var n uint32
		fmt.Sscan(u[1], &n)
		return n, n > 0
	}
	return 0, false
}

// jobPrinter is the printer a job is on, or "" when CUPS has no such job.
func (b *Bridge) jobPrinter(ctx context.Context, job uint32) (string, error) {
	ans, _, closer, err := askCUPS(ctx, b.CUPS, "/jobs/", ippNew(0x0101, ippGetJobAttrs, 1,
		ippText(tagURI, "job-uri", fmt.Sprintf("ipp://localhost/jobs/%d", job)),
		ippText(tagName, "requesting-user-name", bridgeSender("")),
		ippText(tagKeyword, "requested-attributes", "job-printer-uri")), nil)
	if err != nil {
		return "", err
	}
	closer.Close()
	if ans.Code == ippNotFound || ans.Code == ippNotPossible {
		return "", nil
	}
	uri := ans.text("job-printer-uri")
	i := strings.Index(uri, "/printers/")
	if ans.Code >= 0x0100 || i < 0 {
		return "", nil
	}
	return uri[i+len("/printers/"):], nil
}

// bridgeSender is the name CUPS gets for the device that prints.
func bridgeSender(name string) string {
	name = strings.Trim(senderRE.ReplaceAllString(name, "-"), "-.")
	if len(name) > 40 {
		name = name[:40]
	}
	if name == "" {
		return "airprint"
	}
	return "airprint-" + name
}

// bridgeHost is the address the device reached the bridge at, with the port.
func bridgeHost(r *http.Request) string {
	m := hostRE.FindStringSubmatch(r.Host)
	if m == nil {
		if a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
			return a.String()
		}
		return fmt.Sprintf("localhost:%d", BridgePort)
	}
	if m[2] == "" {
		return fmt.Sprintf("%s:%d", m[1], BridgePort)
	}
	return r.Host
}

// bridgeAnswer makes CUPS's answer the bridge's: its addresses point at the bridge, the
// printer has its AirPrint name, and it lists the operations and formats the bridge takes.
func bridgeAnswer(m *ippMessage, host, as string) {
	for g := range m.Groups {
		attrs := m.Groups[g].Attrs
		for i := range attrs {
			a := &attrs[i]
			for j, v := range a.Values {
				if v.Tag == tagURI {
					if u := localURIRE.FindStringSubmatch(string(v.Data)); u != nil {
						a.Values[j].Data = []byte(u[1] + "://" + host + u[3])
					}
				}
			}
			switch a.Name {
			case "printer-info", "printer-dns-sd-name":
				if as != "" {
					a.Values = []ippValue{{a.Values[0].Tag, []byte(as)}}
				}
			case "document-format-supported":
				keep(a, func(v ippValue) bool { return slices.Contains(bridgeFormats, string(v.Data)) })
			case "operations-supported":
				keep(a, func(v ippValue) bool {
					return len(v.Data) == 4 && bridgeOps[uint16(binary.BigEndian.Uint32(v.Data))]
				})
			}
		}
	}
}

// keep drops the values ok refuses, unless it refuses them all: an attribute needs a value.
func keep(a *ippAttr, ok func(ippValue) bool) {
	var vs []ippValue
	for _, v := range a.Values {
		if ok(v) {
			vs = append(vs, v)
		}
	}
	if len(vs) > 0 {
		a.Values = vs
	}
}

// ---------------------------------------------------------------- who may connect

// localNet is one interface and the networks it is on.
type localNet struct {
	Name string
	PTP  bool
	Nets []*net.IPNet
}

var localNets = func() []localNet {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []localNet
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 {
			continue
		}
		n := localNet{Name: i.Name, PTP: i.Flags&net.FlagPointToPoint != 0}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				n.Nets = append(n.Nets, ipn)
			}
		}
		out = append(out, n)
	}
	return out
}

// onLocalNetwork says whether ip is on one of the machine's local networks, or is the
// machine itself.
func onLocalNetwork(ip net.IP) bool {
	if ip.IsLoopback() {
		return true
	}
	for _, n := range localNets() {
		if n.PTP || strings.HasPrefix(n.Name, "tailscale") || strings.HasPrefix(n.Name, "docker") ||
			strings.HasPrefix(n.Name, "br-") || strings.HasPrefix(n.Name, "veth") || strings.HasPrefix(n.Name, "virbr") {
			continue
		}
		for _, ipn := range n.Nets {
			if ipn.Contains(ip) {
				return true
			}
		}
	}
	return false
}

// localListener closes connections from anywhere but the local networks.
type localListener struct{ net.Listener }

func (l localListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if a, ok := c.RemoteAddr().(*net.TCPAddr); ok && onLocalNetwork(a.IP) {
			return c, nil
		}
		c.Close()
	}
}

// ServeBridge runs the bridge until it fails.
func ServeBridge() error {
	l, err := net.Listen("tcp", fmt.Sprintf(":%d", BridgePort))
	if err != nil {
		return err
	}
	s := &http.Server{Handler: &Bridge{CUPS: cupsClient(), Enabled: AirPrintOn, Named: announcedName}, ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 32 << 10}
	return s.Serve(localListener{l})
}

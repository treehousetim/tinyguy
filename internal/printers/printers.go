package printers

// Printers and scanners on the box's local network (docs/PRINTERS.md).
//
// Printing is CUPS: queues are driverless (IPP Everywhere / AirPrint, `-m everywhere`), so a
// printer from the last decade needs no driver. Scanning is SANE with sane-airscan (eSCL /
// WSD): driverless too. Reading (queues, jobs, what's on the network, scanners) works as
// any account; changing queues needs root (the account helper, or `sudo dev printers`).
//
//	tinyguy printers queues | jobs | discover | scanners
//	tinyguy printers add <name> <uri> [--default] [--info TEXT] [--location TEXT]   (root)
//	tinyguy printers remove|default|test <name>                                   (root)
//	tinyguy printers cancel <job-id>                                              (root)
//	tinyguy printers airprint [<name> on|off [<AirPrint name>]]   AirPrint on the local network (root)
//	tinyguy printers scan <device> [--mode Color|Gray] [--resolution 300] [--format pdf] > file

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/color"
	"image/jpeg"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/pystr"
)

// pySpace is Python's \s for str (Unicode whitespace), for a regexp character class: Go's
// \s is ASCII only.
const pySpace = `\t\n\x{0b}\f\r \x{1c}-\x{1f}\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}`

var (
	QueueRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$`)
	URIRE     = regexp.MustCompile(`^(ipps?|dnssd)://[^` + pySpace + `'"` + "`" + `;&|<>]{1,300}$`)
	JobRE     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}-[0-9]{1,9}$`)
	ScannerRE = regexp.MustCompile(`^[A-Za-z0-9][^\n\r\x00` + "`" + `$;&|<>]{0,200}$`)
)

var (
	Modes       = []string{"Color", "Gray"}
	Resolutions = []int{75, 100, 150, 200, 300, 600}
	// Formats are the scan formats and their content types.
	Formats = map[string]string{"pdf": "application/pdf", "jpeg": "image/jpeg", "png": "image/png"}
)

const TestPageFile = "/usr/share/cups/data/testprint"

var sbin = []string{"/usr/sbin", "/sbin"}

// PrintError is a printing or scanning step that failed or was refused; the message is
// for the person.
type PrintError struct{ Msg string }

func (e *PrintError) Error() string { return e.Msg }

// TypeName names the error as the Python does.
func (e *PrintError) TypeName() string { return "PrintError" }

func fail(msg string) error { return &PrintError{msg} }

// LookPath is shutil.which (tests: a fake).
var LookPath = func(name string) (string, bool) {
	p, err := exec.LookPath(name)
	return p, err == nil
}

func tool(name string) (string, error) {
	if p, ok := LookPath(name); ok {
		return p, nil
	}
	for _, d := range sbin {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fail(name + " isn't installed (dev upgrade installs it)")
}

// Result is a finished command's exit code and output.
type Result struct {
	Code           int
	Stdout, Stderr []byte
}

// Out is the command's output as text (undecodable bytes replaced).
func (r Result) Out() string { return strings.ToValidUTF8(string(r.Stdout), "�") }

// Exec runs a program with a timeout (tests: a fake). path is the program found by tool.
var Exec = func(path string, args []string, timeout time.Duration) (Result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return Result{}, context.DeadlineExceeded
	}
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		return Result{}, err
	}
	return Result{Code: cmd.ProcessState.ExitCode(), Stdout: out.Bytes(), Stderr: errb.Bytes()}, nil
}

// run runs args[0] (found on PATH or in sbin); with check, a nonzero exit is a PrintError
// with the last line it wrote to stderr.
func run(args []string, timeout time.Duration, check bool) (Result, error) {
	path, err := tool(args[0])
	if err != nil {
		return Result{}, err
	}
	r, err := Exec(path, args[1:], timeout)
	if errors.Is(err, context.DeadlineExceeded) {
		return Result{}, fail(args[0] + " took too long")
	}
	if err != nil {
		return Result{}, err
	}
	if check && r.Code != 0 {
		lines := pystr.SplitLines(pystr.Strip(strings.ToValidUTF8(string(r.Stderr), "�")), false)
		last := args[0] + " failed"
		if len(lines) > 0 {
			last = lines[len(lines)-1]
		}
		return Result{}, fail(pystr.Head(last, 300))
	}
	return r, nil
}

// out is a reading command's output as text, whatever its exit status (check=False).
func out(args []string, timeout time.Duration) (string, error) {
	r, err := run(args, timeout, false)
	if err != nil {
		return "", err
	}
	return r.Out(), nil
}

// ---------------------------------------------------------------- reading (any account)

var (
	lpstatVRE  = regexp.MustCompile(`^device for ([^:]+): (\S+)`)
	lpstatPRE  = regexp.MustCompile(`^printer (\S+) (is idle|now printing \S+|disabled since .*?)\.?(\s|$)`)
	jobRE      = regexp.MustCompile(`^(\S+-[0-9]+)\s+(\S+)\s+([0-9]+)\s+(.+)$`)
	scannerRE  = regexp.MustCompile("^device [`'](.+?)' is a (.+)$")
	seriesRE   = regexp.MustCompile(`(?i)[` + pySpace + `]+series$`)
	nonAlnumRE = regexp.MustCompile(`[^A-Za-z0-9]+`)
)

// ParseLpstatV is `lpstat -v`: 'device for NAME: URI' lines -> {name: uri}.
func ParseLpstatV(text string) map[string]string {
	out := map[string]string{}
	for _, line := range pystr.SplitLines(text, false) {
		if m := lpstatVRE.FindStringSubmatch(pystr.Strip(line)); m != nil {
			out[m[1]] = m[2]
		}
	}
	return out
}

// State is a queue's state, description and location.
type State struct {
	State    string `json:"state"`
	Info     string `json:"info"`
	Location string `json:"location"`
}

// ParseLpstatP is `lpstat -l -p`: state, description and location per queue.
func ParseLpstatP(text string) map[string]*State {
	out := map[string]*State{}
	var cur *State
	for _, line := range pystr.SplitLines(text, false) {
		if m := lpstatPRE.FindStringSubmatch(line); m != nil {
			state := "disabled"
			if m[2] == "is idle" {
				state = "idle"
			} else if strings.HasPrefix(m[2], "now printing") {
				state = "printing"
			}
			if _, ok := out[m[1]]; !ok {
				out[m[1]] = &State{State: state}
			}
			cur = out[m[1]]
			continue
		}
		if cur != nil {
			s := pystr.Strip(line)
			if strings.HasPrefix(s, "Description:") {
				_, v, _ := strings.Cut(s, ":")
				cur.Info = pystr.Strip(v)
			} else if strings.HasPrefix(s, "Location:") {
				_, v, _ := strings.Cut(s, ":")
				cur.Location = pystr.Strip(v)
			}
		}
	}
	return out
}

// Job is a print job.
type Job struct {
	ID    string `json:"id"`
	Queue string `json:"queue"`
	User  string `json:"user"`
	Size  int64  `json:"size"`
	When  string `json:"when"`
}

// ParseJobs is `lpstat -o` lines: 'QUEUE-ID  USER  SIZE  DATE' -> jobs.
func ParseJobs(text string) []Job {
	jobs := []Job{}
	for _, line := range pystr.SplitLines(text, false) {
		m := jobRE.FindStringSubmatch(pystr.Strip(line))
		if m == nil {
			continue
		}
		size, err := strconv.ParseInt(m[3], 10, 64)
		if err != nil {
			continue
		}
		queue := m[1][:strings.LastIndex(m[1], "-")]
		jobs = append(jobs, Job{ID: m[1], Queue: queue, User: m[2], Size: size, When: pystr.Strip(m[4])})
	}
	return jobs
}

// Queue is a print queue.
type Queue struct {
	Name     string `json:"name"`
	Device   string `json:"device"`
	Default  bool   `json:"default"`
	Shared   bool   `json:"shared"`
	State    string `json:"state"`
	Info     string `json:"info"`
	Location string `json:"location"`
}

// Queues is the machine's print queues, by name.
func Queues() ([]Queue, error) {
	out := []Queue{}
	if _, ok := LookPath("lpstat"); !ok {
		return out, nil
	}
	v, err := runOut([]string{"lpstat", "-v"})
	if err != nil {
		return nil, err
	}
	p, err := runOut([]string{"lpstat", "-l", "-p"})
	if err != nil {
		return nil, err
	}
	d, err := runOut([]string{"lpstat", "-d"})
	if err != nil {
		return nil, err
	}
	devices, states := ParseLpstatV(v), ParseLpstatP(p)
	def := ""
	if _, after, ok := strings.Cut(d, ":"); ok {
		def = pystr.Strip(after)
	}
	names := map[string]bool{}
	for n := range devices {
		names[n] = true
	}
	for n := range states {
		names[n] = true
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	for _, name := range sorted {
		opts, err := runOut([]string{"lpoptions", "-p", name})
		if err != nil {
			return nil, err
		}
		st := State{State: "unknown"}
		if s, ok := states[name]; ok {
			st = *s
		}
		out = append(out, Queue{Name: name, Device: devices[name], Default: name == def,
			Shared: strings.Contains(opts, "printer-is-shared=true") || strings.Contains(opts, "printer-is-shared=1"),
			State:  st.State, Info: st.Info, Location: st.Location})
	}
	return out, nil
}

func runOut(args []string) (string, error) { return out(args, 15*time.Second) }

// JobList is the active jobs and the most recent finished ones.
type JobList struct {
	Active []Job `json:"active"`
	Recent []Job `json:"recent"`
}

// Jobs is the jobs not finished, and the last recent finished ones.
func Jobs(recent int) (JobList, error) {
	if _, ok := LookPath("lpstat"); !ok {
		return JobList{Active: []Job{}, Recent: []Job{}}, nil
	}
	a, err := runOut([]string{"lpstat", "-W", "not-completed", "-o"})
	if err != nil {
		return JobList{}, err
	}
	d, err := runOut([]string{"lpstat", "-W", "completed", "-o"})
	if err != nil {
		return JobList{}, err
	}
	done := ParseJobs(d)
	if len(done) > recent {
		done = done[:recent] // lpstat lists newest first
	}
	return JobList{Active: ParseJobs(a), Recent: done}, nil
}

// Found is a printer found on the network.
type Found struct {
	URI           string `json:"uri"`
	Model         string `json:"model"`
	Host          string `json:"host"`
	Address       string `json:"address"`
	Queue         string `json:"queue"`
	SuggestedName string `json:"suggested_name"`
}

// ParseIppfind is 'URI<TAB>model<TAB>hostname' lines -> printers found on the network.
func ParseIppfind(text string) []Found {
	out := []Found{}
	seen := map[string]bool{}
	for _, line := range pystr.SplitLines(text, false) {
		parts := strings.Split(line, "\t")
		if len(parts) < 2 || !URIRE.MatchString(parts[0]) || seen[parts[0]] {
			continue
		}
		seen[parts[0]] = true
		model := pystr.Strip(parts[1])
		if model == "" {
			model = "Printer"
		}
		host := ""
		if len(parts) > 2 {
			host = strings.TrimRight(pystr.Strip(parts[2]), ".")
		}
		out = append(out, Found{URI: parts[0], Model: model, Host: host})
	}
	return out
}

// Resolve is a .local name's IPv4 address (avahi), or "" (tests: a fake).
var Resolve = func(host string) string {
	if host == "" || !strings.HasSuffix(host, ".local") {
		return ""
	}
	path, ok := LookPath("avahi-resolve-host-name")
	if !ok {
		return ""
	}
	r, err := Exec(path, []string{"-4", host}, 5*time.Second)
	if err != nil {
		return ""
	}
	f := pystr.Split(r.Out())
	if len(f) == 2 {
		return f[1]
	}
	return ""
}

// SuggestedName is a queue name made from a printer's model.
func SuggestedName(model string) string {
	n := pystr.Head(strings.Trim(nonAlnumRE.ReplaceAllString(seriesRE.ReplaceAllString(model, ""), "_"), "_"), 40)
	if n == "" {
		return "Printer"
	}
	return n
}

// Discover is the printers announcing themselves on the local network (IPP / AirPrint),
// each with the queue it's already set up as, if any (matched by address).
func Discover(seconds int) ([]Found, error) {
	r, err := run([]string{"ippfind", "-T", strconv.Itoa(seconds), "_ipp._tcp", "-x", "printf", "%s\t%s\t%s\n",
		"{}", "{txt_ty}", "{service_hostname}", ";"}, time.Duration(seconds+10)*time.Second, false)
	if err != nil {
		return nil, err
	}
	on, err := AirPrintOn()
	if err != nil {
		return nil, err
	}
	// Not the printers this machine announces itself (airprint.go).
	found := slices.DeleteFunc(ParseIppfind(r.Out()), func(p Found) bool {
		_, name, ok := strings.Cut(p.URI, fmt.Sprintf(":%d/printers/", BridgePort))
		return ok && slices.Contains(on, name)
	})
	have, err := Queues()
	if err != nil {
		return nil, err
	}
	for i := range found {
		p := &found[i]
		p.Address = Resolve(p.Host)
		for _, q := range have {
			if (p.Host != "" && strings.Contains(q.Device, p.Host)) || (p.Address != "" && strings.Contains(q.Device, "//"+p.Address)) {
				p.Queue = q.Name
				break
			}
		}
		p.SuggestedName = SuggestedName(p.Model)
	}
	return found, nil
}

// Scanner is a scanner on the network.
type Scanner struct {
	Device      string `json:"device"`
	Description string `json:"description"`
}

// ParseScanners is `scanimage -L`: "device `airscan:e0:Name' is a eSCL Name ip=..." ->
// scanners.
func ParseScanners(text string) []Scanner {
	out := []Scanner{}
	for _, line := range pystr.SplitLines(text, false) {
		if m := scannerRE.FindStringSubmatch(pystr.Strip(line)); m != nil && ScannerRE.MatchString(m[1]) {
			out = append(out, Scanner{Device: m[1], Description: pystr.Strip(m[2])})
		}
	}
	return out
}

var (
	scannersMu   sync.Mutex
	scannersAt   time.Time
	scannersLast []Scanner
)

// Scanners is the scanners on the network. Network discovery is slow and can briefly come
// back empty, so the last non-empty list is kept for five minutes.
func Scanners(fresh bool) ([]Scanner, error) {
	scannersMu.Lock()
	if !fresh && len(scannersLast) > 0 && time.Since(scannersAt) < 300*time.Second {
		last := scannersLast
		scannersMu.Unlock()
		return last, nil
	}
	scannersMu.Unlock()
	if _, ok := LookPath("scanimage"); !ok {
		return []Scanner{}, nil
	}
	text, err := out([]string{"scanimage", "-L"}, 45*time.Second)
	if err != nil {
		return nil, err
	}
	found := ParseScanners(text)
	scannersMu.Lock()
	defer scannersMu.Unlock()
	if len(found) > 0 {
		scannersAt, scannersLast = time.Now(), found
		return found, nil
	}
	if scannersLast != nil {
		return scannersLast, nil
	}
	return found, nil
}

func hasScanner(list []Scanner, device string) bool {
	for _, s := range list {
		if s.Device == device {
			return true
		}
	}
	return false
}

// Scan scans one page from device: the file's bytes.
func Scan(device, mode string, resolution int, format string) ([]byte, error) {
	if !ScannerRE.MatchString(device) {
		return nil, fail("no such scanner (is it on?)")
	}
	known, err := Scanners(false)
	if err != nil {
		return nil, err
	}
	if !hasScanner(known, device) {
		fresh, err := Scanners(true)
		if err != nil {
			return nil, err
		}
		if !hasScanner(fresh, device) {
			return nil, fail("no such scanner (is it on?)")
		}
	}
	okMode, okRes := false, false
	for _, m := range Modes {
		okMode = okMode || m == mode
	}
	for _, r := range Resolutions {
		okRes = okRes || r == resolution
	}
	if _, okFmt := Formats[format]; !okMode || !okRes || !okFmt {
		return nil, fail("unsupported scan settings")
	}
	// A PDF is the scan as a JPEG in a one-page PDF written here: scanimage's own PDF is
	// only a header and the raw image when the scanner sends JPEG (network scanners do).
	sf := format
	if format == "pdf" {
		sf = "jpeg"
	}
	r, err := run([]string{"scanimage", "-d", device, "--mode", mode, "--resolution", strconv.Itoa(resolution),
		"--format=" + sf}, 180*time.Second, true)
	if err != nil {
		return nil, err
	}
	if len(r.Stdout) == 0 {
		return nil, fail("the scanner sent nothing back")
	}
	if format == "pdf" {
		return JPEGToPDF(r.Stdout, resolution)
	}
	return r.Stdout, nil
}

// JPEGToPDF is a one-page PDF showing jpg at its size for dpi (pixels per inch): the JPEG
// stays as it is (DCTDecode).
func JPEGToPDF(jpg []byte, dpi int) ([]byte, error) {
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(jpg))
	if err != nil {
		return nil, fail("the scanner sent something that isn't a JPEG")
	}
	space := "/DeviceRGB"
	switch cfg.ColorModel {
	case color.GrayModel, color.Gray16Model:
		space = "/DeviceGray"
	case color.CMYKModel:
		space = "/DeviceCMYK /Decode [1 0 1 0 1 0 1 0]" // Adobe JPEGs store CMYK inverted
	}
	if dpi <= 0 {
		dpi = 300
	}
	w := float64(cfg.Width) * 72 / float64(dpi)
	h := float64(cfg.Height) * 72 / float64(dpi)
	content := fmt.Sprintf("q %.2f 0 0 %.2f 0 0 cm /Im0 Do Q\n", w, h)
	var b bytes.Buffer
	var offs []int
	obj := func(body string, stream []byte) {
		offs = append(offs, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s", len(offs), body)
		if stream != nil {
			b.WriteString("\nstream\n")
			b.Write(stream)
			b.WriteString("\nendstream")
		}
		b.WriteString("\nendobj\n")
	}
	b.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	obj("<< /Type /Catalog /Pages 2 0 R >>", nil)
	obj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>", nil)
	obj(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %.2f %.2f] /Resources << /XObject << /Im0 4 0 R >> >> /Contents 5 0 R >>", w, h), nil)
	obj(fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace %s /BitsPerComponent 8 /Filter /DCTDecode /Length %d >>",
		cfg.Width, cfg.Height, space, len(jpg)), jpg)
	obj(fmt.Sprintf("<< /Length %d >>", len(content)), []byte(content))
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offs)+1, xref)
	return b.Bytes(), nil
}

// ---------------------------------------------------------------- changing (root)

func queue(name string) (string, error) {
	if !QueueRE.MatchString(name) {
		return "", fail("a queue name is letters, digits, _ and -")
	}
	return name, nil
}

// pclDriver is CUPS's own driver for black and white PCL laser printers.
const pclDriver = "drv:///sample.drv/generpcl.ppd"

// ParsePCL is the address to send PCL to (socket://host:port) for the printer at host, from
// `avahi-browse -rtp _pdl-datastream._tcp`, or "". A printer that also takes the driverless
// formats doesn't count: it needs no driver.
func ParsePCL(text, host string) string {
	host = strings.TrimSuffix(host, ".")
	for _, line := range pystr.SplitLines(text, false) {
		// =;interface;protocol;name;type;domain;host;address;port;"key=value" "key=value"
		f := strings.SplitN(line, ";", 10)
		if len(f) < 10 || f[0] != "=" || host == "" || (!strings.EqualFold(f[6], host) && f[7] != host) {
			continue
		}
		port, err := strconv.Atoi(f[8])
		if err != nil || port < 1 || port > 65535 {
			continue
		}
		_, pdl, _ := strings.Cut(f[9], `"pdl=`)
		pdl, _, _ = strings.Cut(strings.ToLower(pdl), `"`)
		takes := strings.Split(pdl, ",")
		if slices.Contains(takes, "application/vnd.hp-pcl") && !slices.Contains(takes, "image/urf") && !slices.Contains(takes, "image/pwg-raster") {
			return "socket://" + net.JoinHostPort(host, f[8])
		}
	}
	return ""
}

// findPCL is ParsePCL for the printer at an ipp:// address.
func findPCL(uri string) string {
	u, err := url.Parse(uri)
	if err != nil {
		return ""
	}
	r, err := run([]string{"avahi-browse", "-rtp", "_pdl-datastream._tcp"}, 20*time.Second, false)
	if err != nil {
		return ""
	}
	return ParsePCL(r.Out(), u.Hostname())
}

// Add makes a queue, shared (CUPS lets the tailnet print to it; the firewall keeps everything
// else out, unless AirPrint is on for it). It is driverless, or uses pclDriver for a printer
// that announces PCL and no driverless format.
func Add(name, uri string, isDefault bool, info, location string) error {
	if _, err := queue(name); err != nil {
		return err
	}
	if !URIRE.MatchString(uri) {
		return fail("that isn't a printer address (ipp://, ipps:// or dnssd://)")
	}
	have, err := Queues()
	if err != nil {
		return err
	}
	for _, q := range have {
		if strings.EqualFold(q.Name, name) {
			return fail("there is already a print queue called " + q.Name)
		}
	}
	add := func(uri, driver string) error {
		args := []string{"lpadmin", "-p", name, "-E", "-v", uri, "-m", driver, "-o", "printer-is-shared=true"}
		if info != "" {
			args = append(args, "-D", pystr.Head(info, 120))
		}
		if location != "" {
			args = append(args, "-L", pystr.Head(location, 120))
		}
		_, err := run(args, 60*time.Second, true)
		if err != nil { // lpadmin leaves a queue that can't print
			if _, e := run([]string{"lpadmin", "-x", name}, 15*time.Second, false); e != nil {
				slog.Error("printers: " + e.Error())
			}
		}
		return err
	}
	if err := add(uri, "everywhere"); err != nil {
		raw := findPCL(uri)
		if raw == "" {
			return err
		}
		if err := add(raw, pclDriver); err != nil {
			return err
		}
	}
	if _, err := run([]string{"cupsenable", name}, 15*time.Second, false); err != nil {
		return err
	}
	if _, err := run([]string{"cupsaccept", name}, 15*time.Second, false); err != nil {
		return err
	}
	if isDefault {
		return SetDefault(name)
	}
	return nil
}

// Remove deletes a queue, and turns AirPrint off for it.
func Remove(name string) error {
	if _, err := queue(name); err != nil {
		return err
	}
	if _, err := run([]string{"lpadmin", "-x", name}, 15*time.Second, true); err != nil {
		return err
	}
	return forgetAirPrint(name)
}

// SetDefault makes a queue the default.
func SetDefault(name string) error {
	if _, err := queue(name); err != nil {
		return err
	}
	_, err := run([]string{"lpadmin", "-d", name}, 15*time.Second, true)
	return err
}

// TestPage prints CUPS's test page: what lp said.
func TestPage(name string) (string, error) {
	if _, err := queue(name); err != nil {
		return "", err
	}
	r, err := run([]string{"lp", "-d", name, "-t", "Tiny Guy test page", TestPageFile}, 15*time.Second, true)
	if err != nil {
		return "", err
	}
	return pystr.Strip(r.Out()), nil
}

// Cancel cancels a job.
func Cancel(job string) error {
	if !JobRE.MatchString(job) {
		return fail("no such job")
	}
	_, err := run([]string{"cancel", job}, 15*time.Second, true)
	return err
}

// JobOwner is the account whose active job this is, or "" (tests: a fake).
var JobOwner = func(job string) (string, error) {
	j, err := Jobs(0)
	if err != nil {
		return "", err
	}
	for _, x := range j.Active {
		if x.ID == job {
			return x.User, nil
		}
	}
	return "", nil
}

package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// TailnetNets are Tailscale's address ranges.
var TailnetNets = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd7a:115c:a1e0::/48")}

// IdentityTTL is how long a whois answer is kept.
const IdentityTTL = 60 * time.Second

// Whois is what tailscale says about an address.
type Whois struct {
	Login  string `json:"login"`
	Name   string `json:"name"`
	Device string `json:"device"`
}

// Run runs a command and returns its trimmed output, "" when it fails (a variable: tests
// replace it). timeout 0 is 5 s.
var Run = func(args []string, timeout time.Duration) string {
	if timeout == 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, args[0], args[1:]...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func logf(format string, a ...any) { slog.Info(fmt.Sprintf(format, a...)) }

// Identity maps tailnet addresses to Tailscale logins, with a short cache.
type Identity struct {
	// WhoisFn and OwnerFn ask tailscale (tests: fakes).
	WhoisFn func(ip string) *Whois
	OwnerFn func() string

	mu    sync.Mutex
	cache map[string]whoisHit
	own   map[string]bool
	ownAt time.Time
}

type whoisHit struct {
	at  time.Time
	who *Whois
}

// NewIdentity asks the machine's tailscale.
func NewIdentity() *Identity {
	return &Identity{WhoisFn: tailscaleWhois, OwnerFn: tailscaleOwner}
}

func tailscaleWhois(ip string) *Whois {
	out := Run([]string{"tailscale", "whois", "--json", ip}, 0)
	if out == "" {
		return nil
	}
	var d struct {
		UserProfile struct{ LoginName, DisplayName string }
		Node        struct{ ComputedName string }
	}
	if json.Unmarshal([]byte(out), &d) != nil {
		return nil
	}
	return &Whois{Login: d.UserProfile.LoginName, Name: d.UserProfile.DisplayName, Device: d.Node.ComputedName}
}

func tailscaleOwner() string {
	out := Run([]string{"tailscale", "status", "--json", "--peers=false"}, 0)
	if out == "" {
		return ""
	}
	var d struct {
		Self struct{ UserID json.Number }
		User map[string]struct{ LoginName string }
	}
	if json.Unmarshal([]byte(out), &d) != nil {
		return ""
	}
	return d.User[d.Self.UserID.String()].LoginName
}

// Owner is the login that owns this machine in Tailscale.
func (i *Identity) Owner() string { return i.OwnerFn() }

// OwnAddresses are this machine's tailnet addresses. `tailscale whois` names the machine's
// owner for them, so a connection from the machine itself (any local account) must not
// count as the owner.
func (i *Identity) OwnAddresses() map[string]bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.own == nil || time.Since(i.ownAt) > 300*time.Second {
		own := map[string]bool{}
		for _, x := range strings.Fields(Run([]string{"tailscale", "ip"}, 0)) {
			if a, ok := normalizeIP(x); ok {
				own[a] = true
			}
		}
		i.own, i.ownAt = own, time.Now()
	}
	return i.own
}

// SetOwnAddresses fixes the machine's addresses (tests).
func (i *Identity) SetOwnAddresses(addrs ...string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.own, i.ownAt = map[string]bool{}, time.Now().Add(24*time.Hour)
	for _, a := range addrs {
		if n, ok := normalizeIP(a); ok {
			i.own[n] = true
		}
	}
}

// Lookup is the whois answer for ip, at most IdentityTTL old.
func (i *Identity) Lookup(ip string) *Whois {
	i.mu.Lock()
	if hit, ok := i.cache[ip]; ok && time.Since(hit.at) < IdentityTTL {
		i.mu.Unlock()
		return hit.who
	}
	i.mu.Unlock()
	who := i.WhoisFn(ip)
	i.mu.Lock()
	if i.cache == nil {
		i.cache = map[string]whoisHit{}
	}
	i.cache[ip] = whoisHit{time.Now(), who}
	i.mu.Unlock()
	return who
}

// Check says whether this is a tailnet address Tailscale can name (whether that login may
// come in is the user list's to say: users.Decide).
func (i *Identity) Check(ip string) (bool, *Whois, string) {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false, nil, "no client address"
	}
	in := false
	for _, n := range TailnetNets {
		in = in || n.Contains(addr)
	}
	if !in {
		return false, nil, "not a tailnet address"
	}
	who := i.Lookup(ip)
	if who == nil || who.Login == "" {
		return false, nil, "tailscale does not know this address"
	}
	return true, who, "ok"
}

// normalizeIP is str(ipaddress.ip_address(ip)): the address's one spelling.
func normalizeIP(ip string) (string, bool) {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return "", false
	}
	return a.String(), true
}

func sprintf(format string, a ...any) string { return fmt.Sprintf(format, a...) }

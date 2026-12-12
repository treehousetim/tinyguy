package dashboard

import (
	"fmt"
	"io"
	"os"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/pprofenv"
	"github.com/treehousetim/tinyguy/internal/sysmon"
)

// ListenAddr is where the dashboard listens: install.sh sets it (/etc/tinyguy/listen.env);
// `make dashboard` uses loopback TCP for development.
var ListenAddr = func() string {
	if v := os.Getenv("TINYGUY_DASHBOARD_LISTEN"); v != "" {
		return v
	}
	return "unix:/run/tinyguy-dashboard/dashboard.sock"
}()

func init() {
	cli.Register(cli.Command{Name: "dashboard", Help: "the dashboard: projects, people's copies, and the access check for the web terminals",
		Run: Main})
}

// Main is `tinyguy dashboard`: the dashboard's server (the machine account's
// tinyguy-dashboard.service), on ListenAddr until it is stopped.
func Main(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		fmt.Fprintln(stderr, "usage: tinyguy dashboard")
		return 2
	}
	pprofenv.Start(os.Getenv(pprofenv.Env))
	id := NewIdentity()
	s := NewServer(id, NewAccess(id))
	sampler := sysmon.NewSampler()
	sampler.Start()
	Install(s, NewLiveHub(nil), NewState(nil), sampler)
	if err := s.Listen(ListenAddr); err != nil {
		fmt.Fprintln(stderr, "tinyguy dashboard:", err)
		return 1
	}
	return 0
}

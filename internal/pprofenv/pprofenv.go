// Package pprofenv serves Go's profiles (net/http/pprof) for the long-running commands
// (tinyguy dashboard, tinyguy provision) when TINYGUY_PPROF names a loopback address, such
// as TINYGUY_PPROF=127.0.0.1:6060. Unset, nothing listens. Any other host is refused.
package pprofenv

import (
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"time"
)

// Env is the variable that turns the profiles on.
const Env = "TINYGUY_PPROF"

// Check is addr's refusal: an address that isn't host:port on a loopback IP.
func Check(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%s=%s: the host must be a loopback IP (127.0.0.1 or ::1)", Env, addr)
	}
	return nil
}

// Start serves the profiles on addr in the background ("" does nothing). A refused or
// busy address is logged; the command goes on without profiles.
func Start(addr string) {
	if addr == "" {
		return
	}
	if err := Check(addr); err != nil {
		slog.Error("profiles off", "error", err)
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	l, err := net.Listen("tcp", addr)
	if err != nil {
		slog.Error("profiles off", "error", err)
		return
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(l)
}

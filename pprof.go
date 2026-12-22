package main

import (
	"log"
	"net"
	"net/http"
	"os"
	"runtime/pprof"
	"strings"
)

// Memory profiles, for finding a leak. Off unless CLAUDE_WALL_PPROF names a
// loopback address, such as 127.0.0.1:7686. Served on its own listener so the
// dashboard's routes, and the tailnet, never reach it. runtime/pprof, because
// net/http/pprof adds its routes to the default mux the dashboard serves.
func startPprof() {
	addr := os.Getenv("CLAUDE_WALL_PPROF")
	if addr == "" {
		return
	}
	host, _, err := net.SplitHostPort(addr)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		log.Printf("[pprof] CLAUDE_WALL_PPROF must be a loopback ip:port, got %q", addr)
		return
	}
	mux := http.NewServeMux()
	// /debug/pprof/heap, /debug/pprof/goroutine, /debug/pprof/allocs; ?debug=1 for text
	mux.HandleFunc("/debug/pprof/", func(w http.ResponseWriter, r *http.Request) {
		p := pprof.Lookup(strings.TrimPrefix(r.URL.Path, "/debug/pprof/"))
		if p == nil {
			http.NotFound(w, r)
			return
		}
		debug := 0
		if r.URL.Query().Get("debug") != "" {
			debug = 1
		}
		p.WriteTo(w, debug)
	})
	go func() {
		log.Printf("[pprof] profiles at http://%s/debug/pprof/heap", addr)
		log.Printf("[pprof] %v", http.ListenAndServe(addr, mux))
	}()
}

// Command demobackend runs one demo server.
package main

import (
	"flag"
	"log"
	"net/http"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/demo"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:9001", "address to listen on")
	control := flag.String("control-addr", "", "address that accepts fault settings; empty disables it")
	id := flag.String("id", "s1", "server ID to report")
	serviceTime := flag.Duration("service-time", 20*time.Millisecond, "simulated work per request")
	maxConcurrent := flag.Int("max-concurrent", 10, "requests worked on at the same time")
	flag.Parse()

	b := demo.New(*id, demo.Options{ServiceTime: *serviceTime, MaxConcurrent: *maxConcurrent})
	if *control != "" {
		go func() { log.Fatal(serve(*control, b.ControlHandler())) }()
	}
	log.Fatal(serve(*addr, b))
}

func serve(addr string, h http.Handler) error {
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second}
	return srv.ListenAndServe()
}

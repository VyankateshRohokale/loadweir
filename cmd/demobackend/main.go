// Command demobackend runs one demo server for local experiments.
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
	id := flag.String("id", "s1", "server ID to report")
	serviceTime := flag.Duration("service-time", 20*time.Millisecond, "simulated work per request")
	flag.Parse()

	srv := &http.Server{
		Addr:              *addr,
		Handler:           demo.Handler(*id, *serviceTime),
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Fatal(srv.ListenAndServe())
}

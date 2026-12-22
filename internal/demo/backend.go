// Package demo is a tiny backend for trying out the load balancer.
package demo

import (
	"encoding/json"
	"net/http"
	"time"
)

// Handler answers every request with the server's ID after serviceTime.
func Handler(id string, serviceTime time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(serviceTime):
		case <-r.Context().Done(): // the caller gave up, so stop working
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"server": id, "path": r.URL.Path})
	})
}

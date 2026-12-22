// Package fault lets someone on this machine break servers on purpose.
//
// What was injected goes into a separate record and never into the normal logs.
// The incident investigator is graded on finding the fault from the logs, so
// they must not contain the answer.
package fault

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/VyankateshRohokale/loadweir/internal/demo"
	"github.com/VyankateshRohokale/loadweir/internal/provision"
)

// Request is the JSON body of POST /faults. A request with only server_id
// clears that server's delay and errors.
type Request struct {
	ServerID string `json:"server_id"`
	Kill     bool   `json:"kill"`
	demo.Fault
}

// entry is one line of the record.
type entry struct {
	Time time.Time `json:"time"`
	Request
}

type handler struct {
	prov provision.Provisioner

	mu     sync.Mutex // guards record, so that lines never mix
	record io.Writer
}

// Handler serves POST /faults and writes one JSON line to record for each fault.
func Handler(prov provision.Provisioner, record io.Writer) http.Handler {
	h := &handler{prov: prov, record: record}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /faults", h.inject)
	// Being local is not enough: any website open in a browser on this machine
	// could send a POST here. This rejects requests that come from other sites.
	return http.NewCrossOriginProtection().Handler(mux)
}

func (h *handler) inject(w http.ResponseWriter, r *http.Request) {
	var req Request
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := req.validate(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	begin := time.Now().UTC()
	var err error
	if req.Kill {
		err = h.prov.Kill(r.Context(), req.ServerID)
	} else {
		err = h.prov.SetFault(r.Context(), req.ServerID, req.Fault)
	}
	switch {
	case errors.Is(err, provision.ErrUnknownServer):
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if err := json.NewEncoder(h.record).Encode(entry{Time: begin, Request: req}); err != nil {
		http.Error(w, fmt.Sprintf("the fault was injected but not recorded: %v", err), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (r Request) validate() error {
	if r.ServerID == "" {
		return errors.New("server_id is required")
	}
	if r.Kill && r.Fault != (demo.Fault{}) {
		return errors.New("kill cannot be combined with other faults")
	}
	return r.Validate()
}

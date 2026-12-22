package fault

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/VyankateshRohokale/loadweir/internal/demo"
	"github.com/VyankateshRohokale/loadweir/internal/provision"
)

func TestInject(t *testing.T) {
	tests := map[string]struct {
		body, site string
		want       int
	}{
		"kill":              {`{"server_id":"s1","kill":true}`, "", 204},
		"delay and errors":  {`{"server_id":"s1","delay_ms":5,"error_rate":0.5}`, "", 204},
		"clear":             {`{"server_id":"s1"}`, "", 204},
		"unknown server":    {`{"server_id":"nope","kill":true}`, "", 404},
		"no server":         {`{"kill":true}`, "", 400},
		"typo in a field":   {`{"server_id":"s1","dely_ms":5}`, "", 400},
		"kill plus delay":   {`{"server_id":"s1","kill":true,"delay_ms":5}`, "", 400},
		"rate out of range": {`{"server_id":"s1","error_rate":7}`, "", 400},
		"from a website":    {`{"server_id":"s1","kill":true}`, "cross-site", 403},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			prov := provision.NewInProcess(demo.Options{})
			if _, err := prov.Start(t.Context(), "s1"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = prov.Stop(t.Context(), "s1") })

			var record bytes.Buffer
			r := httptest.NewRequest(http.MethodPost, "/faults", strings.NewReader(tc.body))
			if tc.site != "" {
				r.Header.Set("Sec-Fetch-Site", tc.site)
			}
			w := httptest.NewRecorder()
			Handler(prov, &record).ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status = %d (%s), want %d", w.Code, strings.TrimSpace(w.Body.String()), tc.want)
			}
			if tc.want != 204 {
				if record.Len() != 0 {
					t.Errorf("recorded a fault that did not happen: %s", &record)
				}
				return
			}
			var line map[string]any
			if err := json.Unmarshal(record.Bytes(), &line); err != nil || line["server_id"] != "s1" || line["time"] == nil {
				t.Errorf("record = %q, %v", &record, err)
			}
		})
	}
}

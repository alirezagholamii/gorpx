package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func TestProbeBindings(t *testing.T) {
	m := New()
	handler := promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{})
	check := func(gauge, failures string) {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		for _, sample := range []string{
			`gorpx_upstream_healthy{route="/api/",upstream="1"} ` + gauge,
			`gorpx_upstream_health_checks_total{outcome="failure",route="/api/",upstream="1"} ` + failures,
		} {
			if !strings.Contains(w.Body.String(), sample+"\n") {
				t.Fatalf("missing %s in %s", sample, w.Body.String())
			}
		}
	}
	var first, next ProbeBindings
	old := first.Prepare("/api/", 1)
	first.Activate(m)
	old(0, false)
	record := next.Prepare("/api/", 1)
	check("0", "1")
	next.Activate(m)
	check("1", "1")
	old(0, false)
	check("1", "2")
	record(0, false)
	check("0", "3")
}

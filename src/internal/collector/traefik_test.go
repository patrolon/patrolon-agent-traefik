package collector

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/patrolon/patrolon-protocol/agentmsg"
	"github.com/patrolon/patrolon-protocol/domain"

	"github.com/patrolon/patrolon-agent-traefik/src/internal/config"
	"github.com/patrolon/patrolon-agent-traefik/src/internal/traefik/traefiktest"
)

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func parse(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// fake wraps the made up Traefik so that a test can break parts of it.
type fake struct {
	mu      sync.Mutex
	next    http.Handler
	broken  map[string]int // path prefix to status
	auth    []string
	metrics string
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	for prefix, status := range f.broken {
		if strings.HasPrefix(r.URL.Path, prefix) {
			if status == http.StatusFound {
				w.Header().Set("Location", "/api/version")
			}
			w.WriteHeader(status)
			return
		}
	}
	if r.URL.Path == "/metrics" && f.metrics != "" {
		_, _ = io.WriteString(w, f.metrics)
		return
	}
	f.next.ServeHTTP(w, r)
}

func newCollector(t *testing.T, f *fake, clock *time.Time) *Traefik {
	t.Helper()
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	c := &Traefik{
		Config:    config.Traefik{URL: parse(t, s.URL), MetricsURL: parse(t, s.URL+"/metrics")},
		HostName:  "edge",
		CachePath: filepath.Join(t.TempDir(), "inventory.json"),
		Log:       discard(),
		Now:       func() time.Time { return *clock },
	}
	t.Cleanup(c.Close)
	return c
}

func collectOnce(t *testing.T, c *Traefik) (map[string]domain.Resource, []domain.MetricSample) {
	t.Helper()
	b, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]domain.Resource{}
	for _, r := range b.Resources {
		out[r.ExternalID] = r
	}
	return out, b.Samples
}

func TestMapping(t *testing.T) {
	source := traefiktest.New()
	source.PageSize = 3
	clock := time.Now()
	r, samples := collectOnce(t, newCollector(t, &fake{next: source}, &clock))

	if s := r["system"]; s.Status != domain.StatusHealthy || s.Name != "edge" || s.Attributes["version"] != traefiktest.Version {
		t.Errorf("system %+v", s)
	}
	for id, status := range map[string]domain.Status{
		"route:grafana@docker":       domain.StatusHealthy,
		"route:legacy-wiki@docker":   domain.StatusDown,
		"service:grafana@docker":     domain.StatusHealthy,
		"service:nextcloud@docker":   domain.StatusHealthy,
		"service:gitea@docker":       domain.StatusDegraded,
		"service:printer@docker":     domain.StatusDown,
		"service:legacy-wiki@docker": domain.StatusHealthy,
		"cert:1000":                  domain.StatusHealthy,
		"cert:1007":                  domain.StatusDown,
	} {
		if r[id].Status != status {
			t.Errorf("%s: %+v, want %s", id, r[id], status)
		}
	}
	a := r["route:uptime@docker"].Attributes
	if a["url"] != "https://example.com/status" || a["tls"] != "true" || a["service"] != "service:uptime@docker" ||
		a["entryPoints"] != "websecure" || a["provider"] != "docker" {
		t.Errorf("route %v", a)
	}
	if u := r["route:printer@docker"].Attributes["url"]; u != "http://printer.lan" {
		t.Errorf("url %q", u)
	}
	if a := r["route:catchall@file"].Attributes; a["url"] != "" || a["rule"] == "" {
		t.Errorf("regexp route %v", a)
	}
	// A route to an internal service stays, without the reference.
	if a := r["route:dashboard@docker"].Attributes; a["url"] == "" || a["service"] != "" {
		t.Errorf("dashboard %v", a)
	}
	for id := range r {
		if strings.HasSuffix(id, "@internal") {
			t.Errorf("internal resource %s", id)
		}
	}
	if a := r["service:gitea@docker"].Attributes; a["serversUp"] != "1" || a["serversTotal"] != "2" {
		t.Errorf("gitea %v", a)
	}
	if a := r["service:grafana@docker"].Attributes; len(a) != 0 {
		t.Errorf("no health check, yet %v", a)
	}
	if c := r["cert:1000"]; c.Name != "grafana.example.com" || c.Attributes["notAfter"] == "" {
		t.Errorf("cert %+v", c)
	}
	if len(samples) != 0 {
		t.Errorf("rates from one scrape: %v", samples)
	}
}

func TestRates(t *testing.T) {
	series := func(start, ok, notFound, bad, seconds, count float64) string {
		return fmt.Sprintf(`process_start_time_seconds %g
traefik_entrypoint_requests_total{code="200",entrypoint="web"} %g
traefik_entrypoint_requests_total{code="404",entrypoint="web"} %g
traefik_entrypoint_requests_total{code="503",entrypoint="web"} %g
traefik_entrypoint_requests_total{code="200",entrypoint="traefik"} %g
traefik_service_requests_total{code="200",service="a"} %g
traefik_entrypoint_request_duration_seconds_sum{code="200",entrypoint="web"} %g
traefik_entrypoint_request_duration_seconds_count{code="200",entrypoint="web"} %g
`, start, ok, notFound, bad, ok*9, ok*5, seconds, count)
	}
	f := &fake{next: traefiktest.New(), metrics: series(1, 100, 0, 0, 1, 100)}
	clock := time.Now()
	c := newCollector(t, f, &clock)
	collectOnce(t, c)

	f.metrics = series(1, 270, 20, 10, 5, 300)
	clock = clock.Add(20 * time.Second)
	_, samples := collectOnce(t, c)
	want := map[string]float64{"requestsPerSec": 10, "error4xxPercent": 10, "error5xxPercent": 5, "latencyMs": 20}
	if len(samples) != 1 || samples[0].EntityID != "" || fmt.Sprint(samples[0].Values) != fmt.Sprint(want) {
		t.Fatalf("samples %+v", samples)
	}

	// Traefik restarted: no rates for that interval.
	f.metrics = series(2, 5, 0, 0, 1, 5)
	clock = clock.Add(20 * time.Second)
	if _, samples := collectOnce(t, c); len(samples) != 0 {
		t.Errorf("after restart %+v", samples)
	}
	clock = clock.Add(20 * time.Second)
	_, samples = collectOnce(t, c)
	if len(samples) != 1 || samples[0].Values["requestsPerSec"] != 0 || len(samples[0].Values) != 3 {
		t.Errorf("idle %+v", samples)
	}
}

func TestKeepsLastKnown(t *testing.T) {
	f := &fake{next: traefiktest.New()}
	clock := time.Now()
	c := newCollector(t, f, &clock)
	before, _ := collectOnce(t, c)

	f.broken = map[string]int{"/api/http/routers": http.StatusInternalServerError, "/metrics": http.StatusNotFound}
	r, _ := collectOnce(t, c)
	if r["system"].Status != domain.StatusDegraded || len(r) != len(before) {
		t.Errorf("partial failure: %s, %d of %d", r["system"].Status, len(r), len(before))
	}

	// A redirect is not followed, and a new process has the cache.
	f.broken = map[string]int{"/": http.StatusFound}
	restarted := &Traefik{Config: c.Config, HostName: "edge", CachePath: c.CachePath, Log: discard()}
	defer restarted.Close()
	f.auth = nil
	r, samples := collectOnce(t, restarted)
	if r["system"].Status != domain.StatusDown || r["system"].Attributes["version"] != traefiktest.Version ||
		len(r) != len(before) || len(samples) != 0 {
		t.Errorf("down: %+v, %d of %d", r["system"], len(r), len(before))
	}
	if len(f.auth) != 4 {
		t.Errorf("%d requests, redirects followed?", len(f.auth))
	}
}

func TestBasicAuthStaysWithTheAPI(t *testing.T) {
	api := &fake{next: traefiktest.New()}
	other := &fake{next: traefiktest.New()}
	clock := time.Now()
	c := newCollector(t, api, &clock)
	s := httptest.NewServer(other)
	defer s.Close()
	c.Config.Username, c.Config.Password = "u", "p"
	c.Config.MetricsURL = parse(t, s.URL+"/metrics")
	collectOnce(t, c)
	for _, h := range api.auth {
		if !strings.HasPrefix(h, "Basic ") {
			t.Errorf("API request without auth: %q", h)
		}
	}
	if len(other.auth) != 1 || other.auth[0] != "" {
		t.Errorf("metrics elsewhere got %v", other.auth)
	}
}

func TestTLSIsVerified(t *testing.T) {
	s := httptest.NewTLSServer(traefiktest.New())
	defer s.Close()
	c := &Traefik{Config: config.Traefik{URL: parse(t, s.URL)}, Log: discard()}
	defer c.Close()
	r, _ := collectOnce(t, c)
	if len(r) != 1 || r["system"].Status != domain.StatusDown {
		t.Errorf("untrusted certificate accepted: %v", r)
	}
}

func TestLimits(t *testing.T) {
	source := traefiktest.New()
	source.Extra = 700
	clock := time.Now()
	c := newCollector(t, &fake{next: source}, &clock)
	b, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	count := map[domain.ResourceKind]int{}
	for _, r := range b.Resources {
		count[r.Kind]++
	}
	if count[domain.KindRoute] != agentmsg.MaxRoutes || count[domain.KindService] != agentmsg.MaxServices {
		t.Errorf("%v", count)
	}
}

func TestOversizedAnswer(t *testing.T) {
	f := &fake{next: traefiktest.New(), metrics: "traefik_x 1\n" + strings.Repeat("#", 17<<20)}
	clock := time.Now()
	r, _ := collectOnce(t, newCollector(t, f, &clock))
	if r["system"].Status != domain.StatusDegraded || r["cert:1000"].Name != "" {
		t.Errorf("oversized metrics accepted: %+v", r["system"])
	}
}

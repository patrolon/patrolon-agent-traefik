// Package traefiktest is a made up Traefik API and metrics endpoint, for tests
// and demos. It is not part of the agent binary.
package traefiktest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Version is the version the server reports.
const Version = "3.5.2"

type object = map[string]any

type app struct {
	name, host, path string
	servers, up      int
	health, tls      bool
	status           string
	errors           []string
	// perSecond requests, of which share4xx and share5xx fail, at latency ms.
	perSecond, share4xx, share5xx, latency float64
}

var apps = []app{
	{name: "grafana", host: "grafana.example.com", servers: 1, up: 1, tls: true, status: "enabled", perSecond: 6, share4xx: .01, latency: 42},
	{name: "nextcloud", host: "cloud.example.com", servers: 2, up: 2, health: true, tls: true, status: "enabled", perSecond: 14, share4xx: .03, share5xx: .002, latency: 120},
	{name: "jellyfin", host: "media.example.com", servers: 1, up: 1, health: true, tls: true, status: "enabled", perSecond: 9, latency: 35},
	{name: "vaultwarden", host: "vault.example.com", servers: 1, up: 1, health: true, tls: true, status: "enabled", perSecond: 1.5, share4xx: .04, latency: 18},
	{name: "gitea", host: "git.example.com", servers: 2, up: 1, health: true, tls: true, status: "enabled", perSecond: 4, share4xx: .02, share5xx: .03, latency: 210},
	{name: "homeassistant", host: "home.example.com", servers: 1, up: 1, tls: true, status: "enabled", perSecond: 11, latency: 27},
	{name: "uptime", host: "example.com", path: "/status", servers: 1, up: 1, tls: true, status: "enabled", perSecond: 2, latency: 55},
	{name: "printer", host: "printer.lan", servers: 1, up: 0, health: true, status: "enabled", perSecond: .3, share5xx: 1, latency: 900},
	{name: "legacy-wiki", host: "wiki.example.com", servers: 1, up: 1, status: "disabled", errors: []string{`middleware "auth@file" does not exist`}},
}

// Server serves /api/version, /api/overview, /api/http/routers,
// /api/http/services and /metrics.
type Server struct {
	// PageSize caps per_page, to force several pages; 0 means no cap.
	PageSize int
	// Extra adds that many routers and services.
	Extra int

	mu    sync.Mutex
	start time.Time
	last  time.Time
	// totals are the request counts and duration sums by app.
	ok, e4, e5, seconds []float64
}

// New returns a server whose counters start at zero.
func New() *Server {
	now := time.Now()
	return &Server{
		start: now, last: now,
		ok: make([]float64, len(apps)), e4: make([]float64, len(apps)),
		e5: make([]float64, len(apps)), seconds: make([]float64, len(apps)),
	}
}

func routers(extra int) []object {
	out := []object{
		{"name": "api@internal", "provider": "internal", "rule": "PathPrefix(`/api`)", "service": "api@internal", "status": "enabled", "entryPoints": []string{"traefik"}},
		{"name": "dashboard@docker", "provider": "docker", "rule": "Host(`traefik.example.com`)", "service": "api@internal", "status": "enabled", "entryPoints": []string{"websecure"}, "tls": object{"certResolver": "le"}},
		{"name": "catchall@file", "provider": "file", "rule": "HostRegexp(`^.+\\.example\\.net$`)", "service": "grafana@docker", "status": "enabled", "entryPoints": []string{"web"}},
	}
	for _, a := range apps {
		rule := "Host(`" + a.host + "`)"
		if a.path != "" {
			rule += " && PathPrefix(`" + a.path + "`)"
		}
		r := object{
			"name": a.name + "@docker", "provider": "docker", "rule": rule, "service": a.name,
			"status": a.status, "entryPoints": []string{"web"},
		}
		if a.tls {
			r["entryPoints"], r["tls"] = []string{"websecure"}, object{"certResolver": "le"}
		}
		if a.errors != nil {
			r["error"] = a.errors
		}
		out = append(out, r)
	}
	for i := range extra {
		n := fmt.Sprintf("extra-%04d", i)
		out = append(out, object{"name": n + "@file", "provider": "file", "rule": "Host(`" + n + ".example.com`)", "service": n, "status": "enabled"})
	}
	return out
}

func services(extra int) []object {
	out := []object{{"name": "api@internal", "provider": "internal", "status": "enabled"}}
	for _, a := range apps {
		var servers []object
		states := object{}
		for i := range a.servers {
			u := fmt.Sprintf("http://10.0.0.%d:80", i+10)
			servers = append(servers, object{"url": u})
			states[u] = "UP"
			if a.health && i >= a.up {
				states[u] = "DOWN"
			}
		}
		lb := object{"servers": servers, "passHostHeader": true}
		if a.health {
			lb["healthCheck"] = object{"path": "/health", "interval": "10s"}
		}
		out = append(out, object{
			"name": a.name + "@docker", "provider": "docker", "type": "loadbalancer", "status": "enabled",
			"loadBalancer": lb, "serverStatus": states,
		})
	}
	for i := range extra {
		out = append(out, object{"name": fmt.Sprintf("extra-%04d@file", i), "provider": "file", "status": "enabled"})
	}
	return out
}

// ServeHTTP answers GET requests like Traefik does.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	switch r.URL.Path {
	case "/api/version":
		reply(object{"Version": Version, "Codename": "chabichou"})
	case "/api/overview":
		reply(object{"http": object{"routers": object{"total": len(routers(s.Extra))}, "services": object{"total": len(services(s.Extra))}}})
	case "/api/http/routers":
		s.page(w, r, routers(s.Extra), reply)
	case "/api/http/services":
		s.page(w, r, services(s.Extra), reply)
	case "/metrics":
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		s.metrics(w)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) page(w http.ResponseWriter, r *http.Request, all []object, reply func(any)) {
	number := func(key string, fallback int) int {
		if n, err := strconv.Atoi(r.URL.Query().Get(key)); err == nil && n > 0 {
			return n
		}
		return fallback
	}
	page, size := number("page", 1), number("per_page", 100)
	if s.PageSize > 0 {
		size = min(size, s.PageSize)
	}
	start := (page - 1) * size
	if start >= len(all) {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	end, next := min(start+size, len(all)), page+1
	if end == len(all) {
		next = 1
	}
	w.Header().Set("X-Next-Page", strconv.Itoa(next))
	reply(all[start:end])
}

// metrics grows the counters by the time passed, with a slow swing in the load
// so that graphs move.
func (s *Server) metrics(w io.Writer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	elapsed := now.Sub(s.last).Seconds()
	s.last = now
	load := 1 + 0.4*float64(now.Unix()%120-60)/60
	var b strings.Builder
	fmt.Fprintf(&b, "# TYPE process_start_time_seconds gauge\nprocess_start_time_seconds %d\n", s.start.Unix())
	b.WriteString("# TYPE traefik_entrypoint_requests_total counter\n")
	var durations strings.Builder
	for i, a := range apps {
		n := a.perSecond * elapsed * load
		s.e4[i] += n * a.share4xx
		s.e5[i] += n * a.share5xx
		s.ok[i] += n * (1 - a.share4xx - a.share5xx)
		s.seconds[i] += n * a.latency / 1000
		// Real series are per entry point; one per app keeps the numbers easy.
		labels := `entrypoint="websecure",method="GET",protocol="http",app="` + a.name + `"`
		for code, v := range map[string]float64{"200": s.ok[i], "404": s.e4[i], "502": s.e5[i]} {
			fmt.Fprintf(&b, "traefik_entrypoint_requests_total{code=%q,%s} %.3f\n", code, labels, v)
		}
		fmt.Fprintf(&durations, "traefik_entrypoint_request_duration_seconds_sum{code=\"200\",%s} %.3f\n", labels, s.seconds[i])
		fmt.Fprintf(&durations, "traefik_entrypoint_request_duration_seconds_count{code=\"200\",%s} %.3f\n", labels, s.ok[i]+s.e4[i]+s.e5[i])
	}
	b.WriteString(durations.String())
	b.WriteString("# TYPE traefik_tls_certs_not_after gauge\n")
	for i, c := range []struct {
		cn   string
		days int
	}{
		{"grafana.example.com", 71},
		{"cloud.example.com", 64},
		{"media.example.com", 52},
		{"vault.example.com", 80},
		{"git.example.com", 9},
		{"home.example.com", 33},
		{"example.com", 47},
		{"old.example.com", -3},
	} {
		// Counted from the start, so the date holds between scrapes.
		fmt.Fprintf(&b, "traefik_tls_certs_not_after{cn=%q,sans=%q,serial=\"%d\"} %d\n",
			c.cn, c.cn, 1000+i, s.start.Add(time.Duration(c.days)*24*time.Hour).Unix())
	}
	_, _ = io.WriteString(w, b.String())
}

package collector

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"slices"
	"time"

	"github.com/patrolon/patrolon-protocol/domain"

	"github.com/patrolon/patrolon-agent-traefik/src/internal/buffer"
	"github.com/patrolon/patrolon-agent-traefik/src/internal/config"
	"github.com/patrolon/patrolon-agent-traefik/src/internal/traefik"
)

// pollBudget is well under the time Run gives a collection, so that a silent
// Traefik is still reported as down.
const pollBudget = 15 * time.Second

// Traefik reads the API and metrics. What cannot be read keeps its last known
// state, as Core removes whatever a snapshot leaves out.
type Traefik struct {
	Config config.Traefik
	// HostName overrides the host name of the API URL.
	HostName string
	// CachePath keeps the last inventory across restarts.
	CachePath string
	Log       *slog.Logger
	// Now is time.Now unless a test sets it.
	Now func() time.Time
	// Budget is the longest one poll may take; 15 seconds when zero.
	Budget time.Duration

	client *traefik.Client
	loaded bool
	last   state
	saved  []byte
	// previous is the scrape the next rates are measured from.
	previous   *traefik.Metrics
	previousAt time.Time
	truncated  map[domain.ResourceKind]bool
}

// state is the last successful answer of each source.
type state struct {
	Version      string            `json:"version"`
	Routes       []domain.Resource `json:"routes"`
	Services     []domain.Resource `json:"services"`
	Certificates []domain.Resource `json:"certificates"`
}

// Name implements Collector.
func (*Traefik) Name() string { return "traefik" }

// Host is the name of the monitored Traefik.
func (t *Traefik) Host() string { return cmp.Or(t.HostName, t.Config.URL.Hostname()) }

// Close drops the connections.
func (t *Traefik) Close() {
	if t.client != nil {
		t.client.Close()
	}
}

func (t *Traefik) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

// Collect implements Collector. An unreadable Traefik is part of the result,
// not an error.
func (t *Traefik) Collect(ctx context.Context) (Batch, error) {
	t.load()
	if t.client == nil {
		t.client = traefik.New(t.Config)
	}
	now := t.now()
	pollCtx, cancel := context.WithTimeout(ctx, cmp.Or(t.Budget, pollBudget))
	defer cancel()
	status, samples := t.poll(pollCtx, now)
	// Only a shutdown, or a caller that gave up, leaves nothing to report.
	if ctx.Err() != nil {
		return Batch{}, ctx.Err()
	}

	system := domain.Resource{
		Kind: domain.KindSystem, ExternalID: domain.SystemExternalID,
		Name: t.Host(), Status: status,
		Attributes: attributes(domain.SystemVersion, t.last.Version),
	}
	resources := slices.Concat([]domain.Resource{system}, t.last.Routes, t.last.Services, t.last.Certificates)
	t.save()
	return Batch{Resources: resources, Samples: samples}, nil
}

func (t *Traefik) poll(ctx context.Context, now time.Time) (domain.Status, []domain.MetricSample) {
	ok, failed := 0, 0
	read := func(what string, err error) bool {
		if err != nil {
			failed++
			t.Log.Warn("Traefik read failed", "source", what, "error", err)
			return false
		}
		ok++
		return true
	}

	version, err := t.client.Version(ctx)
	if read("version", err) {
		t.last.Version = clip(version, 100)
	}
	routers, err := t.client.Routers(ctx)
	if read("routers", err) {
		t.last.Routes = t.limit(domain.KindRoute, routeResources(routers))
	}
	services, err := t.client.Services(ctx)
	if read("services", err) {
		t.last.Services = t.limit(domain.KindService, serviceResources(services))
	}
	apiDown := ok == 0

	var samples []domain.MetricSample
	if t.Config.MetricsURL == nil {
		t.last.Certificates = nil
	} else {
		m, err := t.client.Metrics(ctx)
		if read("metrics", err) {
			t.last.Certificates = t.limit(domain.KindCertificate, certificateResources(m.Certificates, now))
			samples = t.rates(m, now)
		} else {
			t.previous = nil
		}
	}

	t.Log.Debug("Traefik read", "ok", ok, "failed", failed, "routes", len(t.last.Routes), "services", len(t.last.Services))
	switch {
	case apiDown:
		return domain.StatusDown, samples
	case failed > 0:
		return domain.StatusDegraded, samples
	}
	return domain.StatusHealthy, samples
}

// rates turns the counters into values of the host.
func (t *Traefik) rates(m traefik.Metrics, now time.Time) []domain.MetricSample {
	before, at := t.previous, t.previousAt
	// Too close to the last scrape to say anything; keep the older one.
	if before != nil && now.Sub(at) < time.Second {
		return nil
	}
	t.previous, t.previousAt = &m, now
	if before == nil {
		return nil
	}
	r, ok := m.Since(*before, now.Sub(at))
	if !ok {
		return nil
	}
	round := func(v float64) float64 { return math.Round(v*100) / 100 }
	values := map[string]float64{
		domain.MetricRequestsPerSec: round(r.RequestsPerSec),
		domain.MetricError4xxPct:    round(r.Error4xxPct),
		domain.MetricError5xxPct:    round(r.Error5xxPct),
	}
	if r.LatencyMs >= 0 {
		values[domain.MetricLatencyMs] = round(r.LatencyMs)
	}
	return []domain.MetricSample{{At: now.UTC(), Values: values}}
}

func (t *Traefik) load() {
	if t.loaded {
		return
	}
	t.loaded = true
	if t.CachePath == "" {
		return
	}
	data, err := os.ReadFile(t.CachePath)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err == nil {
		err = json.Unmarshal(data, &t.last)
	}
	if err != nil {
		t.Log.Warn("last inventory is unreadable", "error", err)
		t.last = state{}
		return
	}
	t.saved = data
}

func (t *Traefik) save() {
	if t.CachePath == "" {
		return
	}
	data, err := json.Marshal(t.last)
	if err == nil && !bytes.Equal(data, t.saved) {
		if err = buffer.WriteFile(t.CachePath, data); err == nil {
			t.saved = data
		}
	}
	if err != nil {
		t.Log.Error("save last inventory", "error", err)
	}
}

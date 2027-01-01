package traefik

import (
	"bytes"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
)

// Metrics is what one scrape says about requests and certificates.
type Metrics struct {
	// Start is process_start_time_seconds, or 0.
	Start float64
	// Requests are the request counters by label set, DurationSum and
	// DurationCount the latency histogram totals.
	Requests      map[string]Counter
	DurationSum   map[string]float64
	DurationCount map[string]float64
	Certificates  []Certificate
}

// Counter is one request counter.
type Counter struct {
	Code  string
	Value float64
}

// Certificate is one traefik_tls_certs_not_after series.
type Certificate struct {
	CommonName, SANs, Serial string
	NotAfter                 time.Time
}

// Rates are the values between two scrapes.
type Rates struct {
	RequestsPerSec, Error4xxPct, Error5xxPct float64
	// LatencyMs is negative when no request finished.
	LatencyMs float64
}

// parseMetrics reads the Prometheus text format. The entry point series count
// what clients see; without them the service series are used.
func parseMetrics(data []byte) (Metrics, error) {
	var m Metrics
	type set struct {
		requests   map[string]Counter
		sum, count map[string]float64
	}
	newSet := func() set { return set{map[string]Counter{}, map[string]float64{}, map[string]float64{}} }
	sets := map[string]set{"traefik_entrypoint": newSet(), "traefik_service": newSet()}
	traefik := false
	for line := range bytes.Lines(data) {
		name, labels, value, ok := parseLine(strings.TrimSpace(string(line)))
		if !ok {
			continue
		}
		traefik = traefik || strings.HasPrefix(name, "traefik_")
		switch name {
		case "process_start_time_seconds":
			m.Start = value
			continue
		case "traefik_tls_certs_not_after":
			if value > 0 && value < 1<<40 {
				m.Certificates = append(m.Certificates, Certificate{
					CommonName: labels.get("cn"), SANs: labels.get("sans"), Serial: labels.get("serial"),
					NotAfter: time.Unix(int64(value), 0).UTC(),
				})
			}
			continue
		}
		for prefix, s := range sets {
			suffix, found := strings.CutPrefix(name, prefix)
			// The internal entry points carry the requests of this agent.
			if e := labels.get("entrypoint"); !found || e == "traefik" || e == "metrics" {
				continue
			}
			switch suffix {
			case "_requests_total":
				s.requests[labels.raw] = Counter{Code: labels.get("code"), Value: value}
			case "_request_duration_seconds_sum":
				s.sum[labels.raw] = value
			case "_request_duration_seconds_count":
				s.count[labels.raw] = value
			}
		}
	}
	if !traefik {
		return Metrics{}, errors.New("metrics: no Traefik series in the answer")
	}
	s := sets["traefik_entrypoint"]
	if len(s.requests) == 0 {
		s = sets["traefik_service"]
	}
	m.Requests, m.DurationSum, m.DurationCount = s.requests, s.sum, s.count
	return m, nil
}

type labelSet struct {
	raw    string
	values map[string]string
}

func (l labelSet) get(k string) string { return l.values[k] }

// parseLine splits `name{k="v",...} value [timestamp]`.
func parseLine(line string) (name string, labels labelSet, value float64, ok bool) {
	if line == "" || line[0] == '#' {
		return
	}
	end := strings.IndexAny(line, "{ \t")
	if end <= 0 {
		return
	}
	name, line = line[:end], line[end:]
	if line[0] == '{' {
		labels.values = map[string]string{}
		rest := line[1:]
		for {
			rest = strings.TrimLeft(rest, ", ")
			if strings.HasPrefix(rest, "}") {
				break
			}
			key, after, found := strings.Cut(rest, `="`)
			if !found {
				return
			}
			var b strings.Builder
			i := 0
			for ; i < len(after) && after[i] != '"'; i++ {
				c := after[i]
				if c == '\\' && i+1 < len(after) {
					i++
					if c = after[i]; c == 'n' {
						c = '\n'
					}
				}
				b.WriteByte(c)
			}
			if i == len(after) {
				return
			}
			labels.values[key], rest = b.String(), after[i+1:]
		}
		labels.raw = line[:len(line)-len(rest)]
		line = rest[1:]
	}
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return
	}
	value, err := strconv.ParseFloat(fields[0], 64)
	ok = err == nil && !math.IsNaN(value) && !math.IsInf(value, 0)
	return
}

// Since compares two scrapes. It fails when Traefik restarted in between.
func (m Metrics) Since(before Metrics, elapsed time.Duration) (Rates, bool) {
	if elapsed <= 0 || m.Start != before.Start {
		return Rates{}, false
	}
	var total, client, server float64
	for key, c := range m.Requests {
		// A series that is new started at zero.
		d := c.Value - before.Requests[key].Value
		if d < 0 {
			return Rates{}, false
		}
		total += d
		switch {
		case strings.HasPrefix(c.Code, "4"):
			client += d
		case strings.HasPrefix(c.Code, "5"):
			server += d
		}
	}
	delta := func(now, then map[string]float64) (sum float64) {
		for key, v := range now {
			sum += max(0, v-then[key])
		}
		return sum
	}
	r := Rates{RequestsPerSec: total / elapsed.Seconds(), LatencyMs: -1}
	if total > 0 {
		r.Error4xxPct, r.Error5xxPct = 100*client/total, 100*server/total
	}
	if n := delta(m.DurationCount, before.DurationCount); n > 0 {
		r.LatencyMs = 1000 * delta(m.DurationSum, before.DurationSum) / n
	}
	return r, true
}

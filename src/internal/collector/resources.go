package collector

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/patrolon/patrolon-protocol/agentmsg"
	"github.com/patrolon/patrolon-protocol/domain"

	"github.com/patrolon/patrolon-agent-traefik/src/internal/traefik"
)

// Core drops an external id longer than this.
const maxID = 256

// Longest rule and error text sent to Core.
const maxText = 512

const internal = "@internal"

var limits = map[domain.ResourceKind]int{
	domain.KindRoute:       agentmsg.MaxRoutes,
	domain.KindService:     agentmsg.MaxServices,
	domain.KindCertificate: agentmsg.MaxCertificates,
}

// limit keeps what Core accepts of one kind, the same ones every time. It
// warns once until the list fits again.
func (t *Traefik) limit(kind domain.ResourceKind, resources []domain.Resource) []domain.Resource {
	slices.SortFunc(resources, func(a, b domain.Resource) int { return strings.Compare(a.ExternalID, b.ExternalID) })
	resources = slices.CompactFunc(resources, func(a, b domain.Resource) bool { return a.ExternalID == b.ExternalID })
	over := len(resources) > limits[kind]
	if over && !t.truncated[kind] {
		t.Log.Warn("too many resources; the rest is left out", "kind", kind, "found", len(resources), "limit", limits[kind])
	}
	if t.truncated == nil {
		t.truncated = map[domain.ResourceKind]bool{}
	}
	t.truncated[kind] = over
	return resources[:min(len(resources), limits[kind])]
}

func attributes(pairs ...string) map[string]string {
	out := map[string]string{}
	for i := 1; i < len(pairs); i += 2 {
		if pairs[i] != "" {
			out[pairs[i-1]] = pairs[i]
		}
	}
	return out
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// displayName drops the provider, which the id keeps.
func displayName(name string) string {
	short, _, _ := strings.Cut(name, "@")
	return cmp.Or(short, name)
}

// qualified adds the provider to a name that has none.
func qualified(name, provider string) string {
	if name == "" || strings.Contains(name, "@") || provider == "" {
		return name
	}
	return name + "@" + provider
}

func routeResources(routers []traefik.Router) []domain.Resource {
	out := []domain.Resource{}
	for _, r := range routers {
		name := qualified(r.Name, r.Provider)
		id := domain.RoutePrefix + name
		if name == "" || r.Provider == "internal" || strings.HasSuffix(name, internal) || len(id) > maxID {
			continue
		}
		service := qualified(r.Service, r.Provider)
		if service != "" && !strings.HasSuffix(service, internal) {
			service = domain.ServicePrefix + service
		} else {
			service = ""
		}
		tls := len(r.TLS) > 0 && string(r.TLS) != "null"
		rule := traefik.ParseRule(r.Rule)
		// Traefik may quote the rule in an error.
		text := strings.Join(r.Error, "; ")
		if rule.Text == "" && text != "" {
			text = "the rule cannot be read"
		}
		for _, secret := range rule.Secrets {
			text = strings.ReplaceAll(text, secret, "***")
		}
		out = append(out, domain.Resource{
			Kind: domain.KindRoute, ExternalID: id, Name: displayName(name),
			Status: routeStatus(r),
			Attributes: attributes(
				domain.RouteRule, clip(rule.Text, maxText),
				domain.RouteService, clip(service, maxID),
				domain.RouteURL, clip(rule.URL(tls), maxText),
				domain.RouteTLS, strconv.FormatBool(tls),
				domain.RouteEntryPoints, clip(strings.Join(r.EntryPoints, ","), maxText),
				domain.RouteProvider, clip(r.Provider, 100),
				domain.RouteError, clip(text, maxText),
			),
		})
	}
	return out
}

func routeStatus(r traefik.Router) domain.Status {
	switch {
	case r.Status == "disabled":
		return domain.StatusDown
	case r.Status == "warning" || len(r.Error) > 0:
		return domain.StatusDegraded
	case r.Status == "enabled":
		return domain.StatusHealthy
	}
	return domain.StatusUnknown
}

func serviceResources(services []traefik.Service) []domain.Resource {
	out := []domain.Resource{}
	for _, s := range services {
		name := qualified(s.Name, s.Provider)
		id := domain.ServicePrefix + name
		if name == "" || s.Provider == "internal" || strings.HasSuffix(name, internal) || len(id) > maxID {
			continue
		}
		r := domain.Resource{
			Kind: domain.KindService, ExternalID: id, Name: displayName(name),
			Status: domain.StatusUnknown, Attributes: map[string]string{},
		}
		switch s.Status {
		case "enabled":
			r.Status = domain.StatusHealthy
		case "warning":
			r.Status = domain.StatusDegraded
		case "disabled":
			r.Status = domain.StatusDown
		}
		// Traefik lists every server as UP when nothing checks it.
		lb := s.LoadBalancer
		if lb != nil && len(lb.HealthCheck) > 0 && string(lb.HealthCheck) != "null" && len(s.ServerStatus) > 0 {
			up := 0
			for _, status := range s.ServerStatus {
				if status == "UP" {
					up++
				}
			}
			total := max(len(s.ServerStatus), len(lb.Servers))
			r.Attributes[domain.ServiceServersUp] = strconv.Itoa(up)
			r.Attributes[domain.ServiceServersTotal] = strconv.Itoa(total)
			switch {
			case up == 0:
				r.Status = domain.StatusDown
			case up < total && r.Status != domain.StatusDown:
				r.Status = domain.StatusDegraded
			}
		}
		out = append(out, r)
	}
	return out
}

func certificateResources(certs []traefik.Certificate, now time.Time) []domain.Resource {
	out := []domain.Resource{}
	for _, c := range certs {
		san, _, _ := strings.Cut(c.SANs, ",")
		name := cmp.Or(c.CommonName, san, c.Serial)
		// Traefik's own fallback certificate is not one to watch.
		if name == "" || name == "TRAEFIK DEFAULT CERT" {
			continue
		}
		id := domain.CertPrefix + cmp.Or(c.Serial, name)
		if len(id) > maxID {
			continue
		}
		status := domain.StatusHealthy
		if !c.NotAfter.After(now) {
			status = domain.StatusDown
		}
		out = append(out, domain.Resource{
			Kind: domain.KindCertificate, ExternalID: id, Name: clip(name, 200), Status: status,
			Attributes: attributes(domain.CertNotAfter, c.NotAfter.Format(time.RFC3339)),
		})
	}
	return out
}

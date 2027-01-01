// Package traefik reads the API and the Prometheus metrics of Traefik.
package traefik

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/patrolon/patrolon-agent-traefik/src/internal/config"
)

// Limits on what is accepted from Traefik.
const (
	maxPageBytes    = 4 << 20
	maxMetricsBytes = 16 << 20
	perPage         = 100
	maxPages        = 100
)

var errTooLarge = errors.New("response is too large")

// Client sends GET requests and nothing else.
type Client struct {
	cfg  config.Traefik
	http *http.Client
}

// New returns a client that verifies certificates and follows no redirects.
func New(cfg config.Traefik) *Client {
	transport := &http.Transport{
		// No proxy: it would see the password of a plain HTTP endpoint.
		TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2: true,
	}
	return &Client{cfg: cfg, http: &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Close drops idle connections.
func (c *Client) Close() { c.http.CloseIdleConnections() }

func (c *Client) get(ctx context.Context, u *url.URL, limit int64) ([]byte, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, nil, err
	}
	// A metrics endpoint elsewhere does not get the password of the API.
	if c.cfg.Username != "" && u.Scheme == c.cfg.URL.Scheme && u.Host == c.cfg.URL.Host {
		req.SetBasicAuth(c.cfg.Username, string(c.cfg.Password))
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("GET %s: status %d", u.Path, res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, nil, fmt.Errorf("GET %s: %w", u.Path, err)
	}
	if int64(len(data)) > limit {
		return nil, nil, fmt.Errorf("GET %s: %w", u.Path, errTooLarge)
	}
	return data, res.Header, nil
}

// Version is the version of Traefik.
func (c *Client) Version(ctx context.Context) (string, error) {
	data, _, err := c.get(ctx, c.cfg.URL.JoinPath("api", "version"), maxPageBytes)
	if err != nil {
		return "", err
	}
	var v struct{ Version string }
	if err := json.Unmarshal(data, &v); err != nil || v.Version == "" {
		return "", errors.New("/api/version: no version in the answer")
	}
	return v.Version, nil
}

// Router is an HTTP router as the API reports it.
type Router struct {
	Name        string          `json:"name"`
	Provider    string          `json:"provider"`
	Rule        string          `json:"rule"`
	Service     string          `json:"service"`
	Status      string          `json:"status"`
	EntryPoints []string        `json:"entryPoints"`
	TLS         json.RawMessage `json:"tls"`
	Error       []string        `json:"error"`
}

// Service is an HTTP service as the API reports it. The URLs of its servers
// are only counted.
type Service struct {
	Name         string `json:"name"`
	Provider     string `json:"provider"`
	Status       string `json:"status"`
	LoadBalancer *struct {
		Servers     []struct{}      `json:"servers"`
		HealthCheck json.RawMessage `json:"healthCheck"`
	} `json:"loadBalancer"`
	ServerStatus map[string]string `json:"serverStatus"`
}

// Routers lists every HTTP router.
func (c *Client) Routers(ctx context.Context) ([]Router, error) {
	return list[Router](ctx, c, "routers")
}

// Services lists every HTTP service.
func (c *Client) Services(ctx context.Context) ([]Service, error) {
	return list[Service](ctx, c, "services")
}

// list follows X-Next-Page, which points back to 1 on the last page.
func list[T any](ctx context.Context, c *Client, what string) ([]T, error) {
	var all []T
	u := c.cfg.URL.JoinPath("api", "http", what) //nolint:gosec // what is a constant
	for page := 1; page <= maxPages; {
		u.RawQuery = url.Values{"page": {strconv.Itoa(page)}, "per_page": {strconv.Itoa(perPage)}}.Encode()
		data, header, err := c.get(ctx, u, maxPageBytes)
		if err != nil {
			return nil, err
		}
		var items []T
		if err := json.Unmarshal(data, &items); err != nil {
			return nil, fmt.Errorf("%s: %w", u.Path, err)
		}
		all = append(all, items...)
		next, err := strconv.Atoi(header.Get("X-Next-Page"))
		if err != nil || next <= page {
			return all, nil
		}
		page = next
	}
	return nil, fmt.Errorf("%s: more than %d pages", u.Path, maxPages)
}

// Metrics reads the Prometheus endpoint, which must be configured.
func (c *Client) Metrics(ctx context.Context) (Metrics, error) {
	data, _, err := c.get(ctx, c.cfg.MetricsURL, maxMetricsBytes)
	if err != nil {
		return Metrics{}, err
	}
	return parseMetrics(data)
}

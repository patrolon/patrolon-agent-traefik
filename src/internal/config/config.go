// Package config loads the agent configuration from the environment.
package config

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the local agent configuration.
type Config struct {
	Traefik Traefik

	CoreURL     *url.URL
	PairingCode string
	DataDir     string
	// HostName defaults to the host name of TRAEFIK_URL.
	HostName          string
	BufferMaxBytes    int64
	LogLevel          slog.Level
	LogFormat         string
	HeartbeatInterval time.Duration
}

// Traefik is how to reach and read Traefik. TLS certificates are always
// verified.
type Traefik struct {
	URL *url.URL
	// MetricsURL is the Prometheus endpoint, or nil.
	MetricsURL *url.URL
	// Username and Password are for basic auth; empty sends none.
	Username     string
	Password     Secret
	PollInterval time.Duration
}

// Secret never prints itself.
type Secret string

func (Secret) String() string { return "[redacted]" }

// GoString keeps %#v from printing the value.
func (Secret) GoString() string { return "[redacted]" }

// LogValue keeps slog from printing the value.
func (Secret) LogValue() slog.Value { return slog.StringValue("[redacted]") }

// MarshalText keeps encoders from writing the value.
func (Secret) MarshalText() ([]byte, error) { return []byte("[redacted]"), nil }

const maxPasswordFile = 4 << 10

func lookup(getenv func(string) string) func(string, string) string {
	return func(key, fallback string) string {
		if v := getenv(key); v != "" {
			return v
		}
		return fallback
	}
}

// Load reads the configuration using getenv, usually os.Getenv.
func Load(getenv func(string) string) (Config, error) {
	def := lookup(getenv)
	c := Config{
		PairingCode:       strings.ToUpper(strings.TrimSpace(getenv("PATROLON_PAIRING_CODE"))),
		DataDir:           def("PATROLON_DATA_DIR", "/var/lib/patrolon"),
		HostName:          getenv("PATROLON_HOST_NAME"),
		BufferMaxBytes:    32 << 20,
		LogFormat:         def("PATROLON_LOG_FORMAT", "json"),
		HeartbeatInterval: 15 * time.Second,
	}
	var err error
	if c.Traefik, err = loadTraefik(getenv); err != nil {
		return Config{}, err
	}

	raw := getenv("PATROLON_CORE_URL")
	if raw == "" {
		return Config{}, errors.New("PATROLON_CORE_URL is required")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		// The value is not echoed: it may carry credentials.
		return Config{}, errors.New("PATROLON_CORE_URL: want http(s)://host without credentials or query")
	}
	// Plain HTTP exposes the access token and all data to the network, so it
	// needs an explicit yes unless it stays on this machine.
	if u.Scheme == "http" && !Loopback(u.Hostname()) && getenv("PATROLON_ALLOW_HTTP") != "true" {
		return Config{}, errors.New("PATROLON_CORE_URL: http to another machine is not encrypted; use https or set PATROLON_ALLOW_HTTP=true")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	c.CoreURL = u

	if v := getenv("PATROLON_LOG_LEVEL"); v != "" {
		if err := c.LogLevel.UnmarshalText([]byte(v)); err != nil {
			return Config{}, fmt.Errorf("PATROLON_LOG_LEVEL: %w", err)
		}
	}
	if c.LogFormat != "json" && c.LogFormat != "text" {
		return Config{}, fmt.Errorf("PATROLON_LOG_FORMAT: want json or text, got %q", c.LogFormat)
	}
	if v := getenv("PATROLON_BUFFER_MAX_BYTES"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1<<20 {
			return Config{}, fmt.Errorf("PATROLON_BUFFER_MAX_BYTES: want at least 1048576, got %q", v)
		}
		c.BufferMaxBytes = n
	}
	return c, nil
}

func loadTraefik(getenv func(string) string) (Traefik, error) {
	t := Traefik{Username: getenv("TRAEFIK_USERNAME"), PollInterval: 30 * time.Second}
	var err error
	if t.URL, err = httpURL("TRAEFIK_URL", getenv("TRAEFIK_URL")); err != nil {
		return Traefik{}, err
	}
	t.URL.Path = strings.TrimRight(t.URL.Path, "/")
	t.URL.RawPath = ""
	if v := getenv("TRAEFIK_METRICS_URL"); v != "" {
		if t.MetricsURL, err = httpURL("TRAEFIK_METRICS_URL", v); err != nil {
			return Traefik{}, err
		}
	}
	if t.Password, err = password(getenv); err != nil {
		return Traefik{}, err
	}
	if (t.Username == "") != (t.Password == "") {
		return Traefik{}, errors.New("basic auth needs both TRAEFIK_USERNAME and TRAEFIK_PASSWORD_FILE or TRAEFIK_PASSWORD")
	}
	if v := getenv("TRAEFIK_POLL_INTERVAL"); v != "" {
		got, err := time.ParseDuration(v)
		if err != nil || got < 10*time.Second || got > time.Hour {
			return Traefik{}, fmt.Errorf("TRAEFIK_POLL_INTERVAL: want a duration from 10s to 1h, got %q", v)
		}
		t.PollInterval = got
	}
	return t, nil
}

func httpURL(key, raw string) (*url.URL, error) {
	if raw == "" {
		return nil, fmt.Errorf("%s is required", key)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		// The value is not echoed: it may carry credentials.
		return nil, fmt.Errorf("%s: want http(s)://host[:port][/path] without credentials or query", key)
	}
	return u, nil
}

// password prefers the file, which does not show up in the environment. Only
// the line ending is cut: spaces may belong to the password.
func password(getenv func(string) string) (Secret, error) {
	value := getenv("TRAEFIK_PASSWORD")
	if path := getenv("TRAEFIK_PASSWORD_FILE"); path != "" {
		f, err := os.Open(path) //nolint:gosec // configured password file
		if err != nil {
			return "", fmt.Errorf("TRAEFIK_PASSWORD_FILE: %w", err)
		}
		defer func() { _ = f.Close() }()
		data, err := io.ReadAll(io.LimitReader(f, maxPasswordFile+1))
		if err != nil {
			return "", fmt.Errorf("TRAEFIK_PASSWORD_FILE: %w", err)
		}
		if len(data) > maxPasswordFile {
			return "", errors.New("TRAEFIK_PASSWORD_FILE: file is too large for a password")
		}
		value = strings.TrimRight(string(data), "\r\n")
		if value == "" {
			return "", errors.New("TRAEFIK_PASSWORD_FILE: file is empty")
		}
	}
	return Secret(value), nil
}

// Loopback reports whether host names this machine.
func Loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

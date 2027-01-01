package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func load(t *testing.T, extra map[string]string) (Config, error) {
	t.Helper()
	env := map[string]string{"TRAEFIK_URL": "http://traefik:8080/", "PATROLON_CORE_URL": "https://core.example"}
	for k, v := range extra {
		env[k] = v
	}
	return Load(func(k string) string { return env[k] })
}

func TestDefaults(t *testing.T) {
	c, err := load(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Traefik.URL.String() != "http://traefik:8080" || c.Traefik.MetricsURL != nil ||
		c.Traefik.PollInterval != 30*time.Second || c.Traefik.Password != "" {
		t.Errorf("%+v", c.Traefik)
	}
}

func TestPasswordFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(path, []byte(" s3cret \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := load(t, map[string]string{"TRAEFIK_USERNAME": "u", "TRAEFIK_PASSWORD": "other", "TRAEFIK_PASSWORD_FILE": path})
	if err != nil {
		t.Fatal(err)
	}
	if c.Traefik.Password != " s3cret " {
		t.Error("password not read from the file")
	}
	data, err := json.Marshal(c.Traefik) //nolint:gosec // Secret redacts itself
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprintf("%v %+v %#v %s", c, c, c, data), "s3cret") {
		t.Error("password printed")
	}
}

func TestRefused(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"no url":         {"TRAEFIK_URL": ""},
		"scheme":         {"TRAEFIK_URL": "ftp://traefik"},
		"credentials":    {"TRAEFIK_URL": "http://u:hunter2@traefik"}, //nolint:gosec // made up
		"query":          {"TRAEFIK_METRICS_URL": "http://traefik/metrics?token=hunter2"},
		"user only":      {"TRAEFIK_USERNAME": "u"},
		"password only":  {"TRAEFIK_PASSWORD": "hunter2"},
		"missing file":   {"TRAEFIK_USERNAME": "u", "TRAEFIK_PASSWORD_FILE": "/nonexistent"},
		"interval":       {"TRAEFIK_POLL_INTERVAL": "1s"},
		"plain http out": {"PATROLON_CORE_URL": "http://core.example"},
	} {
		_, err := load(t, env)
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: secret in %q", name, err)
		}
	}
}

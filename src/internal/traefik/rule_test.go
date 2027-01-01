package traefik

import (
	"strings"
	"testing"
)

func TestRuleURL(t *testing.T) {
	for rule, want := range map[string]string{
		"Host(`a.example.com`)":                                               "https://a.example.com",
		`Host("a.example.com")`:                                               "https://a.example.com",
		"Host(`a.example.com`, `b.example.com`)":                              "https://a.example.com",
		"Host(`a.example.com`) && PathPrefix(`/api`)":                         "https://a.example.com/api",
		"PathPrefix(`/api`) && Host(`a.example.com`)":                         "https://a.example.com/api",
		"Host(`a.example.com`) || Host(`b.com`) && PathPrefix(`/b`)":          "https://a.example.com",
		"PathPrefix(`/only`) || Host(`b.com`)":                                "https://b.com",
		"(Host(`a.com`) || Host(`b.com`)) && PathPrefix(`/x y`)":              "https://a.com",
		"Host(`a.com`) && !PathPrefix(`/admin`)":                              "https://a.com",
		"!Host(`a.com`) && PathPrefix(`/x`)":                                  "",
		"HostRegexp(`^.+\\.example\\.com$`)":                                  "",
		"PathPrefix(`/api`)":                                                  "",
		"Host(`evil.com/@good.com`)":                                          "",
		"Host(`a.com`":                                                        "",
		"":                                                                    "",
		strings.Repeat("(", 100) + "Host(`a.com`)" + strings.Repeat(")", 100): "",
	} {
		if got := ParseRule(rule).URL(true); got != want {
			t.Errorf("%q: %q, want %q", rule, got, want)
		}
	}
	if got := ParseRule("Host(`a.com`)").URL(false); got != "http://a.com" {
		t.Error(got)
	}
}

func TestRuleMasksValues(t *testing.T) {
	r := ParseRule("Host(`a.com`) && (Header(`X-Token`, `s3cret`) || HeadersRegexp(`Authorization`, `Bearer abc`) || " +
		"Query(`key=hunter2`) || Query(`token`, `tok123`))")
	want := "Host(`a.com`) && (Header(`X-Token`, `***`) || HeadersRegexp(`Authorization`, `***`) || " +
		"Query(`key=***`) || Query(`token`, `***`))"
	if r.Text != want {
		t.Errorf("%s", r.Text)
	}
	if strings.Join(r.Secrets, ",") != "s3cret,Bearer abc,hunter2,tok123" {
		t.Errorf("%v", r.Secrets)
	}
	if got := ParseRule("Header(`X`, `s3cret`) &&").Text; got != "" {
		t.Errorf("unparsable rule kept: %s", got)
	}
}

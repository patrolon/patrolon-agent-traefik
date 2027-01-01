package traefik

import (
	"net/url"
	"slices"
	"strings"
)

// Limits on one rule.
const (
	maxRule  = 4096
	maxDepth = 32
	maxAlts  = 64
)

// Rule is what may leave the agent of a router rule.
type Rule struct {
	// Text is the rule with header and query values masked, or empty when the
	// rule cannot be parsed and so cannot be masked.
	Text string
	// Host and PathPrefix are of the first alternative that names a host with
	// Host(); HostRegexp never gives one.
	Host, PathPrefix string
	// Secrets are the values that were masked.
	Secrets []string
}

// URL is the address the rule names, or empty.
func (r Rule) URL(tls bool) string {
	if r.Host == "" {
		return ""
	}
	u := url.URL{Scheme: "http", Host: r.Host, Path: r.PathPrefix}
	if tls {
		u.Scheme = "https"
	}
	return u.String()
}

const mask = "***"

// alt is one way a rule can match.
type alt struct{ host, path string }

type token struct {
	kind       byte // 'i' name, 's' string, or the operator itself
	text       string
	start, end int // of the string literal, quotes included
}

type parser struct {
	tokens []token
	at     int
	depth  int
	// masked are the literals to replace.
	masked  []token
	secrets []string
}

// ParseRule reads the rule syntax of Traefik v2 and v3.
func ParseRule(rule string) Rule {
	if len(rule) > maxRule {
		return Rule{}
	}
	tokens, ok := lex(rule)
	if !ok {
		return Rule{}
	}
	p := &parser{tokens: tokens}
	alts, ok := p.or()
	if !ok || p.at != len(p.tokens) {
		return Rule{}
	}
	out := Rule{Secrets: p.secrets}
	slices.SortFunc(p.masked, func(a, b token) int { return b.start - a.start })
	text := rule
	for _, t := range p.masked {
		// A value of the form key=value keeps its key.
		value := mask
		if key, _, found := strings.Cut(t.text, "="); found && strings.HasPrefix(t.text, key+"=") && t.kind == 'q' {
			value = key + "=" + mask
		}
		text = text[:t.start] + "`" + value + "`" + text[t.end:]
	}
	out.Text = text
	for _, a := range alts {
		if a.host != "" {
			out.Host, out.PathPrefix = a.host, a.path
			break
		}
	}
	return out
}

func lex(s string) ([]token, bool) {
	var out []token
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '(' || c == ')' || c == ',' || c == '!':
			out = append(out, token{kind: c})
			i++
		case (c == '&' || c == '|') && i+1 < len(s) && s[i+1] == c:
			out = append(out, token{kind: c})
			i += 2
		case c == '`' || c == '"':
			j := i + 1
			for ; j < len(s) && s[j] != c; j++ {
				if c == '"' && s[j] == '\\' {
					j++
				}
			}
			if j >= len(s) {
				return nil, false
			}
			out = append(out, token{kind: 's', text: s[i+1 : j], start: i, end: j + 1})
			i = j + 1
		case isLetter(c):
			j := i + 1
			for j < len(s) && isLetter(s[j]) {
				j++
			}
			out = append(out, token{kind: 'i', text: s[i:j]})
			i = j
		default:
			return nil, false
		}
	}
	return out, true
}

func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }

func (p *parser) peek() byte {
	if p.at < len(p.tokens) {
		return p.tokens[p.at].kind
	}
	return 0
}

func (p *parser) take(kind byte) bool {
	if p.peek() != kind {
		return false
	}
	p.at++
	return true
}

func (p *parser) or() ([]alt, bool) {
	out, ok := p.and()
	for ok && p.take('|') {
		var more []alt
		more, ok = p.and()
		out = append(out, more...)
		out = out[:min(len(out), maxAlts)]
	}
	return out, ok
}

func (p *parser) and() ([]alt, bool) {
	out, ok := p.unary()
	for ok && p.take('&') {
		var right []alt
		right, ok = p.unary()
		var both []alt
		for _, a := range out {
			for _, b := range right {
				if len(both) == maxAlts {
					break
				}
				if a.host == "" {
					a.host = b.host
				}
				if a.path == "" {
					a.path = b.path
				}
				both = append(both, a)
			}
		}
		out = both
	}
	return out, ok
}

func (p *parser) unary() ([]alt, bool) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxDepth {
		return nil, false
	}
	switch {
	case p.take('!'):
		// What a rule excludes names no address.
		_, ok := p.unary()
		return []alt{{}}, ok
	case p.take('('):
		out, ok := p.or()
		return out, ok && p.take(')')
	}
	return p.matcher()
}

func (p *parser) matcher() ([]alt, bool) {
	if p.peek() != 'i' {
		return nil, false
	}
	name := p.tokens[p.at].text
	p.at++
	if !p.take('(') {
		return nil, false
	}
	var args []token
	for p.peek() == 's' {
		args = append(args, p.tokens[p.at])
		p.at++
		if !p.take(',') {
			break
		}
	}
	if !p.take(')') {
		return nil, false
	}
	p.mask(name, args)

	var out []alt
	for _, a := range args {
		switch {
		case name == "Host" && validHost(a.text):
			out = append(out, alt{host: a.text})
		case name == "PathPrefix" && validPath(a.text):
			out = append(out, alt{path: a.text})
		}
	}
	if len(out) == 0 {
		out = []alt{{}}
	}
	return out[:min(len(out), maxAlts)], true
}

// mask hides what may be a credential: header and query values.
func (p *parser) mask(name string, args []token) {
	header := strings.HasPrefix(name, "Header")
	query := strings.HasPrefix(name, "Query")
	if !header && !query {
		return
	}
	for i, a := range args {
		_, value, pair := strings.Cut(a.text, "=")
		switch {
		case query && pair:
			a.kind = 'q'
		case i == 0:
			continue
		default:
			value = a.text
		}
		p.masked = append(p.masked, a)
		if value != "" {
			p.secrets = append(p.secrets, value)
		}
	}
}

func validHost(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	return !strings.ContainsFunc(h, func(r rune) bool {
		return (r >= 128 || !isLetter(byte(r))) /* #nosec G115 -- below 128 */ && (r < '0' || r > '9') && r != '.' && r != '-' && r != '_'
	})
}

func validPath(s string) bool {
	return strings.HasPrefix(s, "/") && len(s) <= 512 && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == 127 })
}

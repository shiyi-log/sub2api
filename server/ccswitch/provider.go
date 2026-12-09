// Package ccswitch exchanges individual provider links with CC Switch.
package ccswitch

import (
	"errors"
	"net/url"
	"strings"
)

type Provider struct {
	Name      string `json:"name"`
	Endpoint  string `json:"endpoint"`
	App       string `json:"app"`
	APIFormat string `json:"api_format"`
	Model     string `json:"model,omitempty"`
	APIKey    string `json:"-"`
}

func (p *Provider) validate() error {
	p.Name = strings.TrimSpace(p.Name)
	p.Endpoint = strings.TrimSpace(p.Endpoint)
	endpoint, err := url.Parse(p.Endpoint)
	if err != nil || endpoint.Scheme != "https" && endpoint.Scheme != "http" ||
		endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" ||
		endpoint.ForceQuery || endpoint.Fragment != "" || endpoint.Opaque != "" {
		return errors.New("invalid provider endpoint")
	}
	if p.Name == "" || len(p.Name) > 200 || len(p.Model) > 256 || p.APIKey == "" ||
		len(p.APIKey) > 4096 || strings.ContainsAny(p.APIKey, " \t\r\n\x00") {
		return errors.New("invalid provider name, model, or key")
	}
	defaultFormat := map[string]string{"codex": "openai_responses", "claude": "anthropic", "gemini": "gemini_native"}[p.App]
	if defaultFormat == "" {
		return errors.New("unsupported CC Switch client")
	}
	if p.APIFormat == "" {
		p.APIFormat = defaultFormat
	}
	if p.APIFormat != defaultFormat &&
		!(p.App == "claude" && (p.APIFormat == "openai_chat" || p.APIFormat == "openai_responses")) {
		return errors.New("API format is incompatible with the CC Switch client")
	}
	return nil
}

// Parse reads provider metadata only. Script and embedded configuration fields
// are never evaluated or retained.
func Parse(link string) (Provider, error) {
	if len(link) > 65536 {
		return Provider{}, errors.New("CC Switch link is too long")
	}
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil || u.Scheme != "ccswitch" || u.Host != "v1" ||
		u.Path != "/import" || u.Fragment != "" || u.User != nil {
		return Provider{}, errors.New("invalid CC Switch import link")
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return Provider{}, errors.New("invalid CC Switch parameters")
	}
	for _, field := range []string{"resource", "app", "name", "endpoint", "model", "apiFormat", "apiKey"} {
		if len(q[field]) > 1 {
			return Provider{}, errors.New("duplicate CC Switch provider field")
		}
	}
	if q.Get("resource") != "provider" {
		return Provider{}, errors.New("only CC Switch provider links are supported")
	}
	p := Provider{Name: q.Get("name"), Endpoint: q.Get("endpoint"), App: q.Get("app"),
		APIFormat: q.Get("apiFormat"), Model: q.Get("model"), APIKey: q.Get("apiKey")}
	if err := p.validate(); err != nil {
		return Provider{}, err
	}
	return p, nil
}

// Build generates a provider link for an endpoint already normalized for its client.
func Build(p Provider) (string, error) {
	if err := p.validate(); err != nil {
		return "", err
	}
	q := url.Values{
		"resource": {"provider"}, "app": {p.App}, "name": {p.Name},
		"endpoint": {p.Endpoint}, "apiFormat": {p.APIFormat}, "apiKey": {p.APIKey},
	}
	if p.Model != "" {
		q.Set("model", p.Model)
	}
	return "ccswitch://v1/import?" + q.Encode(), nil
}

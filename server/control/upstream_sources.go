package control

import "net/http"

// externalSources classifies source keys by declared site and actual endpoint.
// An unassigned CC Switch import is a standalone external source unless its
// endpoint belongs to the control plane's registered owned instances.
type externalSources struct {
	sites        map[string]Site
	ownedOrigins map[string]bool
}

func newExternalSources(sites []Site) externalSources {
	result := externalSources{
		sites:        make(map[string]Site, len(sites)),
		ownedOrigins: make(map[string]bool),
	}
	for _, site := range sites {
		result.sites[site.ID] = site
		if !site.Owned {
			continue
		}
		for _, endpoint := range []string{site.BaseURL, site.GatewayURL} {
			if origin := siteOrigin(endpoint); origin != "" {
				result.ownedOrigins[origin] = true
			}
		}
	}
	return result
}

func (s externalSources) check(key GatewayKey, keepExisting bool) error {
	site, known := s.sites[key.SiteID]
	if key.SiteID != "" && !known {
		return ErrNotFound
	}
	if key.SiteID == "" && (key.AccountID != "" || key.Status != "imported") {
		return issue(http.StatusBadRequest, "invalid_source", "该密钥缺少有效的外部来源")
	}
	if !keepExisting && (site.Owned || s.ownedOrigins[siteOrigin(key.Endpoint)]) {
		return issue(http.StatusBadRequest, "owned_upstream_source", "上游接入需要选择外部来源的调用密钥")
	}
	return nil
}

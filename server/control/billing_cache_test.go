package control

import (
	"net/url"
	"sub2api-manager/server/remote"
	"testing"
	"time"
)

func TestBillingSnapshotScope(t *testing.T) {
	p := localPanel{site: Site{ID: "a", BaseURL: "https://site.test"}, auth: remote.Auth{Token: "test-key"}}
	q := remote.BillingQuery{Start: time.Now(), End: time.Now().Add(time.Hour), Page: 2, PageSize: 20}
	v := url.Values{"model": {"m"}}
	a := billingAnchor{Total: 9, ID: 99, At: q.Start, Known: 2}
	v.Set("snapshot", p.snapshot(q, v, a))
	if got, err := p.anchor(q, v); err != nil || got.Total != a.Total || got.ID != a.ID {
		t.Fatal(got, err)
	}
	for _, field := range []string{"record", "source", "model", "snapshot"} {
		changed, _ := url.ParseQuery(v.Encode())
		changed.Set(field, "other")
		if _, err := p.anchor(q, changed); err == nil {
			t.Fatal("错误接受了变化的筛选条件", field)
		}
	}
	p.auth.Token = "changed"
	if _, err := p.anchor(q, v); err == nil {
		t.Fatal("重绑凭证后仍接受旧快照")
	}
}

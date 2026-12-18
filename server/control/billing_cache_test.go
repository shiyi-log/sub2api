package control

import (
	"database/sql"
	"net/url"
	"testing"
	"time"

	"sub2api-manager/server/remote"
)

func TestBillingSnapshotScope(t *testing.T) {
	store, err := NewStore(&sql.DB{}, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	p := localPanel{site: Site{ID: "a", BaseURL: "https://site.test"}, auth: remote.Auth{Token: "test-key"}, snapshotKey: store.billingSnapshotKey}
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
	other := p
	other.snapshotKey = []byte(p.auth.Token)
	if _, err := other.anchor(q, v); err == nil {
		t.Fatal("网关凭证不能作为管理台快照签名密钥")
	}
	p.auth.Token = "changed"
	if _, err := p.anchor(q, v); err == nil {
		t.Fatal("重绑凭证后仍接受旧快照")
	}
}

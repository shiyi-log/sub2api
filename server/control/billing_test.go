package control

import (
	"net/url"
	"testing"
	"time"
)

func TestBillingQuery(t *testing.T) {
	now := time.Date(2025, 2, 28, 16, 1, 0, 0, time.UTC)
	q, err := billingQuery(url.Values{}, now)
	if err != nil || q.Start.Format(time.RFC3339) != "2025-03-01T00:00:00+08:00" || q.End.Sub(q.Start) != 24*time.Hour {
		t.Fatalf("北京时间默认窗口不正确: %v %v", q, err)
	}
	for _, raw := range []string{"start_date=2025-02-28", "start_date=2025-02-27&end_date=2025-02-26",
		"start_date=2025-01-01&end_date=2025-02-01", "start_date=2025-02-29&end_date=2025-03-01",
		"start_date=2025-03-01&end_date=2025-03-02", "page_size=501", "page=-1", "page=bad", "page=2147483648", "page_size=0"} {
		query, _ := url.ParseQuery(raw)
		if _, err := billingQuery(query, now); err == nil {
			t.Errorf("接受了无效查询 %s", raw)
		}
	}
	deep, err := billingQuery(url.Values{"page": {"10001"}, "page_size": {"20"}}, now)
	if err != nil || deep.Page != 10001 {
		t.Fatal("已归档月账单应支持超过 20 万条的分页")
	}
	query, _ := url.ParseQuery("start_date=2025-01-01&end_date=2025-01-31&page=2&page_size=25")
	q, err = billingQuery(query, now)
	if err != nil || q.Page != 2 || q.PageSize != 25 || q.End.Sub(q.Start) != 31*24*time.Hour {
		t.Errorf("合法查询被拒绝: %v %v", q, err)
	}
}

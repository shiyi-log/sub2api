package control

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"sub2api-manager/server/remote"
)

type scoreGroup struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Platform string         `json:"platform"`
	Status   string         `json:"status"`
	Accounts []scoreAccount `json:"accounts"`
}

type scoreAccount struct {
	Schedulable *bool  `json:"schedulable,omitempty"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Platform    string `json:"platform"`
	Type        string `json:"type"`
	Status      string `json:"status"`
}

type scoreGroupAccount struct {
	Schedulable *bool   `json:"schedulable"`
	ID          int64   `json:"id"`
	Name        string  `json:"name"`
	Platform    string  `json:"platform"`
	Type        string  `json:"type"`
	Status      string  `json:"status"`
	GroupIDs    []int64 `json:"group_ids"`
}

func (s *Server) localScoreGroups(w http.ResponseWriter, r *http.Request) {
	panel, err := s.localPanel(r.Context())
	if err != nil {
		problem(w, err)
		return
	}
	groups, err := readScoreGroups(r.Context(), panel)
	if err != nil {
		var upstream *remote.Error
		if errors.As(err, &upstream) && upstream.Kind == "permission" {
			err = issue(403, "local_groups_permission", "请检查本机自有站点管理凭证的分组和账户列表读取权限及授权范围。")
		}
		problem(w, err)
		return
	}
	reply(w, http.StatusOK, groups)
}

// 评分目录与近期账单独立读取。原站 /groups/all 默认仅含活跃分组，改用无状态筛选的分页接口。
func readScoreGroups(ctx context.Context, panel localPanel) ([]scoreGroup, error) {
	out := []scoreGroup{}
	seen := make(map[int64]bool)
	incomplete := issue(502, "incomplete_score_groups", "本机分组目录未读全，请刷新后重试。")
	var total, size int
	for page := 1; ; page++ {
		path := subGroupsPath + "?page=" + strconv.Itoa(page) + "&page_size=100&sort_by=id&sort_order=asc"
		result, err := adminRead[struct {
			Items    []nativeGroup `json:"items"`
			Total    *int          `json:"total"`
			Page     int           `json:"page"`
			PageSize int           `json:"page_size"`
		}](ctx, panel.client, panel.auth, path)
		if err != nil {
			return nil, err
		}
		if result.Page != page || result.PageSize <= 0 || result.Total == nil || result.Items == nil {
			return nil, incomplete
		}
		if page == 1 {
			total, size = *result.Total, result.PageSize
		}
		// 中途新增、删除或重复翻页都可能导致遗漏，不能把部分目录作为完整总数。
		if *result.Total != total || result.PageSize != size || len(result.Items) != min(size, total-len(out)) {
			return nil, incomplete
		}
		for _, g := range result.Items {
			if g.ID <= 0 || seen[g.ID] {
				return nil, incomplete
			}
			seen[g.ID] = true
			out = append(out, scoreGroup{ID: strconv.FormatInt(g.ID, 10), Name: g.Name, Platform: g.Platform, Status: g.Status, Accounts: []scoreAccount{}})
		}
		if len(out) == total {
			break
		}
	}
	accounts, err := readScoreGroupAccounts(ctx, panel)
	if err != nil {
		return nil, err
	}
	byGroup := make(map[string][]scoreAccount, len(out))
	for _, account := range accounts {
		item := scoreAccount{
			ID: strconv.FormatInt(account.ID, 10), Name: account.Name,
			Platform: account.Platform, Type: account.Type, Status: account.Status, Schedulable: account.Schedulable,
		}
		joined := make(map[int64]bool)
		for _, groupID := range account.GroupIDs {
			if joined[groupID] || !seen[groupID] {
				continue
			}
			joined[groupID] = true
			id := strconv.FormatInt(groupID, 10)
			byGroup[id] = append(byGroup[id], item)
		}
	}
	for i := range out {
		if groupAccounts := byGroup[out[i].ID]; groupAccounts != nil {
			out[i].Accounts = groupAccounts
		}
	}
	return out, nil
}

func readScoreGroupAccounts(ctx context.Context, panel localPanel) ([]scoreGroupAccount, error) {
	const size = 100
	out := []scoreGroupAccount{}
	seen := make(map[int64]bool)
	var total int
	for page := 1; ; page++ {
		path := subAccountsPath + "?page=" + strconv.Itoa(page) + "&page_size=" + strconv.Itoa(size) + "&sort_by=id&sort_order=asc"
		result, err := adminRead[struct {
			Items    []scoreGroupAccount `json:"items"`
			Total    *int                `json:"total"`
			Page     int                 `json:"page"`
			PageSize int                 `json:"page_size"`
		}](ctx, panel.client, panel.auth, path)
		if err != nil {
			return nil, err
		}
		if result.Page != page || result.Total == nil || *result.Total < 0 || result.PageSize != size || result.Items == nil {
			return nil, issue(502, "incomplete_score_accounts", "本机账户目录未读全，请刷新后重试。")
		}
		if page == 1 {
			total = *result.Total
		}
		if *result.Total != total || len(result.Items) != min(size, total-len(out)) {
			return nil, issue(502, "incomplete_score_accounts", "本机账户目录未读全，请刷新后重试。")
		}
		for _, account := range result.Items {
			if account.ID <= 0 || seen[account.ID] {
				return nil, issue(502, "incomplete_score_accounts", "本机账户目录未读全，请刷新后重试。")
			}
			seen[account.ID] = true
			out = append(out, account)
		}
		if len(out) == total {
			return out, nil
		}
	}
}

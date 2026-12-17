package control

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"sub2api-manager/server/remote"
)

type scoreGroup struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Platform string `json:"platform"`
	Status   string `json:"status"`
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
			err = issue(403, "local_groups_permission", "请检查本机自有站点管理凭证的分组列表读取权限和授权范围。")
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
			out = append(out, scoreGroup{ID: strconv.FormatInt(g.ID, 10), Name: g.Name, Platform: g.Platform, Status: g.Status})
		}
		if len(out) == total {
			return out, nil
		}
	}
}

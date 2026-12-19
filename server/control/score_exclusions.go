package control

import (
	"context"
	"errors"
	"net/http"
)

const exclusionKind = "score_exclusion"

func (s *Server) scoreExclusions(ctx context.Context, siteID string) (map[string]bool, error) {
	rows, err := s.store.List(ctx, exclusionKind, siteID)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]bool, len(rows))
	for _, r := range rows {
		ids[r.Key] = true
	}
	return ids, nil
}

// 排除规则只绑定自有站点与原生账户编号，不通过用户名或邮箱跨站匹配。
func (s *Server) setScoreExclusion(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Excluded *bool `json:"excluded"`
	}
	if err := decode(r, &in); err != nil {
		problem(w, err)
		return
	}
	id := r.PathValue("account")
	if _, err := numericID(id); err != nil || in.Excluded == nil {
		problem(w, invalidAdminInput())
		return
	}
	ctx := r.Context()
	siteID := r.PathValue("site")
	err := s.store.WithLock(ctx, schedulerKind, func() error {
		// 排除状态变更与评分补测派发串行，返回成功后不会再启动旧状态下的新请求。
		s.scoreProbeDispatchMu.Lock()
		defer s.scoreProbeDispatchMu.Unlock()
		if _, _, err := s.siteRecord(ctx, siteID, ownedSite); err != nil {
			return err
		}
		rec, err := s.store.GetByKey(ctx, exclusionKind, siteID, id)
		if errors.Is(err, ErrNotFound) {
			if !*in.Excluded {
				return nil
			}
			_, err = s.store.Insert(ctx, Record{Kind: exclusionKind, Scope: siteID, Key: id})
			return err
		}
		if err != nil {
			return err
		}
		if !*in.Excluded {
			return s.store.Delete(ctx, rec.Kind, rec.ID, rec.Version)
		}
		return nil
	})
	if err != nil {
		problem(w, err)
		return
	}
	action := "score.exclude"
	if !*in.Excluded {
		action = "score.include"
	}
	s.audit(ctx, action, siteID, id, "ok")
	reply(w, 200, map[string]bool{"excluded": *in.Excluded})
}

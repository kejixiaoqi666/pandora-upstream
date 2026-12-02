package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/identity/model"
	"github.com/aegispanel/aegis/internal/module/identity/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

var groupCodeRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// ListGroups 列出全部用户组（含组内用户数），按建组时间。
func (s *Service) ListGroups(ctx context.Context) ([]Group, error) {
	rows, err := s.repo.ListGroups(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Group, 0, len(rows))
	for _, r := range rows {
		desc := ""
		if r.Description != nil {
			desc = *r.Description
		}
		out = append(out, Group{
			ID:          r.ID,
			Code:        r.Code,
			Name:        r.Name,
			Description: desc,
			Users:       r.Users,
			Status:      r.Status,
		})
	}
	return out, nil
}

// AdminListGroups 是后台用户组列表：ListGroups 再补引用计数与把组列入仅限名单的权限组（经 OpsGroupUsage，一次调用）。
func (s *Service) AdminListGroups(ctx context.Context) ([]Group, error) {
	out, err := s.ListGroups(ctx)
	if err != nil {
		return nil, err
	}
	gu, err := s.needGroupUsage()
	if err != nil {
		return nil, err
	}
	usage, err := gu.GroupUsage(ctx)
	if err != nil {
		return nil, err
	}
	for i := range out {
		u, ok := usage[out[i].ID]
		if !ok {
			out[i].ExclusivePools = []PoolRef{}
			continue
		}
		out[i].Plans = u.Plans
		out[i].Coupons = u.Coupons
		if u.ExclusivePools == nil {
			out[i].ExclusivePools = []PoolRef{}
		} else {
			out[i].ExclusivePools = u.ExclusivePools
		}
	}
	return out, nil
}

// CreateGroup 新建用户组；code 为空时由名称生成；code 重复回 409。
func (s *Service) CreateGroup(ctx context.Context, code, name, description string) (uuid.UUID, error) {
	code, name, descPtr, err := validateGroup(code, name, description)
	if err != nil {
		return uuid.Nil, err
	}
	g := model.UserGroup{Code: code, Name: name, Description: descPtr, Status: GroupActive}
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.repo.InsertGroup(ctx, &g); err != nil {
			if errors.Is(err, repo.ErrDuplicate) {
				return errs.Newf(errs.Conflict, "这个分组标识已存在")
			}
			return err
		}
		return s.writeAudit(ctx, auditsvc.Event{
			Action:       ActionUserGroupSaved,
			ResourceType: ResourceUserGroup,
			ResourceID:   &g.ID,
			Data:         map[string]any{"code": code, "name": name},
		})
	})
	if err != nil {
		return uuid.Nil, err
	}
	return g.ID, nil
}

// UpdateGroup 改用户组的名称与说明（code 不可改）；不存在回 404。
func (s *Service) UpdateGroup(ctx context.Context, id uuid.UUID, name, description string) error {
	name, descPtr, err := validateGroupNameDesc(name, description)
	if err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		ok, err := s.repo.UpdateGroup(ctx, id, name, descPtr)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		return s.writeAudit(ctx, auditsvc.Event{
			Action:       ActionUserGroupSaved,
			ResourceType: ResourceUserGroup,
			ResourceID:   &id,
			Data:         map[string]any{"name": name},
		})
	})
}

// SetGroupStatus 停用或启用用户组；不存在回 404。幂等：已是目标状态也返回成功（照样记一条审计）。
// 停用只挡新成员（AssignGroup、批量生成），已有成员看到的套餐、专属价、权限组、订阅域名都不变。
func (s *Service) SetGroupStatus(ctx context.Context, id uuid.UUID, disabled bool) error {
	status := GroupActive
	if disabled {
		status = GroupDisabled
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		ok, err := s.repo.SetGroupStatus(ctx, id, status)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		return s.writeAudit(ctx, auditsvc.Event{
			Action:       ActionUserGroupStatusChanged,
			ResourceType: ResourceUserGroup,
			ResourceID:   &id,
			Data:         map[string]any{"status": status},
		})
	})
}

// DeleteGroup 删除一个没有用户、也没被权限组、套餐可见名单、优惠券引用的用户组；不存在回 404。
func (s *Service) DeleteGroup(ctx context.Context, id uuid.UUID) error {
	return s.tx.Do(ctx, func(ctx context.Context) error {
		ok, err := s.repo.LockGroup(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		n, err := s.repo.GroupUserCount(ctx, id)
		if err != nil {
			return err
		}
		if n > 0 {
			return errs.Newf(errs.Conflict, "这个分组下还有用户，先把他们移出去")
		}
		// 套餐可见名单对组是级联删除，外键兜不住：删了套餐就对谁都不可见，所以先查引用（草稿与在售套餐都算）
		if err := s.ensureGroupUnused(ctx, id); err != nil {
			return err
		}
		// 已注销账号不算组内用户，也不能再改组（AssignGroup 回 409），删组时在同一事务里解绑。
		if _, err := s.repo.DetachDeletedFromGroup(ctx, id); err != nil {
			return err
		}
		ok, err = s.repo.DeleteGroup(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		return s.writeAudit(ctx, auditsvc.Event{
			Action:       ActionUserGroupDeleted,
			ResourceType: ResourceUserGroup,
			ResourceID:   &id,
		})
	})
}

func validateGroup(code, name, description string) (string, string, *string, error) {
	name, descPtr, err := validateGroupNameDesc(name, description)
	if err != nil {
		return "", "", nil, err
	}
	code = strings.ToLower(strings.TrimSpace(code))
	if code == "" {
		code = groupSlug(name)
	}
	if !groupCodeRe.MatchString(code) {
		return "", "", nil, errs.Invalid(map[string]string{"code": "标识只能用小写字母、数字、- 和 _，最多 64 位"})
	}
	return code, name, descPtr, nil
}

func validateGroupNameDesc(name, description string) (string, *string, error) {
	name, ok := cleanText(name)
	if !ok || utf8.RuneCountInString(name) < 1 || utf8.RuneCountInString(name) > 64 {
		return "", nil, errs.Invalid(map[string]string{"name": "分组名必填，最多 64 字"})
	}
	desc, ok := cleanText(description)
	if !ok || utf8.RuneCountInString(desc) > 500 {
		return "", nil, errs.Invalid(map[string]string{"description": "说明最多 500 字"})
	}
	var descPtr *string
	if desc != "" {
		descPtr = &desc
	}
	return name, descPtr, nil
}

func groupSlug(name string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(name) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			b.WriteRune(c)
		case c == ' ' || c == '-' || c == '_':
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		buf := make([]byte, 4)
		if _, err := rand.Read(buf); err != nil {
			return "group"
		}
		s = "group-" + hex.EncodeToString(buf)
	}
	if len(s) > 64 {
		s = strings.TrimRight(s[:64], "-")
	}
	return s
}

// ensureGroupUnused 删组前拒绝仍被权限组、套餐可见名单、优惠券引用的组。
func (s *Service) ensureGroupUnused(ctx context.Context, id uuid.UUID) error {
	gu, err := s.needGroupUsage()
	if err != nil {
		return err
	}
	usage, err := gu.GroupUsage(ctx)
	if err != nil {
		return err
	}
	u := usage[id]
	switch {
	case len(u.ExclusivePools) > 0:
		names := make([]string, 0, len(u.ExclusivePools))
		for _, p := range u.ExclusivePools {
			names = append(names, "「"+p.Name+"」")
		}
		return errs.Newf(errs.Conflict, "权限组"+strings.Join(names, "、")+"限定了这个用户组，先把它从这些权限组的名单里移除")
	case u.Plans > 0:
		return errs.Newf(errs.Conflict, "还有套餐按这个分组控制可见性，先解除")
	case u.Coupons > 0:
		return errs.Newf(errs.Conflict, "还有优惠券限定了这个分组，先解除")
	}
	return nil
}

//
//
// Tencent is pleased to support the open source community by making Tencent Cloud AIGate available.
//
// Copyright (C) 2026 Tencent.
// All rights reserved.
//
// If you have downloaded a copy of the Tencent Cloud AIGate source code from Tencent,
// please note that Tencent Cloud AIGate source code is licensed under the Apache 2.0 License,
// A copy of the Apache 2.0 License is included in this file.
//
//

package model

import (
	"context"
	"fmt"
	"sort"
	"time"

	"gorm.io/gorm"
)

// GroupAdmin 部门管理员与分组的绑定（多对多：一个管理员可管多个分组，一个分组可有多个管理员）。
type GroupAdmin struct {
	ID        uint      `gorm:"primaryKey"`
	UserID    uint      `gorm:"not null;index:idx_user_group_admins_user_id;uniqueIndex:uk_user_group_admins,priority:1"`
	GroupID   uint      `gorm:"not null;index:idx_user_group_admins_group_id;uniqueIndex:uk_user_group_admins,priority:2"`
	CreatedAt time.Time `gorm:"not null"`
}

// TableName 绑定表表名。
func (GroupAdmin) TableName() string { return "user_group_admins" }

// ListGroupAdminUserIDs 返回分组下全部管理员用户 ID（按用户 ID 升序）。
func (s *Store) ListGroupAdminUserIDs(ctx context.Context, groupID uint) ([]uint, error) {
	var ids []uint
	if err := s.db.WithContext(ctx).Model(&GroupAdmin{}).
		Where("group_id = ?", groupID).
		Order("user_id ASC").
		Pluck("user_id", &ids).Error; err != nil {
		return nil, fmt.Errorf("list group admin user ids: %w", err)
	}
	return ids, nil
}

// ListAdminGroupIDs 返回用户可管理的全部分组 ID（按分组 ID 升序）。
func (s *Store) ListAdminGroupIDs(ctx context.Context, userID uint) ([]uint, error) {
	var ids []uint
	if err := s.db.WithContext(ctx).Model(&GroupAdmin{}).
		Where("user_id = ?", userID).
		Order("group_id ASC").
		Pluck("group_id", &ids).Error; err != nil {
		return nil, fmt.Errorf("list admin group ids: %w", err)
	}
	return ids, nil
}

// ReplaceGroupAdmins 在事务内全量替换分组的部门管理员绑定（输入去重并按用户 ID 升序写入）；
// 不校验目标用户是否存在或具备何种业务角色。
func (s *Store) ReplaceGroupAdmins(ctx context.Context, groupID uint, userIDs []uint) error {
	seen := make(map[uint]struct{}, len(userIDs))
	unique := make([]uint, 0, len(userIDs))
	for _, id := range userIDs {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	sort.Slice(unique, func(i, j int) bool { return unique[i] < unique[j] })
	rows := make([]GroupAdmin, 0, len(unique))
	for _, id := range unique {
		rows = append(rows, GroupAdmin{UserID: id, GroupID: groupID})
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("group_id = ?", groupID).Delete(&GroupAdmin{}).Error; err != nil {
			return fmt.Errorf("clear group admins: %w", err)
		}
		if len(rows) == 0 {
			return nil
		}
		if err := tx.Create(&rows).Error; err != nil {
			return fmt.Errorf("create group admins: %w", err)
		}
		return nil
	})
}

// GroupAdminCanAccess 判断部门管理员 actor 是否可查看 groupID 分组内的资源（只读视图用）。
// 判定采用「向上祖先链」：取目标分组由根到自身的活跃祖先链（含自身），只要链上任一分组
// 是 actor 的绑定分组即放行；在正常组树上这与 admin 包 adminScope 的「向下子树」
// （展开绑定分组及其全部后代分组后做集合匹配）等价，即绑定组及其所有后代组都在作用域内。
// ChainFromRoot 已处理软删除、父节点断点与环，链为空或不含绑定分组即拒绝；软删除中间节点
// 下方的活跃后代在 adminScope 中仍可能出现，本判定对它更严格（fail-closed，不放宽权限）。
// actor 为 nil、非 RoleGroupAdmin 或 groupID==0 时不授予访问权。
func (s *Store) GroupAdminCanAccess(ctx context.Context, actor *User, groupID uint) (bool, error) {
	if actor == nil || actor.Role != RoleGroupAdmin || groupID == 0 {
		return false, nil
	}
	ids, err := s.ListAdminGroupIDs(ctx, actor.ID)
	if err != nil {
		return false, fmt.Errorf("list admin group ids: %w", err)
	}
	if len(ids) == 0 {
		return false, nil
	}
	bound := make(map[uint]struct{}, len(ids))
	for _, id := range ids {
		bound[id] = struct{}{}
	}
	tree, err := s.LoadGroupTree(ctx)
	if err != nil {
		return false, fmt.Errorf("load group tree: %w", err)
	}
	for _, g := range tree.ChainFromRoot(groupID) {
		if _, ok := bound[g.ID]; ok {
			return true, nil
		}
	}
	return false, nil
}

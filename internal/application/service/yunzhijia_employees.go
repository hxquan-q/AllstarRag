package service

// 云之家管理端员工明细（T01）：分页查询员工目录，并按当页 user_id 一次
// 批量回填本地账号邮箱/用户名。响应 DTO 单独定义，绝不包含手机号、
// ticket、token、密码等敏感字段。

import (
	"context"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// YunzhijiaEmployeeItem 是管理端员工明细列表项。
// 只给展示与排障所需字段，不含手机号、ticket、token、密码。
type YunzhijiaEmployeeItem struct {
	OpenID          string                        `json:"open_id"`
	Name            string                        `json:"name"`
	Department      string                        `json:"department"`
	Status          types.YunzhijiaEmployeeStatus `json:"status"`
	HasLocalAccount bool                          `json:"has_local_account"`
	Email           string                        `json:"email"`
	Username        string                        `json:"username"`
	Blocked         bool                          `json:"blocked"`
	LastSyncedAt    time.Time                     `json:"last_synced_at"`
}

// YunzhijiaEmployeePage 是员工明细分页接口的返回。
type YunzhijiaEmployeePage struct {
	Items    []YunzhijiaEmployeeItem `json:"items"`
	Total    int64                   `json:"total"`
	Page     int                     `json:"page"`
	PageSize int                     `json:"page_size"`
}

// ListEmployees 按筛选条件分页返回云之家员工明细。
// 当页所有非空 user_id 用一次 GetUsersByIDs 批量回填邮箱/用户名；
// 本地用户查不到时不丢行，邮箱/用户名留空串；查用户出错直接返回错误，
// 不静默降级成全部无邮箱。
func (s *YunzhijiaAdminService) ListEmployees(
	ctx context.Context, filter types.YunzhijiaEmployeeListFilter,
) (*YunzhijiaEmployeePage, error) {
	employees, total, err := s.employees.ListPage(ctx, filter)
	if err != nil {
		return nil, err
	}

	userIDs := make([]string, 0, len(employees))
	for _, employee := range employees {
		if employee.UserID != nil && *employee.UserID != "" {
			userIDs = append(userIDs, *employee.UserID)
		}
	}
	users, err := s.users.GetUsersByIDs(ctx, userIDs)
	if err != nil {
		return nil, err
	}

	items := make([]YunzhijiaEmployeeItem, 0, len(employees))
	for _, employee := range employees {
		items = append(items, toYunzhijiaEmployeeItem(employee, users))
	}

	pageSize := filter.Limit
	page := 1
	if pageSize > 0 {
		page = filter.Offset/pageSize + 1
	}
	return &YunzhijiaEmployeePage{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, nil
}

// toYunzhijiaEmployeeItem 把员工目录行转换成响应项。
// has_local_account 只看 user_id 是否非空；本地用户不存在时仍保留该行。
func toYunzhijiaEmployeeItem(
	employee *types.YunzhijiaEmployee, users map[string]*types.User,
) YunzhijiaEmployeeItem {
	item := YunzhijiaEmployeeItem{
		OpenID:       employee.OpenID,
		Name:         employee.Name,
		Department:   employee.Department,
		Status:       employee.Status,
		Blocked:      employee.Blocked,
		LastSyncedAt: employee.LastSyncedAt,
	}
	if employee.UserID == nil || *employee.UserID == "" {
		return item
	}
	item.HasLocalAccount = true
	if user := users[*employee.UserID]; user != nil {
		item.Email = user.Email
		item.Username = user.Username
	}
	return item
}

package service

// T09 列表服务：YunzhijiaAdminService.ListEmployees 的组装、回填与脱敏。
//
// 覆盖：DTO 组装与 filter 透传、一次 GetUsersByIDs 批量回填、本地用户
// 查不到不丢行且邮箱/用户名为空串、blocked 行保留、空页、仓储/用户查询
// 错误传播、响应 JSON 原始字符串不含手机号与敏感键。
// 所有姓名/邮箱/手机号均为占位数据，不使用真实员工信息。

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// yzjT09UserRepo 只实现 ListEmployees 依赖的 GetUsersByIDs；
// 嵌入 nil 接口让未实现方法显式 panic，避免替身悄悄缺契约。
type yzjT09UserRepo struct {
	interfaces.UserRepository
	users   map[string]*types.User
	err     error
	calls   int
	lastIDs []string
}

func (r *yzjT09UserRepo) GetUsersByIDs(
	_ context.Context, ids []string,
) (map[string]*types.User, error) {
	r.calls++
	r.lastIDs = append([]string(nil), ids...)
	if r.err != nil {
		return nil, r.err
	}
	if r.users == nil {
		return map[string]*types.User{}, nil
	}
	return r.users, nil
}

// yzjT09EmployeeRepo 只实现 ListEmployees 依赖的 ListPage，并记录入参。
type yzjT09EmployeeRepo struct {
	interfaces.YunzhijiaEmployeeRepository
	rows      []*types.YunzhijiaEmployee
	total     int64
	err       error
	calls     int
	lastQuery types.YunzhijiaEmployeeListFilter
}

func (r *yzjT09EmployeeRepo) ListPage(
	_ context.Context, filter types.YunzhijiaEmployeeListFilter,
) ([]*types.YunzhijiaEmployee, int64, error) {
	r.calls++
	r.lastQuery = filter
	if r.err != nil {
		return nil, 0, r.err
	}
	return r.rows, r.total, nil
}

func yzjT09NewAdmin(
	employees *yzjT09EmployeeRepo, users *yzjT09UserRepo,
) *YunzhijiaAdminService {
	return NewYunzhijiaAdminService(
		yzjT05Config(100, true), nil, &yzjT08RouteRunRepoStub{},
		employees, users, &yzjT08Audit{},
	)
}

// yzjT08RouteRunRepoStub 只为满足构造参数：ListEmployees 不访问运行记录。
type yzjT08RouteRunRepoStub struct {
	interfaces.YunzhijiaSyncRunRepository
}

func (r *yzjT08RouteRunRepoStub) Latest(context.Context) (*types.YunzhijiaSyncRun, error) {
	return nil, nil
}

func yzjT09UserID(id string) *string { return &id }

func TestYunzhijiaT09ListEmployeesAssemblesRowsAndBackfillsInOneBatch(t *testing.T) {
	ctx := context.Background()
	phone := "13800000000"
	syncedAt := time.Date(2026, 12, 16, 3, 0, 0, 0, time.UTC)
	employees := &yzjT09EmployeeRepo{
		total: 3,
		rows: []*types.YunzhijiaEmployee{
			{
				OpenID: "open-a", Name: "占位员工甲", Department: "占位部门",
				Status: types.YunzhijiaEmployeeStatusActive,
				UserID: yzjT09UserID("u-1"), Mobile: &phone, LastSyncedAt: syncedAt,
			},
			{
				OpenID: "open-b", Name: "占位员工乙", Department: "占位部门",
				Status: types.YunzhijiaEmployeeStatusInactive,
				Mobile: &phone, LastSyncedAt: syncedAt.Add(-time.Hour),
			},
		},
	}
	users := &yzjT09UserRepo{users: map[string]*types.User{
		"u-1": {ID: "u-1", Email: "a@example.test", Username: "user-a"},
	}}
	svc := yzjT09NewAdmin(employees, users)

	page, err := svc.ListEmployees(ctx, types.YunzhijiaEmployeeListFilter{
		Q: "占位", Status: types.YunzhijiaEmployeeStatusActive, Offset: 20, Limit: 20,
	})
	if err != nil {
		t.Fatalf("ListEmployees 失败: %v", err)
	}

	// filter 原样透传给仓储。
	if employees.calls != 1 {
		t.Fatalf("仓储 ListPage 应调用 1 次，实际 %d", employees.calls)
	}
	wantFilter := types.YunzhijiaEmployeeListFilter{
		Q: "占位", Status: types.YunzhijiaEmployeeStatusActive, Offset: 20, Limit: 20,
	}
	if employees.lastQuery != wantFilter {
		t.Fatalf("filter 透传=%+v，期望 %+v", employees.lastQuery, wantFilter)
	}

	// 批量回填只查一次，且只带非空 user_id（u-1）。
	if users.calls != 1 {
		t.Fatalf("GetUsersByIDs 应调用 1 次，实际 %d", users.calls)
	}
	if len(users.lastIDs) != 1 || users.lastIDs[0] != "u-1" {
		t.Fatalf("批量查询的 user_id=%v，期望 [u-1]", users.lastIDs)
	}

	if page.Total != 3 || page.Page != 2 || page.PageSize != 20 {
		t.Fatalf("分页元信息不符: total=%d page=%d page_size=%d", page.Total, page.Page, page.PageSize)
	}
	if len(page.Items) != 2 {
		t.Fatalf("items 数=%d，期望 2", len(page.Items))
	}

	first := page.Items[0]
	if first.OpenID != "open-a" || first.Name != "占位员工甲" ||
		first.Department != "占位部门" || first.Status != types.YunzhijiaEmployeeStatusActive {
		t.Fatalf("首行基础字段不符: %+v", first)
	}
	if !first.HasLocalAccount || first.Email != "a@example.test" || first.Username != "user-a" {
		t.Fatalf("首行本地账号回填不符: %+v", first)
	}
	if !first.LastSyncedAt.Equal(syncedAt) {
		t.Fatalf("last_synced_at=%s，期望 %s", first.LastSyncedAt, syncedAt)
	}

	second := page.Items[1]
	if second.OpenID != "open-b" || second.Status != types.YunzhijiaEmployeeStatusInactive {
		t.Fatalf("次行字段不符: %+v", second)
	}
	if second.HasLocalAccount || second.Email != "" || second.Username != "" {
		t.Fatalf("未开号行不应回填本地账号: %+v", second)
	}
}

func TestYunzhijiaT09ListEmployeesKeepsRowWhenLocalUserMissing(t *testing.T) {
	ctx := context.Background()
	employees := &yzjT09EmployeeRepo{
		total: 2,
		rows: []*types.YunzhijiaEmployee{
			{
				OpenID: "open-missing-user", Name: "占位员工墓碑", Department: "占位部门",
				Status: types.YunzhijiaEmployeeStatusInactive,
				UserID: yzjT09UserID("u-deleted"), LastSyncedAt: time.Now(),
			},
			{
				OpenID: "open-empty-user-id", Name: "占位员工空ID", Department: "占位部门",
				Status: types.YunzhijiaEmployeeStatusActive,
				UserID: yzjT09UserID(""), LastSyncedAt: time.Now(),
			},
		},
	}
	users := &yzjT09UserRepo{users: map[string]*types.User{}}
	svc := yzjT09NewAdmin(employees, users)

	page, err := svc.ListEmployees(ctx, types.YunzhijiaEmployeeListFilter{Limit: 20})
	if err != nil {
		t.Fatalf("ListEmployees 失败: %v", err)
	}
	if len(page.Items) != 2 || page.Total != 2 {
		t.Fatalf("本地用户缺失不得丢行: total=%d items=%d", page.Total, len(page.Items))
	}

	missing := page.Items[0]
	if missing.OpenID != "open-missing-user" {
		t.Fatalf("首行应为 open-missing-user，实际 %+v", missing)
	}
	if !missing.HasLocalAccount {
		t.Fatalf("user_id 非空时 has_local_account 必须为 true: %+v", missing)
	}
	if missing.Email != "" || missing.Username != "" {
		t.Fatalf("本地用户查不到时 email/username 应为空串: %+v", missing)
	}

	emptyID := page.Items[1]
	if emptyID.HasLocalAccount || emptyID.Email != "" || emptyID.Username != "" {
		t.Fatalf("user_id 为空串应按未开号处理: %+v", emptyID)
	}
	// 空串 user_id 不应传给 GetUsersByIDs。
	for _, id := range users.lastIDs {
		if id == "" {
			t.Fatalf("空 user_id 不应传入批量查询: %v", users.lastIDs)
		}
	}
}

func TestYunzhijiaT09ListEmployeesKeepsBlockedRowWithLocalAccount(t *testing.T) {
	ctx := context.Background()
	blockedAt := time.Now().Add(-time.Hour)
	blockedBy := "actor-placeholder"
	employees := &yzjT09EmployeeRepo{
		total: 1,
		rows: []*types.YunzhijiaEmployee{{
			OpenID: "open-blocked", Name: "占位禁建员工", Department: "占位部门",
			Status: types.YunzhijiaEmployeeStatusInactive,
			UserID: yzjT09UserID("u-blocked"), Blocked: true,
			BlockedAt: &blockedAt, BlockedBy: &blockedBy,
			LastSyncedAt: time.Now(),
		}},
	}
	users := &yzjT09UserRepo{users: map[string]*types.User{
		"u-blocked": {ID: "u-blocked", Email: "blocked@example.test", Username: "blocked-user"},
	}}
	svc := yzjT09NewAdmin(employees, users)

	page, err := svc.ListEmployees(ctx, types.YunzhijiaEmployeeListFilter{Limit: 20})
	if err != nil {
		t.Fatalf("ListEmployees 失败: %v", err)
	}
	if len(page.Items) != 1 {
		t.Fatalf("blocked 行应保留，实际 items=%d", len(page.Items))
	}
	item := page.Items[0]
	if !item.Blocked {
		t.Fatalf("blocked 标记应透传为 true: %+v", item)
	}
	if item.Email != "blocked@example.test" || item.Username != "blocked-user" {
		t.Fatalf("blocked 行有 user_id 时仍应回填邮箱/用户名（保留供审计）: %+v", item)
	}
}

func TestYunzhijiaT09ListEmployeesEmptyPage(t *testing.T) {
	ctx := context.Background()
	employees := &yzjT09EmployeeRepo{rows: []*types.YunzhijiaEmployee{}, total: 0}
	users := &yzjT09UserRepo{}
	svc := yzjT09NewAdmin(employees, users)

	page, err := svc.ListEmployees(ctx, types.YunzhijiaEmployeeListFilter{Limit: 10})
	if err != nil {
		t.Fatalf("ListEmployees 失败: %v", err)
	}
	if page.Total != 0 || page.Page != 1 || page.PageSize != 10 {
		t.Fatalf("空页元信息不符: %+v", page)
	}
	if page.Items == nil || len(page.Items) != 0 {
		t.Fatalf("空页 items 应为非 nil 空切片（JSON 输出 [] 而非 null），实际 %#v", page.Items)
	}
	if users.calls != 1 || len(users.lastIDs) != 0 {
		t.Fatalf("空页仍应调用一次批量查询且 ids 为空，calls=%d ids=%v",
			users.calls, users.lastIDs)
	}

	raw, err := json.Marshal(page)
	if err != nil {
		t.Fatalf("序列化空页失败: %v", err)
	}
	if !strings.Contains(string(raw), `"items":[]`) {
		t.Fatalf("空页 JSON 应为 items:[]，实际: %s", raw)
	}
}

func TestYunzhijiaT09ListEmployeesPageNumberFromOffset(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		offset   int
		limit    int
		wantPage int
	}{
		{0, 20, 1},
		{20, 20, 2},
		{40, 20, 3},
		{30, 10, 4},
		{0, 1, 1},
	}
	for _, tc := range cases {
		employees := &yzjT09EmployeeRepo{rows: []*types.YunzhijiaEmployee{}, total: 0}
		svc := yzjT09NewAdmin(employees, &yzjT09UserRepo{})
		page, err := svc.ListEmployees(ctx, types.YunzhijiaEmployeeListFilter{
			Offset: tc.offset, Limit: tc.limit,
		})
		if err != nil {
			t.Fatalf("ListEmployees 失败: %v", err)
		}
		if page.Page != tc.wantPage || page.PageSize != tc.limit {
			t.Fatalf("offset=%d limit=%d → page=%d page_size=%d，期望 page=%d page_size=%d",
				tc.offset, tc.limit, page.Page, page.PageSize, tc.wantPage, tc.limit)
		}
	}
}

func TestYunzhijiaT09ListEmployeesPropagatesRepositoryAndUserQueryErrors(t *testing.T) {
	ctx := context.Background()
	repoErr := errors.New("repository down")
	employees := &yzjT09EmployeeRepo{err: repoErr}
	users := &yzjT09UserRepo{}
	svc := yzjT09NewAdmin(employees, users)
	if page, err := svc.ListEmployees(ctx, types.YunzhijiaEmployeeListFilter{Limit: 20}); !errors.Is(err, repoErr) {
		t.Fatalf("仓储错误应原样返回，实际 page=%v err=%v", page, err)
	}
	if users.calls != 0 {
		t.Fatalf("仓储失败后不应再查用户，实际 GetUsersByIDs 调用 %d 次", users.calls)
	}

	userErr := errors.New("users query down")
	employees = &yzjT09EmployeeRepo{
		rows:  []*types.YunzhijiaEmployee{{OpenID: "open-x", Name: "占位"}},
		total: 1,
	}
	users = &yzjT09UserRepo{err: userErr}
	svc = yzjT09NewAdmin(employees, users)
	page, err := svc.ListEmployees(ctx, types.YunzhijiaEmployeeListFilter{Limit: 20})
	if !errors.Is(err, userErr) {
		t.Fatalf("用户批量查询错误应返回 error，不得静默降级；实际 page=%v err=%v", page, err)
	}
	if page != nil {
		t.Fatalf("出错时不应返回部分结果，实际 %+v", page)
	}
}

func TestYunzhijiaT09ListEmployeesJSONExcludesSensitiveFields(t *testing.T) {
	ctx := context.Background()
	phone := "13800000000"
	syncedAt := time.Date(2026, 12, 16, 3, 0, 0, 0, time.UTC)
	employees := &yzjT09EmployeeRepo{
		total: 2,
		rows: []*types.YunzhijiaEmployee{
			{
				OpenID: "open-json-a", Name: "占位员工JSON甲", Department: "占位部门",
				Status: types.YunzhijiaEmployeeStatusActive,
				UserID: yzjT09UserID("u-json-1"), Mobile: &phone,
				Blocked: true, LastSyncedAt: syncedAt,
			},
			{
				OpenID: "open-json-b", Name: "占位员工JSON乙", Department: "占位部门",
				Status: types.YunzhijiaEmployeeStatusInactive,
				Mobile: &phone, LastSyncedAt: syncedAt,
			},
		},
	}
	users := &yzjT09UserRepo{users: map[string]*types.User{
		"u-json-1": {ID: "u-json-1", Email: "json@example.test", Username: "json-user"},
	}}
	svc := yzjT09NewAdmin(employees, users)
	page, err := svc.ListEmployees(ctx, types.YunzhijiaEmployeeListFilter{Limit: 20})
	if err != nil {
		t.Fatalf("ListEmployees 失败: %v", err)
	}
	raw, err := json.Marshal(page)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	body := string(raw)

	for _, forbidden := range []string{
		phone, `"mobile"`, `"ticket"`, `"token"`, `"password"`,
		`"user_id"`, `"blocked_at"`, `"blocked_by"`, `"disabled_by_sync"`,
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("响应 JSON 不得包含 %s，实际: %s", forbidden, body)
		}
	}

	var decoded struct {
		Items    []map[string]json.RawMessage `json:"items"`
		Total    int64                        `json:"total"`
		Page     int                          `json:"page"`
		PageSize int                          `json:"page_size"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if decoded.Total != 2 || decoded.Page != 1 || decoded.PageSize != 20 || len(decoded.Items) != 2 {
		t.Fatalf("分页外层形状不符: %s", body)
	}
	wantKeys := []string{
		"open_id", "name", "department", "status", "has_local_account",
		"email", "username", "blocked", "last_synced_at",
	}
	for i, item := range decoded.Items {
		if len(item) != len(wantKeys) {
			t.Fatalf("items[%d] 键数=%d，期望 %d: %s", i, len(item), len(wantKeys), body)
		}
		for _, key := range wantKeys {
			if _, ok := item[key]; !ok {
				t.Fatalf("items[%d] 缺少键 %q: %s", i, key, body)
			}
		}
		// email/username/status 无 omitempty：缺失时也要是稳定空串。
		if _, ok := item["email"]; !ok {
			t.Fatalf("items[%d] 缺少 email 键: %s", i, body)
		}
	}
}

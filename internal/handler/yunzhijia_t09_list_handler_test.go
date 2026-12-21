package handler

// T09 列表 handler：ListEmployees 的权限守卫、参数校验、200 形状与脱敏。
//
// 覆盖：非系统管理员 403（svc 为 nil 也不 panic）、非法 status 400、
// 非法 page/page_size 400（经 middleware.ErrorHandler 渲染）、200 形状
// items/total/page/page_size 且 JSON 无 mobile、q trim、service 500。
// 所有姓名/邮箱/手机号均为占位数据。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

// yzjT09HandlerUserRepo 只实现列表路径依赖的 GetUsersByIDs。
type yzjT09HandlerUserRepo struct {
	interfaces.UserRepository
	users map[string]*types.User
	err   error
	calls int
}

func (r *yzjT09HandlerUserRepo) GetUsersByIDs(
	_ context.Context, ids []string,
) (map[string]*types.User, error) {
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	out := map[string]*types.User{}
	for _, id := range ids {
		if user, ok := r.users[id]; ok {
			out[id] = user
		}
	}
	return out, nil
}

// yzjT09HandlerEmployeeRepo 只实现列表路径依赖的 ListPage，并记录最后一次查询。
type yzjT09HandlerEmployeeRepo struct {
	interfaces.YunzhijiaEmployeeRepository
	rows      []*types.YunzhijiaEmployee
	total     int64
	err       error
	calls     int
	lastQuery types.YunzhijiaEmployeeListFilter
}

func (r *yzjT09HandlerEmployeeRepo) ListPage(
	_ context.Context, filter types.YunzhijiaEmployeeListFilter,
) ([]*types.YunzhijiaEmployee, int64, error) {
	r.calls++
	r.lastQuery = filter
	if r.err != nil {
		return nil, 0, r.err
	}
	return r.rows, r.total, nil
}

func yzjT09ListHandlerEngine(
	t *testing.T, h *YunzhijiaAdminHandler, systemAdmin bool,
) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(middleware.ErrorHandler())
	engine.Use(func(c *gin.Context) {
		ctx := c.Request.Context()
		ctx = context.WithValue(ctx, types.UserIDContextKey, "actor-t09")
		if systemAdmin {
			ctx = context.WithValue(ctx, types.SystemAdminContextKey, true)
		}
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	})
	engine.GET("/employees", h.ListEmployees)
	return engine
}

func yzjT09ListHandlerGet(t *testing.T, engine *gin.Engine, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

func yzjT09ListHandlerSvc(
	employees *yzjT09HandlerEmployeeRepo, users *yzjT09HandlerUserRepo,
) *YunzhijiaAdminHandler {
	svc := service.NewYunzhijiaAdminService(
		&config.YunzhijiaSSOConfig{Enabled: true}, nil, &yzjT08HandlerRunRepo{},
		employees, users, &yzjT08HandlerAudit{},
	)
	return NewYunzhijiaAdminHandler(svc)
}

func TestYunzhijiaT09ListEmployeesHandlerRejectsNonSystemAdminWithNilSvc(t *testing.T) {
	// svc 故意为 nil：守卫必须在任何服务调用之前拒绝，否则会 panic。
	h := &YunzhijiaAdminHandler{}
	engine := yzjT09ListHandlerEngine(t, h, false)
	for _, path := range []string{
		"/employees",
		"/employees?status=active",
		"/employees?q=x&page=2&page_size=10",
	} {
		w := yzjT09ListHandlerGet(t, engine, path)
		if w.Code != http.StatusForbidden {
			t.Fatalf("非系统管理员 %s 应 403，实际 %d body=%s", path, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "需要系统管理员权限") {
			t.Fatalf("403 响应应包含权限提示，实际 %s", w.Body.String())
		}
	}
}

func TestYunzhijiaT09ListEmployeesHandlerRejectsInvalidStatus(t *testing.T) {
	employees := &yzjT09HandlerEmployeeRepo{}
	users := &yzjT09HandlerUserRepo{}
	h := yzjT09ListHandlerSvc(employees, users)
	engine := yzjT09ListHandlerEngine(t, h, true)

	for _, status := range []string{"ACTIVE", "unknown", "act", "0", "1"} {
		w := yzjT09ListHandlerGet(t, engine, "/employees?status="+status)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status=%q 应 400，实际 %d body=%s", status, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "status") {
			t.Fatalf("400 响应应说明 status 不合法，实际 %s", w.Body.String())
		}
	}
	if employees.calls != 0 {
		t.Fatalf("非法 status 不得调用服务，实际 ListPage 调用 %d 次", employees.calls)
	}
}

func TestYunzhijiaT09ListEmployeesHandlerRejectsInvalidPagination(t *testing.T) {
	employees := &yzjT09HandlerEmployeeRepo{}
	users := &yzjT09HandlerUserRepo{}
	h := yzjT09ListHandlerSvc(employees, users)
	engine := yzjT09ListHandlerEngine(t, h, true)

	for _, query := range []string{
		"page=0", "page=-1", "page=abc", "page=1.5",
		"page_size=0", "page_size=101", "page_size=-5", "page_size=xyz",
		"page=0&page_size=20", "page=1&page_size=1000",
	} {
		w := yzjT09ListHandlerGet(t, engine, "/employees?"+query)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s 应 400（经 ErrorHandler 渲染），实际 %d body=%s",
				query, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), `"code"`) {
			t.Fatalf("%s 的 400 应走应用错误信封，实际 %s", query, w.Body.String())
		}
	}
	if employees.calls != 0 {
		t.Fatalf("非法分页参数不得调用服务，实际 ListPage 调用 %d 次", employees.calls)
	}
}

func TestYunzhijiaT09ListEmployeesHandlerReturnsPageShapeAndTrimsQuery(t *testing.T) {
	phone := "13800000000"
	syncedAt := time.Date(2026, 12, 16, 3, 0, 0, 0, time.UTC)
	employees := &yzjT09HandlerEmployeeRepo{
		total: 21,
		rows: []*types.YunzhijiaEmployee{{
			OpenID: "open-handler-a", Name: "占位员工甲", Department: "占位部门",
			Status: types.YunzhijiaEmployeeStatusActive,
			UserID: stringPtrT09("u-handler-1"), Mobile: &phone, LastSyncedAt: syncedAt,
		}},
	}
	users := &yzjT09HandlerUserRepo{users: map[string]*types.User{
		"u-handler-1": {ID: "u-handler-1", Email: "h@example.test", Username: "handler-user"},
	}}
	h := yzjT09ListHandlerSvc(employees, users)
	engine := yzjT09ListHandlerEngine(t, h, true)

	w := yzjT09ListHandlerGet(t, engine, "/employees?q=++占位++&status=active&page=2&page_size=20")
	if w.Code != http.StatusOK {
		t.Fatalf("系统管理员应 200，实际 %d body=%s", w.Code, w.Body.String())
	}

	wantFilter := types.YunzhijiaEmployeeListFilter{
		Q: "占位", Status: types.YunzhijiaEmployeeStatusActive, Offset: 20, Limit: 20,
	}
	if employees.lastQuery != wantFilter {
		t.Fatalf("filter=%+v，期望 q 去首尾空白且按 page 换算 offset: %+v",
			employees.lastQuery, wantFilter)
	}

	body := w.Body.String()
	for _, forbidden := range []string{
		phone, `"mobile"`, `"ticket"`, `"token"`, `"password"`,
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("响应 JSON 不得包含 %s，实际: %s", forbidden, body)
		}
	}

	var decoded struct {
		Items []struct {
			OpenID          string `json:"open_id"`
			Name            string `json:"name"`
			Department      string `json:"department"`
			Status          string `json:"status"`
			HasLocalAccount bool   `json:"has_local_account"`
			Email           string `json:"email"`
			Username        string `json:"username"`
			Blocked         bool   `json:"blocked"`
			LastSyncedAt    string `json:"last_synced_at"`
		} `json:"items"`
		Total    int64 `json:"total"`
		Page     int   `json:"page"`
		PageSize int   `json:"page_size"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("解析响应失败: %v body=%s", err, body)
	}
	if decoded.Total != 21 || decoded.Page != 2 || decoded.PageSize != 20 {
		t.Fatalf("分页外层不符: total=%d page=%d page_size=%d", decoded.Total, decoded.Page, decoded.PageSize)
	}
	if len(decoded.Items) != 1 {
		t.Fatalf("items 数=%d，期望 1", len(decoded.Items))
	}
	item := decoded.Items[0]
	if item.OpenID != "open-handler-a" || item.Name != "占位员工甲" ||
		item.Department != "占位部门" || item.Status != "active" {
		t.Fatalf("items[0] 基础字段不符: %+v", item)
	}
	if !item.HasLocalAccount || item.Email != "h@example.test" || item.Username != "handler-user" {
		t.Fatalf("items[0] 本地账号回填不符: %+v", item)
	}
	if item.Blocked {
		t.Fatalf("未禁建行 blocked 应为 false: %+v", item)
	}
	if item.LastSyncedAt == "" {
		t.Fatalf("items[0] 缺少 last_synced_at: %+v", item)
	}
}

func TestYunzhijiaT09ListEmployeesHandlerDefaultsAndEmptyFilterAccepted(t *testing.T) {
	employees := &yzjT09HandlerEmployeeRepo{}
	users := &yzjT09HandlerUserRepo{}
	h := yzjT09ListHandlerSvc(employees, users)
	engine := yzjT09ListHandlerEngine(t, h, true)

	// 缺省分页：1/20；不筛 status；空 q。
	w := yzjT09ListHandlerGet(t, engine, "/employees")
	if w.Code != http.StatusOK {
		t.Fatalf("省略全部参数应 200，实际 %d body=%s", w.Code, w.Body.String())
	}
	want := types.YunzhijiaEmployeeListFilter{Q: "", Status: "", Offset: 0, Limit: 20}
	if employees.lastQuery != want {
		t.Fatalf("默认 filter=%+v，期望 %+v", employees.lastQuery, want)
	}

	// status 带空白时 TrimSpace 后视为空；q 仅空白时视为空；page_size 上限 100 合法。
	w = yzjT09ListHandlerGet(t, engine, "/employees?q=+++&status=++&page_size=100")
	if w.Code != http.StatusOK {
		t.Fatalf("空白 q/status 与 page_size=100 应 200，实际 %d body=%s", w.Code, w.Body.String())
	}
	want = types.YunzhijiaEmployeeListFilter{Q: "", Status: "", Offset: 0, Limit: 100}
	if employees.lastQuery != want {
		t.Fatalf("空白参数 filter=%+v，期望 %+v", employees.lastQuery, want)
	}

	// inactive 筛选被接受。
	w = yzjT09ListHandlerGet(t, engine, "/employees?status=inactive&page=3&page_size=10")
	if w.Code != http.StatusOK {
		t.Fatalf("status=inactive 应 200，实际 %d body=%s", w.Code, w.Body.String())
	}
	want = types.YunzhijiaEmployeeListFilter{
		Q: "", Status: types.YunzhijiaEmployeeStatusInactive, Offset: 20, Limit: 10,
	}
	if employees.lastQuery != want {
		t.Fatalf("inactive filter=%+v，期望 %+v", employees.lastQuery, want)
	}
}

func TestYunzhijiaT09ListEmployeesHandlerMapsServiceErrorsTo500(t *testing.T) {
	cases := []struct {
		name  string
		build func() *YunzhijiaAdminHandler
	}{
		{"repository-error", func() *YunzhijiaAdminHandler {
			return yzjT09ListHandlerSvc(
				&yzjT09HandlerEmployeeRepo{err: errors.New("db down")},
				&yzjT09HandlerUserRepo{},
			)
		}},
		{"user-lookup-error", func() *YunzhijiaAdminHandler {
			return yzjT09ListHandlerSvc(
				&yzjT09HandlerEmployeeRepo{
					total: 1,
					rows: []*types.YunzhijiaEmployee{{
						OpenID: "open-x", Name: "占位",
						UserID: stringPtrT09("u-1"),
					}},
				},
				&yzjT09HandlerUserRepo{err: errors.New("users down")},
			)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine := yzjT09ListHandlerEngine(t, tc.build(), true)
			w := yzjT09ListHandlerGet(t, engine, "/employees")
			if w.Code != http.StatusInternalServerError {
				t.Fatalf("应 500，实际 %d body=%s", w.Code, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), "查询云之家账号失败") {
				t.Fatalf("500 应返回统一脱敏错误文案，实际 %s", w.Body.String())
			}
		})
	}
}

func stringPtrT09(value string) *string { return &value }

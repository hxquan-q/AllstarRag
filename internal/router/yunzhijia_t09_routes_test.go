package router

// T09 列表路由：GET /api/v1/system/admin/yunzhijia/employees 的 SystemAdmin 守卫矩阵。
//
// 覆盖：新路由挂在 /api/v1/system/admin/yunzhijia 的 SystemAdmin 组下；
// 系统管理员 200 且能拿到明细；owner/viewer/未登录 403（经真实 gin 路由 +
// g.SystemAdmin() 中间件）；与 POST /employees/:open_id/unblock 不冲突。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

func yzjT09RouteServe(
	t *testing.T, engine *gin.Engine, method, path string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

// yzjT09RouteUserRepo 只实现列表路径依赖的 GetUsersByIDs。
type yzjT09RouteUserRepo struct {
	interfaces.UserRepository
	users map[string]*types.User
}

func (r *yzjT09RouteUserRepo) GetUsersByIDs(
	_ context.Context, ids []string,
) (map[string]*types.User, error) {
	out := map[string]*types.User{}
	for _, id := range ids {
		if user, ok := r.users[id]; ok {
			out[id] = user
		}
	}
	return out, nil
}

func TestYunzhijiaT09EmployeesRouteGuardMatrix(t *testing.T) {
	const path = "/api/v1/system/admin/yunzhijia/employees"

	t.Run("system-admin-gets-200-page-with-details", func(t *testing.T) {
		engine, _ := yzjT08RouteEngine(t, yzjT08RouteActor{
			userID:      "sys-admin-placeholder",
			role:        types.TenantRoleOwner,
			systemAdmin: true,
		})
		w := yzjT09RouteServe(
			t, engine, http.MethodGet, path+"?q=%E5%8D%A0%E4%BD%8D&status=active&page=2&page_size=20",
		)
		if w.Code != http.StatusOK {
			t.Fatalf("系统管理员应 200，实际 %d body=%s", w.Code, w.Body.String())
		}
		var decoded struct {
			Items    []json.RawMessage `json:"items"`
			Total    int64             `json:"total"`
			Page     int               `json:"page"`
			PageSize int               `json:"page_size"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &decoded); err != nil {
			t.Fatalf("解析响应失败: %v body=%s", err, w.Body.String())
		}
		if decoded.Total != 1 || decoded.Page != 2 || decoded.PageSize != 20 {
			t.Fatalf("分页形状不符: %+v", decoded)
		}
		if len(decoded.Items) != 1 {
			t.Fatalf("items 数=%d，期望 1", len(decoded.Items))
		}
	})

	t.Run("owner-viewer-unauthenticated-get-403", func(t *testing.T) {
		cases := []struct {
			name  string
			actor yzjT08RouteActor
		}{
			{"owner", yzjT08RouteActor{userID: "owner-placeholder", role: types.TenantRoleOwner}},
			{"viewer", yzjT08RouteActor{userID: "viewer-placeholder", role: types.TenantRoleViewer}},
			{"unauthenticated", yzjT08RouteActor{}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				engine, _ := yzjT08RouteEngine(t, tc.actor)
				w := yzjT09RouteServe(t, engine, http.MethodGet, path)
				// 未登录在生产链路会先被 Auth 中间件挡成 401；本例只验证
				// 平台守卫不会放行，401/403 均可接受。
				if w.Code != http.StatusForbidden && w.Code != http.StatusUnauthorized {
					t.Fatalf("GET %s 应被拒绝（401/403），实际 %d body=%s",
						path, w.Code, w.Body.String())
				}
				if tc.actor.userID != "" && w.Code != http.StatusForbidden {
					t.Fatalf("%s 应 403，实际 %d", tc.name, w.Code)
				}
			})
		}
	})

	t.Run("list-route-does-not-conflict-with-unblock-route", func(t *testing.T) {
		engine, _ := yzjT08RouteEngine(t, yzjT08RouteActor{
			userID:      "sys-admin-placeholder",
			role:        types.TenantRoleOwner,
			systemAdmin: true,
		})
		// GET /employees 走列表接口；POST /employees/:open_id/unblock 仍走解除接口。
		listRes := yzjT09RouteServe(t, engine, http.MethodGet, path)
		if listRes.Code != http.StatusOK {
			t.Fatalf("GET /employees 应 200，实际 %d", listRes.Code)
		}
		unblockPath := "/api/v1/system/admin/yunzhijia/employees/open-blocked-route-placeholder/unblock"
		unblockRes := yzjT09RouteServe(t, engine, http.MethodPost, unblockPath)
		if unblockRes.Code != http.StatusOK {
			t.Fatalf("POST unblock 应 200，实际 %d body=%s", unblockRes.Code, unblockRes.Body.String())
		}
	})
}

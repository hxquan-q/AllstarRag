package handler

// P2 fix_round 12 CP3 修复红阶段（R12-R5 / A2）。
//
// 来源：06-review-fixes.md「P2 R12-R5」A2；REVIEW-ALLSTARRAG-FULL-FEATURE
// 业务 M3（INV-2「10000/10024 永不可删」API 无保护）。外壳开启时
// DELETE /tenants/{id} 命中默认空间或平台资源空间必须在 handler 入口
// 403，且不得进入 TenantService.DeleteTenant。
//
// 红阶段预期：当前 handler 直接调用 service，删除返回 200 → RED；
// 守卫「其他空间 / 外壳关闭」当前已为绿。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// r12r5Shell 是单租户外壳替身。
type r12r5Shell struct {
	enabled    bool
	defaultID  uint64
	platformID uint64
}

func (s r12r5Shell) IsEnabled() bool          { return s.enabled }
func (s r12r5Shell) DefaultTenantID() uint64  { return s.defaultID }
func (s r12r5Shell) PlatformTenantID() uint64 { return s.platformID }
func (s r12r5Shell) DefaultRole() string      { return "viewer" }

// r12r5DeleteTenantService 记录 DeleteTenant 是否被调用。
type r12r5DeleteTenantService struct {
	interfaces.TenantService
	calls []uint64
}

func (s *r12r5DeleteTenantService) DeleteTenant(_ context.Context, id uint64) error {
	s.calls = append(s.calls, id)
	return nil
}

func r12r5DeleteRouter(svc *r12r5DeleteTenantService, shell r12r5Shell) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	h := &TenantHandler{service: svc, singleTenant: shell}
	r.DELETE("/tenants/:id", h.DeleteTenant)
	return r
}

func r12r5Delete(t *testing.T, r *gin.Engine, id string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/tenants/"+id, nil))
	return w
}

// A2-1（预期红）：外壳开启时默认空间 10024 不可删，403 且不进 service。
func TestP2R12R5A2DeleteDefaultTenantForbidden(t *testing.T) {
	svc := &r12r5DeleteTenantService{}
	r := r12r5DeleteRouter(svc, r12r5Shell{enabled: true, defaultID: 10024, platformID: 10000})

	w := r12r5Delete(t, r, "10024")
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Empty(t, svc.calls, "拒绝必须在进入 service 之前发生")
}

// A2-2（预期红）：外壳开启时平台资源空间 10000 不可删。
func TestP2R12R5A2DeletePlatformTenantForbidden(t *testing.T) {
	svc := &r12r5DeleteTenantService{}
	r := r12r5DeleteRouter(svc, r12r5Shell{enabled: true, defaultID: 10024, platformID: 10000})

	w := r12r5Delete(t, r, "10000")
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Empty(t, svc.calls, "拒绝必须在进入 service 之前发生")
}

// A2 守卫（预期绿）：其他合法空间删除路径不变。
func TestP2R12R5A2GuardOtherTenantDeletionUnchanged(t *testing.T) {
	svc := &r12r5DeleteTenantService{}
	r := r12r5DeleteRouter(svc, r12r5Shell{enabled: true, defaultID: 10024, platformID: 10000})

	w := r12r5Delete(t, r, "20000")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []uint64{20000}, svc.calls)
}

// R6-3（预期红，原 A2-4 行为变更）：10024/10000 无条件 403，不看外壳开关。
// 用户 2026-12-08 拍板：删除保护与单租户外壳解耦，避免关开关即可删主空间。
func TestP2R12R6DeleteProtectedTenantsForbiddenWhenShellDisabled(t *testing.T) {
	for _, id := range []string{"10024", "10000"} {
		t.Run(id, func(t *testing.T) {
			svc := &r12r5DeleteTenantService{}
			r := r12r5DeleteRouter(svc, r12r5Shell{
				enabled: false, defaultID: 10024, platformID: 10000,
			})

			w := r12r5Delete(t, r, id)
			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			require.Empty(t, svc.calls, "无条件拒绝必须在进入 service 之前发生")
		})
	}
}

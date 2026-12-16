package handler

// P2 fix_round 12 R12-R6 红阶段（R6-1）。
//
// 来源：06-review-fixes.md「P2 R12-R6」R6-1；用户 2026-12-08 决策「修」。
// POST /auth/invitations/lookup 是匿名邀请落地页唯一能拿到外壳模式的来源：
// 此时 /auth/me 尚未投影，前端 authStore.singleTenant 为 false/未知。
// 响应必须带回 `single_tenant`（外壳开启=true），前端才能显示「本系统」banner
// 而不是拼库内租户名。
//
// 红阶段预期：当前 invitationLookupResponse 无 single_tenant 字段 → RED；
// 外壳关闭守卫应不为 true。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type r6InviteLookupService struct {
	interfaces.TenantInvitationService
	inv *types.TenantInvitation
	err error
}

func (s *r6InviteLookupService) LookupByToken(
	context.Context, string,
) (*types.TenantInvitation, error) {
	return s.inv, s.err
}

type r6LookupTenantService struct {
	interfaces.TenantService
}

func (s *r6LookupTenantService) GetTenantByID(
	_ context.Context, id uint64,
) (*types.Tenant, error) {
	return &types.Tenant{ID: id, Name: "默认空间"}, nil
}

func r6LookupRouter(h *AuthHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	r.POST("/auth/invitations/lookup", h.LookupInvitationByToken)
	return r
}

func r6Lookup(t *testing.T, r *gin.Engine) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/auth/invitations/lookup",
		strings.NewReader(`{"token":"r6-token"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func r6LookupSingleTenantField(t *testing.T, w *httptest.ResponseRecorder) (json.RawMessage, bool) {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var body struct {
		Success bool                       `json:"success"`
		Data    map[string]json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.True(t, body.Success)
	raw, ok := body.Data["single_tenant"]
	return raw, ok
}

// R6-1（预期红）：外壳开启时邀请预览响应必须带 single_tenant=true。
func TestP2R12R6LookupInvitationExposesSingleTenant(t *testing.T) {
	h := &AuthHandler{
		invitationSvc: &r6InviteLookupService{inv: &types.TenantInvitation{
			ID: 1, TenantID: 10024, Role: types.TenantRoleViewer,
			Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
		}},
		tenantService: &r6LookupTenantService{},
		singleTenant:  r12r5Shell{enabled: true, defaultID: 10024, platformID: 10000},
	}
	w := r6Lookup(t, r6LookupRouter(h))

	raw, ok := r6LookupSingleTenantField(t, w)
	require.True(t, ok, "外壳开启时响应必须包含 single_tenant 字段")
	var singleTenant bool
	require.NoError(t, json.Unmarshal(raw, &singleTenant))
	require.True(t, singleTenant, "外壳开启时 single_tenant 必须为 true")
}

// R6-1 守卫（预期绿）：外壳关闭时不得把 single_tenant 标成 true。
func TestP2R12R6LookupInvitationShellDisabledNotTrue(t *testing.T) {
	h := &AuthHandler{
		invitationSvc: &r6InviteLookupService{inv: &types.TenantInvitation{
			ID: 2, TenantID: 10024, Role: types.TenantRoleViewer,
			Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
		}},
		tenantService: &r6LookupTenantService{},
		singleTenant:  r12r5Shell{enabled: false, defaultID: 10024, platformID: 10000},
	}
	w := r6Lookup(t, r6LookupRouter(h))

	raw, ok := r6LookupSingleTenantField(t, w)
	if !ok {
		return // 字段可省略，表示非单租户
	}
	var singleTenant bool
	require.NoError(t, json.Unmarshal(raw, &singleTenant))
	require.False(t, singleTenant, "外壳关闭时 single_tenant 不得为 true")
}

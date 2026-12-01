package handler

// P2 CP3 R2 红阶段（A11 列表/计数口径 + A5 角标数据源）。
//
// R1 指出：singleTenant 下 MyInvitationsDialog 只过滤列表，而
// /me/invitations 与 /me/invitations/pending-count 仍返回/统计所有空间的
// 邀请，形成「列表为空但角标 N」的幽灵待办。修复口径：外壳开启时两个
// 接口只返回/只统计默认空间（10024）的邀请；enabled=false 恢复全量。
//
// 本用例走真实 handler + 真实 service + 真实 SQLite 仓储，只 stub 用户/
// 租户目录查询。外壳开关可能经 configInfo、handler setter 或 invitation
// service setter 注入，这里三种都接（反射调用可选 setter），断言只看行为。
//
// 红灯原因：实现未过滤时 enabled 用例返回 2 条 / 计数 2（期望 1），
// 或只有跨空间邀请时计数 1（期望 0）。不是编译/夹具错误。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const (
	r2ScopeDefaultTenant = uint64(10024)
	r2ScopeCrossTenant   = uint64(20000)
)

type r2ScopeShell struct{ enabled bool }

func (s r2ScopeShell) IsEnabled() bool          { return s.enabled }
func (s r2ScopeShell) DefaultTenantID() uint64  { return r2ScopeDefaultTenant }
func (s r2ScopeShell) PlatformTenantID() uint64 { return 10000 }
func (s r2ScopeShell) DefaultRole() string      { return string(types.TenantRoleViewer) }

// r2WireSingleTenant 用反射调用可选的 WithSingleTenantService setter，
// 兼容 handler / service 两种注入点与不同返回签名；没有该能力时 no-op。
func r2WireSingleTenant(target any, shell interfaces.SingleTenantService) {
	rv := reflect.ValueOf(target)
	if !rv.IsValid() || rv.Kind() != reflect.Pointer || rv.IsNil() {
		return
	}
	method := rv.MethodByName("WithSingleTenantService")
	if !method.IsValid() {
		return
	}
	method.Call([]reflect.Value{reflect.ValueOf(shell)})
}

type r2ScopeTenantService struct {
	interfaces.TenantService
}

func (s *r2ScopeTenantService) GetTenantByID(_ context.Context, id uint64) (*types.Tenant, error) {
	return &types.Tenant{ID: id, Name: "tenant-" + itoa(id)}, nil
}

func (s *r2ScopeTenantService) GetTenantsByIDs(
	_ context.Context, ids []uint64,
) (map[uint64]*types.Tenant, error) {
	out := make(map[uint64]*types.Tenant, len(ids))
	for _, id := range ids {
		out[id] = &types.Tenant{ID: id, Name: "tenant-" + itoa(id)}
	}
	return out, nil
}

type r2ScopeUserService struct {
	interfaces.UserService
}

func (s *r2ScopeUserService) GetUsersByIDs(
	_ context.Context, ids []string,
) (map[string]*types.User, error) {
	out := make(map[string]*types.User, len(ids))
	for _, id := range ids {
		out[id] = &types.User{ID: id, Username: id, Email: id + "@example.com"}
	}
	return out, nil
}

func itoa(v uint64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

type r2ScopeEnv struct {
	router    *gin.Engine
	handler   *TenantInvitationHandler
	inviteSvc interfaces.TenantInvitationService
	db        *gorm.DB
}

func newR2ScopeEnv(t *testing.T, enabled bool) *r2ScopeEnv {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "r2-scope.db")+"?_busy_timeout=5000"),
		&gorm.Config{DisableForeignKeyConstraintWhenMigrating: true},
	)
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(
		&types.Tenant{}, &types.TenantMember{}, &types.TenantInvitation{}, &types.User{}))

	memberSvc := service.NewTenantMemberService(
		apprepo.NewTenantMemberRepository(db), nil, apprepo.NewUserRepository(db), nil)
	inviteSvc := service.NewTenantInvitationService(
		apprepo.NewTenantInvitationRepository(db), memberSvc, nil)

	flag := enabled
	cfg := &config.Config{SingleTenant: &config.SingleTenantConfig{
		Enabled:          &flag,
		DefaultTenantID:  r2ScopeDefaultTenant,
		PlatformTenantID: 10000,
		DefaultRole:      string(types.TenantRoleViewer),
	}}
	h := NewTenantInvitationHandler(
		inviteSvc, &r2ScopeUserService{}, &r2ScopeTenantService{}, memberSvc, nil, cfg)

	// 三种可能的注入点都接上，行为断言不依赖实现选择哪一处。
	shell := r2ScopeShell{enabled: enabled}
	r2WireSingleTenant(h, shell)
	r2WireSingleTenant(inviteSvc, shell)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		if uid := c.GetHeader("X-Test-Caller"); uid != "" {
			c.Request = c.Request.WithContext(
				context.WithValue(c.Request.Context(), types.UserIDContextKey, uid))
		}
		c.Next()
	}, errorCapture())
	r.GET("/me/invitations", h.ListMyInvitations)
	r.GET("/me/invitations/pending-count", h.CountMyPendingInvitations)

	return &r2ScopeEnv{router: r, handler: h, inviteSvc: inviteSvc, db: db}
}

func (e *r2ScopeEnv) seedInvitation(
	t *testing.T, invitee string, tenantID uint64, role types.TenantRole,
) {
	t.Helper()
	require.NoError(t, e.db.Create(&types.TenantInvitation{
		TenantID: tenantID, InviteeUserID: invitee, Role: role,
		Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
	}).Error)
}

func (e *r2ScopeEnv) get(t *testing.T, path, caller string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-Test-Caller", caller)
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	var resp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	return w.Code, resp
}

func r2ScopeInvitations(t *testing.T, resp map[string]any) []any {
	t.Helper()
	data, _ := resp["data"].(map[string]any)
	require.NotNil(t, data, "response missing data: %+v", resp)
	rows, _ := data["invitations"].([]any)
	return rows
}

func r2ScopePendingCount(t *testing.T, resp map[string]any) int64 {
	t.Helper()
	data, _ := resp["data"].(map[string]any)
	require.NotNil(t, data, "response missing data: %+v", resp)
	v, ok := data["pending_count"].(float64)
	require.True(t, ok, "response missing pending_count: %+v", resp)
	return int64(v)
}

// A11-3：外壳开启时 /me/invitations 与 pending-count 只含默认空间邀请。
func TestP2R2A11InvitationScopeOnlyDefaultSpace(t *testing.T) {
	env := newR2ScopeEnv(t, true)
	env.seedInvitation(t, "p2-r2-scope", r2ScopeDefaultTenant, types.TenantRoleViewer)
	env.seedInvitation(t, "p2-r2-scope", r2ScopeCrossTenant, types.TenantRoleAdmin)

	status, resp := env.get(t, "/me/invitations", "p2-r2-scope")
	require.Equal(t, http.StatusOK, status, "body=%+v", resp)
	rows := r2ScopeInvitations(t, resp)
	require.Len(t, rows, 1, "singleTenant 下列表只应返回默认空间邀请（当前返回跨空间全量）")
	row, _ := rows[0].(map[string]any)
	require.Equal(t, float64(r2ScopeDefaultTenant), row["tenant_id"])

	status, resp = env.get(t, "/me/invitations/pending-count", "p2-r2-scope")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, int64(1), r2ScopePendingCount(t, resp),
		"singleTenant 下 pending-count 只统计默认空间（当前统计跨空间全量）")
}

// A5-7：只有跨空间邀请时，角标数据源必须为 0（不能出现幽灵待办）。
func TestP2R2A5PendingCountIgnoresCrossSpaceInvitations(t *testing.T) {
	env := newR2ScopeEnv(t, true)
	env.seedInvitation(t, "p2-r2-badge", r2ScopeCrossTenant, types.TenantRoleAdmin)

	status, resp := env.get(t, "/me/invitations", "p2-r2-badge")
	require.Equal(t, http.StatusOK, status)
	require.Empty(t, r2ScopeInvitations(t, resp), "只有跨空间邀请时列表应为空")

	status, resp = env.get(t, "/me/invitations/pending-count", "p2-r2-badge")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, int64(0), r2ScopePendingCount(t, resp),
		"只有跨空间邀请时角标必须为 0（当前全量计数会显示 N）")
}

// 守卫：enabled=false 恢复全量列表与计数。
func TestP2R2A11InvitationScopeRestoredWhenDisabled(t *testing.T) {
	env := newR2ScopeEnv(t, false)
	env.seedInvitation(t, "p2-r2-restore", r2ScopeDefaultTenant, types.TenantRoleViewer)
	env.seedInvitation(t, "p2-r2-restore", r2ScopeCrossTenant, types.TenantRoleAdmin)

	status, resp := env.get(t, "/me/invitations", "p2-r2-restore")
	require.Equal(t, http.StatusOK, status)
	require.Len(t, r2ScopeInvitations(t, resp), 2, "关闭外壳时必须恢复全量列表")

	status, resp = env.get(t, "/me/invitations/pending-count", "p2-r2-restore")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, int64(2), r2ScopePendingCount(t, resp), "关闭外壳时必须恢复全量计数")
}

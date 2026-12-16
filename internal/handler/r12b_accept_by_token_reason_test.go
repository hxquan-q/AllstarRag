// R12-B 红阶段（F11）：accept-by-token 的 409 必须带机器可读原因码。
//
// 契约（06-review-fixes.md「F11 契约（队长裁决 2026-12-07）」）：
//   - service.ErrUserAlreadyInSpace 分支 → HTTP 409 且 error.code == 2400；
//   - service.ErrMembershipChanged 等其他 409 仍 → HTTP 409 且 error.code == 1005（守卫）；
//   - 该端点 409 的 Swagger 描述需注明 2400/1005（C9 生成物同步）。
//
// 预期红（当前 HEAD=e80a6694b）：ErrUserAlreadyInSpace 仍映射通用 1005，
// Swagger 409 描述未标注原因码。守卫例（MembershipChanged→1005）预期绿。
//
// 注意：2400 用字面量断言，不引用尚不存在的 errors.ErrUserAlreadyInSpace，
// 保证本文件在当前 HEAD 可编译。
package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

// r12bAcceptInvitationSvc 只实现 AcceptByToken；错误分支测试不需要其它方法。
type r12bAcceptInvitationSvc struct {
	interfaces.TenantInvitationService
	acceptErr error
}

func (s *r12bAcceptInvitationSvc) AcceptByToken(
	_ context.Context, _ string, _ string,
) (*types.TenantMember, error) {
	return nil, s.acceptErr
}

// r12bUserSvc 提供 handler 成功路径所需的用户；错误路径不会走到。
type r12bUserSvc struct {
	interfaces.UserService
}

func (s *r12bUserSvc) GetUserByID(_ context.Context, _ string) (*types.User, error) {
	return &types.User{ID: "u-r12b", TenantID: 7, IsActive: true}, nil
}

func (s *r12bUserSvc) UpdateUser(_ context.Context, _ *types.User) error { return nil }

type r12bTenantSvc struct {
	interfaces.TenantService
}

func (s *r12bTenantSvc) GetTenantByID(_ context.Context, id uint64) (*types.Tenant, error) {
	return &types.Tenant{ID: id, Name: "R12B"}, nil
}

func (s *r12bTenantSvc) UpdateTenant(_ context.Context, t *types.Tenant) (*types.Tenant, error) {
	return t, nil
}

// r12bRouter 用生产 ErrorHandler 中间件，保证断言的是真实客户端可见的
// {success:false, error:{code,message,details}} 响应体。
func r12bRouter(h *TenantInvitationHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(
			context.WithValue(c.Request.Context(), types.UserIDContextKey, "u-r12b"))
		c.Next()
	}, middleware.ErrorHandler())
	r.POST("/me/invitations/accept-by-token", h.AcceptMyInvitationByToken)
	return r
}

func r12bPostAcceptByToken(t *testing.T, r *gin.Engine) *httptest.ResponseRecorder {
	t.Helper()
	body := []byte(`{"token":"r12b-token"}`)
	req := httptest.NewRequest(http.MethodPost, "/me/invitations/accept-by-token", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func r12bResponseErrorCode(t *testing.T, w *httptest.ResponseRecorder) int {
	t.Helper()
	var resp struct {
		Error struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应体失败: %v body=%s", err, w.Body.String())
	}
	return resp.Error.Code
}

// R12B-1（预期红）：已属其他空间的 409 必须携带原因码 2400。
func TestR12BAcceptByTokenUserAlreadyInSpaceReturns409Code2400(t *testing.T) {
	h := &TenantInvitationHandler{
		invitationService: &r12bAcceptInvitationSvc{acceptErr: service.ErrUserAlreadyInSpace},
		userService:       &r12bUserSvc{},
		tenantService:     &r12bTenantSvc{},
	}
	w := r12bPostAcceptByToken(t, r12bRouter(h))

	if w.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s, want 409", w.Code, w.Body.String())
	}
	if code := r12bResponseErrorCode(t, w); code != 2400 {
		t.Fatalf("error.code=%d body=%s, want 2400（已属其他空间的原因码）", code, w.Body.String())
	}
}

// R12B-2（守卫，预期绿）：成员角色并发变化的 409 仍是通用 1005。
func TestR12BAcceptByTokenMembershipChangedStill409Code1005(t *testing.T) {
	h := &TenantInvitationHandler{
		invitationService: &r12bAcceptInvitationSvc{acceptErr: service.ErrMembershipChanged},
		userService:       &r12bUserSvc{},
		tenantService:     &r12bTenantSvc{},
	}
	w := r12bPostAcceptByToken(t, r12bRouter(h))

	if w.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s, want 409", w.Code, w.Body.String())
	}
	if code := r12bResponseErrorCode(t, w); code != 1005 {
		t.Fatalf("error.code=%d body=%s, want 1005（成员变化需刷新重试）", code, w.Body.String())
	}
}

// R12B-3（预期红，C9）：Swagger 的 accept-by-token 409 描述必须同时说明
// 2400（已属其他空间）与 1005（成员变化需刷新重试）。
func TestR12BSwaggerAcceptByToken409DocumentsReasonCodes(t *testing.T) {
	raw, err := os.ReadFile("../../docs/swagger.json")
	if err != nil {
		t.Fatalf("读取 docs/swagger.json 失败（C9 生成物）: %v", err)
	}
	var doc struct {
		Paths map[string]struct {
			Post struct {
				Responses map[string]struct {
					Description string `json:"description"`
				} `json:"responses"`
			} `json:"post"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("解析 swagger.json 失败: %v", err)
	}
	path, ok := doc.Paths["/me/invitations/accept-by-token"]
	if !ok {
		t.Fatal("Swagger 缺少 /me/invitations/accept-by-token 路径")
	}
	desc := path.Post.Responses["409"].Description
	if !strings.Contains(desc, "2400") || !strings.Contains(desc, "1005") {
		t.Fatalf("409 描述必须注明原因码 2400/1005，实际: %q", desc)
	}
}

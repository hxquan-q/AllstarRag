package handler

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/handler/dto"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

// registerByInviteRequest is the body for /auth/register-by-invite.
//
// Email is collected from the invitee themselves: share-link rows have
// no specific invitee, so we cannot pre-bind any address. The token
// IS the authorisation; the email is whatever account the invitee
// wants to register.
type registerByInviteRequest struct {
	Token    string `json:"token"    binding:"required"`
	Email    string `json:"email"    binding:"required,email,max=320"`
	Username string `json:"username" binding:"required"`
	Password string `json:"password" binding:"required,min=6"`
}

// invitationLookupResponse is the public projection of a share-link
// row returned by /auth/invitations/lookup. Kept narrow on purpose:
// just enough for the registration page to render context ("X invited
// you to Y") without exposing inviter audit fields.
type invitationLookupResponse struct {
	TenantID   uint64           `json:"tenant_id"`
	TenantName string           `json:"tenant_name,omitempty"`
	Role       types.TenantRole `json:"role"`
	ExpiresAt  string           `json:"expires_at"`
	// SingleTenant 是匿名落地页唯一能拿到的外壳模式（此时 /auth/me 尚未
	// 投影）。外壳开启时为 true，前端据此显示「本系统」邀请 banner。
	SingleTenant bool `json:"single_tenant,omitempty"`
}

// invitationLookupEnvelope is the JSON body written by the lookup handler
// ({success, data}); Swagger 200 must point here, not at the flat data model.
type invitationLookupEnvelope struct {
	Success bool                     `json:"success" example:"true"`
	Data    invitationLookupResponse `json:"data"`
}

// invitationLookupRequest carries the token in the request body
// instead of the URL path: GET /auth/invitations/:token would have
// landed the plaintext token in access logs, browser history, and
// tracing spans. POST + body keeps the token out of those surfaces
// at the cost of "this endpoint reads, why is it POST" — worth it
// because the token is the sole authorisation for registration.
type invitationLookupRequest struct {
	Token string `json:"token" binding:"required"`
}

// replyInvitationGone 统一输出「链接无效 / 已撤销 / 名额已满」的 410。
// 调用方不得暴露具体失效原因，避免泄露 token 曾经的状态。
func replyInvitationGone(c *gin.Context) {
	_ = c.Error(&apperrors.AppError{
		Code:     apperrors.ErrNotFound,
		Message:  "invitation link is invalid or has been revoked",
		HTTPCode: http.StatusGone,
	})
}

// LookupInvitationByToken godoc
// @Summary      解析共享邀请链接 token
// @Description  根据邀请链接中的 token 返回邀请上下文（空间名 / 角色 / 过期时间），
// @Description  供注册页展示。无认证；token 无效或被撤销返回 410。
// @Description  使用 POST + body 而非 GET + path，避免 token 落入访问日志 / 浏览器历史 / tracing。
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      invitationLookupRequest  true  "邀请 token"
// @Success      200      {object}  invitationLookupEnvelope
// @Failure      410      {object}  apperrors.AppError  "链接无效、已撤销或跨空间（单租户）"
// @Router       /auth/invitations/lookup [post]
func (h *AuthHandler) LookupInvitationByToken(c *gin.Context) {
	ctx := c.Request.Context()

	if h.invitationSvc == nil {
		c.Error(apperrors.NewInternalServerError("invitation service unavailable"))
		return
	}

	var req invitationLookupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(apperrors.NewValidationError("token is required").WithDetails(err.Error()))
		return
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		c.Error(apperrors.NewValidationError("token is required"))
		return
	}

	inv, err := h.invitationSvc.LookupByToken(ctx, token)
	if err != nil {
		// Collapse "unknown / expired / revoked" into 410 to avoid
		// leaking which slot a stolen token used to occupy.
		replyInvitationGone(c)
		return
	}
	if inv.IsRegistrationFull() {
		// 名额已满与过期 / 撤销同语义：页面统一展示「链接已失效」。
		replyInvitationGone(c)
		return
	}

	resp := invitationLookupResponse{
		TenantID:     inv.TenantID,
		Role:         inv.Role,
		ExpiresAt:    inv.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z07:00"),
		SingleTenant: h.tenantShellEnabled(),
	}
	if tenant, terr := h.tenantService.GetTenantByID(ctx, inv.TenantID); terr == nil && tenant != nil {
		resp.TenantName = tenant.Name
	}
	// 运行时 JSON 与 envelope 模型一致（success + data），使用具名类型让
	// Swagger 200 注解与实现同源，避免再次出现「文档扁平、实际 envelope」。
	c.JSON(http.StatusOK, invitationLookupEnvelope{Success: true, Data: resp})
}

// RegisterByInvite godoc
// @Summary      使用共享链接注册
// @Description  通过共享邀请链接 token 完成注册，仅 self_serve / invite_register 模式允许。
// @Description  注册者自填邮箱（与 token 不绑定）；注册成功后自动加入对应空间。
// @Description  单租户外壳开启时跨空间邀请链接统一按失效处理（410），不写其他空间成员行。
// @Description  注册或入组失败时会物理删除刚创建的新账号并解除空间绑定，确保失败账号不可登录。
// @Description  分享链接注册成功后即已加入对应空间；实名邀请仍需登录后到收件箱接受邀请，两者状态不同。
// @Description  邀请链接在注册完成前失效或被撤销时拒绝完成注册与入组，不创建可登录账号（410）。
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      registerByInviteRequest  true  "邀请注册请求"
// @Success      201      {object}  types.LoginResponse
// @Failure      400      {object}  apperrors.AppError  "请求参数错误"
// @Failure      403      {object}  apperrors.AppError  "注册功能已禁用"
// @Failure      409      {object}  apperrors.AppError  "邮箱已注册"
// @Failure      410      {object}  apperrors.AppError  "链接无效或已撤销"
// @Router       /auth/register-by-invite [post]
//
// RegisterByInvite requires both an enabled registration mode and a valid token.
func (h *AuthHandler) RegisterByInvite(c *gin.Context) {
	ctx := c.Request.Context()

	mode := h.resolveRegistrationMode(ctx)
	if mode != config.AuthRegistrationModeSelfServe && mode != config.AuthRegistrationModeInviteRegister {
		_ = c.Error(apperrors.NewForbiddenError("Registration is disabled"))
		return
	}

	if h.invitationSvc == nil {
		c.Error(apperrors.NewInternalServerError("invitation service unavailable"))
		return
	}

	var req registerByInviteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(apperrors.NewValidationError("Invalid registration parameters").WithDetails(err.Error()))
		return
	}
	req.Token = strings.TrimSpace(req.Token)
	req.Email = strings.TrimSpace(strings.ToLower(req.Email))
	req.Username = strings.TrimSpace(req.Username)
	// Password is intentionally NOT sanitized: SanitizeForLog strips
	// \n, \r, \t and control chars to make a string safe to write into
	// a log line — applying it to a real password would silently
	// rewrite the stored credential and lock the user out. Passwords
	// must never be logged, so they don't need that defence here.
	if req.Token == "" || req.Email == "" || req.Username == "" || req.Password == "" {
		c.Error(apperrors.NewValidationError("token, email, username and password are required"))
		return
	}

	inv, err := h.invitationSvc.LookupByToken(ctx, req.Token)
	if err != nil {
		replyInvitationGone(c)
		return
	}

	// 单租户外壳：forcedDefault 分支（T08 的「改投默认空间并降 viewer」）已
	// 被 B3b 的 LookupByToken 统一 410 收口，真实入口不可达；按 R6-2 裁决
	// 只登记 P5、不删代码，这里保留原调用以减小改动面。
	targetTenantID, targetRole, forcedDefault := h.singleTenantInviteTarget(inv)

	// If the email already has an account we shouldn't quietly succeed
	// here: register would fail with a duplicate-email error, but the
	// share-link flow is "create new account + join tenant", not "join
	// my existing account". Surface 409 so the SPA can prompt them to
	// log in instead, and the invitation can be applied to their
	// existing account via /me/invitations once we wire that path.
	if existing, _ := h.userService.GetUserByEmail(ctx, req.Email); existing != nil {
		c.Error(apperrors.NewConflictError(
			"this email already has an account; please log in to join the workspace"))
		return
	}

	if err := service.ValidatePasswordPolicy(req.Password, h.complexPasswordEnabled(ctx)); err != nil {
		logger.Error(ctx, "Invalid password policy")
		_ = c.Error(apperrors.NewValidationError(err.Error()))
		return
	}

	// 先预占名额再建号：满额 / 过期 / 已撤销时 reserve 返回
	// ErrInvitationTokenInvalid，对外仍统一 410，不暴露具体原因。
	// 预占后的任何失败都通过 defer 释放，避免名额泄漏。
	if err := h.invitationSvc.ReserveRegistrationQuota(ctx, inv.ID); err != nil {
		logger.Errorf(ctx, "register-by-invite: reserve quota failed for invitation %d: %v", inv.ID, err)
		replyInvitationGone(c)
		return
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		// 用独立上下文释放：请求上下文可能已被取消，释放仍须完成。
		releaseCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if releaseErr := h.invitationSvc.ReleaseRegistrationQuota(releaseCtx, inv.ID); releaseErr != nil {
			logger.Errorf(releaseCtx, "register-by-invite: release quota failed for invitation %d: %v",
				inv.ID, releaseErr)
		}
	}()

	if forcedDefault {
		// D6：预占名额与建号之间链接可能被撤销/过期。改投默认空间前再复核
		// 一次邀请有效性；失效时直接 410，不建号、不写成员（defer 释放名额）。
		if _, recheckErr := h.invitationSvc.LookupByToken(ctx, req.Token); recheckErr != nil {
			logger.Errorf(ctx,
				"register-by-invite: invitation %d invalidated before registration: %v", inv.ID, recheckErr)
			replyInvitationGone(c)
			return
		}
	}

	user, err := h.userService.Register(ctx, &types.RegisterRequest{
		Username:           req.Username,
		Email:              req.Email,
		Password:           req.Password,
		TenantProvisioning: types.TenantProvisioningTenantless,
	})
	if err != nil {
		logger.Errorf(ctx, "register-by-invite: user create failed for %s: %v",
			secutils.SanitizeForLog(req.Email), err)
		c.Error(apperrors.NewBadRequestError(err.Error()))
		return
	}

	// The invited tenant becomes the user's initial/default tenant. No
	user.TenantID = targetTenantID
	if err := h.userService.UpdateUser(ctx, user); err != nil {
		logger.Errorf(ctx, "register-by-invite: failed to set home tenant for user %s: %v", user.ID, err)
		rollbackNewlyCreatedUser(ctx, h.userService, user.ID)
		c.Error(apperrors.NewInternalServerError("failed to finalise invited account").WithDetails(err.Error()))
		return
	}

	if forcedDefault {
		// 改投默认空间：不写邀请租户的成员关系，避免把账号带进其他空间。
		if h.memberService == nil {
			rollbackNewlyCreatedUser(ctx, h.userService, user.ID)
			_ = c.Error(apperrors.NewInternalServerError("membership service unavailable"))
			return
		}
		// R8c（E2）：建号/写 home 与入组之间还有窗口，链接可能已被撤销或
		// 过期。入组提交点做最终复核；失效则物理删号并统一 410（defer 释放名额）。
		finalInv, finalErr := h.invitationSvc.LookupByToken(ctx, req.Token)
		if finalErr != nil || !invitationStillJoinable(finalInv, inv) {
			logger.Errorf(ctx,
				"register-by-invite: invitation %d invalidated before membership commit: %v",
				inv.ID, finalErr)
			rollbackNewlyCreatedUser(ctx, h.userService, user.ID)
			replyInvitationGone(c)
			return
		}
		if _, joinErr := h.memberService.AddMember(
			ctx, user.ID, targetTenantID, targetRole, nil,
		); joinErr != nil {
			logger.Errorf(ctx, "register-by-invite: join default workspace failed for user %s: %v",
				user.ID, joinErr)
			rollbackNewlyCreatedUser(ctx, h.userService, user.ID)
			_ = c.Error(apperrors.NewInternalServerError("failed to finalise invited account").
				WithDetails(joinErr.Error()))
			return
		}
	} else if _, err := h.invitationSvc.AcceptByToken(ctx, req.Token, user.ID); err != nil {
		// 竞态：链接在 Lookup 与 Accept 之间被撤销。账号不能保留可登录状态：
		// 无租户账号会在下次单租户登录时被自动补进默认空间。先把 home 绑定
		// 归零（即使物理删除失败也不留下租户指针），再物理删除这个未完成的
		// 身份。
		logger.Errorf(ctx, "register-by-invite: accept failed for user %s: %v", user.ID, err)
		user.TenantID = 0
		if rollbackErr := h.userService.UpdateUser(ctx, user); rollbackErr != nil {
			logger.Errorf(ctx, "register-by-invite: failed to restore tenantless user %s: %v", user.ID, rollbackErr)
		}
		rollbackNewlyCreatedUser(ctx, h.userService, user.ID)
		c.Error(&apperrors.AppError{
			Code:     apperrors.ErrNotFound,
			Message:  "invitation link is no longer valid; please register again with a new link",
			HTTPCode: http.StatusGone,
		})
		return
	}
	// owner 邀请创建的 pending 空间在第一个成员接受后激活（T04-2）。
	activatePendingTenant(ctx, h.tenantService, targetTenantID)

	// 账号与成员关系都已建立，视为一次成功注册：后续签发 token
	// 失败不再释放名额。
	committed = true

	accessToken, refreshToken, err := h.userService.GenerateTokens(ctx, user)
	if err != nil {
		logger.Errorf(ctx, "register-by-invite: token generation failed for user %s: %v", user.ID, err)
		c.Error(apperrors.NewInternalServerError("token generation failed").WithDetails(err.Error()))
		return
	}

	tenant, _ := h.tenantService.GetTenantByID(ctx, targetTenantID)
	memberships := []types.Membership{{
		TenantID:   targetTenantID,
		TenantName: tenantNameOrEmpty(tenant),
		Role:       targetRole,
	}}

	// T21：注册也是序列化出口，过滤邀请空间的历史 agent 绑定；其他工作区
	// 的键原样保留。过滤失败只回显空集，不得阻断注册成功返回。
	filterCtx := boundAgentFilterContext(ctx, user, targetTenantID, memberships)
	user.Preferences = h.filterActiveTenantBoundAgents(
		filterCtx, user.Preferences, targetTenantID)

	c.JSON(http.StatusCreated, dto.NewAuthLoginResponse(&types.LoginResponse{
		Success:      true,
		Message:      "Registration successful",
		User:         user,
		ActiveTenant: tenant,
		Memberships:  memberships,
		Token:        accessToken,
		RefreshToken: refreshToken,
	}))
}

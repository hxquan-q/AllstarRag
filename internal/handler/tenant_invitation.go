package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

// TenantInvitationHandler exposes the tenant-scoped CRUD on the
// `tenant_invitations` table plus the user-self-service inbox endpoints
// (/me/invitations*). Route-level RBAC: tenant routes are Admin-gated
// (POST/DELETE) or Viewer-gated (GET); inbox routes only require
// authentication (the service enforces "only invitee can act").
type TenantInvitationHandler struct {
	invitationService interfaces.TenantInvitationService
	userService       interfaces.UserService
	tenantService     interfaces.TenantService
	memberService     interfaces.TenantMemberService
	systemSettingSvc  interfaces.SystemSettingService
	configInfo        *config.Config
	// singleTenant 是单租户外壳开关的只读入口（A11/A5）：开启时收件箱
	// 列表与 pending 计数只覆盖默认空间。nil 时保持全量（enabled=false）。
	singleTenant interfaces.SingleTenantService
}

// NewTenantInvitationHandler wires the dependencies. tenantService hydrates
// tenant names in the inbox view; configInfo supplies FrontendBaseURL for
// share-link URL composition. memberService + systemSettingSvc back the
// auto-accept switch (tenant.auto_accept_invitation); both are nil-guarded
// for tests (production wiring always injects both).
func NewTenantInvitationHandler(
	invitationService interfaces.TenantInvitationService,
	userService interfaces.UserService,
	tenantService interfaces.TenantService,
	memberService interfaces.TenantMemberService,
	systemSettingSvc interfaces.SystemSettingService,
	configInfo *config.Config,
) *TenantInvitationHandler {
	return &TenantInvitationHandler{
		invitationService: invitationService,
		userService:       userService,
		tenantService:     tenantService,
		memberService:     memberService,
		systemSettingSvc:  systemSettingSvc,
		configInfo:        configInfo,
	}
}

// WithSingleTenantService 注入单租户外壳开关（A11/A5）。保持构造函数签名
// 不变；未接线时按关闭处理，收件箱返回全量。实现见
// tenant_invitation_scope.go。
func (h *TenantInvitationHandler) WithSingleTenantService(
	svc interfaces.SingleTenantService,
) *TenantInvitationHandler {
	h.singleTenant = svc
	return h
}

// createInvitationRequest is the JSON body for POST /tenants/:id/invitations.
// Email is the user-facing identifier; the handler resolves it to a
// User row before delegating to the service. The optional Message is
// surfaced in the invitee's inbox.
type createInvitationRequest struct {
	Email   string           `json:"email" binding:"required,email"`
	Role    types.TenantRole `json:"role" binding:"required"`
	Message string           `json:"message"`
}

// parseInvitationIDFromPath reads :inv_id off the gin context.
func parseInvitationIDFromPath(c *gin.Context) (uint64, bool) {
	raw := strings.TrimSpace(c.Param("inv_id"))
	if raw == "" {
		_ = c.Error(apperrors.NewValidationError("invitation id is required"))
		return 0, false
	}
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || v == 0 {
		_ = c.Error(apperrors.NewValidationError("invitation id must be a positive integer"))
		return 0, false
	}
	return v, true
}

// projectInvitation hydrates a single TenantInvitation row into the
// API response shape. Inviter / invitee user fields and the tenant
// name are filled best-effort: a missing row degrades to the bare id
// rather than dropping the response. usersByID and tenantsByID let the
// caller batch the lookups when projecting a list.
//
// Share-link rows (InviteeUserID == "") get the IsShareLink flag set
// so the SPA can render them differently. invite_url is NOT populated
// here — projectInvitationWithLink layers it on for the management
// view that needs the copy-link affordance.
func projectInvitation(
	inv *types.TenantInvitation,
	usersByID map[string]*types.User,
	tenantsByID map[uint64]*types.Tenant,
) types.TenantInvitationResponse {
	resp := types.TenantInvitationResponse{
		ID:               inv.ID,
		TenantID:         inv.TenantID,
		InviteeUserID:    inv.InviteeUserID,
		InvitedBy:        inv.InvitedBy,
		Role:             inv.Role,
		Status:           inv.Status,
		Message:          inv.Message,
		ExpiresAt:        inv.ExpiresAt,
		RespondedAt:      inv.RespondedAt,
		CreatedAt:        inv.CreatedAt,
		IsShareLink:      inv.InviteeUserID == "",
		AcceptedCount:    inv.AcceptedCount,
		MaxRegistrations: inv.MaxRegistrations,
		RegisteredCount:  inv.RegisteredCount,
	}
	if u, ok := usersByID[inv.InviteeUserID]; ok && u != nil {
		resp.InviteeEmail = u.Email
		resp.InviteeName = u.Username
	}
	if inv.InvitedBy != nil {
		if u, ok := usersByID[*inv.InvitedBy]; ok && u != nil {
			resp.InviterEmail = u.Email
			resp.InviterName = u.Username
		}
	}
	if t, ok := tenantsByID[inv.TenantID]; ok && t != nil {
		resp.TenantName = t.Name
	}
	return resp
}

// projectInvitationWithLink layers invite_url on top of projectInvitation
// for share-link rows that are still pending. The list facing Admins and
// above and the create response go through here so a "copy link" button
// can sit on every active row — Admins and above can dispatch the link
// on demand without the "copy now or revoke" pressure.
//
// The /me/invitations inbox path does NOT use this helper: per-user
// invitees don't have a token to copy.
func (h *TenantInvitationHandler) projectInvitationWithLink(
	inv *types.TenantInvitation,
	usersByID map[string]*types.User,
	tenantsByID map[uint64]*types.Tenant,
) types.TenantInvitationResponse {
	resp := projectInvitation(inv, usersByID, tenantsByID)
	if inv.Status == types.TenantInvitationStatusPending && inv.Token != "" {
		resp.InviteURL = buildInviteRegisterURL(h.configInfo, inv.Token)
	}
	return resp
}

// hydrateUsers batches GetUsersByIDs over the (invitee, inviter) pairs.
// Best-effort: a transient lookup failure logs and returns an empty
// map so the projection falls back to ids.
func (h *TenantInvitationHandler) hydrateUsers(c *gin.Context, invs []*types.TenantInvitation) map[string]*types.User {
	if len(invs) == 0 {
		return map[string]*types.User{}
	}
	idSet := make(map[string]struct{}, len(invs)*2)
	for _, inv := range invs {
		idSet[inv.InviteeUserID] = struct{}{}
		if inv.InvitedBy != nil {
			idSet[*inv.InvitedBy] = struct{}{}
		}
	}
	ids := make([]string, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	users, err := h.userService.GetUsersByIDs(c.Request.Context(), ids)
	if err != nil {
		logger.Warnf(c.Request.Context(), "invitation list: batch user hydrate failed: %v", err)
		return map[string]*types.User{}
	}
	return users
}

// hydrateTenants is the same idea over the distinct tenant_ids touched
// by `invs`. Used by the /me inbox view where invitations span tenants.
func (h *TenantInvitationHandler) hydrateTenants(c *gin.Context, invs []*types.TenantInvitation) map[uint64]*types.Tenant {
	if len(invs) == 0 || h.tenantService == nil {
		return map[uint64]*types.Tenant{}
	}
	idSet := make(map[uint64]struct{}, len(invs))
	for _, inv := range invs {
		idSet[inv.TenantID] = struct{}{}
	}
	ids := make([]uint64, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	tenants, err := h.tenantService.GetTenantsByIDs(c.Request.Context(), ids)
	if err != nil {
		logger.Warnf(c.Request.Context(), "invitation list: batch tenant hydrate failed: %v", err)
		return map[uint64]*types.Tenant{}
	}
	return tenants
}

// ListTenantInvitations godoc
// @Summary      列出空间邀请
// @Description  按空间列出待接受 / 历史邀请。query include_terminal=true 时附带 accepted/declined/revoked/expired。
// @Tags         空间邀请
// @Produce      json
// @Param        id                path   string  true   "空间 ID"
// @Param        include_terminal  query  bool    false  "是否包含终止态行（默认 false）"
// @Param        page              query  int     false  "页码（从 1 起）"  default(1)
// @Param        page_size         query  int     false  "每页数量"  default(20)
// @Success      200  {object}  map[string]interface{}
// @Security     Bearer
// @Router       /tenants/{id}/invitations [get]
func (h *TenantInvitationHandler) ListTenantInvitations(c *gin.Context) {
	ctx := c.Request.Context()
	tenantID, ok := parseTenantIDFromPath(c)
	if !ok {
		return
	}
	includeTerminal := strings.EqualFold(c.Query("include_terminal"), "true")

	page, pageSize, ok := parseListPagination(c)
	if !ok {
		return
	}

	rows, total, err := h.invitationService.ListTenantInvitationsPage(ctx, tenantID, includeTerminal, page, pageSize)
	if err != nil {
		logger.Errorf(ctx, "ListTenantInvitationsPage failed: tenant=%d err=%v", tenantID, err)
		_ = c.Error(apperrors.NewInternalServerError("failed to list invitations").WithDetails(err.Error()))
		return
	}

	usersByID := h.hydrateUsers(c, rows)
	// 共享链接内嵌注册 token：本空间普通管理员及以上（含 owner）与平台级
	// 系统管理员可见可复制，其他角色只看到脱敏后的元数据。
	showShareLinks := types.TenantRoleFromContext(ctx).HasPermission(types.TenantRoleAdmin) ||
		types.IsSystemAdminFromContext(ctx)
	resp := make([]types.TenantInvitationResponse, 0, len(rows))
	for _, inv := range rows {
		// Within the tenant view we don't bother hydrating tenant name
		// (the caller already knows the tenant). Pass an empty map.
		// Share-link URLs embed the registration token — Admins and
		// above may re-copy them; other roles see metadata without
		// invite_url.
		if showShareLinks {
			resp = append(resp, h.projectInvitationWithLink(inv, usersByID, nil))
		} else {
			resp = append(resp, projectInvitation(inv, usersByID, nil))
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data": gin.H{
			"invitations": resp,
			"total":       total,
			"page":        page,
			"page_size":   pageSize,
		},
	})
}

// CreateInvitation godoc
// @Summary      发出空间邀请
// @Description  Owner 或普通管理员通过邮箱邀请已注册用户加入空间；只能分配 admin / viewer（owner 走开通/交接，contributor 停止分配）。
// @Description  单租户外壳开启时不自动加入：实名邀请一律保持待接受，由被邀请人在收件箱接受后成为成员（默认空间的邀请接受有已批准的一号一空间例外）。
// @Description  关闭外壳且开启 tenant.auto_accept_invitation 时被邀请人立即自动加入（响应为成员结构）。
// @Tags         空间邀请
// @Accept       json
// @Produce      json
// @Param        id       path  string                   true  "空间 ID"
// @Param        request  body  createInvitationRequest  true  "邀请请求"
// @Success      201  {object}  handler.DataResponse{data=types.TenantInvitationResponse}
// @Failure      400  {object}  map[string]interface{}  "参数或角色非法 / 历史邀请角色不可分配"
// @Failure      403  {object}  map[string]interface{}  "角色越权（不能邀请 owner/contributor）"
// @Failure      404  {object}  map[string]interface{}  "邮箱未注册"
// @Failure      409  {object}  map[string]interface{}  "已是成员、已有待接受邀请，或目标账号已属于其他空间（一号一空间）"
// @Failure      500  {object}  map[string]interface{}  "内部错误"
// @Security     Bearer
// @Router       /tenants/{id}/invitations [post]
func (h *TenantInvitationHandler) CreateInvitation(c *gin.Context) {
	ctx := c.Request.Context()
	tenantID, ok := parseTenantIDFromPath(c)
	if !ok {
		return
	}

	var req createInvitationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		_ = c.Error(apperrors.NewValidationError("invalid request body").WithDetails(err.Error()))
		return
	}
	if !req.Role.IsValid() {
		_ = c.Error(apperrors.NewValidationError("invalid role"))
		return
	}
	// T05：产品层只分配 admin / viewer；owner 走开通/交接，contributor 停用。
	if !service.IsAssignableMemberRole(req.Role) {
		_ = c.Error(apperrors.NewForbiddenError(
			"role must be admin or viewer; owner is assigned via provisioning or handover"))
		return
	}

	user, err := h.userService.GetUserByEmail(ctx, strings.TrimSpace(req.Email))
	if err != nil {
		if errors.Is(err, apprepo.ErrUserNotFound) {
			_ = c.Error(apperrors.NewNotFoundError(
				"user with this email is not registered; ask them to sign up first"))
			return
		}
		logger.Errorf(ctx, "GetUserByEmail failed: email=%s err=%v",
			secutils.SanitizeForLog(req.Email), err)
		_ = c.Error(apperrors.NewInternalServerError("failed to look up user").WithDetails(err.Error()))
		return
	}

	caller, _ := types.UserIDFromContext(ctx)
	var invitedBy *string
	if caller != "" && !types.IsSyntheticUserID(caller) {
		invitedBy = &caller
	}

	// Auto-accept switch (tenant.auto_accept_invitation): skip the pending
	// invitation and add the already-registered invitee as a member.
	// C5：单租户外壳开启时一律禁用 auto_accept——邀请必须保持待接受，由
	// 被邀请人确认后再入组；关闭外壳时保留上游自动加入语义。
	if !h.singleTenantEnabled() && h.systemSettingSvc != nil &&
		h.systemSettingSvc.GetBool(ctx, "tenant.auto_accept_invitation", "WEKNORA_TENANT_AUTO_ACCEPT_INVITATION", false) {
		if h.memberService == nil {
			logger.Errorf(ctx, "auto_accept_invitation enabled but memberService is nil; tenant=%d", tenantID)
			_ = c.Error(apperrors.NewInternalServerError("failed to add member"))
			return
		}
		h.autoAcceptInvitationAndRespond(c, ctx, user, tenantID, req.Role, invitedBy)
		return
	}

	inv, err := h.invitationService.Create(ctx, tenantID, user.ID, req.Role, invitedBy, req.Message)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrInvalidTenantRole):
			_ = c.Error(apperrors.NewValidationError(err.Error()))
		case errors.Is(err, service.ErrAPIKeyCannotAssignOwner):
			_ = c.Error(apperrors.NewForbiddenError(err.Error()))
		case errors.Is(err, service.ErrPendingInvitationExists):
			_ = c.Error(apperrors.NewConflictError(err.Error()))
		case errors.Is(err, service.ErrAlreadyMember):
			_ = c.Error(apperrors.NewConflictError(err.Error()))
		case errors.Is(err, service.ErrUserAlreadyInSpace):
			_ = c.Error(apperrors.NewConflictError(err.Error()))
		case errors.Is(err, service.ErrInvitationRoleNotAssignable):
			_ = c.Error(apperrors.NewValidationError(err.Error()))
		default:
			logger.Errorf(ctx, "CreateInvitation failed: user=%s tenant=%d err=%v",
				user.ID, tenantID, err)
			_ = c.Error(apperrors.NewInternalServerError("failed to create invitation").WithDetails(err.Error()))
		}
		return
	}

	usersByID := map[string]*types.User{user.ID: user}
	if invitedBy != nil {
		// Best-effort hydrate inviter too. Errors are swallowed —
		// the response degrades to just the invitee fields.
		if u, lookupErr := h.userService.GetUserByID(ctx, *invitedBy); lookupErr == nil && u != nil {
			usersByID[u.ID] = u
		}
	}
	resp := projectInvitation(inv, usersByID, nil)
	c.JSON(http.StatusCreated, gin.H{
		"success": true,
		"data":    resp,
	})
}

// homeTenantAdopter 是邀请 auto-accept 回填 home 依赖的窄接口：只做
// tenant_id 列的条件更新。真实 userService 实现它；测试替身拿不到时回退
// 旧的整行更新，保持既有行为。
type homeTenantAdopter interface {
	SetHomeTenantIfEmpty(ctx context.Context, userID string, tenantID uint64) (bool, error)
}

// adoptInviteeHomeTenant 把无 home 空间的受邀人指向刚加入的空间（AC-19）。
// F2 安全热修：只条件更新 tenant_id / updated_at 两列，不整行 Save——
// 整行 Save 会把 handler 早先读出的用户快照（含 password_hash）写回，
// 覆盖并发完成的密码重置（与 adoptHomeTenantIfEmpty / N23 同口径）。
func (h *TenantInvitationHandler) adoptInviteeHomeTenant(
	ctx context.Context,
	user *types.User,
	tenantID uint64,
) error {
	if adopter, ok := h.userService.(homeTenantAdopter); ok {
		set, err := adopter.SetHomeTenantIfEmpty(ctx, user.ID, tenantID)
		if err != nil {
			return err
		}
		if set {
			// 仅供响应投影使用，避免为拿 tenant_id 再查一次库。
			user.TenantID = tenantID
		}
		return nil
	}
	// 测试替身回退：保持旧行为（整行更新）。
	user.TenantID = tenantID
	return h.userService.UpdateUser(ctx, user)
}

// autoAcceptInvitationAndRespond adds the invitee as an active member,
// reconciles any stale pending invitation row, and adopts the invited
// tenant as the invitee's home tenant when they are tenantless (same as
// AcceptMyInvitation).
func (h *TenantInvitationHandler) autoAcceptInvitationAndRespond(
	c *gin.Context,
	ctx context.Context,
	user *types.User,
	tenantID uint64,
	role types.TenantRole,
	invitedBy *string,
) {
	member, err := h.memberService.AddMember(ctx, user.ID, tenantID, role, invitedBy)
	if err != nil {
		writeAddMemberError(c, ctx, user, tenantID, err)
		return
	}
	if h.invitationService != nil {
		if markErr := h.invitationService.MarkPendingAcceptedIfExists(ctx, tenantID, user.ID); markErr != nil {
			logger.Warnf(ctx,
				"auto_accept: failed to reconcile pending invitation for user=%s tenant=%d: %v",
				user.ID, tenantID, markErr)
		}
	}
	if user.TenantID == 0 {
		if updateErr := h.adoptInviteeHomeTenant(ctx, user, tenantID); updateErr != nil {
			logger.Errorf(ctx,
				"auto_accept: member added but default tenant update failed: user=%s tenant=%d err=%v",
				user.ID, tenantID, updateErr)
			_ = c.Error(apperrors.NewInternalServerError(
				"member added but default workspace update failed").WithDetails(updateErr.Error()))
			return
		}
	}
	writeAddMemberSuccess(c, user, member)
}

// RevokeInvitation godoc
// @Summary      撤销待接受邀请
// @Description  Owner 或普通管理员取消一条还在 pending 的邀请；已 accepted/declined/revoked/expired 的行不可再撤销。
// @Tags         空间邀请
// @Produce      json
// @Param        id      path  string  true  "空间 ID"
// @Param        inv_id  path  string  true  "邀请 ID"
// @Success      200  {object}  handler.SuccessResponse
// @Failure      403  {object}  map[string]interface{}  "角色越权"
// @Failure      404  {object}  map[string]interface{}  "邀请不存在"
// @Failure      500  {object}  map[string]interface{}  "内部错误"
// @Security     Bearer
// @Router       /tenants/{id}/invitations/{inv_id} [delete]
func (h *TenantInvitationHandler) RevokeInvitation(c *gin.Context) {
	ctx := c.Request.Context()
	tenantID, ok := parseTenantIDFromPath(c)
	if !ok {
		return
	}
	invID, ok := parseInvitationIDFromPath(c)
	if !ok {
		return
	}

	// Cross-check the invitation lives in the URL :id. The route layer
	// already verifies the caller has Owner on the active tenant AND
	// the URL :id matches the active tenant (PathTenantMatch), but the
	// invitation row itself carries its own tenant_id we have to honour
	// — otherwise an Owner of A could revoke invitations of B by URL-
	// crafting against /tenants/A/invitations/<inv-of-B>.
	inv, err := h.invitationService.GetByID(ctx, invID)
	if err != nil {
		logger.Errorf(ctx, "GetByID invitation failed: id=%d err=%v", invID, err)
		_ = c.Error(apperrors.NewInternalServerError("failed to load invitation").WithDetails(err.Error()))
		return
	}
	if inv == nil {
		_ = c.Error(apperrors.NewNotFoundError("invitation not found"))
		return
	}
	if inv.TenantID != tenantID {
		// Render the same 404 as "missing" so we don't leak existence
		// across tenants.
		_ = c.Error(apperrors.NewNotFoundError("invitation not found"))
		return
	}

	if err := h.invitationService.Revoke(ctx, invID); err != nil {
		switch {
		case errors.Is(err, service.ErrInvitationNotFound):
			_ = c.Error(apperrors.NewNotFoundError("invitation not found"))
		case errors.Is(err, service.ErrInvitationNotPending):
			_ = c.Error(apperrors.NewConflictError(err.Error()))
		default:
			logger.Errorf(ctx, "RevokeInvitation failed: id=%d err=%v", invID, err)
			_ = c.Error(apperrors.NewInternalServerError("failed to revoke invitation").WithDetails(err.Error()))
		}
		return
	}

	c.JSON(http.StatusOK, gin.H{"success": true})
}

// ListMyInvitations godoc
// @Summary      列出我的待接受邀请
// @Description  返回当前登录用户的待接受邀请（默认仅 pending），用于头像入口和 /invitations 收件箱页。
// @Description  单租户外壳开启时只返回默认空间的邀请；关闭外壳时返回全量多空间邀请。
// @Tags         我的邀请
// @Produce      json
// @Param        include_terminal  query  bool  false  "是否包含已处理 / 已过期等终止态行（默认 false）"
// @Success      200  {object}  map[string]interface{}
// @Security     Bearer
// @Router       /me/invitations [get]
func (h *TenantInvitationHandler) ListMyInvitations(c *gin.Context) {
	ctx := c.Request.Context()
	caller, ok := types.UserIDFromContext(ctx)
	if !ok || caller == "" {
		_ = c.Error(apperrors.NewUnauthorizedError("caller user id missing from context"))
		return
	}
	includeTerminal := strings.EqualFold(c.Query("include_terminal"), "true")

	rows, err := h.invitationService.ListByInvitee(ctx, caller, includeTerminal)
	if err != nil {
		logger.Errorf(ctx, "ListByInvitee invitations failed: user=%s err=%v", caller, err)
		_ = c.Error(apperrors.NewInternalServerError("failed to list invitations").WithDetails(err.Error()))
		return
	}
	rows = h.scopedInvitationRows(rows)

	usersByID := h.hydrateUsers(c, rows)
	tenantsByID := h.hydrateTenants(c, rows)
	resp := make([]types.TenantInvitationResponse, 0, len(rows))
	for _, inv := range rows {
		resp = append(resp, projectInvitation(inv, usersByID, tenantsByID))
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data": gin.H{
			"invitations": resp,
			"total":       len(resp),
		},
	})
}

// CountMyPendingInvitations godoc
// @Summary      获取我的待处理邀请数
// @Description  轻量级 endpoint，返回当前登录用户的 pending 邀请数，用于头像旁的角标轮询。
// @Description  单租户外壳开启时只统计默认空间的待处理邀请；关闭外壳时统计全量多空间邀请。
// @Tags         我的邀请
// @Produce      json
// @Success      200  {object}  map[string]interface{}
// @Security     Bearer
// @Router       /me/invitations/pending-count [get]
func (h *TenantInvitationHandler) CountMyPendingInvitations(c *gin.Context) {
	ctx := c.Request.Context()
	caller, ok := types.UserIDFromContext(ctx)
	if !ok || caller == "" {
		_ = c.Error(apperrors.NewUnauthorizedError("caller user id missing from context"))
		return
	}

	count, err := h.pendingInvitationCount(ctx, caller)
	if err != nil {
		logger.Errorf(ctx, "CountPendingByInvitee failed: user=%s err=%v", caller, err)
		_ = c.Error(apperrors.NewInternalServerError("failed to count pending invitations").WithDetails(err.Error()))
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    gin.H{"pending_count": count},
	})
}

// AcceptMyInvitation godoc
// @Summary      接受邀请
// @Description  当前登录用户接受一条 pending 邀请；服务端会同时写入 tenant_members 行。
// @Description  非超管账号已属于其他空间时返回 409（一号一空间）；单租户外壳开启且邀请指向默认空间时豁免该限制（保留旧空间关系）。
// @Description  单租户外壳开启时跨空间邀请按不存在处理（404），不写目标空间成员行。
// @Description  历史 owner/contributor 邀请角色不可分配时返回 400。
// @Tags         我的邀请
// @Produce      json
// @Param        inv_id  path  string  true  "邀请 ID"
// @Success      200  {object}  map[string]interface{}
// @Failure      400  {object}  map[string]interface{}  "邀请角色已不可分配（历史 owner/contributor）"
// @Failure      403  {object}  map[string]interface{}  "不是邀请接收人"
// @Failure      404  {object}  map[string]interface{}  "邀请不存在（含单租户下的跨空间邀请）"
// @Failure      409  {object}  map[string]interface{}  "已属于其他空间（一号一空间）、邀请已失效/已处理，或成员角色并发变化（刷新后重试）"
// @Failure      500  {object}  map[string]interface{}  "内部错误"
// @Security     Bearer
// @Router       /me/invitations/{inv_id}/accept [post]
func (h *TenantInvitationHandler) AcceptMyInvitation(c *gin.Context) {
	ctx := c.Request.Context()
	caller, ok := types.UserIDFromContext(ctx)
	if !ok || caller == "" {
		_ = c.Error(apperrors.NewUnauthorizedError("caller user id missing from context"))
		return
	}
	invID, ok := parseInvitationIDFromPath(c)
	if !ok {
		return
	}

	member, err := h.invitationService.Accept(ctx, invID, caller)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrInvitationNotFound):
			_ = c.Error(apperrors.NewNotFoundError("invitation not found"))
		case errors.Is(err, service.ErrInvitationForbidden):
			_ = c.Error(apperrors.NewForbiddenError(err.Error()))
		case errors.Is(err, service.ErrInvitationNotPending):
			_ = c.Error(apperrors.NewConflictError(err.Error()))
		case errors.Is(err, service.ErrInvitationExpired):
			_ = c.Error(apperrors.NewConflictError(err.Error()))
		case errors.Is(err, service.ErrUserAlreadyInSpace):
			_ = c.Error(apperrors.NewConflictError(err.Error()))
		case errors.Is(err, service.ErrMembershipChanged):
			_ = c.Error(apperrors.NewConflictError(
				"membership role changed, refresh and retry"))
		case errors.Is(err, service.ErrInvitationRoleNotAssignable):
			_ = c.Error(apperrors.NewValidationError(err.Error()))
		default:
			logger.Errorf(ctx, "AcceptMyInvitation failed: id=%d user=%s err=%v",
				invID, caller, err)
			_ = c.Error(apperrors.NewInternalServerError("failed to accept invitation").WithDetails(err.Error()))
		}
		return
	}

	// A tenantless account adopts the first accepted invitation as its
	// default tenant. Membership remains the authorization source; TenantID
	// only supplies the login/navigation default.
	if user, userErr := h.userService.GetUserByID(ctx, caller); userErr == nil && user != nil && user.TenantID == 0 {
		user.TenantID = member.TenantID
		if updateErr := h.userService.UpdateUser(ctx, user); updateErr != nil {
			logger.Errorf(ctx, "AcceptMyInvitation failed to set default tenant: user=%s tenant=%d err=%v",
				caller, member.TenantID, updateErr)
			_ = c.Error(apperrors.NewInternalServerError(
				"invitation accepted but default workspace update failed").WithDetails(updateErr.Error()))
			return
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data": gin.H{
			"membership": gin.H{
				"tenant_id": member.TenantID,
				"role":      member.Role,
				"status":    member.Status,
				"joined_at": member.JoinedAt,
			},
		},
	})
}

// acceptInvitationByTokenRequest: POST /me/invitations/accept-by-token 的请求体。
// 已登录用户用 token 加入空间（与 register-by-invite 不同，不创建新账号）。
type acceptInvitationByTokenRequest struct {
	Token string `json:"token" binding:"required"`
}

// AcceptMyInvitationByToken godoc
// @Summary      通过共享链接加入空间
// @Description  已登录用户用共享邀请链接 token 加入空间，不创建新账号；对已是成员的用户幂等（只升不降）。
// @Description  非超管账号已属于其他空间时返回 409（一号一空间）；单租户外壳开启且链接指向默认空间时豁免该限制，按邀请角色生效。
// @Description  单租户外壳开启时跨空间链接统一返回 410（链接失效），不写目标空间成员行；默认空间已有 suspended/软删成员行时同样 410，不复活。
// @Description  链接角色为历史 owner/contributor 时返回 400。
// @Tags         我的邀请
// @Accept       json
// @Produce      json
// @Param        request  body      acceptInvitationByTokenRequest  true  "邀请 token"
// @Success      200      {object}  map[string]interface{}
// @Failure      400      {object}  apperrors.AppError  "链接角色已不可分配（历史 owner/contributor）"
// @Failure      409      {object}  apperrors.AppError  "409 冲突：error.code=2400 表示账号已属于其他空间（一号一空间），链接仍有效；error.code=1005 表示成员角色并发变化，需刷新后重试"
// @Failure      410      {object}  apperrors.AppError  "链接无效、已撤销、跨空间（单租户）或默认空间成员已 suspended/软删"
// @Security     Bearer
// @Router       /me/invitations/accept-by-token [post]
func (h *TenantInvitationHandler) AcceptMyInvitationByToken(c *gin.Context) {
	ctx := c.Request.Context()
	caller, ok := types.UserIDFromContext(ctx)
	if !ok || caller == "" {
		_ = c.Error(apperrors.NewUnauthorizedError("caller user id missing from context"))
		return
	}

	var req acceptInvitationByTokenRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		_ = c.Error(apperrors.NewValidationError("token is required").WithDetails(err.Error()))
		return
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		_ = c.Error(apperrors.NewValidationError("token is required"))
		return
	}

	member, err := h.invitationService.AcceptByToken(ctx, token, caller)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrInvitationTokenInvalid):
			// 无效/过期/撤销统一返回 410（与 LookupInvitationByToken 一致）。
			_ = c.Error(&apperrors.AppError{
				Code:     apperrors.ErrNotFound,
				Message:  "invitation link is invalid or has been revoked",
				HTTPCode: http.StatusGone,
			})
		case errors.Is(err, service.ErrUserAlreadyInSpace):
			// F11：已属其他空间用独立原因码 2400，前端据此提示链接仍有效。
			_ = c.Error(apperrors.NewUserAlreadyInSpaceError(err.Error()))
		case errors.Is(err, service.ErrMembershipChanged):
			// RED4-3a：成员角色/行在写入期间并发变化（含并发移除）时返回
			// 409，让客户端刷新重试；分享链接保持 pending/可继续使用。
			_ = c.Error(apperrors.NewConflictError(
				"membership role changed, refresh and retry"))
		case errors.Is(err, service.ErrInvitationRoleNotAssignable):
			_ = c.Error(apperrors.NewValidationError(err.Error()))
		default:
			logger.Errorf(ctx, "AcceptMyInvitationByToken failed: user=%s err=%v", caller, err)
			_ = c.Error(apperrors.NewInternalServerError("failed to accept invitation").WithDetails(err.Error()))
		}
		return
	}

	// 无租户用户将首个加入的空间设为默认空间（与 AcceptMyInvitation 同理）。
	if user, userErr := h.userService.GetUserByID(ctx, caller); userErr == nil && user != nil && user.TenantID == 0 {
		user.TenantID = member.TenantID
		if updateErr := h.userService.UpdateUser(ctx, user); updateErr != nil {
			logger.Errorf(ctx, "AcceptMyInvitationByToken failed to set default tenant: user=%s tenant=%d err=%v",
				caller, member.TenantID, updateErr)
			_ = c.Error(apperrors.NewInternalServerError(
				"invitation accepted but default workspace update failed").WithDetails(updateErr.Error()))
			return
		}
	}

	// owner 邀请创建的 pending 空间在第一个成员接受后激活（T04-2）。
	activatePendingTenant(ctx, h.tenantService, member.TenantID)

	// 供前端切换空间展示用。
	tenantName := ""
	if tenant, terr := h.tenantService.GetTenantByID(ctx, member.TenantID); terr == nil && tenant != nil {
		tenantName = tenant.Name
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data": gin.H{
			"membership": gin.H{
				"tenant_id": member.TenantID,
				"role":      member.Role,
				"status":    member.Status,
				"joined_at": member.JoinedAt,
			},
			"tenant_name": tenantName,
		},
	})
}

// DeclineMyInvitation godoc
// @Summary      拒绝邀请
// @Description  当前登录用户拒绝一条 pending 邀请；不创建 tenant_members 行。
// @Tags         我的邀请
// @Produce      json
// @Param        inv_id  path  string  true  "邀请 ID"
// @Success      200  {object}  handler.SuccessResponse
// @Security     Bearer
// @Router       /me/invitations/{inv_id}/decline [post]
func (h *TenantInvitationHandler) DeclineMyInvitation(c *gin.Context) {
	ctx := c.Request.Context()
	caller, ok := types.UserIDFromContext(ctx)
	if !ok || caller == "" {
		_ = c.Error(apperrors.NewUnauthorizedError("caller user id missing from context"))
		return
	}
	invID, ok := parseInvitationIDFromPath(c)
	if !ok {
		return
	}

	if err := h.invitationService.Decline(ctx, invID, caller); err != nil {
		switch {
		case errors.Is(err, service.ErrInvitationNotFound):
			_ = c.Error(apperrors.NewNotFoundError("invitation not found"))
		case errors.Is(err, service.ErrInvitationForbidden):
			_ = c.Error(apperrors.NewForbiddenError(err.Error()))
		case errors.Is(err, service.ErrInvitationNotPending):
			_ = c.Error(apperrors.NewConflictError(err.Error()))
		case errors.Is(err, service.ErrInvitationExpired):
			_ = c.Error(apperrors.NewConflictError(err.Error()))
		default:
			logger.Errorf(ctx, "DeclineMyInvitation failed: id=%d user=%s err=%v",
				invID, caller, err)
			_ = c.Error(apperrors.NewInternalServerError("failed to decline invitation").WithDetails(err.Error()))
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// activatePendingTenant 在邀请被接受后把 pending 租户置为 active（T04-2）。
// 系统管理员通过 owner 邀请创建的租户初始是 pending；第一个成员接受
// 邀请后空间才真正可用。失败只记日志：成员关系已经建立，租户状态属于
// 管理/展示态，不应让一次成功加入因为状态回写失败而失败。
func activatePendingTenant(ctx context.Context, svc interfaces.TenantService, tenantID uint64) {
	if svc == nil || tenantID == 0 {
		return
	}
	tenant, err := svc.GetTenantByID(ctx, tenantID)
	if err != nil || tenant == nil || tenant.Status != "pending" {
		return
	}
	tenant.Status = "active"
	if _, err := svc.UpdateTenant(ctx, tenant); err != nil {
		logger.Warnf(ctx, "activate pending tenant %d after invitation accept failed: %v", tenantID, err)
	}
}

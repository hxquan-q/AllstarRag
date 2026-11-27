package handler

import (
	"context"
	stderrors "errors"
	"fmt"
	"strconv"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// maxBoundAgentIDsPerTenant 是单个工作区能绑定的产线上限。
const maxBoundAgentIDsPerTenant = 20

// internalAgentIDs 是三个内部 agent：它们只在特定入口打开（Wiki 编辑器、
// skill 安装、全局助手抽屉），不面向客户的产线选择，因此禁止绑定。
// 其余 7 个内建 agent 在 ListAgents 里可见、可被停用，允许当作产线绑定。
var internalAgentIDs = map[string]struct{}{
	types.BuiltinWikiFixerID:        {},
	types.BuiltinSkillInstallerID:   {},
	types.BuiltinWeKnoraAssistantID: {},
}

// validateBoundAgentIDs 校验一批要绑定的 agent id，返回去重后的结果。
//
// 规则（整批全有或全无，任何一条不合法就整批拒绝）：
//  1. 重复 id 去重，保持首次出现的顺序；空串直接拒绝；
//  2. 去重后超过 20 个报错；
//  3. 内部 agent（wiki fixer / skill installer / weknora assistant）报错；
//     另外 7 个内建 agent 允许绑定；
//  4. 在当前活动工作区查不到（不存在，或属于别的工作区）报错；
//  5. 在本工作区的停用列表里报错。
//
// 只认「当前活动工作区」，不认用户 home 工作区，也不认别的工作区；
// 错误消息带上具体 id，但「不存在」与「别的租户的」给同一句话，
// 不泄露其他工作区是否存在这个 agent。
//
// 返回的切片已去重且保序；空输入返回空切片（调用方据此清空当前工作区）。
func (h *AuthHandler) validateBoundAgentIDs(
	ctx context.Context,
	tenantID uint64,
	ids []string,
) ([]string, error) {
	// 去重保序，不 trim：id 按客户端送来的原样校验，避免悄悄改写绑定值。
	// 每类校验错误的 Details 放稳定 code（F5）：前端按 code 映射文案，
	// 不再依赖英文 message 子串；message 措辞调整不会破坏前端映射。
	unique := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			return nil, errors.NewValidationError(
				"agent id cannot be empty").WithDetails("bound_agent_empty")
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return unique, nil
	}
	if len(unique) > maxBoundAgentIDsPerTenant {
		return nil, errors.NewValidationError(fmt.Sprintf(
			"cannot bind more than %d agents in one workspace",
			maxBoundAgentIDsPerTenant)).WithDetails("bound_agent_limit")
	}
	if h.customAgentService == nil {
		return nil, errors.NewInternalServerError("Failed to validate bound agents")
	}

	// agent 查询走 ctx 里的租户，所以先确保 ctx 的租户就是活动工作区，
	// 否则会校验到错误的工作区（例如用户 home 租户）。
	agentCtx := ctx
	if ctxTenant, ok := types.TenantIDFromContext(ctx); !ok || ctxTenant != tenantID {
		agentCtx = context.WithValue(ctx, types.TenantIDContextKey, tenantID)
	}

	// 停用列表按工作区取一次。repo 缺失（构造路径/测试装配漏注）时 fail-closed 返回 500，
	// 与上面 customAgentService 缺失的语义一致：宁可拒绝绑定，也不放过被停用的 agent。
	if h.disabledAgentRepo == nil {
		return nil, errors.NewInternalServerError("Failed to validate bound agents")
	}
	disabled, err := h.disabledAgentRepo.ListDisabledOwnAgentIDs(ctx, tenantID)
	if err != nil {
		logger.Errorf(ctx, "Failed to list disabled agent IDs for workspace %d: %v", tenantID, err)
		return nil, errors.NewInternalServerError("Failed to validate bound agents")
	}
	disabledIDs := make(map[string]struct{}, len(disabled))
	for _, id := range disabled {
		disabledIDs[id] = struct{}{}
	}

	for _, id := range unique {
		if _, internal := internalAgentIDs[id]; internal {
			return nil, errors.NewValidationError(fmt.Sprintf(
				"agent %q is internal and cannot be bound", id)).WithDetails("bound_agent_internal")
		}
		// 绑定 ID 必须落在当前主体的有效 agent 集合内（内置恒可见）。
		// 解析器缺失或报错按 500 fail-closed；越权与不存在给同一句 400，不泄露存在性。
		allowed, err := access.CheckAgentRead(ctx, id, tenantID)
		if err != nil {
			logger.Errorf(ctx,
				"Failed to resolve agent read ACL for workspace %d: %v", tenantID, err)
			return nil, errors.NewInternalServerError("Failed to validate bound agents")
		}
		if !allowed {
			return nil, errors.NewValidationError(fmt.Sprintf(
				"agent %q does not exist or cannot be bound in this workspace",
				id)).WithDetails("bound_agent_not_found")
		}
		if _, err := h.customAgentService.GetAgentByID(agentCtx, id); err != nil {
			if stderrors.Is(err, service.ErrAgentNotFound) {
				// 不存在与跨工作区给同一句话，不泄露别的租户有没有这个 agent。
				return nil, errors.NewValidationError(fmt.Sprintf(
					"agent %q does not exist or cannot be bound in this workspace",
					id)).WithDetails("bound_agent_not_found")
			}
			// 其余错误（DB 故障、租户上下文异常等）不是「agent 不存在」：记真实错误并
			// 按 500 拒绝（F8），不能把内部故障误报成 400 的可绑定性结论（fail-closed）。
			logger.Errorf(ctx, "Failed to get agent %q for workspace %d: %v", id, tenantID, err)
			return nil, errors.NewInternalServerError("Failed to validate bound agents")
		}
		if _, disabled := disabledIDs[id]; disabled {
			return nil, errors.NewValidationError(fmt.Sprintf(
				"agent %q is disabled in this workspace", id)).WithDetails("bound_agent_disabled")
		}
	}

	return unique, nil
}

// boundAgentFilterDeps 是统一绑定过滤需要的最小依赖。
// 依赖缺失时必须 fail-closed（500），不得放行为空绑定。
type boundAgentFilterDeps struct {
	agents   interfaces.CustomAgentService
	disabled interfaces.TenantDisabledSharedAgentRepository
}

// errBoundAgentFilterUnavailable 表示绑定过滤缺少必需依赖。
var errBoundAgentFilterUnavailable = stderrors.New(
	"bound agent filter dependencies unavailable")

// filterActiveTenantBoundAgents 只过滤当前活动工作区的历史 agent 绑定，
// 其他工作区的键原样保留。依赖缺失返回错误，由调用方按 500 拒绝。
func (h *AuthHandler) filterActiveTenantBoundAgents(
	ctx context.Context, prefs types.UserPreferences, tenantID uint64,
) (types.UserPreferences, error) {
	if tenantID == 0 || len(prefs.BoundAgentIDsByTenant) == 0 {
		return prefs, nil
	}
	key := strconv.FormatUint(tenantID, 10)
	ids, ok := prefs.BoundAgentIDsByTenant[key]
	if !ok {
		return prefs, nil
	}
	filtered, err := h.sanitizeBoundAgentIDs(ctx, tenantID, ids)
	if err != nil {
		return prefs, err
	}
	cloned := make(map[string][]string, len(prefs.BoundAgentIDsByTenant))
	for k, v := range prefs.BoundAgentIDsByTenant {
		cloned[k] = v
	}
	cloned[key] = filtered
	prefs.BoundAgentIDsByTenant = cloned
	return prefs, nil
}

func (h *AuthHandler) boundAgentFilterDeps() boundAgentFilterDeps {
	return boundAgentFilterDeps{
		agents:   h.customAgentService,
		disabled: h.disabledAgentRepo,
	}
}

// sanitizeBoundAgentIDs 是 AuthHandler 上的薄封装，实际规则在
// filterBoundAgentIDs 里，供云之家/OIDC 等不持有 AuthHandler 的入口复用。
func (h *AuthHandler) sanitizeBoundAgentIDs(
	ctx context.Context, tenantID uint64, ids []string,
) ([]string, error) {
	return filterBoundAgentIDs(ctx, tenantID, ids, h.boundAgentFilterDeps())
}

// filterBoundAgentPreferences 只改写当前活动工作区键，其他工作区键保留。
func filterBoundAgentPreferences(
	ctx context.Context, prefs types.UserPreferences, tenantID uint64,
	deps boundAgentFilterDeps,
) (types.UserPreferences, error) {
	if tenantID == 0 || len(prefs.BoundAgentIDsByTenant) == 0 {
		return prefs, nil
	}
	key := strconv.FormatUint(tenantID, 10)
	ids, ok := prefs.BoundAgentIDsByTenant[key]
	if !ok {
		return prefs, nil
	}
	filtered, err := filterBoundAgentIDs(ctx, tenantID, ids, deps)
	if err != nil {
		return prefs, err
	}
	cloned := make(map[string][]string, len(prefs.BoundAgentIDsByTenant))
	for k, v := range prefs.BoundAgentIDsByTenant {
		cloned[k] = v
	}
	cloned[key] = filtered
	prefs.BoundAgentIDsByTenant = cloned
	return prefs, nil
}

// filterBoundAgentIDs 剔除当前活动工作区里的非法历史绑定（F4/F11/R2）：
// 内部 3 个 agent、已停用、已删除/不存在、ACL 未授权。产线内建 agent
// （quick-answer / smart-reasoning 等已注册项）保留。
// 判定顺序：停用检查先于内建短路；内建只跳过存在性查询。
// ACL 解析器缺失/报错时整批丢弃（fail-closed，不阻断页面）。
// 停用/删除依赖缺失时返回错误，由调用方 500 fail-closed。
func filterBoundAgentIDs(
	ctx context.Context, tenantID uint64, ids []string, deps boundAgentFilterDeps,
) ([]string, error) {
	candidates := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, internal := internalAgentIDs[id]; internal {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		candidates = append(candidates, id)
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	allowed, err := access.FilterReadableAgentIDs(ctx, candidates)
	if err != nil {
		logger.Warnf(ctx,
			"Failed to filter bound agents for workspace %d: %v", tenantID, err)
		return nil, nil
	}
	if deps.disabled == nil || deps.agents == nil {
		return nil, errBoundAgentFilterUnavailable
	}

	disabled, err := deps.disabled.ListDisabledOwnAgentIDs(ctx, tenantID)
	if err != nil {
		logger.Warnf(ctx,
			"Failed to list disabled agent IDs for workspace %d: %v", tenantID, err)
		return nil, err
	}
	disabledIDs := make(map[string]struct{}, len(disabled))
	for _, id := range disabled {
		disabledIDs[id] = struct{}{}
	}

	kept := make([]string, 0, len(allowed))
	for _, id := range allowed {
		// R2-M2：停用优先于内建短路，停用的产线内建也要剔除。
		if _, isDisabled := disabledIDs[id]; isDisabled {
			continue
		}
		if types.IsBuiltinAgentID(id) {
			kept = append(kept, id)
			continue
		}
		if _, err := deps.agents.GetAgentByID(ctx, id); err != nil {
			// 已删除或不存在：静默剔除，不阻断页面打开。
			continue
		}
		kept = append(kept, id)
	}
	return kept, nil
}

// boundAgentFilterContext 为未认证出口（Login / ValidateToken / SwitchTenant /
// 云之家 / OIDC）补上活动租户上下文与 Caller。已有同租户 Caller 时沿用其
// 角色；系统管理员即使没有成员行也按 Admin/AllowAll 处理（R2-M4），
// 其余按成员关系取角色，取不到按 viewer 兜底。
func boundAgentFilterContext(
	ctx context.Context, user *types.User, tenantID uint64,
	memberships []types.Membership,
) context.Context {
	if user == nil || tenantID == 0 {
		return ctx
	}
	caller := types.CallerFromContext(ctx)
	if caller.TenantID != tenantID || !caller.Role.IsValid() {
		role := types.TenantRole("")
		for _, membership := range memberships {
			if membership.TenantID == tenantID {
				role = membership.Role
				break
			}
		}
		if user.IsSystemAdmin {
			role = types.TenantRoleAdmin
		}
		caller = types.Caller{TenantID: tenantID, UserID: user.ID, Role: role}
	}
	scoped := context.WithValue(ctx, types.TenantIDContextKey, tenantID)
	if user.IsSystemAdmin {
		scoped = context.WithValue(scoped, types.SystemAdminContextKey, true)
	}
	return types.WithCaller(scoped, caller)
}

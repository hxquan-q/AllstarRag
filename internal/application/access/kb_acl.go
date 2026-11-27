package access

import (
	"context"
	"errors"
	"sync"

	"github.com/Tencent/WeKnora/internal/types"
)

// ErrKBACLUnavailable 表示请求没有携带知识库读权限解析器。
// 任何读路径遇到它都必须拒绝，绝不回退为放行（D41/AC-29）。
var ErrKBACLUnavailable = errors.New("kb_access: acl resolver unavailable")

// KBReadACL 解析某主体在某租户内的有效知识库集合。
// *service.PermissionGroupService 的方法签名与它结构化一致，
// container 直接注入即可，access 包因此不需要依赖 service。
type KBReadACL interface {
	EffectiveAccess(ctx context.Context, caller types.Caller) (types.EffectiveAccess, error)
}

// kbACLHolder 挂在请求 context 上，按 caller 记忆化解析结果。
// 同一请求会同时做列表过滤与详情/检索判定，重复查库没有必要；
// 授权变更不跨请求缓存。
type kbACLHolder struct {
	acl KBReadACL

	mu       sync.Mutex
	resolved bool
	caller   types.Caller
	access   types.EffectiveAccess
}

// kbACLHolderFromContext 取请求携带的共享 holder。同一 context key 只在
// 这里做一次类型断言；缺失即视为未注入，所有调用方必须 fail-closed。
func kbACLHolderFromContext(ctx context.Context) (*kbACLHolder, bool) {
	holder, ok := ctx.Value(types.KBReadACLContextKey).(*kbACLHolder)
	return holder, ok
}

// WithKBReadACL 把解析器挂到请求 context。传入 nil 视为未注入，
// 后续 CheckKBRead/FilterReadableKBs 会 fail-closed。
func WithKBReadACL(ctx context.Context, acl KBReadACL) context.Context {
	if acl == nil {
		return ctx
	}
	return context.WithValue(ctx, types.KBReadACLContextKey, &kbACLHolder{acl: acl})
}

// WithFreshKBReadACL 为派生出来的长生命周期上下文换一个新的记忆化 holder，
// 复用同一个解析器。后台调度器（automation / agent 协作）每一轮都从进程基
// ctx 派生执行上下文；若继承基 ctx 上那个请求级 holder，第一轮解析结果会被
// 长期复用，撤权无法在下一轮生效（A1/H-1）。
//
// 未挂解析器时原样返回：读路径继续 fail-closed，不会凭空放行。
func WithFreshKBReadACL(ctx context.Context) context.Context {
	holder, ok := kbACLHolderFromContext(ctx)
	if !ok {
		return ctx
	}
	return context.WithValue(ctx, types.KBReadACLContextKey, &kbACLHolder{acl: holder.acl})
}

// effectiveAccess 返回并记忆化 caller 的有效集合。只缓存成功结果：
// 解析失败可能来自请求取消等瞬时故障，同请求重试（例如 detach 后的
// 后台任务）不应命中旧错误。
func (h *kbACLHolder) effectiveAccess(
	ctx context.Context, caller types.Caller,
) (types.EffectiveAccess, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.resolved && h.caller == caller {
		return h.access, nil
	}
	effective, err := h.acl.EffectiveAccess(ctx, caller)
	if err != nil {
		return types.EffectiveAccess{}, err
	}
	h.resolved, h.caller, h.access = true, caller, effective
	return effective, nil
}

// CheckKBRead 判定 caller 能否读取同租户的某个知识库。
// 跨租户读权限由 share/agent 解析负责，这里直接拒绝且不触发解析器。
func CheckKBRead(ctx context.Context, kbID string, ownerTenantID uint64) (bool, error) {
	return checkKBRead(ctx, types.CallerFromContext(ctx), kbID, ownerTenantID)
}

// checkKBRead 允许调用方显式传入身份（ResolveKB 的请求身份可能尚未写回 context）。
func checkKBRead(
	ctx context.Context, caller types.Caller, kbID string, ownerTenantID uint64,
) (bool, error) {
	if kbID == "" || ownerTenantID == 0 || caller.TenantID != ownerTenantID {
		return false, nil
	}
	holder, ok := kbACLHolderFromContext(ctx)
	if !ok {
		return false, ErrKBACLUnavailable
	}
	effective, err := holder.effectiveAccess(ctx, caller)
	if err != nil {
		return false, err
	}
	return effective.AllowsKB(kbID), nil
}

// FilterReadableKBs 只保留 caller 可读的知识库，保持输入顺序。同租户行按
// 有效集合判定；跨租户行只认已有显式授权（共享 agent / 精确 KB grant），
// 不读取源租户的组织成员关系。空输入不要求解析器；解析器缺失或报错一律拒绝。
func FilterReadableKBs(
	ctx context.Context, kbs []*types.KnowledgeBase,
) ([]*types.KnowledgeBase, error) {
	if len(kbs) == 0 {
		return kbs, nil
	}
	caller := types.CallerFromContext(ctx)
	holder, ok := kbACLHolderFromContext(ctx)
	if !ok {
		return nil, ErrKBACLUnavailable
	}
	effective, err := holder.effectiveAccess(ctx, caller)
	if err != nil {
		return nil, err
	}
	visible := make([]*types.KnowledgeBase, 0, len(kbs))
	for _, kb := range kbs {
		if kb == nil {
			continue
		}
		if kb.TenantID != caller.TenantID {
			if HasKBGrant(ctx, kb.ID, kb.TenantID, types.OrgRoleViewer) {
				visible = append(visible, kb)
			}
			continue
		}
		if effective.AllowsKB(kb.ID) {
			visible = append(visible, kb)
		}
	}
	return visible, nil
}

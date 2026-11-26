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

// kbACLKey 只在本包内使用，避免与其它 context key 冲突。
type kbACLKey struct{}

// kbACLHolder 挂在请求 context 上，按 caller 记忆化解析结果。
// 同一请求会同时做列表过滤与详情/检索判定，重复查库没有必要；
// 授权变更不跨请求缓存。
type kbACLHolder struct {
	acl KBReadACL

	mu       sync.Mutex
	resolved bool
	caller   types.Caller
	access   types.EffectiveAccess
	err      error
}

// WithKBReadACL 把解析器挂到请求 context。传入 nil 视为未注入，
// 后续 CheckKBRead/FilterReadableKBs 会 fail-closed。
func WithKBReadACL(ctx context.Context, acl KBReadACL) context.Context {
	if acl == nil {
		return ctx
	}
	return context.WithValue(ctx, kbACLKey{}, &kbACLHolder{acl: acl})
}

// KBReadACLFromContext 返回请求携带的解析器；未注入时 ok=false。
func KBReadACLFromContext(ctx context.Context) (KBReadACL, bool) {
	holder, ok := ctx.Value(kbACLKey{}).(*kbACLHolder)
	if !ok || holder == nil || holder.acl == nil {
		return nil, false
	}
	return holder.acl, true
}

// effectiveAccess 返回并缓存 caller 的有效集合。解析器报错同样被缓存，
// 避免同一请求内反复打到故障依赖上。
func (h *kbACLHolder) effectiveAccess(
	ctx context.Context, caller types.Caller,
) (types.EffectiveAccess, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.resolved && h.caller == caller {
		return h.access, h.err
	}
	effective, err := h.acl.EffectiveAccess(ctx, caller)
	h.resolved, h.caller, h.access, h.err = true, caller, effective, err
	return effective, err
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
	holder, ok := ctx.Value(kbACLKey{}).(*kbACLHolder)
	if !ok || holder == nil || holder.acl == nil {
		return false, ErrKBACLUnavailable
	}
	effective, err := holder.effectiveAccess(ctx, caller)
	if err != nil {
		return false, err
	}
	return effective.AllowsKB(kbID), nil
}

// FilterReadableKBs 只保留 caller 同租户且在有效集合内的知识库，
// 保持输入顺序。空输入不要求解析器；解析器缺失或报错一律拒绝。
func FilterReadableKBs(
	ctx context.Context, kbs []*types.KnowledgeBase,
) ([]*types.KnowledgeBase, error) {
	if len(kbs) == 0 {
		return kbs, nil
	}
	caller := types.CallerFromContext(ctx)
	holder, ok := ctx.Value(kbACLKey{}).(*kbACLHolder)
	if !ok || holder == nil || holder.acl == nil {
		return nil, ErrKBACLUnavailable
	}
	effective, err := holder.effectiveAccess(ctx, caller)
	if err != nil {
		return nil, err
	}
	visible := make([]*types.KnowledgeBase, 0, len(kbs))
	for _, kb := range kbs {
		if kb == nil || kb.TenantID != caller.TenantID {
			continue
		}
		if effective.AllowsKB(kb.ID) {
			visible = append(visible, kb)
		}
	}
	return visible, nil
}

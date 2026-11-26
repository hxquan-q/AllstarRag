package access

import (
	"context"
	"errors"

	"github.com/Tencent/WeKnora/internal/types"
)

// ErrAgentACLUnavailable 表示请求没有携带 agent 读权限解析器。
// 任何读路径遇到它都必须拒绝，绝不回退为放行（D41/AC-29）。
var ErrAgentACLUnavailable = errors.New("agent_access: acl resolver unavailable")

// AgentReadACL 与 KBReadACL 是同一个有效集合解析器：
// 一次请求只解析一次，agent 与 KB 共用 context holder，避免两套接线漏一处。
type AgentReadACL = KBReadACL

// WithAgentReadACL 把解析器挂到请求 context。它与 WithKBReadACL 等价，
// 传入 nil 视为未注入，后续判定会 fail-closed。
func WithAgentReadACL(ctx context.Context, acl AgentReadACL) context.Context {
	return WithKBReadACL(ctx, acl)
}

// AgentReadACLFromContext 返回请求携带的解析器；未注入时 ok=false。
func AgentReadACLFromContext(ctx context.Context) (AgentReadACL, bool) {
	return KBReadACLFromContext(ctx)
}

// agentReadHolder 取请求 context 上的共享 holder；缺失即视为未注入。
func agentReadHolder(ctx context.Context) (*kbACLHolder, bool) {
	holder, ok := ctx.Value(types.KBReadACLContextKey).(*kbACLHolder)
	if !ok || holder == nil || holder.acl == nil {
		return nil, false
	}
	return holder, true
}

// CheckAgentRead 判定 caller 能否读取同租户的某个 agent。
// 跨租户、空 id、零租户直接拒绝且不触发解析器（不泄露存在性）；
// 解析器缺失或报错一律 fail-closed，连 admin/系统管理员与内置 agent 也不放行。
func CheckAgentRead(ctx context.Context, agentID string, ownerTenantID uint64) (bool, error) {
	caller := types.CallerFromContext(ctx)
	if agentID == "" || ownerTenantID == 0 || caller.TenantID != ownerTenantID {
		return false, nil
	}
	holder, ok := agentReadHolder(ctx)
	if !ok {
		return false, ErrAgentACLUnavailable
	}
	effective, err := holder.effectiveAccess(ctx, caller)
	if err != nil {
		return false, err
	}
	return effective.AllowsAgent(agentID), nil
}

// FilterReadableAgents 只保留 caller 同租户且有效集合内的 agent，保持输入顺序，
// 跳过 nil。空输入不要求解析器；解析器缺失或报错一律拒绝。
// 内置 agent 在解析器可用时恒可见（AllowsAgent 的内建口径）。
func FilterReadableAgents(
	ctx context.Context, agents []*types.CustomAgent,
) ([]*types.CustomAgent, error) {
	if len(agents) == 0 {
		return agents, nil
	}
	caller := types.CallerFromContext(ctx)
	holder, ok := agentReadHolder(ctx)
	if !ok {
		return nil, ErrAgentACLUnavailable
	}
	effective, err := holder.effectiveAccess(ctx, caller)
	if err != nil {
		return nil, err
	}
	visible := make([]*types.CustomAgent, 0, len(agents))
	for _, agent := range agents {
		if agent == nil || agent.TenantID != caller.TenantID {
			continue
		}
		if effective.AllowsAgent(agent.ID) {
			visible = append(visible, agent)
		}
	}
	return visible, nil
}

// FilterReadableAgentIDs 过滤历史绑定里的 agent id：非法、越权、重复的 id
// 静默丢弃，保留首次出现的顺序。空输入不要求解析器；解析器缺失或报错
// 返回空集，绝不原样返回（fail-closed）。
func FilterReadableAgentIDs(ctx context.Context, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return ids, nil
	}
	holder, ok := agentReadHolder(ctx)
	if !ok {
		return nil, ErrAgentACLUnavailable
	}
	effective, err := holder.effectiveAccess(ctx, types.CallerFromContext(ctx))
	if err != nil {
		return nil, err
	}
	visible := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		if !effective.AllowsAgent(id) {
			continue
		}
		seen[id] = struct{}{}
		visible = append(visible, id)
	}
	return visible, nil
}

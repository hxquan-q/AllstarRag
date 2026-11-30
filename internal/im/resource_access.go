package im

import (
	"context"
	"slices"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

// authorizeOutboundResource checks actual file ownership and live KB sharing.
// An answer can echo a user-supplied handle; appearing in that answer never
// grants access to another workspace's storage credentials.
func (s *Service) authorizeOutboundResource(
	ctx context.Context,
	tenant *types.Tenant,
	agent *types.CustomAgent,
	kbIDs []string,
	reference string,
) error {
	if tenant == nil || tenant.ID == 0 || s.resourceCatalog == nil {
		return access.ErrUnauthorized
	}
	caller := types.CallerFromContext(ctx)
	if caller.TenantID != tenant.ID {
		return access.ErrUnauthorized
	}
	// A13/M1：反查前先规范化引用，否则 local:///、//、/./ 等编码变体会让
	// location hash 落空，回落路径租户校验后越权放行。
	reference = secutils.NormalizeStorageReference(reference)
	physical, resource, err := s.resourceCatalog.ResolvePath(ctx, reference)
	if err != nil {
		return err
	}
	owner := secutils.ParseTenantIDFromStoragePath(physical)
	if resource != nil {
		owner = resource.TenantID
	}
	if owner == 0 {
		return access.ErrForbidden
	}

	// T22/AC-29：已注册资源不能因「路径租户相同」直接放行，必须先反查它
	// 绑定的知识库并过读 ACL。目录无法反查绑定时一律拒绝；只有确实没有
	// 知识库绑定的非 KB 资源，才回落到路径租户校验。
	bindings, ok := s.resourceCatalog.(interface {
		interfaces.KBResourceLookup
		interfaces.MessageFileBindingLookup
	})
	if !ok {
		// A14/M2：目录无法回答「引用属于哪些 KB」时，不能假定它不在任何
		// 知识库里。此处已无从反查绑定，直接拒绝（此前用同一 physical 解析的
		// owner 做路径校验，恒真放行）。
		return access.ErrForbidden
	}
	origins, err := bindings.GetMessageFileBindings(ctx, owner, reference, "")
	if err != nil {
		return err
	}
	if origins == nil || len(origins.KnowledgeBaseIDs) == 0 {
		// 非 KB 读路径（纯消息产物等）：保留既有的路径租户校验。
		if owner != tenant.ID {
			return access.ErrForbidden
		}
		return secutils.ValidateStoragePathTenant(physical, owner)
	}
	if s.kbService == nil || s.kbShareService == nil {
		return access.ErrForbidden
	}
	for _, kbID := range origins.KnowledgeBaseIDs {
		// A4/M-2：无论同租户还是跨租户，都要落在 agent 的 KB 范围内
		// （AC-32 agent∩KB），否则出站文件会超出 agent 授权范围。
		if !outboundKBInScope(agent, kbIDs, kbID) {
			continue
		}
		kb, err := s.kbService.GetKnowledgeBaseByIDOnly(ctx, kbID)
		if err != nil || kb == nil || kb.TenantID != owner {
			continue
		}
		if owner == tenant.ID {
			// A3/M-1：同租户绑定文件与 T21 /files 同语义——反查绑定 KB
			// 后过读 ACL 即可，不套用只服务 KB 渲染面的 exports 限制。
			allowed, aclErr := access.CheckKBRead(ctx, kbID, owner)
			if aclErr != nil {
				return aclErr
			}
			if allowed {
				return nil
			}
			continue
		}
		grant, err := access.ResolveKB(ctx, access.KBRequest{Caller: caller}, kb,
			types.OrgRoleViewer, s.kbShareService, nil)
		if err != nil {
			continue
		}
		if _, err := access.ResolveKBFile(ctx, grant, kbID, reference, s.resourceCatalog, bindings); err == nil {
			return nil
		}
	}
	return access.ErrForbidden
}

// channelAgent 解析 channel 绑定的 agent，并按机器主体的有效集合收窄。
// 显式拒绝按「无 agent」处理（A11/L16）；agent 无归属租户时同样按未绑定
// 处理（A19/B-L3，与 CheckAgentRead 对 owner=0 的拒绝口径一致）；解析器
// 缺失时保留 agent——那属装配故障，下游 KB/文件读路径仍会 fail-closed，
// 不把故障误判成撤权。
func (s *Service) channelAgent(ctx context.Context, agentID string) (*types.CustomAgent, string) {
	if agentID == "" {
		return nil, ""
	}
	agent, err := s.agentService.GetAgentByID(ctx, agentID)
	if err != nil || agent == nil {
		logger.Warnf(ctx, "[IM] Failed to get agent %s: %v, using default", agentID, err)
		return nil, agentID
	}
	if agent.TenantID == 0 {
		// 没有归属租户就无从判定有效集合，按未绑定处理，不得继续使用该 agent。
		logger.Warnf(ctx, "[IM] Channel agent %s has no tenant; treating the channel as unbound", agentID)
		return nil, ""
	}
	allowed, aclErr := access.CheckAgentRead(ctx, agent.ID, agent.TenantID)
	if aclErr != nil {
		logger.Warnf(ctx, "[IM] Channel agent %s ACL unavailable: %v; downstream reads stay fail-closed",
			agentID, aclErr)
		return agent, agentID
	}
	if !allowed {
		logger.Warnf(ctx, "[IM] Channel agent %s is not readable by the bot; treating the channel as unbound", agentID)
		return nil, ""
	}
	return agent, agentID
}

func outboundKBInScope(agent *types.CustomAgent, kbIDs []string, kbID string) bool {
	if len(kbIDs) != 0 {
		return slices.Contains(kbIDs, kbID)
	}
	if agent == nil {
		return true
	}
	switch agent.Config.KBSelectionMode {
	case "all":
		return true
	case "none":
		return false
	default:
		return slices.Contains(agent.Config.KnowledgeBases, kbID)
	}
}

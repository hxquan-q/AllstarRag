package im

import (
	"context"
	"slices"

	"github.com/Tencent/WeKnora/internal/application/access"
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
		if resource != nil {
			return access.ErrForbidden
		}
		return secutils.ValidateStoragePathTenant(physical, owner)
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
		// 跨租户仍要求该 KB 在 agent 授权范围内；同租户由 ACL 判定。
		if owner != tenant.ID && !outboundKBInScope(agent, kbIDs, kbID) {
			continue
		}
		kb, err := s.kbService.GetKnowledgeBaseByIDOnly(ctx, kbID)
		if err != nil || kb == nil || kb.TenantID != owner {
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

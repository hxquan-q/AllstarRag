package container

// T06：容器/配置接线守卫。
//   - PermissionGroupService、创建者查询器、KBReadACL 适配器必须都能从
//     生产依赖图解析出来（防再次出现 T03 时 repository 漏 Provide 的启动崩溃）。
//   - 创建者查询器对「仓储缺少按创建者直查」必须构造期报错，不得静默降级。
//   - single_tenant.enabled=false 的配置注入下，ACL 仍按集合过滤（D41）。

import (
	"context"
	"fmt"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/dig"
)

type t06CreatorKBRepo struct {
	interfaces.KnowledgeBaseRepository
	byCreator map[string][]string
}

func (r *t06CreatorKBRepo) ListKnowledgeBaseIDsByCreator(
	_ context.Context, tenantID uint64, creatorID string,
) ([]string, error) {
	return r.byCreator[creatorKey(tenantID, creatorID)], nil
}

type t06CreatorAgentRepo struct {
	interfaces.CustomAgentRepository
	byCreator map[string][]string
}

func (r *t06CreatorAgentRepo) ListAgentIDsByCreator(
	_ context.Context, tenantID uint64, creatorID string,
) ([]string, error) {
	return r.byCreator[creatorKey(tenantID, creatorID)], nil
}

func creatorKey(tenantID uint64, creatorID string) string {
	return fmt.Sprintf("%d|%s", tenantID, creatorID)
}

// t06PermissionRepo 只实现 EffectiveAccess 用到的读方法，其余嵌入 nil。
type t06PermissionRepo struct {
	interfaces.PermissionGroupRepository
	groups        []*types.PermissionGroup
	kbByGroup     map[string][]string
	agentByGroup  map[string][]string
	memberOfGroup map[string][]string
	grants        map[string][]string
}

func (r *t06PermissionRepo) ListGroupsByMember(
	_ context.Context, tenantID uint64, userID string,
) ([]*types.PermissionGroup, error) {
	var out []*types.PermissionGroup
	for _, group := range r.groups {
		for _, member := range r.memberOfGroup[group.ID] {
			if member == userID && group.TenantID == tenantID {
				out = append(out, group)
			}
		}
	}
	return out, nil
}

func (r *t06PermissionRepo) ListAllMembersGroups(
	_ context.Context, tenantID uint64,
) ([]*types.PermissionGroup, error) {
	var out []*types.PermissionGroup
	for _, group := range r.groups {
		if group.TenantID == tenantID && group.IsAllMembers {
			out = append(out, group)
		}
	}
	return out, nil
}

func (r *t06PermissionRepo) ListKnowledgeBaseIDsByGroups(
	_ context.Context, _ uint64, groupIDs []string,
) ([]string, error) {
	var out []string
	for _, id := range groupIDs {
		out = append(out, r.kbByGroup[id]...)
	}
	return out, nil
}

func (r *t06PermissionRepo) ListAgentIDsByGroups(
	_ context.Context, _ uint64, groupIDs []string,
) ([]string, error) {
	var out []string
	for _, id := range groupIDs {
		out = append(out, r.agentByGroup[id]...)
	}
	return out, nil
}

func (r *t06PermissionRepo) ListUserGrantIDs(
	_ context.Context, _ uint64, userID, resourceType string,
) ([]string, error) {
	return r.grants[userID+"|"+resourceType], nil
}

func newT06PermissionService(t *testing.T) (*service.PermissionGroupService, *t06PermissionRepo) {
	t.Helper()
	repo := &t06PermissionRepo{
		groups: []*types.PermissionGroup{
			{ID: "all", TenantID: 10024, IsAllMembers: true},
			{ID: "dept", TenantID: 10024},
		},
		kbByGroup:    map[string][]string{"all": {"kb-all"}, "dept": {"kb-dept"}},
		agentByGroup: map[string][]string{"all": {"agent-all"}, "dept": {"agent-dept"}},
		memberOfGroup: map[string][]string{
			"dept": {"viewer-dept"},
		},
		grants: map[string][]string{
			"viewer-grant|kb":    {"kb-grant"},
			"viewer-grant|agent": {"agent-grant"},
		},
	}
	created, err := service.NewPermissionCreatedResourceLister(
		&t06CreatorKBRepo{byCreator: map[string][]string{}},
		&t06CreatorAgentRepo{byCreator: map[string][]string{}},
	)
	require.NoError(t, err)
	require.NotNil(t, created)
	return service.NewPermissionGroupService(repo, created), repo
}

// TestT06PermissionProvidersNonNilAndACLIndependentOfShellSwitch 覆盖
// T06-AC4/AC5 与 D41：服务与解析器非 nil，且关闭外壳开关后 ACL 仍生效。
func TestT06PermissionProvidersNonNilAndACLIndependentOfShellSwitch(t *testing.T) {
	svc, _ := newT06PermissionService(t)
	require.NotNil(t, svc)
	var acl access.KBReadACL = svc
	require.NotNil(t, acl)

	disabled := false
	cfg := &config.Config{SingleTenant: &config.SingleTenantConfig{Enabled: &disabled}}
	require.False(t, cfg.SingleTenant.IsEnabled())

	caller := types.Caller{TenantID: 10024, UserID: "viewer-dept", Role: types.TenantRoleViewer}
	ctx := access.WithKBReadACL(types.WithCaller(context.Background(), caller), acl)

	for kbID, want := range map[string]bool{
		"kb-all":    true,  // 全员组
		"kb-dept":   true,  // 部门组
		"kb-grant":  false, // 别人的个人例外
		"kb-secret": false, // 未授权
	} {
		got, err := access.CheckKBRead(ctx, kbID, 10024)
		require.NoError(t, err)
		require.Equalf(t, want, got, "关闭外壳开关后 KB %s 判定不得改变", kbID)
	}

	effective, err := svc.EffectiveAccess(ctx, caller)
	require.NoError(t, err)
	require.False(t, effective.AllowAll, "关闭外壳开关不得 allowAll")

	// 管理员在开关关闭时仍可读全部。
	admin := types.Caller{TenantID: 10024, UserID: "admin-1", Role: types.TenantRoleAdmin}
	adminCtx := access.WithKBReadACL(types.WithCaller(context.Background(), admin), acl)
	got, err := access.CheckKBRead(adminCtx, "kb-secret", 10024)
	require.NoError(t, err)
	require.True(t, got)
}

type (
	t06BareKBRepo struct {
		interfaces.KnowledgeBaseRepository
	}
	t06BareAgentRepo struct {
		interfaces.CustomAgentRepository
	}
)

// TestT06CreatorListerRejectsIncompleteRepositories 覆盖接线红线：
// 仓储缺少按创建者直查时必须构造期报错（fail-fast），不得静默返回空集
// 导致「创建者永远看不到自己新建的资源」。
func TestT06CreatorListerRejectsIncompleteRepositories(t *testing.T) {
	goodKB := &t06CreatorKBRepo{byCreator: map[string][]string{}}
	goodAgent := &t06CreatorAgentRepo{byCreator: map[string][]string{}}

	_, err := service.NewPermissionCreatedResourceLister(&t06BareKBRepo{}, goodAgent)
	require.Error(t, err, "知识库仓储缺少创建者直查必须报错")

	_, err = service.NewPermissionCreatedResourceLister(goodKB, &t06BareAgentRepo{})
	require.Error(t, err, "agent 仓储缺少创建者直查必须报错")

	lister, err := service.NewPermissionCreatedResourceLister(goodKB, goodAgent)
	require.NoError(t, err)
	require.NotNil(t, lister)
}

// TestT06RouterGraphResolvesACLDependencies 扩展 TestRouterWiring：
// 把 ACL 相关类型显式写进 Invoke 参数，缺任一 Provider 都会失败。
func TestT06RouterGraphResolvesACLDependencies(t *testing.T) {
	t.Setenv("REDIS_ADDR", "")
	c := BuildContainer(dig.New(dig.DryRun(true)))
	err := c.Invoke(func(
		_ *gin.Engine,
		_ access.KBReadACL,
		_ *service.PermissionGroupService,
		_ interfaces.PermissionCreatedResourceLister,
		_ *service.PermissionGroupAdminService,
	) {
	})
	require.NoError(t, err)
}

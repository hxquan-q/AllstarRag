package access

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// 本文件是 T03 红阶段契约（AC-10/12/13/26/29/32，D19/D41/D44）。
// 约定：
//   - access.KBReadACL 由 context 携带：WithKBReadACL(ctx, acl)。
//   - 解析器缺失或报错一律 fail-closed（ErrKBACLUnavailable / 原错误）。
//   - 显式 KB grant（ResolveKB / 共享 agent / 写任务）优先于租户内隐式读权限；
//     ACL 只约束「同租户 + Viewer 读」这条隐式短路径。
//   - access 包不得依赖 service，也不得读取 single_tenant 开关。

const aclTestTenant = uint64(10024)

type stubKBReadACL struct {
	access types.EffectiveAccess
	err    error
	calls  int
}

func (s *stubKBReadACL) EffectiveAccess(context.Context, types.Caller) (types.EffectiveAccess, error) {
	s.calls++
	if s.err != nil {
		return types.EffectiveAccess{}, s.err
	}
	return s.access, nil
}

type allowAllTestACL struct{}

func (allowAllTestACL) EffectiveAccess(context.Context, types.Caller) (types.EffectiveAccess, error) {
	return types.EffectiveAccess{AllowAll: true}, nil
}

type denyAllTestACL struct{}

func (denyAllTestACL) EffectiveAccess(context.Context, types.Caller) (types.EffectiveAccess, error) {
	return types.EffectiveAccess{}, nil
}

func aclCallerContext(userID string, role types.TenantRole) context.Context {
	return types.WithCaller(context.Background(), types.Caller{
		TenantID: aclTestTenant,
		UserID:   userID,
		Role:     role,
	})
}

func aclViewerContext(userID string) context.Context {
	return aclCallerContext(userID, types.TenantRoleViewer)
}

func aclSystemAdminContext(userID string) context.Context {
	return context.WithValue(aclViewerContext(userID), types.SystemAdminContextKey, true)
}

// TestCheckKBReadFailsClosedWithoutResolver 覆盖 AC-29/D41：
// 未注入解析器时一律拒绝并报错，连 admin/owner/系统管理员也不例外（绝无默认 allowAll）。
func TestCheckKBReadFailsClosedWithoutResolver(t *testing.T) {
	for _, tc := range []struct {
		name string
		ctx  context.Context
	}{
		{"viewer", aclViewerContext("viewer-1")},
		{"admin", aclCallerContext("admin-1", types.TenantRoleAdmin)},
		{"owner", aclCallerContext("owner-1", types.TenantRoleOwner)},
		{"system admin", aclSystemAdminContext("sys-1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			allowed, err := CheckKBRead(tc.ctx, "kb-1", aclTestTenant)
			require.False(t, allowed, "缺失解析器必须拒绝")
			require.ErrorIs(t, err, ErrKBACLUnavailable)
		})
	}
}

// TestCheckKBReadHonorsEffectiveAccess 覆盖 AC-10/AC-24：
// 只有有效集合命中的 KB 可读；未授权 KB 返回 false 且不报错。
func TestCheckKBReadHonorsEffectiveAccess(t *testing.T) {
	acl := &stubKBReadACL{access: types.EffectiveAccess{KBIDs: map[string]struct{}{"kb-ok": {}}}}
	ctx := WithKBReadACL(aclViewerContext("viewer-1"), acl)

	allowed, err := CheckKBRead(ctx, "kb-ok", aclTestTenant)
	require.NoError(t, err)
	require.True(t, allowed)

	allowed, err = CheckKBRead(ctx, "kb-denied", aclTestTenant)
	require.NoError(t, err)
	require.False(t, allowed)

	allowed, err = CheckKBRead(ctx, "", aclTestTenant)
	require.NoError(t, err)
	require.False(t, allowed, "空 KB ID 必须拒绝")
}

// TestCheckKBReadAllowAllForAdminAndOwner 覆盖 D19/AC-12：
// 有效集合 AllowAll（admin/owner/系统管理员）时可读任意同租户 KB。
func TestCheckKBReadAllowAllForAdminAndOwner(t *testing.T) {
	ctx := WithKBReadACL(aclCallerContext("admin-1", types.TenantRoleAdmin), allowAllTestACL{})
	allowed, err := CheckKBRead(ctx, "kb-anything", aclTestTenant)
	require.NoError(t, err)
	require.True(t, allowed)
}

// TestCheckKBReadResolverErrorFailsClosed 覆盖 AC-29：
// 解析器报错时拒绝，并把原因向上传递（调用方据此返回 500，而不是放行）。
func TestCheckKBReadResolverErrorFailsClosed(t *testing.T) {
	resolverErr := errors.New("permission db down")
	ctx := WithKBReadACL(aclViewerContext("viewer-1"), &stubKBReadACL{err: resolverErr})

	allowed, err := CheckKBRead(ctx, "kb-1", aclTestTenant)
	require.False(t, allowed)
	require.ErrorIs(t, err, resolverErr)
}

// TestCheckKBReadDoesNotResolveForeignTenant 说明 ACL 是租户内规则：
// 跨租户读权限仍由 share/agent 解析，ACL 直接拒绝且不触发解析器。
func TestCheckKBReadDoesNotResolveForeignTenant(t *testing.T) {
	acl := &stubKBReadACL{access: types.EffectiveAccess{AllowAll: true}}
	ctx := WithKBReadACL(aclViewerContext("viewer-1"), acl)

	allowed, err := CheckKBRead(ctx, "kb-foreign", aclTestTenant+1)
	require.NoError(t, err)
	require.False(t, allowed)
	require.Zero(t, acl.calls, "跨租户查询不应调用租户内 ACL 解析器")
}

// TestKBPermissionsCheckUsesACLForSameTenantViewer 覆盖 AC-10：
// 同租户 Viewer 的隐式读权限改由 ACL 决定。
func TestKBPermissionsCheckUsesACLForSameTenantViewer(t *testing.T) {
	acl := &stubKBReadACL{access: types.EffectiveAccess{KBIDs: map[string]struct{}{"kb-ok": {}}}}
	ctx := WithKBReadACL(aclViewerContext("viewer-1"), acl)

	ok, err := NewKBPermissions(ctx, nil).Check("kb-ok", aclTestTenant, types.OrgRoleViewer)
	require.NoError(t, err)
	require.True(t, ok)

	ok, err = NewKBPermissions(ctx, nil).Check("kb-denied", aclTestTenant, types.OrgRoleViewer)
	require.NoError(t, err)
	require.False(t, ok)
}

// TestKBPermissionsCheckSameTenantViewerRequiresACL 覆盖 AC-29：
// 同租户 Viewer 读即使走到 Check 也不能因缺解析器而放行。
func TestKBPermissionsCheckSameTenantViewerRequiresACL(t *testing.T) {
	ok, err := NewKBPermissions(aclViewerContext("viewer-1"), nil).
		Check("kb-1", aclTestTenant, types.OrgRoleViewer)
	require.False(t, ok)
	require.ErrorIs(t, err, ErrKBACLUnavailable)
}

// TestKBPermissionsExplicitGrantSurvivesWithoutACL 说明接线边界：
// ResolveKB/共享 agent/写任务产生的显式 grant 仍然有效；ACL 只替换隐式短路。
func TestKBPermissionsExplicitGrantSurvivesWithoutACL(t *testing.T) {
	kbs := []*types.KnowledgeBase{
		{ID: "kb-task", TenantID: aclTestTenant},
		{ID: "kb-other", TenantID: aclTestTenant},
	}

	ctx, err := WithKBTaskWrite(aclViewerContext("worker-1"), kbs[0], aclTestTenant)
	require.NoError(t, err)

	ok, err := NewKBPermissions(ctx, nil).Check(kbs[0].ID, aclTestTenant, types.OrgRoleViewer)
	require.NoError(t, err)
	require.True(t, ok, "显式任务 grant 不应被租户 ACL 否定")

	ok, err = NewKBPermissions(ctx, nil).Check(kbs[1].ID, aclTestTenant, types.OrgRoleViewer)
	require.False(t, ok)
	require.ErrorIs(t, err, ErrKBACLUnavailable, "没有 grant 的 KB 仍需 ACL，缺失即拒绝")
}

// TestFilterReadableKBs 覆盖 AC-10：列表只保留有效集合内的同租户 KB，并保持顺序。
func TestFilterReadableKBs(t *testing.T) {
	acl := &stubKBReadACL{access: types.EffectiveAccess{
		KBIDs: map[string]struct{}{"kb-a": {}, "kb-c": {}},
	}}
	ctx := WithKBReadACL(aclViewerContext("viewer-1"), acl)
	kbs := []*types.KnowledgeBase{
		{ID: "kb-a", TenantID: aclTestTenant},
		{ID: "kb-b", TenantID: aclTestTenant},
		{ID: "kb-c", TenantID: aclTestTenant},
		{ID: "kb-foreign", TenantID: aclTestTenant + 1},
	}

	visible, err := FilterReadableKBs(ctx, kbs)
	require.NoError(t, err)
	require.Len(t, visible, 2)
	require.Equal(t, "kb-a", visible[0].ID)
	require.Equal(t, "kb-c", visible[1].ID)
	require.Equal(t, 1, acl.calls, "一次列表过滤只解析一次有效集合")
}

// TestFilterReadableKBsFailsClosed 覆盖 AC-29：解析器缺失/报错时列表必须拒绝，
// 绝不能回退为“返回全部”。
func TestFilterReadableKBsFailsClosed(t *testing.T) {
	kbs := []*types.KnowledgeBase{{ID: "kb-1", TenantID: aclTestTenant}}

	visible, err := FilterReadableKBs(aclViewerContext("viewer-1"), kbs)
	require.Nil(t, visible)
	require.ErrorIs(t, err, ErrKBACLUnavailable)

	resolverErr := errors.New("permission db down")
	ctx := WithKBReadACL(aclViewerContext("viewer-1"), &stubKBReadACL{err: resolverErr})
	visible, err = FilterReadableKBs(ctx, kbs)
	require.Nil(t, visible)
	require.ErrorIs(t, err, resolverErr)
}

// TestFilterReadableKBsEmptyInputNeedsNoResolver 说明空列表无需解析器（与 AuthorizeKBAccess 一致）。
func TestFilterReadableKBsEmptyInputNeedsNoResolver(t *testing.T) {
	visible, err := FilterReadableKBs(aclViewerContext("viewer-1"), nil)
	require.NoError(t, err)
	require.Empty(t, visible)
}

// TestKBACLResolvedOncePerRequestCaller 覆盖 02-plan §4 的请求内记忆化：
// 同一 caller 的 Check 与 Filter 共享一次解析结果。
func TestKBACLResolvedOncePerRequestCaller(t *testing.T) {
	acl := &stubKBReadACL{access: types.EffectiveAccess{KBIDs: map[string]struct{}{"kb-1": {}}}}
	ctx := WithKBReadACL(aclViewerContext("viewer-1"), acl)

	_, err := CheckKBRead(ctx, "kb-1", aclTestTenant)
	require.NoError(t, err)
	_, err = FilterReadableKBs(ctx, []*types.KnowledgeBase{
		{ID: "kb-1", TenantID: aclTestTenant},
		{ID: "kb-2", TenantID: aclTestTenant},
	})
	require.NoError(t, err)
	require.Equal(t, 1, acl.calls, "同请求同 caller 应复用有效集合")
}

// TestResolveKBViewerReadUsesACL 覆盖 AC-10：详情读取未授权返回 ErrForbidden，
// 授权则沿用原 admin 投影（写权限仍由权限校验单独把关）。
func TestResolveKBViewerReadUsesACL(t *testing.T) {
	acl := &stubKBReadACL{access: types.EffectiveAccess{KBIDs: map[string]struct{}{"kb-ok": {}}}}
	ctx := WithKBReadACL(aclViewerContext("viewer-1"), acl)
	request := KBRequest{Caller: types.CallerFromContext(ctx)}

	allowed, err := ResolveKB(ctx, request, &types.KnowledgeBase{ID: "kb-ok", TenantID: aclTestTenant},
		types.OrgRoleViewer, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, allowed)
	require.Equal(t, types.OrgRoleAdmin, allowed.Permission)

	denied, err := ResolveKB(ctx, request, &types.KnowledgeBase{ID: "kb-denied", TenantID: aclTestTenant},
		types.OrgRoleViewer, nil, nil)
	require.ErrorIs(t, err, ErrForbidden)
	require.Nil(t, denied)
}

// TestResolveKBViewerReadWithoutResolverFailsClosed 覆盖 AC-29：
// 缺解析器时详情读取失败（handler 可映射 500/403），不得放行。
func TestResolveKBViewerReadWithoutResolverFailsClosed(t *testing.T) {
	ctx := aclViewerContext("viewer-1")
	request := KBRequest{Caller: types.CallerFromContext(ctx)}

	allowed, err := ResolveKB(ctx, request, &types.KnowledgeBase{ID: "kb-1", TenantID: aclTestTenant},
		types.OrgRoleViewer, nil, nil)
	require.ErrorIs(t, err, ErrKBACLUnavailable)
	require.Nil(t, allowed)
}

// TestResolveKBWritePathUnaffectedByACL 覆盖 02-plan「写路径不动」：
// 同租户 Editor 写解析不查询 ACL。
func TestResolveKBWritePathUnaffectedByACL(t *testing.T) {
	ctx := aclViewerContext("viewer-1")
	request := KBRequest{Caller: types.CallerFromContext(ctx)}

	write, err := ResolveKB(ctx, request, &types.KnowledgeBase{ID: "kb-1", TenantID: aclTestTenant},
		types.OrgRoleEditor, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, write)
}

// TestAuthorizeKBAccessRejectsUnauthorizedKB 覆盖 AC-10「多 KB 检索授权拒绝」。
func TestAuthorizeKBAccessRejectsUnauthorizedKB(t *testing.T) {
	acl := &stubKBReadACL{access: types.EffectiveAccess{KBIDs: map[string]struct{}{"kb-ok": {}}}}
	ctx := WithKBReadACL(aclViewerContext("viewer-1"), acl)
	kbs := []*types.KnowledgeBase{
		{ID: "kb-ok", TenantID: aclTestTenant},
		{ID: "kb-denied", TenantID: aclTestTenant},
	}

	require.Error(t, AuthorizeKBAccess(ctx, nil, kbs), "混合未授权 KB 必须整体拒绝")

	require.NoError(t, AuthorizeKBAccess(ctx, nil, kbs[:1]), "全部授权时放行")
}

// TestAuthorizeKBAccessWithoutResolverFailsClosed 覆盖 AC-29：
// 解析器缺失时检索授权失败，不因缺少 share 而放行。
func TestAuthorizeKBAccessWithoutResolverFailsClosed(t *testing.T) {
	ctx := aclViewerContext("viewer-1")
	kbs := []*types.KnowledgeBase{{ID: "kb-1", TenantID: aclTestTenant}}

	require.Error(t, AuthorizeKBAccess(ctx, nil, kbs))
}

// TestKBACLDeniesRegardlessOfShellSwitchContext 覆盖 D41/AC-26 的行为面：
// 任何外壳开关值都不改变 ACL 判定。
func TestKBACLDeniesRegardlessOfShellSwitchContext(t *testing.T) {
	type shellSwitchKey struct{}
	for _, enabled := range []bool{true, false} {
		base := context.WithValue(aclViewerContext("viewer-1"), shellSwitchKey{}, enabled)
		ctx := WithKBReadACL(base, denyAllTestACL{})
		allowed, err := CheckKBRead(ctx, "kb-1", aclTestTenant)
		require.NoError(t, err)
		require.False(t, allowed, "开关值不得影响 ACL 判定")
	}
}

// TestKBACLSourceHasNoShellSwitchOrAllowAllDefault 覆盖 D41/AC-26/AC-29 的源码面：
// access 的 ACL 代码不读 single_tenant，也不存在默认 allowAll 实现。
func TestKBACLSourceHasNoShellSwitchOrAllowAllDefault(t *testing.T) {
	files := []string{"kb_acl.go", "context.go", "knowledgebase.go", "kb_search.go"}
	for _, name := range files {
		content, err := os.ReadFile(name)
		require.NoErrorf(t, err, "ACL 相关源文件必须存在：%s", name)
		lowered := strings.ToLower(string(content))
		// 只盯“真的去读开关/配置”的写法，注释里提到 single_tenant 不算违规。
		for _, banned := range []string{"internal/config", "single_tenant.", "singletenant.", "isenabled()"} {
			require.NotContainsf(t, lowered, banned, "%s 不得读取外壳开关（D41）", name)
		}
		require.NotContainsf(t, lowered, "allowall: true", "%s 不得有默认全放行（AC-29）", name)
	}
}

// TestFilterReadableKBsKeepsSharedAgentCrossTenant 覆盖 REVIEW-FIX M1：
// 跨租户共享 agent 的显式 grant 必须保留源租户 KB（selected/all 两种选择模式），
// 没有 grant 的外租户 KB 仍剔除，同租户仍只按有效集合判定。
func TestFilterReadableKBsKeepsSharedAgentCrossTenant(t *testing.T) {
	const sourceTenant = uint64(8)

	cases := []struct {
		name   string
		config types.CustomAgentConfig
		want   []string
	}{
		{
			name: "selected mode keeps only selected source KB",
			config: types.CustomAgentConfig{
				KBSelectionMode: "selected",
				KnowledgeBases:  []string{"kb-shared"},
			},
			want: []string{"kb-same", "kb-shared"},
		},
		{
			name: "all mode keeps every source tenant KB",
			config: types.CustomAgentConfig{
				KBSelectionMode: "all",
			},
			want: []string{"kb-same", "kb-shared", "kb-foreign-unselected"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			acl := &stubKBReadACL{access: types.EffectiveAccess{
				KBIDs: map[string]struct{}{"kb-same": {}},
			}}
			agent := &types.CustomAgent{
				ID:       "agent-b",
				TenantID: sourceTenant,
				Config:   tc.config,
			}
			ctx := WithSharedAgent(WithKBReadACL(aclViewerContext("viewer-1"), acl), agent)

			kbs := []*types.KnowledgeBase{
				{ID: "kb-same", TenantID: aclTestTenant},
				{ID: "kb-same-denied", TenantID: aclTestTenant},
				{ID: "kb-shared", TenantID: sourceTenant},
				{ID: "kb-foreign-unselected", TenantID: sourceTenant},
				{ID: "kb-other-tenant", TenantID: aclTestTenant + 1},
			}

			visible, err := FilterReadableKBs(ctx, kbs)
			require.NoError(t, err)

			got := make([]string, 0, len(visible))
			for _, kb := range visible {
				got = append(got, kb.ID)
			}
			require.Equal(t, tc.want, got)
		})
	}
}

// TestFilterReadableKBsCrossTenantWithoutGrantDropped 是 M1 的反面守卫：
// 只带同租户 ACL、没有任何共享 agent 时，外租户 KB 一律剔除。
func TestFilterReadableKBsCrossTenantWithoutGrantDropped(t *testing.T) {
	acl := &stubKBReadACL{access: types.EffectiveAccess{
		KBIDs: map[string]struct{}{"kb-same": {}},
	}}
	ctx := WithKBReadACL(aclViewerContext("viewer-1"), acl)
	kbs := []*types.KnowledgeBase{
		{ID: "kb-same", TenantID: aclTestTenant},
		{ID: "kb-foreign", TenantID: 8},
	}

	visible, err := FilterReadableKBs(ctx, kbs)
	require.NoError(t, err)
	require.Len(t, visible, 1)
	require.Equal(t, "kb-same", visible[0].ID)
}

// flakyOnceACL 第一次解析失败，第二次成功，用于验证 holder 不缓存错误。
type flakyOnceACL struct {
	calls int
}

func (f *flakyOnceACL) EffectiveAccess(
	context.Context, types.Caller,
) (types.EffectiveAccess, error) {
	f.calls++
	if f.calls == 1 {
		return types.EffectiveAccess{}, errors.New("transient permission store error")
	}
	return types.EffectiveAccess{KBIDs: map[string]struct{}{"kb-1": {}}}, nil
}

// TestKBACLHolderDoesNotCacheErrors 覆盖 REVIEW-FIX L4：
// 解析失败不得落缓存；同一请求内重试必须重新解析并允许成功。
func TestKBACLHolderDoesNotCacheErrors(t *testing.T) {
	acl := &flakyOnceACL{}
	ctx := WithKBReadACL(aclViewerContext("viewer-1"), acl)

	allowed, err := CheckKBRead(ctx, "kb-1", aclTestTenant)
	require.Error(t, err)
	require.False(t, allowed)

	allowed, err = CheckKBRead(ctx, "kb-1", aclTestTenant)
	require.NoError(t, err)
	require.True(t, allowed)
	require.Equal(t, 2, acl.calls, "失败后必须重新解析，而不是命中旧错误")
}

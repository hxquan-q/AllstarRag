package service

// P2 fix_round 12 CP3 修复红阶段（R12-R5 / A3）。
//
// 来源：06-review-fixes.md「P2 R12-R5」A3；REVIEW-ALLSTARRAG-FULL-FEATURE
// 业务 M2。当前 EffectiveAccess 对任何租户都按有效集合计算，使 10001 /
// 10022 等非默认空间在缺全员组时 viewer 看不到本空间 KB / agent；用户
// 裁决收窄到 single_tenant.default_tenant_id（10024），其它租户恢复 P2
// 前读行为（allow-all），且 D41/AC-26 要求 10024 与外壳开关解耦恒按 ACL。
//
// 本用例通过可选的 WithSingleTenantService setter（反射接线）注入默认空间：
// 实现未接线时保持当前行为，预期红。断言只看 EffectiveAccess 的行为契约，
// 不绑定修复落在 service 还是 middleware 之外的具体内部结构。

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

const r12r5OtherTenant = uint64(10001)

func r12r5Viewer(tenantID uint64) types.Caller {
	return types.Caller{TenantID: tenantID, UserID: "r12-r5-viewer", Role: types.TenantRoleViewer}
}

func r12r5ACLService(t *testing.T, enabled bool) *PermissionGroupService {
	t.Helper()
	svc := newTestPermissionGroupService(newFakePermissionGroupRepo(), &fakeCreatedResourceLister{})
	// 实现可能选择「保持构造签名 + 可选 setter」；没有该能力时 no-op（红灯）。
	p2R2WireSingleTenant(svc, t08Shell{enabled: enabled})
	return svc
}

// A3-1（预期红）：非默认租户恢复 P2 前读行为——缺全员组也不应为空。
func TestP2R12R5A3NonDefaultTenantKeepsPreP2ReadAccess(t *testing.T) {
	svc := r12r5ACLService(t, true)
	caller := r12r5Viewer(r12r5OtherTenant)

	effective, err := svc.EffectiveAccess(viewerContext(caller), caller)
	require.NoError(t, err)
	require.True(t, effective.AllowAll,
		"非默认租户（10001）应恢复 P2 前读行为（allow-all），实际 AllowAll=%v KBIDs=%v",
		effective.AllowAll, effective.KBIDs)
	require.True(t, effective.AllowsKB("kb-any"),
		"非默认租户 viewer 缺全员组时不得因 ACL 返回空列表")
}

// A3 守卫（预期绿）：默认空间 10024 继续按有效集合拒绝未授权。
func TestP2R12R5A3DefaultTenantStillUsesEffectiveSet(t *testing.T) {
	svc := r12r5ACLService(t, true)
	caller := r12r5Viewer(10024)

	effective, err := svc.EffectiveAccess(viewerContext(caller), caller)
	require.NoError(t, err)
	require.False(t, effective.AllowAll,
		"默认空间 10024 必须继续按有效集合判定，不能 allow-all")
	require.False(t, effective.AllowsKB("kb-unauthorized"))
}

// A3 守卫（预期绿）：外壳关闭时默认空间 10024 仍按 ACL（D41/AC-26）。
func TestP2R12R5A3DefaultTenantACLWhenShellDisabled(t *testing.T) {
	svc := r12r5ACLService(t, false)
	caller := r12r5Viewer(10024)

	effective, err := svc.EffectiveAccess(viewerContext(caller), caller)
	require.NoError(t, err)
	require.False(t, effective.AllowAll,
		"关闭单租户外壳不得让默认空间恢复 allow-all")
	require.False(t, effective.AllowsKB("kb-unauthorized"))
}

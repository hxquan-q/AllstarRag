package service

// P2 fix_round 12 R12-R6 红阶段（R6-4）。
//
// 来源：06-review-fixes.md「P2 R12-R6」R6-4；用户 2026-12-08 决策「修」。
// A3 收窄到 default_tenant_id 时用了 `caller.TenantID != defaultTenantID`
// 直接放宽；caller.TenantID==0（未认证/受限会话）会因 0 != 10024 被
// allow-all，等于对无租户主体全量放行。R6-4 要求 tenant=0 不进入放宽。
//
// 红阶段预期：当前 tenant=0 返回 AllowAll=true → RED；正常租户守卫绿。

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func r6EffectiveAccess(t *testing.T, tenantID uint64) (types.EffectiveAccess, error) {
	t.Helper()
	svc := r12r5ACLService(t, true)
	caller := r12r5Viewer(tenantID)
	return svc.EffectiveAccess(viewerContext(caller), caller)
}

// R6-4（预期红）：caller.TenantID==0 不得返回 AllowAll。
func TestP2R12R6EffectiveAccessTenantZeroNotAllowAll(t *testing.T) {
	effective, err := r6EffectiveAccess(t, 0)

	require.False(t, effective.AllowAll,
		"tenant=0 是无租户主体，绝不能因 0 != defaultTenantID 而 allow-all；实际=%+v err=%v",
		effective, err)
	if err == nil {
		require.False(t, effective.AllowsKB("kb-any"),
			"tenant=0 不得通过有效集合读到任意 KB")
	}
}

// R6-4 守卫（预期绿）：非默认租户仍恢复 P2 前读行为（R5 口径）。
func TestP2R12R6EffectiveAccessOtherTenantStillAllowAll(t *testing.T) {
	effective, err := r6EffectiveAccess(t, r12r5OtherTenant)
	require.NoError(t, err)
	require.True(t, effective.AllowAll,
		"非默认租户 10001 仍应恢复 P2 前读行为（allow-all）")
}

// R6-4 守卫（预期绿）：默认空间仍按有效集合拒绝未授权。
func TestP2R12R6EffectiveAccessDefaultTenantStillEffectiveSet(t *testing.T) {
	effective, err := r6EffectiveAccess(t, 10024)
	require.NoError(t, err)
	require.False(t, effective.AllowAll, "默认空间 10024 仍按有效集合判定")
	require.False(t, effective.AllowsKB("kb-unauthorized"))
}

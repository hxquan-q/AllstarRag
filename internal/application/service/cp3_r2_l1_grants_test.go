package service

// CP3 修复第 2 轮红阶段 R2-L1（独立审查 R1）：
// 只撤销部分个人例外（新集合非空、全部是移除）时，用户已删除也允许成功；
// 只有「新增 grant」才校验用户存在性。
//
// 基线：len(cleanGrants) > 0 就校验用户存在性，部分撤权被误挡。

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func cp3R2ExistingGrants() []types.PermissionGrantRef {
	return []types.PermissionGrantRef{
		{ResourceType: types.PermissionResourceKB, ResourceID: "kb-ok"},
		{ResourceType: types.PermissionResourceKB, ResourceID: "kb-gone"},
	}
}

func TestCP3R2L1PartialRevokeSkipsUserExistence(t *testing.T) {
	svc, repo, _ := newAdminServiceWithGroup(t)
	ctx := adminTestContext("sysadmin-1")
	repo.missingUsers["u-deleted"] = struct{}{}
	repo.grants[repo.grantKey(adminTestTenantID, "u-deleted")] =
		toSet([]string{"kb:kb-ok", "kb:kb-gone"})

	// 新集合只保留 kb-ok，移除 kb-gone；用户已删除也不得阻塞撤权。
	grants, err := svc.ReplaceUserGrants(ctx, adminTestTenantID, "u-deleted",
		[]types.PermissionGrantRef{
			{ResourceType: types.PermissionResourceKB, ResourceID: "kb-ok"},
		})
	require.NoError(t, err, "部分撤权（集合非空但无新增）不得校验用户存在性")
	assert.ElementsMatch(t, []types.PermissionGrantRef{
		{ResourceType: types.PermissionResourceKB, ResourceID: "kb-ok"},
	}, grants)
}

func TestCP3R2L1UnchangedGrantsSkipUserExistence(t *testing.T) {
	svc, repo, _ := newAdminServiceWithGroup(t)
	ctx := adminTestContext("sysadmin-1")
	repo.missingUsers["u-deleted"] = struct{}{}
	repo.grants[repo.grantKey(adminTestTenantID, "u-deleted")] =
		toSet([]string{"kb:kb-ok", "kb:kb-gone"})

	// 幂等回写同一集合（无新增）同样不应校验用户存在性。
	grants, err := svc.ReplaceUserGrants(ctx, adminTestTenantID, "u-deleted",
		cp3R2ExistingGrants())
	require.NoError(t, err, "无新增 grant 的覆盖不得校验用户存在性")
	assert.ElementsMatch(t, cp3R2ExistingGrants(), grants)
}

// 防过拦：真正新增 grant 时仍必须校验用户存在性。
func TestCP3R2L1AddedGrantStillRequiresExistingUser(t *testing.T) {
	svc, repo, _ := newAdminServiceWithGroup(t)
	ctx := adminTestContext("sysadmin-1")
	repo.missingUsers["u-deleted"] = struct{}{}
	repo.grants[repo.grantKey(adminTestTenantID, "u-deleted")] =
		toSet([]string{"kb:kb-ok"})

	_, err := svc.ReplaceUserGrants(ctx, adminTestTenantID, "u-deleted",
		[]types.PermissionGrantRef{
			{ResourceType: types.PermissionResourceKB, ResourceID: "kb-ok"},
			{ResourceType: types.PermissionResourceKB, ResourceID: "kb-new"},
		})
	require.ErrorIs(t, err, ErrAdminPermissionGroupInvalid,
		"新增 grant 时用户已删除仍必须拒绝")
}

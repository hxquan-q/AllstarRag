// Package singletenant 提供单租户 P4 数据迁移工具的骨架：
// 步骤标记、dry-run、preflight、快照校验与 verify。
//
// 本包只包含骨架与只读检查；T15–T18 的真实业务迁移以步骤形式注册在这里。
package singletenant

import "fmt"

// 受保护的空间 id：任何删除路径都必须拒绝这两个空间（AC-20 / 计划 §8.3）。
const (
	// ProtectedTenantIDPlatform 是平台资源空间，保留且前端不展示。
	ProtectedTenantIDPlatform uint64 = 10000
	// ProtectedTenantIDMain 是唯一的业务空间（合并目标）。
	ProtectedTenantIDMain uint64 = 10024
)

// ProtectedTenantIDs 是所有删除路径的硬保护清单。
var ProtectedTenantIDs = []uint64{ProtectedTenantIDPlatform, ProtectedTenantIDMain}

// 默认的迁移源空间 id，可由命令行参数覆盖。
const (
	DefaultSourceModelTenantID uint64 = 10001
	DefaultSourceSpaceTenantID uint64 = 10022
)

// StepsTable 是迁移步骤标记表的名字（由 000140 / sqlite 000057 创建）。
const StepsTable = "single_tenant_migration_steps"

// 步骤状态。running 表示上次执行中途退出，下次运行按可重跑处理。
const (
	StepStatusRunning   = "running"
	StepStatusCompleted = "completed"
	StepStatusFailed    = "failed"
)

// IsProtectedTenant 判断空间是否受硬保护。
func IsProtectedTenant(tenantID uint64) bool {
	return tenantID == ProtectedTenantIDPlatform || tenantID == ProtectedTenantIDMain
}

// AssertNotProtected 对删除类步骤做硬保护检查；命中即返回错误。
func AssertNotProtected(tenantID uint64) error {
	if IsProtectedTenant(tenantID) {
		return fmt.Errorf("空间 %d 受硬保护，禁止删除（保护清单：10000/10024）", tenantID)
	}
	return nil
}

// ProtectedTenantList 返回用于 SQL IN 的受保护 id 列表副本。
func ProtectedTenantList() []uint64 {
	out := make([]uint64, len(ProtectedTenantIDs))
	copy(out, ProtectedTenantIDs)
	return out
}

package types

// MembershipWriteResult 描述一次成员行写入是否真的改了库（P2 fix_round 11 / A1）。
//
// RowsAffected 是「匹配到的行数」，把角色改成相同值也会返回 1，所以写入方必须
// 在 WHERE 里排除「已经是目标状态」的行；Changed 只在真的产生写入时为 true。
// 邀请接受的补偿只允许撤销本请求确认发生的写入，Changed=false 时一律 no-op，
// 避免回退并发管理员写入的角色或复活已移除的行。
//
// Before / After 是写前/写后的行镜像：After 只在 Changed=true 时给出，用于补偿
// 时的条件更新（行 ID + 角色 + 状态 + deleted_at 是否有效）。
type MembershipWriteResult struct {
	Changed bool
	Before  *TenantMember
	After   *TenantMember
}

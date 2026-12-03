package handler

// P2 R8c（E2）：邀请注册「入组提交点」的最终有效性复核。
//
// 建号与写 home 完成之后、写入成员关系之前，链接可能被撤销/过期（D6 窗口）。
// 这里在 AddMember 之前再读一次邀请行，校验：行 ID 与入口一致、仍为 pending、
// 未过期。失效时调用方删号并统一返回 410。
//
// 此处刻意不校验邀请角色是否可分配：本分支（forcedDefault）固定把新成员写成
// viewer，历史 owner 邀请也只进默认空间且为 viewer（用户已定 legacy 口径）；
// 非 forcedDefault 的路径由 AcceptByToken 校验角色可分配（入口与加锁复读后），
// LookupByToken 只查 token 有效/过期。

import (
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// invitationStillJoinable 判断入组提交点读到的邀请行是否仍可完成注册。
// current 为本次最终复核结果，original 为入口处读到的邀请行；两者行 ID
// 必须一致，防止 token 被替换为另一条邀请。
func invitationStillJoinable(
	current *types.TenantInvitation,
	original *types.TenantInvitation,
) bool {
	if current == nil || original == nil || current.ID != original.ID {
		return false
	}
	if current.Status != types.TenantInvitationStatusPending {
		return false
	}
	if current.IsExpired(time.Now()) {
		return false
	}
	return true
}

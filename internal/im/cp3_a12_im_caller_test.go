package im

// P1b CP3 修复轮 R1 增量红阶段（A12）：IM 身份必须携带机器 Caller。
//
// A10 的实现用「ctx 是否显式携带 types.Caller」判定可信调用者；IM 回调没有
// HTTP 认证中间件，withIMIdentity 只写 TenantID/UserID/TenantRole/Principal，
// 不写 Caller → IM 智能体 system prompt 里同租户 KB 名称/描述/文档元数据被整体
// 丢弃（review-logic-R1 A10 low finding）。修法：withIMIdentity 写入机器 Caller
// （D43：全员 viewer），本条用例在修复前必须为红。

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestCP3P1bA12IMIdentityCarriesMachineCaller(t *testing.T) {
	const tenantID uint64 = 42
	msg := &IncomingMessage{Platform: PlatformFeishu, UserID: "open-id-1"}
	channel := &IMChannel{ID: "channel-1", TenantID: tenantID}
	ctx := withIMIdentity(context.Background(), channel, msg)

	caller, ok := ctx.Value(types.CallerContextKey).(types.Caller)
	if !ok {
		t.Fatalf("IM identity context must carry an explicit types.Caller, got %#v",
			ctx.Value(types.CallerContextKey))
	}
	if caller.TenantID != tenantID {
		t.Fatalf("Caller.TenantID = %d, want %d", caller.TenantID, tenantID)
	}
	if caller.Role != types.TenantRoleViewer {
		t.Fatalf("Caller.Role = %v, want %v (D43: IM 机器主体按全员 viewer)",
			caller.Role, types.TenantRoleViewer)
	}
	if want := "system-42"; caller.UserID != want {
		t.Fatalf("Caller.UserID = %q, want %q", caller.UserID, want)
	}

	// 与 CallerFromContext 合成身份必须一致，避免两套身份口径分叉。
	if want := types.CallerFromContext(ctx); caller != want {
		t.Fatalf("explicit Caller = %#v, CallerFromContext = %#v, want identical",
			caller, want)
	}
}

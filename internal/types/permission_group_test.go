package types

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"
)

// T02 / AC-13 / §4.6 AC-32：零值 EffectiveAccess 必须 fail-closed。
// 除内置 agent 恒可见外，不得放行任何 KB / 自定义 agent。
func TestEffectiveAccessZeroValueFailsClosed(t *testing.T) {
	// 内置 agent 的唯一事实源是启动时从 config/builtin_agents.yaml 填好的注册表；
	// 裸单测进程不会经过 LoadConfig，这里显式加载（与 service 包既有用法一致）。
	require.NoError(t, LoadBuiltinAgentsConfig(filepath.Join("..", "..", "config")))

	var access EffectiveAccess

	if access.AllowAll {
		t.Fatal("零值 EffectiveAccess 不得 AllowAll")
	}
	if access.AllowsKB("kb-1") {
		t.Fatal("零值 EffectiveAccess 不得放行 KB")
	}
	if access.AllowsAgent("agent-1") {
		t.Fatal("零值 EffectiveAccess 不得放行自定义 agent")
	}
	if !access.AllowsAgent(BuiltinQuickAnswerID) {
		t.Fatal("内置 agent 必须恒可见")
	}
	if !access.IsEmpty() {
		t.Fatal("零值 EffectiveAccess 必须是空集")
	}
}

// T02 / AC-4/5：AllowAll 覆盖所有资源，但 IsEmpty 仍为 false。
func TestEffectiveAccessAllowAll(t *testing.T) {
	access := EffectiveAccess{AllowAll: true}

	if !access.AllowsKB("any-kb") {
		t.Fatal("AllowAll 必须放行任意 KB")
	}
	if !access.AllowsAgent("any-agent") {
		t.Fatal("AllowAll 必须放行任意 agent")
	}
	if access.IsEmpty() {
		t.Fatal("AllowAll 不是空集")
	}
}

// T02 / AC-3：集合成员判定只看 KBIDs / AgentIDs，不做前缀或角色猜测。
func TestEffectiveAccessSetMembership(t *testing.T) {
	access := EffectiveAccess{
		KBIDs:    map[string]struct{}{"kb-1": {}},
		AgentIDs: map[string]struct{}{"agent-1": {}},
	}

	if !access.AllowsKB("kb-1") {
		t.Fatal("已授权 KB 必须放行")
	}
	if access.AllowsKB("kb-2") {
		t.Fatal("未授权 KB 不得放行")
	}
	if !access.AllowsAgent("agent-1") {
		t.Fatal("已授权 agent 必须放行")
	}
	if access.AllowsAgent("agent-2") {
		t.Fatal("未授权 agent 不得放行")
	}
	if access.IsEmpty() {
		t.Fatal("非空集合 IsEmpty 应为 false")
	}
}

// T02 / AC-5 / M4：个人例外只有 allow。类型层不得出现 effect / deny 字段，
// 防止后续实现把 deny 写成 fail-open。
func TestPermissionUserGrantHasNoDenyEffect(t *testing.T) {
	typ := reflect.TypeOf(PermissionUserGrant{})

	fields := make(map[string]bool, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		fields[typ.Field(i).Name] = true
	}

	for _, forbidden := range []string{"Effect", "Deny", "Denied", "Action", "Allow"} {
		if fields[forbidden] {
			t.Fatalf("PermissionUserGrant 不得有 %q 字段：个人例外只支持 allow", forbidden)
		}
	}
	for _, required := range []string{"UserID", "TenantID", "ResourceType", "ResourceID"} {
		if !fields[required] {
			t.Fatalf("PermissionUserGrant 缺少字段 %q", required)
		}
	}
}

// T02 / AC-5：资源类型只允许 kb / agent（deny 不是资源类型，也不可能被写进例外表）。
func TestPermissionResourceTypeValidation(t *testing.T) {
	if !IsValidPermissionResourceType(PermissionResourceKB) {
		t.Fatal("kb 必须是合法资源类型")
	}
	if !IsValidPermissionResourceType(PermissionResourceAgent) {
		t.Fatal("agent 必须是合法资源类型")
	}
	for _, invalid := range []string{"", "deny", "KB", "agents", "knowledge_base"} {
		if IsValidPermissionResourceType(invalid) {
			t.Fatalf("%q 不得被当作合法资源类型", invalid)
		}
	}
}

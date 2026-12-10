package service

// P3 终态审查修复红阶段（dispatch=tester/P3-FINAL-FIX task=final_fix_red）。
//
// 来源：docs/devflow/single-tenant/REVIEW-ALLSTARRAG-P3-FINAL-2026-12-10-SUMMARY.md
// 与本轮用户裁决（M1、L1–L9、S1–S4 红先；OQ1 选 (b)）。本文件只写测试，
// 不改生产实现。
//
//   - OQ1b：部门组显示名在完整路径 ≤255 时保留完整路径；超长才取末段并
//     截断到 255；部门键始终完整（行为）。
//   - L1：提升 owner 时 UpdateRole 返回 ErrMembershipChanged（并发后到），
//     登录必须重读成员行按实际角色成功，不得上抛导致登录失败（行为）。
//   - L3：默认空间存在 suspended owner 占唯一索引、active owner 计数为 0 时，
//     系统管理员登录不得发出注定撞索引的 owner UPDATE（行为）。
//   - L2：无成员行、无 owner 的系统管理员以 owner 加入时，审计 actor 必须
//     为 system（或 details 标明 role=owner）（行为）。
//   - S1：single_tenant_flow.go 删除 activeOwnerCounter 窄接口与 !ok 回落，
//     defaultSpaceHasActiveOwner 不增加 memberService == nil 早退（静态）。
//   - S2：single_tenant_membership.go duplicate 分支拍平，先判 !isDuplicate
//     提前返回（静态）。
//
// 所有姓名 / open_id / user_id 均为占位数据。

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// 夹具：可注入 ErrMembershipChanged 的成员服务（L1 并发后到）
// ---------------------------------------------------------------------------

type p3FinalRoleChangedMembers struct {
	*t08MemberService

	mu              sync.Mutex
	updateRoleCalls int
}

func (m *p3FinalRoleChangedMembers) UpdateRole(
	_ context.Context, userID string, tenantID uint64, role types.TenantRole,
) error {
	if role != types.TenantRoleOwner {
		return m.t08MemberService.UpdateRole(context.Background(), userID, tenantID, role)
	}
	m.mu.Lock()
	m.updateRoleCalls++
	m.mu.Unlock()
	// 模拟并发后到的登录已经创建了 owner：条件更新影响 0 行，
	// 生产 UpdateRole 返回 ErrMembershipChanged。
	return ErrMembershipChanged
}

func (m *p3FinalRoleChangedMembers) ownerUpdateCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.updateRoleCalls
}

// p3FinalEnvWithMembers 用指定成员服务装配 t08 环境（保持 Login 全链路）。
func p3FinalEnvWithMembers(
	members interfaces.TenantMemberService, base *t08MemberService,
) *t08Env {
	env := &t08Env{
		users:   newYZJT03UserRepo(),
		members: base,
		tenants: newT08TenantService(t08DefaultTenant, t08PlatformTenant, t08OtherTenant),
		tokens:  &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}},
	}
	env.svc = NewUserService(
		&config.Config{Auth: &config.AuthConfig{}},
		env.users, env.tokens, env.tenants, members, nil,
	)
	env.svc.(interface {
		WithSingleTenantService(interfaces.SingleTenantService)
	}).WithSingleTenantService(t08Shell{enabled: true})
	return env
}

// ---------------------------------------------------------------------------
// OQ1b：部门组显示名保留短路径、超长取末段/截断
// ---------------------------------------------------------------------------

func TestP3FinalOQ1bDisplayNameKeepsFullShortPath(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "单级部门", in: "研发部", want: "研发部"},
		{name: "多级反斜杠路径", in: `华南区\销售部`, want: `华南区\销售部`},
		{name: "多级正斜杠路径", in: "华南区/销售部", want: "华南区/销售部"},
		{name: "首尾空白先 trim", in: `  华南区\销售部  `, want: `华南区\销售部`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, departmentGroupDisplayName(tc.in),
				"OQ1b：完整路径 ≤255 时必须保留完整路径，不能再取末段")
		})
	}
}

func TestP3FinalOQ1bDisplayNameLongPathTakesLastSegment(t *testing.T) {
	longPrefix := strings.Repeat("区域", 130) // 260 runes
	lastSegment := strings.Repeat("部", 20)
	department := longPrefix + `\` + lastSegment
	require.Greater(t, len([]rune(department)), departmentGroupNameMaxRunes)
	require.Equal(t, lastSegment, departmentGroupDisplayName(department),
		"OQ1b：完整路径超过 255 时只取末段，末段本身未超长不截断")
}

func TestP3FinalOQ1bDisplayNameLongSingleSegmentTruncates(t *testing.T) {
	department := strings.Repeat("长", 300)
	name := departmentGroupDisplayName(department)
	require.Equal(t, departmentGroupNameMaxRunes, len([]rune(name)),
		"OQ1b：无分隔符的超长路径截断到 255 rune")
	require.True(t, strings.HasPrefix(department, name),
		"OQ1b：截断必须保留原路径前缀")
}

// ---------------------------------------------------------------------------
// L1：并发后到的 ErrMembershipChanged 必须重读，不得让登录失败
// ---------------------------------------------------------------------------

func TestP3FinalL1PromotionMembershipChangedRereadsInsteadOfFailing(t *testing.T) {
	base := newT08MemberService()
	members := &p3FinalRoleChangedMembers{t08MemberService: base}
	env := p3FinalEnvWithMembers(members, base)
	user := env.seedUser(t, "p3-final-l1@example.com", p2ExtSystemAdmin)
	p3D56SeedMember(env, user.ID, types.TenantRoleAdmin, types.TenantMemberStatusActive)

	resp := p3D56Login(t, env, user)
	require.True(t, resp.Success,
		"L1：UpdateRole 返回 ErrMembershipChanged（并发后到）时必须重读成员行，不得让这次登录失败：%s", resp.Message)
	require.NotNil(t, resp.ActiveTenant, "L1：重读成功后仍应签发默认空间身份")
	require.Len(t, resp.Memberships, 1)
	require.Equal(t, types.TenantRoleAdmin, resp.Memberships[0].Role,
		"L1：并发后到说明别人已拿到 owner，本次按实际角色 admin 返回")

	row := env.members.get(user.ID, t08DefaultTenant)
	require.NotNil(t, row)
	require.Equal(t, types.TenantRoleAdmin, row.Role)
	require.GreaterOrEqual(t, members.ownerUpdateCalls(), 1,
		"L1：必须真的走到 UpdateRole(owner) 才能验证并发后到分支")
}

// ---------------------------------------------------------------------------
// L3：suspended owner 占唯一索引时不得发注定失败的 owner UPDATE
// ---------------------------------------------------------------------------

func TestP3FinalL3SuspendedOwnerDoesNotTriggerOwnerUpdate(t *testing.T) {
	env := newT08Env(true)
	// suspended owner 占用「每空间最多一条未软删 owner」的唯一索引，
	// 但 CountActiveOwners 口径计为 0。
	p3D56SeedMember(env, "p3-final-l3-suspended-owner",
		types.TenantRoleOwner, types.TenantMemberStatusSuspended)
	user := env.seedUser(t, "p3-final-l3@example.com", p2ExtSystemAdmin)
	p3D56SeedMember(env, user.ID, types.TenantRoleAdmin, types.TenantMemberStatusActive)

	resp := p3D56Login(t, env, user)
	require.True(t, resp.Success, resp.Message)
	require.Len(t, resp.Memberships, 1)
	require.Equal(t, types.TenantRoleAdmin, resp.Memberships[0].Role,
		"L3：唯一索引已被 suspended owner 占用，系统管理员必须保持 admin")

	require.Zero(t, env.members.ownerAttempts(),
		"L3：唯一索引口径下已有 owner 时不得再发注定撞索引的 owner UPDATE；"+
			"必须先按未软删 owner 判定")
}

// ---------------------------------------------------------------------------
// L2：首个系统管理员以 owner 加入时审计 actor 必须是 system
// ---------------------------------------------------------------------------

func TestP3FinalL2FirstOwnerJoinAuditActorIsSystem(t *testing.T) {
	ctx := context.Background()
	env := newP3D56RealEnv(t)
	env.seedTenant(t)
	admin := env.seedUser(t, "p3-final-l2-admin", true)

	member, pending, err := env.svc.ensureDefaultSpaceMembership(
		ctx, admin, t08DefaultTenant, types.TenantRoleViewer)
	require.NoError(t, err)
	require.False(t, pending)
	require.NotNil(t, member)
	require.Equal(t, types.TenantRoleOwner, member.Role,
		"L2：无行、无 owner 的系统管理员首次登录应以 owner 加入")

	logs, err := env.audit.List(ctx, t08DefaultTenant, &interfaces.AuditLogQuery{Limit: 50})
	require.NoError(t, err)

	var added *types.AuditLog
	for _, entry := range logs {
		if entry == nil {
			continue
		}
		if entry.Action == types.AuditActionMemberAdded && entry.TargetUserID == admin.ID {
			added = entry
		}
	}
	require.NotNil(t, added, "L2：以 owner 加入必须落 member_added 审计")

	actorSystem := added.ActorUserID == "system" || added.ActorRole == "system"
	detailsHasOwner := strings.Contains(strings.ToLower(string(added.Details)), "owner")
	require.True(t, actorSystem || detailsHasOwner,
		"L2：首个系统管理员成为 owner 的审计必须能看出是系统操作（actor=system）"+
			"或 details 标明 role=owner；实际 actor_user=%q actor_role=%q details=%s",
		added.ActorUserID, added.ActorRole, string(added.Details))
}

// ---------------------------------------------------------------------------
// S1 / S2：静态结构断言
// ---------------------------------------------------------------------------

func TestP3FinalS1NoActiveOwnerCounterFallback(t *testing.T) {
	source, err := os.ReadFile("single_tenant_flow.go")
	require.NoError(t, err)
	src := string(source)

	require.NotRegexp(t, `type activeOwnerCounter interface`, src,
		"S1：不得再保留 activeOwnerCounter 窄接口；已有 owner 判定应与唯一索引同口径")
	require.NotContains(t, src, ".(activeOwnerCounter)",
		"S1：不得再保留 activeOwnerCounter 类型断言与 !ok 回落")
	body := p3FinalFuncBody(t, src, "defaultSpaceHasActiveOwner")
	require.NotContains(t, body, "memberService == nil",
		"S1：defaultSpaceHasActiveOwner 不得新增 memberService == nil 早退")
}

func TestP3FinalS2MembershipDuplicateBranchIsFlattened(t *testing.T) {
	source, err := os.ReadFile("single_tenant_membership.go")
	require.NoError(t, err)
	src := string(source)

	require.NotRegexp(t,
		`if err := s\.repo\.Create\(ctx, member\); err != nil \{\s*if isDuplicateMembership\(`,
		src,
		"S2：duplicate 分支必须先判 !isDuplicate 提前 return，拍平嵌套")
	require.Regexp(t,
		`if !isDuplicateMembership\(err\) \{\s*return nil, err`,
		src,
		"S2：Create 失败后应先对非 duplicate 错误提前返回")
}

// p3FinalFuncBody 截取指定函数（含花括号）的源码。
func p3FinalFuncBody(t *testing.T, src, name string) string {
	t.Helper()
	marker := "func (s *userService) " + name + "("
	idx := strings.Index(src, marker)
	require.GreaterOrEqual(t, idx, 0, "找不到函数 %s", name)
	open := strings.Index(src[idx:], "{")
	require.GreaterOrEqual(t, open, 0)
	start := idx + open
	depth := 0
	for i := start; i < len(src); i++ {
		switch src[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return src[start : i+1]
			}
		}
	}
	t.Fatalf("函数 %s 花括号不配对", name)
	return ""
}

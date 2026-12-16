package handler

// P2 R8c E2（Codex P2-2F9A #2，2026-12-03）：D6 失效邀请的最终复核点。
//
// 设计清单：R8C-DESIGN-NOTES.md §2。当前实现只在 forcedDefault 建号前
// 复核一次（auth_register_by_invite.go:223-232），建号/写 home 之后、
// AddMember 之前不再校验；链接在这段窗口里被撤销/过期仍会入组。
//
// 红用例用计数 fake 的 LookupByToken：第 1 次（入口）与第 2 次（建号前
// 复核）有效，第 3 次（AddMember 前最终复核）失效。当前 HEAD 只会调用
// 两次 LookupByToken，因此实际返回 201 并 AddMember 一次 → 红。
//
// 守卫：三次均有效仍 201 且入默认空间 viewer；外壳关闭保持原
// AcceptByToken 语义。

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// e2LookupInvitationService 记录 LookupByToken 调用次数，并可在第 N 次
// （1-based）注入失效错误。Reserve/Release 计数用于断言名额释放。
type e2LookupInvitationService struct {
	interfaces.TenantInvitationService
	lookup       *types.TenantInvitation
	failOnLookup int
	lookupCalls  int
	acceptCalls  int
	reserveCalls int
	releaseCalls int
}

func (s *e2LookupInvitationService) LookupByToken(
	context.Context, string,
) (*types.TenantInvitation, error) {
	s.lookupCalls++
	if s.failOnLookup > 0 && s.lookupCalls == s.failOnLookup {
		return nil, service.ErrInvitationTokenInvalid
	}
	return s.lookup, nil
}

func (s *e2LookupInvitationService) ReserveRegistrationQuota(context.Context, uint64) error {
	s.reserveCalls++
	return nil
}

func (s *e2LookupInvitationService) ReleaseRegistrationQuota(context.Context, uint64) error {
	s.releaseCalls++
	return nil
}

func (s *e2LookupInvitationService) AcceptByToken(
	context.Context, string, string,
) (*types.TenantMember, error) {
	s.acceptCalls++
	return &types.TenantMember{
		TenantID: s.lookup.TenantID,
		Role:     s.lookup.Role,
		Status:   types.TenantMemberStatusActive,
	}, nil
}

// e2RecordingMemberService 记录 AddMember 的目标空间与角色。
type e2RecordingMemberService struct {
	interfaces.TenantMemberService
	tenants []uint64
	roles   []types.TenantRole
}

func (s *e2RecordingMemberService) AddMember(
	_ context.Context, _ string, tenantID uint64, role types.TenantRole, _ *string,
) (*types.TenantMember, error) {
	s.tenants = append(s.tenants, tenantID)
	s.roles = append(s.roles, role)
	return &types.TenantMember{
		TenantID: tenantID,
		Role:     role,
		Status:   types.TenantMemberStatusActive,
	}, nil
}

func newE2Handler(
	users interfaces.UserService,
	members interfaces.TenantMemberService,
	invites interfaces.TenantInvitationService,
	enabled bool,
) *gin.Engine {
	handler := &AuthHandler{
		userService:   users,
		tenantService: &invitedRegistrationTenantService{},
		invitationSvc: invites,
		memberService: members,
		singleTenant:  r2ScopeShell{enabled: enabled},
	}
	return d6Router(handler)
}

// E2-1（预期红）：预占/建号后、入组前链接失效 → 410；AddMember 0 次；
// 新账号被物理删除；名额已释放。
func TestP2R8CE2FinalRecheckAtMembershipCommitRejectsInvalidatedLink(t *testing.T) {
	users := &d6UserService{}
	members := &e2RecordingMemberService{}
	invites := &e2LookupInvitationService{
		lookup: &types.TenantInvitation{
			ID: 9001, TenantID: r2ScopeCrossTenant, Role: types.TenantRoleAdmin,
			Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
		},
		// 第 1/2 次有效；第 3 次（AddMember 前最终复核）失效。
		failOnLookup: 3,
	}
	r := newE2Handler(users, members, invites, true)
	w := d6Post(t, r)

	if w.Code != http.StatusGone {
		t.Fatalf("status=%d body=%s, want 410：入组提交点复核发现邀请失效时必须拒绝",
			w.Code, w.Body.String())
	}
	if len(members.tenants) != 0 {
		t.Fatalf("AddMember calls=%v, want 0：失效邀请不得写入成员", members.tenants)
	}
	if users.registerCalls != 1 {
		t.Fatalf("注册次数=%d, want 1", users.registerCalls)
	}
	residual := users.registerCalls - len(users.removed)
	if residual != 0 {
		t.Fatalf("注册 %d 次、物理删除 %d 次，仍有账号残留：%v",
			users.registerCalls, len(users.removed), users.removed)
	}
	if invites.releaseCalls != 1 {
		t.Fatalf("ReleaseRegistrationQuota calls=%d, want 1：失败必须释放已预占名额",
			invites.releaseCalls)
	}
	if invites.acceptCalls != 0 {
		t.Fatalf("AcceptByToken calls=%d, want 0：forcedDefault 分支不得走旧 token 接受",
			invites.acceptCalls)
	}
	if invites.lookupCalls < 3 {
		t.Fatalf("LookupByToken calls=%d, want >=3：最终复核必须在 AddMember 之前发生",
			invites.lookupCalls)
	}
}

// E2-2（守卫，预期绿）：三次复核均有效 → 201，AddMember 恰一次到默认
// 空间且角色 viewer，不删号。
func TestP2R8CE2ThreeValidLookupsJoinDefaultSpace(t *testing.T) {
	users := &d6UserService{}
	members := &e2RecordingMemberService{}
	invites := &e2LookupInvitationService{
		lookup: &types.TenantInvitation{
			ID: 9002, TenantID: r2ScopeCrossTenant, Role: types.TenantRoleAdmin,
			Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
		},
	}
	r := newE2Handler(users, members, invites, true)
	w := d6Post(t, r)

	if w.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s, want 201", w.Code, w.Body.String())
	}
	require.Equal(t, []uint64{r2ScopeDefaultTenant}, members.tenants,
		"有效链接必须只加入默认空间")
	require.Equal(t, []types.TenantRole{types.TenantRoleViewer}, members.roles,
		"forcedDefault 必须降为 viewer")
	require.Empty(t, users.removed, "有效邀请成功入组不得删号")
}

// E2-3（守卫，预期绿）：外壳关闭时不进入 forcedDefault，保持原
// AcceptByToken 语义，不写默认空间成员。
func TestP2R8CE2DisabledShellKeepsLegacyAccept(t *testing.T) {
	users := &d6UserService{}
	members := &e2RecordingMemberService{}
	invites := &e2LookupInvitationService{
		lookup: &types.TenantInvitation{
			ID: 9003, TenantID: r2ScopeCrossTenant, Role: types.TenantRoleAdmin,
			Status: types.TenantInvitationStatusPending, ExpiresAt: time.Now().Add(time.Hour),
		},
	}
	r := newE2Handler(users, members, invites, false)
	w := d6Post(t, r)

	if w.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s, want 201", w.Code, w.Body.String())
	}
	if invites.acceptCalls != 1 {
		t.Fatalf("AcceptByToken calls=%d, want 1：外壳关闭走原 token 接受", invites.acceptCalls)
	}
	if len(members.tenants) != 0 {
		t.Fatalf("AddMember calls=%v, want 0：外壳关闭不得改投默认空间", members.tenants)
	}
	require.Empty(t, users.removed)
}

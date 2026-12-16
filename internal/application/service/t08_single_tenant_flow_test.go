package service

// P2 T08 票级验收（服务层，非 TDD，A10 拆分）：注册 / 登录 / 切换 / 建空间
// 的单租户外壳行为。断言行为，不读实现内部字段。
//
// 复用同包既有替身 yzjT03UserRepo / stubAuthTokenRepo，避免再引入整套仓储假实现。

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

const (
	t08DefaultTenant  = uint64(10024)
	t08PlatformTenant = uint64(10000)
	t08OtherTenant    = uint64(20000)
	t08Password       = "T08-Passw0rd!"
)

type t08Shell struct {
	enabled bool
}

func (s t08Shell) IsEnabled() bool          { return s.enabled }
func (s t08Shell) DefaultTenantID() uint64  { return t08DefaultTenant }
func (s t08Shell) PlatformTenantID() uint64 { return t08PlatformTenant }
func (s t08Shell) DefaultRole() string      { return string(types.TenantRoleViewer) }

// ---------------------------------------------------------------------------
// 空间服务替身
// ---------------------------------------------------------------------------

type t08TenantService struct {
	interfaces.TenantService

	tenants     map[uint64]*types.Tenant
	createCalls int
	nextID      uint64
}

func newT08TenantService(ids ...uint64) *t08TenantService {
	s := &t08TenantService{tenants: map[uint64]*types.Tenant{}, nextID: 30000}
	for _, id := range ids {
		s.tenants[id] = &types.Tenant{ID: id, Name: "space-" + itoaT08(id), Status: "active"}
	}
	return s
}

func itoaT08(v uint64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

func (s *t08TenantService) GetTenantByID(_ context.Context, id uint64) (*types.Tenant, error) {
	t, ok := s.tenants[id]
	if !ok {
		return nil, errors.New("tenant not found")
	}
	cp := *t
	return &cp, nil
}

func (s *t08TenantService) GetTenantsByIDs(
	_ context.Context, ids []uint64,
) (map[uint64]*types.Tenant, error) {
	out := map[uint64]*types.Tenant{}
	for _, id := range ids {
		if t, ok := s.tenants[id]; ok {
			cp := *t
			out[id] = &cp
		}
	}
	return out, nil
}

func (s *t08TenantService) CreateTenant(_ context.Context, tenant *types.Tenant) (*types.Tenant, error) {
	s.createCalls++
	s.nextID++
	tenant.ID = s.nextID
	tenant.Status = "active"
	cp := *tenant
	s.tenants[tenant.ID] = &cp
	return tenant, nil
}

func (s *t08TenantService) DeleteTenant(_ context.Context, id uint64) error {
	delete(s.tenants, id)
	return nil
}

// ---------------------------------------------------------------------------
// 成员服务替身（含单租户登录专用的 JoinDefaultSpace）
// ---------------------------------------------------------------------------

type t08MemberService struct {
	interfaces.TenantMemberService

	mu         sync.Mutex
	rows       map[string]map[uint64]*types.TenantMember
	joinCalls  int
	addCalls   int
	ownerCalls int

	// D56 红阶段：owner 唯一索引冲突注入。forceOwnerConflict=true 时，
	// 任何写 owner 的尝试都返回与生产唯一索引同语义的 duplicate 错误，
	// 用于验证登录路径回退 admin。
	forceOwnerConflict bool
	forceOwnerWriteErr error
	ownerWriteAttempts int
}

func newT08MemberService() *t08MemberService {
	return &t08MemberService{rows: map[string]map[uint64]*types.TenantMember{}}
}

func (m *t08MemberService) seed(
	userID string, tenantID uint64, role types.TenantRole, status types.TenantMemberStatus,
) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows[userID] == nil {
		m.rows[userID] = map[uint64]*types.TenantMember{}
	}
	m.rows[userID][tenantID] = &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role, Status: status, JoinedAt: time.Now(),
	}
}

func (m *t08MemberService) get(userID string, tenantID uint64) *types.TenantMember {
	m.mu.Lock()
	defer m.mu.Unlock()
	row := m.rows[userID][tenantID]
	if row == nil {
		return nil
	}
	cp := *row
	return &cp
}

func (m *t08MemberService) GetMembership(
	_ context.Context, userID string, tenantID uint64,
) (*types.TenantMember, error) {
	return m.get(userID, tenantID), nil
}

func (m *t08MemberService) ListByUser(
	_ context.Context, userID string,
) ([]*types.TenantMember, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rowMap := m.rows[userID]
	ids := make([]uint64, 0, len(rowMap))
	for id := range rowMap {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := make([]*types.TenantMember, 0, len(ids))
	for _, id := range ids {
		cp := *rowMap[id]
		out = append(out, &cp)
	}
	return out, nil
}

func (m *t08MemberService) AddMember(
	_ context.Context, userID string, tenantID uint64, role types.TenantRole, _ *string,
) (*types.TenantMember, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.addCalls++
	if role == types.TenantRoleOwner {
		m.ownerWriteAttempts++
		if err := m.ownerWriteErrorLocked(); err != nil {
			return nil, err
		}
	}
	if row := m.rows[userID][tenantID]; row != nil {
		return nil, errors.New("membership already exists")
	}
	row := &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role,
		Status: types.TenantMemberStatusActive, JoinedAt: time.Now(),
	}
	if m.rows[userID] == nil {
		m.rows[userID] = map[uint64]*types.TenantMember{}
	}
	m.rows[userID][tenantID] = row
	cp := *row
	return &cp, nil
}

func (m *t08MemberService) EnsureOwner(
	_ context.Context, userID string, tenantID uint64,
) (*types.TenantMember, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ownerCalls++
	m.ownerWriteAttempts++
	if err := m.ownerWriteErrorLocked(); err != nil {
		return nil, err
	}
	if row := m.rows[userID][tenantID]; row != nil {
		cp := *row
		return &cp, nil
	}
	row := &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: types.TenantRoleOwner,
		Status: types.TenantMemberStatusActive, JoinedAt: time.Now(),
	}
	if m.rows[userID] == nil {
		m.rows[userID] = map[uint64]*types.TenantMember{}
	}
	m.rows[userID][tenantID] = row
	cp := *row
	return &cp, nil
}

// JoinDefaultSpace 只在不执行一号一空间守卫上区别于 AddMember；已有任意状态
// 行直接返回，不复活。
func (m *t08MemberService) JoinDefaultSpace(
	_ context.Context, userID string, tenantID uint64, role types.TenantRole,
) (*types.TenantMember, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.joinCalls++
	if role == types.TenantRoleOwner {
		m.ownerWriteAttempts++
		if err := m.ownerWriteErrorLocked(); err != nil {
			return nil, err
		}
	}
	if row := m.rows[userID][tenantID]; row != nil {
		cp := *row
		return &cp, nil
	}
	row := &types.TenantMember{
		UserID: userID, TenantID: tenantID, Role: role,
		Status: types.TenantMemberStatusActive, JoinedAt: time.Now(),
	}
	if m.rows[userID] == nil {
		m.rows[userID] = map[uint64]*types.TenantMember{}
	}
	m.rows[userID][tenantID] = row
	cp := *row
	return &cp, nil
}

func (m *t08MemberService) counts() (join, add, owner int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.joinCalls, m.addCalls, m.ownerCalls
}

// ---------------------------------------------------------------------------
// TenantMemberService 其余契约（D56 需要 owner 检测 / 提升 / 冲突回退）
// ---------------------------------------------------------------------------

func ownerUniqueConflictError() error {
	return errors.New(
		"duplicate key value violates unique constraint idx_tenant_members_tenant_owner_unique")
}

// ownerWriteErrorLocked 在写 owner 前注入测试错误。forceOwnerConflict 模拟
// 唯一索引冲突（只这一种错误允许登录回退 admin）；forceOwnerWriteErr 模拟
// 其它存储错误，必须原样上抛，不能吞掉后降级。
func (m *t08MemberService) ownerWriteErrorLocked() error {
	if m.forceOwnerConflict {
		return ownerUniqueConflictError()
	}
	return m.forceOwnerWriteErr
}

func (m *t08MemberService) setForceOwnerConflict() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.forceOwnerConflict = true
}

func (m *t08MemberService) setForceOwnerWriteErr(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.forceOwnerWriteErr = err
}

func (m *t08MemberService) ownerAttempts() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ownerWriteAttempts
}

// ListByTenant 返回该空间未软删的成员行（含 invited/suspended，与生产
// 仓储 ListByTenant 的 deleted_at IS NULL 语义一致）。
func (m *t08MemberService) ListByTenant(
	_ context.Context, tenantID uint64,
) ([]*types.TenantMember, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	userIDs := make([]string, 0, len(m.rows))
	for userID := range m.rows {
		userIDs = append(userIDs, userID)
	}
	sort.Strings(userIDs)
	out := make([]*types.TenantMember, 0, len(userIDs))
	for _, userID := range userIDs {
		row := m.rows[userID][tenantID]
		if row == nil || row.DeletedAt.Valid {
			continue
		}
		cp := *row
		out = append(out, &cp)
	}
	return out, nil
}

// CountActiveOwners 对应生产服务同名方法：只数 role=owner、status=active、
// 未软删的成员行（D56「无 owner」口径）。实现该窄接口后，登录路径对本替身
// 走真实 owner 计数，而不是回落到 ListByTenant 统计。
func (m *t08MemberService) CountActiveOwners(
	_ context.Context, tenantID uint64,
) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var count int64
	for _, rows := range m.rows {
		row := rows[tenantID]
		if row == nil || row.DeletedAt.Valid {
			continue
		}
		if row.Role == types.TenantRoleOwner && row.Status == types.TenantMemberStatusActive {
			count++
		}
	}
	return count, nil
}

func (m *t08MemberService) ListMembersPage(
	ctx context.Context, tenantID uint64, _ string, page, pageSize int,
) ([]*types.TenantMember, int64, error) {
	rows, err := m.ListByTenant(ctx, tenantID)
	if err != nil {
		return nil, 0, err
	}
	total := int64(len(rows))
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 10
	}
	start := (page - 1) * pageSize
	if start >= len(rows) {
		return []*types.TenantMember{}, total, nil
	}
	end := start + pageSize
	if end > len(rows) {
		end = len(rows)
	}
	return rows[start:end], total, nil
}

func (m *t08MemberService) HasAnyMembers(ctx context.Context, tenantID uint64) (bool, error) {
	rows, err := m.ListByTenant(ctx, tenantID)
	if err != nil {
		return false, err
	}
	return len(rows) > 0, nil
}

func (m *t08MemberService) HasRevokedAccess(
	_ context.Context, userID string,
) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	active, deleted := 0, 0
	for _, row := range m.rows[userID] {
		if row.DeletedAt.Valid {
			deleted++
			continue
		}
		if row.Status == types.TenantMemberStatusActive {
			active++
		}
	}
	return active == 0 && deleted > 0, nil
}

// UpdateRole 保留 owner 唯一语义：提升为 owner 时若空间已有未软删 owner，
// 返回与唯一索引同语义的冲突错误。
func (m *t08MemberService) UpdateRole(
	_ context.Context, userID string, tenantID uint64, role types.TenantRole,
) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if role == types.TenantRoleOwner {
		m.ownerWriteAttempts++
		if err := m.ownerWriteErrorLocked(); err != nil {
			return err
		}
		for otherID, rows := range m.rows {
			if otherID == userID {
				continue
			}
			if other := rows[tenantID]; other != nil && !other.DeletedAt.Valid &&
				other.Role == types.TenantRoleOwner {
				return ownerUniqueConflictError()
			}
		}
	}
	row := m.rows[userID][tenantID]
	if row == nil || row.DeletedAt.Valid {
		return ErrMembershipNotFound
	}
	row.Role = role
	return nil
}

func (m *t08MemberService) RemoveMember(
	_ context.Context, userID string, tenantID uint64,
) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	row := m.rows[userID][tenantID]
	if row == nil || row.DeletedAt.Valid {
		return ErrMembershipNotFound
	}
	if row.Role == types.TenantRoleOwner {
		for otherID, rows := range m.rows {
			if otherID == userID {
				continue
			}
			if other := rows[tenantID]; other != nil && !other.DeletedAt.Valid &&
				other.Role == types.TenantRoleOwner &&
				other.Status == types.TenantMemberStatusActive {
				row.DeletedAt.Valid = true
				row.DeletedAt.Time = time.Now()
				return nil
			}
		}
		return ErrLastOwner
	}
	row.DeletedAt.Valid = true
	row.DeletedAt.Time = time.Now()
	return nil
}

// ---------------------------------------------------------------------------
// 环境
// ---------------------------------------------------------------------------

type t08Env struct {
	svc     interfaces.UserService
	users   *yzjT03UserRepo
	members *t08MemberService
	tenants *t08TenantService
	tokens  *stubAuthTokenRepo
}

func newT08Env(enabled bool) *t08Env {
	env := &t08Env{
		users:   newYZJT03UserRepo(),
		members: newT08MemberService(),
		tenants: newT08TenantService(t08DefaultTenant, t08PlatformTenant, t08OtherTenant),
		tokens:  &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}},
	}
	env.svc = NewUserService(
		&config.Config{Auth: &config.AuthConfig{}},
		env.users, env.tokens, env.tenants, env.members, nil,
	)
	env.svc.(interface {
		WithSingleTenantService(interfaces.SingleTenantService)
	}).WithSingleTenantService(t08Shell{enabled: enabled})
	return env
}

func t08PasswordHash(t *testing.T) string {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(t08Password), bcrypt.MinCost)
	require.NoError(t, err)
	return string(hash)
}

func (e *t08Env) seedUser(t *testing.T, email string, mutate func(*types.User)) *types.User {
	t.Helper()
	user := &types.User{
		Username:     email,
		Email:        email,
		PasswordHash: t08PasswordHash(t),
		IsActive:     true,
	}
	if mutate != nil {
		mutate(user)
	}
	require.NoError(t, e.users.CreateUser(context.Background(), user))
	return user
}

// ---------------------------------------------------------------------------
// 1. 注册（enabled）：自助 / 管理员 / OIDC 建号 → 10024 viewer，不建个人空间
// ---------------------------------------------------------------------------

func TestT08RegisterJoinsDefaultSpace(t *testing.T) {
	ctx := context.Background()

	t.Run("自助注册 create_personal 被改写为加入 10024 viewer", func(t *testing.T) {
		env := newT08Env(true)
		user, err := env.svc.Register(ctx, &types.RegisterRequest{
			Username: "self-t08", Email: "self-t08@example.com", Password: t08Password,
			TenantProvisioning: types.TenantProvisioningCreatePersonal,
		})
		require.NoError(t, err)
		require.Equal(t, t08DefaultTenant, user.TenantID, "注册返回的家空间必须是 10024")
		require.Zero(t, env.tenants.createCalls, "单租户注册不得创建个人空间")
		row := env.members.get(user.ID, t08DefaultTenant)
		require.NotNil(t, row, "注册成功必须有 10024 成员关系")
		require.Equal(t, types.TenantRoleViewer, row.Role)
		require.Equal(t, types.TenantMemberStatusActive, row.Status)
	})

	t.Run("空 provisioning 也落 10024 viewer", func(t *testing.T) {
		env := newT08Env(true)
		user, err := env.svc.Register(ctx, &types.RegisterRequest{
			Username: "empty-mode", Email: "empty-mode@example.com", Password: t08Password,
		})
		require.NoError(t, err)
		require.Equal(t, t08DefaultTenant, user.TenantID)
		require.Zero(t, env.tenants.createCalls)
		row := env.members.get(user.ID, t08DefaultTenant)
		require.NotNil(t, row)
		require.Equal(t, types.TenantRoleViewer, row.Role)
	})

	t.Run("显式 join_default（handler 传入）落 10024 viewer", func(t *testing.T) {
		env := newT08Env(true)
		user, err := env.svc.Register(ctx, &types.RegisterRequest{
			Username: "join-default", Email: "join-default@example.com", Password: t08Password,
			TenantProvisioning: types.TenantProvisioningJoinDefault,
		})
		require.NoError(t, err)
		require.Equal(t, t08DefaultTenant, user.TenantID)
		require.Zero(t, env.tenants.createCalls)
		require.Equal(t, types.TenantRoleViewer, env.members.get(user.ID, t08DefaultTenant).Role)
	})

	t.Run("管理员建号同样落 10024 viewer", func(t *testing.T) {
		env := newT08Env(true)
		pwd := t08Password
		user, _, err := env.svc.AdminCreateUser(ctx, &types.AdminCreateUserRequest{
			Username: "admin-created", Email: "admin-created@example.com", Password: &pwd,
		}, types.TenantProvisioningCreatePersonal)
		require.NoError(t, err)
		require.Equal(t, t08DefaultTenant, user.TenantID)
		require.Zero(t, env.tenants.createCalls)
		row := env.members.get(user.ID, t08DefaultTenant)
		require.NotNil(t, row)
		require.Equal(t, types.TenantRoleViewer, row.Role)
	})

	t.Run("OIDC 建号路径落 10024 viewer", func(t *testing.T) {
		env := newT08Env(true)
		user, err := env.svc.(*userService).provisionOIDCUser(ctx, &types.OIDCUserInfo{
			Username: "oidc-t08", Email: "oidc-t08@example.com", Subject: "sub-t08",
		}, types.TenantProvisioningJoinDefault)
		require.NoError(t, err)
		require.Equal(t, t08DefaultTenant, user.TenantID)
		require.Zero(t, env.tenants.createCalls, "OIDC 建号不得创建个人空间")
		row := env.members.get(user.ID, t08DefaultTenant)
		require.NotNil(t, row)
		require.Equal(t, types.TenantRoleViewer, row.Role)
	})

	t.Run("开关关闭恢复上游：建个人空间并成为 owner", func(t *testing.T) {
		env := newT08Env(false)
		user, err := env.svc.Register(ctx, &types.RegisterRequest{
			Username: "multi-space", Email: "multi-space@example.com", Password: t08Password,
			TenantProvisioning: types.TenantProvisioningCreatePersonal,
		})
		require.NoError(t, err)
		require.Equal(t, 1, env.tenants.createCalls, "关闭外壳后必须恢复 create_personal")
		require.NotEqual(t, t08DefaultTenant, user.TenantID)
		row := env.members.get(user.ID, user.TenantID)
		require.NotNil(t, row)
		require.Equal(t, types.TenantRoleOwner, row.Role)
	})
}

// ---------------------------------------------------------------------------
// 2. 登录（enabled）：memberships 只 10024、自动补成员、幂等、不复活 suspended
// ---------------------------------------------------------------------------

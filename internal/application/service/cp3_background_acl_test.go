package service

// CP3 修复轮红阶段：后台调度器长期 ctx 不得复用请求级 ACL 记忆化 holder。
// 同一 caller 在两次后台 run 之间被撤权后，下一轮必须重新解析并拒绝；
// 当前容器把请求级 holder 挂在进程基 ctx 上，collaboration/automation
// 派生上下文长期复用，撤权不生效（A1/H-1）。

import (
	"context"
	"sync"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cp3RevocableACL 允许撤销：同一调用者在第一轮可读，撤销后立即不可读。
type cp3RevocableACL struct {
	mu      sync.Mutex
	allowed map[string]struct{}
	calls   int
}

func (a *cp3RevocableACL) EffectiveAccess(
	context.Context, types.Caller,
) (types.EffectiveAccess, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	eff := types.EffectiveAccess{KBIDs: map[string]struct{}{}}
	for id := range a.allowed {
		eff.KBIDs[id] = struct{}{}
	}
	return eff, nil
}

func (a *cp3RevocableACL) revokeAll() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.allowed = map[string]struct{}{}
}

func (a *cp3RevocableACL) callCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls
}

const cp3BackgroundKB = "kb-cp3-bg"

// TestCP3P1bAutomationOwnerContextRefreshesACLPerRun 覆盖 A1/H-1：模拟容器
// 现网形态——后台基 ctx 只建一次 holder，automation 每轮从它派生 owner
// 上下文。第一轮可读、撤销后第二轮必须拒绝；持有旧结果即红。
func TestCP3P1bAutomationOwnerContextRefreshesACLPerRun(t *testing.T) {
	f := newAutomationFixture(t)
	a := f.create(t, types.AutomationPatch{})

	acl := &cp3RevocableACL{allowed: map[string]struct{}{cp3BackgroundKB: {}}}
	// 生产容器当前的形态：把请求级记忆化 holder 挂在长期基 ctx 上。
	base := access.WithKBReadACL(context.Background(), acl)

	firstCtx, err := f.svc.ownerContext(base, a)
	require.NoError(t, err)
	allowed, err := access.CheckKBRead(firstCtx, cp3BackgroundKB, automationTenant)
	require.NoError(t, err)
	require.True(t, allowed, "第一轮授权有效时应可读")

	acl.revokeAll()

	secondCtx, err := f.svc.ownerContext(base, a)
	require.NoError(t, err)
	allowed, err = access.CheckKBRead(secondCtx, cp3BackgroundKB, automationTenant)
	require.NoError(t, err)
	assert.False(t, allowed,
		"撤权后下一轮后台判定必须拒绝；复用请求级 holder 会返回旧授权")
	assert.GreaterOrEqual(t, acl.callCount(), 2,
		"每轮后台 run 都应重新解析权限，而不是命中长期缓存")
}

// TestCP3P1bCollaborationWorkerContextRefreshesACLPerRun 覆盖 A1/H-1 的
// agent 协作链路，语义同上：同一 base ctx 派生两轮 worker，撤权必须生效。
func TestCP3P1bCollaborationWorkerContextRefreshesACLPerRun(t *testing.T) {
	worker := &AgentCollaboration{
		users:   &collaborationUsers{active: true},
		members: &collaborationMembers{active: true},
		tenants: &collaborationTenants{},
	}
	acl := &cp3RevocableACL{allowed: map[string]struct{}{cp3BackgroundKB: {}}}
	base := access.WithKBReadACL(context.Background(), acl)
	scope := collaboration.Scope{TenantID: automationTenant, UserID: "u"}

	firstCtx, err := worker.workerContext(base, scope)
	require.NoError(t, err)
	allowed, err := access.CheckKBRead(firstCtx, cp3BackgroundKB, automationTenant)
	require.NoError(t, err)
	require.True(t, allowed, "第一轮授权有效时应可读")

	acl.revokeAll()

	secondCtx, err := worker.workerContext(base, scope)
	require.NoError(t, err)
	allowed, err = access.CheckKBRead(secondCtx, cp3BackgroundKB, automationTenant)
	require.NoError(t, err)
	assert.False(t, allowed,
		"撤权后下一轮协作 worker 判定必须拒绝；不得复用长期 holder")
	assert.GreaterOrEqual(t, acl.callCount(), 2,
		"每轮 worker 都应重新解析权限，而不是命中长期缓存")
}

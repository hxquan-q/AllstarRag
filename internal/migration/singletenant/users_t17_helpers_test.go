package singletenant

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type t17UserSeed struct {
	ID          string
	Email       string
	Home        any
	SystemAdmin bool
	Inactive    bool
	Deleted     bool
	Preferences string
}

func newT17Env(t *testing.T) *Env {
	t.Helper()
	env := newTestEnv(t, newMigratedSQLite(t), false)
	seedTenants(t, env.DB, 10000, 10001, 10002, 10022, 10024)
	return env
}

func seedT17User(t *testing.T, env *Env, seed t17UserSeed) {
	t.Helper()
	prefs := seed.Preferences
	if prefs == "" {
		prefs = "{}"
	}
	var deletedAt any
	if seed.Deleted {
		deletedAt = "2026-01-01 00:00:00"
	}
	require.NoError(t, env.DB.Exec(
		"INSERT INTO users (id, username, email, password_hash, tenant_id, is_active, "+
			"is_system_admin, can_access_all_tenants, preferences, deleted_at) "+
			"VALUES (?, ?, ?, 'x', ?, ?, ?, 0, ?, ?)",
		seed.ID, "u-"+seed.ID, seed.Email, seed.Home, !seed.Inactive, seed.SystemAdmin, prefs, deletedAt,
	).Error)
}

func seedT17Member(t *testing.T, env *Env, userID string, tenantID uint64, role, status string, deleted bool) int64 {
	t.Helper()
	var deletedAt any
	if deleted {
		deletedAt = "2026-01-01 00:00:00"
	}
	require.NoError(t, env.DB.Exec(
		"INSERT INTO tenant_members (user_id, tenant_id, role, status, joined_at, deleted_at) "+
			"VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP, ?)",
		userID, tenantID, role, status, deletedAt,
	).Error)
	var id int64
	require.NoError(t, env.DB.Raw(
		"SELECT id FROM tenant_members WHERE user_id = ? AND tenant_id = ?", userID, tenantID).Scan(&id).Error)
	return id
}

func seedT17Token(t *testing.T, env *Env, id, userID string) {
	t.Helper()
	require.NoError(t, env.DB.Exec(
		"INSERT INTO auth_tokens (id, user_id, token, token_type, expires_at, is_revoked) "+
			"VALUES (?, ?, ?, 'access', '2099-01-01 00:00:00', 0)",
		id, userID, "tok-"+id).Error)
}

func runT17StepViaRegistry(t *testing.T, env *Env, name string) error {
	t.Helper()
	run := RunMergeUsers
	if name == "transfer-owner" {
		run = RunTransferOwner
	}
	registry := &Registry{Steps: []*Step{{
		Name: name, Title: name, Implemented: true, Run: run,
	}}}
	return registry.Run(context.Background(), env, RunOptions{Only: name})
}

func userRole(t *testing.T, env *Env, userID string, tenantID uint64) (role, status string, deleted bool) {
	t.Helper()
	var row struct {
		Role      string  `gorm:"column:role"`
		Status    string  `gorm:"column:status"`
		DeletedAt *string `gorm:"column:deleted_at"`
	}
	require.NoError(t, env.DB.Table("tenant_members").
		Select("role, status, deleted_at").Where("user_id = ? AND tenant_id = ?", userID, tenantID).
		Take(&row).Error)
	return row.Role, row.Status, row.DeletedAt != nil
}

func countT17Audit(t *testing.T, env *Env, action string) int64 {
	t.Helper()
	var n int64
	require.NoError(t, env.DB.Table("audit_logs").Where("action = ?", action).Count(&n).Error)
	return n
}

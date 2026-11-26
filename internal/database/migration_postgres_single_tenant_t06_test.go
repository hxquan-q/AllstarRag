package database

// T06：在真实 PostgreSQL 上复核 000139 的部分唯一索引、主键租户维度、
// 覆盖索引与并发建组（M5）。这里直接执行 000139 的 up/down SQL，而不是
// 走完整迁移链：完整链在 000002 需要 vector 扩展，本机一次性测试库未安装，
// 该限制在 05-tests 中如实记录。000139 本身不依赖 vector。
//
// 需要用与仓库既有 PG 用例相同的环境变量指向一次性 PostgreSQL：
//
//	WEKNORA_MIGRATION_TEST_POSTGRES_DSN=postgres://postgres@127.0.0.1:5433/weknora?sslmode=disable
//
// 每个用例在同一个实例上创建独立随机库，结束后删除，互不影响。

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	_ "github.com/lib/pq"
)

func t06PGTemplateDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("WEKNORA_MIGRATION_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set WEKNORA_MIGRATION_TEST_POSTGRES_DSN to run PostgreSQL migration tests")
	}
	return dsn
}

// t06NewDatabase 在测试实例上建一个随机命名的空库，返回指向它的 DSN，
// 并把「关连接 + 删库」登记为 cleanup。
func t06NewDatabase(t *testing.T) string {
	t.Helper()
	template := t06PGTemplateDSN(t)
	parsed, err := url.Parse(template)
	require.NoError(t, err)

	adminDB, err := sql.Open("postgres", template)
	require.NoError(t, err)
	t.Cleanup(func() { _ = adminDB.Close() })
	require.NoError(t, adminDB.Ping())

	name := fmt.Sprintf("t06acl_%d", time.Now().UnixNano())
	_, err = adminDB.Exec(`CREATE DATABASE ` + name)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = adminDB.Exec(`DROP DATABASE IF EXISTS ` + name + ` WITH (FORCE)`)
	})

	parsed.Path = "/" + name
	return parsed.String()
}

func t06ApplyMigrationFile(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	root := sqliteRepoRoot(t)
	body, err := os.ReadFile(filepath.Join(root, "migrations", "versioned", name))
	require.NoError(t, err)
	_, err = db.Exec(string(body))
	require.NoErrorf(t, err, "执行 %s 失败", name)
}

func t06Migrate139(t *testing.T) (dsn string, db *sql.DB) {
	t.Helper()
	dsn = t06NewDatabase(t)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.Ping())
	return dsn, db
}

func t06CountTable(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(*) FROM information_schema.tables
		 WHERE table_schema = current_schema() AND table_name = $1`, table).Scan(&n))
	return n
}

// TestT06Postgres139UpDownRepeat 覆盖 000139 的 up/down 与重复执行。
func TestT06Postgres139UpDownRepeat(t *testing.T) {
	_, db := t06Migrate139(t)
	t06ApplyMigrationFile(t, db, "000139_single_tenant_permissions.up.sql")

	tables := []string{
		"permission_groups",
		"permission_group_members",
		"permission_group_agents",
		"permission_group_knowledge_bases",
		"permission_user_grants",
	}
	for _, table := range tables {
		require.Equal(t, 1, t06CountTable(t, db, table), "up 后表 %s 必须存在", table)
	}

	// 重复执行 up：全部 IF NOT EXISTS，不得报错。
	t06ApplyMigrationFile(t, db, "000139_single_tenant_permissions.up.sql")
	for _, table := range tables {
		require.Equal(t, 1, t06CountTable(t, db, table), "重复 up 后表 %s 仍应唯一存在", table)
	}

	// down 必须干净删除 5 张表，且可再次 up。
	t06ApplyMigrationFile(t, db, "000139_single_tenant_permissions.down.sql")
	for _, table := range tables {
		require.Zero(t, t06CountTable(t, db, table), "down 后表 %s 必须删除", table)
	}
	t06ApplyMigrationFile(t, db, "000139_single_tenant_permissions.up.sql")
	require.Equal(t, 1, t06CountTable(t, db, "permission_groups"), "down 后可重新 up")
}

// TestT06Postgres139PartialUniqueIndexes 复核部分唯一索引的真实谓词行为。
func TestT06Postgres139PartialUniqueIndexes(t *testing.T) {
	_, db := t06Migrate139(t)
	t06ApplyMigrationFile(t, db, "000139_single_tenant_permissions.up.sql")

	_, err := db.Exec(`INSERT INTO permission_groups (id, tenant_id, name, department_key)
		VALUES ('g-hr', 10024, 'hr', 'dept-hr')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO permission_groups (id, tenant_id, name, department_key)
		VALUES ('g-hr-dup', 10024, 'hr dup', 'dept-hr')`)
	require.Error(t, err, "同租户同非空 department_key 必须被部分唯一索引拒绝")

	// 空 department_key 不进入部分索引，允许多行。
	for _, id := range []string{"g-empty-1", "g-empty-2", "g-empty-3"} {
		_, err = db.Exec(`INSERT INTO permission_groups (id, tenant_id, name, department_key)
			VALUES ($1, 10024, 'empty', '')`, id)
		require.NoError(t, err)
	}

	// 同租户第二个全员组拒绝；不同租户允许。
	_, err = db.Exec(`INSERT INTO permission_groups (id, tenant_id, name, is_all_members)
		VALUES ('g-all-a', 10024, 'all a', true)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO permission_groups (id, tenant_id, name, is_all_members)
		VALUES ('g-all-a2', 10024, 'all a2', true)`)
	require.Error(t, err, "同租户第二个全员组必须被部分唯一索引拒绝")
	_, err = db.Exec(`INSERT INTO permission_groups (id, tenant_id, name, is_all_members)
		VALUES ('g-all-b', 10022, 'all b', true)`)
	require.NoError(t, err, "不同租户的全员组互不影响")

	// 索引存在且谓词正确（防止迁移被改成普通唯一索引）。
	var deptDef, allDef string
	require.NoError(t, db.QueryRow(
		`SELECT indexdef FROM pg_indexes WHERE schemaname = current_schema()
		 AND indexname = 'uq_permission_groups_dept'`).Scan(&deptDef))
	require.Contains(t, deptDef, "WHERE")
	require.Contains(t, deptDef, "department_key")
	require.Contains(t, deptDef, "<> ''", "部门键唯一索引必须是部分索引（排除空 department_key）")
	require.NoError(t, db.QueryRow(
		`SELECT indexdef FROM pg_indexes WHERE schemaname = current_schema()
		 AND indexname = 'uq_permission_groups_all'`).Scan(&allDef))
	require.Contains(t, allDef, "WHERE is_all_members")
}

// TestT06Postgres139UserGrantTenantPrimaryKey 复核个人例外主键含 tenant_id：
// 跨租户同 user/资源可并存，同租户同键被拒绝。
func TestT06Postgres139UserGrantTenantPrimaryKey(t *testing.T) {
	_, db := t06Migrate139(t)
	t06ApplyMigrationFile(t, db, "000139_single_tenant_permissions.up.sql")

	insert := func(tenant uint64) error {
		_, err := db.Exec(`INSERT INTO permission_user_grants
			(user_id, tenant_id, resource_type, resource_id)
			VALUES ('u-1', $1, 'kb', 'kb-1')`, tenant)
		return err
	}
	require.NoError(t, insert(10024))
	require.NoError(t, insert(10022), "同一 user/资源在不同租户必须能各存一行")
	require.Error(t, insert(10024), "同租户重复个人例外必须被主键拒绝")

	var total int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM permission_user_grants`).Scan(&total))
	require.Equal(t, 2, total)
}

// TestT06Postgres139MembersTenantUserIndex 复核反查覆盖索引存在。
func TestT06Postgres139MembersTenantUserIndex(t *testing.T) {
	_, db := t06Migrate139(t)
	t06ApplyMigrationFile(t, db, "000139_single_tenant_permissions.up.sql")

	var n int
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(*) FROM pg_indexes WHERE schemaname = current_schema()
		 AND indexname = 'idx_permission_group_members_tenant_user'`).Scan(&n))
	require.Equal(t, 1, n, "idx_permission_group_members_tenant_user 必须存在")
	var def string
	require.NoError(t, db.QueryRow(
		`SELECT indexdef FROM pg_indexes WHERE schemaname = current_schema()
		 AND indexname = 'idx_permission_group_members_tenant_user'`).Scan(&def))
	require.Contains(t, def, "(tenant_id, user_id)")
}

// TestT06Postgres139ConcurrentEnsureDepartmentGroup 复核并发建同部门组
// 只产生一行（真实仓储的「撞唯一索引后重读」路径）。
func TestT06Postgres139ConcurrentEnsureDepartmentGroup(t *testing.T) {
	dsn, db := t06Migrate139(t)
	t06ApplyMigrationFile(t, db, "000139_single_tenant_permissions.up.sql")

	gormDB, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := gormDB.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	repo := repository.NewPermissionGroupRepository(gormDB)
	ctx := context.Background()

	const workers = 8
	ids := make([]string, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			group, ensureErr := repo.EnsureDepartmentGroup(ctx, 10024, "dept-concurrent", "并发部")
			if ensureErr != nil {
				errs[i] = ensureErr
				return
			}
			ids[i] = group.ID
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		require.NoErrorf(t, err, "worker %d 并发建组失败", i)
	}
	for i := 1; i < workers; i++ {
		require.Equal(t, ids[0], ids[i], "并发建组必须返回同一行")
	}
	var count int
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(*) FROM permission_groups
		 WHERE tenant_id = 10024 AND department_key = 'dept-concurrent'`).Scan(&count))
	require.Equal(t, 1, count, "并发建同部门组只允许一行")
}

// TestT06Postgres139ConcurrentEnsureAllMembersGroup 复核并发建全员组只一行。
func TestT06Postgres139ConcurrentEnsureAllMembersGroup(t *testing.T) {
	dsn, db := t06Migrate139(t)
	t06ApplyMigrationFile(t, db, "000139_single_tenant_permissions.up.sql")

	gormDB, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := gormDB.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	repo := repository.NewPermissionGroupRepository(gormDB)
	ctx := context.Background()

	const workers = 6
	errs := make([]error, workers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, ensureErr := repo.EnsureAllMembersGroup(ctx, 10024, "全员")
			errs[i] = ensureErr
		}(i)
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		require.NoErrorf(t, err, "worker %d 并发建全员组失败", i)
	}
	var count int
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(*) FROM permission_groups
		 WHERE tenant_id = 10024 AND is_all_members`).Scan(&count))
	require.Equal(t, 1, count, "并发建全员组只允许一行")
}

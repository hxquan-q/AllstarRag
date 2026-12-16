package singletenant

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// T19 修复 c0382d00b：PG17 把 owner 部分索引规范化为 ((role)::text='owner'::text)，
// preflight 仍应识别为 role='owner' 部分索引。
func TestPG17OwnerIndexNormalization(t *testing.T) {
	db, mock := newPostgresSQLMock(t)
	env := &Env{DB: db, Dialect: DialectPostgres}
	mock.ExpectQuery(`SELECT count\(\*\) FROM pg_indexes`).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectQuery(`SELECT indexdef FROM pg_indexes`).
		WillReturnRows(sqlmock.NewRows([]string{"indexdef"}).AddRow(
			"CREATE UNIQUE INDEX idx_tenant_members_tenant_owner_unique ON public.tenant_members " +
				"USING btree (tenant_id) WHERE (((role)::text = 'owner'::text) AND (deleted_at IS NULL))"))

	ok, detail := ownerIndexIntact(env)
	require.True(t, ok, detail)
	require.Contains(t, detail, "role='owner' 部分索引")
}

// T19 修复 e8b1a6044：jsonb 列先 CAST AS TEXT 再 LIKE。
func TestPGJSONBScanCastsText(t *testing.T) {
	db, mock := newPostgresSQLMock(t)
	env := &Env{DB: db, Dialect: DialectPostgres}
	mock.ExpectQuery(`SELECT CAST\(.* AS TEXT\) FROM .* WHERE tenant_id IN .* AND CAST\(.* AS TEXT\) LIKE`).
		WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow("local://10024/kb/file.txt"))

	values, err := scanProtectedValues(env, "knowledge_bases", "wiki_config")
	require.NoError(t, err)
	require.Equal(t, []string{"local://10024/kb/file.txt"}, values)
	require.NoError(t, mock.ExpectationsWereMet())
}

// T19 修复 35075de2e：对象列举返回裸 key（无 provider scheme）时不得归一化为空。
func TestNormalizeObjectKeyBareKey(t *testing.T) {
	require.Equal(t, "10024/kb/file.txt", normalizeObjectKey("10024/kb/file.txt"))
	require.Equal(t, "10024/kb/file.txt", normalizeObjectKey("local://10024/kb/file.txt"))
	require.Equal(t, "", normalizeObjectKey("s3://bucket/key.txt"), "未知 scheme 仍忽略")
	require.Equal(t, "", normalizeObjectKey(""))
}

// T19 修复 a2bd42316：T16 迁移同时改写 knowledges.source 的 10022 前缀。
func TestT16RewritesKnowledgeSource(t *testing.T) {
	env, baseDir := newT16Env(t)
	seedT16Fixture(t, env, baseDir)
	require.NoError(t, env.DB.Exec(
		"UPDATE knowledges SET source = 'local://10022/kb1/doc.txt' WHERE id = 'k1'").Error)

	_, err := runT16Apply(t, env)
	require.NoError(t, err)
	var source string
	require.NoError(t, env.DB.Table("knowledges").Select("source").Where("id = 'k1'").Scan(&source).Error)
	require.True(t, strings.HasPrefix(source, "local://10024/"), source)
	require.NotContains(t, source, "10022")
}

// 监管者要求：所有 Transaction(func(tx...)) 闭包内不得使用 env.DB（单连接池会死锁）。
func TestTransactionClosuresDoNotUseEnvDB(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	var violations []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		require.NoError(t, err)
		ast.Inspect(file, func(node ast.Node) bool {
			lit, ok := node.(*ast.FuncLit)
			if !ok || !isTxClosure(lit) {
				return true
			}
			ast.Inspect(lit.Body, func(child ast.Node) bool {
				sel, ok := child.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				ident, ok := sel.X.(*ast.Ident)
				if ok && ident.Name == "env" && sel.Sel.Name == "DB" {
					violations = append(violations,
						fset.Position(sel.Pos()).String())
				}
				return true
			})
			return false
		})
	}
	require.Empty(t, violations, "事务闭包内使用 env.DB 会与单连接池死锁")
}

func isTxClosure(lit *ast.FuncLit) bool {
	if lit.Type.Params == nil || len(lit.Type.Params.List) == 0 {
		return false
	}
	for _, field := range lit.Type.Params.List {
		for _, name := range field.Names {
			if name.Name == "tx" {
				return true
			}
		}
	}
	return false
}

// gated：只有设置 WEKNORA_P4_REHEARSAL_DSN 时运行，验证 pool=1 下事务内
// 表/列探测走 tx 连接不会阻塞或死锁。
func TestT19RehearsalPoolOneTransaction(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("WEKNORA_P4_REHEARSAL_DSN"))
	if dsn == "" {
		t.Skip("未设置 WEKNORA_P4_REHEARSAL_DSN；跳过 PG 演练池=1 集成用例")
	}
	db, dialect, err := openPostgresDSN(dsn)
	require.NoError(t, err)
	require.Equal(t, DialectPostgres, dialect)
	env := &Env{DB: db, Dialect: dialect}

	ctx, cancel := context.WithTimeout(context.Background(), 30*1e9)
	defer cancel()
	require.NoError(t, runPoolOneProbe(ctx, env))
}

func openPostgresDSN(dsn string) (*gorm.DB, Dialect, error) {
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return nil, "", err
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	return db, DialectPostgres, nil
}

func runPoolOneProbe(ctx context.Context, env *Env) error {
	return env.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if !tableExistsOn(tx, "tenants") {
			return nil
		}
		_, err := tableHasColumnOn(tx, env, "users", "tenant_id")
		return err
	})
}

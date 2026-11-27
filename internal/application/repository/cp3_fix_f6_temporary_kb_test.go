package repository

// CP3 修复红阶段 F6（N-L2）：组绑定/个人例外的 KB 存在性查询必须排除
// is_temporary = true 的聊天记录临时库。基线查询不过滤，临时库会被当成合法绑定。

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const cp3F6KnowledgeBaseDDL = `
CREATE TABLE IF NOT EXISTS knowledge_bases (
    id           TEXT PRIMARY KEY,
    name         TEXT,
    tenant_id    BIGINT,
    is_temporary BOOLEAN NOT NULL DEFAULT 0,
    deleted_at   DATETIME
);
`

func setupCP3F6Repo(t *testing.T) (*gorm.DB, func()) {
	t.Helper()
	name := strings.NewReplacer("/", "_", " ", "_").Replace("cp3f6_" + t.Name())
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", name)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.Exec(cp3F6KnowledgeBaseDDL).Error)
	cleanup := func() {
		if sqlDB, dbErr := db.DB(); dbErr == nil {
			_ = sqlDB.Close()
		}
	}
	return db, cleanup
}

func TestCP3F6ExistingKnowledgeBaseIDsExcludeTemporary(t *testing.T) {
	db, cleanup := setupCP3F6Repo(t)
	defer cleanup()
	ctx := context.Background()

	require.NoError(t, db.Exec(`INSERT INTO knowledge_bases (id, name, tenant_id, is_temporary) VALUES
		('kb-normal', '正式库', 10024, 0),
		('kb-temp', '聊天记录临时库', 10024, 1),
		('kb-other-tenant', '他租户库', 10022, 0)`).Error)

	repo := NewPermissionGroupAdminRepository(db)

	existing, err := repo.ListExistingKnowledgeBaseIDs(ctx, 10024,
		[]string{"kb-normal", "kb-temp", "kb-other-tenant"})
	require.NoError(t, err)
	require.Equal(t, []string{"kb-normal"}, existing,
		"临时库与他租户库都不得出现在存在性集合里（F6）")
}

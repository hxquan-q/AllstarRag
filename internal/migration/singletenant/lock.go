package singletenant

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"
)

// advisoryLockKey 是 PostgreSQL 会话级 advisory lock 的固定 key。
// 同一库上只允许一个迁移进程；不跨库冲突。
const advisoryLockKey int64 = 7414001

// acquireMigrationLock 防止两个进程同时跑迁移步骤。
// PG 用 pg_try_advisory_lock（连接池已限制为单连接）；SQLite 用独占锁文件。
func acquireMigrationLock(env *Env) (func(), error) {
	if env.DB == nil {
		return nil, fmt.Errorf("迁移锁需要数据库连接")
	}
	if env.Dialect == DialectPostgres {
		return acquirePostgresLock(env)
	}
	return acquireSQLiteLock()
}

func acquirePostgresLock(env *Env) (func(), error) {
	var locked bool
	if err := env.DB.Raw("SELECT pg_try_advisory_lock($1)", advisoryLockKey).
		Scan(&locked).Error; err != nil {
		return nil, fmt.Errorf("获取 PostgreSQL advisory lock 失败：%w", err)
	}
	if !locked {
		return nil, fmt.Errorf("另一个迁移进程已持有 advisory lock（key=%d），拒绝并发执行",
			advisoryLockKey)
	}
	release := func() {
		var unlocked bool
		_ = env.DB.Raw("SELECT pg_advisory_unlock($1)", advisoryLockKey).Scan(&unlocked).Error
	}
	return release, nil
}

func acquireSQLiteLock() (func(), error) {
	lockPath := sqlitePath() + ".single-tenant-migrate.lock"
	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("检测到锁文件 %s：另一个迁移进程正在运行", lockPath)
	}
	if err != nil {
		return nil, fmt.Errorf("创建 SQLite 迁移锁失败：%w", err)
	}
	content := strconv.Itoa(os.Getpid()) + " " + time.Now().UTC().Format(time.RFC3339)
	_, _ = file.WriteString(content)
	release := func() {
		_ = file.Close()
		_ = os.Remove(lockPath)
	}
	return release, nil
}

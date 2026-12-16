package singletenant

import (
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"
)

// stepErrorLimit 限制写入标记表的错误文本长度，避免把超长堆栈写进数据库。
const stepErrorLimit = 2000

// stepsTableDDL 是步骤标记表的可移植 DDL（PG / SQLite 共用）。
// 时间列存 TEXT（RFC3339），避免方言时间类型差异；只在 --apply 时执行。
const stepsTableDDL = `CREATE TABLE IF NOT EXISTS single_tenant_migration_steps (
    step        VARCHAR(128) PRIMARY KEY,
    status      VARCHAR(16) NOT NULL,
    started_at  TEXT,
    finished_at TEXT,
    error       TEXT NOT NULL DEFAULT '',
    metadata    TEXT NOT NULL DEFAULT '{}',
    updated_at  TEXT NOT NULL
)`

const stepsStatusIndexDDL = `CREATE INDEX IF NOT EXISTS idx_single_tenant_migration_steps_status
    ON single_tenant_migration_steps (status)`

// StepRecord 是 single_tenant_migration_steps 的一行。
type StepRecord struct {
	Step       string  `gorm:"column:step"`
	Status     string  `gorm:"column:status"`
	StartedAt  *string `gorm:"column:started_at"`
	FinishedAt *string `gorm:"column:finished_at"`
	Error      string  `gorm:"column:error"`
	Metadata   string  `gorm:"column:metadata"`
	UpdatedAt  string  `gorm:"column:updated_at"`
}

// ensureStepsTable 只在 apply 模式调用；dry-run 与只读命令不得建表。
func (e *Env) ensureStepsTable() error {
	if e.DB == nil {
		return fmt.Errorf("创建步骤标记表需要数据库连接")
	}
	if err := e.DB.Exec(stepsTableDDL).Error; err != nil {
		return fmt.Errorf("创建步骤标记表 %s 失败：%w", StepsTable, err)
	}
	if err := e.DB.Exec(stepsStatusIndexDDL).Error; err != nil {
		return fmt.Errorf("创建步骤标记表索引失败：%w", err)
	}
	return nil
}

// StepsTableExists 报告步骤标记表是否存在。
func (e *Env) StepsTableExists() bool {
	if e.DB == nil {
		return false
	}
	return e.DB.Migrator().HasTable(StepsTable)
}

// loadStep 读取一个步骤；不存在时返回 (nil, nil)。
func (e *Env) loadStep(name string) (*StepRecord, error) {
	var rec StepRecord
	err := e.DB.Table(StepsTable).Where("step = ?", name).Take(&rec).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取步骤 %s 状态失败：%w", name, err)
	}
	return &rec, nil
}

// markRunning 把步骤置为 running；首次执行时插入新行。
func (e *Env) markRunning(name string) error {
	now := utcTimestamp()
	updates := map[string]any{
		"status":      StepStatusRunning,
		"started_at":  now,
		"finished_at": nil,
		"error":       "",
		"updated_at":  now,
	}
	res := e.DB.Table(StepsTable).Where("step = ?", name).Updates(updates)
	if res.Error != nil {
		return fmt.Errorf("标记步骤 %s 开始失败：%w", name, res.Error)
	}
	if res.RowsAffected > 0 {
		return nil
	}
	row := map[string]any{
		"step":        name,
		"status":      StepStatusRunning,
		"started_at":  now,
		"finished_at": nil,
		"error":       "",
		"metadata":    "{}",
		"updated_at":  now,
	}
	if err := e.DB.Table(StepsTable).Create(row).Error; err != nil {
		return fmt.Errorf("创建步骤 %s 状态失败：%w", name, err)
	}
	return nil
}

// markCompleted 记录步骤成功与计数元数据。
func (e *Env) markCompleted(name, metadata string) error {
	if err := e.DB.Table(StepsTable).Where("step = ?", name).Updates(map[string]any{
		"status":      StepStatusCompleted,
		"finished_at": utcTimestamp(),
		"error":       "",
		"metadata":    metadata,
		"updated_at":  utcTimestamp(),
	}).Error; err != nil {
		return fmt.Errorf("标记步骤 %s 完成失败：%w", name, err)
	}
	return nil
}

// markFailed 记录失败原因；错误文本截断后入库。
func (e *Env) markFailed(name string, runErr error) error {
	if err := e.DB.Table(StepsTable).Where("step = ?", name).Updates(map[string]any{
		"status":      StepStatusFailed,
		"finished_at": utcTimestamp(),
		"error":       truncateRunes(runErr.Error(), stepErrorLimit),
		"updated_at":  utcTimestamp(),
	}).Error; err != nil {
		return fmt.Errorf("标记步骤 %s 失败状态失败：%w", name, err)
	}
	return nil
}

// truncateRunes 按字符截断，避免切断 UTF-8 多字节字符。
func truncateRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) > limit {
		return string(runes[:limit])
	}
	return text
}

// truncateForLog 把错误文本压成一行，便于打印。
func truncateForLog(text string) string {
	text = strings.ReplaceAll(text, "\n", " ")
	runes := []rune(text)
	if len(runes) > 300 {
		return string(runes[:300]) + "..."
	}
	return text
}

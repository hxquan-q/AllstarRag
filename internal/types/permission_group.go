package types

import "time"

// 权限资源类型：组绑定与个人例外只支持知识库与自定义 agent。
// 个人例外只有 allow，不存在 deny/effect，避免被实现成 fail-open。
const (
	PermissionResourceKB    = "kb"
	PermissionResourceAgent = "agent"
)

// IsValidPermissionResourceType 报告资源类型是否可写入绑定或例外表。
// 非法值（空串、deny、大小写变体等）一律拒绝。
func IsValidPermissionResourceType(resourceType string) bool {
	return resourceType == PermissionResourceKB || resourceType == PermissionResourceAgent
}

// PermissionGroup 是租户内的权限组。department_key 非空表示部门组；
// is_all_members=true 表示全员组，成员动态展开、不写成员行。
type PermissionGroup struct {
	ID            string    `gorm:"primaryKey;type:varchar(36)"`
	TenantID      uint64    `gorm:"column:tenant_id;not null"`
	Name          string    `gorm:"column:name;not null"`
	DepartmentKey string    `gorm:"column:department_key;not null;default:''"`
	IsAllMembers  bool      `gorm:"column:is_all_members;not null;default:false"`
	CreatedAt     time.Time `gorm:"column:created_at"`
	UpdatedAt     time.Time `gorm:"column:updated_at"`
}

// TableName returns the physical table name.
func (PermissionGroup) TableName() string { return "permission_groups" }

// PermissionGroupMember 是组的显式成员行；全员组不写这张表。
type PermissionGroupMember struct {
	GroupID   string    `gorm:"column:group_id;primaryKey"`
	UserID    string    `gorm:"column:user_id;primaryKey"`
	TenantID  uint64    `gorm:"column:tenant_id;not null"`
	CreatedAt time.Time `gorm:"column:created_at"`
}

// TableName returns the physical table name.
func (PermissionGroupMember) TableName() string { return "permission_group_members" }

// PermissionGroupAgent 是组与自定义 agent 的绑定行。
type PermissionGroupAgent struct {
	GroupID  string `gorm:"column:group_id;primaryKey"`
	AgentID  string `gorm:"column:agent_id;primaryKey"`
	TenantID uint64 `gorm:"column:tenant_id;not null"`
}

// TableName returns the physical table name.
func (PermissionGroupAgent) TableName() string { return "permission_group_agents" }

// PermissionGroupKnowledgeBase 是组与知识库的绑定行。
type PermissionGroupKnowledgeBase struct {
	GroupID  string `gorm:"column:group_id;primaryKey"`
	KBID     string `gorm:"column:kb_id;primaryKey"`
	TenantID uint64 `gorm:"column:tenant_id;not null"`
}

// TableName returns the physical table name.
func (PermissionGroupKnowledgeBase) TableName() string { return "permission_group_knowledge_bases" }

// PermissionGrantRef 是一次个人例外的资源引用，供管理端批量覆盖接口使用。
// ResourceType 只能是 kb 或 agent，语义与 PermissionUserGrant 一致。
type PermissionGrantRef struct {
	ResourceType string `json:"resource_type"`
	ResourceID   string `json:"resource_id"`
}

// PermissionUserGrant 是组之外的个人例外。只有 allow 语义，
// 因此刻意没有 Effect / Deny / Action 字段。
type PermissionUserGrant struct {
	UserID       string `gorm:"column:user_id;primaryKey"`
	TenantID     uint64 `gorm:"column:tenant_id;not null"`
	ResourceType string `gorm:"column:resource_type;primaryKey;type:varchar(16)"`
	ResourceID   string `gorm:"column:resource_id;primaryKey"`
}

// TableName returns the physical table name.
func (PermissionUserGrant) TableName() string { return "permission_user_grants" }

// EffectiveAccess 是某主体在某租户内的有效资源集合。
// 零值必须 fail-closed：不放行任何知识库或自定义 agent。
type EffectiveAccess struct {
	AllowAll bool
	KBIDs    map[string]struct{}
	AgentIDs map[string]struct{}
}

// AllowsKB 报告知识库是否可见。AllowAll 时全部可见。
func (e EffectiveAccess) AllowsKB(kbID string) bool {
	if e.AllowAll {
		return true
	}
	_, ok := e.KBIDs[kbID]
	return ok
}

// AllowsAgent 报告 agent 是否可见。内置 agent 恒可见（不写入 AgentIDs）；
// AllowAll 时全部可见。
func (e EffectiveAccess) AllowsAgent(agentID string) bool {
	if isAlwaysVisibleAgent(agentID) {
		return true
	}
	if e.AllowAll {
		return true
	}
	_, ok := e.AgentIDs[agentID]
	return ok
}

// isAlwaysVisibleAgent 判断是否为内置 agent。BuiltinAgentRegistry 只在
// 启动加载配置后才有内容，权限判定不能依赖它，因此用静态清单兜底，
// 保证「内置 agent 恒可见」在未加载配置时也成立。
func isAlwaysVisibleAgent(agentID string) bool {
	if IsBuiltinAgentID(agentID) {
		return true
	}
	for _, builtinID := range builtinAgentIDsOrdered {
		if builtinID == agentID {
			return true
		}
	}
	switch agentID {
	case BuiltinWikiFixerID, BuiltinSkillInstallerID, BuiltinWeKnoraAssistantID:
		return true
	default:
		return false
	}
}

// IsEmpty 报告是否为受限空集：未 AllowAll 且两个显式集合都为空。
// 内置 agent 的恒可见不改变本判定。
func (e EffectiveAccess) IsEmpty() bool {
	return !e.AllowAll && len(e.KBIDs) == 0 && len(e.AgentIDs) == 0
}

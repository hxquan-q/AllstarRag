package handler

// 权限组管理端 API（T05）。
//
// 全部接口挂在 /api/v1/system/admin/permission-groups，路由组带
// g.SystemAdmin() 守卫；每个 handler 入口还会再校验一次系统管理员身份，
// 避免只依赖单层中间件。所有 :id 操作在服务层校验组归属当前租户，
// 跨租户 ID 按 404 处理，不泄露存在性。

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// PermissionGroupHandler 暴露权限组管理端接口。
type PermissionGroupHandler struct {
	svc *service.PermissionGroupAdminService
}

// NewPermissionGroupHandler 构造 handler。
func NewPermissionGroupHandler(svc *service.PermissionGroupAdminService) *PermissionGroupHandler {
	return &PermissionGroupHandler{svc: svc}
}

// createPermissionGroupRequest 是建组请求体。
// department_key 与 is_all_members 二选一，不能同时表达两种组类型。
type createPermissionGroupRequest struct {
	Name          string `json:"name"`
	DepartmentKey string `json:"department_key"`
	IsAllMembers  bool   `json:"is_all_members"`
}

// renamePermissionGroupRequest 只接受 name。显式带上不可变字段时返回 400，
// 让调用方知道 department_key / is_all_members 不能通过 PATCH 修改。
type renamePermissionGroupRequest struct {
	Name          string  `json:"name"`
	DepartmentKey *string `json:"department_key"`
	IsAllMembers  *bool   `json:"is_all_members"`
}

// 以下是批量覆盖请求体。集合字段用指针区分「键缺失」和「显式空数组」：
// 缺失或 null 返回 400，显式 [] 才表示清空，避免把详情对象原样回传时
// 因字段名不同（请求 user_ids / kb_ids，响应 member_ids / knowledge_base_ids）
// 误清空整组成员或绑定。
type replaceMembersRequest struct {
	UserIDs *[]string `json:"user_ids"`
}

type replaceAgentsRequest struct {
	AgentIDs *[]string `json:"agent_ids"`
}

type replaceKnowledgeBasesRequest struct {
	KBIDs *[]string `json:"kb_ids"`
}

type replaceUserGrantsRequest struct {
	UserID string                      `json:"user_id"`
	Grants *[]types.PermissionGrantRef `json:"grants"`
}

// ListGroups godoc
// @Summary      列出当前租户的权限组
// @Description  返回组详情：成员/agent/知识库集合与成员数。全员组成员动态展开，
// @Description  member_ids 恒为空，前端以 is_all_members 判断。
// @Tags         系统管理-权限组
// @Produce      json
// @Success      200  {array}   service.PermissionGroupDetail
// @Failure      400  {object}  map[string]interface{}  "请求缺少租户信息"
// @Failure      403  {object}  map[string]interface{}  "非系统管理员"
// @Failure      500  {object}  map[string]interface{}  "内部错误"
// @Router       /system/admin/permission-groups [get]
func (h *PermissionGroupHandler) ListGroups(c *gin.Context) {
	if !requireSystemAdmin(c) {
		return
	}
	tenantID, ok := permissionGroupTenantID(c)
	if !ok {
		return
	}
	details, err := h.svc.ListGroups(c.Request.Context(), tenantID)
	if err != nil {
		respondPermissionGroupError(c, err)
		return
	}
	c.JSON(http.StatusOK, details)
}

// GetGroup godoc
// @Summary      权限组详情
// @Tags         系统管理-权限组
// @Produce      json
// @Param        id   path      string  true  "权限组 ID"
// @Success      200  {object}  service.PermissionGroupDetail
// @Failure      401  {object}  map[string]interface{}  "未登录"
// @Failure      403  {object}  map[string]interface{}  "非系统管理员"
// @Failure      404  {object}  map[string]interface{}  "组不存在或不属于当前租户"
// @Failure      500  {object}  map[string]interface{}  "内部错误"
// @Router       /system/admin/permission-groups/{id} [get]
func (h *PermissionGroupHandler) GetGroup(c *gin.Context) {
	if !requireSystemAdmin(c) {
		return
	}
	tenantID, ok := permissionGroupTenantID(c)
	if !ok {
		return
	}
	detail, err := h.svc.GetGroup(c.Request.Context(), tenantID, c.Param("id"))
	if err != nil {
		respondPermissionGroupError(c, err)
		return
	}
	c.JSON(http.StatusOK, detail)
}

// CreateGroup godoc
// @Summary      创建权限组
// @Description  department_key 非空创建部门组；is_all_members=true 创建全员组。
// @Description  两者不能同时提供，也不能都为空。同部门键/同租户全员组已存在返回 409。
// @Tags         系统管理-权限组
// @Accept       json
// @Produce      json
// @Param        body  body      createPermissionGroupRequest  true  "建组参数"
// @Success      201   {object}  service.PermissionGroupDetail
// @Failure      400   {object}  map[string]interface{}  "参数不合法"
// @Failure      403   {object}  map[string]interface{}  "非系统管理员"
// @Failure      409   {object}  map[string]interface{}  "组已存在"
// @Failure      500   {object}  map[string]interface{}  "内部错误"
// @Router       /system/admin/permission-groups [post]
func (h *PermissionGroupHandler) CreateGroup(c *gin.Context) {
	if !requireSystemAdmin(c) {
		return
	}
	tenantID, ok := permissionGroupTenantID(c)
	if !ok {
		return
	}
	var req createPermissionGroupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体格式错误"})
		return
	}
	detail, err := h.svc.CreateGroup(c.Request.Context(), tenantID, service.CreatePermissionGroupInput{
		Name:          req.Name,
		DepartmentKey: req.DepartmentKey,
		IsAllMembers:  req.IsAllMembers,
	})
	if err != nil {
		respondPermissionGroupError(c, err)
		return
	}
	c.JSON(http.StatusCreated, detail)
}

// RenameGroup godoc
// @Summary      重命名权限组
// @Description  只修改 name；department_key / is_all_members 不可变，出现即 400。
// @Tags         系统管理-权限组
// @Accept       json
// @Produce      json
// @Param        id    path      string                       true  "权限组 ID"
// @Param        body  body      renamePermissionGroupRequest true  "新组名"
// @Success      200   {object}  service.PermissionGroupDetail
// @Failure      400   {object}  map[string]interface{}  "参数不合法或试图修改不可变字段"
// @Failure      403   {object}  map[string]interface{}  "非系统管理员"
// @Failure      404   {object}  map[string]interface{}  "组不存在或不属于当前租户"
// @Failure      500   {object}  map[string]interface{}  "内部错误"
// @Router       /system/admin/permission-groups/{id} [patch]
func (h *PermissionGroupHandler) RenameGroup(c *gin.Context) {
	if !requireSystemAdmin(c) {
		return
	}
	tenantID, ok := permissionGroupTenantID(c)
	if !ok {
		return
	}
	var req renamePermissionGroupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体格式错误"})
		return
	}
	if req.DepartmentKey != nil || req.IsAllMembers != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "department_key / is_all_members 不可修改"})
		return
	}
	detail, err := h.svc.RenameGroup(c.Request.Context(), tenantID, c.Param("id"), req.Name)
	if err != nil {
		respondPermissionGroupError(c, err)
		return
	}
	c.JSON(http.StatusOK, detail)
}

// DeleteGroup godoc
// @Summary      删除权限组
// @Description  删除部门组及其成员/agent/KB 绑定。全员组不允许删除，返回 400。
// @Tags         系统管理-权限组
// @Produce      json
// @Param        id   path      string  true  "权限组 ID"
// @Success      200  {object}  map[string]interface{}
// @Failure      400  {object}  map[string]interface{}  "试图删除全员组"
// @Failure      403  {object}  map[string]interface{}  "非系统管理员"
// @Failure      404  {object}  map[string]interface{}  "组不存在或不属于当前租户"
// @Failure      500  {object}  map[string]interface{}  "内部错误"
// @Router       /system/admin/permission-groups/{id} [delete]
func (h *PermissionGroupHandler) DeleteGroup(c *gin.Context) {
	if !requireSystemAdmin(c) {
		return
	}
	tenantID, ok := permissionGroupTenantID(c)
	if !ok {
		return
	}
	if err := h.svc.DeleteGroup(c.Request.Context(), tenantID, c.Param("id")); err != nil {
		respondPermissionGroupError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// ReplaceMembers godoc
// @Summary      批量覆盖组成员
// @Description  请求体 user_ids 是生效后的完整成员集合；重复调用结果一致（先清后设）。
// @Description  全员组不写显式成员，调用返回 400。
// @Tags         系统管理-权限组
// @Accept       json
// @Produce      json
// @Param        id    path      string                 true  "权限组 ID"
// @Param        body  body      replaceMembersRequest  true  "成员 ID 集合"
// @Success      200   {object}  service.PermissionGroupDetail
// @Failure      400   {object}  map[string]interface{}  "参数不合法或全员组不可写成员"
// @Failure      403   {object}  map[string]interface{}  "非系统管理员"
// @Failure      404   {object}  map[string]interface{}  "组不存在或不属于当前租户"
// @Failure      500   {object}  map[string]interface{}  "内部错误"
// @Router       /system/admin/permission-groups/{id}/members [put]
func (h *PermissionGroupHandler) ReplaceMembers(c *gin.Context) {
	if !requireSystemAdmin(c) {
		return
	}
	tenantID, ok := permissionGroupTenantID(c)
	if !ok {
		return
	}
	var req replaceMembersRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体格式错误"})
		return
	}
	if req.UserIDs == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少 user_ids（显式传 [] 表示清空）"})
		return
	}
	detail, err := h.svc.ReplaceMembers(c.Request.Context(), tenantID, c.Param("id"), *req.UserIDs)
	if err != nil {
		respondPermissionGroupError(c, err)
		return
	}
	c.JSON(http.StatusOK, detail)
}

// ReplaceAgents godoc
// @Summary      批量覆盖组绑定的 agent
// @Description  agent_ids 是生效后的完整集合；重复调用结果一致（先清后设）。
// @Tags         系统管理-权限组
// @Accept       json
// @Produce      json
// @Param        id    path      string                true  "权限组 ID"
// @Param        body  body      replaceAgentsRequest  true  "agent ID 集合"
// @Success      200   {object}  service.PermissionGroupDetail
// @Failure      400   {object}  map[string]interface{}  "参数不合法"
// @Failure      403   {object}  map[string]interface{}  "非系统管理员"
// @Failure      404   {object}  map[string]interface{}  "组不存在或不属于当前租户"
// @Failure      500   {object}  map[string]interface{}  "内部错误"
// @Router       /system/admin/permission-groups/{id}/agents [put]
func (h *PermissionGroupHandler) ReplaceAgents(c *gin.Context) {
	if !requireSystemAdmin(c) {
		return
	}
	tenantID, ok := permissionGroupTenantID(c)
	if !ok {
		return
	}
	var req replaceAgentsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体格式错误"})
		return
	}
	if req.AgentIDs == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少 agent_ids（显式传 [] 表示清空）"})
		return
	}
	detail, err := h.svc.ReplaceAgents(c.Request.Context(), tenantID, c.Param("id"), *req.AgentIDs)
	if err != nil {
		respondPermissionGroupError(c, err)
		return
	}
	c.JSON(http.StatusOK, detail)
}

// ReplaceKnowledgeBases godoc
// @Summary      批量覆盖组绑定的知识库
// @Description  kb_ids 是生效后的完整集合；重复调用结果一致（先清后设）。
// @Tags         系统管理-权限组
// @Accept       json
// @Produce      json
// @Param        id    path      string                         true  "权限组 ID"
// @Param        body  body      replaceKnowledgeBasesRequest   true  "知识库 ID 集合"
// @Success      200   {object}  service.PermissionGroupDetail
// @Failure      400   {object}  map[string]interface{}  "参数不合法"
// @Failure      403   {object}  map[string]interface{}  "非系统管理员"
// @Failure      404   {object}  map[string]interface{}  "组不存在或不属于当前租户"
// @Failure      500   {object}  map[string]interface{}  "内部错误"
// @Router       /system/admin/permission-groups/{id}/knowledge-bases [put]
func (h *PermissionGroupHandler) ReplaceKnowledgeBases(c *gin.Context) {
	if !requireSystemAdmin(c) {
		return
	}
	tenantID, ok := permissionGroupTenantID(c)
	if !ok {
		return
	}
	var req replaceKnowledgeBasesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体格式错误"})
		return
	}
	if req.KBIDs == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少 kb_ids（显式传 [] 表示清空）"})
		return
	}
	detail, err := h.svc.ReplaceKnowledgeBases(c.Request.Context(), tenantID, c.Param("id"), *req.KBIDs)
	if err != nil {
		respondPermissionGroupError(c, err)
		return
	}
	c.JSON(http.StatusOK, detail)
}

// GetUserGrants godoc
// @Summary      查询用户个人例外
// @Description  个人例外是用户级（不属于某个组），只读展示某用户在当前租户的 allow 集合。
// @Tags         系统管理-权限组
// @Produce      json
// @Param        user_id  query     string  true  "用户 ID"
// @Success      200      {object}  map[string]interface{}
// @Failure      400      {object}  map[string]interface{}  "user_id 不合法"
// @Failure      403      {object}  map[string]interface{}  "非系统管理员"
// @Failure      500      {object}  map[string]interface{}  "内部错误"
// @Router       /system/admin/permission-groups/user-grants [get]
func (h *PermissionGroupHandler) GetUserGrants(c *gin.Context) {
	if !requireSystemAdmin(c) {
		return
	}
	tenantID, ok := permissionGroupTenantID(c)
	if !ok {
		return
	}
	userID := strings.TrimSpace(c.Query("user_id"))
	grants, err := h.svc.GetUserGrants(c.Request.Context(), tenantID, userID)
	if err != nil {
		respondPermissionGroupError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"user_id": userID, "grants": grants})
}

// ReplaceUserGrants godoc
// @Summary      批量覆盖用户个人例外
// @Description  grants 是生效后的完整 allow 集合（resource_type 只能是 kb/agent）；
// @Description  重复调用结果一致。个人例外是用户级，响应返回生效后的集合。
// @Tags         系统管理-权限组
// @Accept       json
// @Produce      json
// @Param        body  body      replaceUserGrantsRequest  true  "用户与例外集合"
// @Success      200   {object}  map[string]interface{}
// @Failure      400   {object}  map[string]interface{}  "参数不合法（含非法资源类型）"
// @Failure      403   {object}  map[string]interface{}  "非系统管理员"
// @Failure      500   {object}  map[string]interface{}  "内部错误"
// @Router       /system/admin/permission-groups/user-grants [put]
func (h *PermissionGroupHandler) ReplaceUserGrants(c *gin.Context) {
	if !requireSystemAdmin(c) {
		return
	}
	tenantID, ok := permissionGroupTenantID(c)
	if !ok {
		return
	}
	var req replaceUserGrantsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体格式错误"})
		return
	}
	if strings.TrimSpace(req.UserID) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少 user_id"})
		return
	}
	if req.Grants == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少 grants（显式传 [] 表示清空）"})
		return
	}
	grants, err := h.svc.ReplaceUserGrants(
		c.Request.Context(), tenantID, req.UserID, *req.Grants,
	)
	if err != nil {
		respondPermissionGroupError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"user_id": strings.TrimSpace(req.UserID), "grants": grants})
}

// permissionGroupTenantID 取当前租户 ID；系统管理员操作必须落在明确租户内。
func permissionGroupTenantID(c *gin.Context) (uint64, bool) {
	tenantID, ok := types.TenantIDFromContext(c.Request.Context())
	if !ok || tenantID == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求缺少租户信息，请重新登录"})
		return 0, false
	}
	return tenantID, true
}

// respondPermissionGroupError 把服务层哨兵错误映射为 HTTP 状态码。
func respondPermissionGroupError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrAdminPermissionGroupNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "权限组不存在"})
	case errors.Is(err, service.ErrAdminPermissionGroupExists):
		c.JSON(http.StatusConflict, gin.H{"error": "权限组已存在"})
	case errors.Is(err, service.ErrAdminPermissionGroupInvalid):
		c.JSON(http.StatusBadRequest, gin.H{"error": "参数不合法"})
	case errors.Is(err, service.ErrAdminAllMembersImmutable):
		c.JSON(http.StatusBadRequest, gin.H{"error": "全员组不支持该操作"})
	default:
		logger.Errorf(c.Request.Context(), "[PermissionGroup] 管理端操作失败: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "操作失败"})
	}
}

package session

// agent 使用路径的拒绝标记（T21 / AC-27）。
// resolveAgent 只返回 (*CustomAgent, tenantID, sharedReadOnly)，无法直接
// 表达「agent 存在但调用者不可读」。解析失败时在 gin 上下文打标记，
// HTTP 入口据此把该 agent 按不存在拒绝（404），避免与「agent 不存在、
// 本轮回退默认配置」的正常分支混淆。

import "github.com/gin-gonic/gin"

const agentUseDeniedKey = "agent_use_denied"

// markAgentUseDenied 记录本请求的 agent_id 指向了调用者不可读的自身 agent。
func markAgentUseDenied(c *gin.Context) {
	c.Set(agentUseDeniedKey, true)
}

// agentUseDenied 报告本请求是否命中过不可读的自身 agent。
func agentUseDenied(c *gin.Context) bool {
	value, ok := c.Get(agentUseDeniedKey)
	if !ok {
		return false
	}
	denied, _ := value.(bool)
	return denied
}

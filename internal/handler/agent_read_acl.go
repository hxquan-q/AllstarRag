package handler

// agent 使用路径的读权限守卫（T21 / AC-27 / AC-29）。
// 未授权 agent 统一按不存在处理，不泄露存在性；解析器缺失或报错返回 503，
// 绝不回退为放行（D41）。

import (
	"github.com/Tencent/WeKnora/internal/application/access"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

// requireAgentReadable 校验调用者能否读取该 agent。
// 通过返回 true；否则已写入错误响应，调用方直接 return。
func requireAgentReadable(c *gin.Context, agent *types.CustomAgent) bool {
	if agent == nil {
		return true
	}
	allowed, err := access.CheckAgentRead(c.Request.Context(), agent.ID, agent.TenantID)
	if err != nil {
		_ = c.Error(apperrors.NewServiceUnavailableError("failed to verify agent read access"))
		return false
	}
	if !allowed {
		_ = c.Error(apperrors.NewNotFoundError("Agent not found"))
		return false
	}
	return true
}

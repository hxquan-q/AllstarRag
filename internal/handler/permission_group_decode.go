package handler

// 权限组写接口的严格 JSON 解码（F1）。
// 默认的 ShouldBindJSON 会静默忽略未知字段，例如调用方传
// {"effect":"deny"} 时会被当成 allow 落库。这里改用
// DisallowUnknownFields，未知字段整请求 400，避免语义被悄悄改写。

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
)

// decodeStrictJSON 解码请求体并拒绝未知字段与多余尾随内容。
// 解码失败统一返回 400，不把细节透给调用方。
func decodeStrictJSON(c *gin.Context, dst any) bool {
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体格式错误"})
		return false
	}
	// 只允许一个 JSON 值，后面再出现任何内容都视为格式错误。
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体格式错误"})
		return false
	}
	return true
}

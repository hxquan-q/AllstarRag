package docs_test

// P2 R8 复审补修红阶段（D4，Codex P2-R8-REVIEW-1201 业务轴 C12）：
// 邀请注册接口的 Swagger 契约必须区分「分享链接注册已入组」与「实名邀请
// 待接受」，并说明失效邀请不再完成注册。三份产物（docs.go 注册文档 /
// swagger.json / swagger.yaml）必须同步。
//
// 预期红：当前 register-by-invite 描述仍是多空间口径，未区分实名邀请与
// 失效邀请的处理。生成物待 devbox 上执行 make docs 后复核。

import (
	"strings"
	"testing"
)

func TestP2D4RegisterByInviteSwaggerDistinguishesInviteModes(t *testing.T) {
	for _, tt := range swaggerDocuments() {
		t.Run(tt.name, func(t *testing.T) {
			var spec r8SwaggerSpec
			if err := tt.parse(tt.loadSpec(t), &spec); err != nil {
				t.Fatalf("parse swagger: %v", err)
			}

			register, ok := spec.Paths["/auth/register-by-invite"]["post"]
			if !ok {
				t.Fatal("缺少 POST /auth/register-by-invite")
			}
			desc := register.Description

			if !strings.Contains(desc, "分享链接") && !strings.Contains(desc, "共享邀请链接") {
				t.Errorf("邀请注册描述必须点名分享链接：%q", desc)
			}
			if !strings.Contains(desc, "已加入") &&
				!strings.Contains(desc, "直接加入") &&
				!strings.Contains(desc, "自动加入") {
				t.Errorf("邀请注册描述必须说明分享链接注册后已完成入组：%q", desc)
			}
			if !strings.Contains(desc, "实名") || !strings.Contains(desc, "收件箱") {
				t.Errorf("邀请注册描述必须与实名邀请「登录后到收件箱接受」区分：%q", desc)
			}
			if !strings.Contains(desc, "失效") && !strings.Contains(desc, "撤销") {
				t.Errorf("邀请注册描述必须说明失效/撤销邀请的处理：%q", desc)
			}
			if !strings.Contains(desc, "拒绝") &&
				!strings.Contains(desc, "不创建") &&
				!strings.Contains(desc, "不可登录") {
				t.Errorf("邀请注册描述必须说明失效邀请不得完成注册/入组：%q", desc)
			}
		})
	}
}

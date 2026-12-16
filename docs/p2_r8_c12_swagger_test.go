package docs_test

// P2 R8 红阶段（C12，Codex #12）：邀请相关 Swagger 契约必须同步单租户语义。
//
// 契约（红阶段锁定，实现按此补注解并重生成三份产物）：
//   - 发出邀请：说明单租户下不自动加入、邀请保持待接受；
//   - 收件箱接受 / token 接受：说明默认空间邀请的一号一空间例外；
//   - 邀请注册：说明失败时清理新账号（不可登录）。
// 同时校验 docs.go / swagger.json / swagger.yaml 三份生成物一致。

import (
	"strings"
	"testing"
)

type r8SwaggerOperation struct {
	Description string                 `json:"description" yaml:"description"`
	Responses   map[string]interface{} `json:"responses" yaml:"responses"`
}

type r8SwaggerSpec struct {
	Paths map[string]map[string]r8SwaggerOperation `json:"paths" yaml:"paths"`
}

func TestP2R8InvitationSwaggerReflectsSingleTenant(t *testing.T) {
	for _, tt := range swaggerDocuments() {
		t.Run(tt.name, func(t *testing.T) {
			var spec r8SwaggerSpec
			if err := tt.parse(tt.loadSpec(t), &spec); err != nil {
				t.Fatalf("parse swagger: %v", err)
			}

			create, ok := spec.Paths["/tenants/{id}/invitations"]["post"]
			if !ok {
				t.Fatal("缺少 POST /tenants/{id}/invitations")
			}
			if !strings.Contains(create.Description, "单租户") ||
				!strings.Contains(create.Description, "待接受") {
				t.Errorf("发出邀请描述缺少单租户 pending 语义: %q", create.Description)
			}

			accept, ok := spec.Paths["/me/invitations/{inv_id}/accept"]["post"]
			if !ok {
				t.Fatal("缺少 POST /me/invitations/{inv_id}/accept")
			}
			if !strings.Contains(accept.Description, "单租户") ||
				!strings.Contains(accept.Description, "默认空间") {
				t.Errorf("收件箱接受描述缺少默认空间例外: %q", accept.Description)
			}

			token, ok := spec.Paths["/me/invitations/accept-by-token"]["post"]
			if !ok {
				t.Fatal("缺少 POST /me/invitations/accept-by-token")
			}
			if !strings.Contains(token.Description, "单租户") ||
				!strings.Contains(token.Description, "默认空间") {
				t.Errorf("token 接受描述缺少默认空间例外: %q", token.Description)
			}

			register, ok := spec.Paths["/auth/register-by-invite"]["post"]
			if !ok {
				t.Fatal("缺少 POST /auth/register-by-invite")
			}
			if !strings.Contains(register.Description, "失败") ||
				(!strings.Contains(register.Description, "物理删除") &&
					!strings.Contains(register.Description, "不可登录")) {
				t.Errorf("邀请注册描述缺少失败清理语义: %q", register.Description)
			}
		})
	}
}

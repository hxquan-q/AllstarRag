package docs_test

// P2 fix_round 12 R12-R3 红阶段（L5）：Swagger 行为注解补 5 处单租户语义。
//
// 来源：REVIEW-ALLSTARRAG-P2-FULL-2026-12-07-SUMMARY.md「Swagger 注解（C9）」；
// 06-review-fixes.md「P2 R12-R3」L5。
//
// 契约（② 补注解并 make docs 重生成三份产物）：
//   - /me/invitations 与 pending-count：单租户外壳下只限默认空间；
//   - /tenants、/tenants/all、/tenants/search：隐藏平台空间 10000；
//   - /organizations/{id}/search-tenants（组织邀请候选）：隐藏 10000；
//   - /auth/me、/auth/validate：受限会话 tenant=null。
//
// 本文件只改测试，不碰实现；docs 产物由 ② 生成。

import (
	"strings"
	"testing"
)

func p2R12R3ContainsAny(text string, want ...string) bool {
	for _, item := range want {
		if strings.Contains(text, item) {
			return true
		}
	}
	return false
}

func p2R12R3Operation(
	t *testing.T,
	spec r8SwaggerSpec,
	path, method string,
) r8SwaggerOperation {
	t.Helper()
	operations, ok := spec.Paths[path]
	if !ok {
		t.Fatalf("缺少 Swagger path %s", path)
	}
	op, ok := operations[method]
	if !ok {
		t.Fatalf("缺少 %s %s", strings.ToUpper(method), path)
	}
	return op
}

// L5-1（预期红）：5 处行为注解必须写进 Swagger（三份产物一致）。
func TestP2R12R3SwaggerSingleTenantSemantics(t *testing.T) {
	for _, tt := range swaggerDocuments() {
		t.Run(tt.name, func(t *testing.T) {
			var spec r8SwaggerSpec
			if err := tt.parse(tt.loadSpec(t), &spec); err != nil {
				t.Fatalf("parse swagger: %v", err)
			}

			inbox := p2R12R3Operation(t, spec, "/me/invitations", "get")
			if !strings.Contains(inbox.Description, "默认空间") ||
				!p2R12R3ContainsAny(inbox.Description, "单租户", "外壳") {
				t.Errorf("/me/invitations 描述缺少单租户只限默认空间语义: %q", inbox.Description)
			}

			pending := p2R12R3Operation(t, spec, "/me/invitations/pending-count", "get")
			if !strings.Contains(pending.Description, "默认空间") ||
				!p2R12R3ContainsAny(pending.Description, "单租户", "外壳") {
				t.Errorf("pending-count 描述缺少单租户只统计默认空间语义: %q", pending.Description)
			}

			for _, path := range []string{"/tenants", "/tenants/all", "/tenants/search"} {
				op := p2R12R3Operation(t, spec, path, "get")
				if !strings.Contains(op.Description, "10000") ||
					!p2R12R3ContainsAny(op.Description, "隐藏", "不含", "排除", "过滤") {
					t.Errorf("%s 描述缺少隐藏平台空间 10000 语义: %q", path, op.Description)
				}
			}

			candidates := p2R12R3Operation(t, spec, "/organizations/{id}/search-tenants", "get")
			if !strings.Contains(candidates.Description, "10000") ||
				!p2R12R3ContainsAny(candidates.Description, "隐藏", "不含", "排除", "过滤") {
				t.Errorf("组织邀请候选描述缺少隐藏 10000 语义: %q", candidates.Description)
			}

			// D2：/auth/me 仍是受限会话 tenant=null；/auth/validate 改为实际
			// 行为——响应不含顶层 tenant 字段（受限会话同样如此）。
			me := p2R12R3Operation(t, spec, "/auth/me", "get")
			if !strings.Contains(me.Description, "受限") ||
				!strings.Contains(me.Description, "null") {
				t.Errorf("/auth/me 描述缺少受限会话 tenant=null 语义: %q", me.Description)
			}

			validate := p2R12R3Operation(t, spec, "/auth/validate", "get")
			if strings.Contains(validate.Description, "tenant=null") {
				t.Errorf("/auth/validate 描述不应再声称 tenant=null（实际响应无顶层 tenant）: %q",
					validate.Description)
			}
			if !strings.Contains(validate.Description, "不含顶层 tenant") {
				t.Errorf("/auth/validate 描述缺少「响应不含顶层 tenant 字段」语义: %q",
					validate.Description)
			}
		})
	}
}

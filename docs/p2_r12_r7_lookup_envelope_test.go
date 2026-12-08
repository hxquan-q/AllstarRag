package docs_test

// P2 fix_round 12 R12-R7 红阶段（R7-1）。
//
// 来源：06-review-fixes.md「P2 R12-R7」R7-1。POST /auth/invitations/lookup
// 运行时返回 `{success, data}` envelope，但 Swagger 200 仍标注为扁平的
// invitationLookupResponse。契约：
//   - 200 schema 必须是 envelope（含 success 与 data）；
//   - data 必须解析到邀请上下文模型，且含 single_tenant；
//   - 三份产物（registered document / swagger.json / swagger.yaml）一致。
//
// 红阶段预期：当前 200 直接 $ref 扁平 invitationLookupResponse → RED。

import (
	"strings"
	"testing"
)

type r7Schema struct {
	Ref        string               `json:"$ref" yaml:"$ref"`
	Type       string               `json:"type" yaml:"type"`
	Properties map[string]r7Schema  `json:"properties" yaml:"properties"`
}

type r7Response struct {
	Schema r7Schema `json:"schema" yaml:"schema"`
}

type r7Operation struct {
	Responses map[string]r7Response `json:"responses" yaml:"responses"`
}

type r7Spec struct {
	Paths       map[string]map[string]r7Operation `json:"paths" yaml:"paths"`
	Definitions map[string]r7Schema               `json:"definitions" yaml:"definitions"`
}

// r7ResolveSchema 解析 $ref 到 definitions；内联 schema 原样返回。
func r7ResolveSchema(spec r7Spec, schema r7Schema) (r7Schema, bool) {
	if schema.Ref == "" {
		return schema, true
	}
	const prefix = "#/definitions/"
	if !strings.HasPrefix(schema.Ref, prefix) {
		return r7Schema{}, false
	}
	def, ok := spec.Definitions[strings.TrimPrefix(schema.Ref, prefix)]
	return def, ok
}

func TestP2R12R7LookupInvitationSwaggerEnvelope(t *testing.T) {
	for _, tt := range swaggerDocuments() {
		t.Run(tt.name, func(t *testing.T) {
			var spec r7Spec
			if err := tt.parse(tt.loadSpec(t), &spec); err != nil {
				t.Fatalf("parse swagger: %v", err)
			}
			op, ok := spec.Paths["/auth/invitations/lookup"]["post"]
			if !ok {
				t.Fatal("缺少 POST /auth/invitations/lookup")
			}
			resp, ok := op.Responses["200"]
			if !ok {
				t.Fatal("缺少 200 响应")
			}
			envelope, ok := r7ResolveSchema(spec, resp.Schema)
			if !ok {
				t.Fatalf("200 schema 无法解析: %+v", resp.Schema)
			}
			if _, ok := envelope.Properties["success"]; !ok {
				t.Errorf("200 schema 必须是 envelope（含 success 字段），实际=%+v", envelope)
			}
			dataSchema, ok := envelope.Properties["data"]
			if !ok {
				t.Fatalf("200 envelope 缺少 data 字段，实际=%+v", envelope)
			}
			dataModel, ok := r7ResolveSchema(spec, dataSchema)
			if !ok {
				t.Fatalf("data schema 无法解析: %+v", dataSchema)
			}
			if _, ok := dataModel.Properties["single_tenant"]; !ok {
				t.Errorf("data 必须含 single_tenant 字段，实际=%+v", dataModel)
			}
			if _, ok := dataModel.Properties["tenant_id"]; !ok {
				t.Errorf("data 必须仍是邀请上下文（含 tenant_id），实际=%+v", dataModel)
			}
		})
	}
}

package handler

// T09 列表接口的 Swagger 产物断言（C9）。
//
// 直接读仓库里的 docs/swagger.json，断言新路径 `get` 存在，包含 q/status/
// page/page_size 查询参数与 400/403/500 响应，且响应 DTO 不含 mobile 等字段。
// 不重新生成，避免测试依赖 make docs 工具链。

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"
)

func TestYunzhijiaT09SwaggerHasEmployeesListEndpoint(t *testing.T) {
	raw, err := os.ReadFile("../../docs/swagger.json")
	if err != nil {
		t.Fatalf("读取 docs/swagger.json 失败: %v", err)
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("解析 swagger.json 失败: %v", err)
	}

	const path = "/system/admin/yunzhijia/employees"
	ops, ok := doc.Paths[path]
	if !ok {
		t.Fatalf("swagger 缺少路径 %s", path)
	}
	rawGet, ok := ops["get"]
	if !ok {
		t.Fatalf("swagger 路径 %s 缺少方法 get", path)
	}

	var op struct {
		Parameters []struct {
			Name string `json:"name"`
			In   string `json:"in"`
		} `json:"parameters"`
		Responses map[string]json.RawMessage `json:"responses"`
	}
	if err := json.Unmarshal(rawGet, &op); err != nil {
		t.Fatalf("解析 get 操作失败: %v", err)
	}

	gotParams := make([]string, 0, len(op.Parameters))
	for _, param := range op.Parameters {
		if param.In == "query" {
			gotParams = append(gotParams, param.Name)
		}
	}
	sort.Strings(gotParams)
	wantParams := []string{"page", "page_size", "q", "status"}
	if strings.Join(gotParams, ",") != strings.Join(wantParams, ",") {
		t.Fatalf("query 参数=%v，期望 %v", gotParams, wantParams)
	}

	for _, code := range []string{"200", "400", "403", "500"} {
		if _, ok := op.Responses[code]; !ok {
			t.Fatalf("get 缺少响应码 %s", code)
		}
	}
}

func TestYunzhijiaT09SwaggerEmployeeItemExcludesSensitiveFields(t *testing.T) {
	raw, err := os.ReadFile("../../docs/swagger.json")
	if err != nil {
		t.Fatalf("读取 docs/swagger.json 失败: %v", err)
	}
	var doc struct {
		Definitions map[string]struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"definitions"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("解析 swagger.json 失败: %v", err)
	}
	const itemDef = "github_com_Tencent_WeKnora_internal_application_service.YunzhijiaEmployeeItem"
	pageDef := "github_com_Tencent_WeKnora_internal_application_service.YunzhijiaEmployeePage"

	def, ok := doc.Definitions[itemDef]
	if !ok {
		t.Fatalf("swagger 缺少定义 %s", itemDef)
	}
	wantProps := []string{
		"open_id", "name", "department", "status", "has_local_account",
		"email", "username", "blocked", "last_synced_at",
	}
	for _, prop := range wantProps {
		if _, ok := def.Properties[prop]; !ok {
			t.Fatalf("%s 缺少属性 %s", itemDef, prop)
		}
	}
	for _, forbidden := range []string{
		"mobile", "ticket", "token", "password", "user_id",
	} {
		if _, ok := def.Properties[forbidden]; ok {
			t.Fatalf("%s 不得包含敏感字段 %s", itemDef, forbidden)
		}
	}

	page, ok := doc.Definitions[pageDef]
	if !ok {
		t.Fatalf("swagger 缺少定义 %s", pageDef)
	}
	for _, prop := range []string{"items", "total", "page", "page_size"} {
		if _, ok := page.Properties[prop]; !ok {
			t.Fatalf("%s 缺少属性 %s", pageDef, prop)
		}
	}
}

func TestYunzhijiaT09SwaggerYamlAndDocsIncludeEmployeesPath(t *testing.T) {
	yamlRaw, err := os.ReadFile("../../docs/swagger.yaml")
	if err != nil {
		t.Fatalf("读取 docs/swagger.yaml 失败: %v", err)
	}
	yamlBody := string(yamlRaw)
	for _, want := range []string{
		"/system/admin/yunzhijia/employees:",
		"github_com_Tencent_WeKnora_internal_application_service.YunzhijiaEmployeePage:",
		"github_com_Tencent_WeKnora_internal_application_service.YunzhijiaEmployeeItem:",
	} {
		if !strings.Contains(yamlBody, want) {
			t.Fatalf("swagger.yaml 缺少 %q", want)
		}
	}

	docsGo, err := os.ReadFile("../../docs/docs.go")
	if err != nil {
		t.Fatalf("读取 docs/docs.go 失败: %v", err)
	}
	if !strings.Contains(string(docsGo), `"/system/admin/yunzhijia/employees"`) {
		t.Fatal("docs.go 缺少 /system/admin/yunzhijia/employees 路径")
	}
}

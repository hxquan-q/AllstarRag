package docs_test

// T11 票级验收（C9）：云之家摘要的瞬时计数字段必须进入 Swagger 三份产物
// （docs 包内嵌文档、swagger.json、swagger.yaml）。
//
// 只新增测试文件，不重新生成文档；生产实现与生成物由 T11 提交提供。

import (
	"testing"
)

func TestT11YunzhijiaSummarySwaggerFields(t *testing.T) {
	const (
		preview = "github_com_Tencent_WeKnora_internal_application_service.YunzhijiaPreviewResult"
		run     = "github_com_Tencent_WeKnora_internal_types.YunzhijiaSyncRun"
	)
	required := map[string][]string{
		preview: {"new_group_count", "transferred_count"},
		run:     {"created_group_count", "transferred_count"},
	}

	for _, tt := range swaggerDocuments() {
		t.Run(tt.name, func(t *testing.T) {
			var spec struct {
				Definitions map[string]struct {
					Properties map[string]any `json:"properties" yaml:"properties"`
				} `json:"definitions" yaml:"definitions"`
			}
			if err := tt.parse(tt.loadSpec(t), &spec); err != nil {
				t.Fatalf("解析 Swagger 产物失败: %v", err)
			}
			for definition, fields := range required {
				properties := spec.Definitions[definition].Properties
				if properties == nil {
					t.Fatalf("Swagger 缺少定义 %s", definition)
				}
				for _, field := range fields {
					if _, ok := properties[field]; !ok {
						t.Errorf("%s 缺少字段 %s", definition, field)
					}
				}
			}
		})
	}
}

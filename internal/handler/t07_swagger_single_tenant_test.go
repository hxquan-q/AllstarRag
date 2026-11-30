package handler

// P2 T07 票级验收（T07-4 / C9）：Swagger 能力投影含 single_tenant，
// 且与 CapabilitiesResponse 的 JSON 字段一一对应，防止注解/生成物漂移。

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

type t07SwaggerProperty struct {
	Type string `yaml:"type" json:"type"`
}

type t07SwaggerSchema struct {
	Properties map[string]t07SwaggerProperty `yaml:"properties" json:"properties"`
}

type t07SwaggerOperation struct {
	Description string `yaml:"description" json:"description"`
}

type t07SwaggerDoc struct {
	Definitions map[string]t07SwaggerSchema               `yaml:"definitions" json:"definitions"`
	Paths       map[string]map[string]t07SwaggerOperation `yaml:"paths" json:"paths"`
}

// t07CapabilitiesPropertyNames 返回 Swagger schema 的字段名集合。
func t07CapabilitiesPropertyNames(props map[string]t07SwaggerProperty) []string {
	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	return names
}

func TestT07SwaggerCapabilitiesSingleTenant(t *testing.T) {
	yamlRaw, err := os.ReadFile("../../docs/swagger.yaml")
	require.NoError(t, err)
	var yamlDoc t07SwaggerDoc
	require.NoError(t, yaml.Unmarshal(yamlRaw, &yamlDoc))

	schema, ok := yamlDoc.Definitions["internal_handler.CapabilitiesResponse"]
	require.True(t, ok)
	require.Equal(t, "boolean", schema.Properties["single_tenant"].Type)
	require.Contains(t, yamlDoc.Paths["/auth/capabilities"]["get"].Description, "单租户外壳开关",
		"端点描述必须与 handler 注解一致")

	jsonRaw, err := os.ReadFile("../../docs/swagger.json")
	require.NoError(t, err)
	var jsonDoc t07SwaggerDoc
	require.NoError(t, json.Unmarshal(jsonRaw, &jsonDoc))
	require.Equal(t, "boolean",
		jsonDoc.Definitions["internal_handler.CapabilitiesResponse"].Properties["single_tenant"].Type)

	// 结构体 JSON 字段必须与生成文档字段集合完全一致。
	structFields := make([]string, 0, 4)
	rt := reflect.TypeOf(CapabilitiesResponse{})
	for i := 0; i < rt.NumField(); i++ {
		name := strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]
		structFields = append(structFields, name)
		if name == "single_tenant" {
			require.Equal(t, "bool", rt.Field(i).Type.Name())
		}
	}
	require.ElementsMatch(t, structFields, t07CapabilitiesPropertyNames(schema.Properties))

	// docs.go 是 swag 的运行时副本，必须同步包含该字段。
	docsGo, err := os.ReadFile("../../docs/docs.go")
	require.NoError(t, err)
	require.Contains(t, string(docsGo), `"single_tenant"`)
}

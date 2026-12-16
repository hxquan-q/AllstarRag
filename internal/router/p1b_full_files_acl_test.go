package router

// P1b 全量审查增量红阶段（A13/M1，router 入口）：
// 裸物理路径的编码变体（local:///42/...、//、/./）在反查 KB 绑定前必须
// 规范化，否则 location hash 落空会被误判成「非 KB 资源」，只按路径租户
// 放行，从而绕过 KB 读 ACL。夹具按资源登记的 canonical 物理路径做
// location hash 查表（与生产 repo.GetByTenantLocation 同语义），因此只有
// 生产代码先把引用规范化为登记形态，反查才会命中。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
)

const (
	p1bFullFilesKB        = "kb-p1b-full-secret"
	p1bFullRegisteredPath = "local://42/p1b-full/a.png"
)

// p1bFullRawVariants 是 M1 列出的三种编码变体，规范化后都等价于
// p1bFullRegisteredPath。
var p1bFullRawVariants = []struct {
	name string
	path string
}{
	{"triple_slash", "local:///42/p1b-full/a.png"},
	{"double_slash", "local://42//p1b-full/a.png"},
	{"dot_segment", "local://42/./p1b-full/a.png"},
}

// p1bLocationHash 复刻生产 resourceLocationHash（sha256 十六进制）。
func p1bLocationHash(location string) string {
	sum := sha256.Sum256([]byte(location))
	return hex.EncodeToString(sum[:])
}

// p1bHashBoundCatalog 模拟资源仓库的 location-hash 反查：绑定按「登记时的
// canonical 物理路径」建键，查询时对收到的引用原样取 hash，不做任何规范化。
// 这正是生产 repo.GetByTenantLocation 的行为——引用变形就查不到。
type p1bHashBoundCatalog struct {
	interfaces.ResourceCatalog
	bindings map[string]*types.MessageFileBindings
	lookups  []string
}

func (c *p1bHashBoundCatalog) ResolvePath(
	_ context.Context, value string,
) (string, *types.StoredResource, error) {
	// 生产实现：非 resource:// 引用原样返回，不解析成资源。
	return value, nil, nil
}

func (c *p1bHashBoundCatalog) GetMessageFileBindings(
	_ context.Context, _ uint64, reference, _ string,
) (*types.MessageFileBindings, error) {
	c.lookups = append(c.lookups, reference)
	if bindings, ok := c.bindings[p1bLocationHash(reference)]; ok {
		return bindings, nil
	}
	return &types.MessageFileBindings{}, nil
}

func (c *p1bHashBoundCatalog) IsReferencedByKnowledgeBase(
	context.Context, uint64, string, string,
) (bool, error) {
	return true, nil
}

func p1bBoundCatalog() *p1bHashBoundCatalog {
	return &p1bHashBoundCatalog{
		bindings: map[string]*types.MessageFileBindings{
			p1bLocationHash(p1bFullRegisteredPath): {
				KnowledgeBaseIDs: []string{p1bFullFilesKB},
			},
		},
	}
}

// TestP1bFullFilesRejectsRawPathVariantOfBoundResource 覆盖 A13/M1：
// 未授权调用者用三种编码变体请求已绑定 KB 的文件，必须 403 且不得打开
// 存储；当前反查按原串取 hash 落空 → 回落路径租户校验（同租户）→ 200（红）。
func TestP1bFullFilesRejectsRawPathVariantOfBoundResource(t *testing.T) {
	for _, variant := range p1bFullRawVariants {
		t.Run(variant.name, func(t *testing.T) {
			catalog := p1bBoundCatalog()
			code, called, _ := cp3ServeFiles(t, cp3ACL(), catalog, variant.path)

			assert.False(t, called, "未授权 KB 绑定文件不得打开存储")
			assert.Equal(t, http.StatusForbidden, code,
				"变体 %q 绑定到不可读 KB，必须 403（反查前先规范化）", variant.path)
			t.Logf("catalog lookups: %v", catalog.lookups)
		})
	}
}

// TestP1bFullFilesServesRawPathVariantWhenAuthorized 是 A13 守卫：
// 已授权调用者用同样的三种变体必须照常读到文件（修复不得把正常路径打死）。
func TestP1bFullFilesServesRawPathVariantWhenAuthorized(t *testing.T) {
	for _, variant := range p1bFullRawVariants {
		t.Run(variant.name, func(t *testing.T) {
			catalog := p1bBoundCatalog()
			code, called, _ := cp3ServeFiles(t, cp3ACL(p1bFullFilesKB), catalog, variant.path)

			assert.True(t, called, "已授权 KB 绑定的物理路径应照常读取")
			assert.Equal(t, http.StatusOK, code,
				"变体 %q 绑定到可读 KB，必须放行", variant.path)
			t.Logf("catalog lookups: %v", catalog.lookups)
		})
	}
}

// B3 组合守卫：storage://<backendID>/ 包裹后再叠加裸路径编码变体。
// 规范化必须同时 unwrap storage:// 并清洗内层 provider 路径，否则包裹形态
// 仍会让 location hash 落空、绕过 KB 读 ACL。
const p1bWrappedRegisteredPath = "storage://minio/local://42/p1b-full/a.png"

var p1bWrappedRawVariant = "storage://minio/local:///42/p1b-full/a.png"

func p1bWrappedBoundCatalog() *p1bHashBoundCatalog {
	return &p1bHashBoundCatalog{
		bindings: map[string]*types.MessageFileBindings{
			p1bLocationHash(p1bWrappedRegisteredPath): {
				KnowledgeBaseIDs: []string{p1bFullFilesKB},
			},
		},
	}
}

// TestP1bFullFilesRejectsWrappedRawPathVariantOfBoundResource 覆盖 B3：
// 未授权调用者用 storage:// 包裹的三层斜杠变体请求已绑定 KB 的文件，
// 必须 403 且不得打开存储。
func TestP1bFullFilesRejectsWrappedRawPathVariantOfBoundResource(t *testing.T) {
	catalog := p1bWrappedBoundCatalog()
	code, called, _ := cp3ServeFiles(t, cp3ACL(), catalog, p1bWrappedRawVariant)

	assert.False(t, called, "未授权 KB 绑定文件不得打开存储")
	assert.Equal(t, http.StatusForbidden, code,
		"storage:// 包裹变体绑定到不可读 KB，必须 403（unwrap + 清洗内层路径）")
	t.Logf("catalog lookups: %v", catalog.lookups)
}

// TestP1bFullFilesServesWrappedRawPathVariantWhenAuthorized 是 B3 守卫：
// 已授权调用者用同样的包裹变体必须照常读到文件。
func TestP1bFullFilesServesWrappedRawPathVariantWhenAuthorized(t *testing.T) {
	catalog := p1bWrappedBoundCatalog()
	code, called, _ := cp3ServeFiles(t, cp3ACL(p1bFullFilesKB), catalog, p1bWrappedRawVariant)

	assert.True(t, called, "已授权 KB 绑定的包裹路径应照常读取")
	assert.Equal(t, http.StatusOK, code,
		"storage:// 包裹变体绑定到可读 KB，必须放行")
	t.Logf("catalog lookups: %v", catalog.lookups)
}

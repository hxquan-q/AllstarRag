package router

// 文件直取入口的 KB 读权限判定（T21 / AC-28 / AC-29）。
// 已注册资源必须按资源反查所属知识库，任一可读即放行；目录不支持反查或
// 反查报错一律拒绝。非 KB 绑定（纯消息产物等）返回 resourceKBNotBound，
// 由调用方回落到既有的路径租户校验（非 KB 读路径）。

import (
	"context"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// resourceKBReadState 表示已注册资源与知识库的绑定关系及调用者的读权限。
type resourceKBReadState int

const (
	// resourceKBNotBound：资源未绑定任何知识库，属非 KB 读路径。
	resourceKBNotBound resourceKBReadState = iota
	// resourceKBReadable：资源绑定的知识库中至少有一个调用者可读。
	resourceKBReadable
	// resourceKBForbidden：资源绑定的知识库都不可读，或无法完成判定。
	resourceKBForbidden
)

// checkResourceKBRead 反查资源绑定的知识库并校验读 ACL。
// 第二个返回值非 nil 表示解析器缺失/报错，调用方必须 fail-closed。
func checkResourceKBRead(
	ctx context.Context,
	catalog interfaces.ResourceCatalog,
	reference string,
	tenantID uint64,
) (resourceKBReadState, error) {
	lookup, ok := catalog.(interfaces.MessageFileBindingLookup)
	if !ok {
		// 目录无法回答「这个资源属于哪些知识库」时，不能假定它不在任何
		// 知识库里，只能拒绝。
		return resourceKBForbidden, nil
	}
	bindings, err := lookup.GetMessageFileBindings(ctx, tenantID, reference, "")
	if err != nil {
		return resourceKBForbidden, err
	}
	if bindings == nil || len(bindings.KnowledgeBaseIDs) == 0 {
		return resourceKBNotBound, nil
	}
	for _, kbID := range bindings.KnowledgeBaseIDs {
		allowed, aclErr := access.CheckKBRead(ctx, kbID, tenantID)
		if aclErr != nil {
			return resourceKBForbidden, aclErr
		}
		if allowed {
			return resourceKBReadable, nil
		}
	}
	return resourceKBForbidden, nil
}

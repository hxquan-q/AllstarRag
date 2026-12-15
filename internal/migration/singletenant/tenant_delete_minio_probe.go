package singletenant

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// minioProbeTimeout 是单个 MinIO store 只读探测的超时；连接失败不能长时间挂起。
const minioProbeTimeout = 10 * time.Second

// credentialSource 返回该 store 的凭据来源标签：DB 配置的 store 为 backend:<id>，
// 环境变量/默认 store 为 env（凭据隔离，供探测失败报错点名）。
func (c objectStoreConfig) credentialSource() string {
	if id := strings.TrimSpace(c.BackendID); id != "" {
		return "backend:" + id
	}
	return "env"
}

func newMinioProbeClient(store objectStoreConfig) (*minio.Client, error) {
	if store.Endpoint == "" || store.Bucket == "" {
		return nil, fmt.Errorf("MinIO 存储配置缺少 endpoint 或 bucket")
	}
	client, err := minio.New(store.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(store.AccessKeyID, store.SecretAccessKey, ""),
		Secure: store.UseSSL,
		// MaxRetries=1 即关闭重试（minio-go 默认重试 10 次），避免连接失败用例挂起。
		MaxRetries: 1,
	})
	if err != nil {
		return nil, fmt.Errorf("初始化 MinIO 客户端失败：%w", err)
	}
	return client, nil
}

// minioProbeOutcome 是单 store 只读探测结果；Reason 为空表示 PASS，
// 否则为结果行里的 reason（认证 / bucket不存在 / 连接）。
type minioProbeOutcome struct {
	Reason string
	Err    error
}

// probeMinioStoreReadOnly 对单个 store 做一次只读 ListObjects（maxKeys=1，
// 前缀 <tenant>/）；认证失败、bucket 不存在、连接失败都返回带空间/bucket/来源的错误。
func probeMinioStoreReadOnly(ctx context.Context, tenantID uint64, store objectStoreConfig) error {
	return probeMinioStoreOutcome(ctx, tenantID, store).Err
}

// probeMinioStoreOutcome 执行只读探测并区分失败类别，供逐 store 结果行输出 reason。
func probeMinioStoreOutcome(
	ctx context.Context, tenantID uint64, store objectStoreConfig,
) minioProbeOutcome {
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, minioProbeTimeout)
	defer cancel()
	client, err := newMinioProbeClient(store)
	if err != nil {
		return minioProbeOutcome{
			Reason: "连接",
			Err: fmt.Errorf("空间 %d bucket %s 凭据来源 %s：%w",
				tenantID, store.Bucket, store.credentialSource(), err),
		}
	}
	objects := client.ListObjects(probeCtx, store.Bucket, minio.ListObjectsOptions{
		Prefix:    minioPrefixForTenant(tenantID),
		Recursive: true,
		MaxKeys:   1,
	})
	object, ok := <-objects
	if ok && object.Err != nil {
		reason, detail := classifyMinioProbeError(object.Err)
		return minioProbeOutcome{
			Reason: reason,
			Err: fmt.Errorf("空间 %d bucket %s 凭据来源 %s：%s",
				tenantID, store.Bucket, store.credentialSource(), detail),
		}
	}
	if !ok && probeCtx.Err() != nil {
		return minioProbeOutcome{
			Reason: "连接",
			Err: fmt.Errorf("空间 %d bucket %s 凭据来源 %s：连接或列举失败（%v）",
				tenantID, store.Bucket, store.credentialSource(), probeCtx.Err()),
		}
	}
	return minioProbeOutcome{}
}

// classifyMinioProbeError 把探测错误归类为结果行 reason 与可读说明。
func classifyMinioProbeError(err error) (string, string) {
	response := minio.ToErrorResponse(err)
	switch response.Code {
	case "InvalidAccessKeyId", "SignatureDoesNotMatch", "AccessDenied",
		"InvalidToken", "ExpiredToken", "AuthorizationHeaderMalformed":
		detail := strings.TrimSpace(response.Message)
		if detail == "" {
			detail = err.Error()
		}
		return "认证", fmt.Sprintf("认证/凭据失败（%s：%s）", response.Code, detail)
	case "NoSuchBucket":
		return "bucket不存在", "bucket 不存在（NoSuchBucket）：请核对 MINIO_ENDPOINT 与 bucket 配置后重跑"
	}
	if isMinioNoSuchBucket(err) {
		return "bucket不存在", "bucket 不存在（NoSuchBucket）：请核对 MINIO_ENDPOINT 与 bucket 配置后重跑"
	}
	return "连接", fmt.Sprintf("连接或列举失败（%v）", err)
}

// logStorageAuthResult 输出逐 store 探测结果行（R7-2 固定格式）。
func logStorageAuthResult(
	env *Env, tenantID uint64, store objectStoreConfig, result, reason string,
) {
	if env == nil {
		return
	}
	line := fmt.Sprintf("[storage-auth] space=%d bucket=%s source=%s result=%s",
		tenantID, store.Bucket, store.credentialSource(), result)
	if reason != "" {
		line += " reason=" + reason
	}
	env.Logf("%s", line)
}

// probePlanMinioStores 按 T18 当前计划对每个将删 MinIO store 做只读探测；
// objects-done 的空间不再删对象，输出 SKIP 行且不发请求（M3 重跑）。
// 每个 store 都探测/输出后汇总错误，避免首个失败掩盖其余 store 的结果行。
func probePlanMinioStores(ctx context.Context, env *Env, plan *tenantDeletePlan) error {
	if plan == nil {
		return nil
	}
	var failures []string
	for _, target := range plan.Targets {
		for _, store := range target.Stores {
			if store.Provider != "minio" {
				continue
			}
			if target.ObjectsDone {
				logStorageAuthResult(env, target.ID, store, "SKIP", objectsDoneMarkerStatus)
				continue
			}
			outcome := probeMinioStoreOutcome(ctx, target.ID, store)
			if outcome.Err != nil {
				logStorageAuthResult(env, target.ID, store, "FAIL", outcome.Reason)
				failures = append(failures, outcome.Err.Error())
				continue
			}
			logStorageAuthResult(env, target.ID, store, "PASS", "")
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("%s", strings.Join(failures, "；"))
	}
	return nil
}

// gateLocalBasesWritableAndMinioProbe 在 Preflight 阶段复核本地写权限，
// 并用当时的计划再探测一次 MinIO store 认证/桶（防止入口之后新出现的 store 漏检）。
func gateLocalBasesWritableAndMinioProbe(env *Env, plan *tenantDeletePlan) error {
	if err := gateLocalBasesWritable(plan); err != nil {
		return err
	}
	return probePlanMinioStores(context.Background(), env, plan)
}

// loadDeleteTargetIDsReadOnly 以只读方式取待删空间 ID 与既有删除子步骤 ID，
// 与 buildTenantDeletePlan 的 AllIDs 口径一致，供入口探测计算删除清单指纹。
func loadDeleteTargetIDsReadOnly(env *Env) ([]uint64, error) {
	rows, err := loadDeleteTenantRows(env)
	if err != nil {
		return nil, err
	}
	seen := make(map[uint64]bool, len(rows))
	ids := make([]uint64, 0, len(rows))
	for _, row := range rows {
		if seen[row.ID] {
			continue
		}
		seen[row.ID] = true
		ids = append(ids, row.ID)
	}
	subIDs, err := loadDeleteSubStepIDs(env)
	if err != nil {
		return nil, err
	}
	for _, id := range subIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, nil
}

// probeDeleteMinioStoresReadOnly 在 Registry.Run 开头、任何 DB 写/步骤表之前，
// 轻量解析待删空间将用到的 MinIO store（DB 配置 + B1 纳入的 env 默认 store）
// 并逐个只读探测；不构建完整计划，也不跑任何数据门禁。
// 同指纹/同清单已有 objects-done 标记的空间输出 SKIP 且不发 ListObjects（R7-1/R7-2）。
func probeDeleteMinioStoresReadOnly(ctx context.Context, env *Env) error {
	if env.DB == nil {
		return fmt.Errorf("delete-tenants 需要数据库连接")
	}
	ids, err := loadDeleteTargetIDsReadOnly(env)
	if err != nil {
		return err
	}
	digest := deleteTargetsDigest(ids)
	var failures []string
	for _, id := range ids {
		done, err := hasObjectsDoneMarker(env, id, digest)
		if err != nil {
			return err
		}
		stores, _, _, err := resolveTargetObjectStores(env, id)
		if err != nil {
			return err
		}
		for _, store := range stores {
			if store.Provider != "minio" {
				continue
			}
			if done {
				logStorageAuthResult(env, id, store, "SKIP", objectsDoneMarkerStatus)
				continue
			}
			outcome := probeMinioStoreOutcome(ctx, id, store)
			if outcome.Err != nil {
				logStorageAuthResult(env, id, store, "FAIL", outcome.Reason)
				failures = append(failures, outcome.Err.Error())
				continue
			}
			logStorageAuthResult(env, id, store, "PASS", "")
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("%s", strings.Join(failures, "；"))
	}
	return nil
}

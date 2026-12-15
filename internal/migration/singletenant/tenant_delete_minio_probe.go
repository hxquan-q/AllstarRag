package singletenant

import (
	"context"
	"fmt"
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

// probeMinioStoreReadOnly 对单个 store 做一次只读 ListObjects（maxKeys=1，
// 前缀 <tenant>/）；认证失败、bucket 不存在、连接失败都返回带空间/bucket/来源的错误。
func probeMinioStoreReadOnly(ctx context.Context, tenantID uint64, store objectStoreConfig) error {
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, minioProbeTimeout)
	defer cancel()
	client, err := newMinioProbeClient(store)
	if err != nil {
		return fmt.Errorf("空间 %d bucket %s 凭据来源 %s：%w",
			tenantID, store.Bucket, store.credentialSource(), err)
	}
	objects := client.ListObjects(probeCtx, store.Bucket, minio.ListObjectsOptions{
		Prefix:    minioPrefixForTenant(tenantID),
		Recursive: true,
		MaxKeys:   1,
	})
	for object := range objects {
		if object.Err != nil {
			return fmt.Errorf("空间 %d bucket %s 凭据来源 %s：%s",
				tenantID, store.Bucket, store.credentialSource(),
				describeMinioProbeError(object.Err))
		}
		return nil
	}
	if err := probeCtx.Err(); err != nil {
		return fmt.Errorf("空间 %d bucket %s 凭据来源 %s：连接或列举失败（%v）",
			tenantID, store.Bucket, store.credentialSource(), err)
	}
	return nil
}

func describeMinioProbeError(err error) string {
	response := minio.ToErrorResponse(err)
	switch response.Code {
	case "InvalidAccessKeyId", "SignatureDoesNotMatch", "AccessDenied",
		"InvalidToken", "ExpiredToken", "AuthorizationHeaderMalformed":
		detail := strings.TrimSpace(response.Message)
		if detail == "" {
			detail = err.Error()
		}
		return fmt.Sprintf("认证/凭据失败（%s：%s）", response.Code, detail)
	case "NoSuchBucket":
		return "bucket 不存在（NoSuchBucket）：请核对 MINIO_ENDPOINT 与 bucket 配置后重跑"
	}
	if isMinioNoSuchBucket(err) {
		return "bucket 不存在（NoSuchBucket）：请核对 MINIO_ENDPOINT 与 bucket 配置后重跑"
	}
	return fmt.Sprintf("连接或列举失败（%v）", err)
}

// probePlanMinioStores 按 T18 当前计划对每个将删 MinIO store 做只读探测；
// objects-done 的空间不再删对象，跳过探测（M3 重跑）。
func probePlanMinioStores(ctx context.Context, plan *tenantDeletePlan) error {
	if plan == nil {
		return nil
	}
	for _, target := range plan.Targets {
		if target.ObjectsDone {
			continue
		}
		for _, store := range target.Stores {
			if store.Provider != "minio" {
				continue
			}
			if err := probeMinioStoreReadOnly(ctx, target.ID, store); err != nil {
				return err
			}
		}
	}
	return nil
}

// gateLocalBasesWritableAndMinioProbe 在 Preflight 阶段复核本地写权限，
// 并用当时的计划再探测一次 MinIO store 认证/桶（防止入口之后新出现的 store 漏检）。
func gateLocalBasesWritableAndMinioProbe(env *Env, plan *tenantDeletePlan) error {
	if err := gateLocalBasesWritable(plan); err != nil {
		return err
	}
	return probePlanMinioStores(context.Background(), plan)
}

// probeDeleteMinioStoresReadOnly 在 Registry.Run 开头、任何 DB 写/步骤表之前，
// 轻量解析待删空间将用到的 MinIO store（DB 配置 + B1 纳入的 env 默认 store）
// 并逐个只读探测；不构建完整计划，也不跑任何数据门禁。
func probeDeleteMinioStoresReadOnly(ctx context.Context, env *Env) error {
	if env.DB == nil {
		return fmt.Errorf("delete-tenants 需要数据库连接")
	}
	var tenantIDs []uint64
	if err := env.DB.Table("tenants").
		Where("id NOT IN ?", ProtectedTenantIDs).Order("id").
		Pluck("id", &tenantIDs).Error; err != nil {
		return fmt.Errorf("读取待删空间失败：%w", err)
	}
	for _, id := range tenantIDs {
		stores, _, _, err := resolveTargetObjectStores(env, id)
		if err != nil {
			return err
		}
		for _, store := range stores {
			if store.Provider != "minio" {
				continue
			}
			if err := probeMinioStoreReadOnly(ctx, id, store); err != nil {
				return err
			}
		}
	}
	return nil
}

package singletenant

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// deleteTargetsDigest 生成删除清单指纹：<数量>:<sha256(排序 ID 列表) 前 12 位>。
func deleteTargetsDigest(ids []uint64) string {
	parts := make([]string, len(ids))
	for index, id := range ids {
		parts[index] = strconv.FormatUint(id, 10)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, ",")))
	return fmt.Sprintf("%d:%s", len(ids), hex.EncodeToString(sum[:])[:12])
}

func confirmTenantDeleteManifest(env *Env, plan *tenantDeletePlan) error {
	expected := strings.TrimSpace(env.ConfirmTenants)
	if expected == "" {
		return fmt.Errorf("delete-tenants --apply 必须带 --confirm-tenants=<dry-run 打印的 %s>",
			plan.Digest)
	}
	if expected == plan.Digest {
		return nil
	}
	digests, tenants, err := existingObjectMarkerFingerprints(env)
	if err != nil {
		return err
	}
	if len(digests) > 0 {
		return fmt.Errorf(
			"删除清单与 dry-run 不一致：当前指纹 %s 与已有对象删除标记的旧指纹 %s 不同"+
				"（空间 %s 已开始删除）；不能改用新指纹，"+
				"请用原删除清单指纹重跑或先人工清理残留标记",
			plan.Digest, strings.Join(digests, ","), strings.Join(tenants, ","))
	}
	return fmt.Errorf("删除清单与 dry-run 不一致（可能有空间新增/删除）；"+
		"请重新 dry-run 核对清单指纹 %s", plan.Digest)
}

// existingObjectMarkerFingerprints 收集已有「对象删除已开始」标记的空间与旧指纹。
func existingObjectMarkerFingerprints(env *Env) ([]string, []string, error) {
	if !env.StepsTableExists() {
		return nil, nil, nil
	}
	var steps []string
	if err := env.DB.Table(StepsTable).Where("step LIKE ?", objectDeleteMarkerPrefix+"%").
		Pluck("step", &steps).Error; err != nil {
		return nil, nil, fmt.Errorf("读取对象删除标记失败：%w", err)
	}
	seenDigest, seenTenant := map[string]bool{}, map[string]bool{}
	var digests, tenants []string
	for _, step := range steps {
		rest := strings.TrimPrefix(step, objectDeleteMarkerPrefix)
		index := strings.Index(rest, ":")
		if index <= 0 || index == len(rest)-1 {
			continue
		}
		tenantID, digest := rest[:index], rest[index+1:]
		if !seenTenant[tenantID] {
			seenTenant[tenantID] = true
			tenants = append(tenants, tenantID)
		}
		if !seenDigest[digest] {
			seenDigest[digest] = true
			digests = append(digests, digest)
		}
	}
	sort.Strings(digests)
	sort.Strings(tenants)
	return digests, tenants, nil
}

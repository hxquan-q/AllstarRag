package singletenant

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// 对象删除「已开始」标记：对象删除开始前按「空间 + 删除清单指纹」写入
// single_tenant_migration_steps；重跑时只有同一空间同一指纹才豁免
// 该空间前缀下的 active 文件缺失，其它空间或新指纹不得继承。
const (
	objectDeleteMarkerPrefix = "delete-objects-started:"
	objectDeleteMarkerStatus = "objects-started"
)

func objectDeleteMarkerStep(tenantID uint64, digest string) string {
	return objectDeleteMarkerPrefix + strconv.FormatUint(tenantID, 10) + ":" + digest
}

// writeObjectDeleteMarker 在删除某个空间对象前持久化标记；已存在时不重写。
func writeObjectDeleteMarker(env *Env, tenantID uint64, digest string) error {
	if err := env.ensureStepsTable(); err != nil {
		return err
	}
	name := objectDeleteMarkerStep(tenantID, digest)
	rec, err := env.loadStep(name)
	if err != nil {
		return err
	}
	if rec != nil {
		return nil
	}
	now := utcTimestamp()
	row := map[string]any{
		"step":        name,
		"status":      objectDeleteMarkerStatus,
		"started_at":  now,
		"finished_at": nil,
		"error":       "",
		"metadata":    "{}",
		"updated_at":  now,
	}
	if err := env.DB.Table(StepsTable).Create(row).Error; err != nil {
		return fmt.Errorf("写入空间 %d 对象删除已开始标记失败：%w", tenantID, err)
	}
	return nil
}

// hasObjectDeleteMarker 只读查询本空间本指纹的「对象删除已开始」标记。
func hasObjectDeleteMarker(env *Env, tenantID uint64, digest string) (bool, error) {
	if !env.StepsTableExists() {
		return false, nil
	}
	rec, err := env.loadStep(objectDeleteMarkerStep(tenantID, digest))
	if err != nil {
		return false, err
	}
	return rec != nil && rec.Status == objectDeleteMarkerStatus, nil
}

// gateActiveMissingAllowed 是 active 记录缺失的 fail-closed 门禁：
// 缺失空间必须存在「本空间 + 本删除清单指纹」的已开始标记才豁免；
// 首次运行、跨空间、跨指纹都拒绝删除，错误点名缺失空间。
func gateActiveMissingAllowed(env *Env, plan *tenantDeletePlan) error {
	missing := plan.ObjectPaths.ActiveMissingTenants
	if len(missing) == 0 {
		return nil
	}
	ids := make([]uint64, 0, len(missing))
	for id := range missing {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		marked, err := hasObjectDeleteMarker(env, id, plan.Digest)
		if err != nil {
			return err
		}
		if marked {
			continue
		}
		return fmt.Errorf(
			"空间 %d 存在 active 记录缺失 %d 条（对应文件不存在，且无本空间本删除清单指纹的"+
				"对象删除已开始标记，fail-closed）", id, missing[id])
	}
	return nil
}

// storageHostConsistencyNotes 输出待删空间的 storage host 一致性判定行，
// 保留完整 host:port，供演练核对 28 个空间是否一致。
func storageHostConsistencyNotes(plan *tenantDeletePlan) []string {
	if len(plan.Targets) == 0 {
		return nil
	}
	hostSet := map[string]bool{}
	for _, target := range plan.Targets {
		for _, store := range target.Stores {
			if store.Provider == "local" {
				continue
			}
			if host := store.host(); host != "" {
				hostSet[host] = true
			}
		}
	}
	if len(hostSet) == 0 {
		return []string{"[storage] 待删空间存储 host 一致性判定：一致（全部为本地存储）"}
	}
	hosts := make([]string, 0, len(hostSet))
	for host := range hostSet {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	if len(hosts) == 1 {
		return []string{fmt.Sprintf(
			"[storage] 待删空间存储 host 一致性判定：一致（%d 个空间的远端 host 均为 %s）",
			len(plan.Targets), hosts[0])}
	}
	return []string{fmt.Sprintf(
		"[storage] 待删空间存储 host 一致性判定：不一致（%s）",
		strings.Join(hosts, ","))}
}

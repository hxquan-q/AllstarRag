package singletenant

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// 对象删除「已开始」标记：对象删除开始前按「空间 + 删除清单指纹」写入
// single_tenant_migration_steps；重跑时只有同一空间同一指纹才豁免
// 该空间前缀下的 active 文件缺失，其它空间或新指纹不得继承。
// M3 再增加「对象阶段已完成」标记，重跑时跳过对象门禁/purge，只继续 DB 阶段。
const (
	objectDeleteMarkerPrefix = "delete-objects-started:"
	objectDeleteMarkerStatus = "objects-started"
	objectsDoneMarkerPrefix  = "delete-objects-done:"
	objectsDoneMarkerStatus  = "objects-done"
)

func objectDeleteMarkerStep(tenantID uint64, digest string) string {
	return objectDeleteMarkerPrefix + strconv.FormatUint(tenantID, 10) + ":" + digest
}

func objectsDoneMarkerStep(tenantID uint64, digest string) string {
	return objectsDoneMarkerPrefix + strconv.FormatUint(tenantID, 10) + ":" + digest
}

// writeObjectDeleteMarker 在删除某个空间对象前持久化标记，并记录首轮 local
// 文件数（M4）；已存在时不重写。
func writeObjectDeleteMarker(env *Env, target tenantDeleteTarget, digest string) error {
	if err := env.ensureStepsTable(); err != nil {
		return err
	}
	name := objectDeleteMarkerStep(target.ID, digest)
	rec, err := env.loadStep(name)
	if err != nil {
		return err
	}
	if rec != nil {
		return nil
	}
	localFiles, err := countTenantLocalFiles(target.ID, target.Stores)
	if err != nil {
		return err
	}
	identities, err := localBaseIdentities(target.Stores)
	if err != nil {
		return fmt.Errorf("读取空间 %d 本地存储根目录身份失败：%w", target.ID, err)
	}
	metadata, err := json.Marshal(objectDeleteMarkerMeta{
		LocalFiles: localFiles,
		LocalBases: identities,
	})
	if err != nil {
		return fmt.Errorf("序列化空间 %d 对象删除标记失败：%w", target.ID, err)
	}
	now := utcTimestamp()
	row := map[string]any{
		"step":        name,
		"status":      objectDeleteMarkerStatus,
		"started_at":  now,
		"finished_at": nil,
		"error":       "",
		"metadata":    string(metadata),
		"updated_at":  now,
	}
	if err := env.DB.Table(StepsTable).Create(row).Error; err != nil {
		return fmt.Errorf("写入空间 %d 对象删除已开始标记失败：%w", target.ID, err)
	}
	return nil
}

// writeObjectsDoneMarker 在对象阶段完成后持久化标记；已存在时不重写。
func writeObjectsDoneMarker(env *Env, tenantID uint64, digest string) error {
	if err := env.ensureStepsTable(); err != nil {
		return err
	}
	name := objectsDoneMarkerStep(tenantID, digest)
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
		"status":      objectsDoneMarkerStatus,
		"started_at":  now,
		"finished_at": now,
		"error":       "",
		"metadata":    "{}",
		"updated_at":  now,
	}
	if err := env.DB.Table(StepsTable).Create(row).Error; err != nil {
		return fmt.Errorf("写入空间 %d 对象删除完成标记失败：%w", tenantID, err)
	}
	return nil
}

// loadMarkerStep 读取指定名称与状态的标记记录；不存在或状态不符返回 nil。
func loadMarkerStep(env *Env, name, status string) (*StepRecord, error) {
	if !env.StepsTableExists() {
		return nil, nil
	}
	rec, err := env.loadStep(name)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.Status != status {
		return nil, nil
	}
	return rec, nil
}

// hasObjectDeleteMarker 只读查询本空间本指纹的「对象删除已开始」标记。
func hasObjectDeleteMarker(env *Env, tenantID uint64, digest string) (bool, error) {
	rec, err := loadMarkerStep(env, objectDeleteMarkerStep(tenantID, digest), objectDeleteMarkerStatus)
	return rec != nil, err
}

// hasObjectsDoneMarker 只读查询本空间本指纹的「对象阶段已完成」标记。
func hasObjectsDoneMarker(env *Env, tenantID uint64, digest string) (bool, error) {
	rec, err := loadMarkerStep(env, objectsDoneMarkerStep(tenantID, digest), objectsDoneMarkerStatus)
	return rec != nil, err
}

// gateActiveMissingAllowed 是 active 记录缺失的 fail-closed 门禁：
// 缺失空间必须存在「本空间 + 本删除清单指纹」的已开始/已完成标记才豁免；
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
		done, err := hasObjectsDoneMarker(env, id, plan.Digest)
		if err != nil {
			return err
		}
		if done {
			continue
		}
		marked, err := hasObjectDeleteMarker(env, id, plan.Digest)
		if err != nil {
			return err
		}
		if marked {
			continue
		}
		return fmt.Errorf(
			"空间 %d 存在 active 记录缺失 %d 条（对应文件不存在，且无本空间本删除清单指纹的"+
				"对象删除已开始标记，fail-closed）；下一步：请核对挂载卷/卷名与 LOCAL_STORAGE_BASE_DIR；"+
				"首次运行出现缺失请停手报用户，不要清理标记", id, missing[id])
	}
	return nil
}

// gateMarkerLocalFileCount 重跑时比对 marker 记录的首轮 local 文件数与当前目录；
// 当前文件数多于首轮（出现额外文件/挂载漂移）即拒绝零删除（M4）。
func gateMarkerLocalFileCount(env *Env, plan *tenantDeletePlan) error {
	for _, target := range plan.Targets {
		if target.ObjectsDone {
			continue
		}
		rec, err := loadMarkerStep(env, objectDeleteMarkerStep(target.ID, plan.Digest),
			objectDeleteMarkerStatus)
		if err != nil {
			return err
		}
		if rec == nil {
			continue
		}
		recorded, ok := markerMetadataLocalFiles(rec.Metadata)
		if !ok {
			continue
		}
		current, err := countTenantLocalFiles(target.ID, target.Stores)
		if err != nil {
			return fmt.Errorf("重跑核对空间 %d local 文件数失败：%w", target.ID, err)
		}
		if current > recorded {
			return fmt.Errorf(
				"空间 %d 重跑 local 文件数核对失败：标记记录首轮 %d 个，当前 %d 个"+
					"（出现额外文件或挂载漂移），拒绝零删除", target.ID, recorded, current)
		}
	}
	return nil
}

func markerMetadataLocalFiles(raw string) (int64, bool) {
	meta, ok := parseObjectDeleteMarkerMeta(raw)
	if !ok {
		return 0, false
	}
	return meta.LocalFiles, true
}

// countTenantLocalFiles 统计本空间各本地后端 <base>/<id> 下的文件总数。
func countTenantLocalFiles(tenantID uint64, stores []objectStoreConfig) (int64, error) {
	seen := map[string]bool{}
	var total int64
	for _, store := range stores {
		if store.Provider != "local" || store.LocalBase == "" || seen[store.LocalBase] {
			continue
		}
		seen[store.LocalBase] = true
		dir := filepath.Join(store.LocalBase, strconv.FormatUint(tenantID, 10))
		info, err := os.Lstat(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return 0, fmt.Errorf("读取空间 %d 本地目录失败：%w", tenantID, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return 0, fmt.Errorf("空间 %d 本地目录是符号链接，拒绝统计", tenantID)
		}
		if !info.IsDir() {
			total++
			continue
		}
		count, err := countLocalFiles(dir)
		if err != nil {
			return 0, err
		}
		total += count
	}
	return total, nil
}

// storageHostConsistencyNotes 输出待删空间的 storage host 一致性判定行，
// 按空间统计「有远端空间数/总数」并点名纯 local 空间（M6）；保留完整 host:port。
func storageHostConsistencyNotes(plan *tenantDeletePlan, expected string) []string {
	if len(plan.Targets) == 0 {
		return nil
	}
	expected = strings.TrimSpace(expected)
	hostSet := map[string]bool{}
	remoteSpaces, total := 0, 0
	var pureLocal []string
	recordHostMismatch := false
	for _, target := range plan.Targets {
		if target.ObjectsDone {
			continue
		}
		total++
		remoteHere := false
		hasMinioRecords := planSpaceMinioRecords(plan, target.ID) > 0
		for _, store := range target.Stores {
			if store.Provider == "local" {
				continue
			}
			host := store.host()
			if host == "" {
				continue
			}
			remoteHere = true
			hostSet[host] = true
			if store.Provider == "minio" && hasMinioRecords &&
				expected != "" && expected != "local" && host != expected {
				recordHostMismatch = true
			}
		}
		if remoteHere {
			remoteSpaces++
			continue
		}
		pureLocal = append(pureLocal, strconv.FormatUint(target.ID, 10))
	}
	if total == 0 {
		return nil
	}
	hosts := make([]string, 0, len(hostSet))
	for host := range hostSet {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	pureLocalDisplay := "无"
	if len(pureLocal) > 0 {
		pureLocalDisplay = strings.Join(pureLocal, ",")
	}
	if hostConsistencyBroken(hosts, expected, recordHostMismatch) {
		expectedDisplay := expected
		if expectedDisplay == "" {
			expectedDisplay = "(未指定)"
		}
		return []string{fmt.Sprintf(
			"[storage] 待删空间存储 host 一致性判定：不一致（有远端空间 %d/%d；"+
				"远端 host=%s；确认 host=%s；纯 local 空间：%s）",
			remoteSpaces, total, strings.Join(hosts, ","), expectedDisplay, pureLocalDisplay)}
	}
	hostDisplay := "本地存储"
	if len(hosts) > 0 {
		hostDisplay = hosts[0]
	}
	return []string{fmt.Sprintf(
		"[storage] 待删空间存储 host 一致性判定：一致（有远端空间 %d/%d；"+
			"纯 local 空间：%s；远端 host 均为 %s）",
		remoteSpaces, total, pureLocalDisplay, hostDisplay)}
}

func hostConsistencyBroken(hosts []string, expected string, recordHostMismatch bool) bool {
	if recordHostMismatch || len(hosts) > 1 {
		return true
	}
	if expected == "" || expected == "local" {
		return false
	}
	if len(hosts) == 0 {
		return true
	}
	return hosts[0] != expected
}

func planSpaceMinioRecords(plan *tenantDeletePlan, tenantID uint64) int64 {
	for _, space := range plan.ObjectPaths.Spaces {
		if space.TenantID == tenantID {
			return space.MinioRecords
		}
	}
	return 0
}

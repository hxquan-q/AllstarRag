package singletenant

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

// objectDeleteMarkerMeta 是「对象删除已开始」标记的 metadata：
// 记录首轮 local 文件数与本地根目录 device+inode 身份，供重跑核对（M-1/M4）。
type objectDeleteMarkerMeta struct {
	LocalFiles int64             `json:"local_files"`
	LocalBases []markerLocalBase `json:"local_bases,omitempty"`
}

// markerLocalBase 是一个本地存储根目录的身份快照。
type markerLocalBase struct {
	Path   string `json:"path"`
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
}

func parseObjectDeleteMarkerMeta(raw string) (objectDeleteMarkerMeta, bool) {
	var meta objectDeleteMarkerMeta
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return meta, false
	}
	if err := json.Unmarshal([]byte(trimmed), &meta); err != nil {
		return meta, false
	}
	if meta.LocalFiles < 0 {
		return meta, false
	}
	return meta, true
}

// collectLocalBases 返回 stores 里去重并排序后的本地根目录列表。
func collectLocalBases(stores []objectStoreConfig) []string {
	seen := map[string]bool{}
	var bases []string
	for _, store := range stores {
		if store.Provider != "local" || store.LocalBase == "" || seen[store.LocalBase] {
			continue
		}
		seen[store.LocalBase] = true
		bases = append(bases, store.LocalBase)
	}
	sort.Strings(bases)
	return bases
}

// collectPlanLocalBases 汇总全部待删空间涉及的本地根目录（去重排序）。
func collectPlanLocalBases(targets []tenantDeleteTarget) []string {
	seen := map[string]bool{}
	var bases []string
	for _, target := range targets {
		for _, base := range collectLocalBases(target.Stores) {
			if seen[base] {
				continue
			}
			seen[base] = true
			bases = append(bases, base)
		}
	}
	sort.Strings(bases)
	return bases
}

func localBaseIdentities(stores []objectStoreConfig) ([]markerLocalBase, error) {
	bases := collectLocalBases(stores)
	out := make([]markerLocalBase, 0, len(bases))
	for _, base := range bases {
		device, inode, err := fileDeviceAndInode(base)
		if err != nil {
			return nil, fmt.Errorf("读取本地存储根目录身份失败：%w", err)
		}
		out = append(out, markerLocalBase{Path: base, Device: device, Inode: inode})
	}
	return out, nil
}

func sameLocalBaseIdentities(recorded, current []markerLocalBase) bool {
	if len(recorded) != len(current) {
		return false
	}
	for i := range recorded {
		if recorded[i].Path != current[i].Path ||
			recorded[i].Device != current[i].Device ||
			recorded[i].Inode != current[i].Inode {
			return false
		}
	}
	return true
}

// gateMarkerBaseIdentity 重跑时核对本地根目录 device+inode 与首轮标记一致；
// 同路径换了目录（挂载漂移/换卷）即拒绝零删除（M-1）。
func gateMarkerBaseIdentity(env *Env, plan *tenantDeletePlan) error {
	for _, target := range plan.Targets {
		if target.ObjectsDone {
			continue
		}
		rec, err := loadMarkerStep(env,
			objectDeleteMarkerStep(target.ID, plan.Digest), objectDeleteMarkerStatus)
		if err != nil {
			return err
		}
		if rec == nil {
			continue
		}
		meta, ok := parseObjectDeleteMarkerMeta(rec.Metadata)
		if !ok || len(meta.LocalBases) == 0 {
			continue
		}
		current, err := localBaseIdentities(target.Stores)
		if err != nil {
			return fmt.Errorf("空间 %d 重跑核对本地存储根目录身份失败：%w", target.ID, err)
		}
		if !sameLocalBaseIdentities(meta.LocalBases, current) {
			return fmt.Errorf("空间 %d 本地存储根目录（base）身份不一致（device/inode 挂载漂移）："+
				"标记记录 %d 个根目录，当前 %d 个；下一步：请核对挂载卷/卷名与 LOCAL_STORAGE_BASE_DIR，"+
				"恢复首轮同卷挂载后同指纹重跑；停手报用户",
				target.ID, len(meta.LocalBases), len(current))
		}
	}
	return nil
}

// gateLocalBasePopulated 首轮要求本地根目录非空（含 10024 目录即可），
// 拒绝镜像预建空目录被当成真实数据卷（M-1）。
func gateLocalBasePopulated(env *Env, plan *tenantDeletePlan) error {
	for _, target := range plan.Targets {
		if target.ObjectsDone || !hasLocalStore(target.Stores) {
			continue
		}
		marked, err := hasObjectDeleteMarker(env, target.ID, plan.Digest)
		if err != nil {
			return err
		}
		if marked {
			continue
		}
		for _, base := range collectLocalBases(target.Stores) {
			entries, readErr := os.ReadDir(base)
			if readErr != nil {
				continue
			}
			if len(entries) > 0 {
				continue
			}
			return fmt.Errorf("空间 %d 的本地存储根目录为空且缺少 10024（疑似未挂载真实数据卷）："+
				"下一步：请检查挂载卷/卷名与 LOCAL_STORAGE_BASE_DIR，确认数据卷已挂载后重跑；停手报用户",
				target.ID)
		}
	}
	return nil
}

// gateLocalBasesWritable 在任何 DB 写之前探测每个本地根目录可写：
// 实际创建临时文件再删除（root 下权限位/access 不可靠，只读挂载会返回 EROFS）（N-H1）。
func gateLocalBasesWritable(plan *tenantDeletePlan) error {
	return probeLocalBasesWritable(collectPlanLocalBases(plan.Targets))
}

func probeLocalBasesWritable(bases []string) error {
	for _, base := range bases {
		info, err := os.Stat(base)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("本地存储根目录不可用：请检查挂载卷/卷名与 LOCAL_STORAGE_BASE_DIR，" +
				"确认数据卷已以读写方式挂载后重跑；停手报用户")
		}
		if err := probeLocalBaseWritable(base); err != nil {
			return err
		}
	}
	return nil
}

// resolveDeleteLocalBases 在整次 Registry.Run 开头、步骤表/业务数据尚未写入前，
// 只从 storage_backends + 环境变量回落解析待删空间涉及的 local base 集合；
// 不跑完整计划与门禁，避免全链开头 T16/T17 尚未执行时误拦（N-H1）。
func resolveDeleteLocalBases(env *Env) ([]string, error) {
	if env.DB == nil {
		return nil, fmt.Errorf("delete-tenants 需要数据库连接")
	}
	var tenantIDs []uint64
	if err := env.DB.Table("tenants").
		Where("id NOT IN ?", ProtectedTenantIDs).Order("id").
		Pluck("id", &tenantIDs).Error; err != nil {
		return nil, fmt.Errorf("读取待删空间失败：%w", err)
	}
	targetSet := map[uint64]bool{}
	for _, id := range tenantIDs {
		targetSet[id] = true
	}
	bases := map[string]bool{}
	tenantsWithActive := map[uint64]bool{}
	exists, err := tableExists(env, "storage_backends")
	if err != nil {
		return nil, err
	}
	if exists {
		backends, loadErr := loadStorageBackends(env.DB)
		if loadErr != nil {
			return nil, loadErr
		}
		for _, backend := range backends {
			if !targetSet[backend.TenantID] ||
				backend.Status != types.StorageBackendStatusActive {
				continue
			}
			tenantsWithActive[backend.TenantID] = true
			config := objectStoreConfigFromBackend(backend)
			if config.Provider == "local" && config.LocalBase != "" {
				bases[config.LocalBase] = true
			}
		}
	}
	for _, id := range tenantIDs {
		if tenantsWithActive[id] {
			continue
		}
		backend := types.StorageBackendFromEnvironment(id)
		if backend == nil {
			continue
		}
		config := objectStoreConfigFromBackend(*backend)
		if config.Provider == "local" && config.LocalBase != "" {
			bases[config.LocalBase] = true
		}
	}
	out := make([]string, 0, len(bases))
	for base := range bases {
		out = append(out, base)
	}
	sort.Strings(out)
	return out, nil
}

func probeLocalBaseWritable(base string) error {
	file, err := os.CreateTemp(base, ".single-tenant-write-probe-*")
	if err != nil {
		return fmt.Errorf("本地存储根目录不可写或为只读挂载（写权限探测失败）：" +
			"下一步：请检查挂载卷/卷名并以读写方式挂载（apply 不可用 :ro），" +
			"确认容器用户对 LOCAL_STORAGE_BASE_DIR 有写权限后重跑；停手报用户")
	}
	name := file.Name()
	closeErr := file.Close()
	removeErr := os.Remove(name)
	if removeErr != nil {
		_ = os.Remove(name)
	}
	if closeErr != nil || removeErr != nil {
		return fmt.Errorf("本地存储根目录写权限探测清理临时文件失败（权限或只读挂载）：" +
			"下一步：请检查挂载卷/卷名与 LOCAL_STORAGE_BASE_DIR，确认读写挂载后重跑；停手报用户")
	}
	return nil
}

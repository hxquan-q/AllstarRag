package singletenant

import (
	"fmt"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

func describeStorageBackend(backend types.StorageBackend) string {
	host := storageHost(backend)
	switch backend.Provider {
	case "local":
		return "local"
	case "minio":
		return fmt.Sprintf("minio host=%s bucket=%s", host, backend.Config.BucketName)
	default:
		return fmt.Sprintf("%s host=%s bucket=%s", backend.Provider, host, backend.Config.BucketName)
	}
}

func storageHost(backend types.StorageBackend) string {
	if backend.Provider == "local" {
		return "local"
	}
	endpoint := strings.TrimSpace(backend.Config.Endpoint)
	endpoint = strings.TrimPrefix(endpoint, "https://")
	endpoint = strings.TrimPrefix(endpoint, "http://")
	if idx := strings.Index(endpoint, "/"); idx > 0 {
		endpoint = endpoint[:idx]
	}
	return endpoint
}

func storeDescriptionNotes(mover *storageFileMover) []string {
	notes := []string{"[storage] 目标：" + mover.DescribeTarget()}
	for _, source := range mover.DescribeSources() {
		notes = append(notes, "[storage] 已加载："+source)
	}
	return notes
}

func confirmStorageTarget(env *Env, mover *storageFileMover) error {
	expected := strings.TrimSpace(env.ConfirmStorage)
	if expected == "" {
		return fmt.Errorf("migrate-10022 --apply 必须带 --confirm-storage=<目标存储 endpoint 的 host:port>" +
			"（例 minio:9000；local 填 local）；请先用 dry-run 核对源/目标存储")
	}
	targetHost := mover.TargetHost()
	if expected != targetHost {
		return fmt.Errorf("存储确认不一致（--confirm-storage 需填 host:port，以 dry-run 打印的 host= 为准），" +
			"请先用 dry-run 核对源/目标存储")
	}
	for _, host := range mover.SourceHosts() {
		if host != targetHost {
			return fmt.Errorf("源存储与目标存储主机不一致，拒绝从非目标存储复制；" +
				"请先用 dry-run 核对业务空间存储后端")
		}
	}
	return nil
}

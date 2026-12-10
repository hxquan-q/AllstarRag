package singletenant

import (
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

// objectMove 是一个待搬运的物理对象。Segment 是目标路径里的知识/资源目录段；
// 不使用完整源路径做日志，避免泄露租户文件布局。
type objectMove struct {
	Source  string
	Segment string
}

// fileCopyResult 汇总复制结果：旧路径 → 新路径映射、对象数、字节数与校验数。
type fileCopyResult struct {
	Mapping  map[string]string
	Objects  int64
	Bytes    int64
	Verified int64
}

// storageFileMover 用现有存储抽象把对象从源空间前缀复制到目标空间前缀。
type storageFileMover struct {
	env          *Env
	sourceTenant uint64
	targetTenant uint64
	target       types.StorageBackend
	targetScoped interfaces.FileService
	backends     []types.StorageBackend
	rawServices  map[string]interfaces.FileService
	envFallback  map[uint64]interfaces.FileService
}

// newStorageFileMover 读取源/目标空间的存储后端配置并构造文件服务。
// 只读配置，不复制 storage_backends 行；凭据仅用于连接，不打印。
func newStorageFileMover(env *Env) (*storageFileMover, error) {
	if env.DB == nil {
		return nil, fmt.Errorf("文件搬运需要数据库连接")
	}
	backends, err := loadStorageBackends(env.DB)
	if err != nil {
		return nil, err
	}
	mover := &storageFileMover{
		env:          env,
		sourceTenant: env.SourceSpaceTenantID,
		targetTenant: env.TargetTenantID,
		backends:     backends,
		rawServices:  map[string]interfaces.FileService{},
		envFallback:  map[uint64]interfaces.FileService{},
	}
	target, err := selectTargetBackend(env.DB, backends, env.TargetTenantID)
	if err != nil {
		return nil, err
	}
	targetSvc, err := buildStorageService(target)
	if err != nil {
		return nil, err
	}
	if target.ID != "" {
		targetSvc = file.NewBackendScopedFileService(target.ID, targetSvc)
	}
	mover.target = target
	mover.targetScoped = targetSvc
	return mover, nil
}

// targetBackendID 返回 10024 的默认后端 ID；空表示只能走环境默认。
func (m *storageFileMover) targetBackendID() string {
	return m.target.ID
}

// DescribeTarget 返回目标存储的可核对描述（provider/主机/bucket），不含凭据。
func (m *storageFileMover) DescribeTarget() string {
	return describeStorageBackend(m.target)
}

// DescribeSources 返回源空间与目标空间已加载后端的描述，供 dry-run 核对
// 是否误连生产存储；只打印主机与 bucket。
func (m *storageFileMover) DescribeSources() []string {
	seen := map[string]bool{}
	var out []string
	for _, backend := range m.backends {
		if backend.TenantID != m.sourceTenant && backend.TenantID != m.targetTenant {
			continue
		}
		description := describeStorageBackend(backend)
		if seen[description] {
			continue
		}
		seen[description] = true
		out = append(out, description)
	}
	if len(out) == 0 {
		envBackend := types.StorageBackendFromEnvironment(m.sourceTenant)
		if envBackend != nil {
			out = append(out, describeStorageBackend(*envBackend))
		}
	}
	return out
}

// TargetHost 是 --confirm-storage 比对值：目标 endpoint 主机；local 为 "local"。
func (m *storageFileMover) TargetHost() string {
	return storageHost(m.target)
}

// SourceHosts 返回源空间会读到的存储主机集合（去重）。
func (m *storageFileMover) SourceHosts() []string {
	seen := map[string]bool{}
	var hosts []string
	for _, backend := range m.backends {
		if backend.TenantID != m.sourceTenant {
			continue
		}
		host := storageHost(backend)
		if !seen[host] {
			seen[host] = true
			hosts = append(hosts, host)
		}
	}
	if len(hosts) == 0 {
		if envBackend := types.StorageBackendFromEnvironment(m.sourceTenant); envBackend != nil {
			hosts = append(hosts, storageHost(*envBackend))
		}
	}
	return hosts
}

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
	if idx := strings.IndexAny(endpoint, "/:"); idx > 0 {
		endpoint = endpoint[:idx]
	}
	return endpoint
}

func loadStorageBackends(db *gorm.DB) ([]types.StorageBackend, error) {
	var backends []types.StorageBackend
	err := db.Table("storage_backends").
		Where("deleted_at IS NULL").
		Order("tenant_id, id").
		Find(&backends).Error
	if err != nil {
		return nil, fmt.Errorf("读取 storage_backends 失败：%w", err)
	}
	return backends, nil
}

func selectTargetBackend(
	db *gorm.DB, backends []types.StorageBackend, tenantID uint64,
) (types.StorageBackend, error) {
	var row struct {
		ID *string `gorm:"column:default_storage_backend_id"`
	}
	err := db.Table("tenants").Select("default_storage_backend_id").
		Where("id = ?", tenantID).Scan(&row).Error
	if err != nil {
		return types.StorageBackend{}, fmt.Errorf("读取空间 %d 默认存储失败：%w", tenantID, err)
	}
	if row.ID != nil && strings.TrimSpace(*row.ID) != "" {
		for _, backend := range backends {
			if backend.ID == strings.TrimSpace(*row.ID) && backend.TenantID == tenantID {
				return backend, nil
			}
		}
		return types.StorageBackend{}, fmt.Errorf(
			"空间 %d 的默认存储后端 %s 不存在或已删除", tenantID, strings.TrimSpace(*row.ID))
	}
	for _, backend := range backends {
		if backend.TenantID == tenantID && backend.Source == types.StorageBackendSourceEnv &&
			backend.Status == types.StorageBackendStatusActive {
			return backend, nil
		}
	}
	for _, backend := range backends {
		if backend.TenantID == tenantID && backend.Status == types.StorageBackendStatusActive {
			return backend, nil
		}
	}
	env := types.StorageBackendFromEnvironment(tenantID)
	if env == nil {
		return types.StorageBackend{}, fmt.Errorf(
			"空间 %d 没有可用的存储后端（storage_backends 与 STORAGE_TYPE 均为空）", tenantID)
	}
	return *env, nil
}

func buildStorageService(backend types.StorageBackend) (interfaces.FileService, error) {
	svc, _, err := file.NewFileServiceFromStorageConfig(
		backend.Provider, backend.ToStorageEngineConfig(), "")
	if err != nil {
		return nil, fmt.Errorf("初始化 %s 存储后端失败：%w", backend.Provider, err)
	}
	if svc == nil {
		return nil, fmt.Errorf("初始化 %s 存储后端失败：返回空服务", backend.Provider)
	}
	return svc, nil
}

func (m *storageFileMover) serviceForBackend(backend types.StorageBackend) (interfaces.FileService, error) {
	key := strconv.FormatUint(backend.TenantID, 10) + "|" + backend.ID
	if svc, ok := m.rawServices[key]; ok {
		return svc, nil
	}
	svc, err := buildStorageService(backend)
	if err != nil {
		return nil, err
	}
	m.rawServices[key] = svc
	return svc, nil
}

func (m *storageFileMover) findBackendByID(id string) (types.StorageBackend, bool) {
	for _, backend := range m.backends {
		if backend.ID == id {
			return backend, true
		}
	}
	return types.StorageBackend{}, false
}

// sourceService 按路径找到能读取该对象的服务，并返回 unwrap 后的 provider 路径。
func (m *storageFileMover) sourceService(path string) (interfaces.FileService, string, error) {
	if backendID, inner, ok := types.ParseStorageBackendPath(path); ok {
		if backend, found := m.findBackendByID(backendID); found {
			svc, err := m.serviceForBackend(backend)
			return svc, inner, err
		}
		return nil, "", fmt.Errorf("路径引用的存储后端 %s 不存在", backendID)
	}
	provider := types.ParseProviderScheme(path)
	if provider == "" {
		return nil, "", fmt.Errorf("无法识别存储路径类型（需要 provider:// 或 storage:// 前缀）")
	}
	for _, tenantID := range []uint64{m.sourceTenant, m.targetTenant} {
		for _, backend := range m.backends {
			if backend.TenantID != tenantID || backend.Provider != provider ||
				backend.Status != types.StorageBackendStatusActive {
				continue
			}
			if provider == "minio" && !minioBucketMatches(backend, path) {
				continue
			}
			svc, err := m.serviceForBackend(backend)
			if err != nil {
				return nil, "", err
			}
			return svc, path, nil
		}
	}
	svc, err := m.envService(m.sourceTenant, provider)
	if err != nil {
		return nil, "", err
	}
	return svc, path, nil
}

func minioBucketMatches(backend types.StorageBackend, path string) bool {
	rest := strings.TrimPrefix(path, "minio://")
	bucket, _, ok := strings.Cut(rest, "/")
	return ok && bucket == backend.Config.BucketName
}

func (m *storageFileMover) envService(tenantID uint64, provider string) (interfaces.FileService, error) {
	if svc, ok := m.envFallback[tenantID]; ok {
		return svc, nil
	}
	backend := types.StorageBackendFromEnvironment(tenantID)
	if backend == nil || backend.Provider != provider {
		return nil, fmt.Errorf("没有可读取 %s 路径的存储配置", provider)
	}
	svc, err := buildStorageService(*backend)
	if err != nil {
		return nil, err
	}
	m.envFallback[tenantID] = svc
	return svc, nil
}

// copyObjects 流式读取源对象并以目标空间身份重新写入，再回读校验字节数。
// 源对象不删除；失败时不改 DB，重跑会重新复制（可能留下未引用副本）。
func (m *storageFileMover) copyObjects(
	ctx context.Context, moves []objectMove,
) (fileCopyResult, error) {
	result := fileCopyResult{Mapping: map[string]string{}}
	unique := dedupeMoves(moves)
	for index, move := range unique {
		if m.env.DryRun {
			result.Objects++
			continue
		}
		newPath, size, err := m.copyOne(ctx, move)
		if err != nil {
			return result, fmt.Errorf("复制第 %d/%d 个对象失败（%T）：读取/写入/校验失败",
				index+1, len(unique), err)
		}
		result.Mapping[move.Source] = newPath
		result.Objects++
		result.Bytes += size
		result.Verified++
	}
	return result, nil
}

func dedupeMoves(moves []objectMove) []objectMove {
	seen := map[string]bool{}
	var out []objectMove
	for _, move := range moves {
		if move.Source == "" || seen[move.Source] {
			continue
		}
		seen[move.Source] = true
		out = append(out, move)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Source < out[j].Source })
	return out
}

func (m *storageFileMover) copyOne(ctx context.Context, move objectMove) (string, int64, error) {
	srcSvc, srcPath, err := m.sourceService(move.Source)
	if err != nil {
		return "", 0, err
	}
	src, err := srcSvc.GetFile(ctx, srcPath)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = src.Close() }()
	header, cleanup, size, err := buildUploadHeader(src, safeObjectName(move.Source))
	if err != nil {
		return "", 0, err
	}
	defer cleanup()
	newPath, err := m.targetScoped.SaveFile(ctx, header, m.targetTenant, move.Segment)
	if err != nil {
		return "", 0, err
	}
	if err := verifyTargetObject(ctx, m.targetScoped, newPath, size); err != nil {
		return "", 0, err
	}
	return newPath, size, nil
}

// buildUploadHeader 把源对象流式写成临时 multipart 表单，再由标准库解析成
// 真正的 multipart.FileHeader（其 Open 才能读到数据）。调用方负责 cleanup。
func buildUploadHeader(
	src io.Reader, name string,
) (*multipart.FileHeader, func(), int64, error) {
	noop := func() {}
	formFile, err := os.CreateTemp("", "single-tenant-form-*")
	if err != nil {
		return nil, noop, 0, err
	}
	formPath := formFile.Name()
	writer := multipart.NewWriter(formFile)
	part, err := writer.CreateFormFile("file", name)
	if err != nil {
		_ = formFile.Close()
		_ = os.Remove(formPath)
		return nil, noop, 0, err
	}
	size, err := io.Copy(part, src)
	if err != nil {
		_ = formFile.Close()
		_ = os.Remove(formPath)
		return nil, noop, 0, err
	}
	if err := writer.Close(); err != nil {
		_ = formFile.Close()
		_ = os.Remove(formPath)
		return nil, noop, 0, err
	}
	if err := formFile.Close(); err != nil {
		_ = os.Remove(formPath)
		return nil, noop, 0, err
	}
	reader, err := os.Open(formPath)
	if err != nil {
		_ = os.Remove(formPath)
		return nil, noop, 0, err
	}
	parsed, err := multipart.NewReader(reader, writer.Boundary()).ReadForm(8 << 20)
	if err != nil {
		_ = reader.Close()
		_ = os.Remove(formPath)
		return nil, noop, 0, err
	}
	cleanup := func() {
		_ = parsed.RemoveAll()
		_ = reader.Close()
		_ = os.Remove(formPath)
	}
	files := parsed.File["file"]
	if len(files) == 0 {
		cleanup()
		return nil, noop, 0, fmt.Errorf("multipart 表单缺少文件字段")
	}
	return files[0], cleanup, size, nil
}

func safeObjectName(source string) string {
	base := filepath.Base(strings.Split(source, "?")[0])
	base = strings.Map(func(r rune) rune {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			return '_'
		}
		return r
	}, base)
	if len(base) > 120 {
		base = base[len(base)-120:]
	}
	return base
}

func verifyTargetObject(
	ctx context.Context, svc interfaces.FileService, path string, expected int64,
) error {
	reader, err := svc.GetFile(ctx, path)
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	n, err := io.Copy(io.Discard, reader)
	if err != nil {
		return err
	}
	if n != expected {
		return fmt.Errorf("目标对象大小不符：预期 %d，实际 %d", expected, n)
	}
	return nil
}

// rewritePaths 把文本中命中的旧路径替换为新路径；返回替换后的文本与命中数。
func rewritePaths(text string, mapping map[string]string) (string, int64) {
	var hits int64
	keys := make([]string, 0, len(mapping))
	for old := range mapping {
		keys = append(keys, old)
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	for _, old := range keys {
		replacements := []struct{ old, new string }{
			{old, mapping[old]},
			{strings.ReplaceAll(old, "/", `\/`), strings.ReplaceAll(mapping[old], "/", `\/`)},
		}
		for _, replacement := range replacements {
			if replacement.old == "" || replacement.new == "" ||
				!strings.Contains(text, replacement.old) {
				continue
			}
			hits += int64(strings.Count(text, replacement.old))
			text = strings.ReplaceAll(text, replacement.old, replacement.new)
		}
	}
	return text, hits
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
		return fmt.Errorf("migrate-10022 --apply 必须带 --confirm-storage=<目标存储 endpoint 主机>；" +
			"请先用 dry-run 核对源/目标存储")
	}
	targetHost := mover.TargetHost()
	if expected != targetHost {
		return fmt.Errorf("存储确认不一致，请先用 dry-run 核对源/目标存储")
	}
	for _, host := range mover.SourceHosts() {
		if host != targetHost {
			return fmt.Errorf("源存储与目标存储主机不一致，拒绝从非目标存储复制；" +
				"请先用 dry-run 核对业务空间存储后端")
		}
	}
	return nil
}

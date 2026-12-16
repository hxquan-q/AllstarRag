package singletenant

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// T26 红阶段测试夹具：SQLite 真实迁移链 + 临时 local 存储 + fake S3
// （httptest 实现最小 ListObjectsV2/RemoveObjects 协议，供 MinIO 前缀边界用例）。
const (
	t26LocalPathPrefix = "weknora/images"
	// T26 H1：应用写入 MinIO 的 key 是 <tenant>/...，bucket 单独；
	// minio://weknora/10001/... 里的 weknora 是 bucket，不是 path_prefix。
	t26MinioBucket = "weknora"
)

type t26TestEnv struct {
	env       *Env
	root      string
	localBase string
	s3        *t26FakeS3
	minioHost string
}

// newT26TestEnv 构造 10000/10024 保护空间 + 传入待删空间的环境。
// 10024 默认后端与 10001 的 MinIO 后端都指向 fake S3；10001 另有 local 后端。
func newT26TestEnv(t *testing.T, extraTenants ...uint64) *t26TestEnv {
	t.Helper()
	root := t.TempDir()
	s3 := newT26FakeS3(t, t26MinioBucket)
	t.Setenv("STORAGE_TYPE", "local")
	t.Setenv("LOCAL_STORAGE_BASE_DIR", root)
	t.Setenv("LOCAL_STORAGE_PATH_PREFIX", "")
	t.Setenv("APP_EXTERNAL_URL", "")
	t.Setenv("RETRIEVE_DRIVER", "")
	env := newTestEnv(t, newMigratedSQLite(t), false)
	ids := append([]uint64{10000, 10024}, extraTenants...)
	seedTenants(t, env.DB, ids...)

	minioCfg := t26MinioConfig(t, s3.host(), t26MinioBucket, "")
	t26SeedBackend(t, env, "sb-10024-minio", 10024, "minio", minioCfg)
	t26SetDefaultBackend(t, env, 10024, "sb-10024-minio")
	for _, tenantID := range extraTenants {
		switch tenantID {
		case 10001:
			localCfg := fmt.Sprintf(`{"path_prefix":%q}`, t26LocalPathPrefix)
			t26SeedBackend(t, env, "sb-10001-local", 10001, "local", localCfg)
			t26SeedBackend(t, env, "sb-10001-minio", 10001, "minio", minioCfg)
			t26SetDefaultBackend(t, env, 10001, "sb-10001-local")
		case 10000, 10024:
		default:
			id := fmt.Sprintf("sb-%d-minio", tenantID)
			t26SeedBackend(t, env, id, tenantID, "minio", minioCfg)
			t26SetDefaultBackend(t, env, tenantID, id)
		}
	}
	return &t26TestEnv{
		env:       env,
		root:      root,
		localBase: filepath.Join(root, filepath.FromSlash(t26LocalPathPrefix)),
		s3:        s3,
		minioHost: s3.host(),
	}
}

func t26MinioConfig(t *testing.T, endpoint, bucket, pathPrefix string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"mode":              "remote",
		"endpoint":          endpoint,
		"access_key_id":     "minioadmin",
		"secret_access_key": "minioadmin",
		"bucket_name":       bucket,
		"path_prefix":       pathPrefix,
		"use_ssl":           false,
	})
	require.NoError(t, err)
	return string(raw)
}

func t26SeedBackend(
	t *testing.T, env *Env, id string, tenantID uint64, provider, config string,
) {
	t.Helper()
	require.NoError(t, env.DB.Exec(
		"INSERT INTO storage_backends "+
			"(id, tenant_id, name, provider, config, source, status, legacy_alias) "+
			"VALUES (?, ?, ?, ?, ?, 'user', 'active', 0)",
		id, tenantID, "name-"+id, provider, []byte(config)).Error)
}

func t26SetDefaultBackend(t *testing.T, env *Env, tenantID uint64, backendID string) {
	t.Helper()
	require.NoError(t, env.DB.Exec(
		"UPDATE tenants SET default_storage_backend_id = ? WHERE id = ?",
		backendID, tenantID).Error)
}

// t26SeedProtectedBasics 种子模型与 10024 KB，满足引用一致性/内置行门禁。
func t26SeedProtectedBasics(t *testing.T, te *t26TestEnv) {
	t.Helper()
	seedModel(t, te.env, modelSeed{ID: "m1", TenantID: 10024, Name: "embed", Type: "embedding"})
	insertKnowledgeBase(t, te.env, "kb-10024", 10024, "m1", "m1")
}

// t26SeedTargetKB 为目标空间建一个 KB，并显式声明默认 provider 以对齐空间默认后端。
func t26SeedTargetKB(t *testing.T, te *t26TestEnv, tenantID uint64, provider string) string {
	t.Helper()
	id := fmt.Sprintf("kb-%d", tenantID)
	insertKnowledgeBase(t, te.env, id, tenantID, "m1", "m1")
	require.NoError(t, te.env.DB.Exec(
		"UPDATE knowledge_bases SET storage_provider_config = ? WHERE id = ?",
		fmt.Sprintf(`{"provider":%q}`, provider), id).Error)
	return id
}

func t26WriteFile(t *testing.T, base, rel, content string) string {
	t.Helper()
	path := filepath.Join(base, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func t26InsertResource(
	t *testing.T, env *Env, id string, tenantID uint64,
	provider, path, content string, deleted bool,
) {
	t.Helper()
	var deletedAt any
	if deleted {
		deletedAt = "2026-01-01 00:00:00"
	}
	require.NoError(t, env.DB.Exec(
		"INSERT INTO resources (id, handle, tenant_id, provider, physical_path, "+
			"location_hash, original_name, size, lifecycle, state, deleted_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'persistent', 'active', ?)",
		id, "h-"+id, tenantID, provider, path, sha256Hex("t26:"+path), id, len(content), deletedAt).Error)
}

// t26PrepareApply 写入当前删除清单指纹、孤儿接受数与快照路径，供 apply 使用。
func t26PrepareApply(t *testing.T, te *t26TestEnv, acceptOrphans int64) *tenantDeletePlan {
	t.Helper()
	plan, err := buildTenantDeletePlan(te.env)
	require.NoError(t, err)
	te.env.ConfirmTenants = plan.Digest
	te.env.AcceptOrphanUsers = acceptOrphans
	te.env.SnapshotPath = snapshotFixture(t)
	return plan
}

func t26ContainsAny(text string, needles ...string) bool {
	lower := strings.ToLower(text)
	for _, needle := range needles {
		if strings.Contains(lower, strings.ToLower(needle)) {
			return true
		}
	}
	return false
}

func t26FindSubStepStatus(t *testing.T, env *Env, step string) string {
	t.Helper()
	rec, err := env.loadStep(step)
	require.NoError(t, err)
	require.NotNil(t, rec, "子步骤 %s 应存在", step)
	return rec.Status
}

// t26S3Request 记录 fake S3 收到的请求（供 MinIO 只读认证/桶探测断言）。
type t26S3Request struct {
	Method        string
	Bucket        string
	Key           string
	Prefix        string
	MaxKeys       string
	ListType      string
	IsLocation    bool
	Authorization string
	AccessKey     string
}

// t26FakeS3 是最小 S3 兼容 fake：ListObjectsV2（按 prefix 过滤）与批量删除。
type t26FakeS3 struct {
	server  *httptest.Server
	bucket  string
	buckets map[string]bool

	mu           sync.Mutex
	objects      map[string]map[string]string
	listPrefixes []string
	deletedKeys  []string
	failPrefix   string
	requests     []t26S3Request
	allowedKeys  map[string]bool
}

func newT26FakeS3(t *testing.T, bucket string) *t26FakeS3 {
	t.Helper()
	fake := &t26FakeS3{
		bucket:  bucket,
		buckets: map[string]bool{bucket: true},
		objects: map[string]map[string]string{bucket: {}},
	}
	fake.server = httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *t26FakeS3) host() string {
	return strings.TrimPrefix(f.server.URL, "http://")
}

// requireAccessKeys 启用凭据校验：Authorization 中的 AccessKey 必须命中给定集合，
// 否则返回 403 InvalidAccessKeyId（模拟坏凭据）。未调用时保持旧行为不校验。
func (f *t26FakeS3) requireAccessKeys(keys ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.allowedKeys = map[string]bool{}
	for _, key := range keys {
		f.allowedKeys[key] = true
	}
}

func (f *t26FakeS3) requestsSeen() []t26S3Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]t26S3Request(nil), f.requests...)
}

func t26S3Credential(auth string) string {
	const marker = "Credential="
	index := strings.Index(auth, marker)
	if index < 0 {
		return ""
	}
	rest := auth[index+len(marker):]
	if end := strings.IndexAny(rest, "/, "); end >= 0 {
		rest = rest[:end]
	}
	return rest
}

// addBucket 让 fake S3 多服务一个 bucket（供 B1 跨 bucket 删除用例）。
func (f *t26FakeS3) addBucket(bucket string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.buckets[bucket] = true
	f.objectsForBucketLocked(bucket)
}

func (f *t26FakeS3) objectsForBucketLocked(bucket string) map[string]string {
	objs, ok := f.objects[bucket]
	if !ok {
		objs = map[string]string{}
		f.objects[bucket] = objs
	}
	return objs
}

func (f *t26FakeS3) put(key, content string) {
	f.putInBucket(f.bucket, key, content)
}

func (f *t26FakeS3) putInBucket(bucket, key, content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.buckets[bucket] = true
	f.objectsForBucketLocked(bucket)[key] = content
}

func (f *t26FakeS3) has(key string) bool {
	return f.hasInBucket(f.bucket, key)
}

func (f *t26FakeS3) hasInBucket(bucket, key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.objects[bucket][key]
	return ok
}

func (f *t26FakeS3) keys() []string {
	return f.keysInBucket(f.bucket)
}

func (f *t26FakeS3) keysInBucket(bucket string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.objects[bucket]))
	for key := range f.objects[bucket] {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

// listPrefixesSeen 返回 fake S3 收到过的 ListObjects prefix（用于 H1 断言删除前缀始终 <tenant>/）。
func (f *t26FakeS3) listPrefixesSeen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.listPrefixes...)
}

func (f *t26FakeS3) setFailPrefix(prefix string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failPrefix = prefix
}

func (f *t26FakeS3) serve(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.Trim(r.URL.Path, "/")
	bucket, key := trimmed, ""
	if index := strings.Index(trimmed, "/"); index >= 0 {
		bucket, key = trimmed[:index], trimmed[index+1:]
	}
	query := r.URL.Query()
	authHeader := r.Header.Get("Authorization")
	req := t26S3Request{
		Method:        r.Method,
		Bucket:        bucket,
		Key:           key,
		Prefix:        query.Get("prefix"),
		MaxKeys:       query.Get("max-keys"),
		ListType:      query.Get("list-type"),
		Authorization: authHeader,
		AccessKey:     t26S3Credential(authHeader),
	}
	if _, ok := query["location"]; ok {
		req.IsLocation = true
	}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	allowed := f.buckets[bucket]
	allowedKeys := f.allowedKeys
	f.mu.Unlock()
	if len(allowedKeys) > 0 && !allowedKeys[req.AccessKey] {
		t26S3Error(w, http.StatusForbidden, "InvalidAccessKeyId",
			"The Access Key Id you provided does not exist in our records.")
		return
	}
	if !allowed {
		t26S3Error(w, http.StatusNotFound, "NoSuchBucket", "NoSuchBucket")
		return
	}
	if r.Method == http.MethodGet {
		if _, ok := query["location"]; ok {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>`+
				`<LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`+
				`us-east-1</LocationConstraint>`)
			return
		}
		if key == "" {
			f.serveList(w, bucket, query.Get("prefix"))
			return
		}
	}
	if r.Method == http.MethodPost && key == "" {
		if _, ok := query["delete"]; ok {
			f.serveDelete(w, r, bucket)
			return
		}
	}
	if r.Method == http.MethodDelete && key != "" {
		f.mu.Lock()
		delete(f.objectsForBucketLocked(bucket), key)
		f.deletedKeys = append(f.deletedKeys, key)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	t26S3Error(w, http.StatusBadRequest, "InvalidRequest", "unsupported request")
}

func (f *t26FakeS3) serveList(w http.ResponseWriter, bucket, prefix string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listPrefixes = append(f.listPrefixes, prefix)
	objs := f.objectsForBucketLocked(bucket)
	keys := make([]string, 0)
	for key := range objs {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var body strings.Builder
	body.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
	body.WriteString(`<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
	fmt.Fprintf(&body,
		`<Name>%s</Name><Prefix>%s</Prefix><KeyCount>%d</KeyCount>`+
			`<MaxKeys>1000</MaxKeys><IsTruncated>false</IsTruncated>`,
		t26XMLEscape(bucket), t26XMLEscape(prefix), len(keys))
	for _, key := range keys {
		fmt.Fprintf(&body,
			`<Contents><Key>%s</Key><LastModified>2026-01-01T00:00:00.000Z</LastModified>`+
				`<ETag>"%s"</ETag><Size>%d</Size><StorageClass>STANDARD</StorageClass></Contents>`,
			t26XMLEscape(key), strings.Repeat("0", 32), len(objs[key]))
	}
	body.WriteString(`</ListBucketResult>`)
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, body.String())
}

func (f *t26FakeS3) serveDelete(w http.ResponseWriter, r *http.Request, bucket string) {
	payload, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		t26S3Error(w, http.StatusBadRequest, "InvalidRequest", err.Error())
		return
	}
	var request struct {
		Objects []struct {
			Key string `xml:"Key"`
		} `xml:"Object"`
	}
	if err := xml.Unmarshal(payload, &request); err != nil {
		t26S3Error(w, http.StatusBadRequest, "MalformedXML", err.Error())
		return
	}
	f.mu.Lock()
	if f.failPrefix != "" {
		for _, object := range request.Objects {
			if strings.HasPrefix(object.Key, f.failPrefix) {
				f.mu.Unlock()
				t26S3Error(w, http.StatusInternalServerError, "InternalError", "injected failure")
				return
			}
		}
	}
	objs := f.objectsForBucketLocked(bucket)
	for _, object := range request.Objects {
		delete(objs, object.Key)
		f.deletedKeys = append(f.deletedKeys, object.Key)
	}
	f.mu.Unlock()

	var body strings.Builder
	body.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
	body.WriteString(`<DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
	for _, object := range request.Objects {
		fmt.Fprintf(&body, `<Deleted><Key>%s</Key></Deleted>`, t26XMLEscape(object.Key))
	}
	body.WriteString(`</DeleteResult>`)
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, body.String())
}

func t26S3Error(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w,
		`<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>%s</Message>`+
			`<RequestId>t26-req</RequestId><HostId>t26-host</HostId></Error>`,
		t26XMLEscape(code), t26XMLEscape(message))
}

func t26XMLEscape(value string) string {
	var builder strings.Builder
	_ = xml.EscapeText(&builder, []byte(value))
	return builder.String()
}

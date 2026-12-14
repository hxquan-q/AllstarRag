package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/Tencent/WeKnora/internal/sso/yunzhijia"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type yzjSyncTenantServiceStub struct {
	interfaces.TenantService
	tenants map[uint64]*types.Tenant
	err     error
	ids     []uint64
}

func (s *yzjSyncTenantServiceStub) GetTenantsByIDs(
	_ context.Context, ids []uint64,
) (map[uint64]*types.Tenant, error) {
	s.ids = append([]uint64(nil), ids...)
	return s.tenants, s.err
}

func TestYunzhijiaRunFailsBeforeFetchWhenConfiguredTenantMissing(t *testing.T) {
	cfg := yzjT05Config(2, true)
	client := newYZJT05Client()
	runs := &yzjT05RunRepo{}
	svc := NewYunzhijiaSyncService(cfg, client, newYZJT05EmployeeRepo(), runs, newYZJT05Lifecycle())
	svc.WithTenantService(&yzjSyncTenantServiceStub{tenants: map[uint64]*types.Tenant{
		yzjT05TenantDefault: {ID: yzjT05TenantDefault},
	}})

	run, err := svc.Run(context.Background(), types.YunzhijiaSyncTriggerManual)
	if err == nil {
		t.Fatal("目标人力空间缺失时 Run 应失败")
	}
	if !strings.Contains(err.Error(), "目标空间") {
		t.Fatalf("错误应说明目标空间缺失，实际 %v", err)
	}
	if len(client.callSnapshot()) != 0 {
		t.Fatalf("目标空间缺失时不应抓取上游员工，实际调用 %+v", client.callSnapshot())
	}
	if run == nil || run.Status != types.YunzhijiaSyncStatusFailed {
		t.Fatalf("应留下 failed 运行记录，实际 %+v", run)
	}
}

func TestYunzhijiaDistributedLockRejectsConcurrentSyncAndPreview(t *testing.T) {
	mini := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	defer func() { _ = rdb.Close() }()

	cfg := yzjT05Config(2, true)
	client := newYZJT05Client()
	client.block = make(chan struct{})
	client.entered = make(chan struct{})
	client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 2, 1,
		yzjT05Employee("open-a", "员工甲", "金蝶社区"),
	))
	client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 2, 0))

	newSvc := func() *YunzhijiaSyncService {
		svc := NewYunzhijiaSyncService(cfg, client, newYZJT05EmployeeRepo(), &yzjT05RunRepo{}, newYZJT05Lifecycle())
		svc.WithRedisClient(rdb)
		return svc
	}
	first := newSvc()
	second := newSvc()

	firstDone := make(chan error, 1)
	go func() {
		_, err := first.Run(context.Background(), types.YunzhijiaSyncTriggerCron)
		firstDone <- err
	}()
	<-client.entered

	if _, err := second.Run(context.Background(), types.YunzhijiaSyncTriggerManual); !errors.Is(err, ErrSyncRunning) {
		t.Fatalf("第二个实例并发 Run 应返回 ErrSyncRunning，实际 %v", err)
	}
	if _, err := second.Preview(context.Background()); !errors.Is(err, ErrSyncRunning) {
		t.Fatalf("第二个实例并发 Preview 应返回 ErrSyncRunning，实际 %v", err)
	}

	close(client.block)
	if err := <-firstDone; err != nil {
		t.Fatalf("第一轮同步应成功，实际 %v", err)
	}
	if _, err := second.Run(context.Background(), types.YunzhijiaSyncTriggerManual); err != nil {
		t.Fatalf("锁释放后第二个实例应能同步，实际 %v", err)
	}
}

func TestYunzhijiaPreviewSerializesEmptyAnomaliesAsArray(t *testing.T) {
	cfg := yzjT05Config(2, true)
	client := newYZJT05Client()
	client.setPage(yunzhijia.StatusActive, 1, yzjT05Page(1, 2, 1,
		yzjT05Employee("open-a", "员工甲", "金蝶社区"),
	))
	client.setPage(yunzhijia.StatusInactive, 1, yzjT05Page(1, 2, 0))
	svc := NewYunzhijiaSyncService(cfg, client, newYZJT05EmployeeRepo(), &yzjT05RunRepo{}, newYZJT05Lifecycle())

	result, err := svc.Preview(context.Background())
	if err != nil {
		t.Fatalf("Preview 应成功: %v", err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("序列化预检结果失败: %v", err)
	}
	if !strings.Contains(string(encoded), `"anomalies":[]`) {
		t.Fatalf("无异常时 anomalies 应序列化为空数组而非 null，实际 %s", encoded)
	}
}

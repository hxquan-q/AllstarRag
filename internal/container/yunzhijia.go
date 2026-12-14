package container

import (
	"context"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/logger"
	ssoyunzhijia "github.com/Tencent/WeKnora/internal/sso/yunzhijia"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/redis/go-redis/v9"
)

// provideUserService 构造 UserService，并接线云之家员工目录反向钩子。
// R4 起密码守卫只看已加载 users 行的员工标记，不再需要员工仓储 lookup。
func provideUserService(
	configInfo *config.Config,
	userRepo interfaces.UserRepository,
	tokenRepo interfaces.AuthTokenRepository,
	tenantService interfaces.TenantService,
	memberService interfaces.TenantMemberService,
	systemSettingSvc interfaces.SystemSettingService,
	yzjLifecycle *service.YunzhijiaLifecycle,
	singleTenant interfaces.SingleTenantService,
	invitationRepo interfaces.TenantInvitationRepository,
) interfaces.UserService {
	svc := service.NewUserService(
		configInfo, userRepo, tokenRepo, tenantService, memberService, systemSettingSvc,
	)
	// 接线不对时启动直接 panic，避免云之家登录钩子静默失效。
	svc.(interface {
		WithYunzhijiaEmployeeState(interfaces.YunzhijiaEmployeeState)
	}).WithYunzhijiaEmployeeState(yzjLifecycle)
	// T08：外壳开关只注入一次；漏接会被类型断言拦下，避免单租户行为静默失效。
	svc.(interface {
		WithSingleTenantService(interfaces.SingleTenantService)
	}).WithSingleTenantService(singleTenant)
	// A6：登录自动加入默认空间前先看是否有待接受邀请，避免抢在邀请前写 viewer。
	svc.(interface {
		WithInvitationRepository(interfaces.TenantInvitationRepository)
	}).WithInvitationRepository(invitationRepo)
	return svc
}

// provideYunzhijiaLifecycle 构造生命周期服务并注入权限组仓储（T10）。
// 部门组写入随同步进行，与单租户外壳开关无关（D41）。
func provideYunzhijiaLifecycle(
	cfg *config.YunzhijiaSSOConfig,
	provisioner *service.YunzhijiaProvisioner,
	userRepo interfaces.UserRepository,
	memberService interfaces.TenantMemberService,
	employeeRepo interfaces.YunzhijiaEmployeeRepository,
	groups interfaces.PermissionGroupRepository,
) *service.YunzhijiaLifecycle {
	return service.NewYunzhijiaLifecycle(
		cfg, provisioner, userRepo, memberService, employeeRepo,
	).WithPermissionGroups(groups)
}

// provideYunzhijiaSyncService 构造同步服务并注入单租户外壳开关、权限组
// 只读统计仓储（T10/T11），以及跨域依赖：目标空间校验防止配置指向不存在的
// 空间时员工创建系统性失败却被记为成功；Redis 锁防止多实例下 startup/cron/
// manual 并发变更同一批账号。外壳只影响员工目标租户映射；权限组写入不随它停写。
func provideYunzhijiaSyncService(
	cfg *config.YunzhijiaSSOConfig,
	client ssoyunzhijia.Client,
	employeeRepo interfaces.YunzhijiaEmployeeRepository,
	runRepo interfaces.YunzhijiaSyncRunRepository,
	lifecycle interfaces.YunzhijiaAccountLifecycle,
	singleTenant interfaces.SingleTenantService,
	groups interfaces.PermissionGroupAdminRepository,
	tenantService interfaces.TenantService,
	redisClient *redis.Client,
) *service.YunzhijiaSyncService {
	svc := service.NewYunzhijiaSyncService(
		cfg, client, employeeRepo, runRepo, lifecycle,
	).WithSingleTenantService(singleTenant).WithPermissionGroups(groups)
	svc.WithTenantService(tenantService)
	if redisClient != nil {
		svc.WithRedisClient(redisClient)
	}
	return svc
}

// provideYunzhijiaAccountLifecycle 把具体生命周期服务暴露为同步服务需要的
// 窄接口。具体类型 *service.YunzhijiaLifecycle 仍单独提供：用户管理侧的
// 封禁/停用/删除钩子注入的是具体类型，不能用 dig.As 顶掉。
func provideYunzhijiaAccountLifecycle(
	lifecycle *service.YunzhijiaLifecycle,
) interfaces.YunzhijiaAccountLifecycle {
	return lifecycle
}

// initYunzhijiaSSOConfig 暴露 config.Config 里的云之家配置段。
// 配置段缺失时返回 nil，登录入口按未启用 fail-closed。
func initYunzhijiaSSOConfig(cfg *config.Config) *config.YunzhijiaSSOConfig {
	return cfg.YunzhijiaSSO
}

// initYunzhijiaScheduler 构造同步调度器；配置段缺失或 enabled=false 时
// Start 不注册任务，手动同步/预检由管理端直接调用同步服务。
func initYunzhijiaScheduler(
	cfg *config.YunzhijiaSSOConfig,
	syncSvc *service.YunzhijiaSyncService,
	runs interfaces.YunzhijiaSyncRunRepository,
) *service.YunzhijiaScheduler {
	return service.NewYunzhijiaScheduler(cfg, syncSvc, runs)
}

// initYunzhijiaClient 按配置构造外部客户端。配置段缺失或配置非法时返回
// nil；登录服务另外检查 enabled，预检/手动同步在 enabled=false 下仍可构造
// 客户端运行。
func initYunzhijiaClient(cfg *config.YunzhijiaSSOConfig) ssoyunzhijia.Client {
	if cfg == nil {
		return nil
	}
	client, err := ssoyunzhijia.NewClientFromConfig(cfg)
	if err != nil {
		logger.Warnf(context.Background(), "[Yunzhijia] 客户端未初始化（登录将按不可用处理）: %v", err)
		return nil
	}
	return client
}

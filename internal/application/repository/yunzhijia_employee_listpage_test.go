package repository

// T09 列表查询：YunzhijiaEmployeeRepository.ListPage 的真实 SQLite 语义。
//
// 覆盖：姓名/部门大小写不敏感关键字、%/_/\ 按字面量匹配、status 筛选、
// 组合筛选、分页与 total 一致、越界页空 items、空表、
// 默认排序 status ASC（在职在前、离职在后）→ last_synced_at DESC → id DESC。
// 所有姓名/open_id 均为占位数据。

import (
	"context"
	"sort"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

func yzjT09SeedEmployee(
	t *testing.T, repo interfaces.YunzhijiaEmployeeRepository, employee *types.YunzhijiaEmployee,
) {
	t.Helper()
	if employee.Status == "" {
		employee.Status = types.YunzhijiaEmployeeStatusActive
	}
	if employee.TenantID == 0 {
		employee.TenantID = 10024
	}
	if employee.LastSyncedAt.IsZero() {
		employee.LastSyncedAt = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	}
	if err := repo.UpsertByOpenID(context.Background(), employee); err != nil {
		t.Fatalf("创建占位员工 %s 失败: %v", employee.OpenID, err)
	}
}

func yzjT09OpenIDs(employees []*types.YunzhijiaEmployee) []string {
	out := make([]string, 0, len(employees))
	for _, employee := range employees {
		out = append(out, employee.OpenID)
	}
	return out
}

func yzjT09Sorted(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

func yzjT09AssertHits(
	t *testing.T,
	got []string,
	gotTotal int64,
	wantHits []string,
) {
	t.Helper()
	if gotTotal != int64(len(wantHits)) {
		t.Fatalf("total=%d，期望 %d（命中=%v）", gotTotal, len(wantHits), wantHits)
	}
	if len(got) != len(wantHits) {
		t.Fatalf("items=%v，期望命中=%v", got, wantHits)
	}
	gotSorted := yzjT09Sorted(got)
	wantSorted := yzjT09Sorted(wantHits)
	for i := range wantSorted {
		if gotSorted[i] != wantSorted[i] {
			t.Fatalf("items=%v，期望命中=%v", got, wantHits)
		}
	}
}

// seedListFixtures 准备 5 行占位数据：
//   - base+4h: open-e（姓名含反斜杠，部门含反斜杠）
//   - base+3h: open-a（Alice Zhang / R&D / active）
//   - base+2h: open-b（Bob Li / sales / inactive）
//   - base+1h: open-c（100%达标 / 质检_部 / active）
//   - base+0h: open-d（1000达标 / 质检X部 / active）
func seedListFixtures(t *testing.T) interfaces.YunzhijiaEmployeeRepository {
	t.Helper()
	repo := newYZJT06EmployeeRepo(t)
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	rows := []*types.YunzhijiaEmployee{
		{
			OpenID: "open-e", Name: `Back\slash`, Department: `C:\Ops`,
			Status: types.YunzhijiaEmployeeStatusActive, LastSyncedAt: base.Add(4 * time.Hour),
		},
		{
			OpenID: "open-a", Name: "Alice Zhang", Department: "R&D",
			Status: types.YunzhijiaEmployeeStatusActive, LastSyncedAt: base.Add(3 * time.Hour),
		},
		{
			OpenID: "open-b", Name: "Bob Li", Department: "sales",
			Status: types.YunzhijiaEmployeeStatusInactive, LastSyncedAt: base.Add(2 * time.Hour),
		},
		{
			OpenID: "open-c", Name: "100%达标", Department: "质检_部",
			Status: types.YunzhijiaEmployeeStatusActive, LastSyncedAt: base.Add(time.Hour),
		},
		{
			OpenID: "open-d", Name: "1000达标", Department: "质检X部",
			Status: types.YunzhijiaEmployeeStatusActive, LastSyncedAt: base,
		},
	}
	for _, row := range rows {
		yzjT09SeedEmployee(t, repo, row)
	}
	return repo
}

func TestYunzhijiaT09ListPageOrdersByStatusThenLastSyncedAtThenID(t *testing.T) {
	ctx := context.Background()
	repo := seedListFixtures(t)

	items, total, err := repo.ListPage(ctx, types.YunzhijiaEmployeeListFilter{Offset: 0, Limit: 20})
	if err != nil {
		t.Fatalf("ListPage 失败: %v", err)
	}
	if total != 5 || len(items) != 5 {
		t.Fatalf("无筛选应返回全部 5 行，实际 total=%d items=%d", total, len(items))
	}
	// 先 status ASC（active 在前、inactive 在后），同 status 内 last_synced_at DESC、id DESC。
	// active：open-e(+4h)、open-a(+3h)、open-c(+1h)、open-d(+0h)；inactive：open-b(+2h)。
	want := []string{"open-e", "open-a", "open-c", "open-d", "open-b"}
	got := yzjT09OpenIDs(items)
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("排序=%v，期望按 status ASC, last_synced_at DESC, id DESC 排序 %v", got, want)
		}
	}
}

func TestYunzhijiaT09ListPageKeywordMatchesNameOrDepartmentIgnoringCase(t *testing.T) {
	ctx := context.Background()
	repo := seedListFixtures(t)
	baseFilter := types.YunzhijiaEmployeeListFilter{Offset: 0, Limit: 20}

	cases := []struct {
		name     string
		q        string
		wantHits []string
	}{
		{"name-lower", "alice", []string{"open-a"}},
		{"name-upper", "ALICE", []string{"open-a"}},
		{"department-mixed-case", "r&d", []string{"open-a"}},
		{"department-upper", "SALES", []string{"open-b"}},
		{"name-chinese", "达标", []string{"open-c", "open-d"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			filter := baseFilter
			filter.Q = tc.q
			items, total, err := repo.ListPage(ctx, filter)
			if err != nil {
				t.Fatalf("ListPage(q=%q) 失败: %v", tc.q, err)
			}
			yzjT09AssertHits(t, yzjT09OpenIDs(items), total, tc.wantHits)
		})
	}
}

func TestYunzhijiaT09ListPageKeywordEscapesWildcardsAsLiterals(t *testing.T) {
	ctx := context.Background()
	repo := seedListFixtures(t)
	baseFilter := types.YunzhijiaEmployeeListFilter{Offset: 0, Limit: 20}

	cases := []struct {
		name     string
		q        string
		wantHits []string
	}{
		// % 若未转义会匹配全部行；按字面量只命中 open-c 姓名里的 %。
		{"percent-literal", "%", []string{"open-c"}},
		// _ 若未转义会匹配任意单字符；按字面量只命中 open-c 部门里的 _。
		{"underscore-literal", "_", []string{"open-c"}},
		// 反斜杠按字面量只命中 open-e 的姓名/部门。
		{"backslash-literal", `\`, []string{"open-e"}},
		// 转义符与通配符组合：C:\Ops 按字面量命中 open-e。
		{"backslash-prefix", `C:\Ops`, []string{"open-e"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			filter := baseFilter
			filter.Q = tc.q
			items, total, err := repo.ListPage(ctx, filter)
			if err != nil {
				t.Fatalf("ListPage(q=%q) 失败: %v", tc.q, err)
			}
			yzjT09AssertHits(t, yzjT09OpenIDs(items), total, tc.wantHits)
		})
	}
}

func TestYunzhijiaT09ListPageStatusAndCombinedFilter(t *testing.T) {
	ctx := context.Background()
	repo := seedListFixtures(t)

	cases := []struct {
		name     string
		filter   types.YunzhijiaEmployeeListFilter
		wantHits []string
	}{
		{
			"status-active",
			types.YunzhijiaEmployeeListFilter{
				Status: types.YunzhijiaEmployeeStatusActive, Offset: 0, Limit: 20,
			},
			[]string{"open-e", "open-a", "open-c", "open-d"},
		},
		{
			"status-inactive",
			types.YunzhijiaEmployeeListFilter{
				Status: types.YunzhijiaEmployeeStatusInactive, Offset: 0, Limit: 20,
			},
			[]string{"open-b"},
		},
		{
			"combined-hit",
			types.YunzhijiaEmployeeListFilter{
				Q: "100", Status: types.YunzhijiaEmployeeStatusActive, Offset: 0, Limit: 20,
			},
			[]string{"open-c", "open-d"},
		},
		{
			"combined-miss",
			types.YunzhijiaEmployeeListFilter{
				Q: "100", Status: types.YunzhijiaEmployeeStatusInactive, Offset: 0, Limit: 20,
			},
			[]string{},
		},
		{
			"combined-department-and-status",
			types.YunzhijiaEmployeeListFilter{
				Q: "sales", Status: types.YunzhijiaEmployeeStatusInactive, Offset: 0, Limit: 20,
			},
			[]string{"open-b"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			items, total, err := repo.ListPage(ctx, tc.filter)
			if err != nil {
				t.Fatalf("ListPage 失败: %v", err)
			}
			yzjT09AssertHits(t, yzjT09OpenIDs(items), total, tc.wantHits)
		})
	}
}

func TestYunzhijiaT09ListPagePaginationMatchesTotalAndBeyondPageIsEmpty(t *testing.T) {
	ctx := context.Background()
	repo := seedListFixtures(t)
	// 默认排序 status ASC → last_synced_at DESC → id DESC 下三页依次拼接。
	wantOrder := []string{"open-e", "open-a", "open-c", "open-d", "open-b"}

	type pageCase struct {
		offset int
		limit  int
		want   []string
	}
	pages := []pageCase{
		{0, 2, []string{"open-e", "open-a"}},
		{2, 2, []string{"open-c", "open-d"}},
		{4, 2, []string{"open-b"}},
	}
	seen := make([]string, 0, len(wantOrder))
	for _, pg := range pages {
		items, total, err := repo.ListPage(ctx, types.YunzhijiaEmployeeListFilter{
			Offset: pg.offset, Limit: pg.limit,
		})
		if err != nil {
			t.Fatalf("ListPage(offset=%d) 失败: %v", pg.offset, err)
		}
		if total != 5 {
			t.Fatalf("offset=%d 时 total=%d，期望 5（每页 total 一致）", pg.offset, total)
		}
		got := yzjT09OpenIDs(items)
		if len(got) != len(pg.want) {
			t.Fatalf("offset=%d items=%v，期望 %v", pg.offset, got, pg.want)
		}
		for i := range pg.want {
			if got[i] != pg.want[i] {
				t.Fatalf("offset=%d items=%v，期望 %v", pg.offset, got, pg.want)
			}
		}
		seen = append(seen, got...)
	}
	if len(seen) != len(wantOrder) {
		t.Fatalf("三页合计 %d 条，期望等于 total=%d", len(seen), len(wantOrder))
	}
	for i := range wantOrder {
		if seen[i] != wantOrder[i] {
			t.Fatalf("三页拼接=%v，期望 %v（无重复无遗漏）", seen, wantOrder)
		}
	}

	beyond, total, err := repo.ListPage(ctx, types.YunzhijiaEmployeeListFilter{Offset: 10, Limit: 2})
	if err != nil {
		t.Fatalf("越界页查询失败: %v", err)
	}
	if total != 5 {
		t.Fatalf("越界页 total=%d，期望仍为 5", total)
	}
	if len(beyond) != 0 {
		t.Fatalf("越界页应返回空 items，实际 %v", yzjT09OpenIDs(beyond))
	}
}

func TestYunzhijiaT09ListPageEmptyTableReturnsZeroTotal(t *testing.T) {
	ctx := context.Background()
	repo := newYZJT06EmployeeRepo(t)

	items, total, err := repo.ListPage(ctx, types.YunzhijiaEmployeeListFilter{Offset: 0, Limit: 20})
	if err != nil {
		t.Fatalf("空表 ListPage 失败: %v", err)
	}
	if total != 0 || len(items) != 0 {
		t.Fatalf("空表应 total=0 items=0，实际 total=%d items=%d", total, len(items))
	}
}

// 回归（CP3 R2-1 / B1）：一轮同步后所有人 last_synced_at 相同，后插入的离职者
// id 更大；若只按 last_synced_at DESC, id DESC 排序，离职者会排到在职者前面。
// 新口径 status ASC 在前，同 status 内再按 id DESC。
func TestYunzhijiaT09ListPageActiveBeforeInactiveWhenSameSyncTime(t *testing.T) {
	ctx := context.Background()
	repo := newYZJT06EmployeeRepo(t)
	same := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	// 先插入 2 个在职，再后插入 1 个离职（id 更大）。
	yzjT09SeedEmployee(t, repo, &types.YunzhijiaEmployee{
		OpenID: "open-act-first", Name: "同刻在职甲", Department: "占位部门",
		Status: types.YunzhijiaEmployeeStatusActive, LastSyncedAt: same,
	})
	yzjT09SeedEmployee(t, repo, &types.YunzhijiaEmployee{
		OpenID: "open-act-second", Name: "同刻在职乙", Department: "占位部门",
		Status: types.YunzhijiaEmployeeStatusActive, LastSyncedAt: same,
	})
	yzjT09SeedEmployee(t, repo, &types.YunzhijiaEmployee{
		OpenID: "open-inactive-last", Name: "同刻离职丙", Department: "占位部门",
		Status: types.YunzhijiaEmployeeStatusInactive, LastSyncedAt: same,
	})

	items, total, err := repo.ListPage(ctx, types.YunzhijiaEmployeeListFilter{Offset: 0, Limit: 20})
	if err != nil {
		t.Fatalf("ListPage 失败: %v", err)
	}
	if total != 3 || len(items) != 3 {
		t.Fatalf("应有 3 行，实际 total=%d items=%d", total, len(items))
	}
	got := yzjT09OpenIDs(items)
	want := []string{"open-act-second", "open-act-first", "open-inactive-last"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("同同步时间时在职应排在离职之前（同 status 内按 id 倒序），实际 %v，期望 %v", got, want)
		}
	}
	if items[0].ID <= items[1].ID {
		t.Fatalf("同 status 同时间应按 id 倒序，实际 id=%d,%d", items[0].ID, items[1].ID)
	}
	if items[2].Status != types.YunzhijiaEmployeeStatusInactive {
		t.Fatalf("最后一行应为离职行，实际 status=%s", items[2].Status)
	}
}

func TestYunzhijiaT09ListPageTieOnLastSyncedAtUsesIDDesc(t *testing.T) {
	ctx := context.Background()
	repo := newYZJT06EmployeeRepo(t)
	same := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	yzjT09SeedEmployee(t, repo, &types.YunzhijiaEmployee{
		OpenID: "open-tie-first", Name: "同秒占位甲", Department: "占位部门",
		Status: types.YunzhijiaEmployeeStatusActive, LastSyncedAt: same,
	})
	yzjT09SeedEmployee(t, repo, &types.YunzhijiaEmployee{
		OpenID: "open-tie-second", Name: "同秒占位乙", Department: "占位部门",
		Status: types.YunzhijiaEmployeeStatusActive, LastSyncedAt: same,
	})

	items, total, err := repo.ListPage(ctx, types.YunzhijiaEmployeeListFilter{Offset: 0, Limit: 20})
	if err != nil {
		t.Fatalf("ListPage 失败: %v", err)
	}
	if total != 2 || len(items) != 2 {
		t.Fatalf("应有 2 行，实际 total=%d items=%d", total, len(items))
	}
	got := yzjT09OpenIDs(items)
	if got[0] != "open-tie-second" || got[1] != "open-tie-first" {
		t.Fatalf("同 last_synced_at 应按 id 倒序（后插入在前），实际 %v", got)
	}
	if items[0].ID <= items[1].ID {
		t.Fatalf("排序应满足 id 倒序，实际 id=%d,%d", items[0].ID, items[1].ID)
	}
}

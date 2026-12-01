package service

// P2 CP3 R5 复验：A18b（jti 专项）。
//
// 背景：同一秒内签出的 access/refresh token 的 claims 完全相同（user_id/exp/iat/
// type），签名结果字节相同；refresh 轮换先撤销旧行再写入同值新行，按值查 token
// 可能命中已撤销行，导致 A18-7「接受邀请后再 refresh」随机 401。333d2494b 给
// 两种 token 都加了唯一 jti。
//
// 本文件只做测试侧断言（实现零改动）：
//   1. 同一秒内连续签发产生不同 token，jti 非空且互不相同；
//   2. 历史上没有 jti 的 token 仍可解析/校验（access 与 refresh 各一条）；
//   3. 轮换撤销旧 refresh 后，旧 token 不可再用、新 token 可继续使用。

import (
	"context"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

// p2R5JtiClaims 解析签名 token 的 claims（使用测试进程内的 JWT secret）。
func p2R5JtiClaims(t *testing.T, raw string) jwt.MapClaims {
	t.Helper()
	token, err := jwt.Parse(raw, func(_ *jwt.Token) (interface{}, error) {
		return []byte(getJwtSecret()), nil
	})
	require.NoError(t, err, "token 必须可解析")
	claims, ok := token.Claims.(jwt.MapClaims)
	require.True(t, ok, "claims 必须是 MapClaims")
	return claims
}

// p2R5RotatingTokenRepo 在测试桩上补一个真实生效的 UpdateToken，使轮换撤销
// 能反映到内存 token 表（共享桩保持原样，避免影响既有用例）。
type p2R5RotatingTokenRepo struct {
	*stubAuthTokenRepo
}

func (r *p2R5RotatingTokenRepo) UpdateToken(_ context.Context, token *types.AuthToken) error {
	if token != nil {
		r.tokens[token.Token] = token
	}
	return nil
}

func p2R5NewJtiTestService(repo *p2R5RotatingTokenRepo) *userService {
	return &userService{
		userRepo: &stubUserRepoForAuth{
			users: map[string]*types.User{
				"user-1": {ID: "user-1", Email: "user-1@example.com", TenantID: 1, IsActive: true},
			},
		},
		tokenRepo: repo,
	}
}

// TestP2R5A18JtiSameSecondTokensDiffer：同一秒内连续两次签发，access/refresh
// 字节必须不同，且 jti 非空、互不相同。没有 jti 时该断言在秒内必然失败。
func TestP2R5A18JtiSameSecondTokensDiffer(t *testing.T) {
	ctx := context.Background()
	repo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(repo)
	user := &types.User{ID: "user-1", Email: "user-1@example.com", TenantID: 1, IsActive: true}

	for attempt := 0; attempt < 20; attempt++ {
		access1, refresh1, err := svc.generateTokensForTenant(ctx, user, 1)
		require.NoError(t, err)
		access2, refresh2, err := svc.generateTokensForTenant(ctx, user, 1)
		require.NoError(t, err)

		c1 := p2R5JtiClaims(t, refresh1)
		c2 := p2R5JtiClaims(t, refresh2)
		if c1["iat"] != c2["iat"] {
			continue // 跨秒时即使无 jti 也会不同，换一对同秒的再断言
		}

		require.NotEqual(t, access1, access2, "同秒 access token 必须不同")
		require.NotEqual(t, refresh1, refresh2, "同秒 refresh token 必须不同")

		jti1, _ := c1["jti"].(string)
		jti2, _ := c2["jti"].(string)
		require.NotEmpty(t, jti1, "refresh token 必须带 jti")
		require.NotEmpty(t, jti2, "refresh token 必须带 jti")
		require.NotEqual(t, jti1, jti2, "同秒签发的 jti 必须互不相同")

		require.NotEmpty(t, p2R5JtiClaims(t, access1)["jti"], "access token 必须带 jti")
		return
	}
	t.Fatal("无法在同一秒内完成两次签发，无法验证同秒唯一性")
}

// TestP2R5A18JtiLegacyTokensWithoutJtiStillWork：旧版无 jti 的 access token
// 仍能通过 ValidateToken；旧版无 jti 的 refresh token 仍能完成轮换。
func TestP2R5A18JtiLegacyTokensWithoutJtiStillWork(t *testing.T) {
	ctx := context.Background()
	now := time.Now()

	legacyAccess := signTestJWT(jwt.MapClaims{
		"user_id":   "user-1",
		"email":     "user-1@example.com",
		"tenant_id": 1,
		"exp":       now.Add(time.Hour).Unix(),
		"iat":       now.Unix(),
		"type":      "access",
	})
	legacyRefresh := signTestJWT(jwt.MapClaims{
		"user_id": "user-1",
		"exp":     now.Add(7 * 24 * time.Hour).Unix(),
		"iat":     now.Unix(),
		"type":    "refresh",
	})

	repo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{
		legacyAccess:  {UserID: "user-1", Token: legacyAccess, TokenType: "access_token"},
		legacyRefresh: {UserID: "user-1", Token: legacyRefresh, TokenType: "refresh_token"},
	}}
	svc := newAuthTestUserService(repo)

	_, hasJti := p2R5JtiClaims(t, legacyAccess)["jti"]
	require.False(t, hasJti, "前置：旧 token 必须没有 jti")

	user, tenantID, err := svc.ValidateToken(ctx, legacyAccess)
	require.NoError(t, err, "无 jti 的旧 access token 必须仍可校验")
	require.Equal(t, "user-1", user.ID)
	require.Equal(t, uint64(1), tenantID)

	access, refresh, err := svc.RefreshToken(ctx, legacyRefresh)
	require.NoError(t, err, "无 jti 的旧 refresh token 必须仍可轮换")
	require.NotEmpty(t, access)
	require.NotEmpty(t, refresh)
	require.NotEqual(t, legacyRefresh, refresh, "轮换必须产出新的 refresh token")
}

// TestP2R5A18JtiRotationRevokesOldAndNewUsable：轮换后旧 refresh 被撤销且不可
// 再用，新 access 可校验，新 refresh 可继续轮换（同秒也稳定）。
func TestP2R5A18JtiRotationRevokesOldAndNewUsable(t *testing.T) {
	ctx := context.Background()
	base := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	repo := &p2R5RotatingTokenRepo{stubAuthTokenRepo: base}
	svc := p2R5NewJtiTestService(repo)
	user := &types.User{ID: "user-1", Email: "user-1@example.com", TenantID: 1, IsActive: true}

	_, refresh1, err := svc.generateTokensForTenant(ctx, user, 1)
	require.NoError(t, err)

	newAccess, newRefresh, err := svc.RefreshToken(ctx, refresh1)
	require.NoError(t, err)

	oldRow, err := base.GetTokenByValue(ctx, refresh1)
	require.NoError(t, err)
	require.True(t, oldRow.IsRevoked, "轮换必须撤销旧 refresh token")
	require.NotEqual(t, refresh1, newRefresh, "轮换必须产出唯一的新 refresh token")

	_, _, err = svc.RefreshToken(ctx, refresh1)
	require.Error(t, err, "已撤销的旧 refresh token 不得再次使用")

	validated, tenantID, err := svc.ValidateToken(ctx, newAccess)
	require.NoError(t, err, "新 access token 必须可用")
	require.Equal(t, "user-1", validated.ID)
	require.Equal(t, uint64(1), tenantID)

	_, rotatedAgain, err := svc.RefreshToken(ctx, newRefresh)
	require.NoError(t, err, "新 refresh token 必须可继续轮换")
	require.NotEqual(t, newRefresh, rotatedAgain)
}

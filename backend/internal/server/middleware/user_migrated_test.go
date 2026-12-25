//go:build unit

package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const migratedTestBaseURL = "https://api.coveone.example.com"

func newUserMigratedTestService(cfg *config.Config, user *service.User) (*service.APIKeyService, *service.APIKey) {
	key := queueAuthTestKey(service.StatusActive, 0)
	key.User = user
	repo := &stubApiKeyRepo{getByKey: func(context.Context, string) (*service.APIKey, error) {
		clone := *key
		cloneUser := *user
		clone.User = &cloneUser
		return &clone, nil
	}}
	svc := service.NewAPIKeyService(repo, nil, nil, nil, nil, nil, cfg)
	svc.SetSettingService(service.NewSettingService(&panelRateLimitStubRepo{}, cfg))
	return svc, key
}

func TestUserMigrationGatewayResponses(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.CoveOneMigration.APIBaseURL = migratedTestBaseURL
	svc, key := newUserMigratedTestService(cfg, &service.User{ID: 7, Status: service.StatusMigrated})
	settings := service.NewSettingService(&panelRateLimitStubRepo{}, cfg)
	svc.SetSettingService(settings)
	r := gin.New()
	r.POST("/v1/messages", apiKeyAuthWithSubscription(svc, nil, cfg))
	r.POST("/v1beta/models/:action", APIKeyAuthWithSubscriptionGoogle(svc, nil, cfg))

	do := func(path string) (int, map[string]any) {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.Header.Set("Authorization", "Bearer "+key.Key)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		return w.Code, body
	}

	status, body := do("/v1/messages")
	require.Equal(t, http.StatusForbidden, status)
	require.Equal(t, "USER_MIGRATED", body["code"])
	require.Contains(t, body["message"], migratedTestBaseURL)
	require.Equal(t, map[string]any{"base_url": migratedTestBaseURL}, body["migration"])
	require.Equal(t, map[string]any{"type": "permission_error", "code": "user_migrated", "message": body["message"]}, body["error"])

	status, body = do("/v1beta/models/gemini:generateContent")
	require.Equal(t, http.StatusForbidden, status)
	googleErr, ok := body["error"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "PERMISSION_DENIED", googleErr["status"])
	require.Contains(t, googleErr["message"], migratedTestBaseURL)

	// 在管理后台修改网关地址后，提示立即更新。
	const newBaseURL = "https://new.coveone.example.com"
	_, err := settings.UpdateCoveOneMigrationSettings(context.Background(), service.CoveOneMigrationSettingsInput{APIBaseURL: newBaseURL})
	require.NoError(t, err)
	_, body = do("/v1/messages")
	require.Contains(t, body["message"], newBaseURL)
	require.Equal(t, map[string]any{"base_url": newBaseURL}, body["migration"])
}

// WebSocket 握手后才迁移的用户，在下一轮复验时必须被拒绝。
func TestUserMigrationRejectsNextWebSocketTurn(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.CoveOneMigration.APIBaseURL = migratedTestBaseURL
	user := &service.User{ID: 7, Status: service.StatusActive}
	svc, key := newUserMigratedTestService(cfg, user)
	turn := service.NewConcurrencyService(nil)
	r := gin.New()
	r.GET("/v1/responses", func(c *gin.Context) {
		nextWithAPIKeyAdmissionOwner(c, svc, key.Key, "", key, false)
	}, func(c *gin.Context) {
		_, ok, err := turn.RevalidateAPIKeyQueueTurn(c.Request.Context())
		require.True(t, ok)
		require.NoError(t, err)

		user.Status = service.StatusMigrated
		_, _, err = turn.RevalidateAPIKeyQueueTurn(c.Request.Context())
		require.Equal(t, http.StatusForbidden, infraerrors.Code(err))
		require.Equal(t, "USER_MIGRATED", infraerrors.Reason(err))
		require.Contains(t, infraerrors.Message(err), migratedTestBaseURL)
		c.Status(http.StatusNoContent)
	})

	req := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusNoContent, w.Code)
}

func TestUserMigrationJWTAuth(t *testing.T) {
	user := &service.User{ID: 1, Email: "old@example.com", Role: service.RoleUser, Status: service.StatusActive}
	router, authSvc := newJWTTestEnv(map[int64]*service.User{1: user})
	token, err := authSvc.GenerateToken(context.Background(), user)
	require.NoError(t, err)
	user.Status = service.StatusMigrated

	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	var body ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Equal(t, "USER_MIGRATED", body.Code)
}

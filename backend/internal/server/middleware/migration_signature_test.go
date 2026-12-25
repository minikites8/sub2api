//go:build unit

package middleware

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/migrationproto"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestMigrationSignature(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		secret = "migration-v1-test-secret-0123456789abcdef"
		path   = "/api/v1/internal/migration/claim"
		body   = `{"nonce":"00112233445566778899aabbccddeeff","coveone_user_id":42}`
	)
	tests := []struct {
		name     string
		disabled bool
		signPath string
		signBody string
		sentBody string
		age      time.Duration
		status   int
		reason   string
	}{
		{name: "签名有效", signPath: path, signBody: body, sentBody: body, status: http.StatusOK},
		{name: "请求体被篡改", signPath: path, signBody: body, sentBody: strings.Replace(body, "42", "43", 1), status: http.StatusUnauthorized, reason: migrationproto.ReasonBadSignature},
		{name: "路径不符", signPath: "/api/v1/internal/migration/ack", signBody: body, sentBody: body, status: http.StatusUnauthorized, reason: migrationproto.ReasonBadSignature},
		{name: "时间戳过期", signPath: path, signBody: body, sentBody: body, age: 10 * time.Minute, status: http.StatusUnauthorized, reason: migrationproto.ReasonBadSignature},
		{name: "请求体过大", signPath: path, signBody: body, sentBody: strings.Repeat("a", migrationMaxBodyBytes+1), status: http.StatusRequestEntityTooLarge},
		{name: "未启用", disabled: true, signPath: path, signBody: body, sentBody: body, status: http.StatusNotFound, reason: "MIGRATION_DISABLED"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var handled []byte
			r := gin.New()
			settings := service.NewSettingService(&panelRateLimitStubRepo{}, &config.Config{
				CoveOneMigration: config.CoveOneMigrationConfig{Enabled: !tt.disabled, SharedSecret: secret},
			})
			r.POST(path, MigrationSignature(settings), func(c *gin.Context) {
				handled, _ = io.ReadAll(c.Request.Body)
				c.Status(http.StatusOK)
			})

			ts := time.Now().Add(-tt.age).Unix()
			req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(tt.sentBody))
			req.Header.Set(migrationproto.HeaderTimestamp, strconv.FormatInt(ts, 10))
			req.Header.Set(migrationproto.HeaderSignature, migrationproto.SignS2SRequest(secret, http.MethodPost, tt.signPath, ts, []byte(tt.signBody)))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			require.Equal(t, tt.status, w.Code)
			if tt.status == http.StatusOK {
				require.Equal(t, body, string(handled))
				return
			}
			require.Nil(t, handled)
			require.Contains(t, w.Body.String(), tt.reason)
		})
	}
}

// 在管理后台启用迁移或更换密钥后，同一路由无需重启即按新配置验签。
func TestMigrationSignatureHotReload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		path      = "/api/v1/internal/migration/claim"
		oldSecret = "migration-v1-old-secret-0123456789abcdef"
		newSecret = "migration-v1-new-secret-0123456789abcdef"
	)
	cfg := &config.Config{}
	cfg.JWT.Secret = strings.Repeat("j", 32)
	settings := service.NewSettingService(&panelRateLimitStubRepo{}, cfg)
	r := gin.New()
	r.POST(path, MigrationSignature(settings), func(c *gin.Context) { c.Status(http.StatusOK) })
	do := func(secret string) int {
		ts := time.Now().Unix()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
		req.Header.Set(migrationproto.HeaderTimestamp, strconv.FormatInt(ts, 10))
		req.Header.Set(migrationproto.HeaderSignature, migrationproto.SignS2SRequest(secret, http.MethodPost, path, ts, []byte("{}")))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}
	save := func(enabled bool, secret string) {
		_, err := settings.UpdateCoveOneMigrationSettings(t.Context(), service.CoveOneMigrationSettingsInput{
			Enabled: enabled, SharedSecret: secret,
			CallbackURL: "https://coveone.example.com/callback", APIBaseURL: "https://api.coveone.example.com",
		})
		require.NoError(t, err)
	}

	require.Equal(t, http.StatusNotFound, do(oldSecret))
	save(true, oldSecret)
	require.Equal(t, http.StatusOK, do(oldSecret))
	save(true, newSecret)
	require.Equal(t, http.StatusUnauthorized, do(oldSecret))
	require.Equal(t, http.StatusOK, do(newSecret))
	save(false, "")
	require.Equal(t, http.StatusNotFound, do(newSecret))
}

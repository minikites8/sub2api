//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type migrationConfigSettingRepo struct {
	service.SettingRepository
	values map[string]string
}

func (r *migrationConfigSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	value, ok := r.values[key]
	if !ok {
		return "", service.ErrSettingNotFound
	}
	return value, nil
}

func (r *migrationConfigSettingRepo) Set(_ context.Context, key, value string) error {
	r.values[key] = value
	return nil
}

func TestCoveOneMigrationConfigAPI(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const secret = "migration-v1-test-secret-0123456789abcdef"
	cfg := &config.Config{}
	cfg.JWT.Secret = strings.Repeat("j", 32)
	settings := service.NewSettingService(&migrationConfigSettingRepo{values: map[string]string{}}, cfg)
	h := NewApinodeMigrationHandler(nil, settings)
	r := gin.New()
	r.GET("/config", h.GetConfig)
	r.PUT("/config", h.UpdateConfig)
	do := func(method, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, "/config", strings.NewReader(body)))
		require.NotContains(t, w.Body.String(), secret)
		return w
	}

	const urls = `"callback_url":"https://coveone.example.com/callback","api_base_url":"https://api.coveone.example.com"`
	w := do(http.MethodPut, `{"enabled":true,`+urls+`}`)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), "COVEONE_MIGRATION_CONFIG_INVALID")

	w = do(http.MethodPut, `{"enabled":true,"shared_secret":"`+secret+`",`+urls+`}`)
	require.Equal(t, http.StatusOK, w.Code)
	saved := w.Body.String()
	require.Contains(t, saved, `"has_shared_secret":true`)
	require.Contains(t, saved, `"settle_seconds":10`)

	w = do(http.MethodPut, `{"enabled":true,`+urls+`}`)
	require.Equal(t, http.StatusOK, w.Code)
	require.JSONEq(t, saved, w.Body.String())
	require.JSONEq(t, saved, do(http.MethodGet, "").Body.String())
}

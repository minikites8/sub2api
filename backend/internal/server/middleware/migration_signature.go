package middleware

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/migrationproto"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const migrationMaxBodyBytes = 64 << 10

// MigrationSignature 校验 CoveOne 服务间请求的 HMAC-SHA256 签名。
// 验签针对原始请求体字节，通过后回填供 handler 解析；claim 与 ack 均幂等，无需防重放。
// 每次请求读取当前配置，在管理后台开关迁移或更换密钥后无需重启。
func MigrationSignature(settingService *service.SettingService) gin.HandlerFunc {
	return func(c *gin.Context) {
		cfg, err := settingService.GetCoveOneMigrationConfig(c.Request.Context())
		if err != nil {
			response.ErrorFrom(c, err)
			c.Abort()
			return
		}
		if !cfg.Enabled {
			response.ErrorFrom(c, service.ErrMigrationDisabled)
			c.Abort()
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, migrationMaxBodyBytes))
		if err != nil {
			status := http.StatusBadRequest
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				status = http.StatusRequestEntityTooLarge
			}
			response.Error(c, status, "Invalid request body")
			c.Abort()
			return
		}
		if err := migrationproto.VerifyS2SRequest(
			cfg.SharedSecret, c.Request.Method, c.Request.URL.Path,
			c.GetHeader(migrationproto.HeaderTimestamp), c.GetHeader(migrationproto.HeaderSignature),
			body, time.Now(),
		); err != nil {
			logger.FromContext(c.Request.Context()).Warn("migration request signature rejected",
				zap.String("path", c.Request.URL.Path), zap.Error(err))
			response.ErrorFrom(c, infraerrors.Unauthorized(migrationproto.ReasonBadSignature, "invalid migration signature"))
			c.Abort()
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(body))
		c.Next()
	}
}

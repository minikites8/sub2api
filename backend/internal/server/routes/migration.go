package routes

import (
	"time"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	ratelimit "github.com/Wei-Shaw/sub2api/internal/middleware"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

// RegisterMigrationRoutes 注册自助迁移到 CoveOne 的路由。
// 始终注册，是否启用由各接口按当前配置判断。
func RegisterMigrationRoutes(
	v1 *gin.RouterGroup,
	h *handler.Handlers,
	jwtAuth middleware.JWTAuthMiddleware,
	auditLog middleware.AuditLogMiddleware,
	settingService *service.SettingService,
	panelRateLimiter *middleware.PanelRateLimiter,
	redisClient *redis.Client,
) {
	rateLimiter := ratelimit.NewRateLimiter(redisClient)

	// 公开接口：登录前先校验迁移链接
	v1.POST("/migration/coveone/inspect", rateLimiter.LimitWithOptions("migration-inspect", 30, time.Minute, ratelimit.RateLimitOptions{
		FailureMode: ratelimit.RateLimitFailClose,
	}), h.ApinodeMigration.Inspect)

	authenticated := v1.Group("/user/migration/coveone")
	authenticated.Use(gin.HandlerFunc(jwtAuth))
	authenticated.Use(middleware.BackendModeUserGuard(settingService))
	authenticated.Use(panelRateLimiter.Global())
	authenticated.Use(gin.HandlerFunc(auditLog))
	{
		authenticated.POST("/preview", h.ApinodeMigration.Preview)
		authenticated.POST("/confirm", h.ApinodeMigration.Confirm)
	}

	// 服务间接口：仅凭 HMAC 签名鉴权，不挂审计与请求采集，避免明文 Key 落日志
	internal := v1.Group("/internal/migration")
	internal.Use(middleware.MigrationSignature(settingService))
	{
		internal.POST("/claim", h.ApinodeMigration.Claim)
		internal.POST("/ack", h.ApinodeMigration.Ack)
	}
}

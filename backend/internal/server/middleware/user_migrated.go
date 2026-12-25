package middleware

import (
	"net/http"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// abortIfUserMigrated 对已迁移到 CoveOne 的用户返回 403 USER_MIGRATED 并附带新网关地址。
// 须在通用的 !IsActive() 判断之前调用。
func abortIfUserMigrated(c *gin.Context, apiKeyService *service.APIKeyService, user *service.User, googleStyle bool) bool {
	if user == nil || !user.IsMigrated() {
		return false
	}
	MarkIngressRejected(c, IngressRejectUserInactive)
	abortWithUserMigrated(c, apiKeyService.UserMigratedError(), googleStyle)
	return true
}

// abortWithUserMigrated 同时携带本站 code/message 与 OpenAI、Anthropic 兼容的 error 对象，
// Google 协议沿用其原生错误格式。
func abortWithUserMigrated(c *gin.Context, migrated *infraerrors.ApplicationError, googleStyle bool) {
	if googleStyle {
		abortWithGoogleError(c, http.StatusForbidden, migrated.Message)
		return
	}
	if isCCSwitchUsageRequest(c) {
		AbortWithError(c, http.StatusForbidden, migrated.Reason, migrated.Message)
		return
	}
	c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
		"code":    migrated.Reason,
		"message": migrated.Message,
		"error": gin.H{
			"type":    "permission_error",
			"code":    "user_migrated",
			"message": migrated.Message,
		},
		"migration": gin.H{"base_url": migrated.Metadata[service.UserMigratedBaseURLKey]},
	})
}

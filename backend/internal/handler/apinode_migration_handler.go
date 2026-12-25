package handler

import (
	"log/slog"

	"github.com/Wei-Shaw/sub2api/internal/pkg/migrationproto"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// ApinodeMigrationHandler 处理用户自助迁移到 CoveOne 的页面接口与服务间接口。
type ApinodeMigrationHandler struct {
	service  *service.ApinodeMigrationService
	settings *service.SettingService
}

func NewApinodeMigrationHandler(service *service.ApinodeMigrationService, settings *service.SettingService) *ApinodeMigrationHandler {
	return &ApinodeMigrationHandler{service: service, settings: settings}
}

type migrationIntentRequest struct {
	Intent string `json:"intent" binding:"required"`
}

// Inspect 校验迁移链接，无需登录。
// POST /api/v1/migration/coveone/inspect
func (h *ApinodeMigrationHandler) Inspect(c *gin.Context) {
	var req migrationIntentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request")
		return
	}
	result, err := h.service.Inspect(c.Request.Context(), req.Intent)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

// Preview 返回当前用户的迁移预览。
// POST /api/v1/user/migration/coveone/preview
func (h *ApinodeMigrationHandler) Preview(c *gin.Context) {
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	var req migrationIntentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request")
		return
	}
	preview, err := h.service.Preview(c.Request.Context(), subject.UserID, req.Intent)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, preview)
}

// Confirm 冻结当前用户并生成导出记录。
// POST /api/v1/user/migration/coveone/confirm
func (h *ApinodeMigrationHandler) Confirm(c *gin.Context) {
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	var req service.ApinodeMigrationConfirmInput
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request")
		return
	}
	result, err := h.service.Confirm(c.Request.Context(), subject.UserID, req)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	slog.Info("coveone migration frozen", "user_id", subject.UserID, "export_id", result.ExportID)
	response.Success(c, result)
}

// Claim 由 CoveOne 服务端领取导出内容。响应含明文 Key，禁止缓存和写日志。
// POST /api/v1/internal/migration/claim
func (h *ApinodeMigrationHandler) Claim(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var req migrationproto.ClaimRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request")
		return
	}
	result, err := h.service.Claim(c.Request.Context(), req)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	slog.Info("coveone migration claimed", "user_id", result.ApinodeUserID, "export_id", result.ExportID,
		"keys", len(result.Keys), "skipped_keys", len(result.SkippedKeys))
	response.Success(c, result)
}

// Ack 由 CoveOne 服务端确认迁移完成。
// POST /api/v1/internal/migration/ack
func (h *ApinodeMigrationHandler) Ack(c *gin.Context) {
	var req migrationproto.AckRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request")
		return
	}
	result, err := h.service.Ack(c.Request.Context(), req)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	slog.Info("coveone migration completed", "export_id", result.ExportID,
		"imported_keys", req.ImportedKeys, "skipped_keys", req.SkippedKeys)
	response.Success(c, result)
}

// GetConfig 返回迁移配置，不含共享密钥。
// GET /api/v1/admin/coveone-migration/config
func (h *ApinodeMigrationHandler) GetConfig(c *gin.Context) {
	settings, err := h.settings.GetCoveOneMigrationSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, settings)
}

// UpdateConfig 保存迁移配置并立即生效。
// PUT /api/v1/admin/coveone-migration/config
func (h *ApinodeMigrationHandler) UpdateConfig(c *gin.Context) {
	var req service.CoveOneMigrationSettingsInput
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request")
		return
	}
	settings, err := h.settings.UpdateCoveOneMigrationSettings(c.Request.Context(), req)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, settings)
}

package handler

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/filetransport"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

// PixLab internal backchannel headers (G1 §5). The wire format is identical to
// PixLab's internal_auth canonical payload:
//
//	timestamp \n nonce \n METHOD \n request.url.path \n sha256(body)
const (
	pixLabBackchannelKeyIDHeader     = "X-PixLab-Key-Id"
	pixLabBackchannelTimestampHeader = "X-PixLab-Timestamp"
	pixLabBackchannelNonceHeader     = "X-PixLab-Nonce"
	pixLabBackchannelSignatureHeader = "X-PixLab-Signature"

	// pixLabBackchannelClockSkew is the accepted timestamp window. PixLab uses
	// the same ±60s window on its side.
	pixLabBackchannelClockSkew = 60 * time.Second
	// pixLabBackchannelNonceTTL must exceed 2x the clock skew so a replay
	// inside the accepted timestamp window is always remembered.
	pixLabBackchannelNonceTTL     = 10 * time.Minute
	pixLabBackchannelNoncePrefix  = "pixlab:backchannel:nonce:"
	pixLabBackchannelJSONBodyMax  = 1 << 20
	pixLabBackchannelNonceMinSize = 8
	pixLabBackchannelNonceMaxSize = 128
)

// PixLabPublicSourceHandler serves the PixLab -> WeKnora internal backchannel:
// provisioning of project spaces and public sources, plus public-document
// maintenance. It is registered before the ordinary WeKnora auth middleware and
// authenticates every request with the shared backchannel HMAC key.
type PixLabPublicSourceHandler struct {
	service *appservice.PixLabPublicSourceService
	redis   *redis.Client
	now     func() time.Time
}

// NewPixLabPublicSourceHandler is the production constructor; the container
// injects the shared Redis client so nonce replay protection uses the same
// cache as the workbench session store.
func NewPixLabPublicSourceHandler(
	service *appservice.PixLabPublicSourceService, redisClient *redis.Client,
) *PixLabPublicSourceHandler {
	return &PixLabPublicSourceHandler{service: service, redis: redisClient, now: time.Now}
}

// RequireBackchannelSignature verifies the PixLab HMAC envelope. It rejects
// unknown keys, stale timestamps, bad signatures and replayed nonces with
// 401 BACKCHANNEL_AUTH_FAILED, matching the contract's error code.
func (h *PixLabPublicSourceHandler) RequireBackchannelSignature() gin.HandlerFunc {
	return func(c *gin.Context) {
		config := h.service.Config()
		if err := config.Validate(); err != nil {
			h.fail(c, err)
			c.Abort()
			return
		}
		keyID := strings.TrimSpace(c.GetHeader(pixLabBackchannelKeyIDHeader))
		timestampRaw := strings.TrimSpace(c.GetHeader(pixLabBackchannelTimestampHeader))
		nonce := strings.TrimSpace(c.GetHeader(pixLabBackchannelNonceHeader))
		signature := strings.TrimSpace(c.GetHeader(pixLabBackchannelSignatureHeader))
		if keyID == "" || timestampRaw == "" || nonce == "" || signature == "" {
			h.rejectAuth(c, "Backchannel credentials are missing")
			return
		}
		if !hmac.Equal([]byte(keyID), []byte(config.KeyID)) {
			h.rejectAuth(c, "Backchannel key is not recognized")
			return
		}
		if len(nonce) < pixLabBackchannelNonceMinSize || len(nonce) > pixLabBackchannelNonceMaxSize {
			h.rejectAuth(c, "Backchannel nonce is invalid")
			return
		}
		timestamp, err := strconv.ParseInt(timestampRaw, 10, 64)
		if err != nil {
			h.rejectAuth(c, "Backchannel timestamp is invalid")
			return
		}
		now := h.now().Unix()
		if timestamp < now-int64(pixLabBackchannelClockSkew/time.Second) ||
			timestamp > now+int64(pixLabBackchannelClockSkew/time.Second) {
			h.rejectAuth(c, "Backchannel timestamp is outside the accepted window")
			return
		}

		body, err := h.readBody(c)
		if err != nil {
			h.fail(c, appserviceErrorFromPublicSource(http.StatusBadRequest, "INVALID_REQUEST",
				"Request body is invalid", err))
			c.Abort()
			return
		}
		digest := sha256.Sum256(body)
		canonical := strings.Join([]string{
			timestampRaw, nonce, c.Request.Method, c.Request.URL.Path, hex.EncodeToString(digest[:]),
		}, "\n")
		signer := hmac.New(sha256.New, []byte(config.Secret))
		_, _ = signer.Write([]byte(canonical))
		provided, err := hex.DecodeString(signature)
		if err != nil || !hmac.Equal(provided, signer.Sum(nil)) {
			h.rejectAuth(c, "Backchannel signature is invalid")
			return
		}

		// A valid signature is required before touching the replay cache so an
		// unauthenticated caller cannot flood it.
		if h.redis == nil {
			h.fail(c, appserviceErrorFromPublicSource(http.StatusServiceUnavailable,
				"SESSION_STORE_UNAVAILABLE", "Backchannel replay protection is unavailable", nil))
			c.Abort()
			return
		}
		nonceKey := pixLabBackchannelNoncePrefix + sha256HexBackchannel(keyID+"|"+nonce)
		created, err := h.redis.SetNX(c.Request.Context(), nonceKey, "1", pixLabBackchannelNonceTTL).Result()
		if err != nil {
			h.fail(c, appserviceErrorFromPublicSource(http.StatusServiceUnavailable,
				"SESSION_STORE_UNAVAILABLE", "Backchannel replay protection is unavailable", err))
			c.Abort()
			return
		}
		if !created {
			h.rejectAuth(c, "Backchannel request was replayed")
			return
		}
		c.Next()
	}
}

// readBody buffers the request body (bounded) and restores it for the handler.
// Multipart uploads pass through this too, so the buffer is sized from the
// deployment's max file size.
func (h *PixLabPublicSourceHandler) readBody(c *gin.Context) ([]byte, error) {
	limit := int64(pixLabBackchannelJSONBodyMax)
	if maxFileSize := int64(utils.GetMaxFileSizeMB()) * 1024 * 1024; maxFileSize > 0 {
		limit = maxFileSize + pixLabBackchannelJSONBodyMax
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		return nil, err
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	return body, nil
}

func (h *PixLabPublicSourceHandler) rejectAuth(c *gin.Context, message string) {
	h.fail(c, appserviceErrorFromPublicSource(
		http.StatusUnauthorized, "BACKCHANNEL_AUTH_FAILED", message, nil,
	))
	c.Abort()
}

func sha256HexBackchannel(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

// ---------------------------------------------------------------------------
// Provisioning endpoints
// ---------------------------------------------------------------------------

// ProvisionProjectSpace handles POST /internal/project-spaces.
func (h *PixLabPublicSourceHandler) ProvisionProjectSpace(c *gin.Context) {
	var request types.PixLabProjectSpaceProvisionRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		h.fail(c, appserviceErrorFromPublicSource(http.StatusBadRequest, "INVALID_REQUEST",
			"Request body is invalid", err))
		return
	}
	response, err := h.service.ProvisionProjectSpace(c.Request.Context(), request)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, response)
}

// ProvisionPublicSource handles POST /internal/public-sources.
func (h *PixLabPublicSourceHandler) ProvisionPublicSource(c *gin.Context) {
	var request types.PixLabPublicSourceProvisionRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		h.fail(c, appserviceErrorFromPublicSource(http.StatusBadRequest, "INVALID_REQUEST",
			"Request body is invalid", err))
		return
	}
	response, err := h.service.ProvisionPublicSource(c.Request.Context(), request)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, response)
}

// ---------------------------------------------------------------------------
// Public document maintenance endpoints
// ---------------------------------------------------------------------------

// PublicSourceSummary handles GET /internal/public-sources/:source_ref/summary.
func (h *PixLabPublicSourceHandler) PublicSourceSummary(c *gin.Context) {
	summary, err := h.service.PublicSourceSummary(c.Request.Context(), c.Param("source_ref"))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, summary)
}

// ListPublicSourceDocuments handles
// GET /internal/public-sources/:source_ref/documents.
func (h *PixLabPublicSourceHandler) ListPublicSourceDocuments(c *gin.Context) {
	page := parseBoundedInt(c.Query("page"), 1, 1, 1_000_000)
	size := parseBoundedInt(c.Query("size"), 20, 1, 100)
	documents, err := h.service.ListPublicSourceDocuments(c.Request.Context(), c.Param("source_ref"), page, size)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, documents)
}

// UploadPublicSourceDocument handles
// POST /internal/public-sources/:source_ref/documents (multipart file).
func (h *PixLabPublicSourceHandler) UploadPublicSourceDocument(c *gin.Context) {
	maxSizeMB := utils.GetMaxFileSizeMB()
	maxSize := int64(maxSizeMB) * 1024 * 1024
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSize+pixLabBackchannelJSONBodyMax)
	file, err := c.FormFile("file")
	if err != nil {
		h.fail(c, appserviceErrorFromPublicSource(http.StatusBadRequest, "INVALID_REQUEST",
			"File upload failed", err))
		return
	}
	if file.Size > maxSize {
		h.fail(c, appserviceErrorFromPublicSource(http.StatusRequestEntityTooLarge, "INVALID_REQUEST",
			"File is too large", nil))
		return
	}
	customFileName := strings.TrimSpace(c.PostForm("fileName"))
	response, err := h.service.UploadPublicSourceDocument(
		c.Request.Context(), c.Param("source_ref"), file, customFileName,
	)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusCreated, response)
}

// ReplacePublicSourceDocument handles
// POST /internal/public-sources/:source_ref/documents/:document_id/replace-file.
func (h *PixLabPublicSourceHandler) ReplacePublicSourceDocument(c *gin.Context) {
	maxSizeMB := utils.GetMaxFileSizeMB()
	maxSize := int64(maxSizeMB) * 1024 * 1024
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSize+pixLabBackchannelJSONBodyMax)
	file, err := c.FormFile("file")
	if err != nil {
		h.fail(c, appserviceErrorFromPublicSource(http.StatusBadRequest, "INVALID_REQUEST",
			"File upload failed", err))
		return
	}
	if file.Size > maxSize {
		h.fail(c, appserviceErrorFromPublicSource(http.StatusRequestEntityTooLarge, "INVALID_REQUEST",
			"File is too large", nil))
		return
	}
	response, err := h.service.ReplacePublicSourceDocument(
		c.Request.Context(), c.Param("source_ref"), c.Param("document_id"), file,
		strings.TrimSpace(c.PostForm("fileName")), strings.TrimSpace(c.PostForm("expected_file_hash")),
	)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, response)
}

// PublicSourceDocumentStatus handles
// GET /internal/public-sources/:source_ref/documents/:document_id/status.
func (h *PixLabPublicSourceHandler) PublicSourceDocumentStatus(c *gin.Context) {
	status, err := h.service.PublicSourceDocumentStatus(
		c.Request.Context(), c.Param("source_ref"), c.Param("document_id"),
	)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, status)
}

// PreviewPublicSourceDocument handles
// GET /internal/public-sources/:source_ref/documents/:document_id/preview.
func (h *PixLabPublicSourceHandler) PreviewPublicSourceDocument(c *gin.Context) {
	file, filename, err := h.service.OpenPublicSourceDocument(
		c.Request.Context(), c.Param("source_ref"), c.Param("document_id"),
	)
	if err != nil {
		h.fail(c, err)
		return
	}
	defer func() { _ = file.Close() }()
	if err := filetransport.Serve(c.Writer, c.Request, file, filetransport.Options{
		Filename: filename, CacheControl: "private, no-store",
	}); err != nil {
		logger.Errorf(c.Request.Context(), "PixLab public source preview failed: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Error rendering
// ---------------------------------------------------------------------------

func (h *PixLabPublicSourceHandler) fail(c *gin.Context, err error) {
	status, code, message := http.StatusInternalServerError, "WEKNORA_ERROR", "Internal request failed"
	var sourceErr *appservice.PixLabPublicSourceError
	if errors.As(err, &sourceErr) {
		status, code, message = sourceErr.Status, sourceErr.Code, sourceErr.Message
	}
	if status >= 500 {
		logger.Errorf(c.Request.Context(), "PixLab internal backchannel request failed: %v", err)
	}
	// The contract's internal protocol uses {"error": "..."} with no resource
	// names; code and request_id are additive and safe.
	c.AbortWithStatusJSON(status, gin.H{
		"error":      message,
		"code":       code,
		"request_id": c.GetString(types.RequestIDContextKey.String()),
	})
}

func appserviceErrorFromPublicSource(status int, code, message string, cause error) error {
	return &appservice.PixLabPublicSourceError{Status: status, Code: code, Message: message, Cause: cause}
}

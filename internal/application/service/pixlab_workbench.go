package service

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/redis/go-redis/v9"
)

const (
	PixLabWorkbenchCookieName = "wk_pixlab"
	workbenchSessionPrefix    = "pixlab:workbench:session:"
	maxBackchannelBodyBytes   = 1 << 20
)

// PixLabWorkbenchError is safe to expose through the dedicated workbench API.
type PixLabWorkbenchError struct {
	Status  int
	Code    string
	Message string
	Cause   error
}

func (e *PixLabWorkbenchError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: %v", e.Message, e.Cause)
	}
	return e.Message
}

func (e *PixLabWorkbenchError) Unwrap() error { return e.Cause }

func workbenchError(status int, code, message string, cause error) error {
	return &PixLabWorkbenchError{Status: status, Code: code, Message: message, Cause: cause}
}

type PixLabWorkbenchConfig struct {
	Source          string
	HeaderPrefix    string
	UserIDPrefix    string
	Channel         string
	Enabled         bool
	InternalBaseURL string
	KeyID           string
	Secret          string
	PublicOrigin    string
	SessionTTL      time.Duration
	RequestTimeout  time.Duration
}

func LoadPixLabWorkbenchConfig() PixLabWorkbenchConfig {
	return PixLabWorkbenchConfig{
		Source:          "pixlab",
		HeaderPrefix:    "X-PixLab",
		UserIDPrefix:    "pixlab:",
		Channel:         "pixlab-workbench",
		Enabled:         parseEnvBool("PIXLAB_BRIDGE_ENABLED", false),
		InternalBaseURL: strings.TrimRight(strings.TrimSpace(os.Getenv("PIXLAB_INTERNAL_BASE_URL")), "/"),
		KeyID:           strings.TrimSpace(os.Getenv("PIXLAB_BACKCHANNEL_KEY_ID")),
		Secret:          os.Getenv("PIXLAB_BACKCHANNEL_SECRET"),
		PublicOrigin:    strings.TrimRight(strings.TrimSpace(os.Getenv("PIXLAB_PUBLIC_ORIGIN")), "/"),
		SessionTTL:      parseEnvDuration("PIXLAB_WORKBENCH_SESSION_TTL", time.Hour),
		RequestTimeout:  parseEnvDuration("PIXLAB_BACKCHANNEL_TIMEOUT", 10*time.Second),
	}
}

func LoadMemoryLabWorkbenchConfig() (string, PixLabWorkbenchConfig) {
	projectCode := strings.TrimSpace(os.Getenv("MEMORYLAB_PROJECT_CODE"))
	if projectCode == "" {
		projectCode = "MEMORYLAB_MRA"
	}
	return projectCode, PixLabWorkbenchConfig{
		Source:          "memorylab",
		HeaderPrefix:    "X-MemoryLab",
		UserIDPrefix:    "memorylab:",
		Channel:         "memorylab-workbench",
		Enabled:         parseEnvBool("MEMORYLAB_BRIDGE_ENABLED", false),
		InternalBaseURL: strings.TrimRight(strings.TrimSpace(os.Getenv("MEMORYLAB_INTERNAL_BASE_URL")), "/"),
		KeyID:           strings.TrimSpace(os.Getenv("MEMORYLAB_BACKCHANNEL_KEY_ID")),
		Secret:          os.Getenv("MEMORYLAB_BACKCHANNEL_SECRET"),
		PublicOrigin:    strings.TrimRight(strings.TrimSpace(os.Getenv("MEMORYLAB_PUBLIC_ORIGIN")), "/"),
		SessionTTL:      parseEnvDuration("MEMORYLAB_WORKBENCH_SESSION_TTL", time.Hour),
		RequestTimeout:  parseEnvDuration("MEMORYLAB_BACKCHANNEL_TIMEOUT", 10*time.Second),
	}
}

func (c PixLabWorkbenchConfig) normalizedSource() string {
	if c.Source == "" {
		return "pixlab"
	}
	return c.Source
}

func (c PixLabWorkbenchConfig) normalizedHeaderPrefix() string {
	if c.HeaderPrefix == "" {
		return "X-PixLab"
	}
	return c.HeaderPrefix
}

func (c PixLabWorkbenchConfig) normalizedUserIDPrefix() string {
	if c.UserIDPrefix == "" {
		return "pixlab:"
	}
	return c.UserIDPrefix
}

func (c PixLabWorkbenchConfig) normalizedChannel() string {
	if c.Channel == "" {
		return "pixlab-workbench"
	}
	return c.Channel
}

func parseEnvBool(name string, fallback bool) bool {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	value, err := strconv.ParseBool(raw)
	return err == nil && value
}

func parseEnvDuration(name string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if duration, err := time.ParseDuration(raw); err == nil && duration > 0 {
		return duration
	}
	return fallback
}

func (c PixLabWorkbenchConfig) Validate() error {
	if !c.Enabled {
		return workbenchError(http.StatusNotFound, "WORKBENCH_DISABLED", "Project knowledge workbench is disabled", nil)
	}
	if c.InternalBaseURL == "" || c.KeyID == "" || c.Secret == "" || c.PublicOrigin == "" {
		return workbenchError(http.StatusServiceUnavailable, "BACKCHANNEL_NOT_CONFIGURED", "Host bridge is not configured", nil)
	}
	internalURL, err := url.Parse(c.InternalBaseURL)
	if err != nil || internalURL.Scheme == "" || internalURL.Host == "" {
		return workbenchError(http.StatusServiceUnavailable, "BACKCHANNEL_NOT_CONFIGURED", "Host internal URL is invalid", err)
	}
	publicURL, err := url.Parse(c.PublicOrigin)
	if err != nil || publicURL.Scheme == "" || publicURL.Host == "" || publicURL.Path != "" {
		return workbenchError(http.StatusServiceUnavailable, "BACKCHANNEL_NOT_CONFIGURED", "Host public origin is invalid", err)
	}
	if c.SessionTTL < time.Minute {
		return workbenchError(http.StatusServiceUnavailable, "BACKCHANNEL_NOT_CONFIGURED", "Workbench session TTL must be at least one minute", nil)
	}
	return nil
}

func (c PixLabWorkbenchConfig) CookieSecure() bool {
	parsed, err := url.Parse(c.PublicOrigin)
	return err == nil && strings.EqualFold(parsed.Scheme, "https")
}

type PixLabPrincipalClient interface {
	Redeem(ctx context.Context, ticket, projectCode string) (*types.PixLabPrincipal, error)
	Validate(ctx context.Context, principal types.PixLabPrincipal) (*types.PixLabPrincipal, error)
}

type pixLabHTTPClient struct {
	config PixLabWorkbenchConfig
	client *http.Client
	now    func() time.Time
}

func newPixLabHTTPClient(config PixLabWorkbenchConfig) PixLabPrincipalClient {
	return &pixLabHTTPClient{
		config: config,
		client: &http.Client{Timeout: config.RequestTimeout},
		now:    time.Now,
	}
}

func (c *pixLabHTTPClient) Redeem(ctx context.Context, ticket, projectCode string) (*types.PixLabPrincipal, error) {
	return c.post(ctx, "/api/v1/internal/weknora/tickets/redeem", map[string]string{
		"ticket": ticket, "project_code": projectCode,
	})
}

func (c *pixLabHTTPClient) Validate(ctx context.Context, principal types.PixLabPrincipal) (*types.PixLabPrincipal, error) {
	payload := struct {
		UserID            string `json:"user_id"`
		ProjectCode       string `json:"project_code"`
		PixLabSessionID   string `json:"pixlab_session_id"`
		PermissionVersion int    `json:"permission_version"`
		BindingRevision   int    `json:"binding_revision"`
		// ScopeRevision is the stream/session snapshot. The host never rejects
		// on a mismatch; the caller compares the returned value itself so it can
		// cancel generation when the project's knowledge scope changed (G1 搂4.4
		// / 搂6.2).
		ScopeRevision int `json:"scope_revision,omitempty"`
	}{
		UserID: principal.UserID, ProjectCode: principal.ProjectCode,
		PixLabSessionID:   principal.PixLabSessionID,
		PermissionVersion: principal.PermissionVersion,
		BindingRevision:   principal.BindingRevision,
		ScopeRevision:     principal.ScopeRevision,
	}
	return c.post(ctx, "/api/v1/internal/weknora/principals/validate", payload)
}

func (c *pixLabHTTPClient) post(ctx context.Context, path string, payload any) (*types.PixLabPrincipal, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, workbenchError(http.StatusInternalServerError, "WEKNORA_ERROR", "Failed to encode PixLab request", err)
	}
	nonce, err := randomToken(18)
	if err != nil {
		return nil, workbenchError(http.StatusInternalServerError, "WEKNORA_ERROR", "Failed to create request nonce", err)
	}
	timestamp := strconv.FormatInt(c.now().Unix(), 10)
	bodyHash := sha256.Sum256(body)
	canonical := strings.Join([]string{
		timestamp, nonce, http.MethodPost, path, hex.EncodeToString(bodyHash[:]),
	}, "\n")
	signer := hmac.New(sha256.New, []byte(c.config.Secret))
	_, _ = signer.Write([]byte(canonical))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.InternalBaseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, workbenchError(http.StatusBadGateway, "PIXLAB_UNAVAILABLE", "Failed to create PixLab request", err)
	}
	req.Header.Set("Content-Type", "application/json")
	headerPrefix := c.config.normalizedHeaderPrefix()
	req.Header.Set(headerPrefix+"-Key-Id", c.config.KeyID)
	req.Header.Set(headerPrefix+"-Timestamp", timestamp)
	req.Header.Set(headerPrefix+"-Nonce", nonce)
	req.Header.Set(headerPrefix+"-Signature", hex.EncodeToString(signer.Sum(nil)))

	response, err := c.client.Do(req)
	if err != nil {
		return nil, workbenchError(http.StatusBadGateway, "PIXLAB_UNAVAILABLE", "PixLab authorization service is unavailable", err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, maxBackchannelBodyBytes))
	if err != nil {
		return nil, workbenchError(http.StatusBadGateway, "PIXLAB_UNAVAILABLE", "Failed to read PixLab response", err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, decodePixLabError(response.StatusCode, responseBody)
	}
	var envelope struct {
		Data types.PixLabPrincipal `json:"data"`
	}
	if err := json.Unmarshal(responseBody, &envelope); err != nil {
		return nil, workbenchError(http.StatusBadGateway, "PIXLAB_UNAVAILABLE", "PixLab returned an invalid response", err)
	}
	if envelope.Data.UserID == "" || envelope.Data.ProjectCode == "" || envelope.Data.PixLabSessionID == "" {
		return nil, workbenchError(http.StatusBadGateway, "PIXLAB_UNAVAILABLE", "PixLab returned an incomplete principal", nil)
	}
	return &envelope.Data, nil
}

func decodePixLabError(status int, body []byte) error {
	var payload struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Detail  struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"detail"`
	}
	_ = json.Unmarshal(body, &payload)
	if payload.Code == "" {
		payload.Code, payload.Message = payload.Detail.Code, payload.Detail.Message
	}
	if payload.Code == "" {
		payload.Code = "PIXLAB_AUTHORIZATION_FAILED"
	}
	if payload.Message == "" {
		payload.Message = "PixLab rejected the workbench authorization"
	}
	if status < 400 || status > 599 {
		status = http.StatusBadGateway
	}
	return workbenchError(status, payload.Code, payload.Message, nil)
}

type PixLabWorkbenchService struct {
	config               PixLabWorkbenchConfig
	memoryLabProjectCode string
	memoryLabConfig      PixLabWorkbenchConfig
	repository           interfaces.PixLabWorkbenchRepository
	redis                *redis.Client
	kbService            interfaces.KnowledgeBaseService
	kbShareService       interfaces.KBShareService
	tenantRepo           interfaces.TenantRepository
	knowledge            interfaces.KnowledgeService
	principal            PixLabPrincipalClient
	memoryLabPrincipal   PixLabPrincipalClient
}

func NewPixLabWorkbenchService(
	repository interfaces.PixLabWorkbenchRepository,
	redisClient *redis.Client,
	kbService interfaces.KnowledgeBaseService,
	kbShareService interfaces.KBShareService,
	tenantRepo interfaces.TenantRepository,
	knowledge interfaces.KnowledgeService,
) *PixLabWorkbenchService {
	config := LoadPixLabWorkbenchConfig()
	service := NewPixLabWorkbenchServiceWithConfig(
		config, repository, redisClient, kbService, kbShareService, tenantRepo, knowledge, nil,
	)
	service.memoryLabProjectCode, service.memoryLabConfig = LoadMemoryLabWorkbenchConfig()
	service.memoryLabPrincipal = newPixLabHTTPClient(service.memoryLabConfig)
	return service
}

func NewPixLabWorkbenchServiceWithConfig(
	config PixLabWorkbenchConfig,
	repository interfaces.PixLabWorkbenchRepository,
	redisClient *redis.Client,
	kbService interfaces.KnowledgeBaseService,
	kbShareService interfaces.KBShareService,
	tenantRepo interfaces.TenantRepository,
	knowledge interfaces.KnowledgeService,
	principalClient PixLabPrincipalClient,
) *PixLabWorkbenchService {
	if principalClient == nil {
		principalClient = newPixLabHTTPClient(config)
	}
	return &PixLabWorkbenchService{
		config: config, repository: repository, redis: redisClient,
		kbService: kbService, kbShareService: kbShareService,
		tenantRepo: tenantRepo, knowledge: knowledge, principal: principalClient,
	}
}

func (s *PixLabWorkbenchService) Config() PixLabWorkbenchConfig { return s.config }

func (s *PixLabWorkbenchService) ConfigForProject(projectCode string) PixLabWorkbenchConfig {
	if s.memoryLabProjectCode != "" && projectCode == s.memoryLabProjectCode {
		return s.memoryLabConfig
	}
	return s.config
}

func (s *PixLabWorkbenchService) principalForProject(projectCode string) PixLabPrincipalClient {
	if s.memoryLabProjectCode != "" && projectCode == s.memoryLabProjectCode {
		return s.memoryLabPrincipal
	}
	return s.principal
}

func (s *PixLabWorkbenchService) WorkbenchUserID(principal types.PixLabPrincipal) string {
	return s.ConfigForProject(principal.ProjectCode).normalizedUserIDPrefix() + principal.UserID
}

func (s *PixLabWorkbenchService) WorkbenchChannel(projectCode string) string {
	return s.ConfigForProject(projectCode).normalizedChannel()
}

// WorkbenchSource is the host platform id of the adapter serving projectCode
// ("pixlab", "memorylab", ...). It labels audit rows and document metadata so a
// replacement can be traced back to the platform it came through.
func (s *PixLabWorkbenchService) WorkbenchSource(projectCode string) string {
	return s.ConfigForProject(projectCode).normalizedSource()
}

func (s *PixLabWorkbenchService) ConfigForOrigin(origin string) (PixLabWorkbenchConfig, bool) {
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	for _, config := range []PixLabWorkbenchConfig{s.config, s.memoryLabConfig} {
		if config.Enabled && config.PublicOrigin != "" && hmac.Equal([]byte(origin), []byte(config.PublicOrigin)) {
			return config, true
		}
	}
	return PixLabWorkbenchConfig{}, false
}

func (s *PixLabWorkbenchService) RequireEnabled() error {
	if err := s.config.Validate(); err != nil {
		return err
	}
	if s.redis == nil {
		return workbenchError(http.StatusServiceUnavailable, "SESSION_STORE_UNAVAILABLE", "Workbench session storage is unavailable", nil)
	}
	return nil
}

func (s *PixLabWorkbenchService) RequireEnabledForProject(projectCode string) error {
	if err := s.ConfigForProject(projectCode).Validate(); err != nil {
		return err
	}
	if s.redis == nil {
		return workbenchError(http.StatusServiceUnavailable, "SESSION_STORE_UNAVAILABLE", "Workbench session storage is unavailable", nil)
	}
	return nil
}

func (s *PixLabWorkbenchService) ExchangeTicket(
	ctx context.Context,
	ticket, projectCode string,
) (string, string, *types.PixLabPrincipal, *types.PixLabProjectBinding, error) {
	projectCode, err := normalizeProjectCode(projectCode)
	if err != nil {
		return "", "", nil, nil, err
	}
	if err := s.RequireEnabledForProject(projectCode); err != nil {
		return "", "", nil, nil, err
	}
	if strings.TrimSpace(ticket) == "" {
		return "", "", nil, nil, workbenchError(http.StatusBadRequest, "TICKET_REQUIRED", "Workbench ticket is required", nil)
	}
	principal, err := s.principalForProject(projectCode).Redeem(ctx, ticket, projectCode)
	if err != nil {
		return "", "", nil, nil, err
	}
	if principal.ProjectCode != projectCode {
		return "", "", nil, nil, workbenchError(http.StatusForbidden, "PROJECT_FORBIDDEN", "Ticket does not belong to this project", nil)
	}
	if !principal.HasCapability(types.PixLabCapabilityRead) {
		return "", "", nil, nil, workbenchError(http.StatusForbidden, "PROJECT_FORBIDDEN", "Principal cannot access this project", nil)
	}
	binding, err := s.resolveBinding(ctx, *principal)
	if err != nil {
		return "", "", nil, nil, err
	}
	// A ticket is only exchangeable for a project whose private knowledge base
	// is actually readable; scope resolution reports unavailability instead of
	// failing, but session creation must not hand out a session that can never
	// answer.
	if _, kbErr := s.kbService.GetKnowledgeBaseByID(ctx, binding.KnowledgeBaseID); kbErr != nil {
		return "", "", nil, nil, workbenchError(
			http.StatusConflict, "BINDING_NOT_READY", "Bound knowledge base is unavailable", kbErr,
		)
	}
	sessionToken, err := randomToken(32)
	if err != nil {
		return "", "", nil, nil, workbenchError(http.StatusInternalServerError, "WEKNORA_ERROR", "Failed to create workbench session", err)
	}
	csrfToken, err := randomToken(32)
	if err != nil {
		return "", "", nil, nil, workbenchError(http.StatusInternalServerError, "WEKNORA_ERROR", "Failed to create CSRF token", err)
	}
	session := types.PixLabWorkbenchSession{
		Principal: *principal,
		CSRFHash:  sha256Hex(csrfToken),
		CreatedAt: time.Now().UTC(),
	}
	raw, err := json.Marshal(session)
	if err != nil {
		return "", "", nil, nil, workbenchError(http.StatusInternalServerError, "WEKNORA_ERROR", "Failed to encode workbench session", err)
	}
	config := s.ConfigForProject(projectCode)
	if err := s.redis.Set(ctx, sessionRedisKey(sessionToken), raw, config.SessionTTL).Err(); err != nil {
		return "", "", nil, nil, workbenchError(http.StatusServiceUnavailable, "SESSION_STORE_UNAVAILABLE", "Failed to persist workbench session", err)
	}
	return sessionToken, csrfToken, principal, binding, nil
}

func (s *PixLabWorkbenchService) Authenticate(
	ctx context.Context,
	sessionToken, projectCode, csrfToken string,
	requireCSRF bool,
) (*types.PixLabWorkbenchSession, *types.PixLabProjectBinding, *types.WorkbenchScope, context.Context, error) {
	projectCode, err := normalizeProjectCode(projectCode)
	if err != nil {
		return nil, nil, nil, ctx, err
	}
	if err := s.RequireEnabledForProject(projectCode); err != nil {
		return nil, nil, nil, ctx, err
	}
	if strings.TrimSpace(sessionToken) == "" {
		return nil, nil, nil, ctx, workbenchError(http.StatusUnauthorized, "UNAUTHENTICATED", "Workbench session is missing", nil)
	}
	raw, err := s.redis.Get(ctx, sessionRedisKey(sessionToken)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil, nil, ctx, workbenchError(http.StatusUnauthorized, "UNAUTHENTICATED", "Workbench session expired", nil)
	}
	if err != nil {
		return nil, nil, nil, ctx, workbenchError(http.StatusServiceUnavailable, "SESSION_STORE_UNAVAILABLE", "Failed to read workbench session", err)
	}
	var session types.PixLabWorkbenchSession
	if err := json.Unmarshal(raw, &session); err != nil {
		return nil, nil, nil, ctx, workbenchError(http.StatusUnauthorized, "UNAUTHENTICATED", "Workbench session is invalid", err)
	}
	if session.Principal.ProjectCode != projectCode {
		return nil, nil, nil, ctx, workbenchError(http.StatusNotFound, "SESSION_SCOPE_MISMATCH", "Workbench resource was not found", nil)
	}
	if requireCSRF && !hmac.Equal([]byte(session.CSRFHash), []byte(sha256Hex(csrfToken))) {
		return nil, nil, nil, ctx, workbenchError(http.StatusForbidden, "CSRF_FAILED", "CSRF validation failed", nil)
	}
	validated, err := s.principalForProject(projectCode).Validate(ctx, session.Principal)
	if err != nil {
		return nil, nil, nil, ctx, err
	}
	if validated.UserID != session.Principal.UserID || validated.ProjectCode != projectCode ||
		validated.PixLabSessionID != session.Principal.PixLabSessionID ||
		validated.PermissionVersion != session.Principal.PermissionVersion ||
		validated.BindingRevision != session.Principal.BindingRevision {
		return nil, nil, nil, ctx, workbenchError(http.StatusUnauthorized, "UNAUTHENTICATED", "Host principal changed", nil)
	}
	if !validated.HasCapability(types.PixLabCapabilityRead) {
		return nil, nil, nil, ctx, workbenchError(http.StatusForbidden, "PROJECT_FORBIDDEN", "Principal cannot access this project", nil)
	}
	// The host's validate response is the current authority for scope data:
	// capabilities, project scope revision and granted public sources. Refresh
	// the in-memory session so every handler in this request sees one snapshot.
	session.Principal.Capabilities = append([]string{}, validated.Capabilities...)
	session.Principal.ScopeRevision = validated.ScopeRevision
	session.Principal.PublicSourceRefs = append([]string{}, validated.PublicSourceRefs...)
	session.Principal.Features = append([]string{}, validated.Features...)
	session.Principal.OrganizationID = validated.OrganizationID
	session.Principal.Host = validated.Host

	binding, err := s.resolveBinding(ctx, session.Principal)
	if err != nil {
		return nil, nil, nil, ctx, err
	}
	if s.tenantRepo == nil {
		return nil, nil, nil, ctx, workbenchError(http.StatusServiceUnavailable, "WEKNORA_ERROR", "Tenant repository is unavailable", nil)
	}
	tenant, err := s.tenantRepo.GetTenantByID(ctx, binding.TenantID)
	if err != nil || tenant == nil || tenant.ID != binding.TenantID {
		return nil, nil, nil, ctx, workbenchError(http.StatusConflict, "BINDING_NOT_READY", "Bound tenant is unavailable", err)
	}
	workbenchUserID := s.WorkbenchUserID(session.Principal)
	workbenchRole := types.TenantRoleViewer
	if session.Principal.HasCapability(types.PixLabCapabilityUpload) {
		workbenchRole = types.TenantRoleContributor
	}
	scoped := types.WithCaller(ctx, types.Caller{
		TenantID: binding.TenantID,
		UserID:   workbenchUserID,
		Role:     workbenchRole,
	})
	scoped = types.WithExecutionTenant(scoped, binding.TenantID)
	scoped = context.WithValue(scoped, types.TenantInfoContextKey, tenant)
	scoped = context.WithValue(scoped, types.UserIDContextKey, workbenchUserID)
	scoped = context.WithValue(scoped, types.TenantRoleContextKey, workbenchRole)

	// Resolve the knowledge scope for this request. A private binding whose
	// knowledge base is unavailable is not an authentication failure: the host
	// UI must be able to render the "unconfigured" state (G1 §6.1), while
	// answer requests turn it into 409 BINDING_NOT_READY.
	scope, scopeErr := s.ResolveScope(scoped, binding, session.Principal, workbenchRole)
	if scopeErr != nil {
		return nil, nil, nil, ctx, scopeErr
	}
	if session.Principal.HasCapability(types.PixLabCapabilityUpload) && scope.Ready {
		// The workbench never passes through the ordinary /api/v1/* KB guards, so
		// it must mint the one-KB write grant the service layer requires for
		// in-place updates and reparse. Read-only principals do not get it.
		scoped, err = s.withWorkbenchWriteGrant(scoped, binding)
		if err != nil {
			return nil, nil, nil, ctx, err
		}
	}
	return &session, binding, scope, scoped, nil
}

// withWorkbenchWriteGrant authorizes the project's single bound knowledge base
// for the current caller. The binding was already validated by resolveBinding,
// and the caller's upload capability was checked by Authenticate.
func (s *PixLabWorkbenchService) withWorkbenchWriteGrant(
	ctx context.Context, binding *types.PixLabProjectBinding,
) (context.Context, error) {
	kb, err := s.kbService.GetKnowledgeBaseByID(ctx, binding.KnowledgeBaseID)
	if err != nil || kb == nil || kb.TenantID != binding.TenantID {
		return ctx, workbenchError(
			http.StatusConflict, "BINDING_NOT_READY", "Bound knowledge base is unavailable", err,
		)
	}
	granted, grantErr := access.WithKBIngestGrant(ctx, kb, binding.TenantID)
	if grantErr != nil {
		return ctx, workbenchError(
			http.StatusForbidden, "PROJECT_FORBIDDEN", "Principal cannot write to this project", grantErr,
		)
	}
	return granted, nil
}

// ResumeSession revalidates an existing HttpOnly workbench session and rotates
// the in-memory CSRF credential without extending the Redis session lifetime.
func (s *PixLabWorkbenchService) ResumeSession(
	ctx context.Context,
	sessionToken, projectCode string,
) (string, time.Duration, *types.PixLabWorkbenchSession, *types.PixLabProjectBinding, error) {
	session, binding, _, _, err := s.Authenticate(ctx, sessionToken, projectCode, "", false)
	if err != nil {
		return "", 0, nil, nil, err
	}

	remaining, err := s.redis.PTTL(ctx, sessionRedisKey(sessionToken)).Result()
	if err != nil || remaining <= 0 {
		return "", 0, nil, nil, workbenchError(
			http.StatusUnauthorized,
			"UNAUTHENTICATED",
			"Workbench session expired",
			err,
		)
	}
	csrfToken, err := randomToken(32)
	if err != nil {
		return "", 0, nil, nil, workbenchError(
			http.StatusInternalServerError,
			"WEKNORA_ERROR",
			"Failed to create CSRF token",
			err,
		)
	}
	session.CSRFHash = sha256Hex(csrfToken)
	raw, err := json.Marshal(session)
	if err != nil {
		return "", 0, nil, nil, workbenchError(
			http.StatusInternalServerError,
			"WEKNORA_ERROR",
			"Failed to encode workbench session",
			err,
		)
	}
	result, err := s.redis.SetArgs(ctx, sessionRedisKey(sessionToken), raw, redis.SetArgs{
		Mode: "XX",
		TTL:  remaining,
	}).Result()
	if errors.Is(err, redis.Nil) || (err == nil && result == "") {
		return "", 0, nil, nil, workbenchError(
			http.StatusUnauthorized,
			"UNAUTHENTICATED",
			"Workbench session expired",
			err,
		)
	}
	if err != nil {
		return "", 0, nil, nil, workbenchError(
			http.StatusServiceUnavailable,
			"SESSION_STORE_UNAVAILABLE",
			"Failed to rotate workbench session",
			err,
		)
	}
	return csrfToken, remaining, session, binding, nil
}

func (s *PixLabWorkbenchService) DeleteSession(ctx context.Context, sessionToken string) error {
	if s.redis == nil || strings.TrimSpace(sessionToken) == "" {
		return nil
	}
	if err := s.redis.Del(ctx, sessionRedisKey(sessionToken)).Err(); err != nil {
		return workbenchError(http.StatusServiceUnavailable, "SESSION_STORE_UNAVAILABLE", "Failed to delete workbench session", err)
	}
	return nil
}

func (s *PixLabWorkbenchService) DeleteAuthenticatedSession(
	ctx context.Context,
	sessionToken, csrfToken string,
) error {
	if strings.TrimSpace(sessionToken) == "" {
		return workbenchError(http.StatusUnauthorized, "UNAUTHENTICATED", "Workbench session is missing", nil)
	}
	raw, err := s.redis.Get(ctx, sessionRedisKey(sessionToken)).Bytes()
	if errors.Is(err, redis.Nil) {
		return workbenchError(http.StatusUnauthorized, "UNAUTHENTICATED", "Workbench session expired", nil)
	}
	if err != nil {
		return workbenchError(http.StatusServiceUnavailable, "SESSION_STORE_UNAVAILABLE", "Failed to read workbench session", err)
	}
	var session types.PixLabWorkbenchSession
	if err := json.Unmarshal(raw, &session); err != nil {
		return workbenchError(http.StatusUnauthorized, "UNAUTHENTICATED", "Workbench session is invalid", err)
	}
	if !hmac.Equal([]byte(session.CSRFHash), []byte(sha256Hex(csrfToken))) {
		return workbenchError(http.StatusForbidden, "CSRF_FAILED", "CSRF validation failed", nil)
	}
	return s.DeleteSession(ctx, sessionToken)
}

// RevalidateScope re-validates the stored principal against the host and
// returns the host's current project knowledge scope revision. Streaming
// handlers poll this so a mid-answer scope change (grant revoked, project
// membership changed) cancels generation instead of finishing with sources the
// caller may no longer read (G1 §6.2).
//
// It deliberately calls the principal-validate endpoint directly rather than
// re-running the full Authenticate: the caller needs the returned revision to
// compare with its own snapshot, and a scope revision change is not an
// authentication change.
func (s *PixLabWorkbenchService) RevalidateScope(
	ctx context.Context,
	sessionToken, projectCode string,
) (*types.PixLabPrincipal, error) {
	projectCode, err := normalizeProjectCode(projectCode)
	if err != nil {
		return nil, err
	}
	if err := s.RequireEnabledForProject(projectCode); err != nil {
		return nil, err
	}
	if strings.TrimSpace(sessionToken) == "" {
		return nil, workbenchError(http.StatusUnauthorized, "UNAUTHENTICATED", "Workbench session is missing", nil)
	}
	raw, err := s.redis.Get(ctx, sessionRedisKey(sessionToken)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, workbenchError(http.StatusUnauthorized, "UNAUTHENTICATED", "Workbench session expired", nil)
	}
	if err != nil {
		return nil, workbenchError(http.StatusServiceUnavailable, "SESSION_STORE_UNAVAILABLE", "Failed to read workbench session", err)
	}
	var session types.PixLabWorkbenchSession
	if err := json.Unmarshal(raw, &session); err != nil {
		return nil, workbenchError(http.StatusUnauthorized, "UNAUTHENTICATED", "Workbench session is invalid", err)
	}
	if session.Principal.ProjectCode != projectCode {
		return nil, workbenchError(http.StatusNotFound, "SESSION_SCOPE_MISMATCH", "Workbench resource was not found", nil)
	}
	validated, err := s.principalForProject(projectCode).Validate(ctx, session.Principal)
	if err != nil {
		return nil, err
	}
	if validated.UserID != session.Principal.UserID || validated.ProjectCode != projectCode ||
		validated.PixLabSessionID != session.Principal.PixLabSessionID ||
		validated.PermissionVersion != session.Principal.PermissionVersion ||
		validated.BindingRevision != session.Principal.BindingRevision {
		return nil, workbenchError(http.StatusUnauthorized, "UNAUTHENTICATED", "Host principal changed", nil)
	}
	if !validated.HasCapability(types.PixLabCapabilityRead) {
		return nil, workbenchError(http.StatusForbidden, "PROJECT_FORBIDDEN", "Principal cannot access this project", nil)
	}
	return validated, nil
}

// RememberSessionScopeRevision stores the business scope revision a session's
// current turn is being generated under. Continue-stream reads it back: a
// browser that resumes an interrupted stream after a grant was revoked (so the
// revision changed) must be rejected instead of receiving the remaining answer
// (G1 §6.2 continuation re-authorization).
func (s *PixLabWorkbenchService) RememberSessionScopeRevision(
	ctx context.Context, sessionID string, revision int,
) error {
	if s.redis == nil || strings.TrimSpace(sessionID) == "" || revision <= 0 {
		return nil
	}
	ttl := s.Config().SessionTTL
	if ttl <= 0 {
		ttl = time.Hour
	}
	return s.redis.Set(
		ctx, sessionScopeRevisionKey(sessionID), strconv.Itoa(revision), ttl,
	).Err()
}

// SessionScopeRevision returns the revision stored by RememberSessionScopeRevision.
func (s *PixLabWorkbenchService) SessionScopeRevision(
	ctx context.Context, sessionID string,
) (int, bool) {
	if s.redis == nil || strings.TrimSpace(sessionID) == "" {
		return 0, false
	}
	raw, err := s.redis.Get(ctx, sessionScopeRevisionKey(sessionID)).Result()
	if err != nil {
		return 0, false
	}
	value, convErr := strconv.Atoi(strings.TrimSpace(raw))
	if convErr != nil || value <= 0 {
		return 0, false
	}
	return value, true
}

func (s *PixLabWorkbenchService) resolveBinding(
	ctx context.Context,
	principal types.PixLabPrincipal,
) (*types.PixLabProjectBinding, error) {
	binding, err := s.repository.GetProjectBinding(ctx, principal.ProjectCode)
	if errors.Is(err, repository.ErrPixLabProjectBindingNotFound) {
		return nil, workbenchError(http.StatusConflict, "BINDING_NOT_READY", "Project knowledge workbench is not configured", nil)
	}
	if err != nil {
		return nil, workbenchError(http.StatusInternalServerError, "WEKNORA_ERROR", "Failed to load project binding", err)
	}
	if binding.Status != types.PixLabBindingStatusActive || binding.Revision != principal.BindingRevision {
		return nil, workbenchError(http.StatusConflict, "BINDING_CHANGED", "Project knowledge binding changed", nil)
	}
	if binding.TenantID == 0 || binding.KnowledgeBaseID == "" || binding.AgentID == "" {
		return nil, workbenchError(http.StatusConflict, "BINDING_NOT_READY", "Project knowledge binding is incomplete", nil)
	}
	// The knowledge base itself is validated by scope resolution rather than
	// here: a missing private base is an "unconfigured" project, not an
	// authentication failure (G1 §6.1). Answer requests still reject it.
	ctx = types.WithExecutionTenant(ctx, binding.TenantID)
	return binding, nil
}

func (s *PixLabWorkbenchService) KnowledgeService() interfaces.KnowledgeService {
	return s.knowledge
}

func (s *PixLabWorkbenchService) KnowledgeBaseService() interfaces.KnowledgeBaseService {
	return s.kbService
}

func normalizeProjectCode(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 64 {
		return "", workbenchError(http.StatusBadRequest, "PROJECT_CODE_INVALID", "Project code is invalid", nil)
	}
	for _, current := range value {
		if (current >= 'a' && current <= 'z') || (current >= 'A' && current <= 'Z') ||
			(current >= '0' && current <= '9') || current == '_' || current == '-' || current == '.' {
			continue
		}
		return "", workbenchError(http.StatusBadRequest, "PROJECT_CODE_INVALID", "Project code is invalid", nil)
	}
	return value, nil
}

func randomToken(byteCount int) (string, error) {
	buffer := make([]byte, byteCount)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return hex.EncodeToString(buffer), nil
}

func sha256Hex(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func sessionRedisKey(token string) string {
	return workbenchSessionPrefix + sha256Hex(token)
}

func sessionScopeRevisionKey(sessionID string) string {
	return workbenchSessionPrefix + "scope-revision:" + strings.TrimSpace(sessionID)
}

package handler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// pixLabBackchannelRepoStub returns "not found" for every binding, which lets
// the HMAC tests reach the service layer without a database.
type pixLabBackchannelRepoStub struct{}

func (pixLabBackchannelRepoStub) GetProjectBinding(
	context.Context, string,
) (*types.PixLabProjectBinding, error) {
	return nil, repository.ErrPixLabProjectBindingNotFound
}

func (pixLabBackchannelRepoStub) CreateProjectBinding(context.Context, *types.PixLabProjectBinding) error {
	return nil
}

func (pixLabBackchannelRepoStub) UpdateProjectBindingStatus(context.Context, string, string, int) error {
	return nil
}

func (pixLabBackchannelRepoStub) GetPublicSourceBinding(
	context.Context, string,
) (*types.PixLabPublicSourceBinding, error) {
	return nil, repository.ErrPixLabPublicSourceBindingNotFound
}

func (pixLabBackchannelRepoStub) CreatePublicSourceBinding(
	context.Context, *types.PixLabPublicSourceBinding,
) error {
	return nil
}

func (pixLabBackchannelRepoStub) UpdatePublicSourceBinding(context.Context, *types.PixLabPublicSourceBinding) error {
	return nil
}

type pixLabBackchannelFixture struct {
	handler *PixLabPublicSourceHandler
	redis   *miniredis.Miniredis
	client  *redis.Client
	config  appservice.PixLabPublicSourceConfig
	now     time.Time
}

func newPixLabBackchannelFixture(t *testing.T) *pixLabBackchannelFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	mini := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	config := appservice.PixLabPublicSourceConfig{
		DefaultTenantID: 10000,
		KeyID:           "test-key",
		Secret:          "test-backchannel-secret",
	}
	service := appservice.NewPixLabPublicSourceServiceWithConfig(
		config, pixLabBackchannelRepoStub{}, nil, nil, nil, nil, nil, nil, nil,
	)
	handler := NewPixLabPublicSourceHandler(service, client)
	fixedNow := time.Unix(1_800_000_000, 0).UTC()
	handler.now = func() time.Time { return fixedNow }
	return &pixLabBackchannelFixture{
		handler: handler, redis: mini, client: client, config: config, now: fixedNow,
	}
}

func (f *pixLabBackchannelFixture) router() *gin.Engine {
	router := gin.New()
	backchannel := router.Group(
		"/api/v1/pixlab-workbench/internal", f.handler.RequireBackchannelSignature(),
	)
	backchannel.POST("/project-spaces", f.handler.ProvisionProjectSpace)
	backchannel.POST("/public-sources", f.handler.ProvisionPublicSource)
	backchannel.GET("/public-sources/:source_ref/summary", f.handler.PublicSourceSummary)
	return router
}

func pixLabBackchannelCanonical(method, path, timestamp, nonce string, body []byte) string {
	digest := sha256.Sum256(body)
	return strings.Join([]string{timestamp, nonce, method, path, hex.EncodeToString(digest[:])}, "\n")
}

func pixLabBackchannelSignature(secret, method, path, timestamp, nonce string, body []byte) string {
	signer := hmac.New(sha256.New, []byte(secret))
	_, _ = signer.Write([]byte(pixLabBackchannelCanonical(method, path, timestamp, nonce, body)))
	return hex.EncodeToString(signer.Sum(nil))
}

func (f *pixLabBackchannelFixture) signedRequest(
	method, path string, body []byte, nonce string,
) *http.Request {
	request := httptest.NewRequest(method, path, bytes.NewReader(body))
	timestamp := strconv.FormatInt(f.now.Unix(), 10)
	request.Header.Set(pixLabBackchannelKeyIDHeader, f.config.KeyID)
	request.Header.Set(pixLabBackchannelTimestampHeader, timestamp)
	request.Header.Set(pixLabBackchannelNonceHeader, nonce)
	request.Header.Set(pixLabBackchannelSignatureHeader,
		pixLabBackchannelSignature(f.config.Secret, method, path, timestamp, nonce, body))
	return request
}

func (f *pixLabBackchannelFixture) do(
	t *testing.T, method, path string, body []byte, nonce string,
) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	f.router().ServeHTTP(recorder, f.signedRequest(method, path, body, nonce))
	return recorder
}

func decodePixLabBackchannelError(t *testing.T, recorder *httptest.ResponseRecorder) (string, string) {
	t.Helper()
	var payload struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	body, err := io.ReadAll(recorder.Body)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(body, &payload), "response body: %s", string(body))
	return payload.Code, payload.Error
}

func TestPixLabBackchannelAcceptsValidSignature(t *testing.T) {
	t.Parallel()
	fixture := newPixLabBackchannelFixture(t)
	recorder := fixture.do(t, http.MethodPost, "/api/v1/pixlab-workbench/internal/project-spaces",
		[]byte(`{"project_code":""}`), "nonce-accept-1")

	// The middleware let the request through: the service rejects the empty
	// project_code with its own code (not BACKCHANNEL_AUTH_FAILED).
	require.Equal(t, http.StatusBadRequest, recorder.Code)
	code, _ := decodePixLabBackchannelError(t, recorder)
	require.Equal(t, "INVALID_REQUEST", code)
}

func TestPixLabBackchannelRejectsBadSignature(t *testing.T) {
	t.Parallel()
	fixture := newPixLabBackchannelFixture(t)
	body := []byte(`{"project_code":"PROJECT_A"}`)
	request := httptest.NewRequest(http.MethodPost,
		"/api/v1/pixlab-workbench/internal/project-spaces", bytes.NewReader(body))
	timestamp := strconv.FormatInt(fixture.now.Unix(), 10)
	request.Header.Set(pixLabBackchannelKeyIDHeader, fixture.config.KeyID)
	request.Header.Set(pixLabBackchannelTimestampHeader, timestamp)
	request.Header.Set(pixLabBackchannelNonceHeader, "nonce-bad-signature")
	request.Header.Set(pixLabBackchannelSignatureHeader,
		pixLabBackchannelSignature("wrong-secret", http.MethodPost,
			"/api/v1/pixlab-workbench/internal/project-spaces", timestamp, "nonce-bad-signature", body))

	recorder := httptest.NewRecorder()
	fixture.router().ServeHTTP(recorder, request)
	require.Equal(t, http.StatusUnauthorized, recorder.Code)
	code, _ := decodePixLabBackchannelError(t, recorder)
	require.Equal(t, "BACKCHANNEL_AUTH_FAILED", code)
}

func TestPixLabBackchannelRejectsStaleTimestamp(t *testing.T) {
	t.Parallel()
	fixture := newPixLabBackchannelFixture(t)
	request := fixture.signedRequest(http.MethodPost,
		"/api/v1/pixlab-workbench/internal/project-spaces", []byte(`{}`), "nonce-stale-1")
	stale := strconv.FormatInt(fixture.now.Add(-2*time.Minute).Unix(), 10)
	request.Header.Set(pixLabBackchannelTimestampHeader, stale)
	request.Header.Set(pixLabBackchannelSignatureHeader,
		pixLabBackchannelSignature(fixture.config.Secret, http.MethodPost,
			"/api/v1/pixlab-workbench/internal/project-spaces", stale, "nonce-stale-1", []byte(`{}`)))

	recorder := httptest.NewRecorder()
	fixture.router().ServeHTTP(recorder, request)
	require.Equal(t, http.StatusUnauthorized, recorder.Code)
	code, _ := decodePixLabBackchannelError(t, recorder)
	require.Equal(t, "BACKCHANNEL_AUTH_FAILED", code)
}

func TestPixLabBackchannelRejectsReplayedNonce(t *testing.T) {
	t.Parallel()
	fixture := newPixLabBackchannelFixture(t)
	path := "/api/v1/pixlab-workbench/internal/project-spaces"
	body := []byte(`{}`)

	first := fixture.do(t, http.MethodPost, path, body, "nonce-replay-1")
	require.NotEqual(t, http.StatusUnauthorized, first.Code,
		"the first request must pass signature and replay checks")

	second := fixture.do(t, http.MethodPost, path, body, "nonce-replay-1")
	require.Equal(t, http.StatusUnauthorized, second.Code)
	code, _ := decodePixLabBackchannelError(t, second)
	require.Equal(t, "BACKCHANNEL_AUTH_FAILED", code)
}

func TestPixLabBackchannelRejectsUnknownKeyID(t *testing.T) {
	t.Parallel()
	fixture := newPixLabBackchannelFixture(t)
	request := fixture.signedRequest(http.MethodPost,
		"/api/v1/pixlab-workbench/internal/project-spaces", []byte(`{}`), "nonce-key-1")
	request.Header.Set(pixLabBackchannelKeyIDHeader, "another-key")

	recorder := httptest.NewRecorder()
	fixture.router().ServeHTTP(recorder, request)
	require.Equal(t, http.StatusUnauthorized, recorder.Code)
	code, _ := decodePixLabBackchannelError(t, recorder)
	require.Equal(t, "BACKCHANNEL_AUTH_FAILED", code)
}

func TestPixLabBackchannelAcceptsSignedGETWithEmptyBody(t *testing.T) {
	t.Parallel()
	fixture := newPixLabBackchannelFixture(t)
	recorder := fixture.do(t, http.MethodGet,
		"/api/v1/pixlab-workbench/internal/public-sources/pub_ab12cd34ef56/summary",
		nil, "nonce-get-1")

	// HMAC passed on the empty GET body; the missing binding is a 404 from the
	// service, not an auth failure.
	require.Equal(t, http.StatusNotFound, recorder.Code)
	code, _ := decodePixLabBackchannelError(t, recorder)
	require.Equal(t, "RESOURCE_NOT_FOUND", code)
}

func TestPixLabBackchannelRequiresReplayStore(t *testing.T) {
	t.Parallel()
	fixture := newPixLabBackchannelFixture(t)
	fixture.handler.redis = nil

	recorder := fixture.do(t, http.MethodPost,
		"/api/v1/pixlab-workbench/internal/project-spaces", []byte(`{}`), "nonce-nostore-1")
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
	code, _ := decodePixLabBackchannelError(t, recorder)
	require.Equal(t, "SESSION_STORE_UNAVAILABLE", code)
}

func TestPixLabBackchannelRequiresConfiguration(t *testing.T) {
	t.Parallel()
	fixture := newPixLabBackchannelFixture(t)
	service := appservice.NewPixLabPublicSourceServiceWithConfig(
		appservice.PixLabPublicSourceConfig{DefaultTenantID: 10000},
		pixLabBackchannelRepoStub{}, nil, nil, nil, nil, nil, nil, nil,
	)
	fixture.handler = NewPixLabPublicSourceHandler(service, fixture.client)
	fixture.handler.now = func() time.Time { return fixture.now }

	recorder := fixture.do(t, http.MethodPost,
		"/api/v1/pixlab-workbench/internal/project-spaces", []byte(`{}`), "nonce-noconfig-1")
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
	code, _ := decodePixLabBackchannelError(t, recorder)
	require.Equal(t, "BACKCHANNEL_NOT_CONFIGURED", code)
}

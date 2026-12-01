package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
)

// PixLabPublicSourceService implements the internal provisioning + maintenance
// backchannel described by the G1 contract (§3/§5):
//
//   - POST /internal/project-spaces: idempotently provision one private
//     knowledge base per PixLab project (tenant PIXLAB_DEFAULT_TENANT_ID);
//   - POST /internal/public-sources: idempotently provision one physical
//     knowledge base per PixLab public source, sharing it to the consuming
//     tenant through an organization when the configured public-source tenant
//     differs from the consumer tenant;
//   - document list/upload/replace/status/preview for a public source, run as
//     the fixed service principal "pixlab:public-maintainer" inside the
//     binding's tenant.
//
// It never trusts browser input for physical tenant/KB IDs: those come from the
// persisted bindings or the service configuration.
type PixLabPublicSourceService struct {
	config     PixLabPublicSourceConfig
	repository types.PixLabPublicSourceRepository
	kbService  interfaces.KnowledgeBaseService
	knowledge  interfaces.KnowledgeService
	models     interfaces.ModelService
	tenantRepo interfaces.TenantRepository
	orgRepo    interfaces.OrganizationRepository
	kbShare    interfaces.KBShareService
	documents  *DocumentReplaceService
	now        func() time.Time
}

const (
	// PixLabPublicMaintainerUserID is the fixed service principal that owns
	// public sources. It never impersonates a project member.
	PixLabPublicMaintainerUserID = "pixlab:public-maintainer"
	// PixLabPublicSourceChannel labels documents ingested through the public
	// maintenance API, the same way the workbench labels its uploads.
	PixLabPublicSourceChannel = "pixlab-public-source"
	// PixLabDefaultPublicShareOrgID is the organization ID used when
	// PIXLAB_PUBLIC_SHARE_ORG_ID is unset.
	PixLabDefaultPublicShareOrgID = "pixlab-public-sources"
	// PixLabDefaultTenantID is the private-project knowledge base tenant when
	// PIXLAB_DEFAULT_TENANT_ID is unset.
	PixLabDefaultTenantID = 10000
)

// Private provisioning states for the project binding row. The values match the
// contract; types.PixLabBindingStatusActive (wk-core's type file) is the active
// state.
const (
	pixLabProjectBindingProvisioning = "provisioning"
	pixLabProjectBindingFailed       = "failed"
)

// PixLabPublicSourceError is the error shape the internal handler renders. It
// carries only generic messages: an internal caller must never learn the name of
// a resource that belongs to another tenant.
type PixLabPublicSourceError struct {
	Status  int
	Code    string
	Message string
	Cause   error
}

func (e *PixLabPublicSourceError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: %v", e.Message, e.Cause)
	}
	return e.Message
}

func (e *PixLabPublicSourceError) Unwrap() error { return e.Cause }

func publicSourceError(status int, code, message string, cause error) error {
	return &PixLabPublicSourceError{Status: status, Code: code, Message: message, Cause: cause}
}

// PixLabPublicSourceConfig is the provisioning configuration. The backchannel
// credentials are shared with the workbench service (same PixLab caller).
type PixLabPublicSourceConfig struct {
	// DefaultTenantID is the tenant of every private project knowledge base.
	DefaultTenantID uint64
	// PublicSourceTenantID is the tenant of cross-tenant public knowledge
	// bases; 0 means "use the consuming project's tenant".
	PublicSourceTenantID uint64
	// ShareOrganizationID is the organization used for cross-tenant shares;
	// empty means "pixlab-public-sources".
	ShareOrganizationID string
	// KeyID / Secret authenticate inbound PixLab requests.
	KeyID  string
	Secret string
}

// LoadPixLabPublicSourceConfig reads the fork's provisioning configuration. The
// backchannel key pair is the one the workbench service already loads.
func LoadPixLabPublicSourceConfig() PixLabPublicSourceConfig {
	workbench := LoadPixLabWorkbenchConfig()
	return PixLabPublicSourceConfig{
		DefaultTenantID:      pixLabEnvUint64("PIXLAB_DEFAULT_TENANT_ID", PixLabDefaultTenantID),
		PublicSourceTenantID: pixLabEnvUint64("PIXLAB_PUBLIC_SOURCE_TENANT_ID", 0),
		ShareOrganizationID:  strings.TrimSpace(os.Getenv("PIXLAB_PUBLIC_SHARE_ORG_ID")),
		KeyID:                workbench.KeyID,
		Secret:               workbench.Secret,
	}
}

func pixLabEnvUint64(name string, fallback uint64) uint64 {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	value, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || value == 0 {
		return fallback
	}
	return value
}

// SharedOrganizationID returns the organization used for cross-tenant sharing.
func (c PixLabPublicSourceConfig) SharedOrganizationID() string {
	if value := strings.TrimSpace(c.ShareOrganizationID); value != "" {
		return value
	}
	return PixLabDefaultPublicShareOrgID
}

// Validate checks that inbound requests can be authenticated at all. The bridge
// switch (PIXLAB_BRIDGE_ENABLED) deliberately does not gate this surface: the
// internal API is authenticated by HMAC and is only called server-to-server.
func (c PixLabPublicSourceConfig) Validate() error {
	if strings.TrimSpace(c.KeyID) == "" || c.Secret == "" {
		return publicSourceError(http.StatusServiceUnavailable, "BACKCHANNEL_NOT_CONFIGURED",
			"PixLab backchannel is not configured", nil)
	}
	if c.DefaultTenantID == 0 {
		return publicSourceError(http.StatusServiceUnavailable, "BACKCHANNEL_NOT_CONFIGURED",
			"PIXLAB_DEFAULT_TENANT_ID is invalid", nil)
	}
	return nil
}

// NewPixLabPublicSourceService is the production constructor; container dig
// injects every dependency.
func NewPixLabPublicSourceService(
	repository types.PixLabPublicSourceRepository,
	kbService interfaces.KnowledgeBaseService,
	knowledge interfaces.KnowledgeService,
	models interfaces.ModelService,
	tenantRepo interfaces.TenantRepository,
	orgRepo interfaces.OrganizationRepository,
	kbShare interfaces.KBShareService,
	documents *DocumentReplaceService,
) *PixLabPublicSourceService {
	return NewPixLabPublicSourceServiceWithConfig(
		LoadPixLabPublicSourceConfig(), repository, kbService, knowledge, models, tenantRepo, orgRepo, kbShare, documents,
	)
}

// NewPixLabPublicSourceServiceWithConfig is the test seam: it accepts a fixed
// config and may receive nil optional dependencies.
func NewPixLabPublicSourceServiceWithConfig(
	config PixLabPublicSourceConfig,
	repository types.PixLabPublicSourceRepository,
	kbService interfaces.KnowledgeBaseService,
	knowledge interfaces.KnowledgeService,
	models interfaces.ModelService,
	tenantRepo interfaces.TenantRepository,
	orgRepo interfaces.OrganizationRepository,
	kbShare interfaces.KBShareService,
	documents *DocumentReplaceService,
) *PixLabPublicSourceService {
	return &PixLabPublicSourceService{
		config: config, repository: repository, kbService: kbService, knowledge: knowledge,
		models: models,
		tenantRepo: tenantRepo, orgRepo: orgRepo, kbShare: kbShare, documents: documents,
		now: time.Now,
	}
}

// Config returns the loaded provisioning configuration (the handler reuses it
// for HMAC verification).
func (s *PixLabPublicSourceService) Config() PixLabPublicSourceConfig { return s.config }

// GetBindingBySourceRef returns the persisted binding for a source_ref. It is
// the read seam the scope resolver may use instead of querying the table
// directly.
func (s *PixLabPublicSourceService) GetBindingBySourceRef(
	ctx context.Context, sourceRef string,
) (*types.PixLabPublicSourceBinding, error) {
	return s.repository.GetPublicSourceBinding(ctx, strings.TrimSpace(sourceRef))
}

// GetProjectBindingByCode returns the persisted project binding.
func (s *PixLabPublicSourceService) GetProjectBindingByCode(
	ctx context.Context, projectCode string,
) (*types.PixLabProjectBinding, error) {
	return s.repository.GetProjectBinding(ctx, strings.TrimSpace(projectCode))
}

// ---------------------------------------------------------------------------
// Project space provisioning
// ---------------------------------------------------------------------------

// ProvisionProjectSpace idempotently provisions the private knowledge base for
// one PixLab project. The row is inserted before the knowledge base is created,
// so two concurrent calls converge on the same physical library: the loser
// observes the winner's binding and reuses it. A second knowledge base is never
// created for the same project_code.
func (s *PixLabPublicSourceService) ProvisionProjectSpace(
	ctx context.Context, request types.PixLabProjectSpaceProvisionRequest,
) (*types.PixLabProjectSpaceProvisionResponse, error) {
	projectCode, err := normalizePixLabProvisionProjectCode(request.ProjectCode)
	if err != nil {
		return nil, err
	}
	projectName := strings.TrimSpace(request.ProjectName)
	if projectName == "" {
		projectName = projectCode
	}
	tenantID := s.config.DefaultTenantID
	if tenantID == 0 {
		return nil, publicSourceError(http.StatusServiceUnavailable, "BACKCHANNEL_NOT_CONFIGURED",
			"PixLab default tenant is not configured", nil)
	}

	existing, err := s.repository.GetProjectBinding(ctx, projectCode)
	switch {
	case err == nil && existing != nil:
		return s.reuseProjectBinding(ctx, existing, tenantID, projectName)
	case errors.Is(err, repository.ErrPixLabProjectBindingNotFound):
		// fall through to create
	case err != nil:
		return nil, publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
			"Failed to read the project binding", err)
	}

	binding := &types.PixLabProjectBinding{
		ProjectCode:     projectCode,
		ProjectName:     projectName,
		TenantID:        tenantID,
		KnowledgeBaseID: uuid.NewString(),
		AgentID:         types.BuiltinQuickAnswerID,
		Status:          pixLabProjectBindingProvisioning,
		Revision:        1,
		CreatedAt:       s.now().UTC(),
		UpdatedAt:       s.now().UTC(),
	}
	if err := s.repository.CreateProjectBinding(ctx, binding); err != nil {
		if errors.Is(err, repository.ErrPixLabProjectBindingExists) {
			// Concurrent provisioning won the row; reuse its knowledge base.
			winner, readErr := s.repository.GetProjectBinding(ctx, projectCode)
			if readErr != nil || winner == nil {
				return nil, publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
					"Failed to read the project binding", readErr)
			}
			return s.reuseProjectBinding(ctx, winner, tenantID, projectName)
		}
		return nil, publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
			"Failed to persist the project binding", err)
	}

	if err := s.ensureProjectBindingReady(ctx, binding, projectName); err != nil {
		_ = s.repository.UpdateProjectBindingStatus(ctx, projectCode, pixLabProjectBindingFailed, binding.Revision)
		return nil, err
	}
	return pixLabProjectSpaceProvisionResponse(binding, false), nil
}

func (s *PixLabPublicSourceService) reuseProjectBinding(
	ctx context.Context,
	binding *types.PixLabProjectBinding,
	tenantID uint64,
	projectName string,
) (*types.PixLabProjectSpaceProvisionResponse, error) {
	if binding.TenantID != tenantID {
		return nil, publicSourceError(http.StatusConflict, "PROJECT_IDENTITY_CONFLICT",
			"Project is bound to a different workspace", nil)
	}
	if err := s.ensureProjectBindingReady(ctx, binding, projectName); err != nil {
		return nil, err
	}
	return pixLabProjectSpaceProvisionResponse(binding, true), nil
}

// ensureProjectBindingReady validates the bound tenant/knowledge base and
// repairs a row left behind by a failed first attempt (same physical KB, never a
// second one). An active row whose knowledge base disappeared is reported as an
// error instead of silently re-provisioning.
func (s *PixLabPublicSourceService) ensureProjectBindingReady(
	ctx context.Context,
	binding *types.PixLabProjectBinding,
	projectName string,
) error {
	if s.kbService == nil || s.tenantRepo == nil {
		return publicSourceError(http.StatusServiceUnavailable, "WEKNORA_ERROR",
			"Knowledge base services are unavailable", nil)
	}
	scoped, _, err := s.tenantContext(ctx, binding.TenantID)
	if err != nil {
		return err
	}
	kb, kbErr := s.kbService.GetKnowledgeBaseByID(scoped, binding.KnowledgeBaseID)
	if kbErr == nil && kb != nil {
		if kb.TenantID != binding.TenantID {
			return publicSourceError(http.StatusConflict, "PROJECT_IDENTITY_CONFLICT",
				"Bound knowledge base belongs to another workspace", nil)
		}
		// Repair libraries provisioned before model defaults were applied: a
		// knowledge base without an embedding model cannot index documents.
		s.repairKnowledgeBaseDefaults(ctx, scoped, kb)
		if binding.Status != types.PixLabBindingStatusActive {
			if err := s.repository.UpdateProjectBindingStatus(
				ctx, binding.ProjectCode, types.PixLabBindingStatusActive, binding.Revision,
			); err != nil {
				return publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
					"Failed to activate the project binding", err)
			}
			binding.Status = types.PixLabBindingStatusActive
		}
		return nil
	}
	if binding.Status == types.PixLabBindingStatusActive {
		return publicSourceError(http.StatusConflict, "BINDING_NOT_READY",
			"Bound knowledge base is unavailable", kbErr)
	}
	projectKB := &types.KnowledgeBase{
		ID:          binding.KnowledgeBaseID,
		Name:        pixLabProjectKnowledgeBaseName(projectName),
		Description: "PixLab project knowledge base",
		Type:        types.KnowledgeBaseTypeDocument,
	}
	s.applyKnowledgeBaseDefaults(scoped, projectKB)
	created, createErr := s.kbService.CreateKnowledgeBase(scoped, projectKB)
	if createErr != nil {
		return publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
			"Failed to create the project knowledge base", createErr)
	}
	if created != nil && created.TenantID != 0 && created.TenantID != binding.TenantID {
		return publicSourceError(http.StatusConflict, "PROJECT_IDENTITY_CONFLICT",
			"Created knowledge base landed in another workspace", nil)
	}
	if err := s.repository.UpdateProjectBindingStatus(
		ctx, binding.ProjectCode, types.PixLabBindingStatusActive, binding.Revision,
	); err != nil {
		return publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
			"Failed to activate the project binding", err)
	}
	binding.Status = types.PixLabBindingStatusActive
	return nil
}

func pixLabProjectKnowledgeBaseName(projectName string) string {
	return fmt.Sprintf("%s · 项目知识库", projectName)
}

func pixLabProjectSpaceProvisionResponse(
	binding *types.PixLabProjectBinding, idempotent bool,
) *types.PixLabProjectSpaceProvisionResponse {
	return &types.PixLabProjectSpaceProvisionResponse{
		ProjectCode:     binding.ProjectCode,
		TenantID:        binding.TenantID,
		KnowledgeBaseID: binding.KnowledgeBaseID,
		AgentID:         binding.AgentID,
		BindingRevision: binding.Revision,
		Status:          binding.Status,
		Idempotent:      idempotent,
	}
}

// ---------------------------------------------------------------------------
// Public source provisioning
// ---------------------------------------------------------------------------

// ProvisionPublicSource idempotently provisions the physical knowledge base for
// one PixLab public source. Same-tenant mode (PIXLAB_PUBLIC_SOURCE_TENANT_ID=0 or
// equal to the consumer tenant) needs no organization; cross-tenant mode lazily
// creates the share organization, enrols both tenants, and shares the library
// with viewer permission.
func (s *PixLabPublicSourceService) ProvisionPublicSource(
	ctx context.Context, request types.PixLabPublicSourceProvisionRequest,
) (*types.PixLabPublicSourceProvisionResponse, error) {
	sourceRef, err := normalizePixLabSourceRef(request.SourceRef)
	if err != nil {
		return nil, err
	}
	if request.ConsumerTenantID == 0 {
		return nil, publicSourceError(http.StatusBadRequest, "INVALID_REQUEST",
			"consumer_tenant_id is required", nil)
	}
	host := strings.TrimSpace(request.Host)
	if host == "" {
		host = "pixlab"
	}
	organizationID := strings.TrimSpace(request.OrganizationID)
	label := strings.TrimSpace(request.Label)
	sourceTenantID := s.config.PublicSourceTenantID
	if sourceTenantID == 0 {
		sourceTenantID = request.ConsumerTenantID
	}

	existing, err := s.repository.GetPublicSourceBinding(ctx, sourceRef)
	switch {
	case err == nil && existing != nil:
		return s.reusePublicSourceBinding(ctx, existing, request.ConsumerTenantID, host, organizationID, label)
	case errors.Is(err, repository.ErrPixLabPublicSourceBindingNotFound):
		// fall through to create
	case err != nil:
		return nil, publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
			"Failed to read the public source binding", err)
	}

	binding := &types.PixLabPublicSourceBinding{
		SourceRef:       sourceRef,
		Host:            host,
		OrganizationID:  organizationID,
		Label:           label,
		TenantID:        sourceTenantID,
		KnowledgeBaseID: uuid.NewString(),
		ShareState:      types.PixLabShareStateSameTenant,
		OperationID:     strings.TrimSpace(request.OperationID),
		Status:          types.PixLabPublicSourceStatusProvisioning,
		Revision:        1,
		CreatedAt:       s.now().UTC(),
		UpdatedAt:       s.now().UTC(),
	}
	if sourceTenantID != request.ConsumerTenantID {
		binding.ShareState = types.PixLabShareStateUnshared
	}
	if err := s.repository.CreatePublicSourceBinding(ctx, binding); err != nil {
		if errors.Is(err, repository.ErrPixLabPublicSourceBindingExists) {
			winner, readErr := s.repository.GetPublicSourceBinding(ctx, sourceRef)
			if readErr != nil || winner == nil {
				return nil, publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
					"Failed to read the public source binding", readErr)
			}
			return s.reusePublicSourceBinding(
				ctx, winner, request.ConsumerTenantID, host, organizationID, label,
			)
		}
		return nil, publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
			"Failed to persist the public source binding", err)
	}

	if err := s.ensurePublicSourceReady(ctx, binding, request.ConsumerTenantID, label); err != nil {
		_ = s.repository.UpdatePublicSourceBinding(ctx, binding)
		return nil, err
	}
	return pixLabPublicSourceProvisionResponse(binding, false), nil
}

func (s *PixLabPublicSourceService) reusePublicSourceBinding(
	ctx context.Context,
	binding *types.PixLabPublicSourceBinding,
	consumerTenantID uint64,
	host, organizationID, label string,
) (*types.PixLabPublicSourceProvisionResponse, error) {
	sourceTenantID := s.config.PublicSourceTenantID
	if sourceTenantID == 0 {
		sourceTenantID = consumerTenantID
	}
	if binding.TenantID != sourceTenantID {
		return nil, publicSourceError(http.StatusConflict, "BINDING_NOT_READY",
			"Public source is bound to a different workspace", nil)
	}
	if host != "" {
		binding.Host = host
	}
	if organizationID != "" {
		binding.OrganizationID = organizationID
	}
	if label != "" {
		binding.Label = label
	}
	if err := s.ensurePublicSourceReady(ctx, binding, consumerTenantID, binding.Label); err != nil {
		_ = s.repository.UpdatePublicSourceBinding(ctx, binding)
		return nil, err
	}
	return pixLabPublicSourceProvisionResponse(binding, true), nil
}

// ensurePublicSourceReady validates (and repairs, for a non-active row) the
// physical knowledge base, then applies the share required by the current
// tenant configuration.
func (s *PixLabPublicSourceService) ensurePublicSourceReady(
	ctx context.Context,
	binding *types.PixLabPublicSourceBinding,
	consumerTenantID uint64,
	label string,
) error {
	if s.kbService == nil || s.tenantRepo == nil {
		return publicSourceError(http.StatusServiceUnavailable, "WEKNORA_ERROR",
			"Knowledge base services are unavailable", nil)
	}
	scoped, _, err := s.tenantContext(ctx, binding.TenantID)
	if err != nil {
		return err
	}
	kb, kbErr := s.kbService.GetKnowledgeBaseByID(scoped, binding.KnowledgeBaseID)
	if kbErr == nil && kb != nil && kb.TenantID == binding.TenantID {
		// Repair libraries provisioned before model defaults were applied.
		s.repairKnowledgeBaseDefaults(ctx, scoped, kb)
	} else {
		if binding.Status == types.PixLabPublicSourceStatusActive {
			return publicSourceError(http.StatusConflict, "BINDING_NOT_READY",
				"Bound public knowledge base is unavailable", kbErr)
		}
		kbName := strings.TrimSpace(label)
		if kbName == "" {
			kbName = binding.SourceRef
		}
		publicKB := &types.KnowledgeBase{
			ID:          binding.KnowledgeBaseID,
			Name:        kbName,
			Description: "PixLab public knowledge source",
			Type:        types.KnowledgeBaseTypeDocument,
		}
		s.applyKnowledgeBaseDefaults(scoped, publicKB)
		created, createErr := s.kbService.CreateKnowledgeBase(scoped, publicKB)
		if createErr != nil {
			binding.Status = types.PixLabPublicSourceStatusFailed
			binding.ShareState = types.PixLabShareStateFailed
			return publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
				"Failed to create the public knowledge base", createErr)
		}
		kb = created
	}

	if binding.TenantID == consumerTenantID {
		binding.ShareState = types.PixLabShareStateSameTenant
		binding.ShareOrganizationID = ""
	} else {
		if s.orgRepo == nil || s.kbShare == nil {
			return publicSourceError(http.StatusServiceUnavailable, "WEKNORA_ERROR",
				"Cross-tenant sharing services are unavailable", nil)
		}
		shareOrgID, orgErr := s.ensureShareOrganization(ctx, binding.TenantID, consumerTenantID)
		if orgErr != nil {
			binding.Status = types.PixLabPublicSourceStatusFailed
			binding.ShareState = types.PixLabShareStateFailed
			return publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
				"Failed to prepare the public share organization", orgErr)
		}
		if _, shareErr := s.kbShare.ShareKnowledgeBase(
			scoped, binding.KnowledgeBaseID, shareOrgID, PixLabPublicMaintainerUserID,
			binding.TenantID, types.OrgRoleViewer,
		); shareErr != nil {
			binding.Status = types.PixLabPublicSourceStatusFailed
			binding.ShareState = types.PixLabShareStateFailed
			binding.ShareOrganizationID = shareOrgID
			return publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
				"Failed to share the public knowledge base", shareErr)
		}
		binding.ShareState = types.PixLabShareStateShared
		binding.ShareOrganizationID = shareOrgID
	}
	binding.Status = types.PixLabPublicSourceStatusActive
	if binding.Revision <= 0 {
		binding.Revision = 1
	}
	binding.UpdatedAt = s.now().UTC()
	if err := s.repository.UpdatePublicSourceBinding(ctx, binding); err != nil {
		return publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
			"Failed to activate the public source binding", err)
	}
	return nil
}

// ensureShareOrganization lazily creates the organization used for cross-tenant
// public knowledge sharing and makes sure the source tenant (editor, so it may
// share) and the consumer tenant (viewer) are members. It is idempotent and
// tolerates concurrent creation.
func (s *PixLabPublicSourceService) ensureShareOrganization(
	ctx context.Context, sourceTenantID, consumerTenantID uint64,
) (string, error) {
	orgID := s.config.SharedOrganizationID()
	org, err := s.orgRepo.GetByID(ctx, orgID)
	switch {
	case err == nil && org != nil:
		// reuse
	case errors.Is(err, repository.ErrOrganizationNotFound):
		now := s.now().UTC()
		org = &types.Organization{
			ID:                     orgID,
			Name:                   "PixLab 公共知识源",
			Description:            "PixLab cross-tenant public knowledge sources",
			OwnerID:                PixLabPublicMaintainerUserID,
			OwnerTenantID:          sourceTenantID,
			InviteCode:             pixLabInviteCode(),
			InviteCodeValidityDays: 0,
			MemberLimit:            0,
			CreatedAt:              now,
			UpdatedAt:              now,
		}
		if createErr := s.orgRepo.Create(ctx, org); createErr != nil {
			// Another request may have created it concurrently.
			existing, readErr := s.orgRepo.GetByID(ctx, orgID)
			if readErr != nil || existing == nil {
				return "", createErr
			}
			org = existing
		}
	default:
		return "", err
	}

	if err := s.ensureOrgMember(ctx, orgID, sourceTenantID, types.OrgRoleEditor); err != nil {
		return "", err
	}
	if consumerTenantID != sourceTenantID {
		if err := s.ensureOrgMember(ctx, orgID, consumerTenantID, types.OrgRoleViewer); err != nil {
			return "", err
		}
	}
	return orgID, nil
}

func (s *PixLabPublicSourceService) ensureOrgMember(
	ctx context.Context, orgID string, tenantID uint64, role types.OrgMemberRole,
) error {
	member, err := s.orgRepo.GetTenantMember(ctx, orgID, tenantID)
	switch {
	case err == nil && member != nil:
		if member.Role.HasPermission(role) {
			return nil
		}
		// Promote a lower existing role so the share precondition holds.
		if updateErr := s.orgRepo.UpdateTenantMemberRole(ctx, orgID, tenantID, role); updateErr != nil &&
			!errors.Is(updateErr, repository.ErrOrgMemberNotFound) {
			return updateErr
		}
		return nil
	case errors.Is(err, repository.ErrOrgMemberNotFound):
		now := s.now().UTC()
		row := &types.OrganizationTenantMember{
			ID:                   uuid.NewString(),
			OrganizationID:       orgID,
			TenantID:             tenantID,
			Role:                 role,
			RepresentativeUserID: PixLabPublicMaintainerUserID,
			JoinedAt:             &now,
			CreatedAt:            now,
			UpdatedAt:            now,
		}
		if addErr := s.orgRepo.AddTenantMember(ctx, row, 0); addErr != nil {
			if errors.Is(addErr, repository.ErrOrgMemberAlreadyExists) {
				return nil
			}
			return addErr
		}
		return nil
	default:
		return err
	}
}

func pixLabInviteCode() string {
	return strings.ReplaceAll(uuid.NewString(), "-", "")
}

func pixLabPublicSourceProvisionResponse(
	binding *types.PixLabPublicSourceBinding, idempotent bool,
) *types.PixLabPublicSourceProvisionResponse {
	return &types.PixLabPublicSourceProvisionResponse{
		SourceRef:           binding.SourceRef,
		TenantID:            binding.TenantID,
		KnowledgeBaseID:     binding.KnowledgeBaseID,
		ShareState:          binding.ShareState,
		ShareOrganizationID: binding.ShareOrganizationID,
		Revision:            binding.Revision,
		Idempotent:          idempotent,
	}
}

// ---------------------------------------------------------------------------
// Public-source document maintenance
// ---------------------------------------------------------------------------

// PublicSourceSummary returns the document rollup for a public source.
func (s *PixLabPublicSourceService) PublicSourceSummary(
	ctx context.Context, sourceRef string,
) (*types.PixLabPublicSourceSummaryResponse, error) {
	binding, scoped, err := s.resolveActivePublicSource(ctx, sourceRef)
	if err != nil {
		return nil, err
	}
	if s.knowledge == nil {
		return nil, publicSourceError(http.StatusServiceUnavailable, "WEKNORA_ERROR",
			"Knowledge service is unavailable", nil)
	}
	repo := s.knowledge.GetRepository()
	if repo == nil {
		return nil, publicSourceError(http.StatusServiceUnavailable, "WEKNORA_ERROR",
			"Knowledge repository is unavailable", nil)
	}
	total, err := repo.CountAllKnowledgeByKnowledgeBaseID(scoped, binding.TenantID, binding.KnowledgeBaseID)
	if err != nil {
		return nil, publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
			"Failed to count public documents", err)
	}
	ready, err := repo.CountKnowledgeByStatus(
		scoped, binding.TenantID, binding.KnowledgeBaseID, []string{types.ParseStatusCompleted},
	)
	if err != nil {
		return nil, publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
			"Failed to count ready public documents", err)
	}
	failed, err := repo.CountKnowledgeByStatus(
		scoped, binding.TenantID, binding.KnowledgeBaseID, []string{types.ParseStatusFailed},
	)
	if err != nil {
		return nil, publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
			"Failed to count failed public documents", err)
	}
	return &types.PixLabPublicSourceSummaryResponse{
		SourceRef: binding.SourceRef,
		KBID:      binding.KnowledgeBaseID,
		TenantID:  binding.TenantID,
		Documents: types.PixLabDocumentCounts{Total: total, Ready: ready, Failed: failed},
		Status:    binding.Status,
	}, nil
}

// ListPublicSourceDocuments returns one page of the public source's documents.
func (s *PixLabPublicSourceService) ListPublicSourceDocuments(
	ctx context.Context, sourceRef string, page, size int,
) (*types.PixLabPublicSourceDocumentList, error) {
	binding, scoped, err := s.resolveActivePublicSource(ctx, sourceRef)
	if err != nil {
		return nil, err
	}
	if s.knowledge == nil {
		return nil, publicSourceError(http.StatusServiceUnavailable, "WEKNORA_ERROR",
			"Knowledge service is unavailable", nil)
	}
	if page < 1 {
		page = 1
	}
	if size < 1 {
		size = 20
	}
	if size > 100 {
		size = 100
	}
	result, err := s.knowledge.ListPagedKnowledgeByKnowledgeBaseID(
		scoped, binding.KnowledgeBaseID, &types.Pagination{Page: page, PageSize: size},
		types.KnowledgeListFilter{},
	)
	if err != nil {
		return nil, publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
			"Failed to list public documents", err)
	}
	documents, _ := result.Data.([]*types.Knowledge)
	views := make([]types.PixLabPublicSourceDocument, 0, len(documents))
	for _, document := range documents {
		if document == nil {
			continue
		}
		views = append(views, newPixLabPublicSourceDocumentView(document))
	}
	return &types.PixLabPublicSourceDocumentList{
		Documents: views, Total: result.Total, Page: result.Page, PageSize: result.PageSize,
	}, nil
}

// UploadPublicSourceDocument ingests one file into the public source's physical
// knowledge base and returns the real parse status. Parsing is asynchronous, so
// a 201 means "accepted", not "indexed"; the status endpoint exposes progress.
func (s *PixLabPublicSourceService) UploadPublicSourceDocument(
	ctx context.Context, sourceRef string, file *multipart.FileHeader, customFileName string,
) (*types.PixLabPublicSourceUploadResponse, error) {
	binding, scoped, err := s.resolveActivePublicSource(ctx, sourceRef)
	if err != nil {
		return nil, err
	}
	if s.knowledge == nil || s.kbService == nil {
		return nil, publicSourceError(http.StatusServiceUnavailable, "WEKNORA_ERROR",
			"Knowledge services are unavailable", nil)
	}
	granted, err := s.publicSourceWriteContext(scoped, binding)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(customFileName)
	if name == "" && file != nil {
		name = file.Filename
	}
	if err := validatePixLabPublicSourceFileName(name); err != nil {
		return nil, publicSourceError(http.StatusBadRequest, "INVALID_REQUEST", "File name is invalid", err)
	}
	metadata := map[string]string{
		types.WorkbenchMetadataSource:            "pixlab",
		types.WorkbenchMetadataUploaderUserID:    PixLabPublicMaintainerUserID,
		types.WorkbenchMetadataProjectCode:       "",
		types.LegacyPixLabMetadataUploaderUserID: PixLabPublicMaintainerUserID,
		"pixlab_public_source_ref":               binding.SourceRef,
	}
	document, err := s.knowledge.CreateKnowledgeFromFile(
		granted, binding.KnowledgeBaseID, file, metadata, nil, name, nil,
		PixLabPublicSourceChannel, nil,
	)
	if err != nil {
		return nil, mapPixLabPublicSourceDocumentError(err, "Failed to upload the public document")
	}
	return &types.PixLabPublicSourceUploadResponse{
		DocumentID: document.ID, ParseStatus: document.ParseStatus,
	}, nil
}

// ReplacePublicSourceDocument replaces one public document's source file in
// place through the shared DocumentReplaceService, so parsing, chunk/vector
// cleanup and stale-task invalidation are identical to the workbench path.
func (s *PixLabPublicSourceService) ReplacePublicSourceDocument(
	ctx context.Context,
	sourceRef, documentID string,
	file *multipart.FileHeader,
	customFileName, expectedFileHash string,
) (*types.PixLabPublicSourceReplaceResponse, error) {
	binding, scoped, err := s.resolveActivePublicSource(ctx, sourceRef)
	if err != nil {
		return nil, err
	}
	if s.documents == nil || s.knowledge == nil {
		return nil, publicSourceError(http.StatusServiceUnavailable, "WEKNORA_ERROR",
			"Document replacement is unavailable", nil)
	}
	granted, err := s.publicSourceWriteContext(scoped, binding)
	if err != nil {
		return nil, err
	}
	document, err := s.publicSourceDocument(scoped, binding, documentID)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(customFileName)
	if name == "" {
		name = document.FileName
	}
	if err := validatePixLabPublicSourceFileName(name); err != nil {
		return nil, publicSourceError(http.StatusBadRequest, "INVALID_REQUEST", "File name is invalid", err)
	}
	metadata := map[string]string{
		types.WorkbenchMetadataSource:            "pixlab",
		types.WorkbenchMetadataUploaderUserID:    PixLabPublicMaintainerUserID,
		types.LegacyPixLabMetadataUploaderUserID: PixLabPublicMaintainerUserID,
		types.WorkbenchMetadataFileReplacedAt:    s.now().UTC().Format(time.RFC3339),
		"pixlab_public_source_ref":               binding.SourceRef,
	}
	result, err := s.documents.Replace(granted, DocumentReplaceRequest{
		KnowledgeID:             document.ID,
		File:                    file,
		CustomFileName:          name,
		Metadata:                metadata,
		ExpectedFileHash:        strings.TrimSpace(expectedFileHash),
		TreatUnchangedAsSuccess: true,
		Actor: DocumentReplaceActor{
			Source:          "pixlab",
			HostUserID:      PixLabPublicMaintainerUserID,
			WorkbenchUserID: PixLabPublicMaintainerUserID,
		},
		Origin: "public-source",
	})
	if err != nil {
		return nil, mapPixLabPublicSourceReplaceError(err)
	}
	return &types.PixLabPublicSourceReplaceResponse{
		Changed:          result.Changed,
		PreviousFileHash: result.PreviousFileHash,
		Document:         newPixLabPublicSourceDocumentView(result.Knowledge),
	}, nil
}

// PublicSourceDocumentStatus exposes the real parse state of one public
// document. Version is the stored updated_at in milliseconds so a host can poll
// for changes without WeKnora leaking internal revision columns.
func (s *PixLabPublicSourceService) PublicSourceDocumentStatus(
	ctx context.Context, sourceRef, documentID string,
) (*types.PixLabPublicSourceDocumentStatusResponse, error) {
	binding, scoped, err := s.resolveActivePublicSource(ctx, sourceRef)
	if err != nil {
		return nil, err
	}
	document, err := s.publicSourceDocument(scoped, binding, documentID)
	if err != nil {
		return nil, err
	}
	return &types.PixLabPublicSourceDocumentStatusResponse{
		ParseStatus: document.ParseStatus,
		Version:     document.UpdatedAt.UnixMilli(),
		UpdatedAt:   document.UpdatedAt,
	}, nil
}

// OpenPublicSourceDocument returns the document preview stream and filename. The
// caller streams it to the PixLab proxy; no body bytes are held here.
func (s *PixLabPublicSourceService) OpenPublicSourceDocument(
	ctx context.Context, sourceRef, documentID string,
) (io.ReadCloser, string, error) {
	binding, scoped, err := s.resolveActivePublicSource(ctx, sourceRef)
	if err != nil {
		return nil, "", err
	}
	document, err := s.publicSourceDocument(scoped, binding, documentID)
	if err != nil {
		return nil, "", err
	}
	file, filename, err := s.knowledge.GetKnowledgeFile(scoped, document.ID)
	if err != nil {
		return nil, "", publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
			"Failed to retrieve the document preview", err)
	}
	return file, filename, nil
}

// resolveActivePublicSource resolves a source_ref to its binding and a tenant
// scoped context. Only active bindings are accepted for maintenance.
func (s *PixLabPublicSourceService) resolveActivePublicSource(
	ctx context.Context, sourceRef string,
) (*types.PixLabPublicSourceBinding, context.Context, error) {
	binding, err := s.repository.GetPublicSourceBinding(ctx, strings.TrimSpace(sourceRef))
	if err != nil {
		if errors.Is(err, repository.ErrPixLabPublicSourceBindingNotFound) {
			return nil, ctx, publicSourceError(http.StatusNotFound, "RESOURCE_NOT_FOUND",
				"Public source was not found", nil)
		}
		return nil, ctx, publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR",
			"Failed to read the public source binding", err)
	}
	if binding.Status != types.PixLabPublicSourceStatusActive {
		return nil, ctx, publicSourceError(http.StatusConflict, "SOURCE_NOT_AVAILABLE",
			"Public source is not available", nil)
	}
	scoped, _, err := s.tenantContext(ctx, binding.TenantID)
	if err != nil {
		return nil, ctx, err
	}
	return binding, scoped, nil
}

// publicSourceWriteContext adds the one-KB ingest grant the knowledge service
// requires for uploads/replacements (the internal surface never passes through
// the ordinary HTTP KB middleware).
func (s *PixLabPublicSourceService) publicSourceWriteContext(
	scoped context.Context, binding *types.PixLabPublicSourceBinding,
) (context.Context, error) {
	kb, err := s.kbService.GetKnowledgeBaseByID(scoped, binding.KnowledgeBaseID)
	if err != nil || kb == nil || kb.TenantID != binding.TenantID {
		return scoped, publicSourceError(http.StatusConflict, "BINDING_NOT_READY",
			"Bound public knowledge base is unavailable", err)
	}
	granted, grantErr := access.WithKBIngestGrant(scoped, kb, binding.TenantID)
	if grantErr != nil {
		return scoped, publicSourceError(http.StatusForbidden, "RESOURCE_NOT_FOUND",
			"Public source is not writable", grantErr)
	}
	return granted, nil
}

func (s *PixLabPublicSourceService) publicSourceDocument(
	scoped context.Context, binding *types.PixLabPublicSourceBinding, documentID string,
) (*types.Knowledge, error) {
	documentID = strings.TrimSpace(documentID)
	if documentID == "" {
		return nil, publicSourceError(http.StatusBadRequest, "INVALID_REQUEST", "document id is required", nil)
	}
	if s.knowledge == nil {
		return nil, publicSourceError(http.StatusServiceUnavailable, "WEKNORA_ERROR",
			"Knowledge service is unavailable", nil)
	}
	document, err := s.knowledge.GetKnowledgeByID(scoped, documentID)
	if err != nil || document == nil || document.KnowledgeBaseID != binding.KnowledgeBaseID {
		return nil, publicSourceError(http.StatusNotFound, "RESOURCE_NOT_FOUND",
			"Document was not found", err)
	}
	return document, nil
}

// tenantContext builds the execution context for a tenant and pins the service
// principal as an admin caller, which is what the knowledge services expect.
func (s *PixLabPublicSourceService) tenantContext(	ctx context.Context, tenantID uint64,
) (context.Context, *types.Tenant, error) {
	if tenantID == 0 {
		return ctx, nil, publicSourceError(http.StatusServiceUnavailable, "WEKNORA_ERROR",
			"Workspace is not configured", nil)
	}
	if s.tenantRepo == nil {
		return ctx, nil, publicSourceError(http.StatusServiceUnavailable, "WEKNORA_ERROR",
			"Tenant repository is unavailable", nil)
	}
	tenant, err := s.ensureTenant(ctx, tenantID)
	if err != nil {
		return ctx, nil, publicSourceError(http.StatusServiceUnavailable, "WEKNORA_ERROR",
			"Workspace is unavailable", err)
	}
	maintainer := PixLabPublicMaintainerUserID
	scoped := types.WithCaller(ctx, types.Caller{
		TenantID: tenantID, UserID: maintainer, Role: types.TenantRoleAdmin,
	})
	scoped = types.WithExecutionTenant(scoped, tenantID)
	scoped = context.WithValue(scoped, types.TenantInfoContextKey, tenant)
	scoped = context.WithValue(scoped, types.UserIDContextKey, maintainer)
	scoped = context.WithValue(scoped, types.TenantRoleContextKey, types.TenantRoleAdmin)
	return scoped, tenant, nil
}

// Defaults used when a provisioned knowledge base is created outside the
// ordinary native creation flow. Those defaults are what makes vector indexing
// possible at all: without an embedding model the document pipeline fails with
// "model ID cannot be empty" and every uploaded document stays failed.
const (
	pixLabDefaultChunkSize    = 512
	pixLabDefaultChunkOverlap = 50
)

// applyKnowledgeBaseDefaults fills the deployment default embedding and summary
// models plus the native chunking defaults on an in-memory KB before creation.
// The native HTTP creation flow receives these from the model/settings APIs; the
// server-to-server provisioning path must resolve them itself.
func (s *PixLabPublicSourceService) applyKnowledgeBaseDefaults(
	ctx context.Context, kb *types.KnowledgeBase,
) {
	if kb == nil {
		return
	}
	if kb.ChunkingConfig.ChunkSize <= 0 {
		kb.ChunkingConfig.ChunkSize = pixLabDefaultChunkSize
	}
	if kb.ChunkingConfig.ChunkOverlap < 0 {
		kb.ChunkingConfig.ChunkOverlap = 0
	}
	if kb.ChunkingConfig.ChunkOverlap == 0 {
		kb.ChunkingConfig.ChunkOverlap = pixLabDefaultChunkOverlap
	}
	if kb.EmbeddingModelID != "" && kb.SummaryModelID != "" {
		return
	}
	if s.models == nil {
		return
	}
	models, err := s.models.ListModels(ctx)
	if err != nil {
		logger.Warnf(ctx, "PixLab provisioning: list models for knowledge base defaults failed: %v", err)
		return
	}
	if kb.EmbeddingModelID == "" {
		if model := types.PickDefaultModel(models, types.ModelTypeEmbedding); model != nil {
			kb.EmbeddingModelID = model.ID
		}
	}
	if kb.SummaryModelID == "" {
		if model := types.PickDefaultModel(models, types.ModelTypeKnowledgeQA); model != nil {
			kb.SummaryModelID = model.ID
		}
	}
}

// repairKnowledgeBaseDefaults backfills model/chunking defaults on a binding's
// already-created knowledge base. Provisioning and retries are idempotent, so a
// library created by an older build (empty embedding model) is repaired in place
// instead of being recreated.
func (s *PixLabPublicSourceService) repairKnowledgeBaseDefaults(
	ctx, scoped context.Context, kb *types.KnowledgeBase,
) {
	if kb == nil || s.kbService == nil {
		return
	}
	patched := *kb
	s.applyKnowledgeBaseDefaults(scoped, &patched)
	if patched.EmbeddingModelID == kb.EmbeddingModelID &&
		patched.SummaryModelID == kb.SummaryModelID &&
		patched.ChunkingConfig.ChunkSize == kb.ChunkingConfig.ChunkSize {
		return
	}
	config := &types.KnowledgeBaseConfig{ChunkingConfig: patched.ChunkingConfig}
	if patched.EmbeddingModelID != kb.EmbeddingModelID {
		value := patched.EmbeddingModelID
		config.EmbeddingModelID = &value
	}
	if patched.SummaryModelID != kb.SummaryModelID {
		value := patched.SummaryModelID
		config.SummaryModelID = &value
	}
	if _, err := s.kbService.UpdateKnowledgeBase(
		scoped, kb.ID, kb.Name, kb.Description, config, nil,
	); err != nil {
		logger.Warnf(scoped,
			"PixLab provisioning: cannot repair defaults on knowledge base %s: %v", kb.ID, err)
	}
}

// ensureTenant loads a workspace, creating it when the deployment points the
// public-source tenant at an ID that does not exist yet. This keeps a fresh
// cross-tenant demo environment provisioning-capable; the tenant row is an
// ordinary workspace with no models, so knowledge bases fall back to the
// deployment-wide storage/retrieval defaults.
func (s *PixLabPublicSourceService) ensureTenant(
	ctx context.Context, tenantID uint64,
) (*types.Tenant, error) {
	tenant, err := s.tenantRepo.GetTenantByID(ctx, tenantID)
	if err == nil && tenant != nil {
		return tenant, nil
	}
	if err != nil && !errors.Is(err, repository.ErrTenantNotFound) {
		return nil, err
	}
	created := &types.Tenant{
		ID:       tenantID,
		Name:     fmt.Sprintf("PixLab Workspace %d", tenantID),
		Business: "pixlab-knowledge-spaces",
		Status:   "active",
	}
	created.CreatedAt = s.now().UTC()
	created.UpdatedAt = created.CreatedAt
	if createErr := s.tenantRepo.CreateTenant(ctx, created); createErr != nil {
		// A concurrent request may have created it first.
		if existing, readErr := s.tenantRepo.GetTenantByID(ctx, tenantID); readErr == nil && existing != nil {
			return existing, nil
		}
		return nil, createErr
	}
	return created, nil
}

// ---------------------------------------------------------------------------
// Validation and view helpers
// ---------------------------------------------------------------------------

func normalizePixLabProvisionProjectCode(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 64 {
		return "", publicSourceError(http.StatusBadRequest, "INVALID_REQUEST", "project_code is invalid", nil)
	}
	for _, current := range value {
		if (current >= 'a' && current <= 'z') || (current >= 'A' && current <= 'Z') ||
			(current >= '0' && current <= '9') || current == '_' || current == '-' || current == '.' {
			continue
		}
		return "", publicSourceError(http.StatusBadRequest, "INVALID_REQUEST", "project_code is invalid", nil)
	}
	return value, nil
}

// normalizePixLabSourceRef accepts the contract form `pub_<12 hex>` and the
// broader form PixLab may hand out in dev fixtures; only length, emptiness and
// unsafe characters are rejected because PixLab is the authority for the ref.
func normalizePixLabSourceRef(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 64 {
		return "", publicSourceError(http.StatusBadRequest, "INVALID_REQUEST", "source_ref is invalid", nil)
	}
	for _, current := range value {
		if (current >= 'a' && current <= 'z') || (current >= 'A' && current <= 'Z') ||
			(current >= '0' && current <= '9') || current == '_' || current == '-' || current == '.' {
			continue
		}
		return "", publicSourceError(http.StatusBadRequest, "INVALID_REQUEST", "source_ref is invalid", nil)
	}
	return value, nil
}

// validatePixLabPublicSourceFileName rejects absolute paths and traversal while
// allowing the relative folder structure the workbench supports.
func validatePixLabPublicSourceFileName(value string) error {
	if value == "" || strings.ContainsRune(value, '\x00') {
		return errors.New("empty or invalid filename")
	}
	normalized := strings.ReplaceAll(value, "\\", "/")
	if strings.HasPrefix(normalized, "/") || strings.Contains(normalized, ":/") {
		return errors.New("absolute path is not allowed")
	}
	for _, segment := range strings.Split(normalized, "/") {
		if strings.TrimSpace(segment) == "" || segment == "." || segment == ".." {
			return errors.New("empty or traversal path segment")
		}
	}
	return nil
}

func newPixLabPublicSourceDocumentView(document *types.Knowledge) types.PixLabPublicSourceDocument {
	if document == nil {
		return types.PixLabPublicSourceDocument{}
	}
	return types.PixLabPublicSourceDocument{
		DocumentID:  document.ID,
		Title:       document.Title,
		FileName:    document.FileName,
		FileType:    document.FileType,
		FileSize:    document.FileSize,
		ParseStatus: document.ParseStatus,
		UpdatedAt:   document.UpdatedAt,
	}
}

func mapPixLabPublicSourceDocumentError(err error, message string) error {
	if err == nil {
		return nil
	}
	var duplicate *types.DuplicateKnowledgeError
	if errors.As(err, &duplicate) {
		return publicSourceError(http.StatusConflict, "DUPLICATE_FILE",
			"A document with the same content already exists", err)
	}
	if errors.Is(err, ErrInvalidFileType) {
		return publicSourceError(http.StatusBadRequest, "INVALID_REQUEST", "File type is not supported", err)
	}
	return publicSourceError(http.StatusInternalServerError, "WEKNORA_ERROR", message, err)
}

func mapPixLabPublicSourceReplaceError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, ErrDocumentReplaceInProgress):
		return publicSourceError(http.StatusConflict, "UPDATE_IN_PROGRESS",
			"This document is already being updated", err)
	case errors.Is(err, ErrDocumentReplacePrecondition):
		return publicSourceError(http.StatusConflict, "UPDATE_CONFLICT",
			"This document changed after it was read; refresh and retry", err)
	}
	return mapPixLabPublicSourceDocumentError(err, "Failed to replace the public document")
}


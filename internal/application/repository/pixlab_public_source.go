package repository

import (
	"context"
	"errors"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// Sentinel errors for the internal provisioning backchannel. They are
// translated into HTTP responses by PixLabPublicSourceService; callers compare
// with errors.Is.
//
// ErrPixLabProjectBindingNotFound and ErrPixLabPublicSourceBindingNotFound are
// declared next to the workbench read repository (they are shared by both read
// paths); only the write-race sentinels live here.
var (
	// ErrPixLabPublicSourceBindingExists is returned when two provisioning
	// attempts race for the same source_ref; the loser must re-read and reuse
	// the winner's physical knowledge base.
	ErrPixLabPublicSourceBindingExists = errors.New("pixlab public source binding already exists")
	// ErrPixLabProjectBindingExists is the same race for a project_code.
	ErrPixLabProjectBindingExists = errors.New("pixlab project binding already exists")
)

// PixLabPublicSourceRepository persists the two fork-owned mappings used by the
// internal backchannel:
//
//   - pixlab_project_bindings: project code -> private knowledge base + agent
//     (written here because the workbench repository only reads it and is owned
//     by the scope/union work stream);
//   - pixlab_public_source_bindings: source_ref -> physical public knowledge
//     base + organization share state (G1 §3).
//
// Both bindings are written before the physical knowledge base is created so a
// concurrent retry converges on one knowledge base instead of creating a
// second one.
type PixLabPublicSourceRepository struct {
	db *gorm.DB
}

// NewPixLabPublicSourceRepository builds the provisioning repository. It is
// bound to types.PixLabPublicSourceRepository so the service can be unit tested
// with a fake.
func NewPixLabPublicSourceRepository(db *gorm.DB) types.PixLabPublicSourceRepository {
	return &PixLabPublicSourceRepository{db: db}
}

// GetProjectBinding returns the project binding for projectCode.
func (r *PixLabPublicSourceRepository) GetProjectBinding(
	ctx context.Context, projectCode string,
) (*types.PixLabProjectBinding, error) {
	var binding types.PixLabProjectBinding
	if err := r.db.WithContext(ctx).
		Where("project_code = ?", projectCode).
		First(&binding).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrPixLabProjectBindingNotFound
		}
		return nil, err
	}
	return &binding, nil
}

// CreateProjectBinding inserts one project binding. A duplicate project_code
// returns ErrPixLabProjectBindingExists so the service can re-read the winner.
func (r *PixLabPublicSourceRepository) CreateProjectBinding(
	ctx context.Context, binding *types.PixLabProjectBinding,
) error {
	if binding == nil {
		return errors.New("project binding is required")
	}
	if err := r.db.WithContext(ctx).Create(binding).Error; err != nil {
		if isPixLabDuplicateError(err) {
			return ErrPixLabProjectBindingExists
		}
		return err
	}
	return nil
}

// UpdateProjectBindingStatus sets the provisioning state and revision of an
// existing project binding without touching the physical IDs.
func (r *PixLabPublicSourceRepository) UpdateProjectBindingStatus(
	ctx context.Context, projectCode, status string, revision int,
) error {
	if revision <= 0 {
		revision = 1
	}
	result := r.db.WithContext(ctx).
		Model(&types.PixLabProjectBinding{}).
		Where("project_code = ?", projectCode).
		Updates(map[string]any{
			"status":     status,
			"revision":   revision,
			"updated_at": gorm.Expr("CURRENT_TIMESTAMP"),
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrPixLabProjectBindingNotFound
	}
	return nil
}

// GetPublicSourceBinding returns the binding for sourceRef.
func (r *PixLabPublicSourceRepository) GetPublicSourceBinding(
	ctx context.Context, sourceRef string,
) (*types.PixLabPublicSourceBinding, error) {
	var binding types.PixLabPublicSourceBinding
	if err := r.db.WithContext(ctx).
		Where("source_ref = ?", sourceRef).
		First(&binding).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrPixLabPublicSourceBindingNotFound
		}
		return nil, err
	}
	return &binding, nil
}

// CreatePublicSourceBinding inserts one public-source binding. A duplicate
// source_ref (or knowledge_base_id) returns ErrPixLabPublicSourceBindingExists
// so the service can re-read the winner.
func (r *PixLabPublicSourceRepository) CreatePublicSourceBinding(
	ctx context.Context, binding *types.PixLabPublicSourceBinding,
) error {
	if binding == nil {
		return errors.New("public source binding is required")
	}
	if err := r.db.WithContext(ctx).Create(binding).Error; err != nil {
		if isPixLabDuplicateError(err) {
			return ErrPixLabPublicSourceBindingExists
		}
		return err
	}
	return nil
}

// UpdatePublicSourceBinding persists the mutable binding columns (share state,
// status, revision, label). The physical tenant/KB identity is immutable once
// inserted.
func (r *PixLabPublicSourceRepository) UpdatePublicSourceBinding(
	ctx context.Context, binding *types.PixLabPublicSourceBinding,
) error {
	if binding == nil {
		return errors.New("public source binding is required")
	}
	revision := binding.Revision
	if revision <= 0 {
		revision = 1
	}
	result := r.db.WithContext(ctx).
		Model(&types.PixLabPublicSourceBinding{}).
		Where("source_ref = ?", binding.SourceRef).
		Updates(map[string]any{
			"label":                 binding.Label,
			"host":                  binding.Host,
			"organization_id":       binding.OrganizationID,
			"share_state":           binding.ShareState,
			"share_organization_id": binding.ShareOrganizationID,
			"operation_id":          binding.OperationID,
			"status":                binding.Status,
			"revision":              revision,
			"updated_at":            gorm.Expr("CURRENT_TIMESTAMP"),
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrPixLabPublicSourceBindingNotFound
	}
	binding.Revision = revision
	return nil
}

// isPixLabDuplicateError recognises a unique-constraint violation across the
// dialects the fork runs on (PostgreSQL "duplicate key", SQLite "UNIQUE
// constraint failed", MySQL "Duplicate entry"). gorm.ErrDuplicatedKey covers
// deployments with TranslateError enabled; the string fallback covers the rest.
func isPixLabDuplicateError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return true
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "duplicate") || strings.Contains(message, "unique constraint")
}

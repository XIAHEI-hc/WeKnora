package repository

import (
	"context"
	"errors"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	// ErrPixLabProjectBindingNotFound means the project has no workbench
	// binding row yet.
	ErrPixLabProjectBindingNotFound = errors.New("pixlab project binding not found")
	// ErrPixLabPublicSourceBindingNotFound means a granted source_ref does not
	// map to a physical knowledge base (mapping_missing).
	ErrPixLabPublicSourceBindingNotFound = errors.New("pixlab public source binding not found")
	// ErrAnswerSourceLineageNotFound means an assistant message predates the
	// lineage feature (or was persisted without it), so history
	// reauthorization must be conservative.
	ErrAnswerSourceLineageNotFound = errors.New("answer source lineage not found")
)

type pixLabWorkbenchRepository struct {
	db *gorm.DB
}

func NewPixLabWorkbenchRepository(db *gorm.DB) interfaces.PixLabWorkbenchRepository {
	return &pixLabWorkbenchRepository{db: db}
}

func (r *pixLabWorkbenchRepository) GetProjectBinding(
	ctx context.Context,
	projectCode string,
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

func (r *pixLabWorkbenchRepository) GetPublicSourceBinding(
	ctx context.Context,
	sourceRef string,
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

func (r *pixLabWorkbenchRepository) UpsertAnswerSourceLineage(
	ctx context.Context,
	lineage *types.AnswerSourceLineage,
) error {
	if lineage == nil || lineage.MessageID == "" {
		return errors.New("answer source lineage requires a message id")
	}
	return r.db.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "message_id"}},
			DoUpdates: clause.AssignmentColumns([]string{
				"host", "organization_id", "project_code", "tenant_id", "session_id",
				"user_id", "scope_revision", "source_kinds", "public_source_refs_json",
				"dependencies_json", "failed_sources_json",
			}),
		}).
		Create(lineage).Error
}

func (r *pixLabWorkbenchRepository) GetAnswerSourceLineageByMessageID(
	ctx context.Context,
	messageID string,
) (*types.AnswerSourceLineage, error) {
	var lineage types.AnswerSourceLineage
	if err := r.db.WithContext(ctx).
		Where("message_id = ?", messageID).
		First(&lineage).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrAnswerSourceLineageNotFound
		}
		return nil, err
	}
	return &lineage, nil
}

func (r *pixLabWorkbenchRepository) ListAnswerSourceLineageBySessionIDs(
	ctx context.Context,
	sessionIDs []string,
) ([]*types.AnswerSourceLineage, error) {
	if len(sessionIDs) == 0 {
		return nil, nil
	}
	var rows []*types.AnswerSourceLineage
	if err := r.db.WithContext(ctx).
		Where("session_id IN ?", sessionIDs).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

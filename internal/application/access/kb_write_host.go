package access

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// WithKBIngestGrant authorizes exactly one knowledge base for a request whose
// write permission the caller has already resolved.
//
// It exists for the host-bridge workbench: the browser never reaches the
// ordinary /api/v1/* middleware that normally attaches a KB grant, yet the
// project binding and the host-granted upload capability have already
// established that this caller may ingest into this one knowledge base. The
// service layer (loadKnowledgeWrite / requireKBWrite) still demands an explicit
// grant, so without this step every in-place update and reparse from the
// workbench would be rejected as "no permission to modify this knowledge base".
//
// The grant is deliberately narrow:
//   - exactly one KB, with the tenant the caller was already bound to;
//   - Editor on that KB only (never Admin, never another KB);
//   - the caller must be a Contributor+ of that tenant, so a read-only principal
//     cannot mint a write grant;
//   - existing grants are preserved, so a caller that already holds one is not
//     widened beyond its own scope.
//
// Unlike WithKBTaskWrite this is for an incoming request: the caller is the
// request's caller and must already be authorized. It grants no tenant-wide
// powers and cannot be produced from an unbounded KB id.
func WithKBIngestGrant(
	ctx context.Context,
	kb *types.KnowledgeBase,
	expectedTenant uint64,
) (context.Context, error) {
	if kb == nil || kb.ID == "" || expectedTenant == 0 || kb.TenantID != expectedTenant {
		return ctx, ErrForbidden
	}
	caller := types.CallerFromContext(ctx)
	if caller.TenantID != expectedTenant || caller.UserID == "" {
		return ctx, ErrForbidden
	}
	if !caller.Role.HasPermission(types.TenantRoleContributor) {
		return ctx, ErrForbidden
	}
	// A scoped API key is not the principal of a host-bridge request; refuse
	// rather than mixing the two authorization models.
	if _, ok := types.TenantAPIKeyScopeFromContext(ctx); ok {
		return ctx, ErrForbidden
	}
	grant := kbGrant{
		caller:     caller,
		kbID:       kb.ID,
		tenantID:   expectedTenant,
		permission: types.OrgRoleEditor,
	}
	existing, _ := ctx.Value(types.KBGrantsContextKey).([]kbGrant)
	grants := make([]kbGrant, 0, len(existing)+1)
	for _, current := range existing {
		if current.caller == caller && current.kbID == kb.ID && current.tenantID == expectedTenant {
			// Re-grant: keep exactly one entry for this (caller, KB).
			continue
		}
		grants = append(grants, current)
	}
	grants = append(grants, grant)
	return context.WithValue(ctx, types.KBGrantsContextKey, grants), nil
}

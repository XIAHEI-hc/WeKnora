package access

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func workbenchCallerContext(role types.TenantRole) context.Context {
	return types.WithCaller(context.Background(), types.Caller{
		TenantID: 10000, UserID: "pixlab:user-a", Role: role,
	})
}

func TestWithKBIngestGrantAuthorizesOnlyTheNamedKnowledgeBase(t *testing.T) {
	kb := &types.KnowledgeBase{ID: "kb-p", TenantID: 10000}
	ctx, err := WithKBIngestGrant(workbenchCallerContext(types.TenantRoleContributor), kb, 10000)
	require.NoError(t, err)

	require.NoError(t, RequireKBWrite(ctx, kb), "the bound knowledge base becomes writable")
	require.ErrorIs(t,
		RequireKBWrite(ctx, &types.KnowledgeBase{ID: "kb-q", TenantID: 10000}),
		ErrForbidden,
		"the grant must not leak to another knowledge base of the same tenant")
	require.ErrorIs(t,
		RequireKBWrite(ctx, &types.KnowledgeBase{ID: "kb-p", TenantID: 20000}),
		ErrForbidden,
		"the grant must not cross tenants")
}

func TestWithKBIngestGrantRefusesCallersThatMayNotWrite(t *testing.T) {
	kb := &types.KnowledgeBase{ID: "kb-p", TenantID: 10000}

	viewer := workbenchCallerContext(types.TenantRoleViewer)
	_, err := WithKBIngestGrant(viewer, kb, 10000)
	require.ErrorIs(t, err, ErrForbidden, "a read-only principal cannot mint a write grant")

	anonymous := types.WithCaller(context.Background(), types.Caller{
		TenantID: 10000, Role: types.TenantRoleContributor,
	})
	_, err = WithKBIngestGrant(anonymous, kb, 10000)
	require.ErrorIs(t, err, ErrForbidden, "a caller without a user id has no workbench identity")

	otherTenant := workbenchCallerContext(types.TenantRoleContributor)
	_, err = WithKBIngestGrant(otherTenant, &types.KnowledgeBase{ID: "kb-p", TenantID: 20000}, 10000)
	require.ErrorIs(t, err, ErrForbidden, "the expected tenant must match the knowledge base")

	_, err = WithKBIngestGrant(workbenchCallerContext(types.TenantRoleAdmin), nil, 10000)
	require.ErrorIs(t, err, ErrForbidden, "a nil knowledge base cannot be granted")
}

func TestWithKBIngestGrantIsIdempotent(t *testing.T) {
	kb := &types.KnowledgeBase{ID: "kb-p", TenantID: 10000}
	ctx, err := WithKBIngestGrant(workbenchCallerContext(types.TenantRoleContributor), kb, 10000)
	require.NoError(t, err)
	ctx, err = WithKBIngestGrant(ctx, kb, 10000)
	require.NoError(t, err)
	require.NoError(t, RequireKBWrite(ctx, kb))
}

func TestWithKBIngestGrantRefusesScopedAPIKeys(t *testing.T) {
	kb := &types.KnowledgeBase{ID: "kb-p", TenantID: 10000}
	ctx := types.WithCaller(context.Background(), types.Caller{
		TenantID: 10000, UserID: "keyed", Role: types.TenantRoleAdmin,
	})
	ctx = types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{KeyID: 7, Name: "scoped"})
	_, err := WithKBIngestGrant(ctx, kb, 10000)
	require.ErrorIs(t, err, ErrForbidden,
		"host-bridge principals and scoped API keys use different authorization models")
}

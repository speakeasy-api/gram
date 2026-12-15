package activities

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/k8s"
)

func TestWithoutOwnershipConflicts(t *testing.T) {
	t.Parallel()

	errPending := errors.New("ingress legacy is terminating; cleanup is pending")
	conflict := fmt.Errorf("verify ingress primary ownership: %w", k8s.ErrResourceOwnershipConflict)

	tests := []struct {
		name    string
		err     error
		wantNil bool
	}{
		{name: "nil", err: nil, wantNil: true},
		{name: "wrapped conflict", err: conflict, wantNil: true},
		{name: "joined conflicts", err: errors.Join(conflict, fmt.Errorf("root: %w", k8s.ErrResourceOwnershipConflict)), wantNil: true},
		{name: "conflict joined with pending cleanup", err: errors.Join(conflict, errPending), wantNil: false},
		{name: "wrapped join of conflict and pending cleanup", err: fmt.Errorf("delete: %w", errors.Join(conflict, errPending)), wantNil: false},
		{name: "pending cleanup only", err: errPending, wantNil: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := withoutOwnershipConflicts(tt.err)
			if tt.wantNil {
				require.NoError(t, got)
				return
			}
			require.ErrorIs(t, got, errPending)
			require.NotErrorIs(t, got, k8s.ErrResourceOwnershipConflict)
		})
	}
}

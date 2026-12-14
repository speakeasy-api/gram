package plugins

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/plugins/configwrite"
)

func (s *Service) requirePluginConfigWrite(ctx context.Context, tx pgx.Tx, ac *contextvalues.AuthContext) error {
	if err := configwrite.Require(ctx, tx, ac.ActiveOrganizationID, *ac.ProjectID); err != nil {
		return fmt.Errorf("authorize plugin configuration change: %w", err)
	}
	return nil
}

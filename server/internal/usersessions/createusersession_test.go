package usersessions_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	issuersgen "github.com/speakeasy-api/gram/server/gen/user_session_issuers"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

func TestCreateUserSessionSerializesWithClientRevocation(t *testing.T) {
	t.Parallel()
	for _, issuanceFirst := range []bool{true, false} {
		name := "revocation first"
		if issuanceFirst {
			name = "issuance first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			issuer, err := ti.service.CreateUserSessionIssuer(ctx, &issuersgen.CreateUserSessionIssuerPayload{
				Slug: "client-revocation-order", AuthnChallengeMode: "chain", SessionDurationHours: 24,
			})
			require.NoError(t, err)
			issuerID := uuid.MustParse(issuer.ID)
			client, err := seedUserSessionClient(t, ctx, ti.conn, issuerID, "client-revocation-order")
			require.NoError(t, err)
			auth, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			revoke := repo.RevokeUserSessionClientParams{
				ID: client.ID, ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID,
			}
			clientID := uuid.NullUUID{UUID: client.ID, Valid: true}
			params := clientSessionParams(issuerID, clientID)
			holder := testenv.BeginTx(t, ctx, ti.conn)
			holderRepo := repo.New(holder)
			// Run each waiting transaction on its own connection and report back
			// only after pgx has committed or rolled it back.
			done := make(chan error, 1)

			if issuanceFirst {
				session, err := holderRepo.CreateUserSession(ctx, params)
				require.NoError(t, err)
				var deleted []repo.UserSession
				go func() {
					done <- pgx.BeginFunc(ctx, ti.conn, func(tx pgx.Tx) error {
						q := repo.New(tx)
						if _, err := q.RevokeUserSessionClient(ctx, revoke); err != nil {
							return fmt.Errorf("revoke fixture client: %w", err)
						}
						var err error
						deleted, err = q.SoftDeleteUserSessionsByClientID(ctx, clientID)
						if err != nil {
							return fmt.Errorf("revoke fixture sessions: %w", err)
						}
						return nil
					})
				}()
				testenv.WaitForQueryBlockedBy(t, ctx, ti.conn, testenv.BackendPID(holder), "%RevokeUserSessionClient%")
				require.NoError(t, holder.Commit(ctx))
				require.NoError(t, <-done)
				require.Len(t, deleted, 1)
				require.Equal(t, session.ID, deleted[0].ID)
				require.True(t, deleted[0].Deleted)
				return
			}

			_, err = holderRepo.RevokeUserSessionClient(ctx, revoke)
			require.NoError(t, err)
			go func() {
				done <- pgx.BeginFunc(ctx, ti.conn, func(tx pgx.Tx) error {
					_, err := repo.New(tx).CreateUserSession(ctx, params)
					if err != nil {
						return fmt.Errorf("create fixture session: %w", err)
					}
					return nil
				})
			}()
			testenv.WaitForQueryBlockedBy(t, ctx, ti.conn, testenv.BackendPID(holder), "%CreateUserSession%")
			deleted, err := holderRepo.SoftDeleteUserSessionsByClientID(ctx, clientID)
			require.NoError(t, err)
			require.Empty(t, deleted)
			require.NoError(t, holder.Commit(ctx))
			require.ErrorIs(t, <-done, pgx.ErrNoRows)
		})
	}
}

func TestCreateUserSessionClientScope(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	issuer, err := ti.service.CreateUserSessionIssuer(ctx, &issuersgen.CreateUserSessionIssuerPayload{
		Slug: "client-session-issuer", AuthnChallengeMode: "chain", SessionDurationHours: 24,
	})
	require.NoError(t, err)
	other, err := ti.service.CreateUserSessionIssuer(ctx, &issuersgen.CreateUserSessionIssuerPayload{
		Slug: "client-sibling-issuer", AuthnChallengeMode: "chain", SessionDurationHours: 24,
	})
	require.NoError(t, err)
	client, err := seedUserSessionClient(t, ctx, ti.conn, uuid.MustParse(other.ID), "client-sibling-issuer")
	require.NoError(t, err)

	q := repo.New(ti.conn)
	issuerID := uuid.MustParse(issuer.ID)
	clientID := uuid.NullUUID{UUID: client.ID, Valid: true}
	_, err = q.CreateUserSession(ctx, clientSessionParams(issuerID, clientID))
	require.ErrorIs(t, err, pgx.ErrNoRows)
	auth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	lock := repo.LockLiveUserSessionClientForChildWriteParams{
		UserSessionClientID: client.ID, UserSessionIssuerID: uuid.MustParse(other.ID),
		ProjectID: uuid.New(), OrganizationID: auth.ActiveOrganizationID,
	}
	_, err = q.LockLiveUserSessionClientForChildWrite(ctx, lock)
	require.ErrorIs(t, err, pgx.ErrNoRows)
	lock.ProjectID = *auth.ProjectID
	locked, err := q.LockLiveUserSessionClientForChildWrite(ctx, lock)
	require.NoError(t, err)
	require.Equal(t, client.ID, locked)

	// First-party sessions have an issuer but no registered client row.
	session, err := q.CreateUserSession(ctx, clientSessionParams(issuerID, uuid.NullUUID{}))
	require.NoError(t, err)
	require.False(t, session.UserSessionClientID.Valid)
}

func clientSessionParams(issuerID uuid.UUID, clientID uuid.NullUUID) repo.CreateUserSessionParams {
	now := time.Now()
	return repo.CreateUserSessionParams{
		UserSessionIssuerID: issuerID,
		UserSessionClientID: clientID,
		SubjectUrn:          urn.NewUserSubject("client-session-subject"),
		Jti:                 uuid.NewString(),
		ExpiresAt:           conv.ToPGTimestamptz(now.Add(time.Hour)),
		RefreshExpiresAt:    conv.ToPGTimestamptz(now.Add(24 * time.Hour)),
	}
}

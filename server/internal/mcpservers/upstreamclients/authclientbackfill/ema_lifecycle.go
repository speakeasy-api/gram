package authclientbackfill

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// SyncEMARegistrations reconciles only the old and new registrations touched
// by a normal writer. Sibling bindings participate in ambiguity decisions;
// unrelated registrations are never migrated. Callers acquire the complete
// source/server scope before changing ownership or taking registration locks.
// A server's own headers are never copied onto a client here, but a client an
// earlier release derived from them is retired where EMA takes over.
func SyncEMARegistrations(ctx context.Context, tx pgx.Tx, organizationID string, registrationIDs []uuid.UUID) error {
	if organizationID == "" {
		return errors.New("sync EMA registrations: missing organization")
	}
	registrationIDs = slices.Clone(registrationIDs)
	slices.SortFunc(registrationIDs, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	registrationIDs = slices.DeleteFunc(slices.Compact(registrationIDs), func(id uuid.UUID) bool { return id == uuid.Nil })
	if len(registrationIDs) == 0 {
		return nil
	}
	q := New(tx)
	if err := q.LockEMALifecycleRegistrations(ctx, LockEMALifecycleRegistrationsParams{OrganizationID: organizationID, RegistrationIds: registrationIDs}); err != nil {
		return err
	}
	rows, err := q.ListEMARegistrationBindings(ctx, ListEMARegistrationBindingsParams{OrganizationID: organizationID, RegistrationIds: registrationIDs})
	if err != nil {
		return fmt.Errorf("read EMA registration bindings: %w", err)
	}
	bindings := make([]ListEMABackfillBindingsRow, len(rows))
	for i, row := range rows {
		bindings[i] = ListEMABackfillBindingsRow(row)
	}
	clients, err := q.ListEMARegistrationClients(ctx, ListEMARegistrationClientsParams{OrganizationID: organizationID, RegistrationIds: registrationIDs})
	if err != nil {
		return err
	}
	if err := q.LockEMALifecycleClients(ctx, LockEMALifecycleClientsParams{OrganizationID: organizationID, AuthClientIds: clients}); err != nil {
		return err
	}
	// Lock links before deciding or copying so a concurrent administrator detach
	// is observed after it commits, never overwritten using a stale snapshot.
	if err := q.LockEMALifecycleLinks(ctx, LockEMALifecycleLinksParams{OrganizationID: organizationID, AuthClientIds: clients}); err != nil {
		return err
	}
	oldLinks, err := q.ListBackfillLinksOfClients(ctx, ListBackfillLinksOfClientsParams{OrganizationID: organizationID, AuthClientIds: clients})
	if err != nil {
		return err
	}
	opts := Options{OrganizationID: organizationID, Apply: true, PageSize: 0, TypedOnly: false, SkipServerHeaders: true}
	report, want, plan := newReport(true), newExpected(), newEMAPlan()
	if err := decideEMABindings(ctx, tx, q, opts, &report, want, plan, bindings); err != nil {
		return err
	}
	if report.Outcomes[OutcomeSkippedRace] > 0 {
		return errors.New("EMA ownership changed concurrently; retry transaction")
	}
	for _, link := range oldLinks {
		if want.raced[link.AuthClientID] || want.links[linkKey{serverID: link.McpServerID, clientID: link.AuthClientID}] {
			continue
		}
		if _, err := q.RetireBackfillLink(ctx, RetireBackfillLinkParams{ID: link.ID, OrganizationID: organizationID}); err != nil {
			return err
		}
	}
	for _, clientID := range clients {
		if want.clients[clientID] {
			continue
		}
		if _, err := q.RetireEMARegistrationClient(ctx, RetireEMARegistrationClientParams{ID: clientID, OrganizationID: organizationID}); err != nil {
			return err
		}
	}
	return retireHeaderClientsForEMA(ctx, tx, q, organizationID, plan)
}

// retireHeaderClientsForEMA stops the servers EMA serves on their direct route
// from offering the clients an earlier release derived from their headers, and
// retires each such client no live server offers any more. A server keeps its
// derived client when it has an Authorization header, is reached only through
// the gateways, or offers no live EMA client, as when its metadata refuses the
// issuer or its bindings conflict. No client, link or header copy is created or
// updated, so a client retired here does not return when EMA is removed.
func retireHeaderClientsForEMA(ctx context.Context, tx pgx.Tx, q *Queries, organizationID string, plan *emaPlan) error {
	var servers []uuid.UUID
	for serverID := range plan.served {
		if plan.reachesDirectly(serverID) {
			servers = append(servers, serverID)
		}
	}
	if len(servers) == 0 {
		return nil
	}
	// Hold each source, so its headers cannot change while they are read.
	sources, err := q.ListServerCredentialSources(ctx, ListServerCredentialSourcesParams{OrganizationID: organizationID, McpServerIds: servers})
	if err != nil {
		return fmt.Errorf("list sources of servers EMA serves: %w", err)
	}
	for _, source := range sources {
		if source.SourceKind != SourceKindRemote && source.SourceKind != SourceKindTunneled {
			continue
		}
		if err := lockSource(ctx, tx, organizationID, source.SourceKind, source.SourceID); err != nil {
			return err
		}
	}
	links, err := q.ListHeaderClientLinksForEMA(ctx, ListHeaderClientLinksForEMAParams{OrganizationID: organizationID, McpServerIds: servers})
	if err != nil {
		return fmt.Errorf("list header-derived links EMA replaces: %w", err)
	}
	if len(links) == 0 {
		return nil
	}
	clients := make([]uuid.UUID, 0, len(links))
	for _, link := range links {
		clients = append(clients, link.AuthClientID)
	}
	// Clients before links, the order administrator writes take them in.
	if err := q.LockEMALifecycleClients(ctx, LockEMALifecycleClientsParams{OrganizationID: organizationID, AuthClientIds: clients}); err != nil {
		return fmt.Errorf("lock header-derived clients: %w", err)
	}
	for _, link := range links {
		if _, err := q.RetireBackfillLink(ctx, RetireBackfillLinkParams{ID: link.ID, OrganizationID: organizationID}); err != nil {
			return fmt.Errorf("retire header-derived link %s: %w", link.ID, err)
		}
	}
	unlinked, err := q.ListUnlinkedAuthClients(ctx, ListUnlinkedAuthClientsParams{OrganizationID: organizationID, AuthClientIds: clients})
	if err != nil {
		return fmt.Errorf("list unlinked header-derived clients: %w", err)
	}
	// This reads and writes under the locks above, so the backfill's guard
	// against evidence older than a concurrent change is waived.
	always := pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Infinity, Valid: true}
	for _, id := range unlinked {
		if _, err := q.RetireBackfillClient(ctx, RetireBackfillClientParams{ID: id, OrganizationID: organizationID, ClientTypes: []string{TypeStaticCredential, TypePassThrough}, EvidenceSince: always}); err != nil {
			return fmt.Errorf("retire header-derived client %s: %w", id, err)
		}
	}
	return nil
}

// SyncEMAServers discovers newly reachable registrations as well as old linked
// registrations. It is used after server or gateway reach configuration writes.
func SyncEMAServers(ctx context.Context, tx pgx.Tx, organizationID string, serverIDs []uuid.UUID) error {
	if len(serverIDs) == 0 {
		return nil
	}
	ids, err := New(tx).ListEMAServerRegistrations(ctx, ListEMAServerRegistrationsParams{OrganizationID: organizationID, ServerIds: serverIDs})
	if err != nil {
		return err
	}
	q := New(tx)
	old, err := q.ListEMAFormerServerRegistrations(ctx, ListEMAFormerServerRegistrationsParams{OrganizationID: organizationID, ServerIds: serverIDs})
	if err != nil {
		return err
	}
	affected := map[uuid.UUID]bool{}
	for _, id := range old {
		affected[id] = true
	}
	rows, err := q.ListEMARegistrationBindings(ctx, ListEMARegistrationBindingsParams{OrganizationID: organizationID, RegistrationIds: ids})
	if err != nil {
		return err
	}
	written := map[uuid.UUID]bool{}
	for _, id := range serverIDs {
		written[id] = true
	}
	for _, row := range rows {
		if affected[row.RemoteSessionClientID] {
			continue
		}
		reached, err := reachedServers(ctx, q, organizationID, []ListEMABackfillBindingsRow{ListEMABackfillBindingsRow(row)})
		if err != nil {
			return err
		}
		for _, server := range reached {
			if written[server.id] {
				affected[row.RemoteSessionClientID] = true
				break
			}
		}
	}
	scoped := make([]uuid.UUID, 0, len(affected))
	for _, id := range ids {
		if affected[id] {
			scoped = append(scoped, id)
		}
	}
	return SyncEMARegistrations(ctx, tx, organizationID, scoped)
}

// SyncEMASources reconciles reach after a source URL or protected resource write.
func SyncEMASources(ctx context.Context, tx pgx.Tx, organizationID string, sourceIDs []uuid.UUID) error {
	servers, err := New(tx).ListEMASourceServers(ctx, ListEMASourceServersParams{OrganizationID: organizationID, SourceIds: sourceIDs})
	if err != nil {
		return err
	}
	return SyncEMAServers(ctx, tx, organizationID, servers)
}

// LockEMAWriterScope must precede all source, server and registration mutations.
// Include both the old and prospective projects. Shared registrations expand the
// scope to sibling projects before any row lock is taken. Project advisory
// gates also serialize creation in projects with no sources or servers yet.
// The shared organization reach gate comes first. A transaction also changing
// gateway configuration must take its exclusive gate first, never upgrade.
func LockEMAWriterScope(ctx context.Context, tx pgx.Tx, organizationID string, projectIDs []uuid.UUID) error {
	if err := New(tx).LockEMAGatewayReachReader(ctx, organizationID); err != nil {
		return fmt.Errorf("lock EMA writer gateway reach: %w", err)
	}
	params := ListEMAWriterLockScopeParams{OrganizationID: organizationID, ProjectIds: projectIDs}
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("check scope lock context: %w", err)
		}
		attempt, err := tx.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin scope lock attempt: %w", err)
		}
		q := New(attempt)
		before, err := q.ListEMAWriterLockScope(ctx, params)
		if err == nil {
			for _, row := range before {
				if row.Kind != "project" {
					continue
				}
				if err = q.LockEMAProjectScope(ctx, LockEMAProjectScopeParams{OrganizationID: organizationID, ProjectID: row.ID}); err != nil {
					break
				}
			}
		}
		if err == nil {
			for _, row := range before {
				if row.Kind == "server" || row.Kind == "project" {
					continue
				}
				if err = lockSource(ctx, attempt, organizationID, row.Kind, row.ID); err != nil {
					break
				}
			}
		}
		if err == nil {
			for _, row := range before {
				if row.Kind != "server" {
					continue
				}
				if err = q.LockEMAPreparationServer(ctx, LockEMAPreparationServerParams{OrganizationID: organizationID, ServerID: row.ID}); err != nil {
					break
				}
			}
		}
		var after []ListEMAWriterLockScopeRow
		if err == nil {
			after, err = q.ListEMAWriterLockScope(ctx, params)
		}
		if err != nil {
			_ = attempt.Rollback(context.WithoutCancel(ctx))
			return err
		}
		if slices.Equal(before, after) {
			if err := attempt.Commit(ctx); err != nil {
				return fmt.Errorf("commit scope locks: %w", err)
			}
			return nil
		}
		if err = attempt.Rollback(ctx); err != nil {
			return fmt.Errorf("rollback scope lock attempt: %w", err)
		}
	}
}

// LockEMAGatewayScope prepares the affected binding projects for a gateway
// configuration write. It does not migrate unrelated organization data.
func LockEMAGatewayScope(ctx context.Context, tx pgx.Tx, organizationID string) ([]uuid.UUID, error) {
	// Exclusive before discovery closes the empty-set/first-binding race.
	// The nested writer scope reacquires shared under this transaction's own
	// exclusive lock; no path upgrades a previously acquired shared lock.
	if err := New(tx).LockEMAGatewayReachWriter(ctx, organizationID); err != nil {
		return nil, fmt.Errorf("lock EMA gateway configuration: %w", err)
	}
	projects, err := New(tx).ListEMAGatewayProjects(ctx, organizationID)
	if err != nil {
		return nil, err
	}
	if err = LockEMAWriterScope(ctx, tx, organizationID, projects); err != nil {
		return nil, err
	}
	return New(tx).ListEMAProjectServers(ctx, ListEMAProjectServersParams{OrganizationID: organizationID, ProjectIds: projects})
}

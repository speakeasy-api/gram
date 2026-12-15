package repo_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/telemetry/repo"
	"github.com/stretchr/testify/require"
)

type evidenceReadCounter struct {
	repo.CHTX
	reads int
	query string
	args  []any
}

func (c *evidenceReadCounter) Query(ctx context.Context, query string, args ...any) (driver.Rows, error) {
	c.reads++
	c.query, c.args = query, args
	rows, err := c.CHTX.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("counting evidence read: %w", err)
	}
	return rows, nil
}

func TestListAIDetectionUsers_SingleReadBoundedEvidence(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)
	org := "org_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	now := time.Now().UTC().Truncate(time.Second)
	// Twelve devices exceed the evidence limit; most have the same timestamp
	// so serial order must break the tie. The missing serial is newer still,
	// contributes user evidence, and must not consume a device slot.
	for i := range 13 {
		serial, signal, version, seen := fmt.Sprintf("serial-%02d", i), "installed", "1.0", now
		if i == 11 {
			seen = now.Add(time.Minute)
		}
		if i == 12 {
			serial, signal, version, seen = "", "running", "2.0", now.Add(time.Hour)
		}
		require.NoError(t, conn.Exec(ctx, `INSERT INTO ai_detections
			(organization_id, target_id, device_serial, user_email, signal, category, version, first_seen, last_seen, updated_at)
			VALUES (?, 'cursor', ?, 'member-00@example.com', ?, 'harness', ?, ?, ?, ?)`, org, serial, signal, version, seen, seen, seen))
	}
	for i := 1; i < 12; i++ {
		require.NoError(t, conn.Exec(ctx, `INSERT INTO ai_detections
			(organization_id, target_id, device_serial, user_email, signal, category, version, first_seen, last_seen, updated_at)
			VALUES (?, 'cursor', '', ?, 'installed', 'harness', '', ?, ?, ?)`, org, fmt.Sprintf("member-%02d@example.com", i), now, now, now))
	}
	// An alias that sorts beyond the first page must fold before ranking. Its
	// empty serial adds evidence to the first user without consuming a device.
	require.NoError(t, conn.Exec(ctx, `INSERT INTO identity_map
		(org_id, email_lower, canonical_user_id, canonical_email)
		VALUES (?, 'z-alias@example.com', 'user-test', 'member-00@example.com')`, org))
	require.NoError(t, conn.Exec(ctx, `INSERT INTO ai_detections
		(organization_id, target_id, device_serial, user_email, signal, category, version, first_seen, last_seen, updated_at)
		VALUES (?, 'cursor', '', 'z-alias@example.com', 'installed', 'harness', '3.0', ?, ?, ?)`, org, now, now, now))
	counter := &evidenceReadCounter{CHTX: conn}
	queries := repo.New(counter)
	rows, err := queries.ListAIDetectionUsers(ctx, repo.ListAIDetectionUsersParams{OrganizationID: org, TargetID: "cursor", CanonicalIdentityOrg: org})
	require.NoError(t, err)
	require.Equal(t, 1, counter.reads, "totals and devices must never use separate snapshots")
	require.Len(t, rows, 11, "ten visible users plus lookahead")
	user := rows[0]
	require.EqualValues(t, 12, user.DeviceCount)
	require.Equal(t, []string{"installed", "running"}, user.Signals)
	require.Equal(t, []string{"1.0", "2.0", "3.0"}, user.Versions)
	require.WithinDuration(t, now, user.FirstSeen, time.Millisecond)
	require.WithinDuration(t, now.Add(time.Hour), user.LastSeen, time.Millisecond)
	require.Len(t, user.Devices, 10)
	for i, device := range user.Devices {
		expectedSerial, expectedSeen := fmt.Sprintf("serial-%02d", i-1), now
		if i == 0 {
			expectedSerial, expectedSeen = "serial-11", now.Add(time.Minute)
		}
		require.Equal(t, expectedSerial, device.DeviceSerial)
		require.Equal(t, user.UserEmail, device.UserEmail)
		require.Equal(t, []string{"installed"}, device.Signals)
		require.Equal(t, []string{"1.0"}, device.Versions)
		require.WithinDuration(t, expectedSeen, device.FirstSeen, time.Millisecond)
		require.WithinDuration(t, expectedSeen, device.LastSeen, time.Millisecond)
	}
	require.Empty(t, rows[1].Devices, "empty serials are user evidence only")
	require.Empty(t, rows[10].Devices, "lookahead has no visible device evidence")
	page, err := queries.ListAIDetectionUsers(ctx, repo.ListAIDetectionUsersParams{OrganizationID: org, TargetID: "cursor", AfterEmail: rows[9].UserEmail, CanonicalIdentityOrg: org})
	require.NoError(t, err)
	require.Len(t, page, 2)
	require.Equal(t, "member-10@example.com", page[0].UserEmail)
	require.Equal(t, "member-11@example.com", page[1].UserEmail)
}

// Read the SQL result directly: checking ListAIDetectionUsers alone would miss
// lookahead arrays that were built/transmitted and only discarded by Go.
func TestListAIDetectionUsers_RawLookaheadHasNoDeviceArrays(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)
	org := "org_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	now := time.Now().UTC().Truncate(time.Second)
	for user := range 11 {
		for device := range 2 {
			require.NoError(t, conn.Exec(ctx, `INSERT INTO ai_detections
				(organization_id, target_id, device_serial, user_email, signal, category, version, first_seen, last_seen, updated_at)
				VALUES (?, 'cursor', ?, ?, 'installed', 'harness', '1.0', ?, ?, ?)`,
				org, fmt.Sprintf("serial-%d", device), fmt.Sprintf("member-%02d@example.com", user), now, now, now))
		}
	}
	counter := &evidenceReadCounter{CHTX: conn}
	queries := repo.New(counter)
	for _, after := range []string{"", "member-09@example.com"} {
		before := counter.reads
		_, err := queries.ListAIDetectionUsers(ctx, repo.ListAIDetectionUsersParams{
			OrganizationID: org, TargetID: "cursor", CanonicalIdentityOrg: org, AfterEmail: after,
		})
		require.NoError(t, err)
		require.Equal(t, before+1, counter.reads)
		raw, err := conn.Query(ctx, counter.query, counter.args...)
		require.NoError(t, err)
		count := 0
		for raw.Next() {
			var email string
			var deviceCount uint64
			var signals, versions, serials []string
			var deviceSignals, deviceVersions [][]string
			var first, last time.Time
			var deviceFirst, deviceLast []time.Time
			require.NoError(t, raw.Scan(&email, &deviceCount, &signals, &versions, &first, &last,
				&serials, &deviceSignals, &deviceVersions, &deviceFirst, &deviceLast))
			require.EqualValues(t, 2, deviceCount)
			if count == 10 {
				require.Equal(t, "member-10@example.com", email)
				require.Empty(t, serials)
				require.Empty(t, deviceSignals)
				require.Empty(t, deviceVersions)
				require.Empty(t, deviceFirst)
				require.Empty(t, deviceLast)
			} else {
				require.Len(t, serials, 2)
				require.Len(t, deviceSignals, 2)
				require.Len(t, deviceVersions, 2)
				require.Len(t, deviceFirst, 2)
				require.Len(t, deviceLast, 2)
				require.Equal(t, []string{"installed"}, signals)
				require.Equal(t, []string{"1.0"}, versions)
				if after != "" {
					require.Equal(t, "member-10@example.com", email)
				}
			}
			count++
		}
		require.NoError(t, raw.Err())
		require.NoError(t, raw.Close())
		if after == "" {
			require.Equal(t, 11, count)
		} else {
			require.Equal(t, 1, count)
		}
	}
}

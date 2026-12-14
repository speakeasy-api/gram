package problemalerts_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problemalerts"
)

func (f *fixture) read(ctx context.Context, scan problemalerts.Scan, found func(context.Context, problemalerts.Project) error) problemalerts.Result {
	f.t.Helper()
	logger := slog.New(slog.NewJSONHandler(f.out, &slog.HandlerOptions{Level: slog.LevelInfo}))
	res, err := problemalerts.NewReader(logger, f.ch, f.db, mcpconnectionattemptstest.LogsOn).Read(ctx, f.at, scan, found)
	require.NoError(f.t, err)
	return res
}

// A scan of one tier reads only that tier's projects.
func TestRead_KeepsOneTier(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	enterpriseOrg, enterpriseProject := f.project("enterprise", true)
	freeOrg, freeProject := f.project("free", true)
	for _, p := range []struct {
		org     string
		project uuid.UUID
	}{{enterpriseOrg, enterpriseProject}, {freeOrg, freeProject}} {
		server := uuid.New()
		f.fail(p.org, p.project, server, f.at.Add(-2*time.Hour))
		f.fail(p.org, p.project, server, f.at.Add(-time.Hour))
	}

	var mu sync.Mutex
	var got []problemalerts.Project
	res := f.read(t.Context(), problemalerts.Scan{Tier: problemalerts.EnterpriseTier, Budget: time.Minute, StartBy: time.Time{}}, func(_ context.Context, p problemalerts.Project) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, p)
		return nil
	})
	require.Len(t, got, 1)
	require.Equal(t, enterpriseProject, got[0].ProjectID)
	require.Equal(t, problemalerts.EnterpriseTier, got[0].AccountType)
	require.Len(t, got[0].Problems, 1)
	require.Equal(t, 1, res.Read)
	require.Equal(t, 1, res.Reported)
}

// A project whose found fails counts as failed; reads the caller cut off count as left out, not failed.
func TestRead_FoundFailuresAndCutOffReads(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	org, project := f.project("enterprise", true)
	server := uuid.New()
	f.fail(org, project, server, f.at.Add(-2*time.Hour))
	f.fail(org, project, server, f.at.Add(-time.Hour))
	scan := problemalerts.Scan{Tier: problemalerts.EnterpriseTier, Budget: time.Minute, StartBy: time.Time{}}

	res := f.read(t.Context(), scan, func(context.Context, problemalerts.Project) error { return errors.New("naming failed") })
	require.Equal(t, 1, res.Failed)
	require.Zero(t, res.Read)

	ctx, cancel := context.WithCancel(t.Context())
	res = f.read(ctx, scan, func(context.Context, problemalerts.Project) error {
		cancel()
		return context.Canceled
	})
	require.Equal(t, 1, res.LeftOut)
	require.Zero(t, res.Failed)
}

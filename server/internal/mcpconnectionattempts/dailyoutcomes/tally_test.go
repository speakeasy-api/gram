package dailyoutcomes

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/staff"
)

func TestTallyRowsFoldsNamesSharedByTooFewOrganizations(t *testing.T) {
	t.Parallel()

	const (
		google = "accounts.google.com"
		linear = "linear.app"
		claude = "claude.ai"
		code   = mcpconnectionattempts.FamilyClaudeCode
		cursor = mcpconnectionattempts.FamilyCursor
		codex  = mcpconnectionattempts.FamilyCodexCLI
		vscode = mcpconnectionattempts.FamilyVSCode
		dcr    = "dcr"
		other  = mcpconnectionattempts.LabelOther
	)
	type attempt struct{ org, provider, app, client string }
	key := func(provider, app, client string) string { return provider + "|" + app + "|" + client }

	tests := []struct {
		name     string
		attempts []attempt
		want     map[string]uint64
	}{
		{
			name:     "a client family alone is kept when three organizations share it",
			attempts: []attempt{{"a", "", "", code}, {"b", "", "", code}, {"c", "", "", code}},
			want:     map[string]uint64{key("", "", code): 3},
		},
		{
			name:     "a client family alone folds when two organizations share it",
			attempts: []attempt{{"a", "", "", code}, {"b", "", "", code}},
			want:     map[string]uint64{key("", "", other): 2},
		},
		{
			name:     "an app kind names nothing and never folds",
			attempts: []attempt{{"a", "", dcr, ""}},
			want:     map[string]uint64{key("", dcr, ""): 1},
		},
		{
			name:     "a rare provider folds but the app kind beside it stays",
			attempts: []attempt{{"a", linear, dcr, ""}},
			want:     map[string]uint64{key(other, dcr, ""): 1},
		},
		{
			name: "a rare app folds first, then its provider, keeping a shared client family",
			attempts: []attempt{
				{"a", google, claude, code},
				{"b", "", "", code}, {"c", "", "", code}, {"d", "", "", code},
			},
			want: map[string]uint64{key(other, other, code): 1, key("", "", code): 3},
		},
		{
			name: "a rare app folds alone when its provider and client family are shared",
			attempts: []attempt{
				{"a", google, claude, code},
				{"b", google, "", code}, {"c", google, "", code}, {"d", google, "", code},
			},
			want: map[string]uint64{key(google, other, code): 1, key(google, "", code): 3},
		},
		{
			name:     "a row named by one organization loses every name",
			attempts: []attempt{{"a", google, claude, code}},
			want:     map[string]uint64{key(other, other, other): 1},
		},
		{
			name: "the names are checked together, not one at a time",
			attempts: []attempt{
				{"a", google, claude, code}, {"b", google, claude, ""}, {"c", linear, claude, code},
			},
			want: map[string]uint64{key(other, other, other): 2, key(other, other, ""): 1},
		},
		{
			name: "Speakeasy's own organization does not count but its attempts are kept",
			attempts: []attempt{
				{"a", google, "", ""}, {"b", google, "", ""}, {"org-staff", google, "", ""},
			},
			want: map[string]uint64{key(other, "", ""): 3},
		},
		{
			name: "a provider keeps its name when enough organizations use it, however few share each client family",
			attempts: []attempt{
				{"a", google, "", code}, {"b", google, "", cursor}, {"c", google, "", codex}, {"d", google, "", vscode},
			},
			want: map[string]uint64{key(google, "", other): 4},
		},
		{
			name: "a provider too few organizations use stays unnamed",
			attempts: []attempt{
				{"a", google, "", code}, {"b", google, "", cursor},
			},
			want: map[string]uint64{key(other, "", other): 2},
		},
		{
			name: "a shared client family keeps its row beside the provider's shared remainder",
			attempts: []attempt{
				{"a", google, "", code}, {"b", google, "", code}, {"c", google, "", code},
				{"d", google, "", cursor}, {"e", google, "", codex}, {"f", google, "", vscode},
			},
			want: map[string]uint64{key(google, "", code): 3, key(google, "", other): 3},
		},
		{
			name: "a provider's remainder too few organizations share takes in its smallest client family",
			attempts: []attempt{
				{"a", google, "", code}, {"b", google, "", code}, {"c", google, "", code},
				{"d", google, "", cursor}, {"e", google, "", cursor}, {"f", google, "", cursor}, {"f", google, "", cursor},
				{"g", google, "", codex},
			},
			want: map[string]uint64{key(google, "", cursor): 4, key(google, "", other): 4},
		},
		{
			name: "Speakeasy's own organization does not name a provider's remainder",
			attempts: []attempt{
				{"a", google, "", code}, {"b", google, "", code}, {"c", google, "", code},
				{"org-staff", google, "", cursor},
			},
			want: map[string]uint64{key(google, "", other): 4},
		},
		{
			name: "a provider's rare remainder is stored with a split that has an app and a client family, taken in whole",
			attempts: []attempt{
				{"a", google, claude, code}, {"b", google, claude, code}, {"c", google, claude, code},
				{"d", google, "", cursor}, {"e", google, "", cursor}, {"f", google, "", cursor}, {"g", google, "", cursor},
				{"h", google, "", ""},
			},
			want: map[string]uint64{key(google, "", cursor): 4, key(google, other, other): 4},
		},
		{
			name: "splits as widely shared are taken in by app, then client family",
			attempts: []attempt{
				{"a", google, "", vscode}, {"b", google, "", vscode}, {"c", google, "", vscode},
				{"d", google, "", cursor}, {"e", google, "", cursor}, {"f", google, "", cursor},
				{"g", google, "", ""},
			},
			want: map[string]uint64{key(google, "", vscode): 3, key(google, "", other): 4},
		},
		{
			name: "a provider's rare remainder and its split share one stored row whatever their app kinds",
			attempts: []attempt{
				{"a", google, dcr, code}, {"b", google, dcr, code}, {"c", google, dcr, code},
				{"d", google, mcpconnectionattempts.AppOtherMetadataURL.String(), ""},
			},
			want: map[string]uint64{key(google, other, other): 4},
		},
		{
			name: "attempts from every organization add up on a kept row",
			attempts: []attempt{
				{"a", google, claude, code}, {"a", google, claude, code}, {"b", google, claude, code}, {"c", google, claude, code},
			},
			want: map[string]uint64{key(google, claude, code): 4},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			counts := newTally(aivendors.CompiledSnapshot(), staff.NewOrganization("org-staff"))
			ended := mcpconnectionattempts.Ending{Step: "inbound_token", Outcome: mcpconnectionattempts.OutcomeConnected, Reason: "", At: BackfillStart}
			for _, a := range tt.attempts {
				summary := mcpconnectionattempts.AttemptSummary{OrganizationID: a.org, ProviderHost: a.provider, AppKey: a.app, ClientFamily: a.client, Weight: 1}
				counts.add(summary, ended, mcpconnectionattempts.FixedByNothing)
			}
			got := map[string]uint64{}
			for _, row := range counts.rows() {
				got[key(row.Provider, row.App, row.ClientFamily)] += row.Attempts
			}
			require.Equal(t, tt.want, got)
			require.Empty(t, counts.unknown)
		})
	}
}

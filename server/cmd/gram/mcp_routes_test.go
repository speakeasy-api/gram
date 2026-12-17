package gram

import (
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"

	"github.com/speakeasy-api/gram/server/internal/aivendors/aivendorstest"
	"github.com/speakeasy-api/gram/server/internal/assistants"
	assistantsrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/background"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	organizationsrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// The edge routes every /.well-known/oauth-client path to the MCP tier, so a
// document its listener does not serve is unreachable and sign-in with that
// client fails. The server URL, outbound origin and site URL all differ here, and
// the origin is parsed from the flags as the command does, so a document built
// from the wrong one is caught.
func TestMCPMuxServesAssistantClientMetadataDocuments(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	infra, cleanup, err := testenv.Launch(ctx, testenv.LaunchOptions{Postgres: true})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cleanup()) })
	pool, err := infra.CloneTestDatabase(t, "mcp_assistant_client_metadata")
	require.NoError(t, err)

	organizationID := "org_" + uuid.NewString()
	_, err = organizationsrepo.New(pool).UpsertOrganizationMetadata(ctx, organizationsrepo.UpsertOrganizationMetadataParams{ID: organizationID, Name: "Acme", Slug: "acme"})
	require.NoError(t, err)
	project, err := projectsrepo.New(pool).CreateProject(ctx, projectsrepo.CreateProjectParams{Name: "Project", Slug: "project", OrganizationID: organizationID})
	require.NoError(t, err)
	assistant, err := assistantsrepo.New(pool).CreateAssistant(ctx, assistantsrepo.CreateAssistantParams{
		ProjectID:      project.ID,
		OrganizationID: organizationID,
		Name:           "Helper",
		Model:          "openai/gpt-4o-mini",
		WarmTtlSeconds: 300,
		MaxConcurrency: 1,
		Status:         assistants.StatusActive,
	})
	require.NoError(t, err)

	const (
		server   = "https://ai.example.com"
		outbound = "https://app.example.com"
		site     = "https://dashboard.example.com"
	)
	flags := flag.NewFlagSet("mcp-assistant-client-metadata", flag.ContinueOnError)
	flags.String("server-url", server, "")
	flags.String("site-url", site, "")
	flags.String("environment", "prod", "")
	flags.String(outboundCallbackURLFlag, outbound, "")
	require.NoError(t, (&cli.StringSliceFlag{Name: platformHostsFlag, Value: cli.NewStringSlice("app.example.com")}).Apply(flags))
	c := cli.NewContext(nil, flags, nil)
	serverURL, err := url.Parse(server)
	require.NoError(t, err)
	siteURL, err := url.Parse(site)
	require.NoError(t, err)
	host, err := mcp.NewAuthenticationHost("https://auth.example.com", serverURL, "prod")
	require.NoError(t, err)
	platformHosts, err := parsePlatformHosts(c, host)
	require.NoError(t, err)
	callbackOrigins, err := callbackOriginsFromCLI(c, serverURL, "prod", platformHosts)
	require.NoError(t, err)

	logger := testenv.NewLogger(t)
	mux, err := newMCPServerMux(c, logger, pool, serverURL, aivendorstest.NewStore(), host, platformHosts, nil, &background.Publishers{})
	require.NoError(t, err)
	attachMCPRoutes(mux, logger, pool, &mcpServerRuntime{MCP: new(mcp.Service)}, callbackOrigins.Outbound, siteURL)
	require.NoError(t, setNotFoundHandler(mux, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))

	documentURL := outbound + "/.well-known/oauth-client/assistants/" + assistant.ID.String()
	redirectURI := outbound + "/rpc/assistantMcpAuth/" + assistant.ID.String() + "/oauth/callback"
	_, err = assistantsrepo.New(pool).UpsertAssistantMCPOAuthClientCIMD(ctx, assistantsrepo.UpsertAssistantMCPOAuthClientCIMDParams{
		ProjectID:           project.ID,
		AssistantID:         assistant.ID,
		OauthServerIssuer:   "https://issuer.example.com",
		RedirectUri:         redirectURI,
		ClientID:            pgtype.Text{String: documentURL, Valid: true},
		ClientIDMetadataUri: pgtype.Text{String: documentURL, Valid: true},
		UsableAfter:         pgtype.Timestamptz{Time: time.Now(), Valid: true},
		ClaimLease:          pgtype.Interval{Microseconds: time.Minute.Microseconds(), Valid: true},
	})
	require.NoError(t, err)

	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, documentURL, nil))
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	var document struct {
		ClientID     string   `json:"client_id"`
		ClientURI    string   `json:"client_uri"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &document))
	require.Equal(t, documentURL, document.ClientID)
	require.Equal(t, site+"/acme/projects/project/assistants/"+assistant.ID.String(), document.ClientURI)
	require.Equal(t, []string{redirectURI}, document.RedirectURIs)

	response = httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, outbound+"/.well-known/oauth-client/assistants/"+uuid.NewString(), nil))
	require.Equal(t, http.StatusNotFound, response.Code, "the document handler answers for an unknown assistant, not the router")
}

// Command migrations runs one explicitly selected offline migration.
//
//   - riskfindingscols: ClickHouse mutations; see RISKFINDINGS_COLS_MIGRATION.md.
//   - openrouter-disable-causes: PostgreSQL-only classification; see
//     OPENROUTER_DISABLE_CAUSES_MIGRATION.md. It defaults to a non-writing dry
//     run. Writes use -apply or -manual-override and require explicit target
//     confirmation.
//   - pro-entitlements: PostgreSQL application-data backfill; see
//     PRO_ENTITLEMENTS_BACKFILL.md. It defaults to a non-writing dry run.
//   - assistant-role-grants: PostgreSQL application-data backfill; see
//     ASSISTANT_ROLE_GRANTS_BACKFILL.md. It defaults to a dry run.
//   - audit-kit-runtime-security: PostgreSQL application-data backfill; see
//     AUDIT_KIT_RUNTIME_SECURITY_BACKFILL.md. It defaults to a dry run.
//   - remote-sessions-organization: PostgreSQL application-data backfill; see
//     REMOTE_SESSIONS_ORGANIZATION_BACKFILL.md. It defaults to a dry run.
//   - marketplace-tokens: PostgreSQL application-data backfill; see
//     MARKETPLACE_TOKENS_BACKFILL.md. It defaults to a dry run.
//   - functions-access-organization: PostgreSQL application-data backfill; see
//     FUNCTIONS_ACCESS_ORGANIZATION_BACKFILL.md. It defaults to a dry run.
//   - remote-mcp-catalogue-origin: PostgreSQL application-data backfill; see
//     REMOTE_MCP_CATALOGUE_ORIGIN_BACKFILL.md. It defaults to a dry run.
//   - mcp-sign-in-defaults: PostgreSQL application-data migration; see
//     MCP_SIGN_IN_DEFAULTS_MIGRATION.md. It defaults to a preview; -apply and
//     -revert write.
//   - remote-session-deadlines: PostgreSQL application-data backfill; see
//     REMOTE_SESSION_DEADLINES_BACKFILL.md. It defaults to a preview.
//   - header-display-names: PostgreSQL application-data rewrite; see
//     HEADER_DISPLAY_NAMES_MIGRATION.md. It defaults to a dry run.
//   - risk-finding-attribution: exports unattributed ClickHouse risk findings
//     with their attribution resolved from PostgreSQL to a CSV, then applies
//     it to ClickHouse; see RISK_FINDING_ATTRIBUTION_BACKFILL.md. The backfill
//     step defaults to a dry run.
//
// Each guide documents its own connectivity, secret environment variables,
// invocation modes, output, and recovery procedure. Flags are subcommand-local;
// in particular, openrouter-disable-causes does not accept -dry-run=false.
package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// clickhouseConfig carries the non-secret ClickHouse connection settings
// shared by every migration subcommand; the password comes from the
// environment.
type clickhouseConfig struct {
	host       string
	database   string
	username   string
	password   string
	nativePort string
	insecure   bool
}

func main() {
	os.Exit(run())
}

func run() int {
	args := os.Args[1:]
	migration := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		migration = args[0]
		args = args[1:]
	}

	switch migration {
	case "riskfindingscols":
		return runRiskFindingsCols(args)
	case "openrouter-disable-causes":
		return runOpenRouterDisableCauses(args, os.Stdin, os.Stdout, os.Getenv)
	case "pro-entitlements":
		return runProEntitlements(args, os.Stdout, os.Getenv)
	case assistantRoleGrantsCommand:
		return runAssistantRoleGrants(args, os.Stdout, os.Getenv)
	case auditKitRuntimeSecurityName:
		return runAuditKitRuntimeSecurity(args, os.Stdout, os.Getenv)
	case remoteSessionsOrganizationName:
		return runRemoteSessionsOrganization(args, os.Stdout, os.Getenv)
	case marketplaceTokensName:
		return runMarketplaceTokens(args, os.Stdout, os.Getenv)
	case functionsAccessOrganizationName:
		return runFunctionsAccessOrganization(args, os.Stdout, os.Getenv)
	case remoteMCPCatalogueOriginName:
		return runRemoteMCPCatalogueOrigin(args, os.Stdout, os.Getenv)
	case mcpSignInDefaultsName:
		return runMCPSignInDefaults(args, os.Stdout, os.Getenv)
	case remoteSessionDeadlinesName:
		return runRemoteSessionDeadlines(args, os.Stdout, os.Getenv)
	case headerDisplayNamesName:
		return runHeaderDisplayNames(args, os.Stdout, os.Getenv)
	case riskFindingAttributionName:
		return runRiskFindingAttribution(args, os.Stdout, os.Getenv)
	default:
		// The unrecognized name is deliberately not echoed (log injection).
		log.Printf("unknown migration subcommand (available: riskfindingscols, openrouter-disable-causes, pro-entitlements, assistant-role-grants, audit-kit-runtime-security, remote-sessions-organization, marketplace-tokens, functions-access-organization, remote-mcp-catalogue-origin, mcp-sign-in-defaults, remote-session-deadlines, header-display-names, risk-finding-attribution)")
		return 2
	}
}

func openClickhouse(ctx context.Context, cfg clickhouseConfig) (clickhouse.Conn, error) {
	conn, err := clickhouse.Open(&clickhouse.Options{
		Protocol: clickhouse.Native,
		Addr:     []string{net.JoinHostPort(cfg.host, cfg.nativePort)},
		Auth: clickhouse.Auth{
			Database: cfg.database,
			Username: cfg.username,
			Password: cfg.password,
		},
		TLS: &tls.Config{
			InsecureSkipVerify: cfg.insecure, // #nosec G402 -- operator-supplied flag for local/tunnelled use
			MinVersion:         tls.VersionTLS12,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("open clickhouse: %w", err)
	}
	if err := conn.Ping(ctx); err != nil {
		return nil, fmt.Errorf("ping clickhouse: %w", err)
	}
	return conn, nil
}

// registerClickhouseFlags declares the shared non-secret ClickHouse flags on
// fs; the returned struct is populated (password included, from the
// environment) once fs.Parse has run.
func registerClickhouseFlags(fs *flag.FlagSet) *clickhouseConfig {
	return registerClickhouseFlagsWithInsecureDefault(fs, os.Getenv("CLICKHOUSE_INSECURE") == "true")
}

// registerVerifiedClickhouseFlags is registerClickhouseFlags with TLS
// verification on unless -ch-insecure is passed. mise.toml sets
// CLICKHOUSE_INSECURE for the local stack, and a subcommand run through mise
// against a remote host would otherwise inherit it and skip verification.
func registerVerifiedClickhouseFlags(fs *flag.FlagSet) *clickhouseConfig {
	return registerClickhouseFlagsWithInsecureDefault(fs, false)
}

func registerClickhouseFlagsWithInsecureDefault(fs *flag.FlagSet, insecure bool) *clickhouseConfig {
	cfg := &clickhouseConfig{
		host:       "",
		database:   "",
		username:   "",
		password:   "",
		nativePort: "",
		insecure:   false,
	}
	fs.StringVar(&cfg.host, "ch-host", envOr("CLICKHOUSE_HOST", "localhost"), "ClickHouse host")
	fs.StringVar(&cfg.database, "ch-database", envOr("CLICKHOUSE_DATABASE", "default"), "ClickHouse database")
	fs.StringVar(&cfg.username, "ch-username", envOr("CLICKHOUSE_USERNAME", "gram"), "ClickHouse username")
	fs.StringVar(&cfg.nativePort, "ch-native-port", envOr("CLICKHOUSE_NATIVE_PORT", "9440"), "ClickHouse native protocol port")
	fs.BoolVar(&cfg.insecure, "ch-insecure", insecure, "skip ClickHouse TLS verification")
	return cfg
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

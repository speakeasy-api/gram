// Command catalogue_discover runs the platform's outbound client setup summary
// (issuers.OutboundClientSetupDiscoverer under issuers.CatalogueOutboundClientSetupPolicy)
// against one or more MCP endpoints and prints the auth fields for a catalogue
// entry's _meta."com.speakeasy.ai/catalog" block.
//
// It exists so catalogue authors, including the software factory, use the same
// discovery rules as the platform instead of re-implementing them by hand:
//
//	mise run catalogue:discover https://mcp.example.com/mcp
//
// It reads public metadata only, through the default outbound policy, and
// sends no credentials. It never registers a client.
//
// Exit status: 0 when discovery is complete and every endpoint agrees, so the
// printed fields can be pasted into the entry. 2 when the fields must be left
// out (partial or unavailable discovery, or endpoints that disagree). 1 on
// usage errors.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"go.opentelemetry.io/otel/trace/noop"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/oauth/issuers"
)

// errOmit means the auth fields must be left out of the entry.
var errOmit = errors.New("leave the auth fields out of the entry")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	endpoints := os.Args[1:]
	if len(endpoints) == 0 {
		stop()
		_, _ = fmt.Fprintln(os.Stderr, "usage: mise run catalogue:discover <endpoint> [<endpoint>...]")
		os.Exit(1)
	}
	policy := guardian.NewDefaultPolicy(noop.NewTracerProvider())
	results := make([]issuers.OutboundClientSetup, 0, len(endpoints))
	for _, endpoint := range endpoints {
		results = append(results, issuers.OutboundClientSetupDiscoverer{Caller: "catalogue_discover_tool", Policy: issuers.CatalogueOutboundClientSetupPolicy, Guardian: policy, Logger: nil}.Discover(ctx, endpoint, "oauth"))
	}
	stop()
	err := report(os.Stdout, os.Stderr, endpoints, results)
	if errors.Is(err, errOmit) {
		os.Exit(2)
	}
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "catalogue discover:", err)
		os.Exit(1)
	}
}

// report prints each endpoint's result to stderr and, when every endpoint is
// complete and agrees, the fields to add to the entry on stdout. Results are
// labelled by argument position, never by the raw argument, so the output is
// safe to quote in a public PR even if an argument held credentials.
func report(stdout, stderr io.Writer, endpoints []string, results []issuers.OutboundClientSetup) error {
	for i, result := range results {
		_, _ = fmt.Fprintf(stderr, "remote %d of %d: status=%s authSetup=%s supportsDcr=%t supportsCimd=%t\n",
			i+1, len(endpoints), result.Status, result.AuthSetup, result.SupportsDCR, result.SupportsCIMD)
	}
	fields, err := catalogFields(results)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return err
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(fields); err != nil {
		return fmt.Errorf("encode fields: %w", err)
	}
	return nil
}

// catalogFields maps discovery results to _meta."com.speakeasy.ai/catalog"
// fields. Capability flags are only written when true, because an omitted
// flag means unknown while false would claim the capability is absent.
func catalogFields(results []issuers.OutboundClientSetup) (map[string]any, error) {
	if len(results) == 0 {
		return nil, fmt.Errorf("no endpoints: %w", errOmit)
	}
	first := results[0]
	for _, result := range results {
		if result.Status != issuers.OutboundClientSetupStatusComplete {
			return nil, fmt.Errorf("discovery is %s: %w", result.Status, errOmit)
		}
		if result != first {
			return nil, fmt.Errorf("endpoints disagree on auth, so list only the vendor's recommended endpoint or %w", errOmit)
		}
	}
	fields := map[string]any{
		"authSetup":           string(first.AuthSetup),
		"authDiscoveryStatus": string(first.Status),
	}
	if first.SupportsDCR {
		fields["supportsDcr"] = true
	}
	if first.SupportsCIMD {
		fields["supportsCimd"] = true
	}
	return fields, nil
}

package admin

import (
	"fmt"

	"github.com/speakeasy-api/gram/server/internal/partition"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
)

// consolidationHostURLs are the server and authentication host URLs `gram
// start` runs with in a deployment. Consolidation previews show and fingerprint
// each MCP sign-in's issuer URL, which is derived from them, and the admin
// server is not configured with either.
type consolidationHostURLs struct {
	// serverURL is the deployment's GRAM_SERVER_URL.
	serverURL string

	// authenticationHostURL is the deployment's GRAM_AUTHENTICATION_HOST_URL.
	authenticationHostURL string
}

// prodUSHosts are the hosts of the only deployment Consolidation Station runs
// in: prod in the us partition, per the gram-infra prod values.
var prodUSHosts = consolidationHostURLs{serverURL: "https://ai.speakeasy.com", authenticationHostURL: "https://id.speakeasy.com"}

// ConsolidationHosts is the authserver.Hosts `gram start` builds in the named
// deployment, with the platform hosts the admin server is configured with. Any
// other deployment is refused rather than given hosts that would derive the
// wrong issuer URLs.
func ConsolidationHosts(environment string, p partition.Partition, platformHosts map[string]string) (authserver.Hosts, error) {
	if environment != "prod" || p != partition.US {
		return authserver.Hosts{ServerURL: "", AuthenticationHostBaseURL: "", PlatformHosts: nil}, fmt.Errorf("consolidation preview is only available in prod (this is %s in the %s partition)", environment, p)
	}
	return authserver.Hosts{ServerURL: prodUSHosts.serverURL, AuthenticationHostBaseURL: prodUSHosts.authenticationHostURL, PlatformHosts: platformHosts}, nil
}

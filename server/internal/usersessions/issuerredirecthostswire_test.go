package usersessions_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	orgclient "github.com/speakeasy-api/gram/server/gen/http/organization_user_session_issuers/client"
	orgserver "github.com/speakeasy-api/gram/server/gen/http/organization_user_session_issuers/server"
	projectclient "github.com/speakeasy-api/gram/server/gen/http/user_session_issuers/client"
	projectserver "github.com/speakeasy-api/gram/server/gen/http/user_session_issuers/server"
	orggen "github.com/speakeasy-api/gram/server/gen/organization_user_session_issuers"
	projectgen "github.com/speakeasy-api/gram/server/gen/user_session_issuers"
)

func TestUserSessionIssuerRedirectHostsUpdateWire(t *testing.T) {
	t.Parallel()
	for _, hosts := range [][]string{nil, {}, {"callback.example.com"}} {
		const id = "18cc3701-4f4b-4660-8e31-7fadaf739a87"

		projectBody := projectclient.NewUpdateUserSessionIssuerRequestBody(&projectgen.UpdateUserSessionIssuerPayload{ID: id, AllowedRedirectHosts: hosts})
		projectJSON, err := json.Marshal(projectBody)
		require.NoError(t, err)
		if hosts == nil {
			require.NotContains(t, string(projectJSON), "allowed_redirect_hosts")
		}
		var projectRequest projectserver.UpdateUserSessionIssuerRequestBody
		require.NoError(t, json.Unmarshal(projectJSON, &projectRequest))
		projectPayload := projectserver.NewUpdateUserSessionIssuerPayload(&projectRequest, nil, nil, nil)
		require.Equal(t, hosts, projectPayload.AllowedRedirectHosts)

		orgBody := orgclient.NewUpdateIssuerRequestBody(&orggen.UpdateIssuerPayload{ID: id, AllowedRedirectHosts: hosts})
		orgJSON, err := json.Marshal(orgBody)
		require.NoError(t, err)
		if hosts == nil {
			require.NotContains(t, string(orgJSON), "allowed_redirect_hosts")
		}
		var orgRequest orgserver.UpdateIssuerRequestBody
		require.NoError(t, json.Unmarshal(orgJSON, &orgRequest))
		orgPayload := orgserver.NewUpdateIssuerPayload(&orgRequest, nil)
		require.Equal(t, hosts, orgPayload.AllowedRedirectHosts)
	}
}

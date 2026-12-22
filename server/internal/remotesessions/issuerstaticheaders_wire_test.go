package remotesessions_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	orgclient "github.com/speakeasy-api/gram/server/gen/http/organization_remote_session_issuers/client"
	orgserver "github.com/speakeasy-api/gram/server/gen/http/organization_remote_session_issuers/server"
	projectclient "github.com/speakeasy-api/gram/server/gen/http/remote_session_issuers/client"
	projectserver "github.com/speakeasy-api/gram/server/gen/http/remote_session_issuers/server"
	org "github.com/speakeasy-api/gram/server/gen/organization_remote_session_issuers"
	gen "github.com/speakeasy-api/gram/server/gen/remote_session_issuers"
	"github.com/stretchr/testify/require"
)

func TestIssuerStaticHeadersWire(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	for _, headers := range []map[string]string{nil, {}, {"X-Test": "synthetic"}} {
		projectBody, err := json.Marshal(projectclient.NewUpdateRemoteSessionIssuerRequestBody(&gen.UpdateRemoteSessionIssuerPayload{ID: id, StaticHeaders: headers}))
		require.NoError(t, err)
		var project projectserver.UpdateRemoteSessionIssuerRequestBody
		require.NoError(t, json.Unmarshal(projectBody, &project))
		require.Equal(t, headers, projectserver.NewUpdateRemoteSessionIssuerPayload(&project, nil, nil, nil).StaticHeaders)

		orgBody, err := json.Marshal(orgclient.NewUpdateIssuerRequestBody(&org.UpdateIssuerPayload{ID: id, StaticHeaders: headers}))
		require.NoError(t, err)
		var organization orgserver.UpdateIssuerRequestBody
		require.NoError(t, json.Unmarshal(orgBody, &organization))
		require.Equal(t, headers, orgserver.NewUpdateIssuerPayload(&organization, nil, nil).StaticHeaders)
	}
}

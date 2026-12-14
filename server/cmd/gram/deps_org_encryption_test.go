package gram

import (
	"flag"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"

	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

const (
	testOrgEncryptionCredentialID   = "018f2c6e-0000-7000-8000-000000000001"
	testOrgEncryptionKeyRing        = "projects/gram-test/locations/us-west1/keyRings/gram-test-org-encryption"
	testOrgEncryptionServiceAccount = "gram-test-org-encryption@gram-test.iam.gserviceaccount.com"
)

func TestNewOrgEncryptionOffWithoutBuilding(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		values map[string]string
	}{
		{name: "local without credential", values: map[string]string{"environment": "local"}},
		{name: "test without credential", values: map[string]string{"environment": "test"}},
		{name: "dev disabled without credential", values: map[string]string{"environment": "dev", orgEncryptionDisabledFlag: "true"}},
		{name: "prod disabled without credential", values: map[string]string{"environment": "prod", orgEncryptionDisabledFlag: "true"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			deps, err := newOrgEncryption(t.Context(), testenv.NewLogger(t), newOrgEncryptionCLIContext(t, tc.values), nil, nil, nil, testenv.NewMeterProvider(t))
			require.NoError(t, err)
			require.Nil(t, deps.Service)
			require.Nil(t, deps.Provisioner)
			require.NotNil(t, deps.Transitions, "a process without organization encryption still reads transition state, to serve platform_key and fail closed otherwise")
			require.Nil(t, deps.FirstWriteStarter, "a process without organization encryption keeps writing organizations without a transition under the platform key")

			_, err = deps.Transitions.Enroll(t.Context(), "org_test", orgencryption.UseCaseOAuthClientSecrets, orgencryption.SystemActor())
			require.Error(t, err, "a process without organization encryption cannot change transition state")
		})
	}
}

func TestNewOrgEncryptionRejectsConfiguration(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		values  map[string]string
		wantErr string
	}{
		{
			name:    "dev without credential",
			values:  map[string]string{"environment": "dev"},
			wantErr: `organization encryption is required in the "dev" environment`,
		},
		{
			name:    "prod without credential",
			values:  map[string]string{"environment": "prod"},
			wantErr: `organization encryption is required in the "prod" environment`,
		},
		{
			name:    "unlisted environment without credential",
			values:  map[string]string{"environment": "staging"},
			wantErr: `organization encryption is required in the "staging" environment`,
		},
		{
			name:    "dev with whitespace credential",
			values:  map[string]string{"environment": "dev", orgEncryptionCredentialIDFlag: "  "},
			wantErr: `organization encryption is required in the "dev" environment`,
		},
		{
			name: "local disabled with credential",
			values: map[string]string{
				"environment":                 "local",
				orgEncryptionDisabledFlag:     "true",
				orgEncryptionCredentialIDFlag: testOrgEncryptionCredentialID,
			},
			wantErr: "organization encryption is disabled but a platform credential is configured",
		},
		{
			name: "disabled with credential",
			values: map[string]string{
				"environment":                 "prod",
				orgEncryptionDisabledFlag:     "true",
				orgEncryptionCredentialIDFlag: testOrgEncryptionCredentialID,
			},
			wantErr: "organization encryption is disabled but a platform credential is configured",
		},
		{
			name: "malformed credential id",
			values: map[string]string{
				"environment":                   "prod",
				orgEncryptionCredentialIDFlag:   "not-a-uuid",
				orgEncryptionKMSKeyRingFlag:     testOrgEncryptionKeyRing,
				orgEncryptionServiceAccountFlag: testOrgEncryptionServiceAccount,
			},
			wantErr: "parse organization encryption credential id",
		},
		{
			name: "missing key ring",
			values: map[string]string{
				"environment":                   "prod",
				orgEncryptionCredentialIDFlag:   testOrgEncryptionCredentialID,
				orgEncryptionServiceAccountFlag: testOrgEncryptionServiceAccount,
			},
			wantErr: "organization encryption kms key ring is required",
		},
		{
			name: "missing service account",
			values: map[string]string{
				"environment":                 "prod",
				orgEncryptionCredentialIDFlag: testOrgEncryptionCredentialID,
				orgEncryptionKMSKeyRingFlag:   testOrgEncryptionKeyRing,
			},
			wantErr: "organization encryption platform service account is required",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := newOrgEncryption(t.Context(), testenv.NewLogger(t), newOrgEncryptionCLIContext(t, tc.values), nil, nil, nil, testenv.NewMeterProvider(t))
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestNewOrgEncryptionBuildsServiceAndProvisioner(t *testing.T) {
	t.Parallel()

	deps, err := newOrgEncryption(t.Context(), testenv.NewLogger(t), newOrgEncryptionCLIContext(t, map[string]string{
		"environment":                   "prod",
		orgEncryptionCredentialIDFlag:   testOrgEncryptionCredentialID,
		orgEncryptionKMSKeyRingFlag:     testOrgEncryptionKeyRing,
		orgEncryptionServiceAccountFlag: testOrgEncryptionServiceAccount,
	}), nil, nil, nil, testenv.NewMeterProvider(t))
	require.NoError(t, err)
	require.NotNil(t, deps.Service)
	require.NotNil(t, deps.Provisioner)
	require.NotNil(t, deps.Transitions)
}

// TestOrgEncryptionFlagsOnOAuthCredentialProcesses checks that each process
// that reads or writes OAuth credentials registers the flags newOrgEncryption
// reads. A command without them ignores the GRAM_ORG_ENCRYPTION_* variables it
// is deployed with. It does not check that the command calls newOrgEncryption.
func TestOrgEncryptionFlagsOnOAuthCredentialProcesses(t *testing.T) {
	t.Parallel()

	commands := map[string]*cli.Command{
		"admin":                  newAdminCommand(),
		"mcp":                    newMCPCommand(),
		"network-ingress-server": newNetworkIngressServerCommand(),
		"server":                 newStartCommand(),
		"worker":                 newWorkerCommand(),
	}

	for process, command := range commands {
		t.Run(process, func(t *testing.T) {
			t.Parallel()

			for _, item := range orgEncryptionFlags() {
				requireFlag(t, command.Flags, item.Names()[0])
			}
		})
	}
}

func newOrgEncryptionCLIContext(t *testing.T, values map[string]string) *cli.Context {
	t.Helper()

	set := flag.NewFlagSet("test", flag.ContinueOnError)
	require.NoError(t, (&cli.StringFlag{Name: "environment"}).Apply(set))
	for _, item := range orgEncryptionFlags() {
		require.NoError(t, item.Apply(set))
	}
	for key, value := range values {
		require.NoError(t, set.Set(key, value))
	}

	return cli.NewContext(cli.NewApp(), set, nil)
}

// A deployed demo seed only uses the keys organizations already have, so its
// service account needs no right to create keys; local and test seeds start
// organizations in org_kms like the server.
func TestNewDemoSeedOrgEncryption(t *testing.T) {
	t.Parallel()

	configured := func(environment string) map[string]string {
		return map[string]string{
			"environment":                   environment,
			orgEncryptionCredentialIDFlag:   testOrgEncryptionCredentialID,
			orgEncryptionKMSKeyRingFlag:     testOrgEncryptionKeyRing,
			orgEncryptionServiceAccountFlag: testOrgEncryptionServiceAccount,
		}
	}

	for _, tc := range []struct {
		name            string
		values          map[string]string
		wantService     bool
		wantProvisioner bool
	}{
		{name: "prod without credential", values: map[string]string{"environment": "prod"}, wantService: false, wantProvisioner: false},
		{name: "prod disabled", values: map[string]string{"environment": "prod", orgEncryptionDisabledFlag: "true"}, wantService: false, wantProvisioner: false},
		{name: "prod with credential", values: configured("prod"), wantService: true, wantProvisioner: false},
		{name: "dev with credential", values: configured("dev"), wantService: true, wantProvisioner: false},
		{name: "test with credential", values: configured("test"), wantService: true, wantProvisioner: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			deps, err := newDemoSeedOrgEncryption(t.Context(), testenv.NewLogger(t), newOrgEncryptionCLIContext(t, tc.values), nil)
			require.NoError(t, err)
			require.NotNil(t, deps.Transitions)
			require.Equal(t, tc.wantService, deps.Service != nil, "service")
			require.Equal(t, tc.wantProvisioner, deps.Provisioner != nil, "provisioner")
			require.Equal(t, tc.wantProvisioner, deps.FirstWriteStarter != nil, "first write starter")
			if !tc.wantProvisioner {
				_, err = deps.Transitions.Enroll(t.Context(), "org_test", orgencryption.UseCaseOAuthClientSecrets, orgencryption.SystemActor())
				require.Error(t, err, "the seed cannot change transition state")
			}
		})
	}
}

func TestNewDemoSeedOrgEncryptionRejectsDisabledWithCredential(t *testing.T) {
	t.Parallel()

	_, err := newDemoSeedOrgEncryption(t.Context(), testenv.NewLogger(t), newOrgEncryptionCLIContext(t, map[string]string{
		"environment":                   "prod",
		orgEncryptionDisabledFlag:       "true",
		orgEncryptionCredentialIDFlag:   testOrgEncryptionCredentialID,
		orgEncryptionKMSKeyRingFlag:     testOrgEncryptionKeyRing,
		orgEncryptionServiceAccountFlag: testOrgEncryptionServiceAccount,
	}), nil)
	require.ErrorContains(t, err, "organization encryption is disabled but a platform credential is configured")
}

// The seed's environment defaults to local, which provisions keys with the
// in-process KMS stand-in, so with a platform credential it must be set
// explicitly rather than default into a deployment's database.
func TestNewDemoSeedOrgEncryptionRequiresAnExplicitEnvironment(t *testing.T) {
	t.Parallel()

	_, err := newDemoSeedOrgEncryption(t.Context(), testenv.NewLogger(t), newOrgEncryptionCLIContext(t, map[string]string{
		orgEncryptionCredentialIDFlag:   testOrgEncryptionCredentialID,
		orgEncryptionKMSKeyRingFlag:     testOrgEncryptionKeyRing,
		orgEncryptionServiceAccountFlag: testOrgEncryptionServiceAccount,
	}), nil)
	require.ErrorContains(t, err, "GRAM_ENVIRONMENT")

	deps, err := newDemoSeedOrgEncryption(t.Context(), testenv.NewLogger(t), newOrgEncryptionCLIContext(t, map[string]string{}), nil)
	require.NoError(t, err, "without a credential the seed serves platform_key in any environment")
	require.Nil(t, deps.Service)
}

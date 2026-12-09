package gram

import (
	"github.com/urfave/cli/v2"

	"github.com/speakeasy-api/gram/server/internal/orgencryption"
)

const (
	chatTranscriptShadowProjectIDsFlag    = "chat-transcript-shadow-project-ids"
	chatTranscriptEncryptedProjectIDsFlag = "chat-transcript-encrypted-project-ids"
	orgEncryptionKMSKeyRingFlag           = "org-encryption-kms-key-ring"
	orgEncryptionCredentialIDFlag         = "org-encryption-credential-id"
	orgEncryptionServiceAccountFlag       = "org-encryption-service-account"
	orgEncryptionSwitchGracePeriodFlag    = "org-encryption-switch-grace-period"
	orgEncryptionManagedKeyRetention      = "org-encryption-managed-key-retention"
	orgEncryptionDisabledFlag             = "org-encryption-disabled"
	orgEncryptionKMSKeyRingLocalDefault   = "projects/gram-local/locations/global/keyRings/org-encryption"
)

// orgEncryptionFlags configures organization encryption for processes that
// provision keys as well as use them.
func orgEncryptionFlags() []cli.Flag {
	return append(orgEncryptionServiceFlags(),
		&cli.DurationFlag{
			Name:    orgEncryptionSwitchGracePeriodFlag,
			Usage:   "How long a switch to another organization encryption key keeps the previous key readable before it completes.",
			EnvVars: []string{"GRAM_ORG_ENCRYPTION_SWITCH_GRACE_PERIOD"},
			Value:   orgencryption.DefaultSwitchGracePeriod,
		},
		&cli.DurationFlag{
			Name:    orgEncryptionManagedKeyRetention,
			Usage:   "How long a Speakeasy-managed organization encryption key stays enabled after it stops protecting data, before it is disabled.",
			EnvVars: []string{"GRAM_ORG_ENCRYPTION_MANAGED_KEY_RETENTION"},
			Value:   orgencryption.DefaultManagedKeyRetention,
		},
	)
}

// orgEncryptionServiceFlags configures organization encryption for processes
// that only encrypt and decrypt, such as the tailnet gateway.
func orgEncryptionServiceFlags() []cli.Flag {
	return []cli.Flag{
		&cli.BoolFlag{
			Name:    orgEncryptionDisabledFlag,
			Usage:   "Run without organization encryption in an environment that otherwise requires it (every environment except local and test). Preview deployments set this because they share dev's KMS keys but not its database. Conflicts with a configured platform credential.",
			EnvVars: []string{"GRAM_ORG_ENCRYPTION_DISABLED"},
		},
		&cli.StringFlag{
			Name:    orgEncryptionKMSKeyRingFlag,
			Usage:   "GCP KMS key ring Speakeasy-managed organization encryption keys are minted in.",
			EnvVars: []string{"GRAM_ORG_ENCRYPTION_KMS_KEY_RING"},
		},
		&cli.StringFlag{
			Name:    orgEncryptionCredentialIDFlag,
			Usage:   "ID of the platform-tier GCP IAM credential that reaches Speakeasy-managed organization encryption keys. Without it, organization encryption is off in local and test environments, and every other environment refuses to start unless organization encryption is disabled.",
			EnvVars: []string{"GRAM_ORG_ENCRYPTION_CREDENTIAL_ID"},
		},
		&cli.StringFlag{
			Name:    orgEncryptionServiceAccountFlag,
			Usage:   "Service account the organization encryption credential must impersonate; managed keys grant it and customers grant it on their own keys.",
			EnvVars: []string{"GRAM_ORG_ENCRYPTION_SERVICE_ACCOUNT"},
		},
	}
}

// transcriptFlags select the projects whose chat messages keep encrypted
// transcripts, on commands that read or write chat messages.
func transcriptFlags() []cli.Flag {
	return []cli.Flag{transcriptShadowFlag(), transcriptEncryptedFlag()}
}

// transcriptShadowFlag enables shadow writes only on commands that configure them.
func transcriptShadowFlag() cli.Flag {
	return &cli.StringSliceFlag{
		Name:    chatTranscriptShadowProjectIDsFlag,
		Usage:   "Comma-separated project UUIDs whose chat messages also get an encrypted transcript, which chat reads decrypt and compare with the plaintext row. Plaintext stays the source of truth and existing messages are not backfilled. A missing transcript is counted and one that disagrees with the plaintext row is logged; both serve the plaintext row. A transcript that still carries the legacy source_hash counts as missing until backfill reseals it. Any other read error, such as a key unwrap or database failure, fails the read. Disabled by default.",
		EnvVars: []string{"GRAM_CHAT_TRANSCRIPT_SHADOW_PROJECT_IDS"},
	}
}

// transcriptEncryptedFlag puts projects in encrypted mode, where the
// transcript is the only copy of a message's protected fields.
func transcriptEncryptedFlag() cli.Flag {
	return &cli.StringSliceFlag{
		Name:    chatTranscriptEncryptedProjectIDsFlag,
		Usage:   "Comma-separated project UUIDs whose chat messages keep their protected fields only in an encrypted transcript: the plaintext columns are written empty, and every read opens the transcript. A message without a current transcript fails the read. A project may not also be on the shadow list. Existing messages are not migrated. Disabled by default.",
		EnvVars: []string{"GRAM_CHAT_TRANSCRIPT_ENCRYPTED_PROJECT_IDS"},
	}
}

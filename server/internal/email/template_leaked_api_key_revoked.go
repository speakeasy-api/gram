package email

// LeakedAPIKeyRevoked is sent to organization admins and the key's creator
// after Speakeasy revoked an API key that a secret scanner found in public.
// It names the key by its name and display prefix, never by its value.
type LeakedAPIKeyRevoked struct {
	// OrganizationName is the human-readable name of the organization.
	OrganizationName string
	// KeyName is the name the key was given when it was created.
	KeyName string
	// KeyPrefix is the key's display prefix, as the dashboard shows it.
	KeyPrefix string
	// FoundURL is where the scanner found the key, with the key itself
	// removed.
	FoundURL string
	// APIKeysURL is the absolute URL of the organization's API keys page.
	APIKeysURL string
}

func (LeakedAPIKeyRevoked) Key() TemplateKey {
	return TemplateKeyLeakedAPIKeyRevoked
}

func (LeakedAPIKeyRevoked) AddToAudience() bool { return false }

func (t LeakedAPIKeyRevoked) Variables() map[string]string {
	return map[string]string{
		"organization_name": t.OrganizationName,
		"key_name":          t.KeyName,
		"key_prefix":        t.KeyPrefix,
		"found_url":         t.FoundURL,
		"api_keys_url":      t.APIKeysURL,
	}
}

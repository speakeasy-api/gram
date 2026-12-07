package email_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/email"
)

func TestValidMailbox(t *testing.T) {
	t.Parallel()

	domain := strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 57) + ".com"
	atLimit := strings.Repeat("a", 254-len(domain)-1) + "@" + domain

	valid := []string{
		"admin@example.com",
		"first.last+tag@sub.example.com",
		"admin@xn--bcher-kva.example",
		"admin@my-company.example",
		"admin@123.example",
		"a@b.co",
		strings.Repeat("a", 64) + "@example.com",
		"admin@" + strings.Repeat("b", 63) + ".com",
		atLimit,
	}
	for _, address := range valid {
		require.True(t, email.ValidMailbox(address), address)
	}

	invalid := []string{
		"",
		"admin",
		"admin@",
		"@example.com",
		"admin@localhost",
		"admin@-example.com",
		"admin@example-.com",
		"admin@sub.-example.com",
		"admin@exa_mple.com",
		"admin@example..com",
		"admin@.example.com",
		"admin@example.com.",
		"admin@example.123",
		"admin@192.0.2.1",
		"admin@[192.0.2.1]",
		"admin@bücher.example",
		"ädmin@example.com",
		"Alice <alice@example.com>",
		"alice@example.com (comment)",
		`"alice smith"@example.com`,
		"alice smith@example.com",
		"alice@example.com\r\nBcc: other@example.com",
		"alice\t@example.com",
		"a@b@example.com",
		strings.Repeat("a", 65) + "@example.com",
		"admin@" + strings.Repeat("b", 64) + ".com",
		"a" + atLimit,
	}
	for _, address := range invalid {
		require.False(t, email.ValidMailbox(address), address)
	}
}

func TestNormalizeMailbox(t *testing.T) {
	t.Parallel()

	got, ok := email.NormalizeMailbox("  Admin.Name@Sub.Example.COM ")
	require.True(t, ok)
	require.Equal(t, "admin.name@sub.example.com", got)

	// Unicode case mapping would turn these into different ASCII mailboxes.
	for _, raw := range []string{"İpek@example.com", "admin@Kexample.com", "   "} {
		got, ok := email.NormalizeMailbox(raw)
		require.False(t, ok, raw)
		require.Empty(t, got)
	}
}

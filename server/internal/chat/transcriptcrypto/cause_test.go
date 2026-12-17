package transcriptcrypto

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/orgencryption"
)

func TestCauseNamesTheFailureWithoutContent(t *testing.T) {
	t.Parallel()
	const secret = "the customer's prompt"

	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{name: "statement timeout", err: &pgconn.PgError{Code: "57014", Message: secret, Detail: secret}, want: "postgres 57014 query_canceled"},
		{name: "disk full", err: &pgconn.PgError{Code: "53100", Message: secret}, want: "postgres 53100 disk_full"},
		{name: "constraint", err: &pgconn.PgError{Code: "23503", Detail: secret, ConstraintName: "chat_message_transcripts_message_fkey"}, want: "postgres 23503 foreign_key_violation on chat_message_transcripts_message_fkey"},
		{name: "unnamed code", err: &pgconn.PgError{Code: "XX001", Message: secret}, want: "postgres XX001"},
		{name: "key", err: fmt.Errorf("%s: %w", secret, orgencryption.ErrKMSUnavailable), want: orgencryption.ErrKMSUnavailable.Error()},
		{name: "deadline", err: fmt.Errorf("%s: %w", secret, context.DeadlineExceeded), want: "context deadline exceeded"},
		{name: "nested operation", err: &operationError{operation: "encrypt transcript payload", cause: orgencryption.ErrSuspended}, want: "encrypt transcript payload: " + orgencryption.ErrSuspended.Error()},
		{name: "unknown", err: errors.New(secret), want: "unexpected *errors.errorString"},
		{name: "unknown among several", err: errors.Join(errors.New(secret), errors.New(secret)), want: "unexpected *errors.joinError"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Cause(fmt.Errorf("wrapped %s: %w", secret, tc.err))
			require.Equal(t, tc.want, got)
			require.NotContains(t, got, secret)
		})
	}
}

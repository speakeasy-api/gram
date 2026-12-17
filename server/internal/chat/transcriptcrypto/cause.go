package transcriptcrypto

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/speakeasy-api/gram/server/internal/orgencryption"
)

// postgresErrorNames are the Postgres errors a transcript read or write is most
// likely to meet, by the names the Postgres manual gives them. Others show
// their code only.
var postgresErrorNames = map[string]string{
	pgerrcode.AdminShutdown:                   "admin_shutdown",
	pgerrcode.DeadlockDetected:                "deadlock_detected",
	pgerrcode.DiskFull:                        "disk_full",
	pgerrcode.ForeignKeyViolation:             "foreign_key_violation",
	pgerrcode.IdleInTransactionSessionTimeout: "idle_in_transaction_session_timeout",
	pgerrcode.LockNotAvailable:                "lock_not_available",
	pgerrcode.QueryCanceled:                   "query_canceled",
	pgerrcode.ReadOnlySQLTransaction:          "read_only_sql_transaction",
	pgerrcode.TooManyConnections:              "too_many_connections",
	pgerrcode.UniqueViolation:                 "unique_violation",
}

// keyErrors are the reasons an organization's key cannot be used. Their text is
// fixed.
var keyErrors = []error{
	orgencryption.ErrNotProvisioned,
	orgencryption.ErrSuspended,
	orgencryption.ErrKMSUnavailable,
	orgencryption.ErrKeyUnavailable,
	orgencryption.ErrKeyNotWarm,
	orgencryption.ErrInvalidState,
	orgencryption.ErrInvalidCiphertext,
}

// Cause says why a transcript operation failed in words that are safe to log.
// The text of a database or provider error can quote message content, so Cause
// takes only fixed parts from one: the Postgres error code and the constraint it
// names, the key error, or, when it knows neither, the error's type.
func Cause(err error) string {
	if operation, ok := errors.AsType[*operationError](err); ok {
		return operation.Error()
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		cause := "postgres " + pgErr.Code
		if name, ok := postgresErrorNames[pgErr.Code]; ok {
			cause += " " + name
		}
		if pgErr.ConstraintName != "" {
			cause += " on " + pgErr.ConstraintName
		}
		return cause
	}
	if _, ok := errors.AsType[*pgconn.ConnectError](err); ok {
		return "postgres connection failed"
	}
	for _, keyError := range keyErrors {
		if errors.Is(err, keyError) {
			return keyError.Error()
		}
	}
	for _, ended := range []error{context.DeadlineExceeded, context.Canceled} {
		if errors.Is(err, ended) {
			return ended.Error()
		}
	}
	return fmt.Sprintf("unexpected %T", rootCause(err))
}

// rootCause is the innermost error that err wraps.
func rootCause(err error) error {
	for next := errors.Unwrap(err); next != nil; next = errors.Unwrap(err) {
		err = next
	}
	return err
}

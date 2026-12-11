package deployments

import (
	"errors"
	"fmt"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/functions"
	"github.com/speakeasy-api/gram/server/internal/openapi"
)

const (
	maxDisplayNameLength = 128
	maxSlugLength        = 128
)

var (
	ErrRequired       = errors.New("field is required")
	ErrSlug           = errors.New(constants.SlugMessage)
	ErrTooLong        = errors.New("field is too long")
	ErrUnsupported    = errors.New("field value is unsupported")
	ErrIdempotencyKey = errors.New(constants.DeploymentIdempotencyKeyMessage)
)

func validateIdempotencyKey(key string) error {
	if key == "" {
		return ErrRequired
	}
	if len(key) > constants.DeploymentIdempotencyKeyMaxBytes {
		return newErrTooLong(constants.DeploymentIdempotencyKeyMaxBytes)
	}
	if !utf8.ValidString(key) {
		return ErrIdempotencyKey
	}
	for _, r := range key {
		if unicode.IsControl(r) {
			return ErrIdempotencyKey
		}
	}
	return nil
}

type maskingError struct {
	wrapped error
	msg     string
}

func (e *maskingError) Error() string { return e.msg }
func (e *maskingError) Unwrap() error { return e.wrapped }

func newErrTooLong(maxLen int) error {
	return &maskingError{
		wrapped: ErrTooLong,
		msg:     fmt.Sprintf("max length is %d", maxLen),
	}
}

func newErrUnsupported(supported string) error {
	return &maskingError{
		wrapped: ErrUnsupported,
		msg:     fmt.Sprintf("unsupported value (allowed values are: %s)", supported),
	}
}

func requireOrElse(acc error, node string, prop string, condition bool, err error) error {
	if !condition {
		return errors.Join(acc, fmt.Errorf("%s/%s: %w", node, prop, err))
	}
	return acc
}

func validateUpserts(
	openAPIv3ToUpsert []upsertOpenAPIv3,
	functionsToUpsert []upsertFunctions,
) (err error) {
	if len(openAPIv3ToUpsert) > openapi.MaxDocumentsPerDeployment {
		err = errors.Join(err, fmt.Errorf("openapi: deployment exceeds the maximum of %d OpenAPI documents: %w", openapi.MaxDocumentsPerDeployment, openapi.ErrDocumentLimitExceeded))
	}

	for i, a := range openAPIv3ToUpsert {
		node := fmt.Sprintf("openapi/%d", i)
		err = requireOrElse(err, node, "asset_id", a.assetID != uuid.Nil, ErrRequired)

		err = requireOrElse(err, node, "name", len(a.name) <= maxDisplayNameLength, newErrTooLong(maxDisplayNameLength))

		err = requireOrElse(err, node, "slug", constants.SlugPatternRE.MatchString(a.slug), ErrSlug)
		err = requireOrElse(err, node, "slug", len(a.slug) <= maxSlugLength, newErrTooLong(maxSlugLength))
	}

	supportedRuntimes := functions.SupportedRuntimes()
	for i, a := range functionsToUpsert {
		node := fmt.Sprintf("functions/%d", i)
		err = requireOrElse(err, node, "asset_id", a.assetID != uuid.Nil, ErrRequired)

		err = requireOrElse(err, node, "name", len(a.name) <= maxDisplayNameLength, newErrTooLong(maxDisplayNameLength))

		err = requireOrElse(err, node, "slug", constants.SlugPatternRE.MatchString(a.slug), ErrSlug)
		err = requireOrElse(err, node, "slug", len(a.slug) <= maxSlugLength, newErrTooLong(maxSlugLength))

		err = requireOrElse(err, node, "runtime", a.runtime != "", ErrRequired)
		err = requireOrElse(err, node, "runtime", functions.IsSupportedRuntime(a.runtime), newErrUnsupported(supportedRuntimes.String()))
	}

	return err
}

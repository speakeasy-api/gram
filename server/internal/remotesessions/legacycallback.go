package remotesessions

import (
	"context"
	"reflect"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
)

// legacyCallbackTransportFields are the client update payload fields that
// carry credentials or identify the client rather than change it.
var legacyCallbackTransportFields = map[string]bool{
	"SessionToken":     true,
	"ApikeyToken":      true,
	"ProjectSlugInput": true,
	"ID":               true,
}

// isSupportLegacyCallbackMigration reports whether a support session sends a
// client update that changes only the client's legacy callback mode.
//
// Support sessions cannot change remote sign-in clients, because a client
// change keeps deciding how members sign in after the session ends. The legacy
// callback mode is the exception: only a platform administrator may set it,
// platform administrators reach a customer's client through a support session,
// and the mode selects between Speakeasy's own callback URLs. Any other field
// in the update, including one added to the payload later, makes this false.
func isSupportLegacyCallbackMigration(ctx context.Context, payload any) bool {
	if !contextvalues.IsSupportSession(ctx) {
		return false
	}

	value := reflect.ValueOf(payload)
	if value.Kind() == reflect.Pointer {
		if value.IsNil() {
			return false
		}
		value = value.Elem()
	}
	if value.Kind() != reflect.Struct {
		return false
	}

	legacy := value.FieldByName("LegacyCallbackURL")
	if !legacy.IsValid() || legacy.IsZero() {
		return false
	}
	for i := range value.NumField() {
		name := value.Type().Field(i).Name
		if name == "LegacyCallbackURL" || legacyCallbackTransportFields[name] {
			continue
		}
		if !value.Field(i).IsZero() {
			return false
		}
	}
	return true
}

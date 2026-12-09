package external

import (
	. "goa.design/goa/v3/dsl"
)

var _ = Service("external", func() {
	Description("Endpoints for external services to interact with gram.")

	Method("receiveWorkOSWebhook", func() {
		Description("Receive and enqueue a WorkOS webhook event.")

		Payload(func() {
			Attribute("workos_signature", String, "WorkOS webhook signature header")
		})

		HTTP(func() {
			POST("/rpc/external.receiveWorkOSWebhook")
			Header("workos_signature:WorkOS-Signature", String, "WorkOS webhook signature header")
			SkipRequestBodyEncodeDecode()
			Response(StatusNoContent)
		})

		Meta("openapi:operationId", "receiveWorkOSWebhook")
		Meta("openapi:extension:x-speakeasy-name-override", "receiveWorkOSWebhook")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"disabled": true}`)
	})

	Method("receiveGitHubSecretScanningAlert", func() {
		Description("Receive a GitHub secret scanning partner alert and revoke any live API key it names.")

		Payload(func() {
			Attribute("github_public_key_identifier", String, "Identifier of the GitHub key that signed the alert")
			Attribute("github_public_key_signature", String, "Base64 ECDSA signature of the raw request body")
		})

		HTTP(func() {
			POST("/rpc/external.receiveGitHubSecretScanningAlert")
			Header("github_public_key_identifier:Github-Public-Key-Identifier", String, "Identifier of the GitHub key that signed the alert")
			Header("github_public_key_signature:Github-Public-Key-Signature", String, "Base64 ECDSA signature of the raw request body")
			SkipRequestBodyEncodeDecode()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "receiveGitHubSecretScanningAlert")
		Meta("openapi:extension:x-speakeasy-name-override", "receiveGitHubSecretScanningAlert")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"disabled": true}`)
	})
})

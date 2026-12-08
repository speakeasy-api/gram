package constants

const (
	HeaderProxiedResponse  = "X-Gram-Proxy-Response"
	HeaderFilteredResponse = "X-Gram-Proxy-ResponseFiltered"
	HeaderSource           = "X-Gram-Source"
	// HeaderAssistantID carries the assistant id on setup/onboarding
	// completions (X-Gram-Source: assistant) so the completion handler can
	// link the chat to the assistant via an assistant_threads row, making the
	// setup thread listable and URL-addressable like runtime assistant
	// threads.
	HeaderAssistantID = "Gram-Assistant-ID"
	// HeaderContentEncoding names the coding applied to a request or response
	// body.
	HeaderContentEncoding = "Content-Encoding"

	// HeaderContentSecurityPolicy names the response header that restricts
	// what a browser lets a document load and run.
	HeaderContentSecurityPolicy = "Content-Security-Policy"

	// HeaderContentTypeOptions names the response header that, set to
	// nosniff, stops a browser guessing a response's type from its bytes.
	HeaderContentTypeOptions = "X-Content-Type-Options"

	// SandboxContentSecurityPolicy is the policy for a response that is not a
	// page Speakeasy means to render. A browser that opens it as a document
	// runs no script, loads nothing, and refuses to frame it, so stored or
	// relayed bytes cannot act as the signed-in user on a Speakeasy origin.
	SandboxContentSecurityPolicy = "sandbox; default-src 'none'; frame-ancestors 'none'"

	// UserAgent identifies requests Speakeasy originates to third parties.
	UserAgent = "Speakeasy-Gram/1.0"
)

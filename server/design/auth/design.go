package auth

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/design/shared"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

var Trial = Type("Trial", func() {
	Attribute("started_at", String, func() {
		Format(FormatDateTime)
	})
	Attribute("ends_at", String, func() {
		Format(FormatDateTime)
	})
	Required("started_at", "ends_at")
})

var TrialCardRejection = Type("TrialCardRejection", func() {
	Description("Why the last card an organization admin added could not start the free trial.")
	Attribute("reason", String, "prepaid_card: prepaid cards cannot start a trial. card_used: the card already started another organization's trial.", func() {
		Enum("prepaid_card", "card_used")
	})
	Attribute("rejected_at", String, func() {
		Format(FormatDateTime)
	})
	Required("reason", "rejected_at")
})

var _ = Service("auth", func() {
	Description("Managed auth for gram producers and dashboard.")
	Security(security.Session)
	shared.DeclareErrorResponses()

	Method("callback", func() {
		Description("Handles the authentication callback.")

		NoSecurity()

		Payload(func() {
			Attribute("code", String, "The auth code for authentication from the speakeasy system")
			Attribute("state", String, "The opaque state string optionally provided during initialization.")
			Attribute("error", String, "The identity provider error, when sign-in was not completed.")
		})

		Result(func() {
			Attribute("location", String, "The URL to redirect to after authentication")
			Attribute("session_token", String, "The authentication session")
			Attribute("session_cookie", String, "The authentication session")
			Required("location", "session_token", "session_cookie")
		})

		HTTP(func() {
			GET("/rpc/auth.callback")
			Param("code")
			Param("error")
			Param("state")

			Response(StatusTemporaryRedirect, func() {
				Header("location:Location", String, func() {
				})
				security.WriteSessionCookie()
				security.SessionHeader()
			})
		})

		Meta("openapi:operationId", "authCallback")
		Meta("openapi:extension:x-speakeasy-name-override", "callback")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"disabled": true}`)
	})

	Method("login", func() {
		Description("Proxies to auth login through speakeasy oidc. Answers 429 with Retry-After and an HTML page when there are too many sign-in attempts.")

		NoSecurity()

		Payload(func() {
			Attribute("redirect", String, "Optional URL to redirect to after successful authentication")
			Attribute("partner_code", String, "Optional partner signup code.", func() { MaxLength(80) })
			Attribute("org_name", String, "Optional organization name. When set, the organization is created for a new user during the auth callback.")
			Attribute("email", String, "Optional email address. Pre-fills the email field on the identity provider's sign-up screen. Never stored.")
			Attribute("support_handoff", String, "Opaque, one-time organization support handoff. Never included in OAuth state.")
			// Sign-up attribution. Present only from the sign-up page, which
			// forwards the UTMs it was opened with and its analytics session so
			// the server-side sign-up events can be attributed. Deliberately
			// unvalidated here: values are trimmed and truncated in the handler,
			// and a malformed one must never block a login.
			Attribute("utm_source", String, "Optional sign-up attribution: UTM source.")
			Attribute("utm_medium", String, "Optional sign-up attribution: UTM medium.")
			Attribute("utm_campaign", String, "Optional sign-up attribution: UTM campaign.")
			Attribute("utm_term", String, "Optional sign-up attribution: UTM term.")
			Attribute("utm_content", String, "Optional sign-up attribution: UTM content.")
			Attribute("analytics_session_id", String, "Optional sign-up attribution: the browser's product analytics session id.")
		})

		Result(func() {
			Attribute("location", String, "The URL to redirect to after authentication")
			Required("location")
		})

		HTTP(func() {
			GET("/rpc/auth.login")
			Param("redirect")
			Param("org_name")
			Param("partner_code")
			// A top-level browser navigation reaches this endpoint and carries
			// no custom headers, so `email` has to be a query param. The
			// request logging middleware redacts it from logged URLs.
			Param("email")
			Param("support_handoff")
			Param("utm_source")
			Param("utm_medium")
			Param("utm_campaign")
			Param("utm_term")
			Param("utm_content")
			Param("analytics_session_id")

			Response(StatusTemporaryRedirect, func() {
				Header("location:Location", String, func() {
				})
			})
		})

		Meta("openapi:operationId", "authLogin")
		Meta("openapi:extension:x-speakeasy-name-override", "login")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"disabled": true}`)
	})

	Method("switchScopes", func() {
		Description("Switches the authentication scope to a different organization.")

		Payload(func() {
			Attribute("organization_id", String, "The organization slug to switch scopes")
			Attribute("project_id", String, "The project id to switch scopes too")
			security.SessionPayload()
		})

		Result(func() {
			Attribute("session_token", String, "The authentication session")
			Attribute("session_cookie", String, "The authentication session")
			Required("session_token", "session_cookie")
		})

		HTTP(func() {
			POST("/rpc/auth.switchScopes")
			Param("organization_id")
			Param("project_id")
			security.SessionHeader()
			Response(StatusOK, func() {
				security.WriteSessionCookie()
				security.SessionHeader()
			})
		})

		Meta("openapi:operationId", "switchAuthScopes")
		Meta("openapi:extension:x-speakeasy-name-override", "switchScopes")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SwitchScopes"}`)
	})

	Method("enterDemo", func() {
		Description("Switches the current session into the shared read-only demo organization.")

		Payload(func() {
			security.SessionPayload()
		})

		Result(func() {
			Attribute("session_token", String, "The authentication session")
			Attribute("session_cookie", String, "The authentication session")
			Required("session_token", "session_cookie")
		})

		HTTP(func() {
			POST("/rpc/auth.enterDemo")
			security.SessionHeader()
			Response(StatusOK, func() {
				security.WriteSessionCookie()
				security.SessionHeader()
			})
		})

		Meta("openapi:operationId", "enterDemo")
		Meta("openapi:extension:x-speakeasy-name-override", "enterDemo")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "EnterDemo"}`)
	})

	Method("logout", func() {
		Description("Logs out the current user by clearing their session.")

		Payload(func() {
			security.SessionPayload()
		})

		Result(func() {
			Attribute("session_cookie", String, "Empty string to clear the session")
			Required("session_cookie")
		})

		HTTP(func() {
			POST("/rpc/auth.logout")
			security.SessionHeader()

			Response(StatusOK, func() {
				security.DeleteSessionCookie()
			})
		})

		Meta("openapi:operationId", "logout")
		Meta("openapi:extension:x-speakeasy-name-override", "logout")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "Logout"}`)
	})

	Method("logoutEverywhere", func() {
		Description("Signs the caller out everywhere: ends every dashboard and identity provider session, revokes their sign-ins in every organization, and revokes every MCP grant made from them.")

		Payload(func() {
			security.SessionPayload()
		})

		Result(func() {
			Attribute("session_cookie", String, "Empty string to clear the session")
			Attribute("revoked_sign_ins", Int, "Number of sign-ins revoked.")
			Attribute("revoked_sessions", Int, "Number of MCP grants revoked.")
			Required("session_cookie", "revoked_sign_ins", "revoked_sessions")
		})

		HTTP(func() {
			POST("/rpc/auth.logoutEverywhere")
			security.SessionHeader()

			Response(StatusOK, func() {
				security.DeleteSessionCookie()
			})
		})

		Meta("openapi:operationId", "logoutEverywhere")
		Meta("openapi:extension:x-speakeasy-name-override", "logoutEverywhere")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "LogoutEverywhere"}`)
	})

	Method("register", func() {
		Description("Register a new org for a user with their session information.")

		Payload(func() {
			security.SessionPayload()
			Attribute("org_name", String, "The name of the org to register")
			Attribute("partner_code", String, "Optional partner signup code.", func() { MaxLength(80) })
			Required("org_name")
		})

		// Organization creation is limited per caller address.
		Error(string(oops.CodeRateLimitExceeded), func() { Description(oops.CodeRateLimitExceeded.UserMessage()) })

		HTTP(func() {
			POST("/rpc/auth.register")
			security.SessionHeader()
			Response(StatusOK)
			Response(string(oops.CodeRateLimitExceeded), StatusTooManyRequests, func() {
				ContentType("application/json")
			})
		})

		Meta("openapi:operationId", "register")
		Meta("openapi:extension:x-speakeasy-name-override", "register")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "Register"}`)
	})

	Method("info", func() {
		Description("Provides information about the current authentication status.")

		Payload(func() {
			security.SessionPayload()
		})

		Result(func() {
			Attribute("user_id", String)
			Attribute("user_email", String)
			Attribute("user_signature", String)
			Attribute("user_display_name", String)
			Attribute("user_photo_url", String)
			Attribute("is_admin", Boolean)
			Attribute("impersonator_email", String, "The WorkOS Dashboard operator who initiated this impersonation session. Empty for ordinary authentication.")
			Attribute("organization_override", Boolean, "Whether this is a validated, time-bounded organization support session.")
			Attribute("organization_override_expires_at", String, func() {
				Description("Fixed expiration of the organization support session.")
				Format(FormatDateTime)
			})
			Attribute("content_readable", Boolean, "Whether this session may read sensitive content such as chat transcripts and tool logs, subject to its RBAC grants. False for support and impersonation sessions outside the demo organization.")
			Attribute("active_organization_id", String)
			Attribute("active_organization_dashboard_url", String, func() {
				Description("Dashboard base URL of the platform host the active organization lives on. Set only for an ordinary session whose request arrived on a different platform host; the dashboard moves there.")
				Format(FormatURI)
			})
			Attribute("gram_account_type", String)
			Attribute("has_active_subscription", Boolean, "Whether the organization has an active billing subscription")
			Attribute("accepted_signup_offer_flow", String, "Display-only signup offer variant for an accepted promotion; not billing eligibility")
			Attribute("whitelisted", Boolean, "Whether the organization is whitelisted to access the platform")
			Attribute("trial", Trial, func() {
				Meta("struct:tag:json", "trial")
			})
			Attribute("trial_pending_payment_method", Boolean, "Whether the organization's free trial starts once an organization admin adds a card")
			Attribute("trial_card_rejection", TrialCardRejection, "Set while the trial waits for a card and the last card added could not start it")
			Attribute("organizations", ArrayOf(shared.OrganizationEntry))

			Attribute("session_token", String, "The authentication session")
			Attribute("session_cookie", String, "The authentication session")

			Required("user_id", "user_email", "is_admin", "organization_override", "active_organization_id", "organizations", "session_token", "session_cookie", "gram_account_type", "has_active_subscription", "whitelisted", "trial_pending_payment_method")
		})

		HTTP(func() {
			GET("/rpc/auth.info")
			security.SessionHeader()

			Response(StatusOK, func() {
				security.WriteSessionCookie()
				security.SessionHeader()
			})
		})

		Meta("openapi:operationId", "sessionInfo")
		Meta("openapi:extension:x-speakeasy-name-override", "info")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SessionInfo"}`)
	})

	Method("transferOut", func() {
		Description("Step 2/3 (authorize) of a cross-domain session transfer, on the source platform host. Reached from Step 1/3, transferIn's start mode on the target host; redirects to Step 3/3, transferIn's callback mode there. Authenticates the session from the session cookie or header, checks that its active organization's default host is the target, and stores a one-time transfer code bound to the browser's nonce. Only an ordinary session whose organization lives on the target host can transfer. On any failure the browser is sent to a login page with a signin_error code instead of an error. See the flow diagram in server/internal/auth/transfer.go.")

		// A top-level browser navigation reaches this endpoint. It authenticates
		// the session itself so that a missing session redirects to a login page
		// instead of returning an error the browser would show as is.
		NoSecurity()

		Payload(func() {
			Attribute("target_host", String, "The target platform host to transfer the session to (e.g. ai.speakeasy.com)")
			Attribute("nonce", String, "The browser binding nonce from the target host's transferIn start mode")
			Attribute("redirect", String, "Optional URL path to redirect to after the transfer completes on the target host")
			Attribute("session_token", String, "The session to transfer. Defaults to the session cookie.")
			// Not Required: a missing parameter must reach the handler, which
			// sends the browser to a login page instead of a 400 error.
		})

		Result(func() {
			Attribute("location", String, "The URL to redirect to: the target host's transferIn callback with the transfer code, or a login page when the transfer cannot continue")
			Required("location")
		})

		HTTP(func() {
			GET("/rpc/auth.transferOut")
			Param("target_host")
			Param("nonce")
			Param("redirect")
			security.SessionHeader()

			Response(StatusTemporaryRedirect, func() {
				Header("location:Location", String, func() {
				})
			})
		})

		Meta("openapi:operationId", "authTransferOut")
		Meta("openapi:extension:x-speakeasy-name-override", "transferOut")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"disabled": true}`)
	})

	Method("transferIn", func() {
		Description("Steps 1/3 and 3/3 of a cross-domain session transfer, on the target platform host. Step 1/3 (start: source_host, no code) sets a short-lived cookie that binds the transfer to this browser and redirects to Step 2/3, transferOut on the source host. Step 3/3 (callback: code, no source_host) redeems the one-time code that transferOut issued, checks it against that cookie, and sets a new session cookie on this host, unless the browser already holds a valid session here for the same user and start mode did not set replace_session; that session is then kept. The cookie exists because a code alone would let anyone who holds one sign another person into the code's account (login CSRF). A request with both or neither, and any failed check, lands on this host's login page with a signin_error code; a failed callback never starts a new transfer. See the flow diagram in server/internal/auth/transfer.go.")

		NoSecurity()

		Payload(func() {
			Attribute("source_host", String, "Start mode: the platform host that holds the session to move here (e.g. app.getgram.ai)")
			Attribute("code", String, "Callback mode: the opaque one-time transfer code from the source host's transferOut endpoint")
			Attribute("redirect", String, "Optional URL path to land on once the session is established on this host")
			Attribute("replace_session", Boolean, "Start mode: replace a session this browser already holds on this host for the same user. Without it, the callback keeps that session and its organization, so a stale source session cannot undo an organization switch made here. Set it right after switching organization on the source host.")
		})

		Result(func() {
			Attribute("location", String, "The URL to redirect to: the source host's transferOut (start mode), the requested page (callback mode), or this host's login page when a check fails")
			Attribute("session_token", String, "The new authentication session on this host. Set only when callback mode mints one.")
			Attribute("session_cookie", String, "The new authentication session on this host. Set only when callback mode mints one.")
			Required("location")
		})

		HTTP(func() {
			GET("/rpc/auth.transferIn")
			Param("source_host")
			Param("code")
			Param("redirect")
			Param("replace_session")

			Response(StatusTemporaryRedirect, func() {
				Header("location:Location", String, func() {
				})
				security.WriteSessionCookie()
				security.SessionHeader()
			})
		})

		Meta("openapi:operationId", "authTransferIn")
		Meta("openapi:extension:x-speakeasy-name-override", "transferIn")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"disabled": true}`)
	})
})

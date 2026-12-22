package attr

import (
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.41.0"
)

type Key = attribute.Key

const (
	// EmailTemplateKey identifies the transactional template without its variables.
	EmailTemplateKey = attribute.Key("gram.email.template")
	// EmailOutcomeKey records the delivery outcome, including policy suppression.
	EmailOutcomeKey = attribute.Key("gram.email.outcome")
	// EmailSuppressionReasonKey records the policy reason for skipping delivery.
	EmailSuppressionReasonKey = attribute.Key("gram.email.suppression_reason")

	// CommandSearchKindKey identifies one resource kind searched by Command K.
	CommandSearchKindKey = attribute.Key("gram.command_search.kind")
	// CommandSearchDurationMSKey records one adapter's elapsed milliseconds.
	CommandSearchDurationMSKey = attribute.Key("gram.command_search.duration_ms")
	// CommandSearchItemCountKey counts returned search items.
	CommandSearchItemCountKey = attribute.Key("gram.command_search.item_count")
	// CommandSearchFailedKey reports whether one search adapter failed.
	CommandSearchFailedKey = attribute.Key("gram.command_search.failed")
	// CommandSearchPayloadEstimateBytesKey estimates the compact response size.
	CommandSearchPayloadEstimateBytesKey = attribute.Key("gram.command_search.payload_estimate_bytes")
	// CommandSearchAdapterCountKey counts adapters started for one search.
	CommandSearchAdapterCountKey = attribute.Key("gram.command_search.adapter_count")
	// CommandSearchPartialKey reports whether the response omitted unfinished kinds.
	CommandSearchPartialKey = attribute.Key("gram.command_search.partial")
	// CommandSearchTimedOutKey reports whether the shared deadline elapsed.
	CommandSearchTimedOutKey = attribute.Key("gram.command_search.timed_out")
	// CommandSearchFailedKindCountKey counts resource kinds unfinished at the deadline.
	CommandSearchFailedKindCountKey = attribute.Key("gram.command_search.failed_kind_count")

	// SigintSensorIDKey identifies the sensor configuration responsible for an evaluation.
	SigintSensorIDKey = attribute.Key("gram.sigint.sensor.id")

	// SigintSensorModeKey identifies the sensor's classification mode.
	SigintSensorModeKey = attribute.Key("gram.sigint.sensor.mode")

	// SigintSensorDefinitionHashKey identifies the evaluated sensor configuration version.
	SigintSensorDefinitionHashKey = attribute.Key("gram.sigint.sensor.definition_hash")

	// AuthClientBackfillKindKey names the kind of configured outbound identity a typed auth client backfill count covers.
	AuthClientBackfillKindKey = attribute.Key("gram.auth_client_backfill.kind")

	// AuthClientBackfillDecidedKey counts configured identities and server links a typed auth client backfill decided.
	AuthClientBackfillDecidedKey = attribute.Key("gram.auth_client_backfill.decided")

	// AuthClientBackfillWrittenKey counts records a typed auth client backfill wrote.
	AuthClientBackfillWrittenKey = attribute.Key("gram.auth_client_backfill.written")

	// AuthClientBackfillSkippedKey counts guarded selection mappings skipped after their evidence changed.
	AuthClientBackfillSkippedKey = attribute.Key("gram.auth_client_backfill.skipped")

	// ExecutionProfileVersionKey is the execution-selection profile version an assistant turn binds.
	ExecutionProfileVersionKey = attribute.Key("gram.execution_profile.version")
	// ExecutionProfileGapsKey counts MCP servers an execution-selection profile version has no choice for.
	ExecutionProfileGapsKey = attribute.Key("gram.execution_profile.gaps")
	// AuthClientBackfillPendingGrantsKey counts default auth permissions not yet granted.
	AuthClientBackfillPendingGrantsKey = attribute.Key("gram.auth_client_backfill.pending_grants")
	// AuthClientBackfillAPIKeysKey lists the API keys a run added policy grants to.
	AuthClientBackfillAPIKeysKey = attribute.Key("gram.auth_client_backfill.api_keys")

	// AuthClientBackfillRetiredKey counts records a typed auth client backfill retired.
	AuthClientBackfillRetiredKey = attribute.Key("gram.auth_client_backfill.retired")

	// AuthClientBackfillUnresolvedKey counts configured identities a typed auth client backfill could not record without a guess.
	AuthClientBackfillUnresolvedKey = attribute.Key("gram.auth_client_backfill.unresolved")

	// AuthClientIDKey identifies the typed auth client a request resolved its outbound credential through.
	AuthClientIDKey = attribute.Key("gram.auth_client.id")

	// AuthClientTypeKey is the type of the typed auth client a request resolved through.
	AuthClientTypeKey = attribute.Key("gram.auth_client.type")

	// AuthClientConnectionOwnerUserIDKey is the user whose personal connection a
	// typed auth client served a request with. Absent for a shared credential.
	AuthClientConnectionOwnerUserIDKey = attribute.Key("gram.auth_client.connection_owner_user_id")

	// AuthClientOutcomeKey is the outcome of resolving a request's typed auth client.
	AuthClientOutcomeKey = attribute.Key("gram.auth_client.outcome")

	// AuthClientReasonKey is why resolving a request's typed auth client did not succeed.
	AuthClientReasonKey = attribute.Key("gram.auth_client.reason")

	// UpstreamIssuerSurfaceKey is the serving surface an outbound issuer comparison ran on.
	UpstreamIssuerSurfaceKey = attribute.Key("gram.upstream_issuer.surface")

	// UpstreamIssuerSiteKey is the code site an outbound issuer comparison or re-consent forecast ran at.
	UpstreamIssuerSiteKey = attribute.Key("gram.upstream_issuer.site")

	// UpstreamIssuerOutcomeKey is how the server's column and association outbound issuers compared at a site.
	UpstreamIssuerOutcomeKey = attribute.Key("gram.upstream_issuer.outcome")

	// UpstreamIssuerSourceKey is which outbound issuer was authoritative: the column or the associations.
	UpstreamIssuerSourceKey = attribute.Key("gram.upstream_issuer.source")

	// UpstreamIssuerAssociationProviderKey is the one outbound session issuer an MCP server's client associations name, if any.
	UpstreamIssuerAssociationProviderKey = attribute.Key("gram.upstream_issuer.association_provider")

	// UpstreamIssuerAssociationProvidersKey is how many distinct outbound session issuers an MCP server's client associations name.
	UpstreamIssuerAssociationProvidersKey = attribute.Key("gram.upstream_issuer.association_providers")

	// UpstreamIssuerConsenterKey identifies whose consent a re-consent forecast is about, such as a user session.
	UpstreamIssuerConsenterKey = attribute.Key("gram.upstream_issuer.consenter")

	// MandatoryAuthzSurfaceKey is where a shadowed mandatory check ran: hosted_connect, proxied_connect, gateway_member, auth_client, token_issuance, or consent.
	MandatoryAuthzSurfaceKey = attribute.Key("gram.authz.mandatory.surface")
	// MandatoryAuthzCallerKey classifies the caller: anonymous, unrepresented, represented, or cross_org.
	MandatoryAuthzCallerKey = attribute.Key("gram.authz.mandatory.caller")
	// MandatoryAuthzPrincipalKey is the kind of caller evaluated: anonymous, user, agent, workload, api_key, assistant, or chat_session.
	MandatoryAuthzPrincipalKey = attribute.Key("gram.authz.mandatory.principal")
	// MandatoryAuthzPrincipalIDKey identifies the evaluated caller: a user, API key, agent or workload id.
	MandatoryAuthzPrincipalIDKey = attribute.Key("gram.authz.mandatory.principal_id")
	// MandatoryAuthzLegacyAllowedKey is whether today's decision allowed the request.
	MandatoryAuthzLegacyAllowedKey = attribute.Key("gram.authz.mandatory.legacy_allowed")
	// MandatoryAuthzLegacyAuthCeilingKey is whether admission derived the caller's auth client ceiling from server access in a pre-version-5 stored policy.
	MandatoryAuthzLegacyAuthCeilingKey = attribute.Key("gram.authz.mandatory.legacy_auth_ceiling")
	// MandatoryAuthzOutcomeKey is the mandatory check's outcome: allow, deny, or error.
	MandatoryAuthzOutcomeKey = attribute.Key("gram.authz.mandatory.outcome")
	// MandatoryAuthzSourceKey is the policy the mandatory check evaluated.
	MandatoryAuthzSourceKey = attribute.Key("gram.authz.mandatory.source")
	// AuthzMissingSelectorKeysKey lists the grant selector keys a refused check did not carry.
	AuthzMissingSelectorKeysKey = attribute.Key("gram.authz.missing_selector_keys")
	// MandatoryAuthzReasonKey is why the mandatory check denied.
	MandatoryAuthzReasonKey = attribute.Key("gram.authz.mandatory.reason")

	// SigintRequestedWindowSizeKey records the configured message count including the target.
	SigintRequestedWindowSizeKey = attribute.Key("gram.sigint.window.requested_size")

	// SigintEffectiveWindowSizeKey records the message count supplied to classification.
	SigintEffectiveWindowSizeKey = attribute.Key("gram.sigint.window.effective_size")

	// SigintContentBudgetBytesKey records the payload limit used to construct context.
	SigintContentBudgetBytesKey = attribute.Key("gram.sigint.content_budget_bytes")

	// ClassifierErrorKey preserves classifier failure details without input or provider bodies.
	ClassifierErrorKey = attribute.Key("gram.classifier.error")

	// SigintEventIDKey identifies the logical event independently of transport delivery.
	SigintEventIDKey = attribute.Key("gram.sigint.event.id")

	// SigintEventKindKey namespaces the event identity within its tenant.
	SigintEventKindKey = attribute.Key("gram.sigint.event.kind")

	RegistryEntryIDKey                = attribute.Key("gram.registry.entry.id")
	RegistryUpdatedAtKey              = attribute.Key("gram.registry.entry.updated_at")
	RegistryInvalidPathsKey           = attribute.Key("gram.registry.entry.invalid_paths") // JSON Pointers to the record fields that failed validation
	RegistryEntryNameKey              = attribute.Key("gram.registry.entry.name")
	RegistrySeedOutcomeKey            = attribute.Key("gram.registry.seed.outcome")
	RegistrySeedDriftKey              = attribute.Key("gram.registry.seed.drift")              // stored parts the code catalogue replaced
	RegistrySeedGenerationKey         = attribute.Key("gram.registry.seed.generation")         // start time of the seed run
	RegistrySeedAppliedGenerationKey  = attribute.Key("gram.registry.seed.applied_generation") // generation of the last synced catalogue
	AICatalogSeedVersionKey           = attribute.Key("gram.ai_catalog.seed.version")
	AICatalogProductsInsertedKey      = attribute.Key("gram.ai_catalog.products_inserted")
	AICatalogDocumentsInsertedKey     = attribute.Key("gram.ai_catalog.documents_inserted")
	AICatalogDecisionsLinkedKey       = attribute.Key("gram.ai_catalog.decisions_linked")
	AICatalogProductsKey              = attribute.Key("gram.ai_catalog.products")
	AICatalogDocumentsKey             = attribute.Key("gram.ai_catalog.documents")
	CIMDCandidateRowsScannedKey       = attribute.Key("gram.cimd.candidate_rows_scanned")
	CIMDCandidateSightingsRecordedKey = attribute.Key("gram.cimd.candidate_sightings_recorded")
	CIMDCandidateRowsSkippedKey       = attribute.Key("gram.cimd.candidate_rows_skipped")
	CIMDCandidateRowsHeldKey          = attribute.Key("gram.cimd.candidate_rows_held")
	CIMDClientCandidateIDKey          = attribute.Key("gram.cimd.candidate.id")
	AIProductIDKey                    = attribute.Key("gram.ai_catalog.product.id")
	AIProductDocumentIDKey            = attribute.Key("gram.ai_catalog.document.id")
	AdminOIDCSubjectKey               = attribute.Key("gram.admin.oidc_subject")
	AuthSourceKey                     = attribute.Key("gram.auth.source")
	AuthorizationOrganizationIDKey    = attribute.Key("gram.authorization.organization_id")
	AuthorizationActorTypeKey         = attribute.Key("gram.authorization.actor.type")
	AuthorizationActorIDKey           = attribute.Key("gram.authorization.actor.id")
	AuthorizationAPIKeyIDKey          = attribute.Key("gram.authorization.api_key_id")
	AuthorizationAuthorizerUserIDKey  = attribute.Key("gram.authorization.authorizer_user_id")
	AuthorizationOwnerUserIDKey       = attribute.Key("gram.authorization.owner_user_id")

	WideEventKey = attribute.Key("gram.wide_event")

	DeprecatedFieldsKey = attribute.Key("gram.deprecated.fields")

	ErrorIDKey                       = attribute.Key("error.id")
	ErrorMessageKey                  = attribute.Key("error.message")
	ErrorStackKey                    = attribute.Key("error.stack")
	ErrorKindKey                     = attribute.Key("error.kind")
	ExternalUserIDKey                = attribute.Key("gram.external_user.id")
	APIKeyIDKey                      = attribute.Key("gram.api_key.id")
	APIKeyCreatedAtKey               = attribute.Key("gram.api_key.created_at")
	APIKeyLastAccessedAtKey          = attribute.Key("gram.api_key.last_accessed_at")
	APIKeyShapeKey                   = attribute.Key("gram.api_key.shape")
	IdleAPIKeysRevokedKey            = attribute.Key("gram.idle_api_keys.revoked")
	IdleAPIKeysDryRunKey             = attribute.Key("gram.idle_api_keys.dry_run")
	IdleAPIKeysOutOfTimeKey          = attribute.Key("gram.idle_api_keys.out_of_time")
	ContainerIDKey                   = semconv.ContainerIDKey
	ContainerNetworkIDKey            = attribute.Key("container.network.id")
	FilePathKey                      = semconv.FilePathKey
	HostNameKey                      = semconv.HostNameKey
	HTTPRefererHostKey               = attribute.Key("http.request.referer_host")
	HTTPRequestIDKey                 = attribute.Key("http.request_id")
	HTTPRequestHeaderRefererKey      = attribute.Key("http.request.header.referer")
	HTTPRequestHeaderContentTypeKey  = attribute.Key("http.request.header.content_type")
	HTTPRequestHeaderUserAgentKey    = attribute.Key("http.request.header.user_agent")
	HTTPRequestHeaderOriginKey       = attribute.Key("http.request.header.origin")
	HTTPRequestHeaderSecFetchSiteKey = attribute.Key("http.request.header.sec_fetch_site")
	HTTPRequestMethodKey             = semconv.HTTPRequestMethodKey
	HTTPRequestBodyKey               = attribute.Key("http.request.body")
	HTTPResponseBodyKey              = attribute.Key("http.response.body")
	HTTPRequestHeadersKey            = attribute.Key("http.request.headers")
	HTTPResponseHeadersKey           = attribute.Key("http.response.headers")
	HTTPResponseHeaderContentTypeKey = attribute.Key("http.response.header.content_type")
	// HTTPResponseHeaderContentEncodingKey records the content coding a
	// response body left the server with (br, gzip), so the split between
	// codings can be read from access logs.
	HTTPResponseHeaderContentEncodingKey = attribute.Key("http.response.header.content_encoding")
	// HTTPResponseHeaderWWWAuthenticateKey carries the RFC 6750 challenge an
	// upstream returned on 401/403 — the machine-readable rejection reason
	// (error, error_description) for a refused bearer token.
	HTTPResponseHeaderWWWAuthenticateKey = attribute.Key("http.response.header.www_authenticate")
	HTTPResponseStatusCodeKey            = semconv.HTTPResponseStatusCodeKey
	HTTPResponseOriginalStatusCodeKey    = attribute.Key("http.response.original_status_code")
	HTTPRouteKey                         = semconv.HTTPRouteKey
	HTTPServerRequestDurationKey         = attribute.Key("http.server.request.duration")
	HTTPClientRequestDurationKey         = attribute.Key("http.client.request.duration_ms")
	HTTPRequestSizeKey                   = semconv.HTTPRequestSizeKey
	HTTPResponseSizeKey                  = semconv.HTTPResponseSizeKey
	ObservedTimeUnixNanoKey              = attribute.Key("observed_time_unix_nano")
	ServerAddressKey                     = semconv.ServerAddressKey
	ServerPortKey                        = semconv.ServerPortKey
	LogRecordUIDKey                      = semconv.LogRecordUIDKey
	ServiceEnvKey                        = semconv.DeploymentEnvironmentNameKey
	ServiceInstanceIDKey                 = semconv.ServiceInstanceIDKey
	ServiceNameKey                       = semconv.ServiceNameKey
	ServiceNamespaceKey                  = semconv.ServiceNamespaceKey
	ServiceVersionKey                    = semconv.ServiceVersionKey
	DeploymentEnvironmentKey             = attribute.Key("deployment.environment")
	TelemetrySDKLanguageKey              = semconv.TelemetrySDKLanguageKey
	TelemetrySDKNameKey                  = semconv.TelemetrySDKNameKey
	TelemetrySDKVersionKey               = semconv.TelemetrySDKVersionKey
	TimeUnixNanoKey                      = attribute.Key("time_unix_nano")
	URLDomainKey                         = semconv.URLDomainKey
	URLFullKey                           = semconv.URLFullKey
	URLOriginalKey                       = semconv.URLOriginalKey
	UserIDKey                            = semconv.UserIDKey
	UserEmailKey                         = semconv.UserEmailKey
	UserRolesKey                         = semconv.UserRolesKey

	RequestAuthAccountTypeKey            = attribute.Key("req.auth_account_type")
	RequestAuthAPIKeyIDKey               = attribute.Key("req.auth_api_key_id")
	RequestAuthOrganizationIDKey         = attribute.Key("req.auth_organization_id")
	RequestAuthOrganizationSlugKey       = attribute.Key("req.auth_organization_slug")
	RequestAuthProjectIDKey              = attribute.Key("req.auth_project_id")
	RequestAuthProjectSlugKey            = attribute.Key("req.auth_project_slug")
	RequestAuthSchemeSessionKey          = attribute.Key("req.auth_scheme_session")
	RequestAuthSchemeProjectKey          = attribute.Key("req.auth_scheme_project")
	RequestAuthSchemeAPIKeyKey           = attribute.Key("req.auth_scheme_api_key")
	RequestAuthUserEmailKey              = attribute.Key("req.auth_user_email")
	RequestAuthUserIDKey                 = attribute.Key("req.auth_user_id")
	RequestAuthUserExternalIDKey         = attribute.Key("req.auth_external_user_id")
	RequestAuthSchemeAPIKeyErrorKey      = attribute.Key("req.auth_api_key_error")
	RequestAuthSchemeSessionErrorKey     = attribute.Key("req.auth_session_error")
	RequestAuthSchemeProjectSlugErrorKey = attribute.Key("req.auth_project_slug_error")
	RequestCustomDomainIDKey             = attribute.Key("req.custom_domain_id")
	RequestCustomDomainNameKey           = attribute.Key("req.custom_domain_name")

	// UserAttributesKey and UserGroupsKey carry the denormalized WorkOS
	// Directory Sync snapshot stamped onto telemetry logs at write time.
	UserAttributesKey = attribute.Key("user.attributes")
	UserGroupsKey     = attribute.Key("user.groups")

	ActualKey    = attribute.Key("actual")
	EventKey     = attribute.Key("event")
	ErrorTypeKey = attribute.Key("error.type")
	ExpectedKey  = attribute.Key("expected")
	NameKey      = attribute.Key("name")
	ReasonKey    = attribute.Key("reason")
	ValueKey     = attribute.Key("value")

	StripeErrorCodeKey      = attribute.Key("stripe.error.code")
	StripeWebhookEventIDKey = attribute.Key("stripe.webhook.event_id")

	SpanIDKey                    = attribute.Key("span.id")
	SpanParentIDKey              = attribute.Key("span.parent_id")
	TraceIDKey                   = attribute.Key("trace.id")
	OTelSpanNameKey              = attribute.Key("otel.span.name")
	OTelSpanKindKey              = attribute.Key("otel.span.kind")
	OTelSpanStatusCodeKey        = attribute.Key("otel.span.status_code")
	OTelSpanStartTimeUnixNanoKey = attribute.Key("otel.span.start_time_unix_nano")
	OTelSpanEndTimeUnixNanoKey   = attribute.Key("otel.span.end_time_unix_nano")
	OTelSpanDurationMSKey        = attribute.Key("otel.span.duration_ms")
	OTelScopeNameKey             = attribute.Key("otel.scope.name")
	OTelScopeVersionKey          = attribute.Key("otel.scope.version")
	LogSeverityKey               = attribute.Key("gram.log.severity_text")
	LogBodyKey                   = attribute.Key("gram.log.body")
	DataDogGitCommitSHAKey       = attribute.Key("git.commit.sha")
	DataDogGitRepoURLKey         = attribute.Key("git.repository_url")
	DataDogTraceIDKey            = attribute.Key("dd.trace_id")
	DataDogSpanIDKey             = attribute.Key("dd.span_id")

	FlyAppNameKey    = attribute.Key("fly.app.name")
	FlyOrgIDKey      = attribute.Key("fly.org.id")
	FlyOrgSlugKey    = attribute.Key("fly.org.slug")
	FlyMachineIDsKey = attribute.Key("fly.machine_ids")

	GoaServiceKey = attribute.Key("goa.service")
	GoaMethodKey  = attribute.Key("goa.method")

	TemporalNamespaceNameKey = attribute.Key("temporal.namespace.name")
	TemporalTaskQueueNameKey = attribute.Key("temporal.taskqueue.name")
	TemporalWorkerIDKey      = attribute.Key("temporal.worker.id")
	TemporalActivityIDKey    = attribute.Key("temporal.activity.id")
	TemporalActivityTypeKey  = attribute.Key("temporal.activity.type")
	TemporalAttemptKey       = attribute.Key("temporal.attempt")
	TemporalWorkflowTypeKey  = attribute.Key("temporal.workflow.type")
	TemporalWorkflowIDKey    = attribute.Key("temporal.workflow.id")
	TemporalRunIDKey         = attribute.Key("temporal.run.id")

	AuthAccountTypeKey       = attribute.Key("gram.auth.account_type")
	AuthAPIKeyIDKey          = attribute.Key("gram.auth.api_key.id")
	AuthOrganizationIDKey    = attribute.Key("gram.auth.organization_id")
	AuthOrganizationSlugKey  = attribute.Key("gram.auth.organization_slug")
	AuthProjectIDKey         = attribute.Key("gram.auth.project_id")
	AuthProjectSlugKey       = attribute.Key("gram.auth.project_slug")
	AuthSchemeKey            = attribute.Key("gram.auth.scheme")
	AuthUserEmailKey         = attribute.Key("gram.auth.user_email")
	AuthUserIDKey            = attribute.Key("gram.auth.user_id")
	AuthUserExternalIDKey    = attribute.Key("gram.auth.external_user_id")
	AuthImpersonatorEmailKey = attribute.Key("gram.auth.impersonator_email")
	// AuthAuthenticationMethodKey is WorkOS's method for a sign-in, e.g. "SSO".
	AuthAuthenticationMethodKey = attribute.Key("gram.auth.authentication_method")
	// AuthSignInFlowKey names the flow that exchanged a WorkOS code:
	// "dashboard" or "mcp_authorize".
	AuthSignInFlowKey = attribute.Key("gram.auth.sign_in_flow")
	// AuthWorkOSSessionFingerprintKey is a short one-way digest of a WorkOS
	// session id, enough to tell whether two flows shared a session.
	AuthWorkOSSessionFingerprintKey = attribute.Key("gram.auth.workos_session_fingerprint")
	// SignInRecordOutcomeKey is how a WorkOS code exchange resolved to a
	// sign-in row.
	SignInRecordOutcomeKey = attribute.Key("gram.sign_in.record_outcome")
	// SignInRevokeReasonKey is why sign-ins were revoked.
	SignInRevokeReasonKey = attribute.Key("gram.sign_in.revoke_reason")
	// SignInDeliveryKindKey is what a revocation delivery pushes.
	SignInDeliveryKindKey = attribute.Key("gram.sign_in.delivery_kind")

	TopicProtoNameKey        = attribute.Key("gram.topic.proto_name")
	SubscriptionProtoNameKey = attribute.Key("gram.subscription.proto_name")
	SubscriberBatchSizeKey   = attribute.Key("gram.subscriber.batch_size")

	AssetIDKey  = attribute.Key("gram.asset.id")
	AssetURLKey = attribute.Key("gram.asset.url")
	// Personal-account tracking. These are stamped by hook/OTEL ingest and
	// materialized into ClickHouse columns of the same suffix (provider,
	// external_org_id, account_type) for org-level usage dashboards.
	// account_email is the AI account's own (observed) email, kept separate
	// from user.email — the authenticated actor — so adopting cached
	// attribution never rewrites the canonical user identity; it has no
	// materialized column yet.
	ProviderKey          = attribute.Key("gram.provider")
	ExternalOrgIDKey     = attribute.Key("gram.external_org_id")
	AccountTypeKey       = attribute.Key("gram.account_type")
	BillingModeKey       = attribute.Key("gram.billing_mode")
	DeviceIDKey          = attribute.Key("gram.device_id")
	AccountEmailKey      = attribute.Key("gram.account_email")
	ChatIDKey            = attribute.Key("gram.chat.id")
	ChatExternalIDKey    = attribute.Key("gram.chat.external_id")
	ChatContentPartIDKey = attribute.Key("gram.chat.content_part_id")
	MessageIDKey         = attribute.Key("gram.message.id")
	// Chat-analysis score event attributes: stamped on the synthetic
	// chat_analysis:work_units:score telemetry rows the chat analysis
	// publisher emits once per scored session, and read back by
	// attribute_metrics_summaries_mv's work-units measures.
	ChatAnalysisWorkUnitsKey    = attribute.Key("gram.chat_analysis.work_units")
	ChatAnalysisScoredCostKey   = attribute.Key("gram.chat_analysis.scored_cost")
	ChatAnalysisScoredTokensKey = attribute.Key("gram.chat_analysis.scored_tokens")
	MCPRegistryIDKey            = attribute.Key("gram.mcp_registry.id")
	MCPRegistryURLKey           = attribute.Key("gram.mcp_registry.url")
	MCPApprovalRequestIDKey     = attribute.Key("gram.mcp_approval.request_id")
	ExternalMCPIDKey            = attribute.Key("gram.external_mcp.id")
	ExternalMCPNameKey          = attribute.Key("gram.external_mcp.name")
	URLKey                      = attribute.Key("url")
	CacheKeyKey                 = attribute.Key("gram.cache.key")
	CacheNamespaceKey           = attribute.Key("gram.cache.namespace")

	// CIMDOriginKey is the host of a Client ID Metadata Document URL — the
	// per-metadata-host dimension on cimd.fetch.* metrics. Attacker-influenced
	// on the unauthenticated OAuth surface, so it is deliberately omitted for
	// client_ids rejected before a fetch establishes an origin.
	//
	// CIMD admission control (AIS-371) bounds this dimension only for issuers
	// in "presets" mode, where a fetch happens solely for catalog or custom
	// URLs. Issuers in "open" mode still fetch arbitrary attacker-supplied
	// origins. Admission denials deliberately carry NO origin attribute: a
	// denial costs no fetch and no timeout, so tagging it by host would
	// reintroduce the unbounded dimension at far higher throughput than the
	// fetch path it replaced.
	CIMDOriginKey = attribute.Key("gram.cimd.origin")

	// CIMDValidationReasonKey is the machine-readable reason a Client ID
	// Metadata Document (or its client_id URL) failed validation — the
	// per-reason dimension on cimd.validation.failures.
	CIMDValidationReasonKey = attribute.Key("gram.cimd.validation_reason")

	// CIMDCrossOriginRedirectOriginsKey lists the origins of a validated
	// Client ID Metadata Document's non-loopback redirect_uris that differ
	// from the client_id URL's origin. Log-only: the origins are
	// attacker-chosen on the unauthenticated OAuth surface, so they never
	// become metric labels — the cimd.redirect_uris.cross_origin counter
	// carries only the bounded client_id origin.
	CIMDCrossOriginRedirectOriginsKey = attribute.Key("gram.cimd.cross_origin_redirect_origins")

	// CIMDAdmissionModeKey is the effective per-issuer CIMD admission policy
	// ("disabled", "presets", "open", and "reporting" on rows that predate
	// the open default) — the low-cardinality dimension on
	// cimd.admission.decisions. Operator-chosen, never attacker-influenced.
	CIMDAdmissionModeKey = attribute.Key("gram.cimd.admission_mode")

	// CIMDAdmissionOutcomeKey is the machine-readable admission decision on
	// cimd.admission.decisions. Admissions carry the reason they were
	// admitted rather than a bare "admitted", so the values are
	// "admitted_open", "admitted_open_not_listed",
	// "admitted_open_oversized", "admitted_catalog_exact",
	// "admitted_catalog_pattern", "admitted_custom",
	// "admitted_platform_assistant", "denied_disabled",
	// "denied_not_listed", "denied_oversized", and "denied_unknown_mode".
	// Chart the admitted_* values as a group; there is no single value
	// meaning "admitted".
	//
	// "admitted_platform_assistant" is a document Speakeasy publishes for one of
	// its own assistants, admitted on every issuer that accepts CIMD at all
	// and recorded under whichever mode that issuer runs.
	//
	// "admitted_open_not_listed" is the catalog-gap signal on an issuer that
	// refuses nobody: the client got in, and no rule anywhere covered it.
	// Alert on it alongside "denied_not_listed".
	CIMDAdmissionOutcomeKey = attribute.Key("gram.cimd.admission_outcome")

	// CIMDCandidateOutcomeKey is what happened to one candidate write on
	// cimd.candidates.writes: "recorded", "capped" (the issuer is at its
	// pending cap or no longer exists), "dropped" (too many writes in
	// flight), or "failed".
	CIMDCandidateOutcomeKey = attribute.Key("gram.cimd.candidate_outcome")

	// DCRRegistrationOutcomeKey is the outcome of one RFC 7591 Dynamic Client
	// Registration request, the per-outcome dimension on dynamic client
	// registration metrics: "registered", "invalid", "malformed", "error",
	// "rate_limited", "denied_disabled", and "denied_redirect_host".
	DCRRegistrationOutcomeKey = attribute.Key("gram.dcr.registration_outcome")

	// DCRRegistrationReasonKey is the bounded reason behind a dynamic client
	// registration outcome other than "registered" and "rate_limited", which
	// carry none: the malformation ("content_type", "body_too_large",
	// "invalid_json"), the RFC 7591 error code of an invalid request
	// ("invalid_client_metadata", "invalid_redirect_uri", or "other" for any
	// other code), "disabled" for a refusal by admission policy,
	// "redirect_host" for a refusal by the issuer's redirect host policy, or
	// "internal" and "canceled" for an error.
	DCRRegistrationReasonKey = attribute.Key("gram.dcr.registration_reason")

	// DCRAdmissionModeKey is a user session issuer's stored dynamic client
	// registration admission mode, logged when the stored value is not one
	// the application recognizes. Operator-chosen, never attacker-influenced.
	DCRAdmissionModeKey = attribute.Key("gram.dcr.admission_mode")

	// JWKSOriginKey is the host of a remote JWK Set URL — the per-key-host
	// dimension on jwks.fetch.* metrics. Omitted for inline key sets, which
	// have no fetch and no origin.
	JWKSOriginKey = attribute.Key("gram.jwks.origin")

	// JWKSValidationReasonKey is the machine-readable reason a fetched or
	// stored JWK Set was rejected — the per-reason dimension on
	// jwks.validation.failures.
	JWKSValidationReasonKey = attribute.Key("gram.jwks.validation_reason")

	ComponentKey                        = attribute.Key("gram.component")
	DBDeletedRowsCountKey               = attribute.Key("gram.db.deleted_rows_count")
	DBUpdatedRowsCountKey               = attribute.Key("gram.db.updated_rows_count")
	DeploymentIDKey                     = attribute.Key("gram.deployment.id")
	DeploymentFunctionsAccessIDKey      = attribute.Key("gram.deployment.functions.access_id")
	DeploymentFunctionsIDKey            = attribute.Key("gram.deployment.functions.id")
	DeploymentFunctionsNameKey          = attribute.Key("gram.deployment.functions.name")
	DeploymentFunctionsSlugKey          = attribute.Key("gram.deployment.functions.slug")
	DeploymentOpenAPIIDKey              = attribute.Key("gram.deployment.openapi.id")
	DeploymentOpenAPINameKey            = attribute.Key("gram.deployment.openapi.name")
	DeploymentOpenAPIParserKey          = attribute.Key("gram.deployment.openapi_parser")
	DeploymentOpenAPISlugKey            = attribute.Key("gram.deployment.openapi.slug")
	DeploymentStatusKey                 = attribute.Key("gram.deployment.status")
	EnvironmentIDKey                    = attribute.Key("gram.environment.id")
	EnvironmentSlugKey                  = attribute.Key("gram.environment.slug")
	EnvVarNameKey                       = attribute.Key("gram.envvar.name")
	EventSourceKey                      = attribute.Key("gram.event.source")
	EventURNKey                         = attribute.Key("gram.event.urn")
	FilterExpressionKey                 = attribute.Key("gram.filter.src")
	TriggerCorrelationIDKey             = attribute.Key("gram.trigger.correlation_id")
	TriggerDefinitionSlugKey            = attribute.Key("gram.trigger.definition_slug")
	TriggerDeliveryStatusKey            = attribute.Key("gram.trigger.delivery_status")
	TriggerEventIDKey                   = attribute.Key("gram.trigger.event_id")
	TriggerInstanceIDKey                = attribute.Key("gram.trigger.instance_id")
	TriggerTargetKindKey                = attribute.Key("gram.trigger.target.kind")
	TriggerTargetRefKey                 = attribute.Key("gram.trigger.target.ref")
	AssistantIDKey                      = attribute.Key("gram.assistant.id")
	AssistantThreadIDKey                = attribute.Key("gram.assistant.thread_id")
	AssistantEventIDKey                 = attribute.Key("gram.assistant.event_id")
	AssistantAttemptKey                 = attribute.Key("gram.assistant.attempt")
	AssistantRuntimeIDKey               = attribute.Key("gram.assistant.runtime_id")
	AssistantRuntimeBackendKey          = attribute.Key("gram.assistant.runtime_backend")
	AssistantPhaseKey                   = attribute.Key("gram.assistant.phase")
	AssistantColdStartKey               = attribute.Key("gram.assistant.cold_start")
	AssistantAppCreatedKey              = attribute.Key("gram.assistant.app_created")
	AssistantSetupFailureClassKey       = attribute.Key("gram.assistant.setup_failure_class")
	AssistantTurnOutcomeKey             = attribute.Key("gram.assistant.turn_outcome")
	AssistantServerIPKey                = attribute.Key("gram.assistant.server_ip")
	AssistantImageRecycleKey            = attribute.Key("gram.assistant.image_recycle")
	AssistantImageDesiredKey            = attribute.Key("gram.assistant.image_desired")
	AssistantImageActualKey             = attribute.Key("gram.assistant.image_actual")
	ChatModelKey                        = attribute.Key("gram.chat.model")
	ChatToolCountKey                    = attribute.Key("gram.chat.tool_count")
	ChatToolNamesKey                    = attribute.Key("gram.chat.tool_names")
	FlyAppInternalIDKey                 = attribute.Key("gram.fly.app_id")
	FunctionIDKey                       = attribute.Key("gram.function.id")
	FunctionsBackendKey                 = attribute.Key("gram.functions.backend")
	FunctionsManifestVersionKey         = attribute.Key("gram.functions.manifest_version")
	FunctionsRunnerImageKey             = attribute.Key("gram.functions.runner_image")
	FunctionsRunnerVersionKey           = attribute.Key("gram.functions.runner_version")
	FunctionsRuntimeKey                 = attribute.Key("gram.functions.runtime")
	HTTPEncodingStyleKey                = attribute.Key("gram.http.encoding.style")
	HTTPHeaderAliasNameKey              = attribute.Key("gram.http.header_alias.name")
	HTTPHeaderAliasFormKey              = attribute.Key("gram.http.header_alias.form")
	HTTPParamNameKey                    = attribute.Key("gram.http.param.name")
	HTTPParamValueKey                   = attribute.Key("gram.http.param.value")
	HTTPResponseExternalKey             = attribute.Key("gram.http.response.external")
	HTTPResponseFilteredKey             = attribute.Key("gram.http.response.filtered")
	HTTPStatusCodePatternKey            = attribute.Key("gram.http.status_code_pattern")
	HTTPStreamEndReasonKey              = attribute.Key("gram.http.stream.end_reason") // closed set of httpstream.EndReason values
	IngressNameKey                      = attribute.Key("gram.ingress.name")
	IngressPresentKey                   = attribute.Key("gram.ingress.present")
	CustomDomainProvisionerKindKey      = attribute.Key("gram.custom_domain.provisioner.kind")
	NetworkSurfaceKey                   = attribute.Key("gram.network.surface")
	NetworkIngressIDKey                 = attribute.Key("gram.network_ingress.id")
	NetworkIngressOperationKey          = attribute.Key("gram.network_ingress.operation")
	InternalSessionIssuerOperationKey   = attribute.Key("gram.internal_session_issuer.operation")
	InternalSessionIssuerPauseReasonKey = attribute.Key("gram.internal_session_issuer.pause_reason")
	NetworkIngressResultKey             = attribute.Key("gram.network_ingress.result")
	NetworkIngressReasonKey             = attribute.Key("gram.network_ingress.reason")
	NetworkIngressErrorCodeKey          = attribute.Key("gram.network_ingress.error_code")

	TailnetGatewaySlotKey         = attribute.Key("gram.tailnet_gateway.slot")
	TailnetGatewayTsnetPortKey    = attribute.Key("gram.tailnet_gateway.tsnet_port")
	TailnetGatewayNodeStatusKey   = attribute.Key("gram.tailnet_gateway.node_status")
	TailnetGatewayOperationKey    = attribute.Key("gram.tailnet_gateway.operation")
	TailnetGatewayResultKey       = attribute.Key("gram.tailnet_gateway.result")
	TailnetGatewayIdentityKindKey = attribute.Key("gram.tailnet_gateway.identity_kind")
	NetworkIngressDurationKey     = attribute.Key("gram.network_ingress.operation.duration")

	CustomDomainHealthStatusKey         = attribute.Key("gram.custom_domain.health.status")
	CustomDomainHealthIssueKey          = attribute.Key("gram.custom_domain.health.issue")
	CustomDomainDNSRoutingMethodKey     = attribute.Key("gram.custom_domain.dns.routing_method")
	CustomDomainNotifyRecipientCountKey = attribute.Key("gram.custom_domain.notify.recipient_count")
	CustomDomainLegacyReconcileCountKey = attribute.Key("gram.custom_domain.legacy_reconcile_count")
	AccessRequestIDKey                  = attribute.Key("gram.access_request.id")
	AccessRequestScopeKey               = attribute.Key("gram.access_request.scope")
	AccessRequestAdminCountKey          = attribute.Key("gram.access_request.admin_count")
	AccessRequestSentCountKey           = attribute.Key("gram.access_request.sent_count")
	AccessRequestRecipientUserIDKey     = attribute.Key("gram.access_request.recipient_user_id")
	McpMethodKey                        = attribute.Key("gram.mcp.method")
	// McpRequestedProtocolVersionKey is the MCP protocol revision a client
	// asked for in its `initialize` request params, before any negotiation.
	// Only the handshake-based revisions (2025-11-25 and earlier) have this
	// concept: 2026-07-28 removed `initialize`, so requests from clients on
	// that revision carry only McpNegotiatedProtocolVersionKey.
	McpRequestedProtocolVersionKey = attribute.Key("gram.mcp.requested_protocol_version")
	// McpNegotiatedProtocolVersionKey is the MCP protocol revision actually in
	// effect for a request. Under the handshake-based revisions this is what
	// the serving side answered at `initialize` — which on Speakeasy's own hosted
	// and platform paths is the surface's mcpversions.Served* constant,
	// answered unconditionally regardless of what the client asked for, and on
	// the proxy paths is whatever the upstream server answered. Under
	// 2026-07-28 there is no negotiation at all and the value is simply what
	// the client declared on this request.
	//
	// Sourced from the `MCP-Protocol-Version` header where present (it carries
	// the negotiated value per the Streamable HTTP transport spec, and mirrors
	// the `io.modelcontextprotocol/protocolVersion` `_meta` key under
	// 2026-07-28), otherwise from the observed `initialize` response.
	McpNegotiatedProtocolVersionKey = attribute.Key("gram.mcp.negotiated_protocol_version")
	// McpSurfaceKey is the inbound MCP serving surface: "hosting" for the
	// third-party-facing /mcp/{slug} path (all backends), or
	// "platform" for the assistant-token-only /platform/mcp/{toolsetSlug} path.
	McpSurfaceKey = attribute.Key("gram.mcp.surface")
	// McpRejectionReasonKey is the bounded reason an inbound MCP request was
	// rejected before dispatch: "authentication" for the Session OAuth gate
	// (whose detail stays on gram.oauth.failure_reason), or the request
	// validation failure class such as "header_mismatch".
	McpRejectionReasonKey = attribute.Key("gram.mcp.rejection_reason")
	// McpGatewayCallerKindKey is the bounded principal class evaluated by gateway admission.
	McpGatewayCallerKindKey = attribute.Key("gram.mcp.gateway.caller_kind")
	// McpGatewayTypeKey is the bounded gateway policy type evaluated by admission.
	McpGatewayTypeKey = attribute.Key("gram.mcp.gateway.type")
	// McpGatewayRefusalReasonKey is the bounded policy reason a caller was refused.
	McpGatewayRefusalReasonKey = attribute.Key("gram.mcp.gateway.refusal_reason")
	// AgentIDKey identifies an agent on telemetry that intentionally reports per-agent usage.
	AgentIDKey = attribute.Key("gram.agent.id")
	// McpSkillOriginKey is the bounded origin of a skill served over MCP:
	// "distribution" for a managed skill linked to the MCP surface, or
	// "embedded" for a reviewed skill compiled into the platform toolset.
	// Never a skill name or identifier.
	McpSkillOriginKey = attribute.Key("gram.mcp.skill.origin")
	// McpSkillResourceKey is the bounded kind of skill file a skill://
	// resources/read served: "supporting_file" for a file beside SKILL.md.
	// SKILL.md reads omit it. Never a path or skill identifier.
	McpSkillResourceKey = attribute.Key("gram.mcp.skill.resource")
	// McpSkillPinConflictCountKey is how many pinned skill links lost to a
	// different pinned version when one MCP surface resolved a skill linked
	// several times.
	McpSkillPinConflictCountKey = attribute.Key("gram.mcp.skill.pin_conflict_count")
	// McpSkillIDKey is the managed skill a skill:// resources/read served.
	McpSkillIDKey = attribute.Key("gram.mcp.skill.id")
	// McpSkillVersionIDKey is the skill version whose content a skill://
	// resources/read served.
	McpSkillVersionIDKey = attribute.Key("gram.mcp.skill.version_id")
	// McpSkillDigestKey is the SEP-2640 digest ("sha256:<hex>") of the
	// content a skill:// resources/read served.
	McpSkillDigestKey = attribute.Key("gram.mcp.skill.digest")
	// McpSkillTargetKindKey is the kind of MCP surface a skill resolution
	// served: "mcp_server", "meta_mcp_server" or "organization_gateway".
	McpSkillTargetKindKey = attribute.Key("gram.mcp.skill.target_kind")
	// McpSkillTargetIDKey is the id of the stored MCP surface a skill
	// resolution served, or the nil UUID for a row-less surface.
	McpSkillTargetIDKey = attribute.Key("gram.mcp.skill.target_id")
	// AIToolTargetIDKey is the AI scan target id a gateway block resolved to.
	AIToolTargetIDKey = attribute.Key("gram.ai_tool.target_id")
	// AIToolBlockMatchKey is how a gateway block found its target: "live" for a
	// target the catalog admits, "last_known" for a removed or disabled document.
	AIToolBlockMatchKey = attribute.Key("gram.ai_tool.block_match")
	// McpKillswitchSurfaceKey is the kill-switch enforcement surface a covered
	// MCP tools/call reached: "hosted" or "private_proxy".
	McpKillswitchSurfaceKey = attribute.Key("gram.mcp.killswitch.surface")
	// McpKillswitchIdentityClassKey is the bounded kill-switch identity
	// coverage class of a covered MCP tools/call. Never a user identifier.
	McpKillswitchIdentityClassKey = attribute.Key("gram.mcp.killswitch.identity_class")
	// McpKillswitchResourceClassKey is the bounded kill-switch resource
	// coverage class of a covered MCP tools/call. Never a server identifier.
	McpKillswitchResourceClassKey = attribute.Key("gram.mcp.killswitch.resource_class")
	McpRequestedTagsKey           = attribute.Key("gram.mcp.requested_tags")
	McpToolsReturnedKey           = attribute.Key("gram.mcp.tools_returned")
	McpToolsFilteredKey           = attribute.Key("gram.mcp.tools_filtered")
	McpServerIDKey                = attribute.Key("gram.mcp_server.id")
	McpServerIDsKey               = attribute.Key("gram.mcp_server.ids")
	McpServerSlugKey              = attribute.Key("gram.mcp_server.slug")
	McpEndpointIDKey              = attribute.Key("gram.mcp_endpoint.id")
	MetaMcpServerIDKey            = attribute.Key("gram.meta_mcp_server.id")
	MetaMemberBackendKey          = attribute.Key("gram.meta.member.backend")
	MetaDispatchOutcomeKey        = attribute.Key("gram.meta.dispatch.outcome")
	McpURLKey                     = attribute.Key("gram.mcp.url")
	McpSessionSubjectKey          = attribute.Key("gram.mcp.session_subject")

	// Gateway consent diagnostics contain IDs and comparison results only,
	// never credentials, configuration hashes, or captured tool definitions.
	McpConsentMemberProjectIDKey = attribute.Key("gram.mcp.consent.member_project_id")
	McpConsentCatalogIDKey       = attribute.Key("gram.mcp.consent.catalog_id")
	McpConsentDiscoveryModeKey   = attribute.Key("gram.mcp.consent.discovery_mode")
	McpConsentCatalogModeKey     = attribute.Key("gram.mcp.consent.catalog_mode")
	McpConsentExecuteKey         = attribute.Key("gram.mcp.consent.execute")
	McpConsentComparisonsKey     = attribute.Key("gram.mcp.consent.comparisons")
	McpConsentExpiresAtKey       = attribute.Key("gram.mcp.consent.expires_at")

	// McpClientNameKey / McpClientVersionKey carry the MCP caller's
	// self-reported identity from the initialize handshake (or the
	// per-request _meta hint). Untrusted client input: attribution only,
	// never authorization.
	McpClientNameKey              = attribute.Key("gram.mcp.client.name")
	McpClientVersionKey           = attribute.Key("gram.mcp.client.version")
	ToolVariationsGroupIDKey      = attribute.Key("gram.tool_variations_group.id")
	MetricNameKey                 = attribute.Key("gram.metric.name")
	MimeTypeKey                   = attribute.Key("mime.type")
	OAuthAuthorizationEndpointKey = attribute.Key("gram.oauth.authorization_endpoint")
	OAuthClientIDKey              = attribute.Key("gram.oauth.client_id")
	OAuthClientNameKey            = attribute.Key("gram.oauth.client_name")
	OAuthClientSecretGeneratedKey = attribute.Key("gram.oauth.client_secret_generated")
	// OAuthErrorKey / OAuthErrorDescriptionKey carry the `error` /
	// `error_description` parameters from RFC 6749 / RFC 7591 error responses
	// — the ones Speakeasy emits across DCR registration, /authorize, /token, and
	// /revoke, and the ones the inbound sign-in IdP or an outbound authorization
	// server answers Speakeasy with (IdP and outbound sign-in callbacks, token
	// refresh).
	OAuthErrorKey               = attribute.Key("gram.oauth.error")
	OAuthForwardedClientNameKey = attribute.Key("gram.oauth.forwarded_client_name")
	OAuthErrorDescriptionKey    = attribute.Key("gram.oauth.error_description")
	OAuthFailureReasonKey       = attribute.Key("gram.oauth.failure_reason")
	// OAuthFlowIDKey is the stable correlation identifier for a single
	// user-facing OAuth flow. Minted once at /authorize and threaded through
	// every handler in the flow (idp_callback, consent, token) so the whole
	// chain can be reconstructed from one log filter. Distinct from the
	// AuthnChallengeState cache-key ID, which idp_callback rotates.
	OAuthFlowIDKey = attribute.Key("gram.oauth.flow_id")
	// OAuthFlowStageKey is the coarse, low-cardinality stage at which an OAuth
	// flow terminated (see the oauthFlowStage enum in the mcp package). Used
	// as a metric dimension on oauth.flow.failed and in failure logs.
	OAuthFlowStageKey = attribute.Key("gram.oauth.flow_stage")
	OAuthGrantKey     = attribute.Key("gram.oauth.grant")
	OAuthIssuerKey    = attribute.Key("gram.oauth.issuer")

	// OAuthResponseIssuerKey is the RFC 9207 iss value an authorization server returned on its redirect. It is untrusted input, so callers truncate it.
	OAuthResponseIssuerKey = attribute.Key("gram.oauth.response_issuer")

	// OAuthIDJAGOutcomeKey is an ID-JAG token exchange's outcome: accepted, rejected, or error for an unexpected server failure.
	OAuthIDJAGOutcomeKey = attribute.Key("gram.oauth.id_jag.outcome")

	// OAuthIDJAGRejectionReasonKey is the bounded reason an ID-JAG token exchange was rejected.
	OAuthIDJAGRejectionReasonKey = attribute.Key("gram.oauth.id_jag.rejection_reason")

	// OAuthIDJAGResourceSourceKey is where a shared token endpoint took an ID-JAG exchange's target MCP server from when neither the request nor the assertion named it.
	OAuthIDJAGResourceSourceKey = attribute.Key("gram.oauth.id_jag.resource_source")

	// OAuthAssertionAudienceKey records which accepted audience form a verified client assertion carried.
	OAuthAssertionAudienceKey = attribute.Key("gram.oauth.assertion_audience")

	// OAuthExpectedAudienceKey records the audience Speakeasy required of an upstream JWT access token.
	OAuthExpectedAudienceKey = attribute.Key("gram.oauth.expected_audience")

	// OAuthTokenAudienceKey records the aud values an upstream JWT access token carried.
	OAuthTokenAudienceKey = attribute.Key("gram.oauth.token_audience")

	// IssuedAssertionIDKey is the jti of an assertion Speakeasy's own issuer signed.
	IssuedAssertionIDKey = attribute.Key("gram.issued_assertion.jti")
	// IssuedAssertionAudienceKey is the aud of an assertion Speakeasy's own issuer signed.
	IssuedAssertionAudienceKey = attribute.Key("gram.issued_assertion.audience")
	// IssuedAssertionKeyIDKey is the kid that signed an assertion from Speakeasy's own issuer.
	IssuedAssertionKeyIDKey = attribute.Key("gram.issued_assertion.kid")

	// OAuthRefreshTokenRotatedKey records whether an upstream refresh grant returned a new refresh token.
	OAuthRefreshTokenRotatedKey = attribute.Key("gram.oauth.refresh_token_rotated")

	// OAuthRefreshTokenLifetimeKey records the refresh-token lifetime in seconds an upstream reported, when it reported one.
	OAuthRefreshTokenLifetimeKey = attribute.Key("gram.oauth.refresh_token_lifetime_seconds")

	// OAuthAssertionExpiresAtKey records a verified client assertion's expiry.
	OAuthAssertionExpiresAtKey = attribute.Key("gram.oauth.assertion_expires_at")

	// OAuthDeclaredAuthMethodKey records the token_endpoint_auth_method a client metadata document declares.
	OAuthDeclaredAuthMethodKey = attribute.Key("gram.oauth.declared_auth_method")

	// OAuthRefreshTriggerKey names which caller initiated an upstream remote
	// session refresh: a lazy MCP request, the scheduled worker sweep, or a
	// manual consent-page or admin action. Used as a metric dimension on
	// gram.remote_session.upstream_refresh.
	OAuthRefreshTriggerKey = attribute.Key("gram.oauth.refresh_trigger")

	// OAuthStoredTokenKey names which stored outbound token, access or
	// refresh, could not be decrypted.
	OAuthStoredTokenKey = attribute.Key("gram.oauth.stored_token")

	// EncryptionKeyFingerprintKey is the first characters of the SHA-256 of
	// the encryption key a process holds, so pods with different keys can be
	// told apart without revealing the key.
	EncryptionKeyFingerprintKey = attribute.Key("gram.encryption.key_fingerprint")

	// PartitionKey is the Speakeasy partition (an independent production
	// deployment, such as us or eu) that emitted the telemetry.
	PartitionKey = attribute.Key("gram.partition")

	// OrgEncryptionUseCaseKey is the organization encryption use case a value
	// or key belongs to, such as oauth-session-tokens.
	OrgEncryptionUseCaseKey = attribute.Key("gram.orgencryption.use_case")

	// OrgEncryptionTransitionStateKey is an organization's transition state
	// for one use case: platform_key, dual_write or org_kms.
	OrgEncryptionTransitionStateKey = attribute.Key("gram.orgencryption.transition_state")

	// OrgEncryptionErrorCodeKey is the ENC-* code of a platform-key
	// decryption failure. It never carries the value or ciphertext.
	OrgEncryptionErrorCodeKey = attribute.Key("gram.orgencryption.error_code")

	// OrgEncryptionMismatchedCountKey counts values whose two copies did not
	// match during verification.
	OrgEncryptionMismatchedCountKey = attribute.Key("gram.orgencryption.mismatched_count")

	// OrgEncryptionUnopenableCountKey counts organization-key copies that did
	// not open during verification.
	OrgEncryptionUnopenableCountKey = attribute.Key("gram.orgencryption.unopenable_count")

	// OrgEncryptionSourceColumnKey is the "table.column" of the platform-key
	// copy a count or event is about, such as
	// slack_directory_connections.credentials_encrypted.
	OrgEncryptionSourceColumnKey = attribute.Key("gram.orgencryption.source_column")

	// OrgEncryptionStragglerKindKey says whether a platform-key copy found
	// after clearing stood alone or beside an organization-key copy.
	OrgEncryptionStragglerKindKey = attribute.Key("gram.orgencryption.straggler_kind")

	// OrgEncryptionPlatformOnlyCountKey counts platform-key copies cleared
	// with no organization-key copy beside them.
	OrgEncryptionPlatformOnlyCountKey = attribute.Key("gram.orgencryption.platform_only_count")

	// OrgEncryptionBesideOrgCopyCountKey counts platform-key copies cleared
	// beside an organization-key copy.
	OrgEncryptionBesideOrgCopyCountKey = attribute.Key("gram.orgencryption.beside_org_copy_count")

	// OAuthValidationTriggerKey names which caller presented a stored remote
	// session credential to its upstream: the consent page's Verify, the
	// connect callback, or the idle keepalive re-check. Used as a metric
	// dimension on gram.remote_session.validation.
	OAuthValidationTriggerKey = attribute.Key("gram.oauth.validation_trigger")

	// OAuthIssuerMetadataRefreshReasonKey names why an outbound session issuer's
	// metadata was refreshed: the on-use cadence or an upstream signal that the
	// stored endpoints drifted. Used as a metric dimension on
	// gram.remote_session_issuer.metadata_refresh.
	OAuthIssuerMetadataRefreshReasonKey = attribute.Key("gram.oauth.issuer_metadata_refresh_reason")

	// OAuthIssuerDiscoveryCallerKey names the code path that ran issuer
	// metadata discovery. Used as a metric dimension on
	// gram.oauth.issuer_discovery.probe.
	OAuthIssuerDiscoveryCallerKey = attribute.Key("gram.oauth.issuer_discovery.caller")

	// OAuthIssuerDiscoveryModeKey names the discovery mode: which well-known
	// URL families, schemes and failure rule the caller allows.
	OAuthIssuerDiscoveryModeKey = attribute.Key("gram.oauth.issuer_discovery.mode")

	// OAuthIssuerDiscoveryURLFamilyKey names the well-known location a probe
	// used, such as rfc8414_path_inserted or origin_root.
	OAuthIssuerDiscoveryURLFamilyKey = attribute.Key("gram.oauth.issuer_discovery.url_family")

	// OAuthIssuerDiscoveryLoopbackHTTPKey reports a probe that used plain HTTP
	// to a loopback address.
	OAuthIssuerDiscoveryLoopbackHTTPKey = attribute.Key("gram.oauth.issuer_discovery.loopback_http")

	// OAuthIssuerDiscoveryOutcomeKey is a probe's outcome: found,
	// nothing_published or probe_failed.
	OAuthIssuerDiscoveryOutcomeKey = attribute.Key("gram.oauth.issuer_discovery.outcome")

	// OAuthIssuerDiscoveryStatusClassKey is the HTTP status class a probe
	// received (2xx, 4xx, 5xx), or "none" when no response arrived.
	OAuthIssuerDiscoveryStatusClassKey = attribute.Key("gram.oauth.issuer_discovery.status_class")

	// OAuthIssuerDiscoveryContributionKey is what a found document did for
	// the discovery result: primary for the document discovery selected,
	// supplement_changed or supplement_unchanged for a document of the other
	// specification merged into it, and none for a probe that found nothing.
	OAuthIssuerDiscoveryContributionKey = attribute.Key("gram.oauth.issuer_discovery.contribution")

	OAuthPresentedAuthMethodKey = attribute.Key("gram.oauth.presented_auth_method")
	// OAuthResourceKey is the RFC 8707 resource indicator sent to an
	// outbound authorization server during the outbound sign-in.
	OAuthResourceKey = attribute.Key("gram.oauth.resource")
	OAuthProviderKey = attribute.Key("gram.oauth.provider")
	// IdentityChainingProviderKey is the EMA provider kind serving an
	// identity chaining attempt (external or speakeasy).
	IdentityChainingProviderKey = attribute.Key("gram.identity_chaining.provider")
	// IdentityChainingPathKey distinguishes consent checks from token requests.
	IdentityChainingPathKey = attribute.Key("gram.identity_chaining.path")
	// IdentityChainingUnavailableReasonKey says why an EMA provider in the
	// order could not serve.
	IdentityChainingUnavailableReasonKey = attribute.Key("gram.identity_chaining.unavailable_reason")
	// IdentityChainingFallbackKey reports an attempt after an earlier
	// provider in the order failed.
	IdentityChainingFallbackKey = attribute.Key("gram.identity_chaining.fallback")
	// IdentityChainingCredentialSourceKey says where a released outbound
	// credential came from: cached, adopted from the consent page, minted, or
	// a consent credential dropped as stale.
	IdentityChainingCredentialSourceKey = attribute.Key("gram.identity_chaining.credential_source")
	// ConsentInventoryDeferredKey marks a consent tool inventory that cannot
	// load until identity chaining runs after approval.
	ConsentInventoryDeferredKey = attribute.Key("gram.consent.inventory_deferred")
	// IdentityChainingRetriesKey counts transient-failure retries against one
	// provider within an attempt.
	IdentityChainingRetriesKey = attribute.Key("gram.identity_chaining.retries")
	// IdentityChainingFailuresKey lists the failures of the providers tried
	// or skipped so far, as provider:reason pairs: every provider's when the
	// order is exhausted, the earlier ones' when a fallback serves.
	IdentityChainingFailuresKey   = attribute.Key("gram.identity_chaining.failures")
	OAuthRedirectURICountKey      = attribute.Key("gram.oauth.redirect_uri.count")
	OAuthRedirectURIFullKey       = attribute.Key("gram.oauth.redirect_uri.full")
	OAuthRegisteredAuthMethodKey  = attribute.Key("gram.oauth.registered_auth_method")
	OAuthRegistrationEndpointKey  = attribute.Key("gram.oauth.registration_endpoint")
	OAuthRegistrationMethodKey    = attribute.Key("gram.oauth.registration_method")
	OAuthRegistrationOutcomeKey   = attribute.Key("gram.oauth.registration_outcome")
	OAuthRegistrationReasonKey    = attribute.Key("gram.oauth.registration_reason")
	OAuthRegistrationRetryableKey = attribute.Key("gram.oauth.registration_retryable")
	OAuthRequiredKey              = attribute.Key("gram.oauth.required")
	OAuthScopeKey                 = attribute.Key("gram.oauth.scope")
	// OAuthScopeAddedKey lists the scopes the dance appended on top of a
	// client's configured scope because the issuer advertises them.
	OAuthScopeAddedKey = attribute.Key("gram.oauth.scope_added")
	// OAuthScopeComparisonKey is how a protected resource's scopes_supported
	// relates to its authorization server's.
	OAuthScopeComparisonKey = attribute.Key("gram.oauth.scope_comparison")
	// OAuthResourceScopesSupportedKey lists the scopes an RFC 9728 document advertises.
	OAuthResourceScopesSupportedKey = attribute.Key("gram.oauth.resource_scopes_supported")
	// OAuthScopeSourceKey names which precedence step produced a login's scope request.
	OAuthScopeSourceKey = attribute.Key("gram.oauth.scope_source")
	// OAuthFederatedCallbackRejectReasonKey is why a federated IdP callback was rejected.
	OAuthFederatedCallbackRejectReasonKey = attribute.Key("gram.oauth.federated_callback_reject_reason")
	// OAuthResponseIssuerAdvertisedKey reports RFC 9207 iss support in issuer metadata.
	OAuthResponseIssuerAdvertisedKey = attribute.Key("gram.oauth.response_issuer_advertised")
	// OAuthScopeGrantedKey lists the scopes a token endpoint reported granting.
	OAuthScopeGrantedKey = attribute.Key("gram.oauth.scope_granted")
	// OAuthScopeUnadvertisedKey lists pinned scopes the resource's advertised list lacks.
	OAuthScopeUnadvertisedKey = attribute.Key("gram.oauth.scope_unadvertised")
	// OAuthResourceProbeOutcomeKey is how a login resolved its resource's metadata.
	OAuthResourceProbeOutcomeKey = attribute.Key("gram.oauth.resource_probe_outcome")

	// OAuthResourceProbeDurationMsKey is how long a login's probe of its resource took, in milliseconds.
	OAuthResourceProbeDurationMsKey = attribute.Key("gram.oauth.resource_probe_duration_ms")
	// OAuthIssuerScopesSupportedKey lists the scopes an RFC 8414 document advertises.
	OAuthIssuerScopesSupportedKey   = attribute.Key("gram.oauth.issuer_scopes_supported")
	OAuthTokenEndpointKey           = attribute.Key("gram.oauth.token_endpoint")
	OAuthVersionKey                 = attribute.Key("gram.oauth.version")
	OAuthStatusKey                  = attribute.Key("gram.oauth.status")
	OAuthConnectedKey               = attribute.Key("gram.oauth.connected")
	OAuthExpiredKey                 = attribute.Key("gram.oauth.expired")
	MessageObserverCountKey         = attribute.Key("gram.message_observer.count")
	OAuthProviderCountKey           = attribute.Key("gram.oauth.provider_count")
	OpenAPIMethodKey                = attribute.Key("gram.openapi.method")
	OpenAPIOperationIDKey           = attribute.Key("gram.openapi.operation_id")
	OpenAPIPathKey                  = attribute.Key("gram.openapi.path")
	OpenAPIVersionKey               = attribute.Key("gram.openapi.version")
	OpenRouterBackfillAmbiguousKey  = attribute.Key("gram.openrouter.backfill.ambiguous")
	OpenRouterBackfillBatchesKey    = attribute.Key("gram.openrouter.backfill.batches")
	OpenRouterBackfillClassifiedKey = attribute.Key("gram.openrouter.backfill.classified")
	OpenRouterBackfillModeKey       = attribute.Key("gram.openrouter.backfill.mode")
	OpenRouterBackfillScannedKey    = attribute.Key("gram.openrouter.backfill.scanned")
	OpenRouterBackfillUpdatedKey    = attribute.Key("gram.openrouter.backfill.updated")
	EmbeddingInputCountKey          = attribute.Key("gram.openrouter.embedding.input_count")
	EmbeddingFallbackStrategyKey    = attribute.Key("gram.openrouter.embedding.fallback_strategy")
	EmbeddingTruncatedInputCountKey = attribute.Key("gram.openrouter.embedding.truncated_input_count")
	OpenRouterKeyLimitKey           = attribute.Key("gram.openrouter.key.limit")
	OpenRouterKeyPreviousLimitKey   = attribute.Key("gram.openrouter.key.previous_limit")
	OpenRouterKeyTypeKey            = attribute.Key("gram.openrouter.key.type")
	OpenRouterFederationIdentityKey = attribute.Key("gram.openrouter.federation.identity")
	OpenRouterUsageAPIKey           = attribute.Key("gram.openrouter.usage.api")
	OpenRouterUsageCredentialKey    = attribute.Key("gram.openrouter.usage.credential")
	OpenRouterUsageDriftUSDKey      = attribute.Key("gram.openrouter.usage.drift_usd")
	OpenRouterResponseBodyKey       = attribute.Key("gram.openrouter.response.body")
	OpenRouterTimeToFirstChunkKey   = attribute.Key("gram.openrouter.time_to_first_chunk_ms")
	OpenRouterUpstreamProviderKey   = attribute.Key("gram.openrouter.upstream_provider")
	OpenRouterRateLimitLimitKey     = attribute.Key("gram.openrouter.ratelimit.limit")
	OpenRouterRateLimitRemainingKey = attribute.Key("gram.openrouter.ratelimit.remaining")
	OpenRouterRateLimitResetKey     = attribute.Key("gram.openrouter.ratelimit.reset")
	OpenRouterRetryAfterKey         = attribute.Key("gram.openrouter.retry_after")
	OrganizationAccountTypeKey      = attribute.Key("gram.org.account_type")
	OrganizationInviteIDKey         = attribute.Key("gram.org.invite.id")
	OrganizationInviteEmailKey      = attribute.Key("gram.org.invite.email")
	OrganizationInviteStateKey      = attribute.Key("gram.org.invite.state")
	OrganizationInviteRoleSlugKey   = attribute.Key("gram.org.invite.role_slug")
	OutboxIDKey                     = attribute.Key("gram.outbox.id")
	OutboxPublicIDKey               = attribute.Key("gram.outbox.public_id")
	OutboxBatchSizeKey              = attribute.Key("gram.outbox.batch_size")
	AccessMemberIDKey               = attribute.Key("gram.access.member.id")
	AccessRoleIDKey                 = attribute.Key("gram.access.role.id")
	AccessRoleSlugKey               = attribute.Key("gram.access.role.slug")
	AccessRoleSourceKey             = attribute.Key("gram.access.role.source")
	AccessRoleDBWriteFailedKey      = attribute.Key("gram.access.role.db_write_failed_post_workos")
	OrganizationRoleAssignmentIDKey = attribute.Key("gram.org.role_assignment.id")
	OrganizationIDKey               = attribute.Key("gram.org.id")
	OrganizationSlugKey             = attribute.Key("gram.org.slug")
	WorkOSOrganizationIDKey         = attribute.Key("gram.workos.organization_id")
	WorkOSLinkedUserIDKey           = attribute.Key("gram.workos.linked_user_id")
	WorkOSUserIDKey                 = attribute.Key("gram.workos.user_id")
	WorkOSSSOEnabledKey             = attribute.Key("gram.workos.sso_enabled")
	WorkOSSCIMEnabledKey            = attribute.Key("gram.workos.scim_enabled")
	WorkOSDirectoryUserIDKey        = attribute.Key("gram.workos.directory_user_id")
	ExternalCredentialIDKey         = attribute.Key("gram.external_credential.id")
	GcpKmsKeyVersionKey             = attribute.Key("gram.gcp_kms.key_version")
	IdentityProviderConnectionIDKey = attribute.Key("gram.identity_provider_connection.id")
	OktaApplicationsSeenKey         = attribute.Key("gram.okta_applications.seen")
	OktaApplicationsAddedKey        = attribute.Key("gram.okta_applications.added")
	OktaApplicationsRemovedKey      = attribute.Key("gram.okta_applications.removed")
	OktaAssignmentsAddedKey         = attribute.Key("gram.okta_applications.assignments_added")
	OktaAssignmentsRemovedKey       = attribute.Key("gram.okta_applications.assignments_removed")
	OktaApplicationsTruncatedKey    = attribute.Key("gram.okta_applications.truncated")
	OktaReconcileRunIDKey           = attribute.Key("gram.okta_applications.run_id")
	MemoryEvalRunIDKey              = attribute.Key("gram.memory_eval.run_id")
	GCPImpersonateServiceAccountKey = attribute.Key("gram.gcp.impersonate_service_account")
	WorkOSDirectoryGroupIDKey       = attribute.Key("gram.workos.directory_group_id")
	DirectoryMembershipsOpenedKey   = attribute.Key("gram.directory_group.memberships_opened")
	DirectoryMembershipsClosedKey   = attribute.Key("gram.directory_group.memberships_closed")
	OutcomeKey                      = attribute.Key("gram.outcome")

	// ExtMcpConnection keys are customer-facing, on exported MCP connection logs. Recorder metrics use the gram.connection keys.
	ExtMcpConnectionAttemptIDKey        = attribute.Key("speakeasy.mcp_connection.attempt_id")
	ExtMcpConnectionServerIDKey         = attribute.Key("speakeasy.mcp_connection.server_id")
	ExtMcpConnectionServerKindKey       = attribute.Key("speakeasy.mcp_connection.server_kind")
	ExtMcpConnectionMemberIDKey         = attribute.Key("speakeasy.mcp_connection.member_id")
	ExtMcpConnectionOutcomeKey          = attribute.Key("speakeasy.mcp_connection.outcome")
	ExtMcpConnectionWhoFixesKey         = attribute.Key("speakeasy.mcp_connection.who_fixes")
	ExtMcpConnectionStepKey             = attribute.Key("speakeasy.mcp_connection.step")
	ExtMcpConnectionStepResultKey       = attribute.Key("speakeasy.mcp_connection.step_result")
	ExtMcpConnectionFinalKey            = attribute.Key("speakeasy.mcp_connection.final")
	ExtMcpConnectionUserMessageKey      = attribute.Key("speakeasy.mcp_connection.user_message")
	ExtMcpConnectionUserNextStepKey     = attribute.Key("speakeasy.mcp_connection.user_next_step")
	ExtMcpConnectionGrantTypeKey        = attribute.Key("speakeasy.mcp_connection.grant_type")
	ExtMcpConnectionRepeatedFailuresKey = attribute.Key("speakeasy.mcp_connection.repeated_failures")
	ExtMcpConnectionDurationKey         = attribute.Key("speakeasy.mcp_connection.duration")
	ExtMcpConnectionSubjectKindKey      = attribute.Key("speakeasy.mcp_connection.subject_kind")
	ExtMcpConnectionClientNameKey       = attribute.Key("speakeasy.mcp_connection.client_name")
	ExtMcpConnectionClientVersionKey    = attribute.Key("speakeasy.mcp_connection.client_version")

	// ExtMcpFeedback keys are customer-facing, on exported MCP server feedback.
	ExtMcpFeedbackIDKey            = attribute.Key("speakeasy.mcp_feedback.id")
	ExtMcpFeedbackServerIDKey      = attribute.Key("speakeasy.mcp_feedback.server_id")
	ExtMcpFeedbackSeverityKey      = attribute.Key("speakeasy.mcp_feedback.severity")
	ExtMcpFeedbackToolNameKey      = attribute.Key("speakeasy.mcp_feedback.tool_name")
	ExtMcpFeedbackWorkaroundKey    = attribute.Key("speakeasy.mcp_feedback.workaround")
	ExtMcpFeedbackIntentionKey     = attribute.Key("speakeasy.mcp_feedback.intention")
	ExtMcpFeedbackModelKey         = attribute.Key("speakeasy.mcp_feedback.model")
	ExtMcpFeedbackClientNameKey    = attribute.Key("speakeasy.mcp_feedback.client_name")
	ExtMcpFeedbackClientVersionKey = attribute.Key("speakeasy.mcp_feedback.client_version")
	ExtMcpFeedbackUserIDKey        = attribute.Key("speakeasy.mcp_feedback.user_id")

	// TestEventKey marks every record a data export test sends, so a destination can filter it out.
	TestEventKey = attribute.Key("speakeasy.test_event")
	// TestEventIDKey is shared by every record one data export test sends, so a destination can find them.
	TestEventIDKey = attribute.Key("speakeasy.test_event_id")

	// ConnectionProblemRuleKey is the rule that listed a suspected connection problem, such as same_server.
	ConnectionProblemRuleKey = attribute.Key("gram.connection.problem.rule")
	// ConnectionProblemPartKey is the part of the connection a suspected problem is about.
	ConnectionProblemPartKey = attribute.Key("gram.connection.problem.part")
	// ConnectionProblemPeopleKey counts the people in a suspected connection problem.
	ConnectionProblemPeopleKey = attribute.Key("gram.connection.problem.people")
	// ConnectionProblemKeyKey identifies one suspected connection problem across reads, without naming a person.
	ConnectionProblemKeyKey = attribute.Key("gram.connection.problem.key")
	// ConnectionProblemScopeKey is what a suspected connection problem is about: server, service, app_version or person.
	ConnectionProblemScopeKey = attribute.Key("gram.connection.problem.scope")
	// ConnectionProblemSummaryKey is a suspected connection problem in one sentence, with people counted, never named.
	ConnectionProblemSummaryKey = attribute.Key("gram.connection.problem.summary")
	// ConnectionProblemWhereKey names the organization, project and MCP server of a suspected connection problem by slug.
	ConnectionProblemWhereKey = attribute.Key("gram.connection.problem.where")
	// ConnectionProblemDetailsKey joins the sign-in provider, apps and last success known for a suspected connection problem.
	ConnectionProblemDetailsKey = attribute.Key("gram.connection.problem.details")
	// ConnectionProblemFirstFailureAtKey is the earliest failure of a suspected connection problem.
	ConnectionProblemFirstFailureAtKey = attribute.Key("gram.connection.problem.first_failure_at")
	// ConnectionProblemLastFailureAtKey is the latest failure of a suspected connection problem.
	ConnectionProblemLastFailureAtKey = attribute.Key("gram.connection.problem.last_failure_at")
	// ConnectionProblemLastSuccessAtKey is when the one MCP server of a suspected connection problem last answered anyone, reached directly.
	ConnectionProblemLastSuccessAtKey = attribute.Key("gram.connection.problem.last_success_at")
	// ConnectionProblemSignInProviderKey is the slug of the one global sign-in provider every failure of a suspected connection problem goes through.
	ConnectionProblemSignInProviderKey = attribute.Key("gram.connection.problem.sign_in_provider")
	// ConnectionProblemAppsKey are the names of the apps of a suspected connection problem, when it has at most two.
	ConnectionProblemAppsKey = attribute.Key("gram.connection.problem.apps")
	// ConnectionProblemTitleKey is the first line of a suspected connection problem's alert: the headline, the project, the servers when the headline does not name them, and the apps.
	ConnectionProblemTitleKey = attribute.Key("gram.connection.problem.title")
	// ConnectionProblemTextKey is a suspected connection problem's "Cause:" alert line: the step that fails and the catalog's cause.
	ConnectionProblemTextKey = attribute.Key("gram.connection.problem.text")
	// ConnectionProblemTimesKey is a suspected connection problem's times alert line: since when and how long, the last failure, and the server's last recorded direct answer to anyone.
	ConnectionProblemTimesKey = attribute.Key("gram.connection.problem.times")
	// ConnectionProblemContextKey is a suspected connection problem's "Fix:" alert line: who owns the fix, the catalog's advice for a shared reason, and the sign-in provider.
	ConnectionProblemContextKey = attribute.Key("gram.connection.problem.context")
	// ConnectionProblemAlertsCandidatesKey counts the projects a problem alerts run found with recent failures.
	ConnectionProblemAlertsCandidatesKey = attribute.Key("gram.connection.problem_alerts.candidates")
	// ConnectionProblemAlertsReadKey counts the projects a problem alerts run read.
	ConnectionProblemAlertsReadKey = attribute.Key("gram.connection.problem_alerts.read")
	// ConnectionProblemAlertsFailedKey counts the projects whose read failed in a problem alerts run.
	ConnectionProblemAlertsFailedKey = attribute.Key("gram.connection.problem_alerts.failed")
	// ConnectionProblemAlertsLeftOutKey counts the projects a problem alerts run did not start within its budget.
	ConnectionProblemAlertsLeftOutKey = attribute.Key("gram.connection.problem_alerts.left_out")
	// ConnectionProblemAlertsTruncatedKey reports more candidate projects than a problem alerts run reads.
	ConnectionProblemAlertsTruncatedKey = attribute.Key("gram.connection.problem_alerts.truncated")
	// ConnectionProblemAlertsLogsOffKey counts the projects a problem alerts run skipped because their organization's logs are off.
	ConnectionProblemAlertsLogsOffKey = attribute.Key("gram.connection.problem_alerts.logs_off")
	// ConnectionProblemAlertsReportedKey counts the problems a problem alerts run logged.
	ConnectionProblemAlertsReportedKey = attribute.Key("gram.connection.problem_alerts.reported")
	// ConnectionProblemAlertsDurationMsKey is how long a read of the listed problems took, in milliseconds.
	ConnectionProblemAlertsDurationMsKey = attribute.Key("gram.connection.problem_alerts.duration_ms")

	ConnectionDropCountsKey           = attribute.Key("gram.connection.drop_counts")
	ConnectionDropReasonKey           = attribute.Key("gram.connection.drop_reason")
	ConnectionOutcomeKey              = attribute.Key("gram.connection.outcome")
	ConnectionReasonKey               = attribute.Key("gram.connection.reason")
	ConnectionProviderKey             = attribute.Key("gram.connection.provider")
	ConnectionStepKey                 = attribute.Key("gram.connection.step")
	ConnectionWhoFixesKey             = attribute.Key("gram.connection.who_fixes")
	PackageNameKey                    = attribute.Key("gram.package.name")
	PackageVersionKey                 = attribute.Key("gram.package.version")
	PKCEMethodKey                     = attribute.Key("gram.pkce.method")
	PKCESupportKey                    = attribute.Key("gram.pkce.support")
	PluginSlugKey                     = attribute.Key("gram.plugin.slug")
	PluginServerIDsKey                = attribute.Key("gram.plugin_server.ids")
	ProductFeatureNameKey             = attribute.Key("gram.product.feature.name")
	ProjectIDKey                      = attribute.Key("gram.project.id")
	ProjectNameKey                    = attribute.Key("gram.project.name")
	ProjectSlugKey                    = attribute.Key("gram.project.slug")
	RemoteSessionClientIDKey          = attribute.Key("gram.remote_session_client.id")
	AuditActionKey                    = attribute.Key("gram.audit.action")
	AuditSubjectKey                   = attribute.Key("gram.audit.subject")
	AuditSubjectIDKey                 = attribute.Key("gram.audit.subject_id")
	UserSessionIssuerIDKey            = attribute.Key("gram.user_session_issuer.id")
	UserSessionClientIDKey            = attribute.Key("gram.user_session_client.id")
	UserSessionClientMigratedCountKey = attribute.Key("gram.user_session_client.migrated_count")
	UserSessionIDKey                  = attribute.Key("gram.user_session.id")
	UserSessionSubjectKindKey         = attribute.Key("gram.user_session.subject_kind")

	// InboundSessionIssuerAttachmentScopeKey is the kind of owner an inbound
	// session issuer is attached to: "project", "organization", or "global". Never the
	// owner's id, so it is safe as a metric dimension.
	InboundSessionIssuerAttachmentScopeKey = attribute.Key("gram.inbound_session_issuer.attachment_scope")

	// InboundSessionClientRegistrationKindKey is how an inbound session client
	// came to exist, as told by its client_id: "dcr", "cimd", "first_party", and
	// the reserved "operator".
	InboundSessionClientRegistrationKindKey = attribute.Key("gram.inbound_session_client.registration_kind")

	// WorkloadIssuerIDKey is the workload_issuers row that vouches for a
	// workload, never its issuer URL.
	WorkloadIssuerIDKey = attribute.Key("gram.workload_issuer.id")
	// WorkloadAssertionIssuerKey is the iss claim a workload assertion
	// presented, recorded as presented whether or not it resolved.
	WorkloadAssertionIssuerKey = attribute.Key("gram.workload.assertion_issuer")
	// WorkloadSubjectKey is the sub claim a workload assertion presented: the
	// external identity an operator admits.
	WorkloadSubjectKey = attribute.Key("gram.workload.subject")

	RemoteSessionIssuerIDKey            = attribute.Key("gram.remote_session_issuer.id")
	RemoteSessionIDKey                  = attribute.Key("gram.remote_session.id")
	RemoteSessionClientMigratedCountKey = attribute.Key("gram.remote_session_client.migrated_count")
	RemoteSessionRevokeDroppedCountKey  = attribute.Key("gram.remote_session.revoke_dropped_count")
	// RemoteSessionRecheckCountKey is how many grants one keepalive re-check pass actually probed; skipped and rate-limited claims are not counted.
	RemoteSessionRecheckCountKey = attribute.Key("gram.remote_session.recheck_count")
	// RemoteSessionAccessExpiresAtKey is the upstream-reported deadline of a
	// remote session's access token.
	RemoteSessionAccessExpiresAtKey = attribute.Key("gram.remote_session.access_expires_at")

	RiskPolicyCountKey           = attribute.Key("gram.risk.policy_count")
	RiskPolicyIDKey              = attribute.Key("gram.risk.policy_id")
	RiskPolicyApprovalIDKey      = attribute.Key("gram.risk.policy_approval.id")
	RiskPolicyApprovalStatusKey  = attribute.Key("gram.risk.policy_approval.status")
	RiskPolicyNameKey            = attribute.Key("gram.risk.policy_name")
	RiskPolicyTypeKey            = attribute.Key("gram.risk.policy_type")
	RiskMessageTypeKey           = attribute.Key("gram.risk.message_type")
	RiskRuleIDKey                = attribute.Key("gram.risk.rule_id")
	RiskExclusionIDKey           = attribute.Key("gram.risk.exclusion_id")
	RiskExclusionMatchTypeKey    = attribute.Key("gram.risk.exclusion_match_type")
	RiskReconcileRowCountKey     = attribute.Key("gram.risk.reconcile_row_count")
	RiskReconcileRowsKeptKey     = attribute.Key("gram.risk.reconcile_rows_kept")
	SpendRuleIDKey               = attribute.Key("gram.spend.rule_id")
	RiskSourceKey                = attribute.Key("gram.risk.source")
	RiskScanAttemptKey           = attribute.Key("gram.risk.scan.attempt")
	RiskScanMaxAttemptsKey       = attribute.Key("gram.risk.scan.max_attempts")
	RiskScanBatchIndexKey        = attribute.Key("gram.risk.scan.batch_index")
	RiskScanTextSizeKey          = attribute.Key("gram.risk.scan.text_size_bytes")
	RiskScanLimitBytesKey        = attribute.Key("gram.risk.scan.limit_bytes")
	RiskScanRequestIDKey         = attribute.Key("gram.risk.scan.request_id")
	RiskScanEngineKey            = attribute.Key("gram.risk.scan.engine")
	RiskScanSelectionReasonKey   = attribute.Key("gram.risk.scan.selection_reason")
	RiskFindingIDKey             = attribute.Key("gram.risk.finding.id")
	RiskPolicyVersionKey         = attribute.Key("gram.risk.policy.version")
	RiskConfidenceKey            = attribute.Key("gram.risk.confidence")
	RiskTagsKey                  = attribute.Key("gram.risk.tags")
	RiskSurfaceKey               = attribute.Key("gram.risk.surface")
	RiskFieldKey                 = attribute.Key("gram.risk.field")
	RiskPathKey                  = attribute.Key("gram.risk.path")
	RiskStartPosKey              = attribute.Key("gram.risk.start_pos")
	RiskEndPosKey                = attribute.Key("gram.risk.end_pos")
	RiskEnforcementTruncatedKey  = attribute.Key("gram.risk.enforcement_truncated")
	RiskEnforcementFailModeKey   = attribute.Key("gram.risk.enforcement.fail_mode")
	RiskScanModeKey              = attribute.Key("gram.risk.scan_mode")
	RiskLLMTokenKindKey          = attribute.Key("gram.risk.llm.token_kind")
	RiskLLMModelKey              = attribute.Key("gram.risk.llm.model")
	RiskLLMFindingCountKey       = attribute.Key("gram.risk.llm.finding_count")
	RiskLLMPublishFailedCountKey = attribute.Key("gram.risk.llm.publish_failed_count")
	RiskLLMCompletionKey         = attribute.Key("gram.risk.llm.completion")
	SecretNameKey                = attribute.Key("gram.secret.name")
	SecurityPlacementKey         = attribute.Key("gram.security.placement")
	SecuritySchemeKey            = attribute.Key("gram.security.scheme")
	SecurityTypeKey              = attribute.Key("gram.security.type")
	SessionIDKey                 = attribute.Key("gram.session.id")
	SessionTransferSourceHostKey = attribute.Key("gram.session_transfer.source_host")
	SessionTransferTargetHostKey = attribute.Key("gram.session_transfer.target_host")
	TransferFailureReasonKey     = attribute.Key("gram.session_transfer.failure_reason")
	TransferSigninErrorKey       = attribute.Key("gram.session_transfer.signin_error")
	SlackEventFullKey            = attribute.Key("gram.slack.event.full")
	SlackEventTypeKey            = attribute.Key("gram.slack.event.type")
	SlackTeamIDKey               = attribute.Key("gram.slack.team.id")
	ToolCallDurationKey          = attribute.Key("gram.tool_call.duration")
	// ToolCallIDKey names one gateway tool call on its telemetry_logs row.
	ToolCallIDKey = attribute.Key("gram.tool_call.id")
	// ToolCallInterruptReasonKey is why the server stopped waiting for a tool
	// call it was running, such as "server_shutdown" when a deploy interrupted
	// it, so the failure is not attributed to the tool.
	ToolCallInterruptReasonKey     = attribute.Key("gram.tool_call.interrupt_reason")
	ToolCallKindKey                = attribute.Key("gram.tool_call.kind")
	ToolCallSourceKey              = attribute.Key("gram.tool_call.source")
	ToolHTTPResponseContentTypeKey = attribute.Key("gram.tool.http.response.content_type")
	ToolIDKey                      = attribute.Key("gram.tool.id")
	ToolURNKey                     = attribute.Key("gram.tool.urn")
	ToolNameKey                    = attribute.Key("gram.tool.name")
	ResourceIDKey                  = attribute.Key("gram.resource.id")
	ResourceNameKey                = attribute.Key("gram.resource.name")
	ResourceURNKey                 = attribute.Key("gram.resource.urn")
	ResourceURIKey                 = attribute.Key("gram.resource.uri")
	SvixAppIDKey                   = attribute.Key("gram.svix.app_id")
	SvixMessageIDKey               = attribute.Key("gram.svix.message_id")
	WebhookDropReasonKey           = attribute.Key("gram.webhook.drop_reason")
	SvixPreviousAppIDKey           = attribute.Key("gram.svix.previous_app_id")
	ToolsetIDKey                   = attribute.Key("gram.toolset.id")
	ToolsetSlugKey                 = attribute.Key("gram.toolset.slug")
	ToolsetMCPSlugKey              = attribute.Key("gram.toolset.mcp_slug")
	ToolsetMCPEnabledKey           = attribute.Key("gram.toolset.mcp_enabled")
	VisibilityKey                  = attribute.Key("gram.visibility")

	// Hooks
	// HookDecisionKey carries the policy verdict the hook endpoint returned to
	// the agent (allow/deny) on hook metrics, independent of the processing
	// outcome (accepted/failure/unauthorized) in OutcomeKey.
	HookDecisionKey             = attribute.Key("gram.hook.decision")
	HookEventKey                = attribute.Key("gram.hook.event")
	HookErrorKey                = attribute.Key("gram.hook.error")
	HookIsInterruptKey          = attribute.Key("gram.hook.is_interrupt")
	HookSourceKey               = attribute.Key("gram.hook.source")
	HookServerNameOverrideIDKey = attribute.Key("gram.hook.server_name_override_id")
	HookHasPluginAuthKey        = attribute.Key("gram.hook.has_plugin_auth")
	HookHasAPIKeyKey            = attribute.Key("gram.hook.has_api_key")
	HookHostnameKey             = attribute.Key("gram.hook.hostname")
	// The hooks ingest endpoint stamps these on the copy of a hook row it
	// republishes into the OTel pipeline, so the row says where it came
	// from and what Speakeasy decided without a join back to the request.
	HookAdapterKey            = attribute.Key("gram.hook.adapter")
	HookRawEventNameKey       = attribute.Key("gram.hook.raw_event_name")
	HookCanonicalEventTypeKey = attribute.Key("gram.hook.canonical_event_type")
	HookPermissionTypeKey     = attribute.Key("gram.hook.permission_type")
	HookTurnIDKey             = attribute.Key("gram.hook.turn_id")
	// HookRiskScannedKey marks hook duration metrics where a risk enforcement
	// scan actually executed (as opposed to short-circuiting on missing
	// context or no policies), so gating latency can be separated from the
	// no-scan baseline.
	HookRiskScannedKey = attribute.Key("gram.hook.risk_scanned")
	// HookLLMJudgedKey marks hook duration metrics where the enforcement scan
	// waited on a model (an LLM judge policy or the LLM analyzer lane). Those
	// events take seconds by design, so latency alerts judge them apart from
	// the detector-only path.
	HookLLMJudgedKey = attribute.Key("gram.hook.llm_judged")
	// HookReplayedKey is set (true) on telemetry rows for events redelivered
	// from a device's offline spool after control-plane downtime, so
	// dashboards can separate downtime backlog from live traffic. The row's
	// timestamp is the event's original occurred_at when the envelope
	// carried one; envelopes without it fall back to arrival time
	// (canonicalEventTime), so a replayed row can also be now-stamped.
	HookReplayedKey = attribute.Key("gram.hook.replayed")
	// Device telemetry the speakeasy-hooks binary stamps on its requests via
	// X-Gram-Device-* headers, lifted onto hook endpoint spans so hook issues
	// can be diagnosed per platform, harness, and binary build. ElapsedMs is
	// the on-device time from hook process start to the request leaving the
	// machine — the binary's own overhead, measured on the device clock. On
	// spool-drain replays (HookReplayedKey set) it is time into the drain run
	// instead, and the harness attributes are absent.
	HookDeviceOSKey             = attribute.Key("gram.hook.device.os")
	HookDeviceArchKey           = attribute.Key("gram.hook.device.arch")
	HookDeviceBinaryVersionKey  = attribute.Key("gram.hook.device.binary_version")
	HookDeviceHarnessKey        = attribute.Key("gram.hook.device.harness")
	HookDeviceHarnessVariantKey = attribute.Key("gram.hook.device.harness_variant")
	HookDeviceHarnessVersionKey = attribute.Key("gram.hook.device.harness_version")
	HookDeviceElapsedMsKey      = attribute.Key("gram.hook.device.elapsed_ms")
	// HookDeviceInstallRouteKey is the install route the binary reports, from
	// speakeasy.json or SPEAKEASY_AI_HOOKS_INSTALL_ROUTE. Known routes are
	// marketplace, download, agent_install, hooks_install and dogfood; the
	// value is free-form. Installs that predate it don't report one.
	HookDeviceInstallRouteKey = attribute.Key("gram.hook.device.install_route")
	// The client state snapshot rides the binary's first hook event of each
	// day. FailOpen is the effective fail-open posture ("true" or "false"),
	// DebugLog whether a debug log is enabled, and SpoolDepth how many events
	// wait in the spool to be resent.
	HookDeviceFailOpenKey   = attribute.Key("gram.hook.device.fail_open")
	HookDeviceDebugLogKey   = attribute.Key("gram.hook.device.debug_log")
	HookDeviceSpoolDepthKey = attribute.Key("gram.hook.device.spool_depth")
	// HookEndpointGenerationKey records which generation of hook endpoint
	// and sender produced a row (see the HookEndpointGeneration* values), so
	// traffic on retired endpoints can be found and moved to a supported one.
	HookEndpointGenerationKey = attribute.Key("gram.hook.endpoint_generation")
	// HookVersionStatusKey is a hooks install's support status: current,
	// behind, unsupported or unknown.
	HookVersionStatusKey = attribute.Key("gram.hook.version_status")
	// Device-side delivery failure reports (client.delivery_failed): what the
	// speakeasy-hooks binary observed when an event could not reach the
	// control plane. Rows carrying these are diagnostic
	// (gram.event.source=hook_diagnostic) and stamp the device attributes
	// above from the report body, since the request that carries a report is
	// a later spool drain. SessionID is the failed event's session, kept off
	// gen_ai.conversation.id so the report never joins a chat.
	HookDeliveryEventTypeKey            = attribute.Key("gram.hook.delivery.event_type")
	HookDeliveryPhaseKey                = attribute.Key("gram.hook.delivery.phase")
	HookDeliveryCauseKey                = attribute.Key("gram.hook.delivery.cause")
	HookDeliveryStatusCodeKey           = attribute.Key("gram.hook.delivery.status_code")
	HookDeliveryElapsedMsKey            = attribute.Key("gram.hook.delivery.elapsed_ms")
	HookDeliveryAttemptsKey             = attribute.Key("gram.hook.delivery.attempts")
	HookDeliveryGatingKey               = attribute.Key("gram.hook.delivery.gating")
	HookDeliveryAttemptedAtKey          = attribute.Key("gram.hook.delivery.attempted_at")
	HookDeliveryFailedIdempotencyKeyKey = attribute.Key("gram.hook.delivery.failed_idempotency_key")
	HookDeliverySessionIDKey            = attribute.Key("gram.hook.delivery.session_id")
	HookDeliverySpoolDepthKey           = attribute.Key("gram.hook.delivery.spool_depth")
	// HooksRolloutVersionKey is a hooks rollout pin: the highest hooks
	// generator version an organization, or every organization without an
	// override, is cleared to receive.
	HooksRolloutVersionKey = attribute.Key("gram.hooks_rollout.version")
	// Bootstrap install failure reports (client.install_failed): a plugin's
	// bootstrap script could not install the hooks binary. Rows carrying
	// these are diagnostic. The version the script tried to install is kept
	// apart from gram.hook.device.binary_version, which names a binary that
	// actually ran.
	HookInstallCauseKey   = attribute.Key("gram.hook.install.cause")
	HookInstallVersionKey = attribute.Key("gram.hook.install.version")
	// Hardware identity the Speakeasy device agent (speakeasyd) reports via
	// the Gram-Device-* headers, recorded on the request log for its
	// endpoints so a fleet's requests can be counted and told apart per
	// machine. Without them every device enrolled with an organization
	// install key attributes to the key's owner, and the only way to
	// distinguish two machines is a join against ingress logs by request id —
	// which collapses machines sharing a NAT into one.
	//
	// Each is absent when the agent did not report it: agents predating the
	// headers send none, and a machine with no readable serial (white-box
	// hardware) sends no serial. Absent stays absent rather than becoming an
	// empty string, so COUNT(DISTINCT serial) does not acquire a bucket of
	// unidentified devices.
	AgentDeviceSerialKey      = attribute.Key("gram.agent.device.serial")
	AgentDeviceHostnameKey    = attribute.Key("gram.agent.device.hostname")
	AgentDeviceEnvironmentKey = attribute.Key("gram.agent.device.environment")
	// A device agent crash report (device-agent ADR-0030). Build fields name
	// the build that crashed, which is not always the one that reported it.
	AgentCrashIDKey              = attribute.Key("gram.agent.crash.id")
	AgentCrashKindKey            = attribute.Key("gram.agent.crash.kind")
	AgentCrashComponentKey       = attribute.Key("gram.agent.crash.component")
	AgentCrashSignatureKey       = attribute.Key("gram.agent.crash.signature")
	AgentCrashOccurredAtKey      = attribute.Key("gram.agent.crash.occurred_at")
	AgentCrashCountKey           = attribute.Key("gram.agent.crash.count")
	AgentCrashSchemaVersionKey   = attribute.Key("gram.agent.crash.schema_version")
	AgentCrashOtherGoroutinesKey = attribute.Key("gram.agent.crash.other_goroutines")
	AgentCrashRollbackFromKey    = attribute.Key("gram.agent.crash.rollback.from")
	AgentCrashRollbackToKey      = attribute.Key("gram.agent.crash.rollback.to")
	AgentBuildBinaryKey          = attribute.Key("gram.agent.build.binary")
	AgentBuildVersionKey         = attribute.Key("gram.agent.build.version")
	AgentBuildChannelKey         = attribute.Key("gram.agent.build.channel")
	AgentBuildOSKey              = attribute.Key("gram.agent.build.os")
	AgentBuildArchKey            = attribute.Key("gram.agent.build.arch")
	AgentBuildOSVersionKey       = attribute.Key("gram.agent.build.os_version")
	// HookBlockReasonKey is set on hook telemetry entries when the Speakeasy hook
	// denied the tool call (e.g. shadow-MCP guard). Its presence (non-empty)
	// signals the trace should render as "blocked" in dashboards.
	HookBlockReasonKey                   = attribute.Key("gram.hook.block_reason")
	IdentityMapEntryCountKey             = attribute.Key("gram.identity_map.entry_count")
	OAuthCaptureHostsKey                 = attribute.Key("gram.oauth.capture_hosts")
	TenantDimensionOrganizationCountKey  = attribute.Key("gram.tenant_dimensions.organization_count")
	TenantDimensionProjectCountKey       = attribute.Key("gram.tenant_dimensions.project_count")
	TenantDimensionOrphanProjectCountKey = attribute.Key("gram.tenant_dimensions.orphan_project_count")
	LiteLLMInstanceIDKey                 = attribute.Key("gram.litellm.instance_id")
	LiteLLMCallIDKey                     = attribute.Key("gram.litellm.call_id")
	LiteLLMTraceIDKey                    = attribute.Key("gram.litellm.trace_id")
	LiteLLMUserIDKey                     = attribute.Key("gram.litellm.user_id")
	LiteLLMUserEmailKey                  = attribute.Key("gram.litellm.user_email")
	LiteLLMTeamIDKey                     = attribute.Key("gram.litellm.team_id")
	LiteLLMTeamAliasKey                  = attribute.Key("gram.litellm.team_alias")
	LiteLLMEndUserIDKey                  = attribute.Key("gram.litellm.end_user_id")
	LiteLLMOrganizationIDKey             = attribute.Key("gram.litellm.org_id")
	LiteLLMAPIKeyHashKey                 = attribute.Key("gram.litellm.api_key_hash")
	LiteLLMAPIKeyAliasKey                = attribute.Key("gram.litellm.api_key_alias")
	LiteLLMInputCostKey                  = attribute.Key("litellm.cost.input")
	LiteLLMOutputCostKey                 = attribute.Key("litellm.cost.output")
	LiteLLMCacheReadCostKey              = attribute.Key("litellm.cost.cache_read")
	LiteLLMCacheWriteCostKey             = attribute.Key("litellm.cost.cache_creation")
	// MCPMatchKey carries the server-level identifier the matcher resolved
	// for a hook-time MCP tool call — an HTTP/SSE URL, a stdio command, or
	// (as fallback) the `mcp__<server>__` prefix from the tool name. Set on
	// the PreToolUse log so the offline risk batch scanner can read the
	// same identifier the hook saw, instead of trying to re-derive it from
	// the stored chat_message alone.
	MCPMatchKey = attribute.Key("gram.mcp.match")
	// MCPServerURLKey is the MCP server URL resolved from the SessionStart
	// inventory snapshot (HTTP/SSE servers only). Empty for stdio servers.
	MCPServerURLKey = attribute.Key("gram.mcp.server_url")

	// SecretScanningTypeKey is the pattern name a secret scanner matched.
	SecretScanningTypeKey = attribute.Key("gram.secret_scanning.type")
	// SecretScanningSourceKey is where a secret scanner found a match.
	SecretScanningSourceKey = attribute.Key("gram.secret_scanning.source")
	// SecretScanningLocationKey is the repository a secret scanner found a
	// match in (scheme, host and the first two path segments of its URL).
	SecretScanningLocationKey = attribute.Key("gram.secret_scanning.location")
	// SecretScanningPublicKeyIDKey identifies the key that signed a secret scanning alert.
	SecretScanningPublicKeyIDKey = attribute.Key("gram.secret_scanning.public_key_id")
	// SecretScanningMatchCountKey counts the matches in one secret scanning alert.
	SecretScanningMatchCountKey = attribute.Key("gram.secret_scanning.match_count")
	// SecretScanningLookupCountKey counts the matches that were looked up by hash.
	SecretScanningLookupCountKey = attribute.Key("gram.secret_scanning.lookup_count")
	// SecretScanningRevokedCountKey counts the keys one alert revoked.
	SecretScanningRevokedCountKey = attribute.Key("gram.secret_scanning.revoked_count")
	// SecretScanningEmailRecipientCountKey counts the people emailed about one
	// leaked key.
	SecretScanningEmailRecipientCountKey = attribute.Key("gram.secret_scanning.email_recipient_count")
	// SecretScanningFetchReasonKey says why GitHub's signing keys had to be
	// fetched: unknown_key_id, expired or missing.
	SecretScanningFetchReasonKey = attribute.Key("gram.secret_scanning.fetch_reason")

	PaginationTsStartKey     = attribute.Key("gram.pagination.ts_start")
	PaginationTsEndKey       = attribute.Key("gram.pagination.ts_end")
	PaginationCursorKey      = attribute.Key("gram.pagination.cursor")
	PaginationLimitKey       = attribute.Key("gram.pagination.limit")
	PaginationSortOrderKey   = attribute.Key("gram.pagination.sort_order")
	PaginationHasNextPageKey = attribute.Key("gram.pagination.has_next_page")

	ClickhouseQueryDurationMsKey = attribute.Key("gram.clickhouse.query_duration_ms")

	RetryAttemptKey = attribute.Key("retry.attempt")
	RetryWaitKey    = attribute.Key("retry.wait")

	TelemetryPublishFailedCountKey = attribute.Key("gram.telemetry.publish_failed_count")
	TelemetryCHOperationKey        = attribute.Key("gram.telemetry.ch.operation")
	TelemetryCHRowCountKey         = attribute.Key("gram.telemetry.ch.row_count")
	InferenceInputCountKey         = attribute.Key("gram.inference.input_count")
	InferenceAcceptedMessagesKey   = attribute.Key("gram.inference.accepted_messages")

	// TelemetryOverviewSourceKey names the table that served an observability overview.
	TelemetryOverviewSourceKey = attribute.Key("gram.telemetry.overview.source")

	// InferenceConversationOutcomeKey records how an Anthropic inference frame
	// was mapped to a stored conversation: "session" (the frame's session id
	// named an existing chat), "adopted_prefix" (the chat already holding the
	// transcript's prefix was reused) or "new".
	InferenceConversationOutcomeKey = attribute.Key("gram.inference.conversation_outcome")
	// InferenceApplicationKey is the product surface an Anthropic inference
	// frame's advisory source.application maps to (claude-chat-web,
	// claude-code-web, claude-design, anthropic-inference). Metrics fold any
	// other value to "other"; logs carry the mapped value as stored.
	InferenceApplicationKey = attribute.Key("gram.inference.application")
	// InferenceHasSessionIDKey reports whether an Anthropic inference frame
	// carried a session id.
	InferenceHasSessionIDKey = attribute.Key("gram.inference.has_session_id")
	// InferenceMessageCountKey is the number of conversation messages in an
	// Anthropic inference frame.
	InferenceMessageCountKey = attribute.Key("gram.inference.message_count")
	// TranscriptBackfillAfterMessageIDKey is the last message before a range of messages that the chat transcript
	// backfill seals.
	TranscriptBackfillAfterMessageIDKey = attribute.Key("gram.transcript_backfill.after_message_id")
	// TranscriptBackfillUntilMessageIDKey is the last message of that range, or the zero ID when the range ends with
	// the project.
	TranscriptBackfillUntilMessageIDKey = attribute.Key("gram.transcript_backfill.until_message_id")
	// TranscriptBackfillChunkLimitKey is the most messages one chunk of a backfill may pass.
	TranscriptBackfillChunkLimitKey = attribute.Key("gram.transcript_backfill.chunk_limit")
	// TranscriptBackfillMaxMessagesPerSecondKey is the speed limit of the chat transcript backfill: the most messages
	// a run seals a second, all chunks at once together.
	TranscriptBackfillMaxMessagesPerSecondKey = attribute.Key("gram.transcript_backfill.max_messages_per_second")
	// TranscriptBackfillTotalMessagesKey is how many messages a backfill, or one organization of it, covers.
	TranscriptBackfillTotalMessagesKey = attribute.Key("gram.transcript_backfill.total_messages")
	// TranscriptBackfillPassedMessagesKey is how many messages a backfill or one chunk of it has passed.
	TranscriptBackfillPassedMessagesKey = attribute.Key("gram.transcript_backfill.passed_messages")
	// TranscriptBackfillSealedMessagesKey is how many of the passed messages it sealed.
	TranscriptBackfillSealedMessagesKey = attribute.Key("gram.transcript_backfill.sealed_messages")
	// TranscriptBackfillUnsealableMessagesKey is how many of the passed messages it could not seal, because their chat
	// is in another project.
	TranscriptBackfillUnsealableMessagesKey = attribute.Key("gram.transcript_backfill.unsealable_messages")
	// TranscriptBackfillPassedChunksKey is how many chunks a backfill has passed.
	TranscriptBackfillPassedChunksKey = attribute.Key("gram.transcript_backfill.passed_chunks")
	// TranscriptBackfillRemainingChunksKey is how many chunks a backfill still needs.
	TranscriptBackfillRemainingChunksKey = attribute.Key("gram.transcript_backfill.remaining_chunks")
	// TranscriptBackfillMessagesPerSecondKey is how fast a backfill passes messages, pauses left out.
	TranscriptBackfillMessagesPerSecondKey = attribute.Key("gram.transcript_backfill.messages_per_second")
	// TranscriptBackfillSkippedProjectsKey is how many projects a backfill leaves out because they are not in shadow
	// mode.
	TranscriptBackfillSkippedProjectsKey = attribute.Key("gram.transcript_backfill.skipped_projects")
	// TranscriptBackfillSlicesKey is how many slices a backfill cut the messages it covers into.
	TranscriptBackfillSlicesKey = attribute.Key("gram.transcript_backfill.slices")
	// TranscriptBackfillAttemptKey is which try of a backfill step failed, from 1.
	TranscriptBackfillAttemptKey = attribute.Key("gram.transcript_backfill.attempt")
	// TranscriptBackfillDurationKey is how long one chunk took.
	TranscriptBackfillDurationKey = attribute.Key("gram.transcript_backfill.duration")
	// TranscriptBackfillStatusKey is where a backfill is, such as running or paused.
	TranscriptBackfillStatusKey = attribute.Key("gram.transcript_backfill.status")
	// TranscriptShadowMessageCountKey is the number of chat messages in one
	// encrypted transcript capture batch.
	TranscriptShadowMessageCountKey = attribute.Key("gram.transcript_shadow.message_count")
	// TranscriptShadowPlaintextFallbackCountKey is the number of messages in
	// one encrypted transcript read that had no transcript and were served from
	// plaintext.
	TranscriptShadowPlaintextFallbackCountKey = attribute.Key("gram.transcript_shadow.plaintext_fallback_count")
	// TranscriptShadowReaderKey names the transcript store read that served,
	// or would have served, plaintext for a project that keeps encrypted
	// transcripts.
	TranscriptShadowReaderKey = attribute.Key("gram.transcript_shadow.reader")
	// TranscriptShadowMismatchKey lists the body fields on which an encrypted
	// transcript and its plaintext row differ, by size and nullness only.
	TranscriptShadowMismatchKey = attribute.Key("gram.transcript_shadow.mismatch")
	// TelemetryLogIDKey carries the telemetry_logs row id on records relayed
	// to a customer OTLP destination. Delivery is at-least-once, so this is
	// the key a destination dedupes redeliveries on.
	TelemetryLogIDKey         = attribute.Key("gram.telemetry.log.id")
	OTELSpanEnricherNameKey   = attribute.Key("gram.otel.span_enricher_name")
	OTELLogEnricherNameKey    = attribute.Key("gram.otel.log_enricher_name")
	OTELMetricEnricherNameKey = attribute.Key("gram.otel.metric_enricher_name")
	OTELSignalKey             = attribute.Key("gram.otel.signal")

	// GenAI semantic convention keys (OTel GenAI semconv - experimental)
	// See: https://opentelemetry.io/docs/specs/semconv/gen-ai/
	GenAIOperationNameKey         = semconv.GenAIOperationNameKey
	GenAIProviderNameKey          = semconv.GenAIProviderNameKey
	GenAIRequestModelKey          = semconv.GenAIRequestModelKey
	GenAIResponseModelKey         = semconv.GenAIResponseModelKey
	GenAIResponseIDKey            = semconv.GenAIResponseIDKey
	GenAIResponseFinishReasonsKey = semconv.GenAIResponseFinishReasonsKey
	GenAIConversationIDKey        = semconv.GenAIConversationIDKey
	GenAIUsageInputTokensKey      = semconv.GenAIUsageInputTokensKey
	GenAIUsageOutputTokensKey     = semconv.GenAIUsageOutputTokensKey

	// Additional GenAI semconv keys for request parameters
	GenAIRequestTemperatureKey = semconv.GenAIRequestTemperatureKey
	GenAIRequestMaxTokensKey   = semconv.GenAIRequestMaxTokensKey
	GenAIRequestTopPKey        = semconv.GenAIRequestTopPKey

	// GenAI semconv keys for tool calling
	GenAIToolCallIDKey        = semconv.GenAIToolCallIDKey
	GenAIToolCallArgumentsKey = semconv.GenAIToolCallArgumentsKey
	GenAIToolCallResultKey    = semconv.GenAIToolCallResultKey
	GenAIToolNameKey          = semconv.GenAIToolNameKey
	GenAIToolTypeKey          = semconv.GenAIToolTypeKey
	GenAIToolDescriptionKey   = semconv.GenAIToolDescriptionKey

	// MCP semconv keys
	McpMethodNameKey = semconv.McpMethodNameKey
	McpSessionIDKey  = semconv.McpSessionIDKey

	// GenAI semconv keys for messages (opt-in due to PII concerns)
	GenAIInputMessagesKey      = semconv.GenAIInputMessagesKey
	GenAIOutputMessagesKey     = semconv.GenAIOutputMessagesKey
	GenAISystemInstructionsKey = semconv.GenAISystemInstructionsKey

	// Custom GenAI keys not in official semconv (yet)
	GenAIToolCallsKey                     = attribute.Key("gen_ai.tool.calls")
	GenAIUsageTotalTokensKey              = attribute.Key("gen_ai.usage.total_tokens")
	GenAIConversationDuration             = attribute.Key("gen_ai.conversation.duration")
	GenAIUsageCacheReadInputTokensKey     = attribute.Key("gen_ai.usage.cache_read.input_tokens")
	GenAIUsageCacheCreationInputTokensKey = attribute.Key("gen_ai.usage.cache_creation.input_tokens")
	GenAIUsageReasoningTokensKey          = attribute.Key("gen_ai.usage.reasoning_tokens")
	GenAIUsageCostKey                     = attribute.Key("gen_ai.usage.cost")
	GenAISystemKey                        = attribute.Key("gen_ai.system")
	GenAIUsagePromptTokensKey             = attribute.Key("gen_ai.usage.prompt_tokens")
	GenAIUsageCompletionTokensKey         = attribute.Key("gen_ai.usage.completion_tokens")
	GenAIRequestIsStreamingKey            = attribute.Key("gen_ai.request.is_streaming")

	CursorUsageEventHashKey = attribute.Key("cursor.event_hash")
	CursorChargedCentsKey   = attribute.Key("cursor.charged_cents")

	// ClaudeChatEventHashKey fingerprints one Admin Analytics report row
	// (aggregation key + values) so consumers needing exact-once sums can
	// dedupe re-ingested windows by (gram_project_id, claude_chat.event_hash).
	ClaudeChatEventHashKey = attribute.Key("claude_chat.event_hash")

	// CodexComplianceEventHashKey fingerprints one OpenAI Compliance Logs COSTS
	// event so consumers can dedupe re-ingested windows by
	// (gram_project_id, codex.compliance.event_hash).
	CodexComplianceEventHashKey = attribute.Key("codex.compliance.event_hash")

	CodexComplianceEventIDKey     = attribute.Key("codex.compliance.event_id")
	CodexComplianceLogIDKey       = attribute.Key("codex.compliance.log_id")
	CodexComplianceCostUnitKey    = attribute.Key("codex.compliance.cost_unit")
	CodexComplianceClientKey      = attribute.Key("codex.compliance.client")
	CodexComplianceSurfaceKey     = attribute.Key("codex.compliance.surface")
	CodexComplianceServiceTierKey = attribute.Key("codex.compliance.service_tier")
	CodexComplianceReasoningKey   = attribute.Key("codex.compliance.reasoning")
	CodexComplianceProductKey     = attribute.Key("codex.compliance.product")
	CodexComplianceBillingSKUsKey = attribute.Key("codex.compliance.billing_skus")

	// CodexCompliance*TokensKey preserve the raw COSTS token counts on
	// Codex-product rows WITHOUT entering token metering. Those rows must not
	// carry gen_ai.usage.* token keys — their codex:usage URN is admitted by
	// the ClickHouse agent-usage predicates, which would sum them on top of
	// the codex:otel:logs stream (the Codex token source of truth) and double
	// count orgs running both feeds. The compliance feed also covers surfaces
	// OTEL never sees (cloud-delegated tasks, GitHub code review), so the
	// counts are retained under these namespaced keys — summed by nothing —
	// until metering can partition by codex.compliance.surface/client.
	CodexComplianceInputTokensKey       = attribute.Key("codex.compliance.input_tokens")
	CodexComplianceCachedInputTokensKey = attribute.Key("codex.compliance.cached_input_tokens")
	CodexComplianceOutputTokensKey      = attribute.Key("codex.compliance.output_tokens")
	CodexComplianceTotalTokensKey       = attribute.Key("codex.compliance.total_tokens")

	// ChatGPTComplianceTimestampFallbacksKey counts conversation-import
	// events whose timestamps failed RFC3339 parsing in one log file and
	// fell back to import time — a canary for upstream format changes.
	ChatGPTComplianceTimestampFallbacksKey = attribute.Key("chatgpt.compliance.timestamp_fallbacks")
	// CodexCloudTimestampFallbacksKey is the CODEX_LOG transcript import's
	// counterpart, kept as its own key so a Codex cloud feed regression is
	// never mis-attributed to the ChatGPT conversation import.
	CodexCloudTimestampFallbacksKey = attribute.Key("codex.cloud.timestamp_fallbacks")

	// GenAI evaluation keys (OTel semconv experimental - gen_ai.evaluation.*)
	GenAIEvaluationNameKey        = attribute.Key("gen_ai.evaluation.name")        // Evaluation metric name (e.g., "chat_resolution")
	GenAIEvaluationScoreValueKey  = attribute.Key("gen_ai.evaluation.score.value") // Numeric score (0-100)
	GenAIEvaluationScoreLabelKey  = attribute.Key("gen_ai.evaluation.score.label") // Low cardinality label (success, failure, partial, abandoned)
	GenAIEvaluationExplanationKey = attribute.Key("gen_ai.evaluation.explanation") // Free-form explanation

	RemoteMCPProxyInterceptorKey       = attribute.Key("gram.remote_mcp.proxy.interceptor")
	RemoteMCPConfiguredHeaderNameKey   = attribute.Key("gram.remote_mcp.configured_header.name")
	RemoteMCPProxyRemoteStatusCodeKey  = attribute.Key("gram.remote_mcp.proxy.remote_status_code")
	RemoteMCPProxyRemoteStatusClassKey = attribute.Key("gram.remote_mcp.proxy.remote_status_class")
	// RemoteMCPProxyStreamEndReasonKey names why a relayed SSE stream ended.
	// Closed set, see proxy.StreamEndReason.
	RemoteMCPProxyStreamEndReasonKey = attribute.Key("gram.remote_mcp.proxy.stream.end_reason")
	// RemoteMCPProxyUnrecordedReasonKey names why a failed request wrote no connection row.
	// Closed set, see proxy.UnrecordedReason.
	RemoteMCPProxyUnrecordedReasonKey = attribute.Key("gram.remote_mcp.proxy.unrecorded_reason")
	// RemoteMCPProxyViaGatewayKey reports whether a gateway sent the request to the server.
	RemoteMCPProxyViaGatewayKey = attribute.Key("gram.remote_mcp.proxy.via_gateway")
	// RemoteMCPProxyUpstreamHostKey is the host that answered a forwarded request, without its path or query.
	RemoteMCPProxyUpstreamHostKey = attribute.Key("gram.remote_mcp.proxy.upstream_host")
	// RemoteMCPProxyStreamResponseRelayedKey reports whether a POST stream had
	// already relayed the JSON-RPC response to its request when it ended.
	RemoteMCPProxyStreamResponseRelayedKey = attribute.Key("gram.remote_mcp.proxy.stream.response_relayed")
	// RemoteMCPProxyStreamResumableKey reports whether the upstream stream
	// carried SSE event ids, which lets a client resume it with Last-Event-ID.
	RemoteMCPProxyStreamResumableKey = attribute.Key("gram.remote_mcp.proxy.stream.resumable")
	// RemoteMCPProxyStreamResumeRequestedKey reports whether the client opened
	// the stream with Last-Event-ID to resume an earlier one.
	RemoteMCPProxyStreamResumeRequestedKey = attribute.Key("gram.remote_mcp.proxy.stream.resume_requested")
	RemoteMCPServerIDKey                   = attribute.Key("gram.remote_mcp_server.id")
	// SessionToolWitnessMissKey is why a live-annotation tools/call found no
	// matching listing witness for its consent grant.
	SessionToolWitnessMissKey = attribute.Key("gram.session_tool_witness.miss")
	RemoteMCPServerURLKey     = attribute.Key("gram.remote_mcp_server.url")
	TunneledMCPServerIDKey    = attribute.Key("gram.tunneled_mcp_server.id")
	// TunnelPublicRejectionReasonKey names why the anonymous public tunnel
	// path rejected a request before proxying. Closed set, see
	// mcpmetrics.TunnelPublicRejectReason.
	TunnelPublicRejectionReasonKey = attribute.Key("gram.tunnel_public.rejection_reason")
	// TunnelAnonymousSessionHashKey carries a sha256 prefix of a Speakeasy-minted
	// anonymous tunnel session id. The raw id is bearer-like and must never
	// be logged.
	TunnelAnonymousSessionHashKey = attribute.Key("gram.tunneled_mcp_server.anonymous_session_hash")

	// RateLimitNameKey names the rate limiter that made a decision.
	RateLimitNameKey = attribute.Key("gram.ratelimit.name")

	WorkOSEventIDKey             = attribute.Key("gram.workos_event.id")
	WorkOSEventTypeKey           = attribute.Key("gram.workos_event.type")
	WorkOSEventOrganizationIDKey = attribute.Key("gram.workos_event.organization_id")

	StatsToolCallCountKey  = attribute.Key("gram.stats.tool_call_count")
	StatsMCPServerCountKey = attribute.Key("gram.stats.mcp_server_count")

	GitHubUsernameKey = attribute.Key("gram.github.username")

	AIIntegrationConfigIDKey                = attribute.Key("gram.ai_integration.config_id")
	AIIntegrationSyncScheduleKey            = attribute.Key("gram.ai_integration.sync_schedule")
	AIIntegrationUsagePollNextAfterKey      = attribute.Key("gram.ai_integration.usage_poll.next_after")
	AIIntegrationPollProviderRejectedKey    = attribute.Key("gram.ai_integration.poll.provider_rejected")
	AIIntegrationPollProviderUnavailableKey = attribute.Key("gram.ai_integration.poll.provider_unavailable")
	AIIntegrationReplacedConfigIDKey        = attribute.Key("gram.ai_integration.replaced_config_id")
	AIIntegrationResumedSchedulesKey        = attribute.Key("gram.ai_integration.resumed_schedules")

	ResilienceBreakerStateKey           = attribute.Key("gram.circuit_breaker.state")
	ResilienceBreakerPreviousStateKey   = attribute.Key("gram.circuit_breaker.previous_state")
	ResilienceBreakerTransitionCauseKey = attribute.Key("gram.circuit_breaker.transition_cause")
	ResilienceNamespaceKey              = attribute.Key("gram.resilience.namespace")
	ResiliencePartitionKey              = attribute.Key("gram.resilience.partition")
	ResilienceSubsetKey                 = attribute.Key("gram.resilience.subset")

	MeteringStripeExportDispositionKey = attribute.Key("gram.metering.stripe_export.disposition")
)

const (
	VisibilityInternalValue = "internal"
)

func WideEvent() attribute.KeyValue { return WideEventKey.Bool(true) }

// SlogSigintSensorID identifies the sensor configuration responsible for an evaluation.
func SlogSigintSensorID(v string) slog.Attr { return slog.String(string(SigintSensorIDKey), v) }

// SlogSigintSensorMode identifies the sensor's classification mode.
func SlogSigintSensorMode(v string) slog.Attr { return slog.String(string(SigintSensorModeKey), v) }

// SlogSigintSensorDefinitionHash identifies the evaluated sensor configuration version.
func SlogSigintSensorDefinitionHash(v string) slog.Attr {
	return slog.String(string(SigintSensorDefinitionHashKey), v)
}

// SlogAuthClientBackfillKind names the kind of configured outbound identity a count covers.
func SlogAuthClientBackfillKind(v string) slog.Attr {
	return slog.String(string(AuthClientBackfillKindKey), v)
}

// SlogAuthClientBackfillDecided counts configured identities and server links decided.
func SlogAuthClientBackfillDecided(v int) slog.Attr {
	return slog.Int(string(AuthClientBackfillDecidedKey), v)
}

// SlogExecutionProfileVersion is the profile version a turn binds.
func SlogExecutionProfileVersion(v int64) slog.Attr {
	return slog.Int64(string(ExecutionProfileVersionKey), v)
}

// SlogExecutionProfileGaps counts servers a profile version has no choice for.
func SlogExecutionProfileGaps(v int) slog.Attr {
	return slog.Int(string(ExecutionProfileGapsKey), v)
}

// SlogAuthClientBackfillWritten counts records written.
func SlogAuthClientBackfillWritten(v int) slog.Attr {
	return slog.Int(string(AuthClientBackfillWrittenKey), v)
}

// SlogAuthClientBackfillSkipped counts guarded mappings skipped after their evidence changed.
func SlogAuthClientBackfillSkipped(v int64) slog.Attr {
	return slog.Int64(string(AuthClientBackfillSkippedKey), v)
}

// SlogAuthClientBackfillPendingGrants counts default auth permissions not yet granted.
func SlogAuthClientBackfillPendingGrants(v int) slog.Attr {
	return slog.Int(string(AuthClientBackfillPendingGrantsKey), v)
}

// SlogAuthClientBackfillAPIKeys lists the API keys a run added policy grants to.
func SlogAuthClientBackfillAPIKeys(v []string) slog.Attr {
	return slog.Any(string(AuthClientBackfillAPIKeysKey), v)
}

// SlogAuthClientBackfillRetired counts records retired.
func SlogAuthClientBackfillRetired(v int) slog.Attr {
	return slog.Int(string(AuthClientBackfillRetiredKey), v)
}

// SlogAuthClientBackfillUnresolved counts configured identities not recorded without a guess.
func SlogAuthClientBackfillUnresolved(v int) slog.Attr {
	return slog.Int(string(AuthClientBackfillUnresolvedKey), v)
}

func AuthClientID(v string) attribute.KeyValue { return AuthClientIDKey.String(v) }

// SlogAuthClientID identifies a typed auth client.
func SlogAuthClientID(v string) slog.Attr { return slog.String(string(AuthClientIDKey), v) }

func AuthClientType(v string) attribute.KeyValue { return AuthClientTypeKey.String(v) }

// SlogAuthClientType is a typed auth client's type.
func SlogAuthClientType(v string) slog.Attr { return slog.String(string(AuthClientTypeKey), v) }

func AuthClientOutcome(v string) attribute.KeyValue { return AuthClientOutcomeKey.String(v) }

// SlogAuthClientOutcome is the outcome of resolving a typed auth client.
func SlogAuthClientOutcome(v string) slog.Attr { return slog.String(string(AuthClientOutcomeKey), v) }

func AuthClientReason(v string) attribute.KeyValue { return AuthClientReasonKey.String(v) }

// SlogAuthClientReason is why resolving a typed auth client did not succeed.
func SlogAuthClientReason(v string) slog.Attr { return slog.String(string(AuthClientReasonKey), v) }

func UpstreamIssuerSurface(v string) attribute.KeyValue { return UpstreamIssuerSurfaceKey.String(v) }

// SlogUpstreamIssuerSurface is the serving surface of an outbound issuer comparison.
func SlogUpstreamIssuerSurface(v string) slog.Attr {
	return slog.String(string(UpstreamIssuerSurfaceKey), v)
}

func UpstreamIssuerSite(v string) attribute.KeyValue { return UpstreamIssuerSiteKey.String(v) }

// SlogUpstreamIssuerSite is the code site of an outbound issuer comparison.
func SlogUpstreamIssuerSite(v string) slog.Attr { return slog.String(string(UpstreamIssuerSiteKey), v) }

func UpstreamIssuerOutcome(v string) attribute.KeyValue { return UpstreamIssuerOutcomeKey.String(v) }

// SlogUpstreamIssuerOutcome is how an outbound issuer comparison came out.
func SlogUpstreamIssuerOutcome(v string) slog.Attr {
	return slog.String(string(UpstreamIssuerOutcomeKey), v)
}

func UpstreamIssuerSource(v string) attribute.KeyValue { return UpstreamIssuerSourceKey.String(v) }

// SlogUpstreamIssuerAssociationProvider is the one provider an MCP server's associations name.
func SlogUpstreamIssuerAssociationProvider(v string) slog.Attr {
	return slog.String(string(UpstreamIssuerAssociationProviderKey), v)
}

// SlogUpstreamIssuerAssociationProviders is how many providers an MCP server's associations name.
func SlogUpstreamIssuerAssociationProviders(v int64) slog.Attr {
	return slog.Int64(string(UpstreamIssuerAssociationProvidersKey), v)
}

// SlogUpstreamIssuerConsenter identifies whose consent a re-consent forecast is about.
func SlogUpstreamIssuerConsenter(v string) slog.Attr {
	return slog.String(string(UpstreamIssuerConsenterKey), v)
}

func MandatoryAuthzSurface(v string) attribute.KeyValue { return MandatoryAuthzSurfaceKey.String(v) }
func SlogMandatoryAuthzSurface(v string) slog.Attr {
	return slog.String(string(MandatoryAuthzSurfaceKey), v)
}
func MandatoryAuthzCaller(v string) attribute.KeyValue { return MandatoryAuthzCallerKey.String(v) }
func SlogMandatoryAuthzCaller(v string) slog.Attr {
	return slog.String(string(MandatoryAuthzCallerKey), v)
}
func MandatoryAuthzPrincipal(v string) attribute.KeyValue {
	return MandatoryAuthzPrincipalKey.String(v)
}
func SlogMandatoryAuthzPrincipal(v string) slog.Attr {
	return slog.String(string(MandatoryAuthzPrincipalKey), v)
}
func SlogMandatoryAuthzPrincipalID(v string) slog.Attr {
	return slog.String(string(MandatoryAuthzPrincipalIDKey), v)
}
func MandatoryAuthzLegacyAllowed(v bool) attribute.KeyValue {
	return MandatoryAuthzLegacyAllowedKey.Bool(v)
}
func SlogMandatoryAuthzLegacyAllowed(v bool) slog.Attr {
	return slog.Bool(string(MandatoryAuthzLegacyAllowedKey), v)
}
func MandatoryAuthzLegacyAuthCeiling(v bool) attribute.KeyValue {
	return MandatoryAuthzLegacyAuthCeilingKey.Bool(v)
}
func SlogMandatoryAuthzLegacyAuthCeiling(v bool) slog.Attr {
	return slog.Bool(string(MandatoryAuthzLegacyAuthCeilingKey), v)
}
func MandatoryAuthzOutcome(v string) attribute.KeyValue { return MandatoryAuthzOutcomeKey.String(v) }
func SlogMandatoryAuthzOutcome(v string) slog.Attr {
	return slog.String(string(MandatoryAuthzOutcomeKey), v)
}
func MandatoryAuthzSource(v string) attribute.KeyValue { return MandatoryAuthzSourceKey.String(v) }
func SlogMandatoryAuthzSource(v string) slog.Attr {
	return slog.String(string(MandatoryAuthzSourceKey), v)
}
func MandatoryAuthzReason(v string) attribute.KeyValue { return MandatoryAuthzReasonKey.String(v) }
func SlogMandatoryAuthzReason(v string) slog.Attr {
	return slog.String(string(MandatoryAuthzReasonKey), v)
}

// SlogSigintRequestedWindowSize records the configured message count including the target.
func SlogSigintRequestedWindowSize(v int) slog.Attr {
	return slog.Int(string(SigintRequestedWindowSizeKey), v)
}

// SlogSigintEffectiveWindowSize records the message count supplied to classification.
func SlogSigintEffectiveWindowSize(v int) slog.Attr {
	return slog.Int(string(SigintEffectiveWindowSizeKey), v)
}

// SlogSigintContentBudgetBytes records the payload limit used to construct context.
func SlogSigintContentBudgetBytes(v int) slog.Attr {
	return slog.Int(string(SigintContentBudgetBytesKey), v)
}

// SlogClassifierError records the classifier's safe operation and question failures.
func SlogClassifierError(err error) slog.Attr {
	return slog.String(string(ClassifierErrorKey), err.Error())
}

// SlogSigintEventID identifies the logical event independently of transport delivery.
func SlogSigintEventID(v string) slog.Attr { return slog.String(string(SigintEventIDKey), v) }

// SlogSigintEventKind namespaces the event identity within its tenant.
func SlogSigintEventKind(v string) slog.Attr { return slog.String(string(SigintEventKindKey), v) }

func SlogWideEvent() slog.Attr { return slog.Bool(string(WideEventKey), true) }

func Error(v error) attribute.KeyValue { return ErrorMessageKey.String(v.Error()) }
func SlogError(v error) slog.Attr      { return slog.String(string(ErrorMessageKey), v.Error()) }

func ErrorStack(v string) attribute.KeyValue { return ErrorStackKey.String(v) }
func SlogErrorStack(v string) slog.Attr      { return slog.String(string(ErrorStackKey), v) }

func ErrorKind(v string) attribute.KeyValue { return ErrorKindKey.String(v) }
func SlogErrorKind(v string) slog.Attr      { return slog.String(string(ErrorKindKey), v) }

func ErrorMessage(v string) attribute.KeyValue { return ErrorMessageKey.String(v) }
func SlogErrorMessage(v string) slog.Attr      { return slog.String(string(ErrorMessageKey), v) }

func ContainerID(v string) attribute.KeyValue { return ContainerIDKey.String(v) }
func SlogContainerID(v string) slog.Attr      { return slog.String(string(ContainerIDKey), v) }

func ContainerNetworkID(v string) attribute.KeyValue { return ContainerNetworkIDKey.String(v) }
func SlogContainerNetworkID(v string) slog.Attr {
	return slog.String(string(ContainerNetworkIDKey), v)
}

func FilePath(v string) attribute.KeyValue { return FilePathKey.String(v) }
func SlogFilePath(v string) slog.Attr      { return slog.String(string(FilePathKey), v) }

func HostName(v string) attribute.KeyValue { return HostNameKey.String(v) }
func SlogHostName(v string) slog.Attr      { return slog.String(string(HostNameKey), v) }

func HTTPReferrerHost(v string) attribute.KeyValue { return HTTPRefererHostKey.String(v) }
func SlogHTTPReferrerHost(v string) slog.Attr      { return slog.String(string(HTTPRefererHostKey), v) }

func HTTPRequestID(v string) attribute.KeyValue {
	return HTTPRequestIDKey.String(v)
}

func SlogHTTPRequestID(v string) slog.Attr {
	return slog.String(string(HTTPRequestIDKey), v)
}

func HTTPRequestHeaderReferer(v string) attribute.KeyValue {
	return HTTPRequestHeaderRefererKey.String(v)
}

func SlogHTTPRequestHeaderReferer(v string) slog.Attr {
	return slog.String(string(HTTPRequestHeaderRefererKey), v)
}

func HTTPRequestHeaderContentType(v string) attribute.KeyValue {
	return HTTPRequestHeaderContentTypeKey.String(v)
}

func SlogHTTPRequestHeaderContentType(v string) slog.Attr {
	return slog.String(string(HTTPRequestHeaderContentTypeKey), v)
}

func HTTPRequestHeaderUserAgent(v string) attribute.KeyValue {
	return HTTPRequestHeaderUserAgentKey.String(v)
}

func SlogHTTPRequestHeaderUserAgent(v string) slog.Attr {
	return slog.String(string(HTTPRequestHeaderUserAgentKey), v)
}

func HTTPRequestHeaderOrigin(v string) attribute.KeyValue {
	return HTTPRequestHeaderOriginKey.String(v)
}

func SlogHTTPRequestHeaderOrigin(v string) slog.Attr {
	return slog.String(string(HTTPRequestHeaderOriginKey), v)
}

func HTTPRequestHeaderSecFetchSite(v string) attribute.KeyValue {
	return HTTPRequestHeaderSecFetchSiteKey.String(v)
}

func SlogHTTPRequestHeaderSecFetchSite(v string) slog.Attr {
	return slog.String(string(HTTPRequestHeaderSecFetchSiteKey), v)
}

func HTTPRequestBody(v string) attribute.KeyValue { return HTTPRequestBodyKey.String(v) }
func SlogHTTPRequestBody(v string) slog.Attr      { return slog.String(string(HTTPRequestBodyKey), v) }

func HTTPRequestHeaders(v any) attribute.KeyValue {
	return HTTPRequestHeadersKey.String(fmt.Sprintf("%v", v))
}
func SlogHTTPRequestHeaders(v any) slog.Attr { return slog.Any(string(HTTPRequestHeadersKey), v) }

func HTTPRequestMethod(v string) attribute.KeyValue { return HTTPRequestMethodKey.String(v) }
func SlogHTTPRequestMethod(v string) slog.Attr      { return slog.String(string(HTTPRequestMethodKey), v) }

func HTTPResponseHeaderContentType(v string) attribute.KeyValue {
	return HTTPResponseHeaderContentTypeKey.String(v)
}

func SlogHTTPResponseHeaderContentType(v string) slog.Attr {
	return slog.String(string(HTTPResponseHeaderContentTypeKey), v)
}

func HTTPResponseHeaderContentEncoding(v string) attribute.KeyValue {
	return HTTPResponseHeaderContentEncodingKey.String(v)
}

func SlogHTTPResponseHeaderContentEncoding(v string) slog.Attr {
	return slog.String(string(HTTPResponseHeaderContentEncodingKey), v)
}

func HTTPResponseHeaderWWWAuthenticate(v string) attribute.KeyValue {
	return HTTPResponseHeaderWWWAuthenticateKey.String(v)
}

func SlogHTTPResponseHeaderWWWAuthenticate(v string) slog.Attr {
	return slog.String(string(HTTPResponseHeaderWWWAuthenticateKey), v)
}

func HTTPResponseStatusCode(v int) attribute.KeyValue { return HTTPResponseStatusCodeKey.Int(v) }
func SlogHTTPResponseStatusCode(v int) slog.Attr {
	return slog.Int(string(HTTPResponseStatusCodeKey), v)
}

func HTTPResponseOriginalStatusCode(v int) attribute.KeyValue {
	return HTTPResponseOriginalStatusCodeKey.Int(v)
}

func SlogHTTPResponseOriginalStatusCode(v int) slog.Attr {
	return slog.Int(string(HTTPResponseOriginalStatusCodeKey), v)
}

func HTTPResponseBody(v string) attribute.KeyValue { return HTTPResponseBodyKey.String(v) }
func SlogHTTPResponseBody(v string) slog.Attr {
	return slog.String(string(HTTPResponseBodyKey), v)
}

func HTTPRoute(v string) attribute.KeyValue { return HTTPRouteKey.String(v) }
func SlogHTTPRoute(v string) slog.Attr      { return slog.String(string(HTTPRouteKey), v) }

func HTTPServerRequestDuration(v float64) attribute.KeyValue {
	return HTTPServerRequestDurationKey.Float64(v)
}

func SlogHTTPServerRequestDuration(v float64) slog.Attr {
	return slog.Float64(string(HTTPServerRequestDurationKey), v)
}

func HookServerNameOverrideID(v string) attribute.KeyValue {
	return HookServerNameOverrideIDKey.String(v)
}

func SlogHookServerNameOverrideID(v string) slog.Attr {
	return slog.String(string(HookServerNameOverrideIDKey), v)
}

func HookDecision(v string) attribute.KeyValue { return HookDecisionKey.String(v) }
func SlogHookDecision(v string) slog.Attr      { return slog.String(string(HookDecisionKey), v) }

func HookRiskScanned(v bool) attribute.KeyValue { return HookRiskScannedKey.Bool(v) }
func HookLLMJudged(v bool) attribute.KeyValue   { return HookLLMJudgedKey.Bool(v) }

func SlogTelemetryPublishFailedCount(v int) slog.Attr {
	return slog.Int(string(TelemetryPublishFailedCountKey), v)
}

func SlogChatGPTComplianceTimestampFallbacks(v int) slog.Attr {
	return slog.Int(string(ChatGPTComplianceTimestampFallbacksKey), v)
}

func SlogCodexCloudTimestampFallbacks(v int) slog.Attr {
	return slog.Int(string(CodexCloudTimestampFallbacksKey), v)
}

func TelemetryCHOperation(v string) attribute.KeyValue { return TelemetryCHOperationKey.String(v) }

func TelemetryOverviewSource(v string) attribute.KeyValue {
	return TelemetryOverviewSourceKey.String(v)
}

func TelemetryCHRowCount(v int) attribute.KeyValue { return TelemetryCHRowCountKey.Int(v) }
func SlogTelemetryCHRowCount(v int) slog.Attr {
	return slog.Int(string(TelemetryCHRowCountKey), v)
}

func OTELLogEnricherName(v string) attribute.KeyValue { return OTELLogEnricherNameKey.String(v) }

func OTELMetricEnricherName(v string) attribute.KeyValue { return OTELMetricEnricherNameKey.String(v) }

func OTELSpanEnricherName(v string) attribute.KeyValue { return OTELSpanEnricherNameKey.String(v) }

func OTELSignal[V ~string](v V) attribute.KeyValue { return OTELSignalKey.String(string(v)) }
func SlogOTELSpanEnricherName(v string) slog.Attr {
	return slog.String(string(OTELSpanEnricherNameKey), v)
}

func HookEvent(v string) attribute.KeyValue { return HookEventKey.String(v) }
func SlogHookEvent(v string) slog.Attr      { return slog.String(string(HookEventKey), v) }

func HookSource(v string) attribute.KeyValue { return HookSourceKey.String(v) }
func SlogHookSource(v string) slog.Attr      { return slog.String(string(HookSourceKey), v) }

func HookBlockReason(v string) attribute.KeyValue { return HookBlockReasonKey.String(v) }
func SlogHookBlockReason(v string) slog.Attr      { return slog.String(string(HookBlockReasonKey), v) }

func IdentityMapEntryCount(v int) attribute.KeyValue { return IdentityMapEntryCountKey.Int(v) }
func SlogIdentityMapEntryCount(v int) slog.Attr      { return slog.Int(string(IdentityMapEntryCountKey), v) }

func SlogOAuthCaptureHosts(v []string) slog.Attr { return slog.Any(string(OAuthCaptureHostsKey), v) }

func TenantDimensionOrganizationCount(v int) attribute.KeyValue {
	return TenantDimensionOrganizationCountKey.Int(v)
}

func SlogTenantDimensionOrganizationCount(v int) slog.Attr {
	return slog.Int(string(TenantDimensionOrganizationCountKey), v)
}

func TenantDimensionProjectCount(v int) attribute.KeyValue {
	return TenantDimensionProjectCountKey.Int(v)
}

func SlogTenantDimensionProjectCount(v int) slog.Attr {
	return slog.Int(string(TenantDimensionProjectCountKey), v)
}

func TenantDimensionOrphanProjectCount(v int) attribute.KeyValue {
	return TenantDimensionOrphanProjectCountKey.Int(v)
}

func SlogTenantDimensionOrphanProjectCount(v int) slog.Attr {
	return slog.Int(string(TenantDimensionOrphanProjectCountKey), v)
}

func HookHasPluginAuth(v bool) attribute.KeyValue { return HookHasPluginAuthKey.Bool(v) }
func SlogHookHasPluginAuth(v bool) slog.Attr      { return slog.Bool(string(HookHasPluginAuthKey), v) }

func HookHasAPIKey(v bool) attribute.KeyValue { return HookHasAPIKeyKey.Bool(v) }
func SlogHookHasAPIKey(v bool) slog.Attr      { return slog.Bool(string(HookHasAPIKeyKey), v) }

func HookHostname(v string) attribute.KeyValue { return HookHostnameKey.String(v) }
func SlogHookHostname(v string) slog.Attr      { return slog.String(string(HookHostnameKey), v) }

func SlogAgentDeviceSerial(v string) slog.Attr {
	return slog.String(string(AgentDeviceSerialKey), v)
}

func SlogAgentDeviceHostname(v string) slog.Attr {
	return slog.String(string(AgentDeviceHostnameKey), v)
}

func SlogAgentDeviceEnvironment(v string) slog.Attr {
	return slog.String(string(AgentDeviceEnvironmentKey), v)
}

func SlogAgentCrashID(v string) slog.Attr {
	return slog.String(string(AgentCrashIDKey), v)
}

func SlogAgentCrashKind(v string) slog.Attr {
	return slog.String(string(AgentCrashKindKey), v)
}

func SlogAgentCrashComponent(v string) slog.Attr {
	return slog.String(string(AgentCrashComponentKey), v)
}

func SlogAgentCrashSignature(v string) slog.Attr {
	return slog.String(string(AgentCrashSignatureKey), v)
}

func SlogAgentCrashOccurredAt(v string) slog.Attr {
	return slog.String(string(AgentCrashOccurredAtKey), v)
}

func SlogAgentCrashCount(v int) slog.Attr {
	return slog.Int(string(AgentCrashCountKey), v)
}

func SlogSecretScanningType(v string) slog.Attr {
	return slog.String(string(SecretScanningTypeKey), v)
}

func SlogSecretScanningSource(v string) slog.Attr {
	return slog.String(string(SecretScanningSourceKey), v)
}

func SlogSecretScanningLocation(v string) slog.Attr {
	return slog.String(string(SecretScanningLocationKey), v)
}

func SlogSecretScanningPublicKeyID(v string) slog.Attr {
	return slog.String(string(SecretScanningPublicKeyIDKey), v)
}

func SlogSecretScanningMatchCount(v int) slog.Attr {
	return slog.Int(string(SecretScanningMatchCountKey), v)
}

func SlogSecretScanningLookupCount(v int) slog.Attr {
	return slog.Int(string(SecretScanningLookupCountKey), v)
}

func SlogSecretScanningRevokedCount(v int) slog.Attr {
	return slog.Int(string(SecretScanningRevokedCountKey), v)
}

func SlogSecretScanningEmailRecipientCount(v int) slog.Attr {
	return slog.Int(string(SecretScanningEmailRecipientCountKey), v)
}

func SecretScanningFetchReason(v string) attribute.KeyValue {
	return SecretScanningFetchReasonKey.String(v)
}

func SlogAgentCrashSchemaVersion(v int) slog.Attr {
	return slog.Int(string(AgentCrashSchemaVersionKey), v)
}

func SlogAgentCrashOtherGoroutines(v int) slog.Attr {
	return slog.Int(string(AgentCrashOtherGoroutinesKey), v)
}

func SlogAgentCrashRollbackFrom(v string) slog.Attr {
	return slog.String(string(AgentCrashRollbackFromKey), v)
}

func SlogAgentCrashRollbackTo(v string) slog.Attr {
	return slog.String(string(AgentCrashRollbackToKey), v)
}

func SlogAgentBuildBinary(v string) slog.Attr {
	return slog.String(string(AgentBuildBinaryKey), v)
}

func SlogAgentBuildVersion(v string) slog.Attr {
	return slog.String(string(AgentBuildVersionKey), v)
}

func SlogAgentBuildChannel(v string) slog.Attr {
	return slog.String(string(AgentBuildChannelKey), v)
}

func SlogAgentBuildOS(v string) slog.Attr {
	return slog.String(string(AgentBuildOSKey), v)
}

func SlogAgentBuildArch(v string) slog.Attr {
	return slog.String(string(AgentBuildArchKey), v)
}

func SlogAgentBuildOSVersion(v string) slog.Attr {
	return slog.String(string(AgentBuildOSVersionKey), v)
}

func HookReplayed(v bool) attribute.KeyValue { return HookReplayedKey.Bool(v) }
func SlogHookReplayed(v bool) slog.Attr      { return slog.Bool(string(HookReplayedKey), v) }

func HookDeviceOS(v string) attribute.KeyValue { return HookDeviceOSKey.String(v) }
func SlogHookDeviceOS(v string) slog.Attr      { return slog.String(string(HookDeviceOSKey), v) }

func SlogHookDeviceArch(v string) slog.Attr { return slog.String(string(HookDeviceArchKey), v) }

func HookDeviceBinaryVersion(v string) attribute.KeyValue {
	return HookDeviceBinaryVersionKey.String(v)
}
func SlogHookDeviceBinaryVersion(v string) slog.Attr {
	return slog.String(string(HookDeviceBinaryVersionKey), v)
}

func HookDeviceHarness(v string) attribute.KeyValue { return HookDeviceHarnessKey.String(v) }
func SlogHookDeviceHarness(v string) slog.Attr      { return slog.String(string(HookDeviceHarnessKey), v) }

func HookDeliveryEventType(v string) attribute.KeyValue { return HookDeliveryEventTypeKey.String(v) }
func SlogHookDeliveryEventType(v string) slog.Attr {
	return slog.String(string(HookDeliveryEventTypeKey), v)
}

func HookDeliveryPhase(v string) attribute.KeyValue { return HookDeliveryPhaseKey.String(v) }
func SlogHookDeliveryPhase(v string) slog.Attr      { return slog.String(string(HookDeliveryPhaseKey), v) }

func HookDeliveryCause(v string) attribute.KeyValue { return HookDeliveryCauseKey.String(v) }
func SlogHookDeliveryCause(v string) slog.Attr      { return slog.String(string(HookDeliveryCauseKey), v) }

func HookInstallCause(v string) attribute.KeyValue { return HookInstallCauseKey.String(v) }
func SlogHookInstallCause(v string) slog.Attr      { return slog.String(string(HookInstallCauseKey), v) }

func HookInstallVersion(v string) attribute.KeyValue { return HookInstallVersionKey.String(v) }
func SlogHookInstallVersion(v string) slog.Attr      { return slog.String(string(HookInstallVersionKey), v) }

func SlogHookDeliveryStatusCode(v int) slog.Attr {
	return slog.Int(string(HookDeliveryStatusCodeKey), v)
}

func SlogHookDeliveryElapsedMs(v int) slog.Attr { return slog.Int(string(HookDeliveryElapsedMsKey), v) }

func SlogHookDeliveryAttempts(v int) slog.Attr { return slog.Int(string(HookDeliveryAttemptsKey), v) }

func SlogHookDeliverySpoolDepth(v int) slog.Attr {
	return slog.Int(string(HookDeliverySpoolDepthKey), v)
}

func ServerAddress(v string) attribute.KeyValue { return ServerAddressKey.String(v) }
func SlogServerAddress(v string) slog.Attr      { return slog.String(string(ServerAddressKey), v) }
func ServerPort(v int) attribute.KeyValue       { return ServerPortKey.Int(v) }
func LogRecordUID(v string) attribute.KeyValue  { return LogRecordUIDKey.String(v) }
func SlogServerPort(v int) slog.Attr            { return slog.Int(string(ServerPortKey), v) }

func ServiceName(v string) attribute.KeyValue { return ServiceNameKey.String(v) }
func SlogServiceName(v string) slog.Attr      { return slog.String(string(ServiceNameKey), v) }

func ServiceEnv(v string) attribute.KeyValue { return ServiceEnvKey.String(v) }
func SlogServiceEnv(v string) slog.Attr      { return slog.String(string(ServiceEnvKey), v) }

func ServiceVersion(v string) attribute.KeyValue { return ServiceVersionKey.String(v) }
func SlogServiceVersion(v string) slog.Attr      { return slog.String(string(ServiceVersionKey), v) }

func URLDomain(v string) attribute.KeyValue { return URLDomainKey.String(v) }
func SlogURLDomain(v string) slog.Attr      { return slog.String(string(URLDomainKey), v) }

func URLFull(v string) attribute.KeyValue { return URLFullKey.String(v) }
func SlogURLFull(v string) slog.Attr      { return slog.String(string(URLFullKey), v) }

func URLOriginal(v string) attribute.KeyValue { return URLOriginalKey.String(v) }
func SlogURLOriginal(v string) slog.Attr      { return slog.String(string(URLOriginalKey), v) }

func UserID(v string) attribute.KeyValue { return UserIDKey.String(v) }
func SlogUserID(v string) slog.Attr      { return slog.String(string(UserIDKey), v) }

func ExternalUserID(v string) attribute.KeyValue { return ExternalUserIDKey.String(v) }
func SlogExternalUserID(v string) slog.Attr      { return slog.String(string(ExternalUserIDKey), v) }

func RequestAuthAccountType(v string) attribute.KeyValue { return RequestAuthAccountTypeKey.String(v) }
func SlogRequestAuthAccountType(v string) slog.Attr {
	return slog.String(string(RequestAuthAccountTypeKey), v)
}

func RequestAuthAPIKeyID(v string) attribute.KeyValue { return RequestAuthAPIKeyIDKey.String(v) }
func SlogRequestAuthAPIKeyID(v string) slog.Attr {
	return slog.String(string(RequestAuthAPIKeyIDKey), v)
}

func RequestAuthOrganizationID(v string) attribute.KeyValue {
	return RequestAuthOrganizationIDKey.String(v)
}

func SlogRequestAuthOrganizationID(v string) slog.Attr {
	return slog.String(string(RequestAuthOrganizationIDKey), v)
}

func RequestAuthOrganizationSlug(v string) attribute.KeyValue {
	return RequestAuthOrganizationSlugKey.String(v)
}

func SlogRequestAuthOrganizationSlug(v string) slog.Attr {
	return slog.String(string(RequestAuthOrganizationSlugKey), v)
}

func RequestAuthProjectID(v string) attribute.KeyValue { return RequestAuthProjectIDKey.String(v) }
func SlogRequestAuthProjectID(v string) slog.Attr {
	return slog.String(string(RequestAuthProjectIDKey), v)
}

func RequestAuthProjectSlug(v string) attribute.KeyValue { return RequestAuthProjectSlugKey.String(v) }
func SlogRequestAuthProjectSlug(v string) slog.Attr {
	return slog.String(string(RequestAuthProjectSlugKey), v)
}

func RequestAuthSessionScheme(matched bool) attribute.KeyValue {
	return RequestAuthSchemeSessionKey.Bool(matched)
}

func SlogRequestAuthSessionScheme(matched bool) slog.Attr {
	return slog.Bool(string(RequestAuthSchemeSessionKey), matched)
}

func RequestAuthProjectScheme(matched bool) attribute.KeyValue {
	return RequestAuthSchemeProjectKey.Bool(matched)
}

func SlogRequestAuthProjectScheme(matched bool) slog.Attr {
	return slog.Bool(string(RequestAuthSchemeProjectKey), matched)
}

func RequestAuthAPIKeyScheme(matched bool) attribute.KeyValue {
	return RequestAuthSchemeAPIKeyKey.Bool(matched)
}

func SlogRequestAuthAPIKeyScheme(matched bool) slog.Attr {
	return slog.Bool(string(RequestAuthSchemeAPIKeyKey), matched)
}

func RequestAuthUserEmail(v string) attribute.KeyValue { return RequestAuthUserEmailKey.String(v) }
func SlogRequestAuthUserEmail(v string) slog.Attr {
	return slog.String(string(RequestAuthUserEmailKey), v)
}

func RequestAuthUserID(v string) attribute.KeyValue { return RequestAuthUserIDKey.String(v) }
func SlogRequestAuthUserID(v string) slog.Attr      { return slog.String(string(RequestAuthUserIDKey), v) }

func RequestAuthUserExternalID(v string) attribute.KeyValue {
	return RequestAuthUserExternalIDKey.String(v)
}

func SlogRequestAuthUserExternalID(v string) slog.Attr {
	return slog.String(string(RequestAuthUserExternalIDKey), v)
}

func RequestAuthSchemeAPIKeyError(v string) attribute.KeyValue {
	return RequestAuthSchemeAPIKeyErrorKey.String(v)
}

func SlogRequestAuthSchemeAPIKeyError(v string) slog.Attr {
	return slog.String(string(RequestAuthSchemeAPIKeyErrorKey), v)
}

func RequestAuthSchemeSessionError(v string) attribute.KeyValue {
	return RequestAuthSchemeSessionErrorKey.String(v)
}

func SlogRequestAuthSchemeSessionError(v string) slog.Attr {
	return slog.String(string(RequestAuthSchemeSessionErrorKey), v)
}

func RequestAuthSchemeProjectSlugError(v string) attribute.KeyValue {
	return RequestAuthSchemeProjectSlugErrorKey.String(v)
}

func SlogRequestAuthSchemeProjectSlugError(v string) slog.Attr {
	return slog.String(string(RequestAuthSchemeProjectSlugErrorKey), v)
}

func RequestCustomDomainID(v string) attribute.KeyValue { return RequestCustomDomainIDKey.String(v) }
func SlogRequestCustomDomainID(v string) slog.Attr {
	return slog.String(string(RequestCustomDomainIDKey), v)
}

func RequestCustomDomainName(v string) attribute.KeyValue {
	return RequestCustomDomainNameKey.String(v)
}

func SlogRequestCustomDomainName(v string) slog.Attr {
	return slog.String(string(RequestCustomDomainNameKey), v)
}

func APIKeyID(v string) attribute.KeyValue { return APIKeyIDKey.String(v) }
func SlogAPIKeyID(v string) slog.Attr      { return slog.String(string(APIKeyIDKey), v) }
func SlogAPIKeyCreatedAt(v time.Time) slog.Attr {
	return slog.Time(string(APIKeyCreatedAtKey), v)
}

// SlogAPIKeyLastAccessedAt records when a key was last used; a key never used
// is recorded as the zero time.
func SlogAPIKeyLastAccessedAt(v time.Time) slog.Attr {
	return slog.Time(string(APIKeyLastAccessedAtKey), v)
}
func SlogIdleAPIKeysRevoked(v int) slog.Attr { return slog.Int(string(IdleAPIKeysRevokedKey), v) }
func SlogIdleAPIKeysDryRun(v int) slog.Attr  { return slog.Int(string(IdleAPIKeysDryRunKey), v) }
func SlogIdleAPIKeysOutOfTime(v bool) slog.Attr {
	return slog.Bool(string(IdleAPIKeysOutOfTimeKey), v)
}

func Actual(v any) attribute.KeyValue { return ActualKey.String(fmt.Sprintf("%v", v)) }
func SlogActual(v any) slog.Attr      { return slog.Any(string(ActualKey), v) }

func DeprecatedFields(v []string) attribute.KeyValue { return DeprecatedFieldsKey.StringSlice(v) }
func SlogDeprecatedFields(v []string) slog.Attr      { return slog.Any(string(DeprecatedFieldsKey), v) }

func Event(v string) attribute.KeyValue { return EventKey.String(v) }
func SlogEvent(v string) slog.Attr      { return slog.String(string(EventKey), v) }

func ErrorType[V ~string](v V) attribute.KeyValue { return ErrorTypeKey.String(string(v)) }
func SlogErrorType(v string) slog.Attr            { return slog.String(string(ErrorTypeKey), v) }

func StripeErrorCode(v string) attribute.KeyValue { return StripeErrorCodeKey.String(v) }
func SlogStripeErrorCode(v string) slog.Attr {
	return slog.String(string(StripeErrorCodeKey), v)
}

func StripeWebhookEventID(v string) attribute.KeyValue { return StripeWebhookEventIDKey.String(v) }
func SlogStripeWebhookEventID(v string) slog.Attr {
	return slog.String(string(StripeWebhookEventIDKey), v)
}

func Expected(v any) attribute.KeyValue { return ExpectedKey.String(fmt.Sprintf("%v", v)) }
func SlogExpected(v any) slog.Attr      { return slog.Any(string(ExpectedKey), v) }

func Name(v string) attribute.KeyValue { return NameKey.String(v) }
func SlogName(v string) slog.Attr      { return slog.String(string(NameKey), v) }

func Reason(v string) attribute.KeyValue { return ReasonKey.String(v) }
func SlogReason(v string) slog.Attr      { return slog.String(string(ReasonKey), v) }

func SpanID(v string) attribute.KeyValue { return SpanIDKey.String(v) }
func SlogSpanID(v string) slog.Attr      { return slog.String(string(SpanIDKey), v) }

func TraceID(v string) attribute.KeyValue { return TraceIDKey.String(v) }
func SlogTraceID(v string) slog.Attr      { return slog.String(string(TraceIDKey), v) }

func SlogLiteLLMCallID(v string) slog.Attr {
	return slog.String(string(LiteLLMCallIDKey), v)
}

func SlogLiteLLMTraceID(v string) slog.Attr {
	return slog.String(string(LiteLLMTraceIDKey), v)
}

func DataDogGitCommitSHA(v string) attribute.KeyValue { return DataDogGitCommitSHAKey.String(v) }
func SlogDataDogGitCommitSHA(v string) slog.Attr {
	return slog.String(string(DataDogGitCommitSHAKey), v)
}

func DataDogGitRepoURL(v string) attribute.KeyValue { return DataDogGitRepoURLKey.String(v) }
func SlogDataDogGitRepoURL(v string) slog.Attr      { return slog.String(string(DataDogGitRepoURLKey), v) }

func DataDogTraceID(v string) attribute.KeyValue { return DataDogTraceIDKey.String(v) }
func SlogDataDogTraceID(v string) slog.Attr {
	return slog.String(string(DataDogTraceIDKey), v)
}

func DataDogSpanID(v string) attribute.KeyValue { return DataDogSpanIDKey.String(v) }
func SlogDataDogSpanID(v string) slog.Attr {
	return slog.String(string(DataDogSpanIDKey), v)
}

func FlyAppName(v string) attribute.KeyValue { return FlyAppNameKey.String(v) }
func SlogFlyAppName(v string) slog.Attr      { return slog.String(string(FlyAppNameKey), v) }

func FlyOrgID(v string) attribute.KeyValue { return FlyOrgIDKey.String(v) }
func SlogFlyOrgID(v string) slog.Attr      { return slog.String(string(FlyOrgIDKey), v) }

func FlyOrgSlug(v string) attribute.KeyValue { return FlyOrgSlugKey.String(v) }
func SlogFlyOrgSlug(v string) slog.Attr      { return slog.String(string(FlyOrgSlugKey), v) }

func FlyMachineIDs(v []string) attribute.KeyValue { return FlyMachineIDsKey.StringSlice(v) }
func SlogFlyMachineIDs(v []string) slog.Attr      { return slog.Any(string(FlyMachineIDsKey), v) }

func CommandSearchKind(v string) attribute.KeyValue { return CommandSearchKindKey.String(v) }
func SlogCommandSearchKind(v string) slog.Attr {
	return slog.String(string(CommandSearchKindKey), v)
}
func CommandSearchDurationMS(v int64) attribute.KeyValue { return CommandSearchDurationMSKey.Int64(v) }
func SlogCommandSearchDurationMS(v int64) slog.Attr {
	return slog.Int64(string(CommandSearchDurationMSKey), v)
}
func CommandSearchItemCount(v int) attribute.KeyValue { return CommandSearchItemCountKey.Int(v) }
func SlogCommandSearchItemCount(v int) slog.Attr {
	return slog.Int(string(CommandSearchItemCountKey), v)
}
func CommandSearchFailed(v bool) attribute.KeyValue { return CommandSearchFailedKey.Bool(v) }
func SlogCommandSearchFailed(v bool) slog.Attr {
	return slog.Bool(string(CommandSearchFailedKey), v)
}
func CommandSearchPayloadEstimateBytes(v int) attribute.KeyValue {
	return CommandSearchPayloadEstimateBytesKey.Int(v)
}
func SlogCommandSearchPayloadEstimateBytes(v int) slog.Attr {
	return slog.Int(string(CommandSearchPayloadEstimateBytesKey), v)
}
func CommandSearchAdapterCount(v int) attribute.KeyValue { return CommandSearchAdapterCountKey.Int(v) }
func SlogCommandSearchAdapterCount(v int) slog.Attr {
	return slog.Int(string(CommandSearchAdapterCountKey), v)
}
func CommandSearchPartial(v bool) attribute.KeyValue { return CommandSearchPartialKey.Bool(v) }
func SlogCommandSearchPartial(v bool) slog.Attr {
	return slog.Bool(string(CommandSearchPartialKey), v)
}
func CommandSearchTimedOut(v bool) attribute.KeyValue { return CommandSearchTimedOutKey.Bool(v) }
func SlogCommandSearchTimedOut(v bool) slog.Attr {
	return slog.Bool(string(CommandSearchTimedOutKey), v)
}
func CommandSearchFailedKindCount(v int) attribute.KeyValue {
	return CommandSearchFailedKindCountKey.Int(v)
}
func SlogCommandSearchFailedKindCount(v int) slog.Attr {
	return slog.Int(string(CommandSearchFailedKindCountKey), v)
}

func ValueAny(v any) attribute.KeyValue       { return ValueKey.String(fmt.Sprintf("%v", v)) }
func SlogValueAny(v any) slog.Attr            { return slog.Any(string(ValueKey), v) }
func ValueString(v string) attribute.KeyValue { return ValueKey.String(v) }
func SlogValueString(v string) slog.Attr      { return slog.String(string(ValueKey), v) }
func ValueInt(v int) attribute.KeyValue       { return ValueKey.Int(v) }
func SlogValueInt(v int) slog.Attr            { return slog.Int(string(ValueKey), v) }

func GoaService(v string) attribute.KeyValue { return GoaServiceKey.String(v) }
func SlogGoaService(v string) slog.Attr      { return slog.String(string(GoaServiceKey), v) }

func GoaMethod(v string) attribute.KeyValue { return GoaMethodKey.String(v) }
func SlogGoaMethod(v string) slog.Attr      { return slog.String(string(GoaMethodKey), v) }

func AuthAccountType(v string) attribute.KeyValue { return AuthAccountTypeKey.String(v) }
func SlogAuthAccountType(v string) slog.Attr      { return slog.String(string(AuthAccountTypeKey), v) }

func AuthAPIKeyID(v string) attribute.KeyValue { return AuthAPIKeyIDKey.String(v) }
func SlogAuthAPIKeyID(v string) slog.Attr      { return slog.String(string(AuthAPIKeyIDKey), v) }

func AuthOrganizationID(v string) attribute.KeyValue { return AuthOrganizationIDKey.String(v) }
func SlogAuthOrganizationID(v string) slog.Attr      { return slog.String(string(AuthOrganizationIDKey), v) }

func AuthOrganizationSlug(v string) attribute.KeyValue { return AuthOrganizationSlugKey.String(v) }
func SlogAuthOrganizationSlug(v string) slog.Attr {
	return slog.String(string(AuthOrganizationSlugKey), v)
}

func AuthProjectID(v string) attribute.KeyValue { return AuthProjectIDKey.String(v) }
func SlogAuthProjectID(v string) slog.Attr      { return slog.String(string(AuthProjectIDKey), v) }

func AuthProjectSlug(v string) attribute.KeyValue { return AuthProjectSlugKey.String(v) }
func SlogAuthProjectSlug(v string) slog.Attr      { return slog.String(string(AuthProjectSlugKey), v) }

func AuthScheme(v string) attribute.KeyValue { return AuthSchemeKey.String(v) }
func SlogAuthScheme(v string) slog.Attr      { return slog.String(string(AuthSchemeKey), v) }

func AuthUserEmail(v string) attribute.KeyValue { return AuthUserEmailKey.String(v) }
func SlogAuthUserEmail(v string) slog.Attr      { return slog.String(string(AuthUserEmailKey), v) }

func AuthAuthenticationMethod(v string) attribute.KeyValue {
	return AuthAuthenticationMethodKey.String(v)
}
func SlogAuthAuthenticationMethod(v string) slog.Attr {
	return slog.String(string(AuthAuthenticationMethodKey), v)
}
func SlogAuthSignInFlow(v string) slog.Attr      { return slog.String(string(AuthSignInFlowKey), v) }
func AuthSignInFlow(v string) attribute.KeyValue { return AuthSignInFlowKey.String(v) }
func SignInRecordOutcome(v string) attribute.KeyValue {
	return SignInRecordOutcomeKey.String(v)
}
func SlogSignInRecordOutcome(v string) slog.Attr {
	return slog.String(string(SignInRecordOutcomeKey), v)
}
func SignInRevokeReason(v string) attribute.KeyValue { return SignInRevokeReasonKey.String(v) }
func SignInDeliveryKind(v string) attribute.KeyValue { return SignInDeliveryKindKey.String(v) }
func SlogSignInDeliveryKind(v string) slog.Attr {
	return slog.String(string(SignInDeliveryKindKey), v)
}
func SlogAuthWorkOSSessionFingerprint(v string) slog.Attr {
	return slog.String(string(AuthWorkOSSessionFingerprintKey), v)
}
func AuthImpersonatorEmail(v string) attribute.KeyValue { return AuthImpersonatorEmailKey.String(v) }
func SlogAuthImpersonatorEmail(v string) slog.Attr {
	return slog.String(string(AuthImpersonatorEmailKey), v)
}

func AuthUserID(v string) attribute.KeyValue { return AuthUserIDKey.String(v) }
func SlogAuthUserID(v string) slog.Attr      { return slog.String(string(AuthUserIDKey), v) }

func AuthUserExternalID(v string) attribute.KeyValue { return AuthUserExternalIDKey.String(v) }
func SlogAuthUserExternalID(v string) slog.Attr      { return slog.String(string(AuthUserExternalIDKey), v) }

func TopicProtoName[S ~string](v S) attribute.KeyValue { return TopicProtoNameKey.String(string(v)) }
func SlogTopicProtoName[S ~string](v S) slog.Attr {
	return slog.String(string(TopicProtoNameKey), string(v))
}

func SubscriptionProtoName[S ~string](v S) attribute.KeyValue {
	return SubscriptionProtoNameKey.String(string(v))
}

func SlogSubscriptionProtoName[S ~string](v S) slog.Attr {
	return slog.String(string(SubscriptionProtoNameKey), string(v))
}

func SubscriberBatchSize(v int) attribute.KeyValue { return SubscriberBatchSizeKey.Int(v) }
func SlogSubscriberBatchSize(v int) slog.Attr      { return slog.Int(string(SubscriberBatchSizeKey), v) }

func AssetID(v string) attribute.KeyValue { return AssetIDKey.String(v) }
func SlogAssetID(v string) slog.Attr      { return slog.String(string(AssetIDKey), v) }

func AssetURL(v string) attribute.KeyValue { return AssetURLKey.String(v) }
func SlogAssetURL(v string) slog.Attr      { return slog.String(string(AssetURLKey), v) }

func ChatID(v string) attribute.KeyValue { return ChatIDKey.String(v) }
func SlogChatID(v string) slog.Attr      { return slog.String(string(ChatIDKey), v) }
func SlogChatExternalID(v string) slog.Attr {
	return slog.String(string(ChatExternalIDKey), v)
}

func ChatContentPartID(v string) attribute.KeyValue { return ChatContentPartIDKey.String(v) }
func SlogChatContentPartID(v string) slog.Attr {
	return slog.String(string(ChatContentPartIDKey), v)
}

func MessageID(v string) attribute.KeyValue { return MessageIDKey.String(v) }
func SlogMessageID(v string) slog.Attr      { return slog.String(string(MessageIDKey), v) }

func CacheKey(v string) attribute.KeyValue { return CacheKeyKey.String(v) }
func SlogCacheKey(v string) slog.Attr      { return slog.String(string(CacheKeyKey), v) }

func CacheNamespace(v string) attribute.KeyValue { return CacheNamespaceKey.String(v) }
func SlogCacheNamespace(v string) slog.Attr      { return slog.String(string(CacheNamespaceKey), v) }

func CIMDOrigin(v string) attribute.KeyValue { return CIMDOriginKey.String(v) }
func SlogCIMDOrigin(v string) slog.Attr      { return slog.String(string(CIMDOriginKey), v) }

func CIMDValidationReason[V ~string](v V) attribute.KeyValue {
	return CIMDValidationReasonKey.String(string(v))
}

func SlogCIMDValidationReason[V ~string](v V) slog.Attr {
	return slog.String(string(CIMDValidationReasonKey), string(v))
}

func SlogCIMDCrossOriginRedirectOrigins(v []string) slog.Attr {
	return slog.Any(string(CIMDCrossOriginRedirectOriginsKey), v)
}

func CIMDAdmissionMode[V ~string](v V) attribute.KeyValue {
	return CIMDAdmissionModeKey.String(string(v))
}

func SlogCIMDAdmissionMode[V ~string](v V) slog.Attr {
	return slog.String(string(CIMDAdmissionModeKey), string(v))
}

func CIMDAdmissionOutcome[V ~string](v V) attribute.KeyValue {
	return CIMDAdmissionOutcomeKey.String(string(v))
}

func SlogCIMDAdmissionOutcome[V ~string](v V) slog.Attr {
	return slog.String(string(CIMDAdmissionOutcomeKey), string(v))
}

func CIMDCandidateOutcome[V ~string](v V) attribute.KeyValue {
	return CIMDCandidateOutcomeKey.String(string(v))
}

func SlogCIMDCandidateOutcome[V ~string](v V) slog.Attr {
	return slog.String(string(CIMDCandidateOutcomeKey), string(v))
}

func DCRRegistrationOutcome[V ~string](v V) attribute.KeyValue {
	return DCRRegistrationOutcomeKey.String(string(v))
}

func SlogDCRRegistrationOutcome[V ~string](v V) slog.Attr {
	return slog.String(string(DCRRegistrationOutcomeKey), string(v))
}

func DCRRegistrationReason[V ~string](v V) attribute.KeyValue {
	return DCRRegistrationReasonKey.String(string(v))
}

func SlogDCRRegistrationReason[V ~string](v V) slog.Attr {
	return slog.String(string(DCRRegistrationReasonKey), string(v))
}

func DCRAdmissionMode[V ~string](v V) attribute.KeyValue {
	return DCRAdmissionModeKey.String(string(v))
}

func SlogDCRAdmissionMode[V ~string](v V) slog.Attr {
	return slog.String(string(DCRAdmissionModeKey), string(v))
}

func JWKSOrigin(v string) attribute.KeyValue { return JWKSOriginKey.String(v) }
func SlogJWKSOrigin(v string) slog.Attr      { return slog.String(string(JWKSOriginKey), v) }

func JWKSValidationReason[V ~string](v V) attribute.KeyValue {
	return JWKSValidationReasonKey.String(string(v))
}

func SlogJWKSValidationReason[V ~string](v V) slog.Attr {
	return slog.String(string(JWKSValidationReasonKey), string(v))
}

func Component(v string) attribute.KeyValue { return ComponentKey.String(v) }
func SlogComponent(v string) slog.Attr      { return slog.String(string(ComponentKey), v) }

func DBDeletedRowsCount(v int64) attribute.KeyValue { return DBDeletedRowsCountKey.Int64(v) }
func SlogDBDeletedRowsCount(v int64) slog.Attr      { return slog.Int64(string(DBDeletedRowsCountKey), v) }
func DBUpdatedRowsCount(v int64) attribute.KeyValue { return DBUpdatedRowsCountKey.Int64(v) }
func SlogDBUpdatedRowsCount(v int64) slog.Attr      { return slog.Int64(string(DBUpdatedRowsCountKey), v) }

func DeploymentID(v string) attribute.KeyValue { return DeploymentIDKey.String(v) }
func SlogDeploymentID(v string) slog.Attr      { return slog.String(string(DeploymentIDKey), v) }

func DeploymentFunctionsAccessID(v string) attribute.KeyValue {
	return DeploymentFunctionsAccessIDKey.String(v)
}

func SlogDeploymentFunctionsAccessID(v string) slog.Attr {
	return slog.String(string(DeploymentFunctionsAccessIDKey), v)
}

func DeploymentFunctionsID(v string) attribute.KeyValue { return DeploymentFunctionsIDKey.String(v) }
func SlogDeploymentFunctionsID(v string) slog.Attr {
	return slog.String(string(DeploymentFunctionsIDKey), v)
}

func DeploymentFunctionsName(v string) attribute.KeyValue {
	return DeploymentFunctionsNameKey.String(v)
}

func SlogDeploymentFunctionsName(v string) slog.Attr {
	return slog.String(string(DeploymentFunctionsNameKey), v)
}

func DeploymentFunctionsSlug[V ~string](v V) attribute.KeyValue {
	return DeploymentFunctionsSlugKey.String(string(v))
}

func SlogDeploymentFunctionsSlug[V ~string](v V) slog.Attr {
	return slog.String(string(DeploymentFunctionsSlugKey), string(v))
}

func FunctionID(v string) attribute.KeyValue { return FunctionIDKey.String(v) }
func SlogFunctionID(v string) slog.Attr      { return slog.String(string(FunctionIDKey), v) }

func DeploymentOpenAPIID(v string) attribute.KeyValue { return DeploymentOpenAPIIDKey.String(v) }
func SlogDeploymentOpenAPIID(v string) slog.Attr {
	return slog.String(string(DeploymentOpenAPIIDKey), v)
}

func DeploymentOpenAPIName(v string) attribute.KeyValue { return DeploymentOpenAPINameKey.String(v) }
func SlogDeploymentOpenAPIName(v string) slog.Attr {
	return slog.String(string(DeploymentOpenAPINameKey), v)
}

func DeploymentOpenAPIParser(v string) attribute.KeyValue {
	return DeploymentOpenAPIParserKey.String(v)
}

func SlogDeploymentOpenAPIParser(v string) slog.Attr {
	return slog.String(string(DeploymentOpenAPIParserKey), v)
}

func DeploymentOpenAPISlug[V ~string](v V) attribute.KeyValue {
	return DeploymentOpenAPISlugKey.String(string(v))
}

func SlogDeploymentOpenAPISlug[V ~string](v V) slog.Attr {
	return slog.String(string(DeploymentOpenAPISlugKey), string(v))
}

func DeploymentStatus(v string) attribute.KeyValue { return DeploymentStatusKey.String(v) }
func SlogDeploymentStatus(v string) slog.Attr      { return slog.String(string(DeploymentStatusKey), v) }

func EnvironmentID(v string) attribute.KeyValue { return EnvironmentIDKey.String(v) }
func SlogEnvironmentID(v string) slog.Attr      { return slog.String(string(EnvironmentIDKey), v) }

func EnvironmentSlug(v string) attribute.KeyValue { return EnvironmentSlugKey.String(v) }
func SlogEnvironmentSlug(v string) slog.Attr      { return slog.String(string(EnvironmentSlugKey), v) }

func EnvVarName(v string) attribute.KeyValue { return EnvVarNameKey.String(v) }
func SlogEnvVarName(v string) slog.Attr      { return slog.String(string(EnvVarNameKey), v) }

func EventSource(v string) attribute.KeyValue { return EventSourceKey.String(v) }
func SlogEventSource(v string) slog.Attr      { return slog.String(string(EventSourceKey), v) }

func EventURN(v string) attribute.KeyValue { return EventURNKey.String(v) }
func SlogEventURN(v string) slog.Attr      { return slog.String(string(EventURNKey), v) }

func ErrorID(v string) attribute.KeyValue { return ErrorIDKey.String(v) }
func SlogErrorID(v string) slog.Attr      { return slog.String(string(ErrorIDKey), v) }

func FilterExpression(v string) attribute.KeyValue { return FilterExpressionKey.String(v) }
func SlogFilterExpression(v string) slog.Attr      { return slog.String(string(FilterExpressionKey), v) }

func TriggerCorrelationID(v string) attribute.KeyValue { return TriggerCorrelationIDKey.String(v) }
func SlogTriggerCorrelationID(v string) slog.Attr {
	return slog.String(string(TriggerCorrelationIDKey), v)
}

func TriggerDefinitionSlug(v string) attribute.KeyValue { return TriggerDefinitionSlugKey.String(v) }
func SlogTriggerDefinitionSlug(v string) slog.Attr {
	return slog.String(string(TriggerDefinitionSlugKey), v)
}

func TriggerDeliveryStatus(v string) attribute.KeyValue { return TriggerDeliveryStatusKey.String(v) }
func SlogTriggerDeliveryStatus(v string) slog.Attr {
	return slog.String(string(TriggerDeliveryStatusKey), v)
}

func TriggerEventID(v string) attribute.KeyValue { return TriggerEventIDKey.String(v) }
func SlogTriggerEventID(v string) slog.Attr      { return slog.String(string(TriggerEventIDKey), v) }

func TriggerInstanceID(v string) attribute.KeyValue { return TriggerInstanceIDKey.String(v) }
func SlogTriggerInstanceID(v string) slog.Attr {
	return slog.String(string(TriggerInstanceIDKey), v)
}

func TriggerTargetKind(v string) attribute.KeyValue { return TriggerTargetKindKey.String(v) }
func SlogTriggerTargetKind(v string) slog.Attr {
	return slog.String(string(TriggerTargetKindKey), v)
}

func TriggerTargetRef(v string) attribute.KeyValue { return TriggerTargetRefKey.String(v) }
func SlogTriggerTargetRef(v string) slog.Attr {
	return slog.String(string(TriggerTargetRefKey), v)
}

func FlyAppInternalID(v string) attribute.KeyValue { return FlyAppInternalIDKey.String(v) }
func SlogFlyAppInternalID(v string) slog.Attr      { return slog.String(string(FlyAppInternalIDKey), v) }

func FunctionsBackend(v string) attribute.KeyValue { return FunctionsBackendKey.String(v) }
func SlogFunctionsBackend(v string) slog.Attr      { return slog.String(string(FunctionsBackendKey), v) }

func FunctionsManifestVersion(v string) attribute.KeyValue {
	return FunctionsManifestVersionKey.String(v)
}

func SlogFunctionsManifestVersion(v string) slog.Attr {
	return slog.String(string(FunctionsManifestVersionKey), v)
}

func FunctionsRunnerImage(v string) attribute.KeyValue { return FunctionsRunnerImageKey.String(v) }
func SlogFunctionsRunnerImage(v string) slog.Attr {
	return slog.String(string(FunctionsRunnerImageKey), v)
}

func FunctionsRunnerVersion[V ~string](v V) attribute.KeyValue {
	return FunctionsRunnerVersionKey.String(string(v))
}

func SlogFunctionsRunnerVersion[V ~string](v V) slog.Attr {
	return slog.String(string(FunctionsRunnerVersionKey), string(v))
}

func FunctionsRuntime[V ~string](v V) attribute.KeyValue {
	return FunctionsRuntimeKey.String(string(v))
}

func SlogFunctionsRuntime[V ~string](v V) slog.Attr {
	return slog.String(string(FunctionsRuntimeKey), string(v))
}

func HTTPEncodingStyle(v string) attribute.KeyValue { return HTTPEncodingStyleKey.String(v) }
func SlogHTTPEncodingStyle(v string) slog.Attr      { return slog.String(string(HTTPEncodingStyleKey), v) }

func HTTPResponseExternal(v bool) attribute.KeyValue { return HTTPResponseExternalKey.Bool(v) }
func SlogHTTPResponseExternal(v bool) slog.Attr      { return slog.Bool(string(HTTPResponseExternalKey), v) }

func HTTPResponseFiltered(v bool) attribute.KeyValue { return HTTPResponseFilteredKey.Bool(v) }
func SlogHTTPResponseFiltered(v bool) slog.Attr      { return slog.Bool(string(HTTPResponseFilteredKey), v) }

func HTTPStatusCodePattern(v string) attribute.KeyValue { return HTTPStatusCodePatternKey.String(v) }
func SlogHTTPStatusCodePattern(v string) slog.Attr {
	return slog.String(string(HTTPStatusCodePatternKey), v)
}

func HTTPStreamEndReason(v string) attribute.KeyValue { return HTTPStreamEndReasonKey.String(v) }
func SlogHTTPStreamEndReason(v string) slog.Attr {
	return slog.String(string(HTTPStreamEndReasonKey), v)
}

func HTTPParamName(v string) attribute.KeyValue { return HTTPParamNameKey.String(v) }

func HTTPHeaderAliasName(v string) attribute.KeyValue { return HTTPHeaderAliasNameKey.String(v) }

func HTTPHeaderAliasForm(v string) attribute.KeyValue { return HTTPHeaderAliasFormKey.String(v) }
func SlogHTTPParamName(v string) slog.Attr            { return slog.String(string(HTTPParamNameKey), v) }

func HTTPParamValue(v any) attribute.KeyValue { return HTTPParamValueKey.String(fmt.Sprintf("%v", v)) }
func SlogHTTPParamValue(v any) slog.Attr      { return slog.Any(string(HTTPParamValueKey), v) }

func IngressName(v string) attribute.KeyValue { return IngressNameKey.String(v) }
func SlogIngressName(v string) slog.Attr      { return slog.String(string(IngressNameKey), v) }

func IngressPresent(v bool) attribute.KeyValue { return IngressPresentKey.Bool(v) }
func SlogIngressPresent(v bool) slog.Attr      { return slog.Bool(string(IngressPresentKey), v) }

func NetworkIngressID(v string) attribute.KeyValue { return NetworkIngressIDKey.String(v) }
func SlogNetworkIngressID(v string) slog.Attr      { return slog.String(string(NetworkIngressIDKey), v) }

func NetworkSurface[V ~string](v V) attribute.KeyValue {
	return NetworkSurfaceKey.String(string(v))
}

func SlogNetworkSurface[V ~string](v V) slog.Attr {
	return slog.String(string(NetworkSurfaceKey), string(v))
}

func InternalSessionIssuerOperation(v string) attribute.KeyValue {
	return InternalSessionIssuerOperationKey.String(v)
}

func InternalSessionIssuerPauseReason(v string) attribute.KeyValue {
	return InternalSessionIssuerPauseReasonKey.String(v)
}

func SlogInternalSessionIssuerPauseReason(v string) slog.Attr {
	return slog.String(string(InternalSessionIssuerPauseReasonKey), v)
}

func SlogInternalSessionIssuerOperation(v string) slog.Attr {
	return slog.String(string(InternalSessionIssuerOperationKey), v)
}

func NetworkIngressOperation[V ~string](v V) attribute.KeyValue {
	return NetworkIngressOperationKey.String(string(v))
}

func SlogNetworkIngressOperation[V ~string](v V) slog.Attr {
	return slog.String(string(NetworkIngressOperationKey), string(v))
}

func NetworkIngressResult[V ~string](v V) attribute.KeyValue {
	return NetworkIngressResultKey.String(string(v))
}

func SlogNetworkIngressResult[V ~string](v V) slog.Attr {
	return slog.String(string(NetworkIngressResultKey), string(v))
}

func NetworkIngressReason[V ~string](v V) attribute.KeyValue {
	return NetworkIngressReasonKey.String(string(v))
}

func SlogNetworkIngressReason[V ~string](v V) slog.Attr {
	return slog.String(string(NetworkIngressReasonKey), string(v))
}

func NetworkIngressErrorCode[V ~string](v V) attribute.KeyValue {
	return NetworkIngressErrorCodeKey.String(string(v))
}

func SlogNetworkIngressErrorCode[V ~string](v V) slog.Attr {
	return slog.String(string(NetworkIngressErrorCodeKey), string(v))
}

func TailnetGatewaySlot(v int32) attribute.KeyValue { return TailnetGatewaySlotKey.Int(int(v)) }
func SlogTailnetGatewaySlot(v int32) slog.Attr {
	return slog.Int(string(TailnetGatewaySlotKey), int(v))
}

func SlogTailnetGatewayTsnetPort(v uint16) slog.Attr {
	return slog.Int(string(TailnetGatewayTsnetPortKey), int(v))
}

// TailnetGatewayCertificateExpiresAtKey is when a gateway node's TLS
// certificate expires.
const TailnetGatewayCertificateExpiresAtKey = attribute.Key("gram.tailnet_gateway.certificate_expires_at")

func SlogTailnetGatewayCertificateExpiresAt(v time.Time) slog.Attr {
	return slog.Time(string(TailnetGatewayCertificateExpiresAtKey), v)
}

func TailnetGatewayNodeStatus[V ~string](v V) attribute.KeyValue {
	return TailnetGatewayNodeStatusKey.String(string(v))
}
func SlogTailnetGatewayNodeStatus[V ~string](v V) slog.Attr {
	return slog.String(string(TailnetGatewayNodeStatusKey), string(v))
}

func TailnetGatewayOperation[V ~string](v V) attribute.KeyValue {
	return TailnetGatewayOperationKey.String(string(v))
}

func TailnetGatewayResult[V ~string](v V) attribute.KeyValue {
	return TailnetGatewayResultKey.String(string(v))
}

func TailnetGatewayIdentityKind[V ~string](v V) attribute.KeyValue {
	return TailnetGatewayIdentityKindKey.String(string(v))
}

func SlogNetworkIngressDuration(v time.Duration) slog.Attr {
	return slog.Duration(string(NetworkIngressDurationKey), v)
}

func CustomDomainProvisionerKind(v string) attribute.KeyValue {
	return CustomDomainProvisionerKindKey.String(v)
}

func SlogCustomDomainProvisionerKind(v string) slog.Attr {
	return slog.String(string(CustomDomainProvisionerKindKey), v)
}

func CustomDomainHealthStatus(v string) attribute.KeyValue {
	return CustomDomainHealthStatusKey.String(v)
}

func SlogCustomDomainHealthStatus(v string) slog.Attr {
	return slog.String(string(CustomDomainHealthStatusKey), v)
}

func CustomDomainHealthIssue(v string) attribute.KeyValue {
	return CustomDomainHealthIssueKey.String(v)
}

func SlogCustomDomainHealthIssue(v string) slog.Attr {
	return slog.String(string(CustomDomainHealthIssueKey), v)
}

func CustomDomainDNSRoutingMethod(v string) attribute.KeyValue {
	return CustomDomainDNSRoutingMethodKey.String(v)
}

func SlogCustomDomainDNSRoutingMethod(v string) slog.Attr {
	return slog.String(string(CustomDomainDNSRoutingMethodKey), v)
}

func CustomDomainNotifyRecipientCount(v int) attribute.KeyValue {
	return CustomDomainNotifyRecipientCountKey.Int(v)
}

func SlogCustomDomainNotifyRecipientCount(v int) slog.Attr {
	return slog.Int(string(CustomDomainNotifyRecipientCountKey), v)
}

func SlogCustomDomainLegacyReconcileCount(v int) slog.Attr {
	return slog.Int(string(CustomDomainLegacyReconcileCountKey), v)
}

func AccessRequestID(v string) attribute.KeyValue { return AccessRequestIDKey.String(v) }
func SlogAccessRequestID(v string) slog.Attr      { return slog.String(string(AccessRequestIDKey), v) }

func AccessRequestScope(v string) attribute.KeyValue { return AccessRequestScopeKey.String(v) }
func SlogAccessRequestScope(v string) slog.Attr      { return slog.String(string(AccessRequestScopeKey), v) }

func SlogAuthzMissingSelectorKeys(v []string) slog.Attr {
	return slog.Any(string(AuthzMissingSelectorKeysKey), v)
}

func AccessRequestAdminCount(v int) attribute.KeyValue { return AccessRequestAdminCountKey.Int(v) }
func SlogAccessRequestAdminCount(v int) slog.Attr {
	return slog.Int(string(AccessRequestAdminCountKey), v)
}

func AccessRequestSentCount(v int) attribute.KeyValue { return AccessRequestSentCountKey.Int(v) }
func SlogAccessRequestSentCount(v int) slog.Attr {
	return slog.Int(string(AccessRequestSentCountKey), v)
}

func AccessRequestRecipientUserID(v string) attribute.KeyValue {
	return AccessRequestRecipientUserIDKey.String(v)
}
func SlogAccessRequestRecipientUserID(v string) slog.Attr {
	return slog.String(string(AccessRequestRecipientUserIDKey), v)
}

func MetricName(v string) attribute.KeyValue { return MetricNameKey.String(v) }
func SlogMetricName(v string) slog.Attr      { return slog.String(string(MetricNameKey), v) }

func OAuthAuthorizationEndpoint(v string) attribute.KeyValue {
	return OAuthAuthorizationEndpointKey.String(v)
}

func SlogOAuthAuthorizationEndpoint(v string) slog.Attr {
	return slog.String(string(OAuthAuthorizationEndpointKey), v)
}

func AIToolTargetID(v string) attribute.KeyValue { return AIToolTargetIDKey.String(v) }
func SlogAIToolTargetID(v string) slog.Attr      { return slog.String(string(AIToolTargetIDKey), v) }

func AIToolBlockMatch(v string) attribute.KeyValue { return AIToolBlockMatchKey.String(v) }
func SlogAIToolBlockMatch(v string) slog.Attr      { return slog.String(string(AIToolBlockMatchKey), v) }

func OAuthClientID(v string) attribute.KeyValue { return OAuthClientIDKey.String(v) }
func SlogOAuthClientID(v string) slog.Attr      { return slog.String(string(OAuthClientIDKey), v) }

func OAuthResource(v string) attribute.KeyValue { return OAuthResourceKey.String(v) }
func SlogOAuthResource(v string) slog.Attr      { return slog.String(string(OAuthResourceKey), v) }

func OAuthClientName(v string) attribute.KeyValue { return OAuthClientNameKey.String(v) }
func SlogOAuthClientName(v string) slog.Attr      { return slog.String(string(OAuthClientNameKey), v) }

func OAuthClientSecretGenerated(v bool) attribute.KeyValue {
	return OAuthClientSecretGeneratedKey.Bool(v)
}

func SlogOAuthClientSecretGenerated(v bool) slog.Attr {
	return slog.Bool(string(OAuthClientSecretGeneratedKey), v)
}

func OAuthError(v string) attribute.KeyValue { return OAuthErrorKey.String(v) }
func SlogOAuthError(v string) slog.Attr      { return slog.String(string(OAuthErrorKey), v) }
func SlogOAuthForwardedClientName(v bool) slog.Attr {
	return slog.Bool(string(OAuthForwardedClientNameKey), v)
}

func OAuthFlowID(v string) attribute.KeyValue { return OAuthFlowIDKey.String(v) }
func SlogOAuthFlowID(v string) slog.Attr      { return slog.String(string(OAuthFlowIDKey), v) }

func OAuthFlowStage(v string) attribute.KeyValue { return OAuthFlowStageKey.String(v) }
func SlogOAuthFlowStage(v string) slog.Attr      { return slog.String(string(OAuthFlowStageKey), v) }

func OAuthRefreshTrigger[V ~string](v V) attribute.KeyValue {
	return OAuthRefreshTriggerKey.String(string(v))
}

func SlogOAuthRefreshTrigger(v string) slog.Attr {
	return slog.String(string(OAuthRefreshTriggerKey), v)
}

func OAuthStoredToken[V ~string](v V) attribute.KeyValue {
	return OAuthStoredTokenKey.String(string(v))
}

func SlogEncryptionKeyFingerprint(v string) slog.Attr {
	return slog.String(string(EncryptionKeyFingerprintKey), v)
}

func Partition[V ~string](v V) attribute.KeyValue {
	return PartitionKey.String(string(v))
}

func SlogPartition[V ~string](v V) slog.Attr {
	return slog.String(string(PartitionKey), string(v))
}

func OrgEncryptionUseCase[V ~string](v V) attribute.KeyValue {
	return OrgEncryptionUseCaseKey.String(string(v))
}

func SlogOrgEncryptionUseCase[V ~string](v V) slog.Attr {
	return slog.String(string(OrgEncryptionUseCaseKey), string(v))
}

func OrgEncryptionTransitionState[V ~string](v V) attribute.KeyValue {
	return OrgEncryptionTransitionStateKey.String(string(v))
}

func SlogOrgEncryptionTransitionState[V ~string](v V) slog.Attr {
	return slog.String(string(OrgEncryptionTransitionStateKey), string(v))
}

func SlogOrgEncryptionErrorCode(v string) slog.Attr {
	return slog.String(string(OrgEncryptionErrorCodeKey), v)
}

func SlogOrgEncryptionMismatchedCount(v int64) slog.Attr {
	return slog.Int64(string(OrgEncryptionMismatchedCountKey), v)
}

func SlogOrgEncryptionUnopenableCount(v int64) slog.Attr {
	return slog.Int64(string(OrgEncryptionUnopenableCountKey), v)
}

func OrgEncryptionSourceColumn(v string) attribute.KeyValue {
	return OrgEncryptionSourceColumnKey.String(v)
}

func SlogOrgEncryptionSourceColumn(v string) slog.Attr {
	return slog.String(string(OrgEncryptionSourceColumnKey), v)
}

func OrgEncryptionStragglerKind[V ~string](v V) attribute.KeyValue {
	return OrgEncryptionStragglerKindKey.String(string(v))
}

func SlogOrgEncryptionPlatformOnlyCount(v int64) slog.Attr {
	return slog.Int64(string(OrgEncryptionPlatformOnlyCountKey), v)
}

func SlogOrgEncryptionBesideOrgCopyCount(v int64) slog.Attr {
	return slog.Int64(string(OrgEncryptionBesideOrgCopyCountKey), v)
}

func OAuthValidationTrigger[V ~string](v V) attribute.KeyValue {
	return OAuthValidationTriggerKey.String(string(v))
}

func SlogOAuthValidationTrigger(v string) slog.Attr {
	return slog.String(string(OAuthValidationTriggerKey), v)
}

func OAuthIssuerMetadataRefreshReason[V ~string](v V) attribute.KeyValue {
	return OAuthIssuerMetadataRefreshReasonKey.String(string(v))
}

func SlogOAuthIssuerMetadataRefreshReason[V ~string](v V) slog.Attr {
	return slog.String(string(OAuthIssuerMetadataRefreshReasonKey), string(v))
}

func OAuthIssuerDiscoveryCaller[V ~string](v V) attribute.KeyValue {
	return OAuthIssuerDiscoveryCallerKey.String(string(v))
}

func SlogOAuthIssuerDiscoveryCaller[V ~string](v V) slog.Attr {
	return slog.String(string(OAuthIssuerDiscoveryCallerKey), string(v))
}

func OAuthIssuerDiscoveryMode(v string) attribute.KeyValue {
	return OAuthIssuerDiscoveryModeKey.String(v)
}

func SlogOAuthIssuerDiscoveryMode(v string) slog.Attr {
	return slog.String(string(OAuthIssuerDiscoveryModeKey), v)
}

func OAuthIssuerDiscoveryURLFamily[V ~string](v V) attribute.KeyValue {
	return OAuthIssuerDiscoveryURLFamilyKey.String(string(v))
}

func SlogOAuthIssuerDiscoveryURLFamily[V ~string](v V) slog.Attr {
	return slog.String(string(OAuthIssuerDiscoveryURLFamilyKey), string(v))
}

func OAuthIssuerDiscoveryLoopbackHTTP(v bool) attribute.KeyValue {
	return OAuthIssuerDiscoveryLoopbackHTTPKey.Bool(v)
}

func SlogOAuthIssuerDiscoveryLoopbackHTTP(v bool) slog.Attr {
	return slog.Bool(string(OAuthIssuerDiscoveryLoopbackHTTPKey), v)
}

func OAuthIssuerDiscoveryOutcome[V ~string](v V) attribute.KeyValue {
	return OAuthIssuerDiscoveryOutcomeKey.String(string(v))
}

func SlogOAuthIssuerDiscoveryOutcome[V ~string](v V) slog.Attr {
	return slog.String(string(OAuthIssuerDiscoveryOutcomeKey), string(v))
}

func OAuthIssuerDiscoveryStatusClass(v string) attribute.KeyValue {
	return OAuthIssuerDiscoveryStatusClassKey.String(v)
}

func SlogOAuthIssuerDiscoveryStatusClass(v string) slog.Attr {
	return slog.String(string(OAuthIssuerDiscoveryStatusClassKey), v)
}

func OAuthIssuerDiscoveryContribution[V ~string](v V) attribute.KeyValue {
	return OAuthIssuerDiscoveryContributionKey.String(string(v))
}

func SlogOAuthIssuerDiscoveryContribution[V ~string](v V) slog.Attr {
	return slog.String(string(OAuthIssuerDiscoveryContributionKey), string(v))
}

func OAuthErrorDescription(v string) attribute.KeyValue {
	return OAuthErrorDescriptionKey.String(v)
}

func SlogOAuthErrorDescription(v string) slog.Attr {
	return slog.String(string(OAuthErrorDescriptionKey), v)
}

func OAuthFailureReason(v string) attribute.KeyValue { return OAuthFailureReasonKey.String(v) }
func SlogOAuthFailureReason(v string) slog.Attr {
	return slog.String(string(OAuthFailureReasonKey), v)
}

func OAuthIDJAGOutcome(v string) attribute.KeyValue { return OAuthIDJAGOutcomeKey.String(v) }
func SlogOAuthIDJAGOutcome(v string) slog.Attr {
	return slog.String(string(OAuthIDJAGOutcomeKey), v)
}

func OAuthIDJAGRejectionReason[V ~string](v V) attribute.KeyValue {
	return OAuthIDJAGRejectionReasonKey.String(string(v))
}

func SlogOAuthIDJAGRejectionReason[V ~string](v V) slog.Attr {
	return slog.String(string(OAuthIDJAGRejectionReasonKey), string(v))
}

func OAuthIDJAGResourceSource(v string) attribute.KeyValue {
	return OAuthIDJAGResourceSourceKey.String(v)
}
func SlogOAuthIDJAGResourceSource(v string) slog.Attr {
	return slog.String(string(OAuthIDJAGResourceSourceKey), v)
}

func OAuthGrant(v string) attribute.KeyValue { return OAuthGrantKey.String(v) }
func SlogOAuthGrant(v string) slog.Attr      { return slog.String(string(OAuthGrantKey), v) }

func OAuthIssuer(v string) attribute.KeyValue { return OAuthIssuerKey.String(v) }
func SlogOAuthIssuer(v string) slog.Attr      { return slog.String(string(OAuthIssuerKey), v) }

func OAuthResponseIssuer(v string) attribute.KeyValue { return OAuthResponseIssuerKey.String(v) }
func SlogOAuthResponseIssuer(v string) slog.Attr {
	return slog.String(string(OAuthResponseIssuerKey), v)
}

func OAuthPresentedAuthMethod(v string) attribute.KeyValue {
	return OAuthPresentedAuthMethodKey.String(v)
}

func SlogOAuthPresentedAuthMethod(v string) slog.Attr {
	return slog.String(string(OAuthPresentedAuthMethodKey), v)
}

func SlogOAuthDeclaredAuthMethod(v string) slog.Attr {
	return slog.String(string(OAuthDeclaredAuthMethodKey), v)
}

func SlogOAuthAssertionAudience(v string) slog.Attr {
	return slog.String(string(OAuthAssertionAudienceKey), v)
}

func SlogOAuthExpectedAudience(v string) slog.Attr {
	return slog.String(string(OAuthExpectedAudienceKey), v)
}

func SlogIssuedAssertionID(v string) slog.Attr { return slog.String(string(IssuedAssertionIDKey), v) }
func SlogIssuedAssertionAudience(v string) slog.Attr {
	return slog.String(string(IssuedAssertionAudienceKey), v)
}
func SlogIssuedAssertionKeyID(v string) slog.Attr {
	return slog.String(string(IssuedAssertionKeyIDKey), v)
}

func SlogOAuthTokenAudience(v []string) slog.Attr {
	return slog.Any(string(OAuthTokenAudienceKey), v)
}

func SlogOAuthRefreshTokenRotated(v bool) slog.Attr {
	return slog.Bool(string(OAuthRefreshTokenRotatedKey), v)
}

func SlogOAuthRefreshTokenLifetime(seconds int64) slog.Attr {
	return slog.Int64(string(OAuthRefreshTokenLifetimeKey), seconds)
}

func SlogOAuthAssertionExpiresAt(v time.Time) slog.Attr {
	return slog.Time(string(OAuthAssertionExpiresAtKey), v)
}

func Provider(v string) attribute.KeyValue { return ProviderKey.String(v) }
func SlogProvider(v string) slog.Attr      { return slog.String(string(ProviderKey), v) }

func IdentityChainingProvider(v string) attribute.KeyValue {
	return IdentityChainingProviderKey.String(v)
}
func SlogIdentityChainingProvider(v string) slog.Attr {
	return slog.String(string(IdentityChainingProviderKey), v)
}
func IdentityChainingPath(v string) attribute.KeyValue { return IdentityChainingPathKey.String(v) }

func IdentityChainingUnavailableReason(v string) attribute.KeyValue {
	return IdentityChainingUnavailableReasonKey.String(v)
}
func SlogIdentityChainingUnavailableReason(v string) slog.Attr {
	return slog.String(string(IdentityChainingUnavailableReasonKey), v)
}

func IdentityChainingFallback(v bool) attribute.KeyValue { return IdentityChainingFallbackKey.Bool(v) }
func SlogIdentityChainingFallback(v bool) slog.Attr {
	return slog.Bool(string(IdentityChainingFallbackKey), v)
}
func SlogIdentityChainingCredentialSource[V ~string](v V) slog.Attr {
	return slog.String(string(IdentityChainingCredentialSourceKey), string(v))
}

func ConsentInventoryDeferred(v bool) attribute.KeyValue { return ConsentInventoryDeferredKey.Bool(v) }
func SlogConsentInventoryDeferred(v bool) slog.Attr {
	return slog.Bool(string(ConsentInventoryDeferredKey), v)
}
func IdentityChainingRetries(v int) attribute.KeyValue { return IdentityChainingRetriesKey.Int(v) }
func SlogIdentityChainingRetries(v int) slog.Attr {
	return slog.Int(string(IdentityChainingRetriesKey), v)
}
func SlogIdentityChainingFailures(v string) slog.Attr {
	return slog.String(string(IdentityChainingFailuresKey), v)
}

func OAuthProvider(v string) attribute.KeyValue { return OAuthProviderKey.String(v) }
func SlogOAuthProvider(v string) slog.Attr      { return slog.String(string(OAuthProviderKey), v) }

func OAuthRedirectURICount(v int) attribute.KeyValue { return OAuthRedirectURICountKey.Int(v) }
func SlogOAuthRedirectURICount(v int) slog.Attr {
	return slog.Int(string(OAuthRedirectURICountKey), v)
}

func OAuthRedirectURIFull(v string) attribute.KeyValue { return OAuthRedirectURIFullKey.String(v) }
func SlogOAuthRedirectURIFull(v string) slog.Attr {
	return slog.String(string(OAuthRedirectURIFullKey), v)
}

func OAuthRegisteredAuthMethod(v string) attribute.KeyValue {
	return OAuthRegisteredAuthMethodKey.String(v)
}

func SlogOAuthRegisteredAuthMethod(v string) slog.Attr {
	return slog.String(string(OAuthRegisteredAuthMethodKey), v)
}

func OAuthRegistrationEndpoint(v string) attribute.KeyValue {
	return OAuthRegistrationEndpointKey.String(v)
}

func SlogOAuthRegistrationEndpoint(v string) slog.Attr {
	return slog.String(string(OAuthRegistrationEndpointKey), v)
}

func OAuthRegistrationMethod[V ~string](v V) attribute.KeyValue {
	return OAuthRegistrationMethodKey.String(string(v))
}
func SlogOAuthRegistrationMethod[V ~string](v V) slog.Attr {
	return slog.String(string(OAuthRegistrationMethodKey), string(v))
}

func OAuthRegistrationOutcome[V ~string](v V) attribute.KeyValue {
	return OAuthRegistrationOutcomeKey.String(string(v))
}
func SlogOAuthRegistrationOutcome[V ~string](v V) slog.Attr {
	return slog.String(string(OAuthRegistrationOutcomeKey), string(v))
}

func OAuthRegistrationReason[V ~string](v V) attribute.KeyValue {
	return OAuthRegistrationReasonKey.String(string(v))
}
func SlogOAuthRegistrationReason[V ~string](v V) slog.Attr {
	return slog.String(string(OAuthRegistrationReasonKey), string(v))
}

func OAuthRegistrationRetryable(v bool) attribute.KeyValue {
	return OAuthRegistrationRetryableKey.Bool(v)
}
func SlogOAuthRegistrationRetryable(v bool) slog.Attr {
	return slog.Bool(string(OAuthRegistrationRetryableKey), v)
}

func OAuthRequired(v bool) attribute.KeyValue { return OAuthRequiredKey.Bool(v) }
func SlogOAuthRequired(v bool) slog.Attr      { return slog.Bool(string(OAuthRequiredKey), v) }

func OAuthScope(v string) attribute.KeyValue { return OAuthScopeKey.String(v) }
func SlogOAuthScope(v string) slog.Attr      { return slog.String(string(OAuthScopeKey), v) }

func OAuthScopeAdded(v string) attribute.KeyValue { return OAuthScopeAddedKey.String(v) }
func SlogOAuthScopeAdded(v string) slog.Attr      { return slog.String(string(OAuthScopeAddedKey), v) }

func SlogOAuthScopeComparison[V ~string](v V) slog.Attr {
	return slog.String(string(OAuthScopeComparisonKey), string(v))
}

func OAuthResourceScopesSupported(v []string) attribute.KeyValue {
	return OAuthResourceScopesSupportedKey.StringSlice(v)
}

func OAuthScopeSource[V ~string](v V) attribute.KeyValue {
	return OAuthScopeSourceKey.String(string(v))
}
func SlogOAuthScopeSource[V ~string](v V) slog.Attr {
	return slog.String(string(OAuthScopeSourceKey), string(v))
}

func SlogOAuthFederatedCallbackRejectReason[V ~string](v V) slog.Attr {
	return slog.String(string(OAuthFederatedCallbackRejectReasonKey), string(v))
}

func SlogOAuthResponseIssuerAdvertised(v bool) slog.Attr {
	return slog.Bool(string(OAuthResponseIssuerAdvertisedKey), v)
}

func SlogOAuthScopeGranted(v []string) slog.Attr {
	return slog.Any(string(OAuthScopeGrantedKey), v)
}

func SlogOAuthScopeUnadvertised(v []string) slog.Attr {
	return slog.Any(string(OAuthScopeUnadvertisedKey), v)
}

func OAuthResourceProbeOutcome[V ~string](v V) attribute.KeyValue {
	return OAuthResourceProbeOutcomeKey.String(string(v))
}
func SlogOAuthResourceProbeOutcome[V ~string](v V) slog.Attr {
	return slog.String(string(OAuthResourceProbeOutcomeKey), string(v))
}
func SlogOAuthResourceProbeDuration(v time.Duration) slog.Attr {
	return slog.Float64(string(OAuthResourceProbeDurationMsKey), float64(v)/float64(time.Millisecond))
}
func SlogOAuthResourceScopesSupported(v []string) slog.Attr {
	return slog.Any(string(OAuthResourceScopesSupportedKey), v)
}

func OAuthIssuerScopesSupported(v []string) attribute.KeyValue {
	return OAuthIssuerScopesSupportedKey.StringSlice(v)
}
func SlogOAuthIssuerScopesSupported(v []string) slog.Attr {
	return slog.Any(string(OAuthIssuerScopesSupportedKey), v)
}

func OAuthTokenEndpoint(v string) attribute.KeyValue { return OAuthTokenEndpointKey.String(v) }
func SlogOAuthTokenEndpoint(v string) slog.Attr {
	return slog.String(string(OAuthTokenEndpointKey), v)
}

func OAuthVersion(v string) attribute.KeyValue { return OAuthVersionKey.String(v) }
func SlogOAuthVersion(v string) slog.Attr      { return slog.String(string(OAuthVersionKey), v) }

func OAuthStatus(v string) attribute.KeyValue { return OAuthStatusKey.String(v) }
func SlogOAuthStatus(v string) slog.Attr      { return slog.String(string(OAuthStatusKey), v) }

func OAuthConnected(v bool) attribute.KeyValue { return OAuthConnectedKey.Bool(v) }
func SlogOAuthConnected(v bool) slog.Attr      { return slog.Bool(string(OAuthConnectedKey), v) }

func OAuthExpired(v bool) attribute.KeyValue { return OAuthExpiredKey.Bool(v) }
func SlogOAuthExpired(v bool) slog.Attr      { return slog.Bool(string(OAuthExpiredKey), v) }

func MessageObserverCount(v int) attribute.KeyValue { return MessageObserverCountKey.Int(v) }
func SlogMessageObserverCount(v int) slog.Attr {
	return slog.Int(string(MessageObserverCountKey), v)
}

func OAuthProviderCount(v int) attribute.KeyValue { return OAuthProviderCountKey.Int(v) }
func SlogOAuthProviderCount(v int) slog.Attr      { return slog.Int(string(OAuthProviderCountKey), v) }

func OpenAPIMethod(v string) attribute.KeyValue { return OpenAPIMethodKey.String(v) }
func SlogOpenAPIMethod(v string) slog.Attr      { return slog.String(string(OpenAPIMethodKey), v) }

func OpenAPIOperationID(v string) attribute.KeyValue { return OpenAPIOperationIDKey.String(v) }
func SlogOpenAPIOperationID(v string) slog.Attr {
	return slog.String(string(OpenAPIOperationIDKey), v)
}

func OpenAPIPath(v string) attribute.KeyValue { return OpenAPIPathKey.String(v) }
func SlogOpenAPIPath(v string) slog.Attr      { return slog.String(string(OpenAPIPathKey), v) }

func OpenAPIVersion(v string) attribute.KeyValue { return OpenAPIVersionKey.String(v) }
func SlogOpenAPIVersion(v string) slog.Attr      { return slog.String(string(OpenAPIVersionKey), v) }

func SlogOpenRouterBackfillAmbiguous(v int64) slog.Attr {
	return slog.Int64(string(OpenRouterBackfillAmbiguousKey), v)
}

func SlogOpenRouterBackfillBatches(v int64) slog.Attr {
	return slog.Int64(string(OpenRouterBackfillBatchesKey), v)
}

func SlogOpenRouterBackfillClassified(v int64) slog.Attr {
	return slog.Int64(string(OpenRouterBackfillClassifiedKey), v)
}

func SlogOpenRouterBackfillMode(v string) slog.Attr {
	return slog.String(string(OpenRouterBackfillModeKey), v)
}

func SlogOpenRouterBackfillScanned(v int64) slog.Attr {
	return slog.Int64(string(OpenRouterBackfillScannedKey), v)
}

func SlogOpenRouterBackfillUpdated(v int64) slog.Attr {
	return slog.Int64(string(OpenRouterBackfillUpdatedKey), v)
}

func EmbeddingInputCount(v int) attribute.KeyValue {
	return EmbeddingInputCountKey.Int(v)
}

func SlogEmbeddingInputCount(v int) slog.Attr {
	return slog.Int(string(EmbeddingInputCountKey), v)
}

func EmbeddingFallbackStrategy(v string) attribute.KeyValue {
	return EmbeddingFallbackStrategyKey.String(v)
}

func SlogEmbeddingFallbackStrategy(v string) slog.Attr {
	return slog.String(string(EmbeddingFallbackStrategyKey), v)
}

func EmbeddingTruncatedInputCount(v int) attribute.KeyValue {
	return EmbeddingTruncatedInputCountKey.Int(v)
}

func SlogEmbeddingTruncatedInputCount(v int) slog.Attr {
	return slog.Int(string(EmbeddingTruncatedInputCountKey), v)
}

func OpenRouterKeyLimit(v int) attribute.KeyValue { return OpenRouterKeyLimitKey.Int(v) }
func SlogOpenRouterKeyLimit(v int) slog.Attr      { return slog.Int(string(OpenRouterKeyLimitKey), v) }

func OpenRouterKeyType(v string) attribute.KeyValue { return OpenRouterKeyTypeKey.String(v) }
func SlogOpenRouterKeyType(v string) slog.Attr      { return slog.String(string(OpenRouterKeyTypeKey), v) }

func OpenRouterFederationIdentity(v string) attribute.KeyValue {
	return OpenRouterFederationIdentityKey.String(v)
}
func SlogOpenRouterFederationIdentity(v string) slog.Attr {
	return slog.String(string(OpenRouterFederationIdentityKey), v)
}

func OpenRouterUsageAPI(v string) attribute.KeyValue { return OpenRouterUsageAPIKey.String(v) }
func SlogOpenRouterUsageAPI(v string) slog.Attr      { return slog.String(string(OpenRouterUsageAPIKey), v) }

func OpenRouterUsageCredential(v string) attribute.KeyValue {
	return OpenRouterUsageCredentialKey.String(v)
}
func SlogOpenRouterUsageCredential(v string) slog.Attr {
	return slog.String(string(OpenRouterUsageCredentialKey), v)
}

func OpenRouterUsageDriftUSD(v float64) attribute.KeyValue {
	return OpenRouterUsageDriftUSDKey.Float64(v)
}
func SlogOpenRouterUsageDriftUSD(v float64) slog.Attr {
	return slog.Float64(string(OpenRouterUsageDriftUSDKey), v)
}

func OpenRouterKeyPreviousLimit(v int) attribute.KeyValue {
	return OpenRouterKeyPreviousLimitKey.Int(v)
}

func SlogOpenRouterKeyPreviousLimit(v int) slog.Attr {
	return slog.Int(string(OpenRouterKeyPreviousLimitKey), v)
}

func OpenRouterResponseBody(v string) attribute.KeyValue { return OpenRouterResponseBodyKey.String(v) }
func SlogOpenRouterResponseBody(v string) slog.Attr {
	return slog.String(string(OpenRouterResponseBodyKey), v)
}

func OpenRouterTimeToFirstChunk(v int64) attribute.KeyValue {
	return OpenRouterTimeToFirstChunkKey.Int64(v)
}

func OpenRouterUpstreamProvider(v string) attribute.KeyValue {
	return OpenRouterUpstreamProviderKey.String(v)
}

func OpenRouterRateLimitLimit(v string) attribute.KeyValue {
	return OpenRouterRateLimitLimitKey.String(v)
}

func OpenRouterRateLimitRemaining(v string) attribute.KeyValue {
	return OpenRouterRateLimitRemainingKey.String(v)
}

func OpenRouterRateLimitReset(v string) attribute.KeyValue {
	return OpenRouterRateLimitResetKey.String(v)
}

func OpenRouterRetryAfter(v string) attribute.KeyValue { return OpenRouterRetryAfterKey.String(v) }

func AccessMemberID(v string) attribute.KeyValue { return AccessMemberIDKey.String(v) }
func SlogAccessMemberID(v string) slog.Attr      { return slog.String(string(AccessMemberIDKey), v) }

func AccessRoleID(v string) attribute.KeyValue { return AccessRoleIDKey.String(v) }
func SlogAccessRoleID(v string) slog.Attr      { return slog.String(string(AccessRoleIDKey), v) }

func AccessRoleSlug(v string) attribute.KeyValue { return AccessRoleSlugKey.String(v) }
func SlogAccessRoleSlug(v string) slog.Attr      { return slog.String(string(AccessRoleSlugKey), v) }

func AccessRoleSource(v string) attribute.KeyValue { return AccessRoleSourceKey.String(v) }
func SlogAccessRoleSource(v string) slog.Attr      { return slog.String(string(AccessRoleSourceKey), v) }

func AccessRoleDBWriteFailed(v bool) attribute.KeyValue {
	return AccessRoleDBWriteFailedKey.Bool(v)
}

func SlogAccessRoleDBWriteFailed(v bool) slog.Attr {
	return slog.Bool(string(AccessRoleDBWriteFailedKey), v)
}

func OrganizationRoleAssignmentID(v string) attribute.KeyValue {
	return OrganizationRoleAssignmentIDKey.String(v)
}

func SlogOrganizationRoleAssignmentID(v string) slog.Attr {
	return slog.String(string(OrganizationRoleAssignmentIDKey), v)
}

func OrganizationID(v string) attribute.KeyValue { return OrganizationIDKey.String(v) }
func SlogOrganizationID(v string) slog.Attr      { return slog.String(string(OrganizationIDKey), v) }

func OrganizationSlug(v string) attribute.KeyValue { return OrganizationSlugKey.String(v) }
func SlogOrganizationSlug(v string) slog.Attr      { return slog.String(string(OrganizationSlugKey), v) }

func HookVersionStatus(v string) attribute.KeyValue { return HookVersionStatusKey.String(v) }

func WorkOSOrganizationID(v string) attribute.KeyValue { return WorkOSOrganizationIDKey.String(v) }
func SlogWorkOSOrganizationID(v string) slog.Attr {
	return slog.String(string(WorkOSOrganizationIDKey), v)
}

func WorkOSUserID(v string) attribute.KeyValue { return WorkOSUserIDKey.String(v) }
func SlogWorkOSUserID(v string) slog.Attr      { return slog.String(string(WorkOSUserIDKey), v) }

func GcpKmsKeyVersion(v string) attribute.KeyValue { return GcpKmsKeyVersionKey.String(v) }
func SlogGcpKmsKeyVersion(v string) slog.Attr {
	return slog.String(string(GcpKmsKeyVersionKey), v)
}

func IdentityProviderConnectionID(v string) attribute.KeyValue {
	return IdentityProviderConnectionIDKey.String(v)
}

func SlogIdentityProviderConnectionID(v string) slog.Attr {
	return slog.String(string(IdentityProviderConnectionIDKey), v)
}
func SlogOktaApplicationsSeen(v int) slog.Attr  { return slog.Int(string(OktaApplicationsSeenKey), v) }
func SlogOktaApplicationsAdded(v int) slog.Attr { return slog.Int(string(OktaApplicationsAddedKey), v) }
func SlogOktaApplicationsRemoved(v int) slog.Attr {
	return slog.Int(string(OktaApplicationsRemovedKey), v)
}
func SlogOktaAssignmentsAdded(v int) slog.Attr { return slog.Int(string(OktaAssignmentsAddedKey), v) }
func SlogOktaAssignmentsRemoved(v int) slog.Attr {
	return slog.Int(string(OktaAssignmentsRemovedKey), v)
}

func SlogOktaApplicationsTruncated(v bool) slog.Attr {
	return slog.Bool(string(OktaApplicationsTruncatedKey), v)
}

func SlogOktaReconcileRunID(v string) slog.Attr {
	return slog.String(string(OktaReconcileRunIDKey), v)
}

func SlogMemoryEvalRunID(v string) slog.Attr {
	return slog.String(string(MemoryEvalRunIDKey), v)
}

func ExternalCredentialID(v string) attribute.KeyValue { return ExternalCredentialIDKey.String(v) }
func SlogExternalCredentialID(v string) slog.Attr {
	return slog.String(string(ExternalCredentialIDKey), v)
}

func GCPImpersonateServiceAccount(v string) attribute.KeyValue {
	return GCPImpersonateServiceAccountKey.String(v)
}

func SlogGCPImpersonateServiceAccount(v string) slog.Attr {
	return slog.String(string(GCPImpersonateServiceAccountKey), v)
}

func WorkOSLinkedUserID(v string) attribute.KeyValue { return WorkOSLinkedUserIDKey.String(v) }
func SlogWorkOSLinkedUserID(v string) slog.Attr {
	return slog.String(string(WorkOSLinkedUserIDKey), v)
}

func WorkOSSSOEnabled(v bool) attribute.KeyValue { return WorkOSSSOEnabledKey.Bool(v) }
func SlogWorkOSSSOEnabled(v bool) slog.Attr      { return slog.Bool(string(WorkOSSSOEnabledKey), v) }

func WorkOSSCIMEnabled(v bool) attribute.KeyValue { return WorkOSSCIMEnabledKey.Bool(v) }
func SlogWorkOSSCIMEnabled(v bool) slog.Attr      { return slog.Bool(string(WorkOSSCIMEnabledKey), v) }

func WorkOSDirectoryUserID(v string) attribute.KeyValue { return WorkOSDirectoryUserIDKey.String(v) }
func SlogWorkOSDirectoryUserID(v string) slog.Attr {
	return slog.String(string(WorkOSDirectoryUserIDKey), v)
}

func WorkOSDirectoryGroupID(v string) attribute.KeyValue { return WorkOSDirectoryGroupIDKey.String(v) }
func SlogWorkOSDirectoryGroupID(v string) slog.Attr {
	return slog.String(string(WorkOSDirectoryGroupIDKey), v)
}

func SlogDirectoryMembershipsOpened(v int) slog.Attr {
	return slog.Int(string(DirectoryMembershipsOpenedKey), v)
}

func SlogDirectoryMembershipsClosed(v int) slog.Attr {
	return slog.Int(string(DirectoryMembershipsClosedKey), v)
}

func SlogOutboxID(v int64) slog.Attr { return slog.Int64(string(OutboxIDKey), v) }

func SlogOutboxPublicID(v string) slog.Attr { return slog.String(string(OutboxPublicIDKey), v) }

func OutboxBatchSize(v int) attribute.KeyValue { return OutboxBatchSizeKey.Int(v) }

// OrganizationCreatedSourceKey and OrganizationCreatedAccountTypeKey label the
// gram.organizations.created counter. They are unprefixed because monitors
// query them by these exact names.
const (
	OrganizationCreatedSourceKey      = attribute.Key("creation_source")
	OrganizationCreatedAccountTypeKey = attribute.Key("account_type")
	// OrganizationCreatedEmailDomainClassKey is the kind of mail provider the
	// creator's email belongs to, one of a bounded set of classes.
	OrganizationCreatedEmailDomainClassKey = attribute.Key("email_domain_class")
	// OrganizationCreatorEmailDomainKey is the creator's email domain. It is
	// for logs only, never a metric attribute.
	OrganizationCreatorEmailDomainKey = attribute.Key("gram.org.creator_email_domain")
)

func OrganizationCreatedSource(v string) attribute.KeyValue {
	return OrganizationCreatedSourceKey.String(v)
}

func OrganizationCreatedAccountType(v string) attribute.KeyValue {
	return OrganizationCreatedAccountTypeKey.String(v)
}

func SlogOrganizationCreatedSource(v string) slog.Attr {
	return slog.String(string(OrganizationCreatedSourceKey), v)
}

func OrganizationCreatedEmailDomainClass(v string) attribute.KeyValue {
	return OrganizationCreatedEmailDomainClassKey.String(v)
}

func SlogOrganizationCreatedEmailDomainClass(v string) slog.Attr {
	return slog.String(string(OrganizationCreatedEmailDomainClassKey), v)
}

func SlogOrganizationCreatorEmailDomain(v string) slog.Attr {
	return slog.String(string(OrganizationCreatorEmailDomainKey), v)
}

func OrganizationAccountType(v string) attribute.KeyValue {
	return OrganizationAccountTypeKey.String(v)
}

func SlogOrganizationAccountType(v string) slog.Attr {
	return slog.String(string(OrganizationAccountTypeKey), v)
}

func OrganizationInviteID(v string) attribute.KeyValue { return OrganizationInviteIDKey.String(v) }
func SlogOrganizationInviteID(v string) slog.Attr {
	return slog.String(string(OrganizationInviteIDKey), v)
}

func OrganizationInviteEmail(v string) attribute.KeyValue {
	return OrganizationInviteEmailKey.String(v)
}

func OrganizationInviteState(v string) attribute.KeyValue {
	return OrganizationInviteStateKey.String(v)
}

func OrganizationInviteRoleSlug(v string) attribute.KeyValue {
	return OrganizationInviteRoleSlugKey.String(v)
}

func Outcome[V ~string](v V) attribute.KeyValue { return OutcomeKey.String(string(v)) }
func SlogOutcome(v string) slog.Attr            { return slog.String(string(OutcomeKey), v) }

func MeteringStripeExportDisposition[V ~string](v V) attribute.KeyValue {
	return MeteringStripeExportDispositionKey.String(string(v))
}

func PackageName(v string) attribute.KeyValue { return PackageNameKey.String(v) }
func SlogPackageName(v string) slog.Attr      { return slog.String(string(PackageNameKey), v) }

func PackageVersion(v string) attribute.KeyValue { return PackageVersionKey.String(v) }
func SlogPackageVersion(v string) slog.Attr      { return slog.String(string(PackageVersionKey), v) }

func PKCEMethod(v string) attribute.KeyValue { return PKCEMethodKey.String(v) }
func SlogPKCEMethod(v string) slog.Attr      { return slog.String(string(PKCEMethodKey), v) }

func PKCESupport[V ~string](v V) attribute.KeyValue { return PKCESupportKey.String(string(v)) }

func SlogConnectionDropCounts(v string) slog.Attr {
	return slog.String(string(ConnectionDropCountsKey), v)
}

func ConnectionDropReason(v string) attribute.KeyValue { return ConnectionDropReasonKey.String(v) }
func SlogConnectionDropReason(v string) slog.Attr {
	return slog.String(string(ConnectionDropReasonKey), v)
}

func ConnectionOutcome(v string) attribute.KeyValue  { return ConnectionOutcomeKey.String(v) }
func ConnectionProvider(v string) attribute.KeyValue { return ConnectionProviderKey.String(v) }
func ConnectionReason(v string) attribute.KeyValue   { return ConnectionReasonKey.String(v) }
func ConnectionStep(v string) attribute.KeyValue     { return ConnectionStepKey.String(v) }
func ConnectionWhoFixes(v string) attribute.KeyValue { return ConnectionWhoFixesKey.String(v) }

func SlogConnectionReason(v string) slog.Attr { return slog.String(string(ConnectionReasonKey), v) }
func SlogConnectionWhoFixes(v string) slog.Attr {
	return slog.String(string(ConnectionWhoFixesKey), v)
}
func SlogConnectionProblemRule(v string) slog.Attr {
	return slog.String(string(ConnectionProblemRuleKey), v)
}
func SlogConnectionProblemPart(v string) slog.Attr {
	return slog.String(string(ConnectionProblemPartKey), v)
}
func SlogConnectionProblemPeople(v int) slog.Attr {
	return slog.Int(string(ConnectionProblemPeopleKey), v)
}
func SlogConnectionProblemKey(v string) slog.Attr {
	return slog.String(string(ConnectionProblemKeyKey), v)
}
func SlogConnectionProblemAlertsLogsOff(v int) slog.Attr {
	return slog.Int(string(ConnectionProblemAlertsLogsOffKey), v)
}
func SlogConnectionProblemScope(v string) slog.Attr {
	return slog.String(string(ConnectionProblemScopeKey), v)
}
func SlogConnectionProblemSummary(v string) slog.Attr {
	return slog.String(string(ConnectionProblemSummaryKey), v)
}
func SlogConnectionProblemWhere(v string) slog.Attr {
	return slog.String(string(ConnectionProblemWhereKey), v)
}
func SlogConnectionProblemDetails(v string) slog.Attr {
	return slog.String(string(ConnectionProblemDetailsKey), v)
}
func SlogConnectionProblemTitle(v string) slog.Attr {
	return slog.String(string(ConnectionProblemTitleKey), v)
}
func SlogConnectionProblemText(v string) slog.Attr {
	return slog.String(string(ConnectionProblemTextKey), v)
}
func SlogConnectionProblemTimes(v string) slog.Attr {
	return slog.String(string(ConnectionProblemTimesKey), v)
}
func SlogConnectionProblemContext(v string) slog.Attr {
	return slog.String(string(ConnectionProblemContextKey), v)
}

// ConnectionProblemTimeLayout is how suspected connection problem times are written, to the minute, for alert messages.
const ConnectionProblemTimeLayout = "2006-01-02 15:04 UTC"

// SlogConnectionProblemFirstFailureAt writes the earliest failure; atLeast marks one read only from the earliest failure seen, so the problem may be older.
func SlogConnectionProblemFirstFailureAt(v time.Time, atLeast bool) slog.Attr {
	at := v.UTC().Format(ConnectionProblemTimeLayout)
	if atLeast {
		at += " or earlier"
	}
	return slog.String(string(ConnectionProblemFirstFailureAtKey), at)
}
func SlogConnectionProblemLastFailureAt(v time.Time) slog.Attr {
	return slog.String(string(ConnectionProblemLastFailureAtKey), v.UTC().Format(ConnectionProblemTimeLayout))
}
func SlogConnectionProblemLastSuccessAt(v time.Time) slog.Attr {
	return slog.String(string(ConnectionProblemLastSuccessAtKey), v.UTC().Format(ConnectionProblemTimeLayout))
}
func SlogConnectionProblemSignInProvider(v string) slog.Attr {
	return slog.String(string(ConnectionProblemSignInProviderKey), v)
}
func SlogConnectionProblemApps(v []string) slog.Attr {
	return slog.Any(string(ConnectionProblemAppsKey), v)
}
func SlogConnectionProblemAlertsCandidates(v int) slog.Attr {
	return slog.Int(string(ConnectionProblemAlertsCandidatesKey), v)
}
func SlogConnectionProblemAlertsRead(v int) slog.Attr {
	return slog.Int(string(ConnectionProblemAlertsReadKey), v)
}
func SlogConnectionProblemAlertsFailed(v int) slog.Attr {
	return slog.Int(string(ConnectionProblemAlertsFailedKey), v)
}
func SlogConnectionProblemAlertsLeftOut(v int) slog.Attr {
	return slog.Int(string(ConnectionProblemAlertsLeftOutKey), v)
}
func SlogConnectionProblemAlertsTruncated(v bool) slog.Attr {
	return slog.Bool(string(ConnectionProblemAlertsTruncatedKey), v)
}
func SlogConnectionProblemAlertsReported(v int) slog.Attr {
	return slog.Int(string(ConnectionProblemAlertsReportedKey), v)
}
func SlogConnectionProblemAlertsDuration(v time.Duration) slog.Attr {
	return slog.Int64(string(ConnectionProblemAlertsDurationMsKey), v.Milliseconds())
}

func ExtMcpConnectionAttemptID(v string) attribute.KeyValue {
	return ExtMcpConnectionAttemptIDKey.String(v)
}
func SlogExtMcpConnectionAttemptID(v string) slog.Attr {
	return slog.String(string(ExtMcpConnectionAttemptIDKey), v)
}

func ExtMcpConnectionServerID(v string) attribute.KeyValue {
	return ExtMcpConnectionServerIDKey.String(v)
}
func SlogExtMcpConnectionServerID(v string) slog.Attr {
	return slog.String(string(ExtMcpConnectionServerIDKey), v)
}

func ExtMcpConnectionServerKind(v string) attribute.KeyValue {
	return ExtMcpConnectionServerKindKey.String(v)
}
func SlogExtMcpConnectionServerKind(v string) slog.Attr {
	return slog.String(string(ExtMcpConnectionServerKindKey), v)
}

func ExtMcpConnectionMemberID(v string) attribute.KeyValue {
	return ExtMcpConnectionMemberIDKey.String(v)
}
func SlogExtMcpConnectionMemberID(v string) slog.Attr {
	return slog.String(string(ExtMcpConnectionMemberIDKey), v)
}

func ExtMcpConnectionOutcome(v string) attribute.KeyValue {
	return ExtMcpConnectionOutcomeKey.String(v)
}
func SlogExtMcpConnectionOutcome(v string) slog.Attr {
	return slog.String(string(ExtMcpConnectionOutcomeKey), v)
}

func ExtMcpConnectionWhoFixes(v string) attribute.KeyValue {
	return ExtMcpConnectionWhoFixesKey.String(v)
}
func SlogExtMcpConnectionWhoFixes(v string) slog.Attr {
	return slog.String(string(ExtMcpConnectionWhoFixesKey), v)
}

func ExtMcpConnectionStep(v string) attribute.KeyValue { return ExtMcpConnectionStepKey.String(v) }
func SlogExtMcpConnectionStep(v string) slog.Attr {
	return slog.String(string(ExtMcpConnectionStepKey), v)
}

func ExtMcpConnectionStepResult(v string) attribute.KeyValue {
	return ExtMcpConnectionStepResultKey.String(v)
}
func SlogExtMcpConnectionStepResult(v string) slog.Attr {
	return slog.String(string(ExtMcpConnectionStepResultKey), v)
}

func ExtMcpConnectionFinal(v bool) attribute.KeyValue { return ExtMcpConnectionFinalKey.Bool(v) }
func SlogExtMcpConnectionFinal(v bool) slog.Attr {
	return slog.Bool(string(ExtMcpConnectionFinalKey), v)
}

func ExtMcpFeedbackID(v string) attribute.KeyValue { return ExtMcpFeedbackIDKey.String(v) }
func SlogExtMcpFeedbackID(v string) slog.Attr {
	return slog.String(string(ExtMcpFeedbackIDKey), v)
}

func ExtMcpFeedbackServerID(v string) attribute.KeyValue {
	return ExtMcpFeedbackServerIDKey.String(v)
}
func SlogExtMcpFeedbackServerID(v string) slog.Attr {
	return slog.String(string(ExtMcpFeedbackServerIDKey), v)
}

func ExtMcpFeedbackSeverity(v string) attribute.KeyValue {
	return ExtMcpFeedbackSeverityKey.String(v)
}
func SlogExtMcpFeedbackSeverity(v string) slog.Attr {
	return slog.String(string(ExtMcpFeedbackSeverityKey), v)
}

func ExtMcpFeedbackToolName(v string) attribute.KeyValue {
	return ExtMcpFeedbackToolNameKey.String(v)
}
func SlogExtMcpFeedbackToolName(v string) slog.Attr {
	return slog.String(string(ExtMcpFeedbackToolNameKey), v)
}

func ExtMcpFeedbackWorkaround(v string) attribute.KeyValue {
	return ExtMcpFeedbackWorkaroundKey.String(v)
}
func SlogExtMcpFeedbackWorkaround(v string) slog.Attr {
	return slog.String(string(ExtMcpFeedbackWorkaroundKey), v)
}

func ExtMcpFeedbackIntention(v string) attribute.KeyValue {
	return ExtMcpFeedbackIntentionKey.String(v)
}
func SlogExtMcpFeedbackIntention(v string) slog.Attr {
	return slog.String(string(ExtMcpFeedbackIntentionKey), v)
}

func ExtMcpFeedbackModel(v string) attribute.KeyValue { return ExtMcpFeedbackModelKey.String(v) }
func SlogExtMcpFeedbackModel(v string) slog.Attr {
	return slog.String(string(ExtMcpFeedbackModelKey), v)
}

func ExtMcpFeedbackClientName(v string) attribute.KeyValue {
	return ExtMcpFeedbackClientNameKey.String(v)
}
func SlogExtMcpFeedbackClientName(v string) slog.Attr {
	return slog.String(string(ExtMcpFeedbackClientNameKey), v)
}

func ExtMcpFeedbackClientVersion(v string) attribute.KeyValue {
	return ExtMcpFeedbackClientVersionKey.String(v)
}
func SlogExtMcpFeedbackClientVersion(v string) slog.Attr {
	return slog.String(string(ExtMcpFeedbackClientVersionKey), v)
}

func ExtMcpFeedbackUserID(v string) attribute.KeyValue {
	return ExtMcpFeedbackUserIDKey.String(v)
}
func SlogExtMcpFeedbackUserID(v string) slog.Attr {
	return slog.String(string(ExtMcpFeedbackUserIDKey), v)
}

func TestEvent(v bool) attribute.KeyValue { return TestEventKey.Bool(v) }
func SlogTestEvent(v bool) slog.Attr {
	return slog.Bool(string(TestEventKey), v)
}

func TestEventID(v string) attribute.KeyValue { return TestEventIDKey.String(v) }
func SlogTestEventID(v string) slog.Attr {
	return slog.String(string(TestEventIDKey), v)
}

func ExtMcpConnectionUserMessage(v string) attribute.KeyValue {
	return ExtMcpConnectionUserMessageKey.String(v)
}
func SlogExtMcpConnectionUserMessage(v string) slog.Attr {
	return slog.String(string(ExtMcpConnectionUserMessageKey), v)
}

func ExtMcpConnectionUserNextStep(v string) attribute.KeyValue {
	return ExtMcpConnectionUserNextStepKey.String(v)
}
func SlogExtMcpConnectionUserNextStep(v string) slog.Attr {
	return slog.String(string(ExtMcpConnectionUserNextStepKey), v)
}

func ExtMcpConnectionGrantType(v string) attribute.KeyValue {
	return ExtMcpConnectionGrantTypeKey.String(v)
}
func SlogExtMcpConnectionGrantType(v string) slog.Attr {
	return slog.String(string(ExtMcpConnectionGrantTypeKey), v)
}

func ExtMcpConnectionRepeatedFailures(v uint32) attribute.KeyValue {
	return ExtMcpConnectionRepeatedFailuresKey.Int64(int64(v))
}
func SlogExtMcpConnectionRepeatedFailures(v uint32) slog.Attr {
	return slog.Int64(string(ExtMcpConnectionRepeatedFailuresKey), int64(v))
}

func ExtMcpConnectionDuration(v time.Duration) attribute.KeyValue {
	return ExtMcpConnectionDurationKey.Float64(v.Seconds())
}
func SlogExtMcpConnectionDuration(v time.Duration) slog.Attr {
	return slog.Float64(string(ExtMcpConnectionDurationKey), v.Seconds())
}

func ExtMcpConnectionSubjectKind(v string) attribute.KeyValue {
	return ExtMcpConnectionSubjectKindKey.String(v)
}
func SlogExtMcpConnectionSubjectKind(v string) slog.Attr {
	return slog.String(string(ExtMcpConnectionSubjectKindKey), v)
}

func ExtMcpConnectionClientName(v string) attribute.KeyValue {
	return ExtMcpConnectionClientNameKey.String(v)
}
func SlogExtMcpConnectionClientName(v string) slog.Attr {
	return slog.String(string(ExtMcpConnectionClientNameKey), v)
}

func ExtMcpConnectionClientVersion(v string) attribute.KeyValue {
	return ExtMcpConnectionClientVersionKey.String(v)
}
func SlogExtMcpConnectionClientVersion(v string) slog.Attr {
	return slog.String(string(ExtMcpConnectionClientVersionKey), v)
}

func ProductFeatureName(v string) attribute.KeyValue { return ProductFeatureNameKey.String(v) }
func SlogProductFeatureName(v string) slog.Attr {
	return slog.String(string(ProductFeatureNameKey), v)
}

func ProjectID(v string) attribute.KeyValue { return ProjectIDKey.String(v) }
func SlogProjectID(v string) slog.Attr      { return slog.String(string(ProjectIDKey), v) }

func ProjectSlug(v string) attribute.KeyValue { return ProjectSlugKey.String(v) }
func SlogProjectSlug(v string) slog.Attr      { return slog.String(string(ProjectSlugKey), v) }

func ProjectName(v string) attribute.KeyValue { return ProjectNameKey.String(v) }
func SlogProjectName(v string) slog.Attr      { return slog.String(string(ProjectNameKey), v) }

func RemoteSessionClientID(v string) attribute.KeyValue { return RemoteSessionClientIDKey.String(v) }
func SlogRemoteSessionClientID(v string) slog.Attr {
	return slog.String(string(RemoteSessionClientIDKey), v)
}

func AuditAction(v string) attribute.KeyValue { return AuditActionKey.String(v) }
func SlogAuditAction(v string) slog.Attr      { return slog.String(string(AuditActionKey), v) }

func AuditSubject(v string) attribute.KeyValue { return AuditSubjectKey.String(v) }
func SlogAuditSubject(v string) slog.Attr      { return slog.String(string(AuditSubjectKey), v) }

func AuditSubjectID(v string) attribute.KeyValue { return AuditSubjectIDKey.String(v) }
func SlogAuditSubjectID(v string) slog.Attr      { return slog.String(string(AuditSubjectIDKey), v) }

func UserSessionID(v string) attribute.KeyValue { return UserSessionIDKey.String(v) }
func SlogUserSessionID(v string) slog.Attr      { return slog.String(string(UserSessionIDKey), v) }

func WorkloadIssuerID(v string) attribute.KeyValue { return WorkloadIssuerIDKey.String(v) }
func SlogWorkloadIssuerID(v string) slog.Attr      { return slog.String(string(WorkloadIssuerIDKey), v) }

func WorkloadAssertionIssuer(v string) attribute.KeyValue {
	return WorkloadAssertionIssuerKey.String(v)
}
func SlogWorkloadAssertionIssuer(v string) slog.Attr {
	return slog.String(string(WorkloadAssertionIssuerKey), v)
}

func WorkloadSubject(v string) attribute.KeyValue { return WorkloadSubjectKey.String(v) }
func SlogWorkloadSubject(v string) slog.Attr      { return slog.String(string(WorkloadSubjectKey), v) }

func UserSessionIssuerID(v string) attribute.KeyValue { return UserSessionIssuerIDKey.String(v) }
func SlogUserSessionIssuerID(v string) slog.Attr {
	return slog.String(string(UserSessionIssuerIDKey), v)
}

func InboundSessionIssuerAttachmentScope[V ~string](v V) attribute.KeyValue {
	return InboundSessionIssuerAttachmentScopeKey.String(string(v))
}

func SlogInboundSessionIssuerAttachmentScope[V ~string](v V) slog.Attr {
	return slog.String(string(InboundSessionIssuerAttachmentScopeKey), string(v))
}

func InboundSessionClientRegistrationKind[V ~string](v V) attribute.KeyValue {
	return InboundSessionClientRegistrationKindKey.String(string(v))
}

func SlogInboundSessionClientRegistrationKind[V ~string](v V) slog.Attr {
	return slog.String(string(InboundSessionClientRegistrationKindKey), string(v))
}

func UserSessionSubjectKind(v string) attribute.KeyValue { return UserSessionSubjectKindKey.String(v) }
func SlogUserSessionSubjectKind(v string) slog.Attr {
	return slog.String(string(UserSessionSubjectKindKey), v)
}

func UserSessionClientID(v string) attribute.KeyValue { return UserSessionClientIDKey.String(v) }
func SlogUserSessionClientID(v string) slog.Attr {
	return slog.String(string(UserSessionClientIDKey), v)
}

func RemoteSessionIssuerID(v string) attribute.KeyValue { return RemoteSessionIssuerIDKey.String(v) }
func SlogRemoteSessionIssuerID(v string) slog.Attr {
	return slog.String(string(RemoteSessionIssuerIDKey), v)
}

func RemoteSessionID(v string) attribute.KeyValue { return RemoteSessionIDKey.String(v) }
func SlogRemoteSessionID(v string) slog.Attr {
	return slog.String(string(RemoteSessionIDKey), v)
}

func RemoteSessionRecheckCount(v int) attribute.KeyValue { return RemoteSessionRecheckCountKey.Int(v) }
func SlogRemoteSessionRecheckCount(v int) slog.Attr {
	return slog.Int(string(RemoteSessionRecheckCountKey), v)
}

func RemoteSessionClientMigratedCount(v int64) attribute.KeyValue {
	return RemoteSessionClientMigratedCountKey.Int64(v)
}

func SlogRemoteSessionClientMigratedCount(v int64) slog.Attr {
	return slog.Int64(string(RemoteSessionClientMigratedCountKey), v)
}

func RemoteSessionRevokeDroppedCount(v int) attribute.KeyValue {
	return RemoteSessionRevokeDroppedCountKey.Int(v)
}

func SlogRemoteSessionRevokeDroppedCount(v int) slog.Attr {
	return slog.Int(string(RemoteSessionRevokeDroppedCountKey), v)
}

func RemoteSessionAccessExpiresAt(v time.Time) attribute.KeyValue {
	return RemoteSessionAccessExpiresAtKey.String(v.UTC().Format(time.RFC3339))
}

func SlogRemoteSessionAccessExpiresAt(v time.Time) slog.Attr {
	return slog.Time(string(RemoteSessionAccessExpiresAtKey), v)
}

func UserSessionClientMigratedCount(v int64) attribute.KeyValue {
	return UserSessionClientMigratedCountKey.Int64(v)
}

func SlogUserSessionClientMigratedCount(v int64) slog.Attr {
	return slog.Int64(string(UserSessionClientMigratedCountKey), v)
}

func RemoteMCPConfiguredHeaderName(v string) attribute.KeyValue {
	return RemoteMCPConfiguredHeaderNameKey.String(v)
}
func SlogRemoteMCPConfiguredHeaderName(v string) slog.Attr {
	return slog.String(string(RemoteMCPConfiguredHeaderNameKey), v)
}

func RemoteMCPServerID(v string) attribute.KeyValue { return RemoteMCPServerIDKey.String(v) }
func SlogRemoteMCPServerID(v string) slog.Attr {
	return slog.String(string(RemoteMCPServerIDKey), v)
}

func SlogSessionToolWitnessMiss[V ~string](v V) slog.Attr {
	return slog.String(string(SessionToolWitnessMissKey), string(v))
}

func RemoteMCPServerURL(v string) attribute.KeyValue { return RemoteMCPServerURLKey.String(v) }
func SlogRemoteMCPServerURL(v string) slog.Attr {
	return slog.String(string(RemoteMCPServerURLKey), v)
}

func TunneledMCPServerID(v string) attribute.KeyValue { return TunneledMCPServerIDKey.String(v) }
func TunnelPublicRejectionReason(v string) attribute.KeyValue {
	return TunnelPublicRejectionReasonKey.String(v)
}

func SlogTunneledMCPServerID(v string) slog.Attr {
	return slog.String(string(TunneledMCPServerIDKey), v)
}

func TunnelAnonymousSessionHash(v string) attribute.KeyValue {
	return TunnelAnonymousSessionHashKey.String(v)
}

func SlogTunnelAnonymousSessionHash(v string) slog.Attr {
	return slog.String(string(TunnelAnonymousSessionHashKey), v)
}

func SlogRateLimitName(v string) slog.Attr {
	return slog.String(string(RateLimitNameKey), v)
}

func RemoteMCPProxyInterceptor(v string) attribute.KeyValue {
	return RemoteMCPProxyInterceptorKey.String(v)
}

func SlogRemoteMCPProxyInterceptor(v string) slog.Attr {
	return slog.String(string(RemoteMCPProxyInterceptorKey), v)
}

func RemoteMCPProxyRemoteStatusCode(v int) attribute.KeyValue {
	return RemoteMCPProxyRemoteStatusCodeKey.Int(v)
}

func SlogRemoteMCPProxyRemoteStatusCode(v int) slog.Attr {
	return slog.Int(string(RemoteMCPProxyRemoteStatusCodeKey), v)
}

func RemoteMCPProxyRemoteStatusClass(v string) attribute.KeyValue {
	return RemoteMCPProxyRemoteStatusClassKey.String(v)
}

func SlogRemoteMCPProxyRemoteStatusClass(v string) slog.Attr {
	return slog.String(string(RemoteMCPProxyRemoteStatusClassKey), v)
}

func RemoteMCPProxyUnrecordedReason(v string) attribute.KeyValue {
	return RemoteMCPProxyUnrecordedReasonKey.String(v)
}

func RemoteMCPProxyViaGateway(v bool) attribute.KeyValue {
	return RemoteMCPProxyViaGatewayKey.Bool(v)
}

func SlogRemoteMCPProxyViaGateway(v bool) slog.Attr {
	return slog.Bool(string(RemoteMCPProxyViaGatewayKey), v)
}

func SlogRemoteMCPProxyUpstreamHost(v string) slog.Attr {
	return slog.String(string(RemoteMCPProxyUpstreamHostKey), v)
}

func RemoteMCPProxyStreamEndReason(v string) attribute.KeyValue {
	return RemoteMCPProxyStreamEndReasonKey.String(v)
}

func SlogRemoteMCPProxyStreamEndReason(v string) slog.Attr {
	return slog.String(string(RemoteMCPProxyStreamEndReasonKey), v)
}

func RemoteMCPProxyStreamResponseRelayed(v bool) attribute.KeyValue {
	return RemoteMCPProxyStreamResponseRelayedKey.Bool(v)
}

func SlogRemoteMCPProxyStreamResponseRelayed(v bool) slog.Attr {
	return slog.Bool(string(RemoteMCPProxyStreamResponseRelayedKey), v)
}

func RemoteMCPProxyStreamResumable(v bool) attribute.KeyValue {
	return RemoteMCPProxyStreamResumableKey.Bool(v)
}

func SlogRemoteMCPProxyStreamResumable(v bool) slog.Attr {
	return slog.Bool(string(RemoteMCPProxyStreamResumableKey), v)
}

func RemoteMCPProxyStreamResumeRequested(v bool) attribute.KeyValue {
	return RemoteMCPProxyStreamResumeRequestedKey.Bool(v)
}

func SlogRemoteMCPProxyStreamResumeRequested(v bool) slog.Attr {
	return slog.Bool(string(RemoteMCPProxyStreamResumeRequestedKey), v)
}

func RiskPolicyCount(v int) attribute.KeyValue { return RiskPolicyCountKey.Int(v) }
func SlogRiskPolicyCount(v int) slog.Attr      { return slog.Int(string(RiskPolicyCountKey), v) }

func RiskPolicyID(v string) attribute.KeyValue { return RiskPolicyIDKey.String(v) }
func SlogRiskPolicyID(v string) slog.Attr      { return slog.String(string(RiskPolicyIDKey), v) }

func RiskPolicyApprovalID(v string) attribute.KeyValue { return RiskPolicyApprovalIDKey.String(v) }
func SlogRiskPolicyApprovalID(v string) slog.Attr {
	return slog.String(string(RiskPolicyApprovalIDKey), v)
}

func RiskPolicyApprovalStatus(v string) attribute.KeyValue {
	return RiskPolicyApprovalStatusKey.String(v)
}
func SlogRiskPolicyApprovalStatus(v string) slog.Attr {
	return slog.String(string(RiskPolicyApprovalStatusKey), v)
}

func RiskPolicyName(v string) attribute.KeyValue { return RiskPolicyNameKey.String(v) }
func SlogRiskPolicyName(v string) slog.Attr      { return slog.String(string(RiskPolicyNameKey), v) }

func RiskPolicyType(v string) attribute.KeyValue { return RiskPolicyTypeKey.String(v) }
func SlogRiskPolicyType(v string) slog.Attr      { return slog.String(string(RiskPolicyTypeKey), v) }

func RiskMessageType(v string) attribute.KeyValue { return RiskMessageTypeKey.String(v) }
func SlogRiskMessageType(v string) slog.Attr      { return slog.String(string(RiskMessageTypeKey), v) }

func RiskRuleID(v string) attribute.KeyValue { return RiskRuleIDKey.String(v) }
func SlogRiskRuleID(v string) slog.Attr      { return slog.String(string(RiskRuleIDKey), v) }

func RiskExclusionID(v string) attribute.KeyValue { return RiskExclusionIDKey.String(v) }
func SlogRiskExclusionID(v string) slog.Attr      { return slog.String(string(RiskExclusionIDKey), v) }

func RiskExclusionMatchType(v string) attribute.KeyValue {
	return RiskExclusionMatchTypeKey.String(v)
}

func SlogRiskExclusionMatchType(v string) slog.Attr {
	return slog.String(string(RiskExclusionMatchTypeKey), v)
}

func RiskReconcileRowCount(v int) attribute.KeyValue { return RiskReconcileRowCountKey.Int(v) }
func SlogRiskReconcileRowCount(v int) slog.Attr {
	return slog.Int(string(RiskReconcileRowCountKey), v)
}

func RiskReconcileRowsKept(v int) attribute.KeyValue { return RiskReconcileRowsKeptKey.Int(v) }
func SlogRiskReconcileRowsKept(v int) slog.Attr {
	return slog.Int(string(RiskReconcileRowsKeptKey), v)
}

func SpendRuleID(v string) attribute.KeyValue { return SpendRuleIDKey.String(v) }
func SlogSpendRuleID(v string) slog.Attr      { return slog.String(string(SpendRuleIDKey), v) }

func RiskSource(v string) attribute.KeyValue { return RiskSourceKey.String(v) }
func SlogRiskSource(v string) slog.Attr      { return slog.String(string(RiskSourceKey), v) }

func RiskScanAttempt(v int) attribute.KeyValue { return RiskScanAttemptKey.Int(v) }
func SlogRiskScanAttempt(v int) slog.Attr      { return slog.Int(string(RiskScanAttemptKey), v) }

func RiskScanMaxAttempts(v int) attribute.KeyValue { return RiskScanMaxAttemptsKey.Int(v) }
func SlogRiskScanMaxAttempts(v int) slog.Attr      { return slog.Int(string(RiskScanMaxAttemptsKey), v) }

func RiskScanBatchIndex(v int) attribute.KeyValue { return RiskScanBatchIndexKey.Int(v) }
func SlogRiskScanBatchIndex(v int) slog.Attr      { return slog.Int(string(RiskScanBatchIndexKey), v) }

func RiskScanTextSize(v int) attribute.KeyValue { return RiskScanTextSizeKey.Int(v) }
func SlogRiskScanTextSize(v int) slog.Attr      { return slog.Int(string(RiskScanTextSizeKey), v) }

func SlogRiskScanLimitBytes(v int) slog.Attr {
	return slog.Int(string(RiskScanLimitBytesKey), v)
}

func RiskEnforcementTruncated(v bool) attribute.KeyValue {
	return RiskEnforcementTruncatedKey.Bool(v)
}

// RiskEnforcementFailMode is what a realtime scan does after a Pub/Sub
// enforcement lane degrades: "open" allows the event, "closed" denies it.
func RiskEnforcementFailMode(v string) attribute.KeyValue {
	return RiskEnforcementFailModeKey.String(v)
}

func SlogRiskEnforcementFailMode(v string) slog.Attr {
	return slog.String(string(RiskEnforcementFailModeKey), v)
}

func RiskScanRequestID(v string) attribute.KeyValue { return RiskScanRequestIDKey.String(v) }
func SlogRiskScanRequestID(v string) slog.Attr {
	return slog.String(string(RiskScanRequestIDKey), v)
}

func RiskScanEngine(v string) attribute.KeyValue { return RiskScanEngineKey.String(v) }
func SlogRiskScanEngine(v string) slog.Attr      { return slog.String(string(RiskScanEngineKey), v) }

func RiskScanSelectionReason[V ~string](v V) attribute.KeyValue {
	return RiskScanSelectionReasonKey.String(string(v))
}

func SlogRiskScanSelectionReason(v string) slog.Attr {
	return slog.String(string(RiskScanSelectionReasonKey), v)
}

func RiskFindingID(v string) attribute.KeyValue { return RiskFindingIDKey.String(v) }
func SlogRiskFindingID(v string) slog.Attr      { return slog.String(string(RiskFindingIDKey), v) }

func RiskPolicyVersion(v int64) attribute.KeyValue { return RiskPolicyVersionKey.Int64(v) }
func SlogRiskPolicyVersion(v int64) slog.Attr {
	return slog.Int64(string(RiskPolicyVersionKey), v)
}

func SlogHooksRolloutVersion(v int) slog.Attr {
	return slog.Int(string(HooksRolloutVersionKey), v)
}

func RiskConfidence(v float64) attribute.KeyValue { return RiskConfidenceKey.Float64(v) }
func SlogRiskConfidence(v float64) slog.Attr {
	return slog.Float64(string(RiskConfidenceKey), v)
}

func RiskTags(v []string) attribute.KeyValue { return RiskTagsKey.StringSlice(v) }
func SlogRiskTags(v []string) slog.Attr      { return slog.Any(string(RiskTagsKey), v) }

func RiskSurface(v string) attribute.KeyValue { return RiskSurfaceKey.String(v) }
func SlogRiskSurface(v string) slog.Attr      { return slog.String(string(RiskSurfaceKey), v) }

func RiskField(v string) attribute.KeyValue { return RiskFieldKey.String(v) }
func SlogRiskField(v string) slog.Attr      { return slog.String(string(RiskFieldKey), v) }

func RiskPath(v string) attribute.KeyValue { return RiskPathKey.String(v) }
func SlogRiskPath(v string) slog.Attr      { return slog.String(string(RiskPathKey), v) }

func RiskStartPos(v int64) attribute.KeyValue { return RiskStartPosKey.Int64(v) }
func SlogRiskStartPos(v int64) slog.Attr      { return slog.Int64(string(RiskStartPosKey), v) }

func RiskEndPos(v int64) attribute.KeyValue { return RiskEndPosKey.Int64(v) }
func SlogRiskEndPos(v int64) slog.Attr      { return slog.Int64(string(RiskEndPosKey), v) }

// RiskScanMode is how a risk scan was invoked: "sync" for realtime
// enforcement, "async" for batch scans. Distinct from the enforcement
// dispatcher's lane (scanner + policy).
func RiskScanMode(v string) attribute.KeyValue { return RiskScanModeKey.String(v) }
func SlogRiskScanMode(v string) slog.Attr      { return slog.String(string(RiskScanModeKey), v) }

// RiskLLMTokenKind distinguishes "input" from "output" tokens on risk model
// token counters.
func RiskLLMTokenKind(v string) attribute.KeyValue { return RiskLLMTokenKindKey.String(v) }
func SlogRiskLLMTokenKind(v string) slog.Attr      { return slog.String(string(RiskLLMTokenKindKey), v) }

// RiskLLMModel is the served model name the risk analyzer called.
func RiskLLMModel(v string) attribute.KeyValue { return RiskLLMModelKey.String(v) }
func SlogRiskLLMModel(v string) slog.Attr      { return slog.String(string(RiskLLMModelKey), v) }

// RiskLLMFindingCount is the number of findings one risk analyzer verdict
// produced for the requesting policy's sources.
func RiskLLMFindingCount(v int) attribute.KeyValue { return RiskLLMFindingCountKey.Int(v) }
func SlogRiskLLMFindingCount(v int) slog.Attr      { return slog.Int(string(RiskLLMFindingCountKey), v) }

// SlogRiskLLMPublishFailedCount is the number of a batch's LLM analysis
// requests the topic did not acknowledge.
func SlogRiskLLMPublishFailedCount(v int) slog.Attr {
	return slog.Int(string(RiskLLMPublishFailedCountKey), v)
}

// SlogRiskLLMCompletion is the raw reply text of a risk model call, logged
// only when it could not be parsed as a verdict.
func SlogRiskLLMCompletion(v string) slog.Attr { return slog.String(string(RiskLLMCompletionKey), v) }

func SecretName(v string) attribute.KeyValue { return SecretNameKey.String(v) }
func SlogSecretName(v string) slog.Attr      { return slog.String(string(SecretNameKey), v) }

func TemporalWorkflowID(v string) attribute.KeyValue { return TemporalWorkflowIDKey.String(v) }
func SlogTemporalWorkflowID(v string) slog.Attr      { return slog.String(string(TemporalWorkflowIDKey), v) }

func SecurityPlacement(v string) attribute.KeyValue { return SecurityPlacementKey.String(v) }
func SlogSecurityPlacement(v string) slog.Attr      { return slog.String(string(SecurityPlacementKey), v) }

func SecurityScheme(v string) attribute.KeyValue { return SecuritySchemeKey.String(v) }
func SlogSecurityScheme(v string) slog.Attr      { return slog.String(string(SecuritySchemeKey), v) }

func SecurityType(v string) attribute.KeyValue { return SecurityTypeKey.String(v) }
func SlogSecurityType(v string) slog.Attr      { return slog.String(string(SecurityTypeKey), v) }

func SessionID(v string) attribute.KeyValue { return SessionIDKey.String(v) }
func SlogSessionID(v string) slog.Attr      { return slog.String(string(SessionIDKey), v) }

func TransferFailureReason(v string) attribute.KeyValue { return TransferFailureReasonKey.String(v) }
func SlogTransferFailureReason(v string) slog.Attr {
	return slog.String(string(TransferFailureReasonKey), v)
}

func TransferSigninError(v string) attribute.KeyValue { return TransferSigninErrorKey.String(v) }
func SlogTransferSigninError(v string) slog.Attr {
	return slog.String(string(TransferSigninErrorKey), v)
}

func SourceHost(v string) attribute.KeyValue { return SessionTransferSourceHostKey.String(v) }
func SlogSourceHost(v string) slog.Attr      { return slog.String(string(SessionTransferSourceHostKey), v) }

func TargetHost(v string) attribute.KeyValue { return SessionTransferTargetHostKey.String(v) }
func SlogTargetHost(v string) slog.Attr      { return slog.String(string(SessionTransferTargetHostKey), v) }

func SlackEventFull(v any) attribute.KeyValue { return SlackEventFullKey.String(fmt.Sprintf("%v", v)) }
func SlogSlackEventFull(v any) slog.Attr      { return slog.Any(string(SlackEventFullKey), v) }

func SlackEventType(v string) attribute.KeyValue { return SlackEventTypeKey.String(v) }
func SlogSlackEventType(v string) slog.Attr      { return slog.String(string(SlackEventTypeKey), v) }

func SlackTeamID(v string) attribute.KeyValue { return SlackTeamIDKey.String(v) }
func SlogSlackTeamID(v string) slog.Attr      { return slog.String(string(SlackTeamIDKey), v) }

func SvixAppID(v string) attribute.KeyValue { return SvixAppIDKey.String(v) }
func SlogSvixAppID(v string) slog.Attr      { return slog.String(string(SvixAppIDKey), v) }

func SvixMessageID(v string) attribute.KeyValue { return SvixMessageIDKey.String(v) }
func SlogSvixMessageID(v string) slog.Attr      { return slog.String(string(SvixMessageIDKey), v) }

func WebhookDropReason(v string) attribute.KeyValue { return WebhookDropReasonKey.String(v) }
func SlogWebhookDropReason(v string) slog.Attr {
	return slog.String(string(WebhookDropReasonKey), v)
}

func SvixPreviousAppID(v string) attribute.KeyValue { return SvixPreviousAppIDKey.String(v) }
func SlogSvixPreviousAppID(v string) slog.Attr      { return slog.String(string(SvixPreviousAppIDKey), v) }

func GenAIToolCallArguments(v string) attribute.KeyValue { return GenAIToolCallArgumentsKey.String(v) }
func SlogGenAIToolCallArguments(v string) slog.Attr {
	return slog.String(string(GenAIToolCallArgumentsKey), v)
}

func GenAIToolCallResult(v string) attribute.KeyValue { return GenAIToolCallResultKey.String(v) }
func SlogGenAIToolCallResult(v string) slog.Attr {
	return slog.String(string(GenAIToolCallResultKey), v)
}

func ToolCallKind[V string](v V) attribute.KeyValue { return ToolCallKindKey.String(string(v)) }
func SlogToolCallKind[V string](v V) slog.Attr {
	return slog.String(string(ToolCallKindKey), string(v))
}

func ToolCallSource(v string) attribute.KeyValue { return ToolCallSourceKey.String(v) }
func SlogToolCallSource(v string) slog.Attr      { return slog.String(string(ToolCallSourceKey), v) }

func ToolID(v string) attribute.KeyValue { return ToolIDKey.String(v) }
func SlogToolID(v string) slog.Attr      { return slog.String(string(ToolIDKey), v) }

func ToolURN(v string) attribute.KeyValue { return ToolURNKey.String(v) }
func SlogToolURN(v string) slog.Attr      { return slog.String(string(ToolURNKey), v) }

func ToolName(v string) attribute.KeyValue { return ToolNameKey.String(v) }
func SlogToolName(v string) slog.Attr      { return slog.String(string(ToolNameKey), v) }

func ResourceID(v string) attribute.KeyValue { return ResourceIDKey.String(v) }
func SlogResourceID(v string) slog.Attr      { return slog.String(string(ResourceIDKey), v) }

func ResourceName(v string) attribute.KeyValue { return ResourceNameKey.String(v) }
func SlogResourceName(v string) slog.Attr      { return slog.String(string(ResourceNameKey), v) }

func ResourceURN(v string) attribute.KeyValue { return ResourceURNKey.String(v) }
func SlogResourceURN(v string) slog.Attr      { return slog.String(string(ResourceURNKey), v) }

func ResourceURI(v string) attribute.KeyValue { return ResourceURIKey.String(v) }
func SlogResourceURI(v string) slog.Attr      { return slog.String(string(ResourceURIKey), v) }

func McpServerID(v string) attribute.KeyValue { return McpServerIDKey.String(v) }
func SlogMcpServerID(v string) slog.Attr      { return slog.String(string(McpServerIDKey), v) }

func McpServerIDs(v []string) attribute.KeyValue { return McpServerIDsKey.StringSlice(v) }
func SlogMcpServerIDs(v []string) slog.Attr      { return slog.Any(string(McpServerIDsKey), v) }

func McpServerSlug(v string) attribute.KeyValue { return McpServerSlugKey.String(v) }
func SlogMcpServerSlug(v string) slog.Attr      { return slog.String(string(McpServerSlugKey), v) }

func McpEndpointID(v string) attribute.KeyValue { return McpEndpointIDKey.String(v) }
func SlogMcpEndpointID(v string) slog.Attr      { return slog.String(string(McpEndpointIDKey), v) }

func MetaMcpServerID(v string) attribute.KeyValue   { return MetaMcpServerIDKey.String(v) }
func SlogMetaMcpServerID(v string) slog.Attr        { return slog.String(string(MetaMcpServerIDKey), v) }
func MetaMemberBackend(v string) attribute.KeyValue { return MetaMemberBackendKey.String(v) }
func MetaDispatchOutcome[V ~string](v V) attribute.KeyValue {
	return MetaDispatchOutcomeKey.String(string(v))
}

func SlogMcpConsentMemberProjectID(v string) slog.Attr {
	return slog.String(string(McpConsentMemberProjectIDKey), v)
}
func SlogMcpConsentCatalogID(v string) slog.Attr {
	return slog.String(string(McpConsentCatalogIDKey), v)
}
func SlogMcpConsentDiscoveryMode(v string) slog.Attr {
	return slog.String(string(McpConsentDiscoveryModeKey), v)
}
func SlogMcpConsentCatalogMode(v string) slog.Attr {
	return slog.String(string(McpConsentCatalogModeKey), v)
}
func SlogMcpConsentExecute(v bool) slog.Attr { return slog.Bool(string(McpConsentExecuteKey), v) }
func SlogMcpConsentComparisons(v map[string]bool) slog.Attr {
	return slog.Any(string(McpConsentComparisonsKey), v)
}
func SlogMcpConsentExpiresAt(v time.Time) slog.Attr {
	return slog.Time(string(McpConsentExpiresAtKey), v)
}

func ToolsetID(v string) attribute.KeyValue { return ToolsetIDKey.String(v) }
func SlogToolsetID(v string) slog.Attr      { return slog.String(string(ToolsetIDKey), v) }

func PluginSlug(v string) attribute.KeyValue { return PluginSlugKey.String(v) }
func SlogPluginSlug(v string) slog.Attr      { return slog.String(string(PluginSlugKey), v) }

func PluginServerIDs(v []string) attribute.KeyValue { return PluginServerIDsKey.StringSlice(v) }
func SlogPluginServerIDs(v []string) slog.Attr      { return slog.Any(string(PluginServerIDsKey), v) }

func ToolsetSlug(v string) attribute.KeyValue { return ToolsetSlugKey.String(v) }
func SlogToolsetSlug(v string) slog.Attr      { return slog.String(string(ToolsetSlugKey), v) }

func ToolsetMCPSlug(v string) attribute.KeyValue { return ToolsetMCPSlugKey.String(v) }
func SlogToolsetMCPSlug(v string) slog.Attr      { return slog.String(string(ToolsetMCPSlugKey), v) }

func ToolsetMCPEnabled(v bool) attribute.KeyValue { return ToolsetMCPEnabledKey.Bool(v) }
func SlogToolsetMCPEnabled(v bool) slog.Attr      { return slog.Bool(string(ToolsetMCPEnabledKey), v) }

func McpURL(v string) attribute.KeyValue { return McpURLKey.String(v) }
func SlogMcpURL(v string) slog.Attr      { return slog.String(string(McpURLKey), v) }

func SlogMcpSessionSubject(v string) slog.Attr { return slog.String(string(McpSessionSubjectKey), v) }

func McpClientName(v string) attribute.KeyValue { return McpClientNameKey.String(v) }
func SlogMcpClientName(v string) slog.Attr      { return slog.String(string(McpClientNameKey), v) }

func McpClientVersion(v string) attribute.KeyValue { return McpClientVersionKey.String(v) }
func SlogMcpClientVersion(v string) slog.Attr {
	return slog.String(string(McpClientVersionKey), v)
}

func McpMethod(v string) attribute.KeyValue { return McpMethodKey.String(v) }
func SlogMcpMethod(v string) slog.Attr      { return slog.String(string(McpMethodKey), v) }

func McpSurface(v string) attribute.KeyValue { return McpSurfaceKey.String(v) }
func SlogMcpSurface(v string) slog.Attr      { return slog.String(string(McpSurfaceKey), v) }

func McpRejectionReason[V ~string](v V) attribute.KeyValue {
	return McpRejectionReasonKey.String(string(v))
}

func McpGatewayCallerKind[V ~string](v V) attribute.KeyValue {
	return McpGatewayCallerKindKey.String(string(v))
}

func McpGatewayType[V ~string](v V) attribute.KeyValue {
	return McpGatewayTypeKey.String(string(v))
}

func McpGatewayRefusalReason[V ~string](v V) attribute.KeyValue {
	return McpGatewayRefusalReasonKey.String(string(v))
}

func AgentID(v string) attribute.KeyValue { return AgentIDKey.String(v) }
func SlogMcpRejectionReason[V ~string](v V) slog.Attr {
	return slog.String(string(McpRejectionReasonKey), string(v))
}

func McpSkillOrigin[V ~string](v V) attribute.KeyValue { return McpSkillOriginKey.String(string(v)) }
func SlogMcpSkillOrigin[V ~string](v V) slog.Attr {
	return slog.String(string(McpSkillOriginKey), string(v))
}

func McpSkillResource[V ~string](v V) attribute.KeyValue {
	return McpSkillResourceKey.String(string(v))
}
func SlogMcpSkillResource[V ~string](v V) slog.Attr {
	return slog.String(string(McpSkillResourceKey), string(v))
}

func McpSkillPinConflictCount(v int) attribute.KeyValue { return McpSkillPinConflictCountKey.Int(v) }
func SlogMcpSkillPinConflictCount(v int) slog.Attr {
	return slog.Int(string(McpSkillPinConflictCountKey), v)
}

func McpSkillID(v string) attribute.KeyValue { return McpSkillIDKey.String(v) }
func SlogMcpSkillID(v string) slog.Attr      { return slog.String(string(McpSkillIDKey), v) }

func McpSkillVersionID(v string) attribute.KeyValue { return McpSkillVersionIDKey.String(v) }
func SlogMcpSkillVersionID(v string) slog.Attr {
	return slog.String(string(McpSkillVersionIDKey), v)
}

func McpSkillDigest(v string) attribute.KeyValue { return McpSkillDigestKey.String(v) }
func SlogMcpSkillDigest(v string) slog.Attr      { return slog.String(string(McpSkillDigestKey), v) }

func McpSkillTargetKind[V ~string](v V) attribute.KeyValue {
	return McpSkillTargetKindKey.String(string(v))
}
func SlogMcpSkillTargetKind[V ~string](v V) slog.Attr {
	return slog.String(string(McpSkillTargetKindKey), string(v))
}

func McpSkillTargetID(v string) attribute.KeyValue { return McpSkillTargetIDKey.String(v) }
func SlogMcpSkillTargetID(v string) slog.Attr {
	return slog.String(string(McpSkillTargetIDKey), v)
}

func McpKillswitchSurface[V ~string](v V) attribute.KeyValue {
	return McpKillswitchSurfaceKey.String(string(v))
}

func McpKillswitchIdentityClass[V ~string](v V) attribute.KeyValue {
	return McpKillswitchIdentityClassKey.String(string(v))
}

func McpKillswitchResourceClass[V ~string](v V) attribute.KeyValue {
	return McpKillswitchResourceClassKey.String(string(v))
}

func MCPRequestedProtocolVersion(v string) attribute.KeyValue {
	return McpRequestedProtocolVersionKey.String(v)
}

func SlogMCPRequestedProtocolVersion(v string) slog.Attr {
	return slog.String(string(McpRequestedProtocolVersionKey), v)
}

func MCPNegotiatedProtocolVersion(v string) attribute.KeyValue {
	return McpNegotiatedProtocolVersionKey.String(v)
}

func SlogMCPNegotiatedProtocolVersion(v string) slog.Attr {
	return slog.String(string(McpNegotiatedProtocolVersionKey), v)
}

func MCPRequestedTags(v []string) attribute.KeyValue { return McpRequestedTagsKey.StringSlice(v) }
func SlogMCPRequestedTags(v []string) slog.Attr {
	return slog.Any(string(McpRequestedTagsKey), v)
}

func MCPToolsReturned(v int) attribute.KeyValue { return McpToolsReturnedKey.Int(v) }
func SlogMCPToolsReturned(v int) slog.Attr      { return slog.Int(string(McpToolsReturnedKey), v) }

func MCPToolsFiltered(v int) attribute.KeyValue { return McpToolsFilteredKey.Int(v) }
func SlogMCPToolsFiltered(v int) slog.Attr      { return slog.Int(string(McpToolsFilteredKey), v) }

func ToolVariationsGroupID(v string) attribute.KeyValue { return ToolVariationsGroupIDKey.String(v) }
func SlogToolVariationsGroupID(v string) slog.Attr {
	return slog.String(string(ToolVariationsGroupIDKey), v)
}

func MimeType(v string) attribute.KeyValue { return MimeTypeKey.String(v) }
func SlogMimeType(v string) slog.Attr      { return slog.String(string(MimeTypeKey), v) }

func ToolCallDuration(v time.Duration) attribute.KeyValue {
	return ToolCallDurationKey.Float64(v.Seconds())
}

func SlogToolCallDuration(v time.Duration) slog.Attr {
	return slog.Float64(string(ToolCallDurationKey), v.Seconds())
}

func ToolCallID(v string) attribute.KeyValue { return ToolCallIDKey.String(v) }
func SlogToolCallID(v string) slog.Attr      { return slog.String(string(ToolCallIDKey), v) }

func ToolCallInterruptReason(v string) attribute.KeyValue {
	return ToolCallInterruptReasonKey.String(v)
}
func SlogToolCallInterruptReason(v string) slog.Attr {
	return slog.String(string(ToolCallInterruptReasonKey), v)
}

func VisibilityInternal() attribute.KeyValue {
	return VisibilityKey.String(VisibilityInternalValue)
}

func SlogVisibilityInternal() slog.Attr {
	return slog.String(string(VisibilityKey), VisibilityInternalValue)
}

func PaginationTsStart(v time.Time) attribute.KeyValue {
	return PaginationTsStartKey.String(v.Format(time.RFC3339))
}

func SlogPaginationTsStart(v time.Time) slog.Attr {
	return slog.Time(string(PaginationTsStartKey), v)
}

func PaginationTsEnd(v time.Time) attribute.KeyValue {
	return PaginationTsEndKey.String(v.Format(time.RFC3339))
}

func SlogPaginationTsEnd(v time.Time) slog.Attr {
	return slog.Time(string(PaginationTsEndKey), v)
}

func PaginationCursor(v string) attribute.KeyValue {
	return PaginationCursorKey.String(v)
}

func SlogPaginationCursor(v time.Time) slog.Attr {
	return slog.Time(string(PaginationCursorKey), v)
}

func PaginationLimit(v int) attribute.KeyValue { return PaginationLimitKey.Int(v) }
func SlogPaginationLimit(v int) slog.Attr {
	return slog.Int(string(PaginationLimitKey), v)
}

func PaginationSortOrder(v string) attribute.KeyValue { return PaginationSortOrderKey.String(v) }
func SlogPaginationSortOrder(v string) slog.Attr {
	return slog.String(string(PaginationSortOrderKey), v)
}

func HTTPClientRequestDuration(v float64) attribute.KeyValue {
	return HTTPClientRequestDurationKey.Float64(v)
}

func SlogHTTPClientRequestDuration(v float64) slog.Attr {
	return slog.Float64(string(HTTPClientRequestDurationKey), v)
}

func HTTPRequestBodyBytes(v int) attribute.KeyValue { return HTTPRequestSizeKey.Int(v) }
func SlogHTTPRequestBodyBytes(v int) slog.Attr {
	return slog.Int(string(HTTPRequestSizeKey), v)
}

func HTTPResponseBodyBytes(v int) attribute.KeyValue { return HTTPResponseSizeKey.Int(v) }
func SlogHTTPResponseBodyBytes(v int) slog.Attr {
	return slog.Int(string(HTTPResponseSizeKey), v)
}

func PaginationHasNextPage(v bool) attribute.KeyValue { return PaginationHasNextPageKey.Bool(v) }
func SlogPaginationHasNextPage(v bool) slog.Attr {
	return slog.Bool(string(PaginationHasNextPageKey), v)
}

func ClickhouseQueryDurationMs(v float64) attribute.KeyValue {
	return ClickhouseQueryDurationMsKey.Float64(v)
}

func SlogClickhouseQueryDurationMs(v float64) slog.Attr {
	return slog.Float64(string(ClickhouseQueryDurationMsKey), v)
}

func MCPRegistryID(v string) attribute.KeyValue { return MCPRegistryIDKey.String(v) }
func SlogMCPRegistryID(v string) slog.Attr      { return slog.String(string(MCPRegistryIDKey), v) }

func MCPApprovalRequestID(v string) attribute.KeyValue { return MCPApprovalRequestIDKey.String(v) }
func SlogMCPApprovalRequestID(v string) slog.Attr {
	return slog.String(string(MCPApprovalRequestIDKey), v)
}

func MCPRegistryURL(v string) attribute.KeyValue { return MCPRegistryURLKey.String(v) }
func SlogMCPRegistryURL(v string) slog.Attr      { return slog.String(string(MCPRegistryURLKey), v) }

func ExternalMCPID(v string) attribute.KeyValue { return ExternalMCPIDKey.String(v) }
func SlogExternalMCPID(v string) slog.Attr      { return slog.String(string(ExternalMCPIDKey), v) }

func ExternalMCPName(v string) attribute.KeyValue { return ExternalMCPNameKey.String(v) }
func SlogExternalMCPName(v string) slog.Attr      { return slog.String(string(ExternalMCPNameKey), v) }

func URL(v string) attribute.KeyValue { return URLKey.String(v) }
func SlogURL(v string) slog.Attr      { return slog.String(string(URLKey), v) }

func RetryAttempt(v int) attribute.KeyValue { return RetryAttemptKey.Int(v) }
func SlogRetryAttempt(v int) slog.Attr      { return slog.Int(string(RetryAttemptKey), v) }

func RetryWait(v time.Duration) attribute.KeyValue { return RetryWaitKey.String(v.String()) }
func SlogRetryWait(v time.Duration) slog.Attr      { return slog.Duration(string(RetryWaitKey), v) }

// GenAI semantic convention helpers

func GenAIOperationName(v string) attribute.KeyValue { return GenAIOperationNameKey.String(v) }

func SlogGenAIOperationName(v string) slog.Attr {
	return slog.String(string(GenAIOperationNameKey), v)
}

func GenAIProviderName(v string) attribute.KeyValue { return GenAIProviderNameKey.String(v) }
func SlogGenAIProviderName(v string) slog.Attr {
	return slog.String(string(GenAIProviderNameKey), v)
}

func GenAIRequestModel(v string) attribute.KeyValue { return GenAIRequestModelKey.String(v) }
func SlogGenAIRequestModel(v string) slog.Attr {
	return slog.String(string(GenAIRequestModelKey), v)
}

func GenAIResponseModel(v string) attribute.KeyValue { return GenAIResponseModelKey.String(v) }
func SlogGenAIResponseModel(v string) slog.Attr {
	return slog.String(string(GenAIResponseModelKey), v)
}

func GenAIResponseID(v string) attribute.KeyValue { return GenAIResponseIDKey.String(v) }
func SlogGenAIResponseID(v string) slog.Attr      { return slog.String(string(GenAIResponseIDKey), v) }

func GenAIResponseFinishReasons(v []string) attribute.KeyValue {
	return GenAIResponseFinishReasonsKey.StringSlice(v)
}

func SlogGenAIResponseFinishReasons(v []string) slog.Attr {
	return slog.Any(string(GenAIResponseFinishReasonsKey), v)
}

func GenAIConversationID(v string) attribute.KeyValue { return GenAIConversationIDKey.String(v) }
func SlogGenAIConversationID(v string) slog.Attr {
	return slog.String(string(GenAIConversationIDKey), v)
}

func GenAIUsageInputTokens(v int) attribute.KeyValue { return GenAIUsageInputTokensKey.Int(v) }
func SlogGenAIUsageInputTokens(v int) slog.Attr      { return slog.Int(string(GenAIUsageInputTokensKey), v) }

func GenAIUsageOutputTokens(v int) attribute.KeyValue { return GenAIUsageOutputTokensKey.Int(v) }
func SlogGenAIUsageOutputTokens(v int) slog.Attr {
	return slog.Int(string(GenAIUsageOutputTokensKey), v)
}

func GenAIUsageTotalTokens(v int) attribute.KeyValue { return GenAIUsageTotalTokensKey.Int(v) }
func SlogGenAIUsageTotalTokens(v int) slog.Attr      { return slog.Int(string(GenAIUsageTotalTokensKey), v) }

func GenAIRequestTemperature(v float64) attribute.KeyValue {
	return GenAIRequestTemperatureKey.Float64(v)
}

func SlogGenAIRequestTemperature(v float64) slog.Attr {
	return slog.Float64(string(GenAIRequestTemperatureKey), v)
}

func GenAIRequestMaxTokens(v int) attribute.KeyValue { return GenAIRequestMaxTokensKey.Int(v) }
func SlogGenAIRequestMaxTokens(v int) slog.Attr      { return slog.Int(string(GenAIRequestMaxTokensKey), v) }

func GenAIRequestTopP(v float64) attribute.KeyValue { return GenAIRequestTopPKey.Float64(v) }
func SlogGenAIRequestTopP(v float64) slog.Attr      { return slog.Float64(string(GenAIRequestTopPKey), v) }

func GenAIToolCallID(v string) attribute.KeyValue { return GenAIToolCallIDKey.String(v) }
func SlogGenAIToolCallID(v string) slog.Attr      { return slog.String(string(GenAIToolCallIDKey), v) }

func GenAIToolName(v string) attribute.KeyValue { return GenAIToolNameKey.String(v) }
func SlogGenAIToolName(v string) slog.Attr      { return slog.String(string(GenAIToolNameKey), v) }

func McpMethodName(v string) attribute.KeyValue { return McpMethodNameKey.String(v) }

func McpSessionID(v string) attribute.KeyValue { return McpSessionIDKey.String(v) }

func GenAIToolType(v string) attribute.KeyValue { return GenAIToolTypeKey.String(v) }
func SlogGenAIToolType(v string) slog.Attr      { return slog.String(string(GenAIToolTypeKey), v) }

func GenAIToolDescription(v string) attribute.KeyValue { return GenAIToolDescriptionKey.String(v) }
func SlogGenAIToolDescription(v string) slog.Attr {
	return slog.String(string(GenAIToolDescriptionKey), v)
}

func GenAIToolCalls(v string) attribute.KeyValue { return GenAIToolCallsKey.String(v) }
func SlogGenAIToolCalls(v string) slog.Attr      { return slog.String(string(GenAIToolCallsKey), v) }

func GenAIInputMessages(v string) attribute.KeyValue { return GenAIInputMessagesKey.String(v) }
func SlogGenAIInputMessages(v string) slog.Attr {
	return slog.String(string(GenAIInputMessagesKey), v)
}

func GenAIOutputMessages(v string) attribute.KeyValue { return GenAIOutputMessagesKey.String(v) }
func SlogGenAIOutputMessages(v string) slog.Attr {
	return slog.String(string(GenAIOutputMessagesKey), v)
}

func GenAISystemInstructions(v string) attribute.KeyValue {
	return GenAISystemInstructionsKey.String(v)
}

func SlogGenAISystemInstructions(v string) slog.Attr {
	return slog.String(string(GenAISystemInstructionsKey), v)
}

func GenAIConversationDurationMs(v float64) attribute.KeyValue {
	return GenAIConversationDuration.Float64(v)
}

func SlogGenAIConversationDurationMs(v float64) slog.Attr {
	return slog.Float64(string(GenAIConversationDuration), v)
}

// GenAI Evaluation helpers
func GenAIEvaluationName(v string) attribute.KeyValue { return GenAIEvaluationNameKey.String(v) }

func SlogGenAIEvaluationName(v string) slog.Attr {
	return slog.String(string(GenAIEvaluationNameKey), v)
}

func GenAIEvaluationScoreValue(v int) attribute.KeyValue { return GenAIEvaluationScoreValueKey.Int(v) }
func SlogGenAIEvaluationScoreValue(v int) slog.Attr {
	return slog.Int(string(GenAIEvaluationScoreValueKey), v)
}

func GenAIEvaluationScoreLabel(v string) attribute.KeyValue {
	return GenAIEvaluationScoreLabelKey.String(v)
}

func SlogGenAIEvaluationScoreLabel(v string) slog.Attr {
	return slog.String(string(GenAIEvaluationScoreLabelKey), v)
}

func GenAIEvaluationExplanation(v string) attribute.KeyValue {
	return GenAIEvaluationExplanationKey.String(v)
}

func SlogGenAIEvaluationExplanation(v string) slog.Attr {
	return slog.String(string(GenAIEvaluationExplanationKey), v)
}

func GenAIUsageCacheReadInputTokens(v int) attribute.KeyValue {
	return GenAIUsageCacheReadInputTokensKey.Int(v)
}

func SlogGenAIUsageCacheReadInputTokens(v int) slog.Attr {
	return slog.Int(string(GenAIUsageCacheReadInputTokensKey), v)
}

func GenAIUsageCacheCreationInputTokens(v int) attribute.KeyValue {
	return GenAIUsageCacheCreationInputTokensKey.Int(v)
}

func SlogGenAIUsageCacheCreationInputTokens(v int) slog.Attr {
	return slog.Int(string(GenAIUsageCacheCreationInputTokensKey), v)
}

func GenAIUsageReasoningTokens(v int) attribute.KeyValue {
	return GenAIUsageReasoningTokensKey.Int(v)
}

func GenAIUsageCost(v float64) attribute.KeyValue { return GenAIUsageCostKey.Float64(v) }
func SlogGenAIUsageCost(v float64) slog.Attr {
	return slog.Float64(string(GenAIUsageCostKey), v)
}

func TimeUnixNano(v int64) attribute.KeyValue { return TimeUnixNanoKey.Int64(v) }
func SlogTimeUnixNano(v int64) slog.Attr      { return slog.Int64(string(TimeUnixNanoKey), v) }

func ObservedTimeUnixNano(v int64) attribute.KeyValue { return ObservedTimeUnixNanoKey.Int64(v) }
func SlogObservedTimeUnixNano(v int64) slog.Attr {
	return slog.Int64(string(ObservedTimeUnixNanoKey), v)
}

func LogSeverityText(v string) attribute.KeyValue { return LogSeverityKey.String(v) }
func SlogLogSeverityText(v string) slog.Attr      { return slog.String(string(LogSeverityKey), v) }

func LogBody(v string) attribute.KeyValue { return LogBodyKey.String(v) }
func SlogLogBody(v string) slog.Attr      { return slog.String(string(LogBodyKey), v) }

func WorkOSEventID(v string) attribute.KeyValue { return WorkOSEventIDKey.String(v) }
func SlogWorkOSEventID(v string) slog.Attr      { return slog.String(string(WorkOSEventIDKey), v) }

func WorkOSEventType(v string) attribute.KeyValue { return WorkOSEventTypeKey.String(v) }
func SlogWorkOSEventType(v string) slog.Attr      { return slog.String(string(WorkOSEventTypeKey), v) }

func WorkOSEventOrganizationID(v string) attribute.KeyValue {
	return WorkOSEventOrganizationIDKey.String(v)
}

func SlogWorkOSEventOrganizationID(v string) slog.Attr {
	return slog.String(string(WorkOSEventOrganizationIDKey), v)
}

func StatsToolCallCount(v int) attribute.KeyValue { return StatsToolCallCountKey.Int(v) }
func SlogStatsToolCallCount(v int) slog.Attr      { return slog.Int(string(StatsToolCallCountKey), v) }

func StatsMCPServerCount(v int) attribute.KeyValue { return StatsMCPServerCountKey.Int(v) }
func SlogStatsMCPServerCount(v int) slog.Attr      { return slog.Int(string(StatsMCPServerCountKey), v) }

func AssistantID(v string) attribute.KeyValue { return AssistantIDKey.String(v) }
func SlogAssistantID(v string) slog.Attr      { return slog.String(string(AssistantIDKey), v) }

func AssistantRuntimeBackend(v string) attribute.KeyValue {
	return AssistantRuntimeBackendKey.String(v)
}

func SlogAssistantRuntimeBackend(v string) slog.Attr {
	return slog.String(string(AssistantRuntimeBackendKey), v)
}

func AssistantThreadID(v string) attribute.KeyValue { return AssistantThreadIDKey.String(v) }
func SlogAssistantThreadID(v string) slog.Attr      { return slog.String(string(AssistantThreadIDKey), v) }

func AssistantEventID(v string) attribute.KeyValue { return AssistantEventIDKey.String(v) }
func SlogAssistantEventID(v string) slog.Attr      { return slog.String(string(AssistantEventIDKey), v) }

func AssistantRuntimeID(v string) attribute.KeyValue { return AssistantRuntimeIDKey.String(v) }
func SlogAssistantRuntimeID(v string) slog.Attr      { return slog.String(string(AssistantRuntimeIDKey), v) }

func AssistantAttempt(v int) attribute.KeyValue { return AssistantAttemptKey.Int(v) }
func SlogAssistantAttempt(v int) slog.Attr      { return slog.Int(string(AssistantAttemptKey), v) }

func AssistantServerIP(v string) attribute.KeyValue { return AssistantServerIPKey.String(v) }
func SlogAssistantServerIP(v string) slog.Attr      { return slog.String(string(AssistantServerIPKey), v) }

func AssistantColdStart(v bool) attribute.KeyValue { return AssistantColdStartKey.Bool(v) }

func AssistantAppCreated(v bool) attribute.KeyValue { return AssistantAppCreatedKey.Bool(v) }

func AssistantSetupFailureClass(v string) attribute.KeyValue {
	return AssistantSetupFailureClassKey.String(v)
}

func AssistantTurnOutcome(v string) attribute.KeyValue { return AssistantTurnOutcomeKey.String(v) }

func AssistantImageRecycle(v bool) attribute.KeyValue { return AssistantImageRecycleKey.Bool(v) }

func AssistantImageDesired(v string) attribute.KeyValue { return AssistantImageDesiredKey.String(v) }
func SlogAssistantImageDesired(v string) slog.Attr {
	return slog.String(string(AssistantImageDesiredKey), v)
}

func AssistantImageActual(v string) attribute.KeyValue { return AssistantImageActualKey.String(v) }
func SlogAssistantImageActual(v string) slog.Attr {
	return slog.String(string(AssistantImageActualKey), v)
}

func ChatModel(v string) attribute.KeyValue { return ChatModelKey.String(v) }
func SlogChatModel(v string) slog.Attr      { return slog.String(string(ChatModelKey), v) }

func ChatToolCount(v int) attribute.KeyValue { return ChatToolCountKey.Int(v) }
func SlogChatToolCount(v int) slog.Attr      { return slog.Int(string(ChatToolCountKey), v) }

func ChatToolNames(v any) attribute.KeyValue { return ChatToolNamesKey.String(fmt.Sprintf("%v", v)) }
func SlogChatToolNames(v any) slog.Attr      { return slog.Any(string(ChatToolNamesKey), v) }

func GitHubUsername(v string) attribute.KeyValue { return GitHubUsernameKey.String(v) }
func SlogGitHubUsername(v string) slog.Attr      { return slog.String(string(GitHubUsernameKey), v) }

func AIIntegrationConfigID(v string) attribute.KeyValue { return AIIntegrationConfigIDKey.String(v) }
func SlogAIIntegrationConfigID(v string) slog.Attr {
	return slog.String(string(AIIntegrationConfigIDKey), v)
}

func AIIntegrationSyncSchedule(v string) attribute.KeyValue {
	return AIIntegrationSyncScheduleKey.String(v)
}

func SlogAIIntegrationSyncSchedule(v string) slog.Attr {
	return slog.String(string(AIIntegrationSyncScheduleKey), v)
}

func AIIntegrationPollProviderRejected(v bool) attribute.KeyValue {
	return AIIntegrationPollProviderRejectedKey.Bool(v)
}
func SlogAIIntegrationPollProviderRejected(v bool) slog.Attr {
	return slog.Bool(string(AIIntegrationPollProviderRejectedKey), v)
}

func AIIntegrationPollProviderUnavailable(v bool) attribute.KeyValue {
	return AIIntegrationPollProviderUnavailableKey.Bool(v)
}
func SlogAIIntegrationPollProviderUnavailable(v bool) slog.Attr {
	return slog.Bool(string(AIIntegrationPollProviderUnavailableKey), v)
}

func AIIntegrationReplacedConfigID(v string) attribute.KeyValue {
	return AIIntegrationReplacedConfigIDKey.String(v)
}
func SlogAIIntegrationReplacedConfigID(v string) slog.Attr {
	return slog.String(string(AIIntegrationReplacedConfigIDKey), v)
}

func AIIntegrationResumedSchedules(v int64) attribute.KeyValue {
	return AIIntegrationResumedSchedulesKey.Int64(v)
}
func SlogAIIntegrationResumedSchedules(v int64) slog.Attr {
	return slog.Int64(string(AIIntegrationResumedSchedulesKey), v)
}

func AIIntegrationUsagePollNextAfter(v time.Time) attribute.KeyValue {
	return AIIntegrationUsagePollNextAfterKey.String(v.Format(time.RFC3339))
}

func SlogAIIntegrationUsagePollNextAfter(v time.Time) slog.Attr {
	return slog.Time(string(AIIntegrationUsagePollNextAfterKey), v)
}

func ResilienceBreakerState(v string) attribute.KeyValue { return ResilienceBreakerStateKey.String(v) }
func SlogResilienceBreakerState(v string) slog.Attr {
	return slog.String(string(ResilienceBreakerStateKey), v)
}

func ResilienceBreakerPreviousState(v string) attribute.KeyValue {
	return ResilienceBreakerPreviousStateKey.String(v)
}

func SlogResilienceBreakerPreviousState(v string) slog.Attr {
	return slog.String(string(ResilienceBreakerPreviousStateKey), v)
}

func ResilienceBreakerTransitionCause(v string) attribute.KeyValue {
	return ResilienceBreakerTransitionCauseKey.String(v)
}

func SlogResilienceBreakerTransitionCause(v string) slog.Attr {
	return slog.String(string(ResilienceBreakerTransitionCauseKey), v)
}

func ResilienceNamespace(v string) attribute.KeyValue { return ResilienceNamespaceKey.String(v) }
func SlogResilienceNamespace(v string) slog.Attr {
	return slog.String(string(ResilienceNamespaceKey), v)
}

func ResiliencePartition(v string) attribute.KeyValue { return ResiliencePartitionKey.String(v) }
func SlogResiliencePartition(v string) slog.Attr {
	return slog.String(string(ResiliencePartitionKey), v)
}

func ResilienceSubset(v string) attribute.KeyValue { return ResilienceSubsetKey.String(v) }
func SlogResilienceSubset(v string) slog.Attr {
	return slog.String(string(ResilienceSubsetKey), v)
}

func SlogAuthorizationOrganizationID(v string) slog.Attr {
	return slog.String(string(AuthorizationOrganizationIDKey), v)
}

func SlogAuthorizationActorType(v string) slog.Attr {
	return slog.String(string(AuthorizationActorTypeKey), v)
}

func SlogAuthorizationActorID(v string) slog.Attr {
	return slog.String(string(AuthorizationActorIDKey), v)
}

func SlogAuthorizationAPIKeyID(v string) slog.Attr {
	return slog.String(string(AuthorizationAPIKeyIDKey), v)
}

func SlogAuthorizationAuthorizerUserID(v string) slog.Attr {
	return slog.String(string(AuthorizationAuthorizerUserIDKey), v)
}

func SlogAuthorizationOwnerUserID(v string) slog.Attr {
	return slog.String(string(AuthorizationOwnerUserIDKey), v)
}

func SlogAdminOIDCSubject(v string) slog.Attr { return slog.String(string(AdminOIDCSubjectKey), v) }
func SlogAuthSource(v string) slog.Attr       { return slog.String(string(AuthSourceKey), v) }

func SlogInferenceInputCount(v int) slog.Attr {
	return slog.Int(string(InferenceInputCountKey), v)
}

func SlogInferenceAcceptedMessages(v int) slog.Attr {
	return slog.Int(string(InferenceAcceptedMessagesKey), v)
}

func InferenceConversationOutcome(v string) attribute.KeyValue {
	return InferenceConversationOutcomeKey.String(v)
}

func SlogInferenceConversationOutcome(v string) slog.Attr {
	return slog.String(string(InferenceConversationOutcomeKey), v)
}

func InferenceApplication(v string) attribute.KeyValue { return InferenceApplicationKey.String(v) }
func SlogInferenceApplication(v string) slog.Attr {
	return slog.String(string(InferenceApplicationKey), v)
}

func InferenceHasSessionID(v bool) attribute.KeyValue { return InferenceHasSessionIDKey.Bool(v) }
func SlogInferenceHasSessionID(v bool) slog.Attr {
	return slog.Bool(string(InferenceHasSessionIDKey), v)
}

func SlogInferenceMessageCount(v int) slog.Attr {
	return slog.Int(string(InferenceMessageCountKey), v)
}

func TranscriptBackfillAfterMessageID(v string) attribute.KeyValue {
	return TranscriptBackfillAfterMessageIDKey.String(v)
}
func SlogTranscriptBackfillAfterMessageID(v string) slog.Attr {
	return slog.String(string(TranscriptBackfillAfterMessageIDKey), v)
}

func TranscriptBackfillUntilMessageID(v string) attribute.KeyValue {
	return TranscriptBackfillUntilMessageIDKey.String(v)
}
func SlogTranscriptBackfillUntilMessageID(v string) slog.Attr {
	return slog.String(string(TranscriptBackfillUntilMessageIDKey), v)
}

func TranscriptBackfillChunkLimit(v int32) attribute.KeyValue {
	return TranscriptBackfillChunkLimitKey.Int64(int64(v))
}
func SlogTranscriptBackfillChunkLimit(v int32) slog.Attr {
	return slog.Int64(string(TranscriptBackfillChunkLimitKey), int64(v))
}

func TranscriptBackfillMaxMessagesPerSecond(v int) attribute.KeyValue {
	return TranscriptBackfillMaxMessagesPerSecondKey.Int(v)
}
func SlogTranscriptBackfillMaxMessagesPerSecond(v int) slog.Attr {
	return slog.Int(string(TranscriptBackfillMaxMessagesPerSecondKey), v)
}

func TranscriptBackfillTotalMessages(v int64) attribute.KeyValue {
	return TranscriptBackfillTotalMessagesKey.Int64(v)
}
func SlogTranscriptBackfillTotalMessages(v int64) slog.Attr {
	return slog.Int64(string(TranscriptBackfillTotalMessagesKey), v)
}

func TranscriptBackfillPassedMessages(v int64) attribute.KeyValue {
	return TranscriptBackfillPassedMessagesKey.Int64(v)
}
func SlogTranscriptBackfillPassedMessages(v int64) slog.Attr {
	return slog.Int64(string(TranscriptBackfillPassedMessagesKey), v)
}

func TranscriptBackfillSealedMessages(v int64) attribute.KeyValue {
	return TranscriptBackfillSealedMessagesKey.Int64(v)
}
func SlogTranscriptBackfillSealedMessages(v int64) slog.Attr {
	return slog.Int64(string(TranscriptBackfillSealedMessagesKey), v)
}

func TranscriptBackfillUnsealableMessages(v int64) attribute.KeyValue {
	return TranscriptBackfillUnsealableMessagesKey.Int64(v)
}
func SlogTranscriptBackfillUnsealableMessages(v int64) slog.Attr {
	return slog.Int64(string(TranscriptBackfillUnsealableMessagesKey), v)
}

func TranscriptBackfillSkippedProjects(v int) attribute.KeyValue {
	return TranscriptBackfillSkippedProjectsKey.Int(v)
}
func SlogTranscriptBackfillSkippedProjects(v int) slog.Attr {
	return slog.Int(string(TranscriptBackfillSkippedProjectsKey), v)
}

func TranscriptBackfillSlices(v int) attribute.KeyValue {
	return TranscriptBackfillSlicesKey.Int(v)
}
func SlogTranscriptBackfillSlices(v int) slog.Attr {
	return slog.Int(string(TranscriptBackfillSlicesKey), v)
}

func SlogTranscriptBackfillDuration(v time.Duration) slog.Attr {
	return slog.Duration(string(TranscriptBackfillDurationKey), v)
}

func TranscriptShadowMessageCount(v int) attribute.KeyValue {
	return TranscriptShadowMessageCountKey.Int(v)
}

func TranscriptShadowPlaintextFallbackCount(v int) attribute.KeyValue {
	return TranscriptShadowPlaintextFallbackCountKey.Int(v)
}

func TranscriptShadowReader(v string) attribute.KeyValue {
	return TranscriptShadowReaderKey.String(v)
}
func SlogTranscriptShadowReader(v string) slog.Attr {
	return slog.String(string(TranscriptShadowReaderKey), v)
}
func SlogTranscriptShadowMismatch(v any) slog.Attr {
	return slog.Any(string(TranscriptShadowMismatchKey), v)
}

func SlogRegistryEntryID(v string) slog.Attr   { return slog.String(string(RegistryEntryIDKey), v) }
func SlogRegistryUpdatedAt(v string) slog.Attr { return slog.String(string(RegistryUpdatedAtKey), v) }
func SlogRegistryInvalidPaths(v []string) slog.Attr {
	return slog.Any(string(RegistryInvalidPathsKey), v)
}
func SlogRegistryEntryName(v string) slog.Attr { return slog.String(string(RegistryEntryNameKey), v) }
func SlogRegistrySeedOutcome(v string) slog.Attr {
	return slog.String(string(RegistrySeedOutcomeKey), v)
}
func SlogRegistrySeedDrift(v []string) slog.Attr {
	return slog.Any(string(RegistrySeedDriftKey), v)
}
func SlogRegistrySeedGeneration(v time.Time) slog.Attr {
	return slog.Time(string(RegistrySeedGenerationKey), v)
}
func SlogRegistrySeedAppliedGeneration(v time.Time) slog.Attr {
	return slog.Time(string(RegistrySeedAppliedGenerationKey), v)
}
func SlogAICatalogSeedVersion(v string) slog.Attr {
	return slog.String(string(AICatalogSeedVersionKey), v)
}
func SlogAICatalogProductsInserted(v int64) slog.Attr {
	return slog.Int64(string(AICatalogProductsInsertedKey), v)
}
func SlogAICatalogDocumentsInserted(v int64) slog.Attr {
	return slog.Int64(string(AICatalogDocumentsInsertedKey), v)
}
func SlogAICatalogDecisionsLinked(v int64) slog.Attr {
	return slog.Int64(string(AICatalogDecisionsLinkedKey), v)
}
func SlogAICatalogProducts(v int) slog.Attr {
	return slog.Int(string(AICatalogProductsKey), v)
}
func SlogAICatalogDocuments(v int) slog.Attr {
	return slog.Int(string(AICatalogDocumentsKey), v)
}
func SlogCIMDClientCandidateID(v string) slog.Attr {
	return slog.String(string(CIMDClientCandidateIDKey), v)
}
func SlogAIProductID(v string) slog.Attr {
	return slog.String(string(AIProductIDKey), v)
}
func SlogAIProductDocumentID(v string) slog.Attr {
	return slog.String(string(AIProductDocumentIDKey), v)
}
func SlogCIMDCandidateRowsScanned(v int64) slog.Attr {
	return slog.Int64(string(CIMDCandidateRowsScannedKey), v)
}
func SlogCIMDCandidateSightingsRecorded(v int64) slog.Attr {
	return slog.Int64(string(CIMDCandidateSightingsRecordedKey), v)
}
func SlogCIMDCandidateRowsSkipped(v int64) slog.Attr {
	return slog.Int64(string(CIMDCandidateRowsSkippedKey), v)
}
func SlogCIMDCandidateRowsHeld(v int64) slog.Attr {
	return slog.Int64(string(CIMDCandidateRowsHeldKey), v)
}

func APIKeyShape(v string) attribute.KeyValue { return APIKeyShapeKey.String(v) }

func EmailTemplate(v string) attribute.KeyValue          { return EmailTemplateKey.String(v) }
func SlogEmailTemplate(v string) slog.Attr               { return slog.String(string(EmailTemplateKey), v) }
func EmailOutcome(v string) attribute.KeyValue           { return EmailOutcomeKey.String(v) }
func SlogEmailOutcome(v string) slog.Attr                { return slog.String(string(EmailOutcomeKey), v) }
func EmailSuppressionReason(v string) attribute.KeyValue { return EmailSuppressionReasonKey.String(v) }
func SlogEmailSuppressionReason(v string) slog.Attr {
	return slog.String(string(EmailSuppressionReasonKey), v)
}

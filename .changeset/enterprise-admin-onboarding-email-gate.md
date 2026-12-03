---
"server": patch
---

Require a signed-in platform administrator session for `organizations.sendEnterpriseAdminOnboardingEmail`, refusing non-staff callers, API keys, and impersonated user sessions with 403 Forbidden. Bound each request to at most 25 validated, deduplicated recipient addresses and suppress duplicate deliveries and audience updates per organization and recipient for 24 hours.

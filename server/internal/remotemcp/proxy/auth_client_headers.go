package proxy

// IsCredentialHeader reports whether a server header carries outbound
// credential material: Authorization, a secret value, or a value forwarded
// from the caller's request. It classifies headers for redaction, secret
// policy and failure attribution; it never decides whether one is sent.
func IsCredentialHeader(name string, secret bool, fromRequest bool) bool {
	return secret || fromRequest || headerKey(name) == "authorization"
}

// MergeAuthClientHeaders orders a resolved auth client's headers against the
// server's. Under [HeaderPolicyRemote] the server's headers come first and the
// client's follow, so the client wins a shared name; the resolved bearer is
// still applied after both. A name the server requires stays required, so a
// client header without a value fails the request instead of being left out.
// Under [HeaderPolicyTunneled] the given headers route the request, so a client
// header never takes one of their names.
func MergeAuthClientHeaders(policy HeaderPolicy, headers []ConfiguredHeader, client []ConfiguredHeader) []ConfiguredHeader {
	merged := make([]ConfiguredHeader, 0, len(headers)+len(client))
	if policy == HeaderPolicyTunneled {
		taken := headerKeys(headers)
		for _, h := range client {
			if !taken[headerKey(h.Name)] {
				merged = append(merged, h)
			}
		}
		return append(merged, headers...)
	}
	owned := headerKeys(client)
	required := make(map[string]bool)
	for _, h := range headers {
		key := headerKey(h.Name)
		if !owned[key] {
			merged = append(merged, h)
			continue
		}
		required[key] = required[key] || h.IsRequired
	}
	for _, h := range client {
		h.IsRequired = h.IsRequired || required[headerKey(h.Name)]
		merged = append(merged, h)
	}
	return merged
}

func headerKeys(headers []ConfiguredHeader) map[string]bool {
	keys := make(map[string]bool, len(headers))
	for _, h := range headers {
		keys[headerKey(h.Name)] = true
	}
	return keys
}

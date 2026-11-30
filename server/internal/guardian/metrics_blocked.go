package guardian

import (
	"context"
	"log/slog"
	"net"

	"go.opentelemetry.io/otel/metric"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
)

const meterGuardianBlockedIP = "gram.guardian.blocked_ip"

// BlockedIPCIDRClass groups blocked IPs into a small fixed set of range classes
// so the gram.guardian.blocked_ip counter stays low-cardinality.
type BlockedIPCIDRClass string

const (
	// CIDRClassLinkLocalMetadata covers link-local ranges including cloud
	// instance metadata endpoints (169.254.0.0/16 and fe80::/10).
	CIDRClassLinkLocalMetadata BlockedIPCIDRClass = "link_local_metadata"

	// CIDRClassLoopback covers loopback addresses (127.0.0.0/8 and ::1/128).
	CIDRClassLoopback BlockedIPCIDRClass = "loopback"

	// CIDRClassPrivate covers RFC 1918 IPv4 private space and IPv6 unique local
	// addresses (fc00::/7).
	CIDRClassPrivate BlockedIPCIDRClass = "private"

	// CIDRClassOther covers every other blocked range, such as carrier-grade
	// NAT, multicast, documentation ranges, or caller-configured blocks.
	CIDRClassOther BlockedIPCIDRClass = "other"
)

// BlockedIPCheckSite records whether an IP was refused during dial-time
// enforcement or management-time host validation.
type BlockedIPCheckSite string

const (
	// CheckSiteDial is the runtime net.Dialer.ControlContext check.
	CheckSiteDial BlockedIPCheckSite = "dial"

	// CheckSiteValidate is a management-time Policy.ValidateHost check.
	CheckSiteValidate BlockedIPCheckSite = "validate"
)

type blockedIPMetrics struct {
	logger  *slog.Logger
	blocked metric.Int64Counter
}

func newBlockedIPMetrics(logger *slog.Logger, meterProvider metric.MeterProvider) *blockedIPMetrics {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	componentLogger := logger.With(attr.SlogComponent("guardian"))

	var counter metric.Int64Counter
	if meterProvider != nil {
		meter := meterProvider.Meter("github.com/speakeasy-api/gram/server/internal/guardian")
		var err error
		counter, err = meter.Int64Counter(
			meterGuardianBlockedIP,
			metric.WithDescription("Outbound connection or host validation attempts rejected by the egress IP blocklist."),
			metric.WithUnit("{attempt}"),
		)
		if err != nil {
			componentLogger.ErrorContext(context.Background(), "create blocked IP counter",
				attr.SlogMetricName(meterGuardianBlockedIP), attr.SlogError(err))
		}
	}

	return &blockedIPMetrics{
		logger:  componentLogger,
		blocked: counter,
	}
}

func (m *blockedIPMetrics) recordBlocked(ctx context.Context, ip net.IP, site BlockedIPCheckSite) {
	if m == nil {
		return
	}

	class := classifyBlockedIP(ip)

	if m.blocked != nil {
		m.blocked.Add(ctx, 1, metric.WithAttributes(
			attr.GuardianBlockedIPCIDRClass(string(class)),
			attr.GuardianBlockedIPSite(string(site)),
		))
	}

	logAttrs := []any{
		attr.SlogGuardianBlockedIPCIDRClass(string(class)),
		attr.SlogGuardianBlockedIPSite(string(site)),
		attr.SlogGuardianBlockedIP(ip.String()),
	}
	if authCtx, ok := contextvalues.GetAuthContext(ctx); ok && authCtx != nil {
		if authCtx.ActiveOrganizationID != "" {
			logAttrs = append(logAttrs, attr.SlogOrganizationID(authCtx.ActiveOrganizationID))
		}
		if authCtx.UserID != "" {
			logAttrs = append(logAttrs, attr.SlogUserID(authCtx.UserID))
		}
	}

	m.logger.WarnContext(ctx, "outbound IP blocked by egress policy", logAttrs...)
}

func classifyBlockedIP(ip net.IP) BlockedIPCIDRClass {
	switch {
	case ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast():
		return CIDRClassLinkLocalMetadata
	case ip.IsLoopback():
		return CIDRClassLoopback
	case ip.IsPrivate():
		return CIDRClassPrivate
	default:
		return CIDRClassOther
	}
}

package k8s

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/constants"
	networkingv1 "k8s.io/api/networking/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

// ingressProxyBodySize is the nginx proxy-body-size of every ingress this
// package provisions, in nginx's binary megabytes, so the edge refuses the
// same uploads the server's own request body limit does.
var ingressProxyBodySize = fmt.Sprintf("%dm", constants.MaxRequestBodyBytes/constants.MiB)

// allowlistAnnotationKey restricts an Ingress's inbound traffic to the listed
// source ranges.
const allowlistAnnotationKey = "nginx.ingress.kubernetes.io/whitelist-source-range"

type IngressProvisioner struct {
	clientset            kubernetes.Interface
	dynamicClient        dynamic.Interface
	namespace            string
	mcpBackendService    string
	serverBackendService string
	logger               *slog.Logger
}

func (p *IngressProvisioner) Kind() ProvisionerKind { return ProvisionerKindIngress }

func (p *IngressProvisioner) Apply(ctx context.Context, config RouteConfig) (SetupResult, error) {
	normalizedDomain, err := normalizeDomainForK8sName(config.Domain)
	if err != nil {
		return SetupResult{}, fmt.Errorf("normalize domain: %w", err)
	}
	owner := ResourceOwner{
		CustomDomainID: config.CustomDomainID,
		Domain:         normalizedDomain,
		predecessorIDs: config.PredecessorIDs,
	}

	k8sName, secretName, ingress, err := p.buildIngress(config, normalizedDomain)
	if err != nil {
		return SetupResult{}, fmt.Errorf("build ingress: %w", err)
	}

	// A stored Secret name must be the one derived for this binding, so Apply
	// never points cert-manager at a Secret that belongs to something else.
	if config.SecretName != "" {
		expectedSecretName, err := TLSSecretNameForBinding(normalizedDomain, config.ResourceName)
		if err != nil {
			return SetupResult{}, fmt.Errorf("derive tls secret name: %w", err)
		}
		if config.SecretName != expectedSecretName {
			p.logger.WarnContext(ctx, "refusing ingress apply due to unexpected TLS secret name",
				attr.SlogIngressName(k8sName),
				attr.SlogSecretName(config.SecretName),
				attr.SlogURLDomain(owner.Domain),
			)
			return SetupResult{}, fmt.Errorf("%w: tls secret %s is not the name derived for %q", ErrResourceOwnershipConflict, config.SecretName, owner.Domain)
		}
	}

	allowAdoptUnannotated := config.ResourceName != ""
	if err := p.verifyTLSSecretTarget(ctx, secretName, owner, allowAdoptUnannotated); err != nil {
		p.logger.WarnContext(ctx, "refusing ingress apply due to TLS secret ownership conflict",
			attr.SlogIngressName(k8sName),
			attr.SlogSecretName(secretName),
			attr.SlogURLDomain(owner.Domain),
			attr.SlogError(err),
		)
		return SetupResult{}, fmt.Errorf("verify tls secret %s ownership: %w", secretName, err)
	}
	if err := p.upsertIngress(ctx, ingress, owner, allowAdoptUnannotated, config); err != nil {
		return SetupResult{}, err
	}

	rootName, err := RootIngressName(k8sName)
	if err != nil {
		return SetupResult{}, fmt.Errorf("build root ingress name: %w", err)
	}
	wellKnownRootName, err := WellKnownRootIngressName(k8sName)
	if err != nil {
		return SetupResult{}, fmt.Errorf("build well-known root ingress name: %w", err)
	}
	if config.RootTarget == nil {
		if err := p.deleteAuxiliaryIngresses(ctx, []string{rootName, wellKnownRootName}, owner, allowAdoptUnannotated, config); err != nil {
			return SetupResult{}, err
		}
	} else {
		rootIngress := p.buildRootIngress(rootName, normalizedDomain, config.CustomDomainID, secretName, config.IPAllowlist, *config.RootTarget)
		if err := p.upsertAuxiliaryIngress(ctx, k8sName, rootIngress, owner, allowAdoptUnannotated, config); err != nil {
			return SetupResult{}, err
		}
		wellKnownRootIngress := p.buildWellKnownRootIngress(
			wellKnownRootName,
			normalizedDomain,
			config.CustomDomainID,
			secretName,
			config.IPAllowlist,
			"/.well-known/$1"+*config.RootTarget,
		)
		if err := p.upsertAuxiliaryIngress(ctx, k8sName, wellKnownRootIngress, owner, allowAdoptUnannotated, config); err != nil {
			return SetupResult{}, err
		}
	}

	// A binding at the hostname-derived name, stored or newly derived, also
	// owns the domain's legacy unhashed-name Ingresses. The legacy primary is
	// removed only once the binding's own certificate is issued, so HTTPS on
	// the hostname keeps a valid certificate during the cutover. Until then it
	// stays with the desired IP allowlist and the legacy auxiliary routes are
	// removed; a later reconcile removes it.
	if derivedName, err := SanitizeDomainForK8sName(normalizedDomain); err == nil && k8sName == derivedName {
		if err := verifyLiveOwnerForApply(ctx, k8sName, config); err != nil {
			return SetupResult{}, err
		}
		serving, err := p.certificateServing(ctx, secretName, normalizedDomain, k8sName)
		if err != nil {
			return SetupResult{}, err
		}
		if serving {
			err = p.removeLegacyResources(ctx, config.Domain, owner, k8sName)
		} else {
			err = p.stageLegacyResources(ctx, config.Domain, owner, k8sName, config.IPAllowlist)
		}
		if err != nil {
			return SetupResult{}, err
		}
	}

	return SetupResult{ResourceName: k8sName, SecretName: secretName}, nil
}

// upsertAuxiliaryIngress writes a root or well-known root ingress only after
// the primary ingress carries this claim's ownership and the system of record
// confirms the claim is the live verified owner, so a stale Apply that resumes
// after a replacement claim reconciled writes nothing.
func (p *IngressProvisioner) upsertAuxiliaryIngress(ctx context.Context, primaryName string, ingress *networkingv1.Ingress, owner ResourceOwner, allowAdoptUnannotated bool, config RouteConfig) error {
	if err := p.verifyPrimaryOwnershipForApply(ctx, primaryName, owner, allowAdoptUnannotated); err != nil {
		return err
	}
	return p.upsertIngress(ctx, ingress, owner, allowAdoptUnannotated, config)
}

// deleteAuxiliaryIngresses removes root and well-known root ingresses during
// Apply. Each delete follows a live owner check and the same ownership checks
// as Delete. Ownership conflicts, and ingresses that outlive an accepted
// delete, are reported after every name is attempted so the caller retries.
func (p *IngressProvisioner) deleteAuxiliaryIngresses(ctx context.Context, names []string, owner ResourceOwner, allowAdoptUnannotated bool, config RouteConfig) error {
	var removed []*networkingv1.Ingress
	var conflicts error
	for _, name := range names {
		if err := verifyLiveOwnerForApply(ctx, name, config); err != nil {
			return errors.Join(conflicts, err)
		}
		existing, err := p.deleteIngress(ctx, name, owner, allowAdoptUnannotated)
		if err != nil {
			if !errors.Is(err, ErrResourceOwnershipConflict) {
				return errors.Join(conflicts, err)
			}
			conflicts = errors.Join(conflicts, err)
		}
		if existing != nil {
			removed = append(removed, existing)
		}
	}
	var pending error
	for _, ingress := range removed {
		pending = errors.Join(pending, p.requireIngressGone(ctx, ingress))
	}
	return errors.Join(conflicts, pending)
}

// verifyLiveOwnerForApply re-checks in the system of record that the Apply's
// claim owns the hostname.
func verifyLiveOwnerForApply(ctx context.Context, name string, config RouteConfig) error {
	if config.VerifyOwner == nil {
		return nil
	}
	if err := config.VerifyOwner(ctx); err != nil {
		return fmt.Errorf("verify claim ownership before writing %s: %w", name, err)
	}
	return nil
}

func (p *IngressProvisioner) verifyPrimaryOwnershipForApply(ctx context.Context, primaryName string, owner ResourceOwner, allowAdoptUnannotated bool) error {
	primary, err := p.clientset.NetworkingV1().Ingresses(p.namespace).Get(ctx, primaryName, metav1.GetOptions{})
	if err != nil {
		if k8serrors.IsNotFound(err) {
			return fmt.Errorf("%w: %s", ErrPrimaryIngressMissing, primaryName)
		}
		return fmt.Errorf("get primary ingress %s: %w", primaryName, err)
	}
	// The primary was just written with this claim's ID, so only an exact ID
	// match (or an adoptable legacy primary) proves this Apply owns it.
	current := ResourceOwner{
		CustomDomainID: owner.CustomDomainID,
		Domain:         owner.Domain,
		predecessorIDs: nil,
	}
	if err := verifyIngressOwnership(primary, current, allowAdoptUnannotated); err != nil {
		return fmt.Errorf("verify primary ingress %s ownership: %w", primaryName, err)
	}
	return nil
}

// upsertIngress creates or updates one ingress. The live owner check runs
// after the existing object is read and its ownership verified, immediately
// before the write. Create fails when another writer created the object first,
// and Update carries the ResourceVersion that was read, so a write that lands
// between the check and this Apply's write makes this write fail instead of
// overwriting it.
func (p *IngressProvisioner) upsertIngress(ctx context.Context, ingress *networkingv1.Ingress, owner ResourceOwner, allowAdoptUnannotated bool, config RouteConfig) error {
	ingresses := p.clientset.NetworkingV1().Ingresses(p.namespace)
	existing, err := ingresses.Get(ctx, ingress.Name, metav1.GetOptions{})
	if err != nil {
		if !k8serrors.IsNotFound(err) {
			return fmt.Errorf("get ingress %s: %w", ingress.Name, err)
		}
		if err := verifyLiveOwnerForApply(ctx, ingress.Name, config); err != nil {
			return err
		}
		p.logger.InfoContext(ctx, "ingress not found, creating", attr.SlogIngressName(ingress.Name))
		if _, createErr := ingresses.Create(ctx, ingress, metav1.CreateOptions{}); createErr != nil {
			return fmt.Errorf("create ingress %s: %w", ingress.Name, createErr)
		}
		return nil
	}

	if err := verifyIngressOwnership(existing, owner, allowAdoptUnannotated); err != nil {
		p.logger.WarnContext(ctx, "refusing ingress update due to ownership conflict",
			attr.SlogIngressName(ingress.Name),
			attr.SlogURLDomain(owner.Domain),
			attr.SlogError(err),
		)
		return fmt.Errorf("verify ingress %s ownership: %w", ingress.Name, err)
	}

	// An update cannot cancel a deletion and would drop the finalizers that hold
	// the object, so the caller retries once it is gone.
	if existing.DeletionTimestamp != nil {
		return fmt.Errorf("ingress %s is terminating; cleanup is pending", ingress.Name)
	}

	if err := verifyLiveOwnerForApply(ctx, ingress.Name, config); err != nil {
		return err
	}

	p.logger.InfoContext(ctx, "ingress found, updating", attr.SlogIngressName(ingress.Name))
	ingress.ResourceVersion = existing.ResourceVersion
	if _, updateErr := ingresses.Update(ctx, ingress, metav1.UpdateOptions{}); updateErr != nil {
		return fmt.Errorf("update ingress %s: %w", ingress.Name, updateErr)
	}
	return nil
}

func (p *IngressProvisioner) Get(ctx context.Context, resourceName string) error {
	_, err := p.clientset.NetworkingV1().Ingresses(p.namespace).Get(ctx, resourceName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get ingress: %w", err)
	}
	return nil
}

// Delete removes a custom domain binding. A binding at the hostname-derived
// name also removes the domain's legacy unhashed-name Ingresses, which exist
// when the row never stored resource names. Both cleanups are attempted and
// their errors are combined, so a pending legacy cleanup does not keep the
// hashed binding in place.
func (p *IngressProvisioner) Delete(ctx context.Context, resourceName, secretName string, owner ResourceOwner) error {
	var legacyErr error
	if owner.CustomDomainID != uuid.Nil && resourceName != "" {
		if derivedName, err := SanitizeDomainForK8sName(owner.Domain); err == nil && resourceName == derivedName {
			normalizedOwner, err := normalizeResourceOwner(owner)
			if err != nil {
				return err
			}
			legacyErr = p.removeLegacyResources(ctx, owner.Domain, normalizedOwner, resourceName)
		}
	}
	return errors.Join(p.deleteBinding(ctx, resourceName, secretName, owner), legacyErr)
}

// DeleteUnrecordedBinding removes the hostname-derived primary, root and
// well-known root ingresses of a deleted custom domain row that stores no
// resource names, for example after an Apply that was interrupted before it
// stored them. Each ingress is removed only when it is managed by this
// provisioner, carries exactly owner's custom domain ID annotation, and names
// only owner's hostname. Ingresses without an ID annotation, or with another
// row's ID, stay in place. Deletes use UID and ResourceVersion preconditions.
func (p *IngressProvisioner) DeleteUnrecordedBinding(ctx context.Context, owner ResourceOwner) error {
	if owner.CustomDomainID == uuid.Nil {
		return nil
	}
	normalizedOwner, err := normalizeResourceOwner(ResourceOwner{
		CustomDomainID: owner.CustomDomainID,
		Domain:         owner.Domain,
		predecessorIDs: nil,
	})
	if err != nil {
		return err
	}
	primaryName, err := SanitizeDomainForK8sName(normalizedOwner.Domain)
	if err != nil {
		return fmt.Errorf("derive primary ingress name: %w", err)
	}
	rootName, err := RootIngressName(primaryName)
	if err != nil {
		return fmt.Errorf("build root ingress name: %w", err)
	}
	wellKnownRootName, err := WellKnownRootIngressName(primaryName)
	if err != nil {
		return fmt.Errorf("build well-known root ingress name: %w", err)
	}

	ingresses := p.clientset.NetworkingV1().Ingresses(p.namespace)
	var errs error
	var removed []*networkingv1.Ingress
	for _, name := range []string{wellKnownRootName, rootName, primaryName} {
		existing, err := ingresses.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if !k8serrors.IsNotFound(err) {
				errs = errors.Join(errs, fmt.Errorf("get ingress %s: %w", name, err))
			}
			continue
		}
		if strings.TrimSpace(existing.Annotations[customDomainIDAnnotationKey]) != normalizedOwner.CustomDomainID.String() {
			continue
		}
		if err := verifyIngressOwnership(existing, normalizedOwner, false); err != nil {
			p.logger.WarnContext(ctx, "keeping unrecorded ingress that does not match the deleted custom domain",
				attr.SlogIngressName(name),
				attr.SlogURLDomain(normalizedOwner.Domain),
				attr.SlogError(err),
			)
			continue
		}
		if err := p.removeVerifiedIngress(ctx, existing); err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		removed = append(removed, existing)
	}
	for _, ingress := range removed {
		errs = errors.Join(errs, p.requireIngressGone(ctx, ingress))
	}
	return errs
}

func (p *IngressProvisioner) deleteBinding(ctx context.Context, resourceName, secretName string, owner ResourceOwner) error {
	normalizedOwner, err := normalizeResourceOwner(owner)
	if err != nil {
		return err
	}
	if resourceName == "" {
		// A tombstone without a stored resource name has no routes to remove.
		return nil
	}

	rootName, err := RootIngressName(resourceName)
	if err != nil {
		return fmt.Errorf("build root ingress name: %w", err)
	}
	wellKnownRootName, err := WellKnownRootIngressName(resourceName)
	if err != nil {
		return fmt.Errorf("build well-known root ingress name: %w", err)
	}
	// Allow adopting pre-annotation ingresses on Delete only for pre-existing
	// unhashed stored names; derived hashed names always carry a row-ID
	// annotation when created by this provisioner.
	allowAdoptUnannotated := owner.CustomDomainID == uuid.Nil
	if !allowAdoptUnannotated {
		derivedName, deriveErr := SanitizeDomainForK8sName(normalizedOwner.Domain)
		allowAdoptUnannotated = deriveErr == nil && resourceName != derivedName
	}

	// A primary ingress owned by another claim (for example, a replacement
	// owner that adopted the hostname) means its auxiliary ingresses may be
	// mid-handoff too, so stop before removing anything.
	if _, err := p.getVerifiedIngressForDelete(ctx, resourceName, normalizedOwner, allowAdoptUnannotated); err != nil {
		return err
	}

	removed, cleanupErr := p.deleteOwnedIngresses(ctx, []string{wellKnownRootName, rootName}, normalizedOwner, allowAdoptUnannotated)
	if cleanupErr != nil && !errors.Is(cleanupErr, ErrResourceOwnershipConflict) {
		return cleanupErr
	}

	primaryIngress, primaryErr := p.getVerifiedIngressForDelete(ctx, resourceName, normalizedOwner, allowAdoptUnannotated)
	if primaryErr != nil {
		return errors.Join(cleanupErr, primaryErr)
	}
	if primaryIngress != nil {
		p.warnForeignSecretConsumers(ctx, primaryIngress, secretName, removed, normalizedOwner.Domain)
		if err := p.removeVerifiedIngress(ctx, primaryIngress); err != nil {
			return errors.Join(cleanupErr, err)
		}
		removed = append(removed, primaryIngress)
	}
	// Delete never touches Secrets. The primary Ingress owns its Certificate,
	// which owns the TLS Secret, so removing it starts garbage collection of
	// both. Log before any pending return, so a retry that finds the primary
	// gone does not hide that this attempt removed it. The caller clears the
	// stored names after Delete returns.
	if secretName != "" {
		message := "custom domain tls secret left to garbage collection"
		if primaryIngress == nil {
			message = "custom domain tls secret not touched; primary ingress already absent"
		}
		p.logger.InfoContext(ctx, message,
			attr.SlogSecretName(secretName),
			attr.SlogIngressName(resourceName),
			attr.SlogIngressPresent(primaryIngress != nil),
			attr.SlogURLDomain(normalizedOwner.Domain),
		)
	}
	// A finalizer can keep any of the three after the delete is accepted, and
	// each references the TLS Secret. Keep cleanup pending so the caller does
	// not clear the stored names.
	var pending error
	for _, ingress := range removed {
		pending = errors.Join(pending, p.requireIngressGone(ctx, ingress))
	}
	if pending != nil {
		return errors.Join(cleanupErr, pending)
	}
	return cleanupErr
}

// removeLegacyResources deletes the unhashed-name primary, root and
// well-known root Ingresses a custom domain used before resource names carried
// a hostname digest, once the domain's hashed-name binding is in place or
// being removed. An Ingress is removed only when it carries this row's custom
// domain ID annotation, or carries no ID annotation and has a rule whose host
// is exactly the domain. Objects that belong to another custom domain stay in
// place. Deletes use UID and ResourceVersion preconditions, and missing objects
// are skipped, so the cleanup is safe to retry.
func (p *IngressProvisioner) removeLegacyResources(ctx context.Context, domain string, owner ResourceOwner, boundName string) error {
	if owner.CustomDomainID == uuid.Nil {
		return nil
	}
	names, err := legacyIngressNames(domain, boundName)
	if err != nil || len(names) == 0 {
		return err
	}
	legacyName := names[len(names)-1]
	// Each route is independent: attempt every delete so a held Ingress does
	// not keep the others serving, and return the joined errors for retry.
	var errs error
	var removed []*networkingv1.Ingress
	for _, name := range names {
		ingress, err := p.removeLegacyIngress(ctx, name, owner, name == legacyName, removed)
		if ingress != nil {
			removed = append(removed, ingress)
		}
		errs = errors.Join(errs, err)
	}
	return errs
}

// certificateServing reports whether the cert-manager Certificate for
// secretName holds a current certificate for domain that survives legacy
// cleanup: Ready for its current generation, inside its validity window,
// covering the hostname, not terminating, and owned by no Ingress other than
// boundName. A Certificate owned by another Ingress, such as a legacy primary
// that references the same Secret, is removed with that Ingress.
func (p *IngressProvisioner) certificateServing(ctx context.Context, secretName, domain, boundName string) (bool, error) {
	if p.dynamicClient == nil {
		return false, fmt.Errorf("certificate client is unavailable")
	}
	certificate, err := p.dynamicClient.Resource(certificateGVR).Namespace(p.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if k8serrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("get certificate %s: %w", secretName, err)
	}
	if certificate.GetDeletionTimestamp() != nil {
		return false, nil
	}
	for _, ref := range certificate.GetOwnerReferences() {
		if ref.Kind == "Ingress" && ref.Name != boundName {
			return false, nil
		}
	}
	status, err := readCertificateStatus(certificate)
	if err != nil {
		return false, err
	}
	now := time.Now()
	return status.ready &&
		status.secretName == secretName &&
		status.notAfter != nil && now.Before(*status.notAfter) &&
		(status.notBefore == nil || !now.Before(*status.notBefore)) &&
		certificateCoversHost(status.dnsNames, domain), nil
}

// stageLegacyResources runs while the hashed binding's certificate is not yet
// issued. It removes the legacy root and well-known root Ingresses, whose
// routes the hashed binding now serves, and keeps the legacy primary, whose
// certificate the hostname still serves, with ipAllowlist applied. Both steps
// are attempted and their errors are combined.
func (p *IngressProvisioner) stageLegacyResources(ctx context.Context, domain string, owner ResourceOwner, boundName string, ipAllowlist []string) error {
	if owner.CustomDomainID == uuid.Nil {
		return nil
	}
	names, err := legacyIngressNames(domain, boundName)
	if err != nil || len(names) == 0 {
		return err
	}
	legacyName := names[len(names)-1]
	var errs error
	for _, name := range names[:len(names)-1] {
		_, err := p.removeLegacyIngress(ctx, name, owner, false, nil)
		errs = errors.Join(errs, err)
	}
	return errors.Join(errs, p.restrictLegacyPrimary(ctx, legacyName, owner, ipAllowlist))
}

// restrictLegacyPrimary sets the legacy primary Ingress's IP allowlist to
// ipAllowlist, so routes it still serves follow the domain's current
// restriction. An empty list removes the restriction. The update is
// conditional on the ResourceVersion that passed the ownership check.
func (p *IngressProvisioner) restrictLegacyPrimary(ctx context.Context, name string, owner ResourceOwner, ipAllowlist []string) error {
	existing, err := p.getLegacyIngressForCleanup(ctx, name, owner)
	if err != nil || existing == nil {
		return err
	}
	if existing.DeletionTimestamp != nil {
		return nil
	}
	current, restricted := existing.Annotations[allowlistAnnotationKey]
	desired := strings.Join(ipAllowlist, ",")
	if (len(ipAllowlist) == 0 && !restricted) || (len(ipAllowlist) > 0 && restricted && current == desired) {
		return nil
	}
	updated := existing.DeepCopy()
	if updated.Annotations == nil {
		updated.Annotations = map[string]string{}
	}
	if len(ipAllowlist) > 0 {
		updated.Annotations[allowlistAnnotationKey] = desired
	} else {
		delete(updated.Annotations, allowlistAnnotationKey)
	}
	if _, err := p.clientset.NetworkingV1().Ingresses(p.namespace).Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update legacy ingress %s allowlist: %w", name, err)
	}
	p.logger.InfoContext(ctx, "legacy custom domain ingress kept until the new certificate is issued",
		attr.SlogIngressName(name),
		attr.SlogURLDomain(owner.Domain),
	)
	return nil
}

// removeLegacyIngress deletes one legacy-named Ingress that belongs to owner.
// An Ingress that outlives its delete (for example, held by a finalizer)
// returns an error so the caller retries.
// For the legacy primary, other consumers of its TLS Secret, apart from the
// Ingresses in removed, are logged before it goes. It returns the Ingress it
// deleted, if any.
func (p *IngressProvisioner) removeLegacyIngress(ctx context.Context, name string, owner ResourceOwner, primary bool, removed []*networkingv1.Ingress) (*networkingv1.Ingress, error) {
	existing, err := p.getLegacyIngressForCleanup(ctx, name, owner)
	if err != nil || existing == nil {
		return nil, err
	}
	if primary {
		p.warnForeignSecretConsumers(ctx, existing, "", removed, owner.Domain)
	}
	if err := p.removeVerifiedIngress(ctx, existing); err != nil {
		return nil, err
	}
	if primary {
		// Like Delete, legacy cleanup never touches Secrets. Removing the
		// primary removes the ingress-shim Certificate it owns; a Secret owned by
		// that Certificate is then garbage-collected.
		for _, tls := range existing.Spec.TLS {
			if tls.SecretName == "" {
				continue
			}
			p.logger.InfoContext(ctx, "legacy custom domain ingress removed; its tls secret is not touched",
				attr.SlogSecretName(tls.SecretName),
				attr.SlogIngressName(existing.Name),
				attr.SlogURLDomain(owner.Domain),
			)
		}
	}
	return existing, p.requireIngressGone(ctx, existing)
}

// requireIngressGone returns an error while the deleted Ingress still exists
// with its original UID, for example held by a finalizer. A replacement object
// with another UID does not count.
func (p *IngressProvisioner) requireIngressGone(ctx context.Context, deleted *networkingv1.Ingress) error {
	remaining, err := p.clientset.NetworkingV1().Ingresses(p.namespace).Get(ctx, deleted.Name, metav1.GetOptions{})
	switch {
	case err == nil && remaining.UID == deleted.UID:
		return fmt.Errorf("ingress %s is terminating; cleanup is pending", deleted.Name)
	case err != nil && !k8serrors.IsNotFound(err):
		return fmt.Errorf("get ingress %s: %w", deleted.Name, err)
	}
	return nil
}

// getLegacyIngressForCleanup returns the legacy-named Ingress when it belongs
// to owner, or nil when it is missing or belongs to another custom domain.
func (p *IngressProvisioner) getLegacyIngressForCleanup(ctx context.Context, name string, owner ResourceOwner) (*networkingv1.Ingress, error) {
	existing, err := p.clientset.NetworkingV1().Ingresses(p.namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if k8serrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get legacy ingress %s: %w", name, err)
	}
	if ownershipErr := verifyLegacyIngressOwnership(existing, owner); ownershipErr != nil {
		p.logger.WarnContext(ctx, "keeping legacy ingress that does not belong to this custom domain",
			attr.SlogIngressName(name),
			attr.SlogURLDomain(owner.Domain),
			attr.SlogError(ownershipErr),
		)
		return nil, nil
	}
	return existing, nil
}

// verifyLegacyIngressOwnership accepts a legacy-named Ingress that carries
// owner's custom domain ID annotation, or carries no ID annotation and has a
// rule whose host is exactly owner's domain.
func verifyLegacyIngressOwnership(existing *networkingv1.Ingress, owner ResourceOwner) error {
	if err := verifyIngressOwnership(existing, owner, true); err != nil {
		return err
	}
	if strings.TrimSpace(existing.Annotations[customDomainIDAnnotationKey]) == "" && !ingressHasHostRule(existing, owner.Domain) {
		return fmt.Errorf("%w: legacy ingress %s has no custom domain id annotation and no rule for %q", ErrResourceOwnershipConflict, existing.Name, owner.Domain)
	}
	return nil
}

// legacyIngressNames returns the unhashed primary, root and well-known root
// Ingress names domain used before resource names carried a hostname digest,
// or nil when they cannot differ from boundName.
func legacyIngressNames(domain, boundName string) ([]string, error) {
	legacyName, _ := legacyResourceNamesForDomain(domain)
	if legacyName == "" || legacyName == boundName {
		return nil, nil
	}
	rootName, err := RootIngressName(legacyName)
	if err != nil {
		return nil, fmt.Errorf("build legacy root ingress name: %w", err)
	}
	wellKnownRootName, err := WellKnownRootIngressName(legacyName)
	if err != nil {
		return nil, fmt.Errorf("build legacy well-known root ingress name: %w", err)
	}
	return []string{wellKnownRootName, rootName, legacyName}, nil
}

// LegacyIngressNamesForDomain returns the legacy unhashed primary, root and
// well-known root Ingress names of domain that differ from its hostname-derived
// primary name.
func LegacyIngressNamesForDomain(domain string) ([]string, error) {
	derivedName, err := SanitizeDomainForK8sName(domain)
	if err != nil {
		return nil, err
	}
	return legacyIngressNames(domain, derivedName)
}

// FindLegacyResourceOwners returns the IDs of the bindings that still have a
// legacy unhashed-name Ingress which Apply would remove: the binding is at the
// hostname-derived name (stored or not yet stored), and the Ingress passes the
// same ownership check as the cleanup, including the binding's tombstoned
// predecessors for the hostname. Ingresses that are already terminating
// are skipped. It lists the managed Ingresses once and never writes.
func (p *IngressProvisioner) FindLegacyResourceOwners(ctx context.Context, bindings []LegacyBindingCandidate) ([]uuid.UUID, error) {
	if len(bindings) == 0 {
		return nil, nil
	}
	list, err := p.clientset.NetworkingV1().Ingresses(p.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: managedByLabelKey + "=" + managedByLabelValue,
	})
	if err != nil {
		return nil, fmt.Errorf("list managed ingresses: %w", err)
	}
	byName := make(map[string]*networkingv1.Ingress, len(list.Items))
	for i := range list.Items {
		byName[list.Items[i].Name] = &list.Items[i]
	}

	var owners []uuid.UUID
	for _, binding := range bindings {
		if binding.CustomDomainID == uuid.Nil {
			continue
		}
		normalizedDomain, err := normalizeDomainForK8sName(binding.Domain)
		if err != nil {
			continue
		}
		derivedName, err := SanitizeDomainForK8sName(normalizedDomain)
		if err != nil {
			continue
		}
		// A row bound to any other stored name (for example, its legacy name)
		// keeps that binding on Apply, so Apply removes nothing.
		if binding.ResourceName != "" && binding.ResourceName != derivedName {
			continue
		}
		names, err := legacyIngressNames(binding.Domain, derivedName)
		if err != nil {
			return nil, err
		}
		owner := ResourceOwner{CustomDomainID: binding.CustomDomainID, Domain: normalizedDomain, predecessorIDs: binding.PredecessorIDs}
		for _, name := range names {
			ingress, ok := byName[name]
			if !ok || ingress.DeletionTimestamp != nil {
				continue
			}
			if verifyLegacyIngressOwnership(ingress, owner) == nil {
				owners = append(owners, binding.CustomDomainID)
				break
			}
		}
	}
	return owners, nil
}

func ingressHasHostRule(ingress *networkingv1.Ingress, domain string) bool {
	for _, rule := range ingress.Spec.Rules {
		if normalizedHost, err := normalizeDomainForK8sName(rule.Host); err == nil && normalizedHost == domain {
			return true
		}
	}
	return false
}

// deleteOwnedIngresses preserves ownership conflicts while removing each
// independently owned route. Transient API failures stop cleanup immediately.
func (p *IngressProvisioner) deleteOwnedIngresses(ctx context.Context, names []string, owner ResourceOwner, allowAdoptUnannotated bool) ([]*networkingv1.Ingress, error) {
	var removed []*networkingv1.Ingress
	var conflicts error
	for _, name := range names {
		existing, err := p.deleteIngress(ctx, name, owner, allowAdoptUnannotated)
		if err != nil {
			if !errors.Is(err, ErrResourceOwnershipConflict) {
				return removed, err
			}
			conflicts = errors.Join(conflicts, err)
		}
		if existing != nil {
			removed = append(removed, existing)
		}
	}
	return removed, conflicts
}

// deleteIngress returns the Ingress it deleted, or nil when none was removed.
func (p *IngressProvisioner) deleteIngress(ctx context.Context, name string, owner ResourceOwner, allowAdoptUnannotated bool) (*networkingv1.Ingress, error) {
	existing, err := p.getVerifiedIngressForDelete(ctx, name, owner, allowAdoptUnannotated)
	if err != nil || existing == nil {
		return nil, err
	}
	if err := p.removeVerifiedIngress(ctx, existing); err != nil {
		return nil, err
	}
	return existing, nil
}

func (p *IngressProvisioner) getVerifiedIngressForDelete(ctx context.Context, name string, owner ResourceOwner, allowAdoptUnannotated bool) (*networkingv1.Ingress, error) {
	ingresses := p.clientset.NetworkingV1().Ingresses(p.namespace)
	existing, err := ingresses.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if k8serrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get ingress %s: %w", name, err)
	}

	if err := verifyIngressOwnership(existing, owner, allowAdoptUnannotated); err != nil {
		p.logger.WarnContext(ctx, "refusing ingress deletion due to ownership conflict",
			attr.SlogIngressName(name),
			attr.SlogURLDomain(owner.Domain),
			attr.SlogError(err),
		)
		return nil, fmt.Errorf("verify ingress %s ownership: %w", name, err)
	}
	return existing, nil
}

func (p *IngressProvisioner) removeVerifiedIngress(ctx context.Context, existing *networkingv1.Ingress) error {
	deleteOpts := deleteOptionsForObject(existing.ObjectMeta)
	err := p.clientset.NetworkingV1().Ingresses(p.namespace).Delete(ctx, existing.Name, deleteOpts)
	if err != nil && !k8serrors.IsNotFound(err) {
		return fmt.Errorf("delete ingress %s: %w", existing.Name, err)
	}
	if err == nil {
		p.logger.InfoContext(ctx, "ingress deleted", attr.SlogIngressName(existing.Name))
	}
	return nil
}

func (p *IngressProvisioner) verifyTLSSecretTarget(ctx context.Context, secretName string, owner ResourceOwner, allowAdoptUnannotated bool) error {
	if secretName == "" {
		return nil
	}

	// Check every Ingress in the namespace (managed and unmanaged) so Apply
	// cannot point cert-manager at a Secret already claimed by another route.
	ingresses, err := p.clientset.NetworkingV1().Ingresses(p.namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("list ingresses: %w", err)
	}
	for i := range ingresses.Items {
		ingress := &ingresses.Items[i]
		if !ingressReferencesSecret(ingress, secretName) {
			continue
		}
		if err := verifyIngressOwnership(ingress, owner, allowAdoptUnannotated); err != nil {
			return fmt.Errorf("%w: secret %s is referenced by ingress %s", ErrResourceOwnershipConflict, secretName, ingress.Name)
		}
	}

	return p.verifyCertificateClaims(ctx, secretName, owner)
}

// foreignSecretConsumerScanTimeout bounds each list of the warning scan before
// a primary Ingress is removed.
const foreignSecretConsumerScanTimeout = 5 * time.Second

// warnForeignSecretConsumers logs each Ingress, other than primary and the
// Ingresses in removed, that references a TLS Secret garbage collection will
// delete once primary goes: the Secrets in primary's TLS entries, the stored
// name, and those of Certificates primary owns. The delete goes ahead anyway.
func (p *IngressProvisioner) warnForeignSecretConsumers(parent context.Context, primary *networkingv1.Ingress, storedSecret string, removed []*networkingv1.Ingress, domain string) {
	// The scan is best effort. Each list gets its own short deadline, so a slow
	// Certificate list neither starves the Ingress list nor uses up the
	// caller's deadline for the delete that follows.
	ctx, cancel := context.WithTimeout(parent, foreignSecretConsumerScanTimeout)
	defer cancel()
	secrets := map[string]struct{}{}
	for _, tls := range primary.Spec.TLS {
		if tls.SecretName != "" {
			secrets[tls.SecretName] = struct{}{}
		}
	}
	if storedSecret != "" {
		secrets[storedSecret] = struct{}{}
	}
	if p.dynamicClient != nil {
		certificates, err := p.dynamicClient.Resource(certificateGVR).Namespace(p.namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			p.logger.WarnContext(ctx, "could not check certificates owned by the custom domain ingress",
				attr.SlogIngressName(primary.Name),
				attr.SlogURLDomain(domain),
				attr.SlogError(err),
			)
		} else {
			for _, certificate := range certificates.Items {
				if !slices.ContainsFunc(certificate.GetOwnerReferences(), func(ref metav1.OwnerReference) bool { return ref.UID == primary.UID }) {
					continue
				}
				if name, _, _ := unstructured.NestedString(certificate.Object, "spec", "secretName"); name != "" {
					secrets[name] = struct{}{}
				}
			}
		}
	}
	if len(secrets) == 0 {
		return
	}
	ingressCtx, cancelIngress := context.WithTimeout(parent, foreignSecretConsumerScanTimeout)
	defer cancelIngress()
	ingresses, err := p.clientset.NetworkingV1().Ingresses(p.namespace).List(ingressCtx, metav1.ListOptions{})
	if err != nil {
		p.logger.WarnContext(ctx, "could not check other ingresses for the custom domain tls secret",
			attr.SlogIngressName(primary.Name),
			attr.SlogURLDomain(domain),
			attr.SlogError(err),
		)
		return
	}
	for _, secretName := range slices.Sorted(maps.Keys(secrets)) {
		for i := range ingresses.Items {
			ingress := &ingresses.Items[i]
			if sameIngress(ingress, primary) || slices.ContainsFunc(removed, func(r *networkingv1.Ingress) bool { return sameIngress(ingress, r) }) || !ingressReferencesSecret(ingress, secretName) {
				continue
			}
			p.logger.WarnContext(ctx, "another ingress uses the custom domain tls secret that delete leaves to garbage collection",
				attr.SlogSecretName(secretName),
				attr.SlogIngressName(ingress.Name),
				attr.SlogURLDomain(domain),
			)
		}
	}
}

// sameIngress reports whether a and b are the same object: same name and UID,
// so a replacement created under the same name does not match.
func sameIngress(a, b *networkingv1.Ingress) bool {
	return a.Name == b.Name && a.UID == b.UID
}

// verifyCertificateClaims refuses a Secret name that a Certificate requests for
// another hostname or another custom domain, including pending issuances.
func (p *IngressProvisioner) verifyCertificateClaims(ctx context.Context, secretName string, owner ResourceOwner) error {
	if p.dynamicClient == nil {
		return fmt.Errorf("certificate client is unavailable")
	}
	certificates, err := p.dynamicClient.Resource(certificateGVR).Namespace(p.namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("list certificate claims: %w", err)
	}
	for _, certificate := range certificates.Items {
		claimedSecret, _, err := unstructured.NestedString(certificate.Object, "spec", "secretName")
		if err != nil {
			return fmt.Errorf("read certificate secret claim: %w", err)
		}
		if claimedSecret != secretName {
			continue
		}
		names, _, err := unstructured.NestedStringSlice(certificate.Object, "spec", "dnsNames")
		if err != nil {
			return fmt.Errorf("read certificate hostnames: %w", err)
		}
		commonName, _, err := unstructured.NestedString(certificate.Object, "spec", "commonName")
		if err != nil {
			return fmt.Errorf("read certificate common name: %w", err)
		}
		if commonName != "" {
			names = append(names, commonName)
		}
		if len(names) == 0 {
			return fmt.Errorf("%w: certificate %s has no hostname evidence for secret %s", ErrResourceOwnershipConflict, certificate.GetName(), secretName)
		}
		for _, name := range names {
			normalized, normalizeErr := normalizeDomainForK8sName(name)
			if normalizeErr != nil || normalized != owner.Domain {
				return fmt.Errorf("%w: secret %s is claimed by certificate %s for another hostname", ErrResourceOwnershipConflict, secretName, certificate.GetName())
			}
		}
		// A pending Certificate can claim the Secret before issuance creates it.
		if err := verifyResourceOwnerAnnotations(secretName, certificate.GetAnnotations(), owner); err != nil {
			return err
		}
	}

	return nil
}

func verifyResourceOwnerAnnotations(name string, annotations map[string]string, owner ResourceOwner) error {
	if existingID := strings.TrimSpace(annotations[customDomainIDAnnotationKey]); existingID != "" {
		if !owner.ownsID(existingID) {
			return fmt.Errorf("%w: secret %s has custom domain id %s", ErrResourceOwnershipConflict, name, existingID)
		}
	}
	if existingDomain := strings.TrimSpace(annotations[customDomainAnnotationKey]); existingDomain != "" {
		normalizedExisting, err := normalizeDomainForK8sName(existingDomain)
		if err != nil || normalizedExisting != owner.Domain {
			return fmt.Errorf("%w: secret %s has custom domain %q", ErrResourceOwnershipConflict, name, existingDomain)
		}
	}
	return nil
}

func ingressReferencesSecret(ingress *networkingv1.Ingress, secretName string) bool {
	for _, tls := range ingress.Spec.TLS {
		if tls.SecretName == secretName {
			return true
		}
	}
	return false
}

func normalizeResourceOwner(owner ResourceOwner) (ResourceOwner, error) {
	normalizedDomain, err := normalizeDomainForK8sName(owner.Domain)
	if err != nil {
		return ResourceOwner{}, fmt.Errorf("custom domain owner domain is required: %w", err)
	}
	return ResourceOwner{
		CustomDomainID: owner.CustomDomainID,
		Domain:         normalizedDomain,
		predecessorIDs: owner.predecessorIDs,
	}, nil
}

// ownsID reports whether a resource annotated with customDomainID belongs to
// this owner: the owner's own row, or a tombstoned predecessor row that an
// authoritative Apply may adopt.
func (o ResourceOwner) ownsID(customDomainID string) bool {
	if o.CustomDomainID != uuid.Nil && customDomainID == o.CustomDomainID.String() {
		return true
	}
	for _, predecessorID := range o.predecessorIDs {
		if predecessorID != uuid.Nil && customDomainID == predecessorID.String() {
			return true
		}
	}
	return false
}

func verifyIngressOwnership(existing *networkingv1.Ingress, owner ResourceOwner, allowAdoptUnannotated bool) error {
	if existing.Labels[managedByLabelKey] != managedByLabelValue {
		return fmt.Errorf("%w: ingress %s is not managed by custom domain provisioner", ErrResourceOwnershipConflict, existing.Name)
	}

	existingID := strings.TrimSpace(existing.Annotations[customDomainIDAnnotationKey])
	if existingID != "" {
		if !owner.ownsID(existingID) {
			return fmt.Errorf("%w: ingress %s belongs to custom domain id %s", ErrResourceOwnershipConflict, existing.Name, existingID)
		}
	} else if owner.CustomDomainID != uuid.Nil && !allowAdoptUnannotated {
		return fmt.Errorf("%w: ingress %s lacks custom domain id annotation and is not stored on this domain row", ErrResourceOwnershipConflict, existing.Name)
	}

	// Every present domain identity signal (annotation, label, rule hosts) must
	// agree with owner.Domain, and at least one signal must be present.
	matchedSignals := 0
	if annotatedDomain := strings.TrimSpace(existing.Annotations[customDomainAnnotationKey]); annotatedDomain != "" {
		normalizedAnnotated, err := normalizeDomainForK8sName(annotatedDomain)
		if err != nil || normalizedAnnotated != owner.Domain {
			return fmt.Errorf("%w: ingress %s annotation domain %q does not match %q", ErrResourceOwnershipConflict, existing.Name, annotatedDomain, owner.Domain)
		}
		matchedSignals++
	}
	if labeledDomain := strings.TrimSpace(existing.Labels[customDomainLabelKey]); labeledDomain != "" {
		normalizedLabeled, err := normalizeDomainForK8sName(labeledDomain)
		if err != nil || normalizedLabeled != owner.Domain {
			return fmt.Errorf("%w: ingress %s label domain %q does not match %q", ErrResourceOwnershipConflict, existing.Name, labeledDomain, owner.Domain)
		}
		matchedSignals++
	}
	for _, rule := range existing.Spec.Rules {
		if strings.TrimSpace(rule.Host) == "" {
			continue
		}
		normalizedHost, hostErr := normalizeDomainForK8sName(rule.Host)
		if hostErr != nil || normalizedHost != owner.Domain {
			return fmt.Errorf("%w: ingress %s rule host %q does not match %q", ErrResourceOwnershipConflict, existing.Name, rule.Host, owner.Domain)
		}
		matchedSignals++
	}
	if matchedSignals == 0 {
		return fmt.Errorf("%w: ingress %s has no verifiable custom domain identity", ErrResourceOwnershipConflict, existing.Name)
	}

	return nil
}

func deleteOptionsForObject(meta metav1.ObjectMeta) metav1.DeleteOptions {
	if meta.UID == "" && meta.ResourceVersion == "" {
		return metav1.DeleteOptions{}
	}
	preconditions := &metav1.Preconditions{}
	if meta.UID != "" {
		uid := meta.UID
		preconditions.UID = &uid
	}
	if meta.ResourceVersion != "" {
		rv := meta.ResourceVersion
		preconditions.ResourceVersion = &rv
	}
	return metav1.DeleteOptions{Preconditions: preconditions}
}

func ingressOwnershipLabels(domain, role string) map[string]string {
	labels := map[string]string{
		managedByLabelKey:   managedByLabelValue,
		customDomainRoleKey: role,
	}
	if len(domain) <= maxK8sDNSLabelLength {
		labels[customDomainLabelKey] = domain
	}
	return labels
}

func addOwnershipAnnotations(annotations map[string]string, domain string, customDomainID uuid.UUID) {
	annotations[customDomainAnnotationKey] = domain
	if customDomainID != uuid.Nil {
		annotations[customDomainIDAnnotationKey] = customDomainID.String()
	}
}

func (p *IngressProvisioner) buildIngress(config RouteConfig, normalizedDomain string) (string, string, *networkingv1.Ingress, error) {
	nginxIngressClassName := "nginx"
	pathTypePrefix := networkingv1.PathTypePrefix
	pathTypeExact := networkingv1.PathTypeExact
	pathTypeImplementationSpecific := networkingv1.PathTypeImplementationSpecific

	k8sName := config.ResourceName
	if k8sName == "" {
		var err error
		k8sName, err = SanitizeDomainForK8sName(normalizedDomain)
		if err != nil {
			return "", "", nil, err
		}
	}

	secretName := config.SecretName
	if secretName == "" {
		var err error
		secretName, err = TLSSecretNameForBinding(config.Domain, config.ResourceName)
		if err != nil {
			return "", "", nil, err
		}
	}

	annotations := map[string]string{
		"cert-manager.io/cluster-issuer": "gram-letsencrypt",
		// cert-manager below 1.18 keeps the same private key when it renews a
		// certificate. Always makes every renewal generate a new key. Update
		// replaces the whole object, so the annotation has to be set here: one
		// added by hand is removed at the next Apply.
		"cert-manager.io/private-key-rotation-policy": "Always",
		"nginx.ingress.kubernetes.io/proxy-body-size": ingressProxyBodySize,
		"nginx.ingress.kubernetes.io/use-regex":       "true",
	}
	addOwnershipAnnotations(annotations, normalizedDomain, config.CustomDomainID)
	// A non-empty allowlist restricts inbound traffic to the given IPv4 sources.
	// An empty list omits the annotation entirely, which removes any prior
	// restriction since Update replaces the whole object.
	if len(config.IPAllowlist) > 0 {
		annotations[allowlistAnnotationKey] = strings.Join(config.IPAllowlist, ",")
	}

	ingress := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:        k8sName,
			Namespace:   p.namespace,
			Annotations: annotations,
			Labels:      ingressOwnershipLabels(normalizedDomain, customDomainRoleMain),
		},
		Spec: networkingv1.IngressSpec{
			IngressClassName: &nginxIngressClassName,
			Rules: []networkingv1.IngressRule{
				{
					Host: normalizedDomain,
					IngressRuleValue: networkingv1.IngressRuleValue{
						HTTP: &networkingv1.HTTPIngressRuleValue{
							Paths: []networkingv1.HTTPIngressPath{
								{
									Path:     "/mcp",
									PathType: &pathTypePrefix,
									Backend: networkingv1.IngressBackend{
										Service: &networkingv1.IngressServiceBackend{
											Name: p.mcpBackendService,
											Port: networkingv1.ServiceBackendPort{Number: 80},
										},
									},
								},
								{
									Path:     "/oauth",
									PathType: &pathTypePrefix,
									Backend: networkingv1.IngressBackend{
										Service: &networkingv1.IngressServiceBackend{
											Name: p.mcpBackendService,
											Port: networkingv1.ServiceBackendPort{Number: 80},
										},
									},
								},
								{
									// Public skill share pages (/shared/skills/{token})
									// are served by the app on custom domains.
									Path:     "/shared/skills",
									PathType: &pathTypePrefix,
									Backend: networkingv1.IngressBackend{
										Service: &networkingv1.IngressServiceBackend{
											Name: p.serverBackendService,
											Port: networkingv1.ServiceBackendPort{Number: 80},
										},
									},
								},
								{
									Path:     "/.well-known/openai-apps-challenge",
									PathType: &pathTypeExact,
									Backend: networkingv1.IngressBackend{
										Service: &networkingv1.IngressServiceBackend{
											Name: p.mcpBackendService,
											Port: networkingv1.ServiceBackendPort{Number: 80},
										},
									},
								},
								{
									// NGINX ingress validator rejects .well-known paths with pathType Prefix.
									// Using regex with ImplementationSpecific bypasses this validation.
									Path:     `/\.well-known/oauth-authorization-server/mcp(/.*)?`,
									PathType: &pathTypeImplementationSpecific,
									Backend: networkingv1.IngressBackend{
										Service: &networkingv1.IngressServiceBackend{
											Name: p.mcpBackendService,
											Port: networkingv1.ServiceBackendPort{Number: 80},
										},
									},
								},
								{
									Path:     `/\.well-known/oauth-protected-resource/mcp(/.*)?`,
									PathType: &pathTypeImplementationSpecific,
									Backend: networkingv1.IngressBackend{
										Service: &networkingv1.IngressServiceBackend{
											Name: p.mcpBackendService,
											Port: networkingv1.ServiceBackendPort{Number: 80},
										},
									},
								},
							},
						},
					},
				},
			},
			TLS: []networkingv1.IngressTLS{
				{
					Hosts:      []string{normalizedDomain},
					SecretName: secretName,
				},
			},
		},
	}
	return k8sName, secretName, ingress, nil
}

func (p *IngressProvisioner) buildRootIngress(name, domain string, customDomainID uuid.UUID, secretName string, ipAllowlist []string, rootTarget string) *networkingv1.Ingress {
	nginxIngressClassName := "nginx"
	pathTypeImplementationSpecific := networkingv1.PathTypeImplementationSpecific
	annotations := map[string]string{
		"nginx.ingress.kubernetes.io/proxy-body-size": ingressProxyBodySize,
		"nginx.ingress.kubernetes.io/rewrite-target":  rootTarget,
		"nginx.ingress.kubernetes.io/use-regex":       "true",
	}
	addOwnershipAnnotations(annotations, domain, customDomainID)
	if len(ipAllowlist) > 0 {
		annotations[allowlistAnnotationKey] = strings.Join(ipAllowlist, ",")
	}

	return &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   p.namespace,
			Annotations: annotations,
			Labels:      ingressOwnershipLabels(domain, customDomainRoleRoot),
		},
		Spec: networkingv1.IngressSpec{
			IngressClassName: &nginxIngressClassName,
			Rules: []networkingv1.IngressRule{
				{
					Host: domain,
					IngressRuleValue: networkingv1.IngressRuleValue{
						HTTP: &networkingv1.HTTPIngressRuleValue{
							Paths: []networkingv1.HTTPIngressPath{
								{
									Path:     "/$",
									PathType: &pathTypeImplementationSpecific,
									Backend: networkingv1.IngressBackend{
										Service: &networkingv1.IngressServiceBackend{
											Name: p.mcpBackendService,
											Port: networkingv1.ServiceBackendPort{Number: 80},
										},
									},
								},
							},
						},
					},
				},
			},
			TLS: []networkingv1.IngressTLS{
				{
					Hosts:      []string{domain},
					SecretName: secretName,
				},
			},
		},
	}
}

func (p *IngressProvisioner) buildWellKnownRootIngress(name, domain string, customDomainID uuid.UUID, secretName string, ipAllowlist []string, rewriteTarget string) *networkingv1.Ingress {
	nginxIngressClassName := "nginx"
	pathTypeImplementationSpecific := networkingv1.PathTypeImplementationSpecific
	annotations := map[string]string{
		"nginx.ingress.kubernetes.io/proxy-body-size": ingressProxyBodySize,
		"nginx.ingress.kubernetes.io/rewrite-target":  rewriteTarget,
		"nginx.ingress.kubernetes.io/use-regex":       "true",
	}
	addOwnershipAnnotations(annotations, domain, customDomainID)
	if len(ipAllowlist) > 0 {
		annotations[allowlistAnnotationKey] = strings.Join(ipAllowlist, ",")
	}

	return &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   p.namespace,
			Annotations: annotations,
			Labels:      ingressOwnershipLabels(domain, customDomainRoleWellKnownRoot),
		},
		Spec: networkingv1.IngressSpec{
			IngressClassName: &nginxIngressClassName,
			Rules: []networkingv1.IngressRule{
				{
					Host: domain,
					IngressRuleValue: networkingv1.IngressRuleValue{
						HTTP: &networkingv1.HTTPIngressRuleValue{
							Paths: []networkingv1.HTTPIngressPath{
								{
									Path:     `/\.well-known/(oauth-protected-resource|oauth-authorization-server)$`,
									PathType: &pathTypeImplementationSpecific,
									Backend: networkingv1.IngressBackend{
										Service: &networkingv1.IngressServiceBackend{
											Name: p.mcpBackendService,
											Port: networkingv1.ServiceBackendPort{Number: 80},
										},
									},
								},
							},
						},
					},
				},
			},
			TLS: []networkingv1.IngressTLS{
				{
					Hosts:      []string{domain},
					SecretName: secretName,
				},
			},
		},
	}
}

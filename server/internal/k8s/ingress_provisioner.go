package k8s

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/constants"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

// ingressProxyBodySize is the nginx proxy-body-size of every ingress this
// package provisions, in nginx's binary megabytes, so the edge refuses the
// same uploads the server's own request body limit does.
var ingressProxyBodySize = fmt.Sprintf("%dm", constants.MaxRequestBodyBytes/constants.MiB)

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
	}

	k8sName, secretName, ingress, err := p.buildIngress(config, normalizedDomain)
	if err != nil {
		return SetupResult{}, fmt.Errorf("build ingress: %w", err)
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
	if err := p.upsertIngress(ctx, ingress, owner, allowAdoptUnannotated); err != nil {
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
		if err := p.deleteOwnedIngresses(ctx, []string{rootName, wellKnownRootName}, owner, allowAdoptUnannotated); err != nil {
			return SetupResult{}, err
		}
	} else {
		rootIngress := p.buildRootIngress(rootName, normalizedDomain, config.CustomDomainID, secretName, config.IPAllowlist, *config.RootTarget)
		if err := p.upsertIngress(ctx, rootIngress, owner, allowAdoptUnannotated); err != nil {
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
		if err := p.upsertIngress(ctx, wellKnownRootIngress, owner, allowAdoptUnannotated); err != nil {
			return SetupResult{}, err
		}
	}

	// A binding at the hostname-derived name, stored or newly derived, also
	// owns the domain's legacy unhashed-name Ingresses.
	if derivedName, err := SanitizeDomainForK8sName(normalizedDomain); err == nil && k8sName == derivedName {
		if err := p.removeLegacyResources(ctx, config.Domain, owner, k8sName); err != nil {
			return SetupResult{}, err
		}
	}

	return SetupResult{ResourceName: k8sName, SecretName: secretName}, nil
}

func (p *IngressProvisioner) upsertIngress(ctx context.Context, ingress *networkingv1.Ingress, owner ResourceOwner, allowAdoptUnannotated bool) error {
	ingresses := p.clientset.NetworkingV1().Ingresses(p.namespace)
	existing, err := ingresses.Get(ctx, ingress.Name, metav1.GetOptions{})
	if err != nil {
		if !k8serrors.IsNotFound(err) {
			return fmt.Errorf("get ingress %s: %w", ingress.Name, err)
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

func (p *IngressProvisioner) deleteBinding(ctx context.Context, resourceName, secretName string, owner ResourceOwner) error {
	normalizedOwner, err := normalizeResourceOwner(owner)
	if err != nil {
		return err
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

	cleanupErr := p.deleteOwnedIngresses(ctx, []string{wellKnownRootName, rootName}, normalizedOwner, allowAdoptUnannotated)
	if cleanupErr != nil && !errors.Is(cleanupErr, ErrResourceOwnershipConflict) {
		return cleanupErr
	}

	primaryIngress, primaryErr := p.getVerifiedIngressForDelete(ctx, resourceName, normalizedOwner, allowAdoptUnannotated)
	if primaryErr != nil {
		return errors.Join(cleanupErr, primaryErr)
	}
	primaryReferencedSecret := primaryIngress != nil && secretName != "" && ingressReferencesSecret(primaryIngress, secretName)

	// Verify the Secret and persist its provenance before removing the primary
	// Ingress so a transient Secret deletion error can safely retry after the
	// primary Ingress is gone. A confirmed ownership conflict and an RBAC
	// refusal are both permanent, so a retry cannot clear them: the
	// independently verified primary Ingress is still removed, which stops the
	// deleted domain from routing, and the Secret is left untouched.
	var permanentSecretErr error
	var verifiedSecret *secretProvenance
	if secretName != "" && primaryReferencedSecret {
		verifiedSecret, permanentSecretErr = p.stampVerifiedSecretOwnership(ctx, secretName, normalizedOwner, primaryIngress)
		if permanentSecretErr != nil && !errors.Is(permanentSecretErr, ErrResourceOwnershipConflict) && !k8serrors.IsForbidden(permanentSecretErr) {
			return errors.Join(cleanupErr, permanentSecretErr)
		}
	}

	if primaryIngress != nil {
		if err := p.removeVerifiedIngress(ctx, primaryIngress); err != nil {
			return err
		}
	}
	if permanentSecretErr != nil {
		return errors.Join(cleanupErr, permanentSecretErr)
	}

	if secretName == "" {
		return cleanupErr
	}
	return errors.Join(cleanupErr, p.deleteSecret(ctx, secretName, normalizedOwner, verifiedSecret))
}

// secretProvenance is the ownership evidence Delete gathers for the TLS Secret
// while the verified primary Ingress still exists. Delete carries it in memory
// so that removing the Secret in the same call does not depend on the
// provenance annotations having been written to the Secret.
type secretProvenance struct {
	// secretUID is the UID of the Secret that passed verification. A Secret
	// with another UID was created afterwards and is not covered.
	secretUID types.UID

	// ingressUID is the UID of the verified primary Ingress that referenced the
	// Secret. A Certificate controlled by that Ingress belongs to this domain.
	ingressUID types.UID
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
	legacyName, _ := legacyResourceNamesForDomain(domain)
	if legacyName == "" || legacyName == boundName {
		return nil
	}
	rootName, err := RootIngressName(legacyName)
	if err != nil {
		return fmt.Errorf("build legacy root ingress name: %w", err)
	}
	wellKnownRootName, err := WellKnownRootIngressName(legacyName)
	if err != nil {
		return fmt.Errorf("build legacy well-known root ingress name: %w", err)
	}
	// Each route is independent: attempt every delete so a held Ingress does
	// not keep the others serving, and return the joined errors for retry.
	var errs error
	for _, name := range []string{wellKnownRootName, rootName, legacyName} {
		errs = errors.Join(errs, p.removeLegacyIngress(ctx, name, owner))
	}
	return errs
}

// removeLegacyIngress deletes one legacy-named Ingress that belongs to owner.
// An Ingress that outlives its delete (for example, held by a finalizer)
// returns an error so the caller retries.
func (p *IngressProvisioner) removeLegacyIngress(ctx context.Context, name string, owner ResourceOwner) error {
	existing, err := p.getLegacyIngressForCleanup(ctx, name, owner)
	if err != nil || existing == nil {
		return err
	}
	if err := p.removeVerifiedIngress(ctx, existing); err != nil {
		return err
	}
	remaining, err := p.clientset.NetworkingV1().Ingresses(p.namespace).Get(ctx, name, metav1.GetOptions{})
	switch {
	case err == nil && remaining.UID == existing.UID:
		return fmt.Errorf("legacy ingress %s is terminating; cleanup is pending", name)
	case err != nil && !k8serrors.IsNotFound(err):
		return fmt.Errorf("get legacy ingress %s: %w", name, err)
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
	ownershipErr := verifyIngressOwnership(existing, owner, true)
	if ownershipErr == nil && strings.TrimSpace(existing.Annotations[customDomainIDAnnotationKey]) == "" && !ingressHasHostRule(existing, owner.Domain) {
		ownershipErr = fmt.Errorf("%w: legacy ingress %s has no custom domain id annotation and no rule for %q", ErrResourceOwnershipConflict, name, owner.Domain)
	}
	if ownershipErr != nil {
		p.logger.WarnContext(ctx, "keeping legacy ingress that does not belong to this custom domain",
			attr.SlogIngressName(name),
			attr.SlogURLDomain(owner.Domain),
			attr.SlogError(ownershipErr),
		)
		return nil, nil
	}
	return existing, nil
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
func (p *IngressProvisioner) deleteOwnedIngresses(ctx context.Context, names []string, owner ResourceOwner, allowAdoptUnannotated bool) error {
	var conflicts error
	for _, name := range names {
		if err := p.deleteIngress(ctx, name, owner, allowAdoptUnannotated); err != nil {
			if !errors.Is(err, ErrResourceOwnershipConflict) {
				return err
			}
			conflicts = errors.Join(conflicts, err)
		}
	}
	return conflicts
}

func (p *IngressProvisioner) deleteIngress(ctx context.Context, name string, owner ResourceOwner, allowAdoptUnannotated bool) error {
	existing, err := p.getVerifiedIngressForDelete(ctx, name, owner, allowAdoptUnannotated)
	if err != nil || existing == nil {
		return err
	}
	return p.removeVerifiedIngress(ctx, existing)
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

// stampVerifiedSecretOwnership verifies that the TLS Secret belongs to owner
// while primaryIngress still exists, then writes that provenance to the Secret
// so a later retry can verify it without the Ingress. It returns nil provenance
// when the Secret does not exist.
func (p *IngressProvisioner) stampVerifiedSecretOwnership(ctx context.Context, secretName string, owner ResourceOwner, primaryIngress *networkingv1.Ingress) (*secretProvenance, error) {
	secrets := p.clientset.CoreV1().Secrets(p.namespace)
	existing, err := secrets.Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if k8serrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get secret %s: %w", secretName, err)
	}

	if err := p.verifySecretOwnership(ctx, existing, owner, primaryIngress, nil); err != nil {
		p.logger.WarnContext(ctx, "refusing secret deletion due to ownership conflict",
			attr.SlogSecretName(secretName),
			attr.SlogURLDomain(owner.Domain),
			attr.SlogError(err),
		)
		return nil, fmt.Errorf("verify secret %s ownership: %w", secretName, err)
	}
	verified := &secretProvenance{secretUID: existing.UID, ingressUID: primaryIngress.UID}

	needsDomain := strings.TrimSpace(existing.Annotations[customDomainAnnotationKey]) == ""
	needsID := owner.CustomDomainID != uuid.Nil && strings.TrimSpace(existing.Annotations[customDomainIDAnnotationKey]) == ""
	needsIngressUID := primaryIngress.UID != "" && existing.Annotations[customDomainIngressUIDAnnotationKey] == ""
	if !needsDomain && !needsID && !needsIngressUID {
		return verified, nil
	}

	updated := existing.DeepCopy()
	if updated.Annotations == nil {
		updated.Annotations = map[string]string{}
	}
	addOwnershipAnnotations(updated.Annotations, owner.Domain, owner.CustomDomainID)
	if needsIngressUID {
		updated.Annotations[customDomainIngressUIDAnnotationKey] = string(primaryIngress.UID)
	}
	if _, err := secrets.Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
		// The Secret is already verified; only recording that on the Secret was
		// refused. The API server gives the same answer on every attempt when
		// the role cannot update Secrets (Forbidden) and when validation or an
		// admission policy rejects the stamped Secret (Invalid), so failing
		// here would keep the deleted domain routing. Cleanup in this call uses
		// the in-memory provenance; a retry after a failed Secret deletion has
		// to verify the Secret from its own contents.
		if !k8serrors.IsForbidden(err) && !k8serrors.IsInvalid(err) {
			return nil, fmt.Errorf("stamp secret %s ownership: %w", secretName, err)
		}
		p.logger.WarnContext(ctx, "secret ownership stamp refused; continuing with ownership verified in this call",
			attr.SlogSecretName(secretName),
			attr.SlogURLDomain(owner.Domain),
			attr.SlogError(err),
		)
	}
	return verified, nil
}

// deleteSecret removes the TLS Secret after re-verifying its ownership.
// verified is the provenance gathered earlier in the same Delete call, or nil
// when the primary Ingress was already gone and the Secret has to prove
// ownership on its own.
func (p *IngressProvisioner) deleteSecret(ctx context.Context, secretName string, owner ResourceOwner, verified *secretProvenance) error {
	secrets := p.clientset.CoreV1().Secrets(p.namespace)
	existing, err := secrets.Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if k8serrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("get secret %s: %w", secretName, err)
	}

	if verified != nil && existing.UID != verified.secretUID {
		return fmt.Errorf("%w: secret %s was replaced during cleanup", ErrResourceOwnershipConflict, secretName)
	}

	if err := p.verifySecretOwnership(ctx, existing, owner, nil, verified); err != nil {
		p.logger.WarnContext(ctx, "refusing secret deletion due to ownership conflict",
			attr.SlogSecretName(secretName),
			attr.SlogURLDomain(owner.Domain),
			attr.SlogError(err),
		)
		return fmt.Errorf("verify secret %s ownership: %w", secretName, err)
	}

	deleteOpts := deleteOptionsForObject(existing.ObjectMeta)
	err = secrets.Delete(ctx, secretName, deleteOpts)
	if err != nil && !k8serrors.IsNotFound(err) {
		return fmt.Errorf("delete secret %s: %w", secretName, err)
	}
	if err == nil {
		p.logger.InfoContext(ctx, "secret deleted", attr.SlogSecretName(secretName))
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

	if err := p.verifyCertificateClaims(ctx, secretName, owner, "", false); err != nil {
		return err
	}

	secret, err := p.clientset.CoreV1().Secrets(p.namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if k8serrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("get secret %s: %w", secretName, err)
	}
	return verifySecretMetadataAndCertificate(secret, owner)
}

// verifyCertificateClaims checks pending issuances as well as existing TLS data.
// Cleanup additionally requires row identity or a verified ingress-shim owner.
func (p *IngressProvisioner) verifyCertificateClaims(ctx context.Context, secretName string, owner ResourceOwner, ingressUID types.UID, requireOwned bool) error {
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
		// Apply the same explicit ownership annotation checks as existing Secrets.
		if err := verifyResourceOwnerAnnotations(secretName, certificate.GetAnnotations(), owner); err != nil {
			return err
		}
		if requireOwned {
			owned := owner.CustomDomainID != uuid.Nil && certificate.GetAnnotations()[customDomainIDAnnotationKey] == owner.CustomDomainID.String()
			for _, reference := range certificate.GetOwnerReferences() {
				if reference.Kind != "Ingress" || reference.APIVersion != networkingv1.SchemeGroupVersion.String() {
					continue
				}
				if ingressUID == "" || reference.UID != ingressUID {
					return fmt.Errorf("%w: certificate %s is controlled by another ingress", ErrResourceOwnershipConflict, certificate.GetName())
				}
				owned = true
			}
			if !owned {
				return fmt.Errorf("%w: certificate %s has no verified cleanup owner", ErrResourceOwnershipConflict, certificate.GetName())
			}
		}
	}

	return nil
}

// verifySecretOwnership checks that the TLS Secret belongs to owner and that
// nothing else still uses it. primaryIngress is the live verified primary
// Ingress, when it still exists. verified is the provenance of this same Secret
// from earlier in the same Delete call, when the primary Ingress is already
// removed. Either one is positive evidence and names the Ingress whose
// Certificate may claim the Secret.
func (p *IngressProvisioner) verifySecretOwnership(ctx context.Context, secret *corev1.Secret, owner ResourceOwner, primaryIngress *networkingv1.Ingress, verified *secretProvenance) error {
	hasPositiveEvidence := primaryIngress != nil || verified != nil
	var ingressUID types.UID
	switch {
	case primaryIngress != nil:
		ingressUID = primaryIngress.UID
	case verified != nil:
		ingressUID = verified.ingressUID
	}

	if existingID := strings.TrimSpace(secret.Annotations[customDomainIDAnnotationKey]); existingID != "" {
		if owner.CustomDomainID == uuid.Nil || existingID != owner.CustomDomainID.String() {
			return fmt.Errorf("%w: secret %s has custom domain id %s", ErrResourceOwnershipConflict, secret.Name, existingID)
		}
		hasPositiveEvidence = true
	}
	if existingDomain := strings.TrimSpace(secret.Annotations[customDomainAnnotationKey]); existingDomain != "" {
		normalizedExisting, err := normalizeDomainForK8sName(existingDomain)
		if err != nil || normalizedExisting != owner.Domain {
			return fmt.Errorf("%w: secret %s has custom domain %q", ErrResourceOwnershipConflict, secret.Name, existingDomain)
		}
		hasPositiveEvidence = true
	}

	// Persisted ingress provenance is trusted only on a Secret bound to this row.
	if owner.CustomDomainID != uuid.Nil && secret.Annotations[customDomainIDAnnotationKey] == owner.CustomDomainID.String() {
		storedUID := types.UID(secret.Annotations[customDomainIngressUIDAnnotationKey])
		if storedUID != "" {
			if ingressUID != "" && ingressUID != storedUID {
				return fmt.Errorf("%w: secret %s records another ingress owner", ErrResourceOwnershipConflict, secret.Name)
			}
			ingressUID = storedUID
		}
	}
	if err := p.verifyCertificateClaims(ctx, secret.Name, owner, ingressUID, true); err != nil {
		return err
	}

	// List all Ingresses in the namespace (both managed and unmanaged) so a
	// Secret still serving another Ingress is never deleted.
	ingresses, err := p.clientset.NetworkingV1().Ingresses(p.namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("list ingresses: %w", err)
	}
	for i := range ingresses.Items {
		ingress := &ingresses.Items[i]
		if primaryIngress != nil && ingress.Name == primaryIngress.Name && ingress.UID == primaryIngress.UID && ingress.ResourceVersion == primaryIngress.ResourceVersion {
			continue
		}
		if !ingressReferencesSecret(ingress, secret.Name) {
			continue
		}
		return fmt.Errorf("%w: secret %s is still referenced by ingress %s", ErrResourceOwnershipConflict, secret.Name, ingress.Name)
	}

	if len(secret.Data[corev1.TLSCertKey]) > 0 {
		certificate, parseErr := parseTLSCertificate(secret)
		if parseErr != nil {
			if !hasPositiveEvidence {
				return fmt.Errorf("%w: secret %s certificate could not be verified for %q", ErrResourceOwnershipConflict, secret.Name, owner.Domain)
			}
		} else {
			if verifyErr := certificate.VerifyHostname(owner.Domain); verifyErr != nil {
				return fmt.Errorf("%w: secret %s certificate does not match %q", ErrResourceOwnershipConflict, secret.Name, owner.Domain)
			}
			hasPositiveEvidence = true
		}
	}

	if !hasPositiveEvidence {
		return fmt.Errorf("%w: secret %s has no verifiable ownership for %q", ErrResourceOwnershipConflict, secret.Name, owner.Domain)
	}

	return nil
}

func verifySecretMetadataAndCertificate(secret *corev1.Secret, owner ResourceOwner) error {
	if err := verifyResourceOwnerAnnotations(secret.Name, secret.Annotations, owner); err != nil {
		return err
	}

	if len(secret.Data[corev1.TLSCertKey]) > 0 {
		certificate, parseErr := parseTLSCertificate(secret)
		if parseErr == nil {
			if verifyErr := certificate.VerifyHostname(owner.Domain); verifyErr != nil {
				return fmt.Errorf("%w: secret %s certificate does not match %q", ErrResourceOwnershipConflict, secret.Name, owner.Domain)
			}
		}
	}
	return nil
}

func verifyResourceOwnerAnnotations(name string, annotations map[string]string, owner ResourceOwner) error {
	if existingID := strings.TrimSpace(annotations[customDomainIDAnnotationKey]); existingID != "" {
		if owner.CustomDomainID == uuid.Nil || existingID != owner.CustomDomainID.String() {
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
	}, nil
}

func verifyIngressOwnership(existing *networkingv1.Ingress, owner ResourceOwner, allowAdoptUnannotated bool) error {
	if existing.Labels[managedByLabelKey] != managedByLabelValue {
		return fmt.Errorf("%w: ingress %s is not managed by custom domain provisioner", ErrResourceOwnershipConflict, existing.Name)
	}

	existingID := strings.TrimSpace(existing.Annotations[customDomainIDAnnotationKey])
	if existingID != "" {
		if owner.CustomDomainID == uuid.Nil || existingID != owner.CustomDomainID.String() {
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
		annotations["nginx.ingress.kubernetes.io/whitelist-source-range"] = strings.Join(config.IPAllowlist, ",")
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
		annotations["nginx.ingress.kubernetes.io/whitelist-source-range"] = strings.Join(ipAllowlist, ",")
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
		annotations["nginx.ingress.kubernetes.io/whitelist-source-range"] = strings.Join(ipAllowlist, ",")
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

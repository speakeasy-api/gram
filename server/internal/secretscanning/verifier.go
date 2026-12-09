package secretscanning

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"time"

	redisCache "github.com/go-redis/cache/v9"

	"go.opentelemetry.io/otel/metric"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/cache"
)

var (
	// ErrInvalidSignature means the signature is missing, malformed or wrong.
	ErrInvalidSignature = errors.New("secret scanning: invalid signature")
	// ErrUnknownPublicKey means a key set fetched just now has no key with the
	// given identifier.
	ErrUnknownPublicKey = errors.New("secret scanning: unknown public key identifier")
	// ErrPublicKeysUnavailable means the signing key could not be confirmed:
	// Redis is unreachable, the keys could not be fetched, a fetch is held
	// back, or the only keys we have are too old to trust. The caller should
	// answer with a retryable status.
	ErrPublicKeysUnavailable = errors.New("secret scanning: public keys unavailable")
)

const (
	// defaultKeysMaxAge is how long a fetched key set is used before it is
	// fetched again. GitHub rotates keys rarely.
	defaultKeysMaxAge = time.Hour
	// defaultKeysMaxStale is how long a key set may still be used when a
	// fetch fails or is held back. Past it, a key GitHub may have withdrawn is
	// not trusted. It is also the cache entry's TTL.
	defaultKeysMaxStale = 24 * time.Hour
	// defaultRefetchInterval is the fetch lease's TTL: at most one fetch per
	// interval across all pods, whether the last one worked or not. The
	// route is public, so this stops anyone from driving calls to GitHub's
	// rate-limited API.
	defaultRefetchInterval = 5 * time.Minute

	// signingKeysCacheKey holds the last key set any pod fetched.
	signingKeysCacheKey = "secret_scanning:github_public_keys"
	// signingKeysFetchLeaseKey is taken by the pod that fetches. It is never
	// released, so it expires after defaultRefetchInterval.
	signingKeysFetchLeaseKey = "secret_scanning:github_public_keys:fetch_lease"

	// A fetched set is written to Redis up to storeAttempts times, waiting
	// storeRetryDelay between tries, within storeDeadline. While this pod
	// holds the lease no other pod fetches, so a lost write would leave the
	// other pods without the new set until the lease ends.
	storeAttempts   = 3
	storeRetryDelay = 100 * time.Millisecond
	storeDeadline   = 2 * time.Second

	// meterKeyFetches counts fetches of GitHub's signing keys, by reason.
	meterKeyFetches = "secret_scanning.signing_keys.fetches"
	// meterLeaseHeldUnavailable counts alerts answered 503 because another
	// pod held the fetch lease and the cached keys could not confirm them.
	meterLeaseHeldUnavailable = "secret_scanning.signing_keys.lease_held_unavailable"
)

// Why a fetch was needed, recorded as a metric dimension.
const (
	// fetchReasonUnknownKeyID: the cached set is fresh but lacks the key ID.
	fetchReasonUnknownKeyID = "unknown_key_id"
	// fetchReasonExpired: the cached set is older than maxAge.
	fetchReasonExpired = "expired"
	// fetchReasonMissing: there is no cached set.
	fetchReasonMissing = "missing"
)

// signingKeySet is the cache entry: the keys GitHub returned and when.
type signingKeySet struct {
	FetchedAt time.Time    `json:"fetched_at"`
	Keys      []signingKey `json:"keys"`
}

// signingKey is one public key in PKIX DER form.
type signingKey struct {
	ID  string `json:"id"`
	DER []byte `json:"der"`
}

func (signingKeySet) CacheKey() string   { return signingKeysCacheKey }
func (signingKeySet) TTL() time.Duration { return defaultKeysMaxStale }

// key returns the P-256 key with the given identifier, if the set has one.
func (s signingKeySet) key(keyID string) (*ecdsa.PublicKey, bool) {
	for _, stored := range s.Keys {
		if stored.ID != keyID {
			continue
		}
		parsed, err := x509.ParsePKIXPublicKey(stored.DER)
		if err != nil {
			return nil, false
		}
		key, ok := parsed.(*ecdsa.PublicKey)
		if !ok || key.Curve != elliptic.P256() {
			return nil, false
		}
		return key, true
	}
	return nil, false
}

// Verifier checks alert signatures against GitHub's signing keys.
//
// The key set lives only in Redis. GitHub calls this route only when a key
// leaks, so each alert reads the set once. A set younger than maxAge is used
// as is. Otherwise, or when it lacks the key identifier, the pod that takes
// the fetch lease fetches from GitHub and stores the new set. When the fetch
// fails or the lease is held, a set younger than maxStale is still used for a
// key it has. When Redis cannot be reached, the alert gets a retryable error
// and nothing is fetched.
type Verifier struct {
	logger     *slog.Logger
	source     KeySource
	store      cache.TypedCacheObject[signingKeySet]
	leases     cache.LeaseCache
	leaseOwner string
	now        func() time.Time
	maxAge     time.Duration
	maxStale   time.Duration
	refetch    time.Duration
	// storeDeadline bounds the whole write of a fetched set, retries included.
	storeDeadline time.Duration

	fetches           metric.Int64Counter
	leaseHeldRejected metric.Int64Counter
}

// NewVerifier returns a Verifier that fetches keys from source and keeps them
// in store, which must also provide leases.
func NewVerifier(logger *slog.Logger, meterProvider metric.MeterProvider, source KeySource, store cache.Cache) *Verifier {
	leases, _ := store.(cache.LeaseCache)
	var owner [16]byte
	_, _ = rand.Read(owner[:])
	logger = logger.With(attr.SlogComponent("secret-scanning"), attr.SlogCacheNamespace("secret_scanning"))

	meter := meterProvider.Meter("github.com/speakeasy-api/gram/server/internal/secretscanning")
	fetches, err := meter.Int64Counter(meterKeyFetches,
		metric.WithDescription("Fetches of GitHub's secret scanning signing keys, by reason"),
		metric.WithUnit("{fetch}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "create metric error", attr.SlogMetricName(meterKeyFetches), attr.SlogError(err))
	}
	leaseHeldRejected, err := meter.Int64Counter(meterLeaseHeldUnavailable,
		metric.WithDescription("Secret scanning alerts answered 503 because another pod held the signing key fetch lease"),
		metric.WithUnit("{alert}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "create metric error", attr.SlogMetricName(meterLeaseHeldUnavailable), attr.SlogError(err))
	}

	return &Verifier{
		logger:     logger,
		source:     source,
		store:      cache.NewTypedObjectCache[signingKeySet](logger, store, cache.SuffixNone),
		leases:     leases,
		leaseOwner: hex.EncodeToString(owner[:]),
		now:        time.Now,
		maxAge:     defaultKeysMaxAge,
		maxStale:   defaultKeysMaxStale,
		refetch:    defaultRefetchInterval,

		storeDeadline: storeDeadline,

		fetches:           fetches,
		leaseHeldRejected: leaseHeldRejected,
	}
}

// Verify checks signature (base64 ASN.1 ECDSA P-256 over SHA-256) against the
// raw request body, using the key named by keyID.
func (v *Verifier) Verify(ctx context.Context, keyID, signature string, body []byte) error {
	if keyID == "" || signature == "" {
		return ErrInvalidSignature
	}
	sig, err := base64.StdEncoding.DecodeString(signature)
	if err != nil || !wellFormedSignature(sig) {
		// Refused before any Redis call, so malformed input gets 401 even
		// when Redis is down.
		return ErrInvalidSignature
	}
	key, err := v.key(ctx, keyID)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(body)
	if !ecdsa.VerifyASN1(key, digest[:], sig) {
		return ErrInvalidSignature
	}
	return nil
}

func (v *Verifier) key(ctx context.Context, keyID string) (*ecdsa.PublicKey, error) {
	// The lease, the fetch and the write are not tied to the request, so a
	// caller hanging up does not waste a fetch or leave it unstored.
	detached := context.WithoutCancel(ctx)

	cached, err := v.store.Get(ctx, signingKeysCacheKey)
	switch {
	case errors.Is(err, redisCache.ErrCacheMiss):
		cached = signingKeySet{FetchedAt: time.Time{}, Keys: nil}
	case err != nil:
		return nil, v.redisUnavailable(ctx, "read", err)
	}
	age := v.now().Sub(cached.FetchedAt)
	reason := fetchReasonMissing
	switch {
	case cached.FetchedAt.IsZero():
	case age < v.maxAge:
		if key, ok := cached.key(keyID); ok {
			return key, nil
		}
		reason = fetchReasonUnknownKeyID
	default:
		reason = fetchReasonExpired
	}
	reasonAttr := metric.WithAttributes(attr.SecretScanningFetchReason(reason))

	if v.leases == nil {
		return nil, v.redisUnavailable(ctx, "lease", errors.New("cache does not support leases"))
	}
	// The route is public, so anyone can send alerts naming made-up key IDs.
	// Each one can take this lease and hold back fetches for the lease
	// length. If GitHub has just rotated in a new signing key, a real alert
	// signed with it can get 503 for up to that long. GitHub rotates rarely;
	// the lease_held_unavailable metric, with fetch_reason=unknown_key_id,
	// shows whether this happens.
	acquired, err := v.leases.AcquireLease(detached, signingKeysFetchLeaseKey, v.leaseOwner, v.refetch)
	if err != nil {
		return nil, v.redisUnavailable(ctx, "lease", err)
	}
	if !acquired {
		// Another pod fetched or tried recently.
		key, err := v.staleKey(cached, keyID, nil)
		if err != nil {
			v.leaseHeldRejected.Add(ctx, 1, reasonAttr)
		}
		return key, err
	}

	v.fetches.Add(ctx, 1, reasonAttr)
	fetched, err := v.source.FetchPublicKeys(detached)
	if err != nil {
		return v.staleKey(cached, keyID, err)
	}
	fresh := signingKeySet{FetchedAt: v.now(), Keys: make([]signingKey, 0, len(fetched))}
	for _, key := range fetched {
		der, err := x509.MarshalPKIXPublicKey(key.Key)
		if err != nil {
			continue
		}
		fresh.Keys = append(fresh.Keys, signingKey{ID: key.ID, DER: der})
	}
	if err := v.storeFetched(detached, fresh); err != nil {
		// Other pods miss the new set until the lease ends, but this alert
		// can still be checked against the set just fetched.
		v.logger.WarnContext(ctx, "secret scanning signing keys: redis write failed", attr.SlogError(err))
	}
	if key, ok := fresh.key(keyID); ok {
		return key, nil
	}
	// GitHub's current key set does not have it: a real refusal.
	return nil, ErrUnknownPublicKey
}

// storeFetched writes a fetched set, retrying a failed write a few times
// within storeDeadline. It returns the last error if every try fails.
func (v *Verifier) storeFetched(ctx context.Context, set signingKeySet) error {
	ctx, cancel := context.WithTimeout(ctx, v.storeDeadline)
	defer cancel()
	var err error
	for attempt := range storeAttempts {
		if attempt > 0 {
			timer := time.NewTimer(storeRetryDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return errors.Join(err, ctx.Err())
			case <-timer.C:
			}
		}
		if err = v.storeOnce(ctx, set); err == nil {
			return nil
		}
	}
	return fmt.Errorf("store signing keys: %w", err)
}

// storeOnce writes the set but stops waiting when ctx ends. The Redis client
// may not honor the context during socket I/O, so a slow write keeps running
// in the background instead of holding up this alert.
func (v *Verifier) storeOnce(ctx context.Context, set signingKeySet) error {
	done := make(chan error, 1)
	go func() { done <- v.store.Store(ctx, set) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err() //nolint:wrapcheck // storeFetched wraps the final error
	}
}

// staleKey uses a set younger than maxStale when no fresh set can be had.
// The age is taken now, after the lease and fetch, not when the set was read.
func (v *Verifier) staleKey(cached signingKeySet, keyID string, fetchErr error) (*ecdsa.PublicKey, error) {
	if v.now().Sub(cached.FetchedAt) < v.maxStale {
		if key, ok := cached.key(keyID); ok {
			return key, nil
		}
	}
	if fetchErr != nil {
		return nil, fmt.Errorf("%w: %w", ErrPublicKeysUnavailable, fetchErr)
	}
	return nil, ErrPublicKeysUnavailable
}

func (v *Verifier) redisUnavailable(ctx context.Context, op string, err error) error {
	v.logger.WarnContext(ctx, "secret scanning signing keys: redis "+op+" failed", attr.SlogError(err))
	return fmt.Errorf("%w: redis %s: %w", ErrPublicKeysUnavailable, op, err)
}

// wellFormedSignature reports whether sig is an ASN.1 ECDSA signature whose
// R and S are in range for P-256. It needs no key, so it runs before the key
// lookup; the real check over the body runs after it.
func wellFormedSignature(sig []byte) bool {
	// The SEQUENCE must hold exactly two INTEGERs and nothing else. Decoding
	// into a struct would ignore extra elements, so read them one by one.
	var seq asn1.RawValue
	rest, err := asn1.Unmarshal(sig, &seq)
	if err != nil || len(rest) != 0 || seq.Class != asn1.ClassUniversal || seq.Tag != asn1.TagSequence || !seq.IsCompound {
		return false
	}
	var r, s *big.Int
	inner, err := asn1.Unmarshal(seq.Bytes, &r)
	if err != nil {
		return false
	}
	inner, err = asn1.Unmarshal(inner, &s)
	if err != nil || len(inner) != 0 {
		return false
	}
	n := elliptic.P256().Params().N
	return r.Sign() > 0 && s.Sign() > 0 && r.Cmp(n) < 0 && s.Cmp(n) < 0
}

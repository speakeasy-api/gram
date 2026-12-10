package anthropicinference

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/speakeasy-api/gram/server/internal/contentmac"
)

const (
	// messageIdentityPrefix namespaces stored inference message identities.
	messageIdentityPrefix = "anthropic-inference:"
	// alignmentAnchors bounds how many of the newest stored messages are tried
	// as the alignment anchor. The newest one is missing from a frame only when
	// the client rewrote it in place, and a rewrite that reaches this far back
	// is a new transcript for our purposes.
	alignmentAnchors = 8
	// identityPurpose keeps the key for message identities apart from every
	// other keyed hash of customer content.
	identityPurpose = "anthropic-inference/message"
	// macHexLength is the length of a hex-encoded HMAC-SHA256 or SHA-256.
	macHexLength = 64
	// identityFields is the number of colon-separated fields after the prefix
	// of a keyed message identity: version, chain and content.
	identityFields = 3
)

// identityVersionEncoding renders a pepper version inside a stored id. Version
// labels are operator-chosen, and the encoding keeps characters such as ":",
// "/" and NUL out of ids that SQL and the chat writer interpret.
var identityVersionEncoding = base64.RawURLEncoding

// messageIdentity is what the store remembers about one message-level row.
// Both hashes are keyed per organization, in contentmac's "<version>:<hex>"
// form under the same pepper version, so a stored identity cannot confirm
// guessed content.
type messageIdentity struct {
	// content hashes the role and canonical content, and is what an incoming
	// message is matched on.
	content string

	// chain hashes the content together with the predecessor's chain: two
	// identical messages at different positions stay distinct, and a
	// redelivery of the same history maps to the same rows.
	chain string
}

// version is the pepper version both hashes were made under.
func (identity messageIdentity) version() string {
	return identity.content[:max(0, strings.LastIndexByte(identity.content, ':'))]
}

// storedAnchor is one stored message-level row as alignment sees it. A row
// with neither hash, such as one named by its position, cannot be matched.
type storedAnchor struct {
	// keyed is the row's identity when it was stored under a keyed hash.
	keyed *messageIdentity

	// unkeyed is the SHA-256 that rows stored before keyed hashing keep in
	// content_hash. It is only compared against, never written, so those
	// conversations keep aligning until the values are cleared.
	unkeyed []byte
}

// messageHasher computes message identities under one organization's key.
type messageHasher struct {
	// hasher returns contentmac.ErrUnavailable when no keyring is configured.
	hasher contentmac.Hasher

	// organizationID selects the organization's key.
	organizationID string
}

// canonicalContent compacts JSON content, because deliveries may re-encode
// the same content with different whitespace.
func canonicalContent(msg Message) []byte {
	var canonical bytes.Buffer
	if err := json.Compact(&canonical, msg.Content); err != nil {
		return msg.Content
	}
	return canonical.Bytes()
}

// content hashes a message's role and content under the current pepper.
func (h messageHasher) content(msg Message) (string, error) {
	sum, err := h.hasher.Sum(h.organizationID, msg.Role, string(canonicalContent(msg)))
	if err != nil {
		return "", fmt.Errorf("hash inference message: %w", err)
	}
	return sum, nil
}

// contentByVersion hashes a message under every pepper version in the
// keyring, keyed by version, so rows stored before a rotation still match.
func (h messageHasher) contentByVersion(msg Message) (map[string]string, error) {
	sums, err := h.hasher.SumAll(h.organizationID, msg.Role, string(canonicalContent(msg)))
	if err != nil {
		return nil, fmt.Errorf("hash inference message: %w", err)
	}
	byVersion := make(map[string]string, len(sums))
	for _, sum := range sums {
		byVersion[sum[:strings.LastIndexByte(sum, ':')]] = sum
	}
	return byVersion, nil
}

// next is the identity msg carries when it follows the message whose chain is prev.
func (h messageHasher) next(prev string, msg Message) (messageIdentity, error) {
	content, err := h.content(msg)
	if err != nil {
		return messageIdentity{content: "", chain: ""}, err
	}
	chain, err := h.hasher.Sum(h.organizationID, prev, content)
	if err != nil {
		return messageIdentity{content: "", chain: ""}, fmt.Errorf("chain inference message: %w", err)
	}
	return messageIdentity{content: content, chain: chain}, nil
}

// unkeyedContentHash is the digest rows stored before keyed hashing carry in
// content_hash, recomputed only to compare against them.
func unkeyedContentHash(msg Message) []byte {
	h := sha256.New()
	h.Write([]byte(msg.Role))
	h.Write([]byte{0})
	h.Write(canonicalContent(msg))
	return h.Sum(nil)
}

// conversationMessages keeps the roles that make up the stored conversation
// and the policy inputs. Other roles are protocol scaffolding.
func conversationMessages(messages []Message) []Message {
	kept := make([]Message, 0, len(messages))
	for _, msg := range messages {
		if msg.Role == "user" || msg.Role == "assistant" {
			kept = append(kept, msg)
		}
	}
	return kept
}

// latestExchangeStart is the index of the last assistant message. From there
// on is the model output this frame delivers for the first time and the input
// the model is about to act on. A frame without an assistant message is all
// latest exchange.
func latestExchangeStart(messages []Message) int {
	for index, message := range slices.Backward(messages) {
		if message.Role == "assistant" {
			return index
		}
	}
	return 0
}

// messageIdentityID renders an identity as
// "anthropic-inference:<encoded version>:<chain hex>:<content hex>". Both
// hashes can be recomputed from a frame, so the id alone is enough to match a
// redelivery.
func messageIdentityID(identity messageIdentity) string {
	version := identity.version()
	return messageIdentityPrefix + identityVersionEncoding.EncodeToString([]byte(version)) +
		":" + identity.chain[len(version)+1:] + ":" + identity.content[len(version)+1:]
}

// ordinalIdentityID names a message by its position in the conversation,
// for when no keyring is configured. Alignment continues such rows by count.
func ordinalIdentityID(index int) string {
	return messageIdentityPrefix + strconv.Itoa(index)
}

// parseMessageIdentity reads a stored id back into its identity. Ids that
// carry an ordinal, or the unkeyed hash chain stored before keyed hashing,
// are reported as not parsed.
func parseMessageIdentity(externalID string) (messageIdentity, bool) {
	none := messageIdentity{content: "", chain: ""}
	rest, ok := strings.CutPrefix(externalID, messageIdentityPrefix)
	if !ok {
		return none, false
	}
	fields := strings.Split(rest, ":")
	if len(fields) != identityFields || !isHashHex(fields[1]) || !isHashHex(fields[2]) {
		return none, false
	}
	version, err := identityVersionEncoding.DecodeString(fields[0])
	if err != nil || len(version) == 0 {
		return none, false
	}
	return messageIdentity{content: string(version) + ":" + fields[2], chain: string(version) + ":" + fields[1]}, true
}

// storedAnchorFor reads a stored message-level row into an alignment anchor.
func storedAnchorFor(externalID string, contentHash []byte) storedAnchor {
	if identity, ok := parseMessageIdentity(externalID); ok {
		return storedAnchor{keyed: &identity, unkeyed: nil}
	}
	if len(contentHash) == sha256.Size && isHashHex(strings.TrimPrefix(externalID, messageIdentityPrefix)) {
		return storedAnchor{keyed: nil, unkeyed: contentHash}
	}
	return storedAnchor{keyed: nil, unkeyed: nil}
}

func isHashHex(value string) bool {
	if len(value) != macHexLength {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

// alignTranscript finds where an incoming transcript continues stored history.
// stored is oldest first. Try the newest stored anchor first, scanning the
// incoming frame backward and returning immediately on the first content match.
// Older history is neither hashed nor compared after a match.
//
// This archival heuristic deliberately treats a new message identical to an
// anchor as already stored. Rewritten newest messages can fall back to the next
// few stored anchors, but never past one that cannot be compared: the frame may
// hold that message, and matching behind it would archive it again.
func alignTranscript(hasher messageHasher, stored []storedAnchor, frame []Message) (start int, anchor storedAnchor, ok bool, err error) {
	none := storedAnchor{keyed: nil, unkeyed: nil}
	// Cache hashes lazily so fallback anchors do not rehash the same messages.
	keyed := make([]map[string]string, len(frame))
	unkeyed := make([][]byte, len(frame))
	for index := 0; index < alignmentAnchors && index < len(stored); index++ {
		newest := stored[len(stored)-1-index]
		for pos, msg := range slices.Backward(frame) {
			var sum string
			canCompare := false
			switch {
			case newest.keyed != nil:
				if keyed[pos] == nil {
					keyed[pos], err = hasher.contentByVersion(msg)
					if errors.Is(err, contentmac.ErrUnavailable) {
						return 0, none, false, nil
					}
					if err != nil {
						return 0, none, false, err
					}
				}
				// A version no longer in the keyring cannot be compared.
				sum, canCompare = keyed[pos][newest.keyed.version()]
				if canCompare && sum == newest.keyed.content {
					return pos + 1, newest, true, nil
				}
			case newest.unkeyed != nil:
				if unkeyed[pos] == nil {
					unkeyed[pos] = unkeyedContentHash(msg)
				}
				canCompare = true
				if bytes.Equal(unkeyed[pos], newest.unkeyed) {
					return pos + 1, newest, true, nil
				}
			}
			if !canCompare {
				return 0, none, false, nil
			}
		}
	}
	return 0, none, false, nil
}

// prefixIdentities returns the identity each prefix of messages would carry
// when archived from the start of a conversation: index k is the identity of
// messages[k] after messages[:k]. A chat whose newest stored message has
// identity k stores exactly messages[:k+1].
func prefixIdentities(hasher messageHasher, messages []Message) ([]messageIdentity, error) {
	identities := make([]messageIdentity, len(messages))
	prev := ""
	for index, msg := range messages {
		identity, err := hasher.next(prev, msg)
		if err != nil {
			return nil, err
		}
		identities[index], prev = identity, identity.chain
	}
	return identities, nil
}

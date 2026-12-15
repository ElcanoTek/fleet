package webhooks

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// ReplayWindow is how long an accepted inbound webhook delivery is remembered
// for replay deduplication, on both inbound paths (POST /webhooks/{slug} and
// POST /triggers/{slug}). A GitHub-style HMAC signs the body and nothing else
// (no timestamp, no nonce), so a byte-identical body is indistinguishable
// from a replay of it; the window is the compromise between refusing a
// captured request again and refusing forever a sender that legitimately posts
// the same payload twice (a fixed `{}` ping, say). Slack requests are further
// bounded by SlackReplayWindow on their signed timestamp.
const ReplayWindow = 24 * time.Hour

// ReplayKey names one inbound delivery for replay deduplication: source (a
// short label that keeps keys of different shapes apart) and the SHA-256 of
// signed, the parts NUL-separated.
//
// Every part of signed MUST be bytes the verified signature covers exactly:
// the raw body, Slack's signed timestamp, a field inside the signed body. A
// request header the signature does not cover (X-GitHub-Delivery), or a
// signature header the verifier accepts in several spellings (the optional
// "sha256=" prefix, hex in either case), can be changed by whoever captured
// the request without invalidating it, so a key built from one would let a
// replay pass as a new delivery.
func ReplayKey(source string, signed ...[]byte) string {
	h := sha256.New()
	for i, p := range signed {
		if i > 0 {
			h.Write([]byte{0})
		}
		h.Write(p)
	}
	return source + ":" + hex.EncodeToString(h.Sum(nil))
}

// HMACReplayKey is the replay key of a request authenticated by a body-only
// HMAC (VerifyHMACSHA256): the body is everything the signature covers, and
// the signature itself is a function of the body under the trigger's secret.
func HMACReplayKey(body []byte) string { return ReplayKey("body", body) }

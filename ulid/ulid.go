// Package ulid is a tiny, dependency-free ULID generator + parser.
//
// ULID = 48-bit unix-ms timestamp + 80-bit random, encoded as 26
// chars in Crockford Base32.  Spec: https://github.com/ulid/spec.
//
// Why this lives in its own package (rather than internal/agent or
// internal/session): both packages need ULIDs, and session imports
// happen from the agent dispatch path — a single shared origin
// breaks any potential import cycle and keeps "what is a ULID" in
// one place across cmd/agent, cmd/agentctl, internal/agent,
// internal/session, and any future sub-tools.
//
// internal/session.Append stamps event ids from here without depending
// on the agent package.
package ulid

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"time"
)

// alphabet is the 32-char Crockford Base32 alphabet (excluding I, L,
// O, U).  See https://www.crockford.com/base32.html.
const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// Length is the canonical ULID string length: 10 timestamp chars +
// 16 entropy chars = 26 chars total (written in Alphabet).
const Length = 26

// nowFunc is New's own clock read, swappable in tests (ulid_test.go,
// same package, no exported seam needed) to construct a clock-went-
// backward scenario between two consecutive calls — see
// TestNewMonotonic_ClockWentBackward. Production always uses
// time.Now; newAt/MustNewAt never go through this (they take their
// timestamp as an explicit argument, deliberately NOT monotonic — see
// their own doc for why).
var nowFunc = time.Now

// monoMu guards the two fields below, which make New/MustNew (ONLY, not
// newAt) monotonic WITHIN THIS PROCESS: two calls in the same millisecond,
// or where the second call's clock read is <= the first's (a backward
// clock step), get STRICTLY increasing output instead of two independent
// crypto/rand draws that may sort either way.
//
// Why it matters: console's mergeConversationRows
// (internal/console/conversation.go) sorts by id (all but the owner's
// undelivered messages: see its orderKeys), and several
// agent-side call sites mint two logically sequential ids a few lines apart
// (e.g. model_command.go's outID, then deliverNoticeToOwnerInbox's
// envID); a repro measured a 50.2% flip rate (502/1000) on the
// non-monotonic New() (#1916).
//
// newAt/MustNewAt are deliberately outside this: they mint an id at ONE
// EXPLICIT instant the caller already holds (e.g. to derive a day-shard
// filename), and tests (TestTimeRoundTrip, TestMustNewAtTimeOrdered,
// TestTimeAcrossDayBoundary) pass historical timestamps that must decode
// back EXACTLY, not get clamped forward to whatever New() last minted. A
// caller needing BOTH an explicit timestamp AND monotonicity with New is a
// new design question.
//
// A global mutex is fine: minting is not a hot path anywhere (occasional
// event / envelope ids), and one global, strictly ordered sequence is the
// property needed.
var (
	monoMu      sync.Mutex
	monoLastMs  int64
	monoLastEnt [10]byte
)

// MustNew returns a fresh ULID; panics if the system entropy source
// fails.  Callers on the boot / dispatch path use this — there is no
// meaningful recovery from rand.Read failures inside an agent.
func MustNew() string {
	id, err := New()
	if err != nil {
		panic(fmt.Sprintf("ulid: %v", err))
	}
	return id
}

// New returns a fresh ULID, surfacing any rand.Read error. Most
// callers want MustNew; New exists for tests that want to exercise
// the error path.
//
// Monotonic within this process — see monoMu's own doc above.
// Unlike newAt, this does NOT simply encode nowFunc()'s reading
// verbatim: if it ties or regresses against the last call's own
// millisecond, it reuses THAT millisecond and increments the entropy
// instead, so two New() calls are always strictly ordered regardless
// of how close together (in wall-clock terms) they land.
func New() (string, error) {
	id, _, err := newWithSeq()
	return id, err
}

// mintSeq is a plain counter, bumped under monoMu on every successful
// mint (production and test alike — the increment itself is free).
// newWithSeq hands its caller the id TOGETHER with the exact seq it
// got assigned under the SAME lock acquisition that produced the id
// — the only way a test can verify "real mint order" against
// "lexicographic order" without a second, separately-locked counter
// racing the first (ulid_test.go's own
// TestNewMonotonic_ConcurrentCallsAllDistinctAndOrdered needs exactly
// this; a test-side counter updated AFTER New() returns cannot be
// atomic with the mint itself under concurrent callers).
var mintSeq int64

// newWithSeq is New's actual implementation, exposing the mint
// sequence number for tests in this same package. Unexported — no
// production caller needs the seq, so it is not part of this
// package's public surface.
func newWithSeq() (string, int64, error) {
	now := nowFunc().UnixMilli()
	if now < 0 {
		return "", 0, errors.New("clock returned negative unix-ms")
	}

	monoMu.Lock()
	defer monoMu.Unlock()
	if now <= monoLastMs {
		// Same millisecond as the last call, OR the clock stepped
		// backward — either way, DO NOT use `now`: reuse the last
		// millisecond we actually emitted and bump the 80-bit entropy
		// as one big-endian counter. This is what makes "later call,
		// same or earlier wall-clock reading" still sort strictly
		// after the previous id (lexicographic order on the WHOLE
		// string: since the timestamp chars tie, the comparison falls
		// through to the entropy chars, which are now numerically
		// larger).
		incrementEntropy(&monoLastEnt)
	} else {
		var entropy [10]byte
		if _, err := rand.Read(entropy[:]); err != nil {
			return "", 0, fmt.Errorf("entropy: %w", err)
		}
		monoLastEnt = entropy
		monoLastMs = now
	}
	mintSeq++
	return encode(monoLastMs, monoLastEnt[:]), mintSeq, nil
}

// incrementEntropy treats e as one 80-bit big-endian counter and adds
// 1, carrying across bytes exactly like ordinary integer increment.
// Overflowing all 80 bits back to zero needs 2^80 calls inside a
// SINGLE millisecond — not a realistic concern at any rate this
// codebase mints ids — so this does not special-case it; a wrap would
// still produce a VALID, well-formed ulid, just not one guaranteed
// greater than its predecessor (the one case this whole mechanism
// cannot promise against, and does not claim to).
func incrementEntropy(e *[10]byte) {
	for i := len(e) - 1; i >= 0; i-- {
		e[i]++
		if e[i] != 0 {
			return
		}
	}
}

// MustNewAt is MustNew with an explicit timestamp; panics on entropy
// failure exactly like MustNew.
//
// A caller that must derive a day-shard filename (or any other
// value) FROM the id it is about to mint wants that id's embedded
// timestamp to be one specific instant it already holds — not a second,
// independently-read `time.Now()` a few instructions later that could
// disagree with the first by a few milliseconds (and, at a day
// boundary, by a whole calendar day). MustNewAt(now) after capturing
// `now := time.Now()` once removes that TOCTOU gap.
//
// Deliberately NOT monotonic / not aware of New's own
// mono* state — see that state's own doc comment for why coupling
// the two would break this function's EXISTING contract (encode
// exactly the instant the caller handed in).
func MustNewAt(t time.Time) string {
	id, err := newAt(t)
	if err != nil {
		panic(fmt.Sprintf("ulid: %v", err))
	}
	return id
}

// newAt is New with an explicit timestamp, surfacing any rand.Read
// error. See MustNewAt for why a caller would want this over New.
func newAt(t time.Time) (string, error) {
	now := t.UnixMilli()
	if now < 0 {
		return "", errors.New("clock returned negative unix-ms")
	}
	var entropy [10]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", fmt.Errorf("entropy: %w", err)
	}
	return encode(now, entropy[:]), nil
}

// encode produces the 26-char ULID string from a 48-bit timestamp and
// a 10-byte entropy buffer.
func encode(now int64, entropy []byte) string {
	out := make([]byte, Length)
	// Timestamp: 48 bits, big-endian, 5 bits per char → 10 chars.
	out[0] = alphabet[(now>>45)&0x1F]
	out[1] = alphabet[(now>>40)&0x1F]
	out[2] = alphabet[(now>>35)&0x1F]
	out[3] = alphabet[(now>>30)&0x1F]
	out[4] = alphabet[(now>>25)&0x1F]
	out[5] = alphabet[(now>>20)&0x1F]
	out[6] = alphabet[(now>>15)&0x1F]
	out[7] = alphabet[(now>>10)&0x1F]
	out[8] = alphabet[(now>>5)&0x1F]
	out[9] = alphabet[now&0x1F]
	// Entropy: 80 bits = 16 base32 chars, MSB-first.
	encodeBase32_80(entropy, out[10:Length])
	return string(out)
}

// encodeBase32_80 writes 16 Crockford base32 chars from a 10-byte
// big-endian integer.
func encodeBase32_80(in []byte, dst []byte) {
	for i := 0; i < 16; i++ {
		bitOffset := i * 5
		byteOffset := bitOffset / 8
		bitInByte := bitOffset % 8
		var v int
		if bitInByte <= 3 {
			v = int(in[byteOffset]>>(3-bitInByte)) & 0x1F
		} else {
			high := int(in[byteOffset]) << (bitInByte - 3)
			low := int(in[byteOffset+1]) >> (11 - bitInByte)
			v = (high | low) & 0x1F
		}
		dst[i] = alphabet[v]
	}
}

// Parse validates that s is a syntactically well-formed ULID string
// (26 chars, all from the Crockford alphabet).  Returns the
// canonical (uppercase) form on success.  Lower-case input is
// accepted and uppercased.
//
// Parse does not extract the embedded timestamp — see Time for that.
func Parse(s string) (string, error) {
	if len(s) != Length {
		return "", fmt.Errorf("ulid: length = %d, want %d", len(s), Length)
	}
	out := make([]byte, Length)
	for i := 0; i < Length; i++ {
		c := s[i]
		// Normalise lower-case to upper.
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		if !validChar(c) {
			return "", fmt.Errorf("ulid: invalid char %q at index %d", s[i], i)
		}
		out[i] = c
	}
	return string(out), nil
}

// validChar reports whether c is in the Crockford base32 alphabet.
// Linear scan is fine: alphabet is 32 bytes.
func validChar(c byte) bool {
	for i := 0; i < len(alphabet); i++ {
		if alphabet[i] == c {
			return true
		}
	}
	return false
}

// Alphabet returns the Crockford Base32 alphabet an id is written in:
// with Length, what a program needs to check an id's form.
func Alphabet() string { return alphabet }

// Time decodes the 48-bit unix-ms timestamp embedded in the first 10
// chars of a ULID string. s must already be a canonical (uppercase)
// ULID — call Parse first if it might not be (Time does not itself
// validate the entropy half, only enough of the timestamp half to
// decode it).
//
// Used by a day-sharded store that must
// answer "which file does entry X live in" from X's id ALONE, without
// a side channel recording when it was written. Every id this package
// mints (New/newAt) round-trips through Time exactly (ulid_test.go
// pins this both ways); a hand-rolled ULID from elsewhere that used a
// different encoding would not, which is why Time first calls Parse to
// reject a malformed or lower-case-mixed string loudly instead of
// decoding garbage.
func Time(s string) (time.Time, error) {
	canon, err := Parse(s)
	if err != nil {
		return time.Time{}, fmt.Errorf("ulid: time: %w", err)
	}
	var ms int64
	for i := 0; i < 10; i++ {
		v, err := charValue(canon[i])
		if err != nil {
			return time.Time{}, fmt.Errorf("ulid: time: %w", err)
		}
		ms = ms<<5 | int64(v)
	}
	return time.UnixMilli(ms).UTC(), nil
}

// charValue maps one Crockford base32 character to its 5-bit value.
// Parse has already rejected anything not in the alphabet by the time
// Time calls this, so the "not found" branch here is unreachable in
// practice — it exists so this function has no failure mode silently
// hidden behind Parse's, if the two ever drift apart.
func charValue(c byte) (byte, error) {
	for i := 0; i < len(alphabet); i++ {
		if alphabet[i] == c {
			return byte(i), nil
		}
	}
	return 0, fmt.Errorf("invalid char %q", c)
}

// Derive is the ULID for key at t: the same key and instant always give
// the same id. For a message that must be sent under one id however
// often its id is worked out again — after a restart, from what the
// sender recorded — rather than drawn once and remembered.
func Derive(t time.Time, key string) string {
	sum := sha256.Sum256([]byte(key))
	ms := t.UnixMilli()
	if ms < 0 {
		ms = 0
	}
	return encode(ms, sum[:10])
}

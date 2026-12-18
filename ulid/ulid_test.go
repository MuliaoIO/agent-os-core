package ulid

import (
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMustNewFormat(t *testing.T) {
	for i := 0; i < 32; i++ {
		id := MustNew()
		if len(id) != Length {
			t.Fatalf("ulid len = %d, want %d: %q", len(id), Length, id)
		}
		for _, c := range id {
			if !strings.ContainsRune(Alphabet(), c) {
				t.Fatalf("ulid char %q not in Crockford base32: %q", c, id)
			}
		}
	}
}

func TestMustNewTimeOrdered(t *testing.T) {
	a := MustNew()
	time.Sleep(2 * time.Millisecond)
	b := MustNew()
	if a >= b {
		t.Errorf("expected later ULID > earlier: %q vs %q", a, b)
	}
}

func TestParseRoundTrip(t *testing.T) {
	id := MustNew()
	got, err := Parse(id)
	if err != nil {
		t.Fatalf("Parse(%q): %v", id, err)
	}
	if got != id {
		t.Errorf("round-trip mismatch: got %q, want %q", got, id)
	}
}

func TestParseLowercase(t *testing.T) {
	id := MustNew()
	lower := strings.ToLower(id)
	got, err := Parse(lower)
	if err != nil {
		t.Fatalf("Parse(%q): %v", lower, err)
	}
	if got != id {
		t.Errorf("lowercase parse mismatch: got %q, want %q", got, id)
	}
}

func TestParseRejectsBadInput(t *testing.T) {
	cases := []string{
		"",
		"01HK7QXYZ",                      // too short
		"01HK7QXYZ0000000000000000A1234", // too long
		"01HK7QXYZ000000000000000I00",    // 'I' is excluded from Crockford
		"01HK7QXYZ000000000000000O00",    // 'O' is excluded
		"01HK7QXYZ000000000000000U00",    // 'U' is excluded
		"01HK7QXYZ000000000000000L00",    // 'L' is excluded
		"01HK7QXYZ000000000000000!00",    // not in alphabet at all
	}
	for _, c := range cases {
		if _, err := Parse(c); err == nil {
			t.Errorf("Parse(%q) = nil err, want error", c)
		}
	}
}

func TestLengthConst(t *testing.T) {
	if Length != 26 {
		t.Errorf("Length = %d, want 26", Length)
	}
	if len(Alphabet()) != 32 {
		t.Errorf("Alphabet() len = %d, want 32", len(Alphabet()))
	}
}

func TestMustNewMany(t *testing.T) {
	// Drives MustNew enough times that the loop body inside it (the
	// error-panic branch) shows up in coverage even when entropy is
	// healthy.  The branch is guarded by panic semantics; we just need
	// the success-path lines to register repeatedly.
	seen := make(map[string]struct{}, 256)
	for i := 0; i < 256; i++ {
		id := MustNew()
		seen[id] = struct{}{}
	}
	if len(seen) != 256 {
		t.Errorf("MustNew collisions: %d unique / 256", len(seen))
	}
}

func TestNewExposesError(t *testing.T) {
	// We can't easily inject rand failure without DI, but at least
	// confirm New returns valid output on the happy path.
	id, err := New()
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	if _, err := Parse(id); err != nil {
		t.Errorf("New() produced unparseable ulid %q: %v", id, err)
	}
}

// TestTimeRoundTrip is the #1735 contract Time's doc comment promises:
// every id New/newAt mints decodes back to (within ms rounding) the
// instant it was minted at.
func TestTimeRoundTrip(t *testing.T) {
	want := time.Date(2026, 9, 13, 0, 0, 0, 0, time.UTC).Add(123 * time.Millisecond)
	id := MustNewAt(want)
	got, err := Time(id)
	if err != nil {
		t.Fatalf("Time(%q): %v", id, err)
	}
	if !got.Equal(want) {
		t.Errorf("Time(MustNewAt(%v)) = %v, want %v", want, got, want)
	}
}

// TestTimeAcrossDayBoundary is the exact case a day-sharded store
// leans on: two ids minted one millisecond apart, straddling midnight
// UTC, must decode to two different calendar dates.
func TestTimeAcrossDayBoundary(t *testing.T) {
	beforeMidnight := time.Date(2026, 9, 12, 23, 59, 59, 999_000_000, time.UTC)
	afterMidnight := beforeMidnight.Add(2 * time.Millisecond)

	a := MustNewAt(beforeMidnight)
	b := MustNewAt(afterMidnight)

	ta, err := Time(a)
	if err != nil {
		t.Fatalf("Time(a): %v", err)
	}
	tb, err := Time(b)
	if err != nil {
		t.Fatalf("Time(b): %v", err)
	}
	if ta.Format("2006-01-02") == tb.Format("2006-01-02") {
		t.Fatalf("expected different calendar days, got %v and %v (both %s)",
			ta, tb, ta.Format("2006-01-02"))
	}
	if a >= b {
		t.Errorf("expected a < b (time-ordered), got a=%q b=%q", a, b)
	}
}

// TestTimeRejectsMalformed mirrors TestParseRejectsBadInput: Time must
// fail the same way Parse does on the same bad input, not decode
// garbage silently.
func TestTimeRejectsMalformed(t *testing.T) {
	if _, err := Time("not-a-ulid"); err == nil {
		t.Error("Time(garbage) = nil err, want error")
	}
	if _, err := Time(""); err == nil {
		t.Error("Time(\"\") = nil err, want error")
	}
}

// TestTimeAcceptsLowercase: Time must accept exactly what Parse
// accepts (it calls Parse internally) — a lower-case id round-trips.
func TestTimeAcceptsLowercase(t *testing.T) {
	want := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	id := strings.ToLower(MustNewAt(want))
	got, err := Time(id)
	if err != nil {
		t.Fatalf("Time(%q): %v", id, err)
	}
	if !got.Equal(want) {
		t.Errorf("Time(%q) = %v, want %v", id, got, want)
	}
}

func TestNewAtNegativeClock(t *testing.T) {
	if _, err := newAt(time.UnixMilli(-1)); err == nil {
		t.Error("newAt(negative) = nil err, want error")
	}
}

func TestMustNewAtTimeOrdered(t *testing.T) {
	t1 := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Millisecond)
	a := MustNewAt(t1)
	b := MustNewAt(t2)
	if a >= b {
		t.Errorf("expected a < b for increasing timestamps: a=%q (t=%v) b=%q (t=%v)", a, t1, b, t2)
	}
}

// resetMonotonicState clears New's own package-level monotonic
// counter so a test can reason about it starting from a known (zero)
// state, independent of whatever earlier test in this same binary ran
// before it and left monoLastMs at some real "now" value.
func resetMonotonicState(t *testing.T) {
	t.Helper()
	monoMu.Lock()
	monoLastMs = 0
	monoLastEnt = [10]byte{}
	mintSeq = 0
	monoMu.Unlock()
}

// TestNewMonotonic_SameMillisecondStrictlyIncreases is #1916's own
// repro, isolated to this package: many calls pinned to the EXACT
// same millisecond (nowFunc injected to a fixed instant, removing any
// dependence on how fast the test machine actually runs) must still
// come out strictly increasing — the property New()'s own doc now
// promises and the one the un-fixed generator could not give (502 /
// 1000 flips measured empirically at the command layer, #1916 PR
// body).
func TestNewMonotonic_SameMillisecondStrictlyIncreases(t *testing.T) {
	resetMonotonicState(t)
	frozen := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	orig := nowFunc
	nowFunc = func() time.Time { return frozen }
	defer func() { nowFunc = orig }()

	const n = 2000
	ids := make([]string, n)
	for i := 0; i < n; i++ {
		ids[i] = MustNew()
	}
	for i := 1; i < n; i++ {
		if ids[i-1] >= ids[i] {
			t.Fatalf("ids[%d]=%q >= ids[%d]=%q — not strictly increasing despite every call being pinned to the SAME millisecond", i-1, ids[i-1], i, ids[i])
		}
	}
	// Every one of these ids decodes to the SAME frozen millisecond —
	// the monotonic bump must only touch the entropy half, never the
	// timestamp half (that would defeat #1735's day-shard hinting).
	for i, id := range ids {
		got, err := Time(id)
		if err != nil {
			t.Fatalf("Time(ids[%d]): %v", i, err)
		}
		if !got.Equal(frozen) {
			t.Fatalf("ids[%d] decodes to %v, want the frozen instant %v unchanged", i, got, frozen)
		}
	}
}

// TestNewMonotonic_ClockWentBackward is athena's own review point 1
// (2026-11-14): "这次的毫秒小于等于上次时，都沿用上次的毫秒、随机部
// 分加一" — using nowFunc (the injectable clock) rather than newAt,
// because newAt is deliberately NOT wired into the monotonic state
// (see its own doc) and could not exercise this branch at all.
func TestNewMonotonic_ClockWentBackward(t *testing.T) {
	resetMonotonicState(t)
	t1 := time.Date(2026, 6, 1, 12, 0, 0, 500, time.UTC)
	orig := nowFunc
	defer func() { nowFunc = orig }()

	nowFunc = func() time.Time { return t1 }
	a := MustNew()

	// Clock stepped BACKWARD by 5ms before the next call — a real
	// NTP correction or a VM migration, not a contrived millisecond
	// tie.
	t2 := t1.Add(-5 * time.Millisecond)
	nowFunc = func() time.Time { return t2 }
	b := MustNew()

	if a >= b {
		t.Fatalf("expected a < b even though the clock went backward: a=%q (minted at %v) b=%q (minted at %v)", a, t1, b, t2)
	}
	// b's own embedded timestamp must be t1 (the LAST millisecond
	// actually emitted), never t2 — encoding the smaller, regressed
	// reading verbatim is exactly the bug this guards against: it
	// would make b's STRING representation potentially sort BEFORE a
	// depending on the entropy half, the same coin-flip #1916 started
	// from, just moved to a rarer trigger.
	ta, err := Time(a)
	if err != nil {
		t.Fatalf("Time(a): %v", err)
	}
	tb, err := Time(b)
	if err != nil {
		t.Fatalf("Time(b): %v", err)
	}
	if !ta.Equal(tb) {
		t.Errorf("b decodes to %v, want the REUSED last millisecond %v (the regressed clock reading %v must never be the one encoded)", tb, ta, t2)
	}
}

// TestNewMonotonic_ConcurrentCallsAllDistinctAndOrdered is athena's
// review point 2: many goroutines minting concurrently (run with
// -race) must produce (a) zero duplicates, (b) each goroutine's OWN
// sequence strictly increasing, and (c) the GLOBAL mint order (what
// the lock actually serialised, recorded here under the same lock
// right after each New() call) agrees with the ids' own lexicographic
// order — i.e. "minted later" and "sorts later" are the same relation,
// which is the entire point of #1916.
func TestNewMonotonic_ConcurrentCallsAllDistinctAndOrdered(t *testing.T) {
	resetMonotonicState(t)
	const goroutines = 20
	const perGoroutine = 200

	type stamped struct {
		seq int64
		id  string
	}
	var recordMu sync.Mutex
	recorded := make([]stamped, 0, goroutines*perGoroutine)

	// mintAndRecord uses newWithSeq (not MustNew) specifically so the
	// seq it records is the EXACT one monoMu assigned atomically with
	// this id — a seq captured by a SEPARATE lock, after New()
	// already returned, cannot be trusted to agree with real mint
	// order under concurrent callers (confirmed the hard way: an
	// earlier draft of this test used a second mutex here and failed
	// — https://github.com/MuliaoIO/agent-os/issues/1916, see PR body).
	mintAndRecord := func() string {
		id, seq, err := newWithSeq()
		if err != nil {
			t.Fatalf("newWithSeq: %v", err)
		}
		recordMu.Lock()
		recorded = append(recorded, stamped{seq: seq, id: id})
		recordMu.Unlock()
		return id
	}

	var wg sync.WaitGroup
	perGoroutineIDs := make([][]string, goroutines)
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			ids := make([]string, perGoroutine)
			for i := 0; i < perGoroutine; i++ {
				ids[i] = mintAndRecord()
			}
			perGoroutineIDs[g] = ids
		}(g)
	}
	wg.Wait()

	// (a) zero duplicates across the WHOLE run.
	seen := make(map[string]struct{}, goroutines*perGoroutine)
	for _, s := range recorded {
		if _, dup := seen[s.id]; dup {
			t.Fatalf("duplicate id minted: %q", s.id)
		}
		seen[s.id] = struct{}{}
	}
	if len(seen) != goroutines*perGoroutine {
		t.Fatalf("got %d unique ids, want %d", len(seen), goroutines*perGoroutine)
	}

	// (b) each goroutine's OWN sequence is strictly increasing.
	for g, ids := range perGoroutineIDs {
		for i := 1; i < len(ids); i++ {
			if ids[i-1] >= ids[i] {
				t.Fatalf("goroutine %d: ids[%d]=%q >= ids[%d]=%q — not strictly increasing", g, i-1, ids[i-1], i, ids[i])
			}
		}
	}

	// (c) the lock's own real mint order (seq, assigned ATOMICALLY
	// with the id under the SAME monoMu critical section — see
	// newWithSeq) agrees with the ids' own lexicographic order: sort
	// by seq, then check ids come out non-decreasing (strictly
	// increasing, since (a) already proved no duplicates).
	sort.Slice(recorded, func(i, j int) bool { return recorded[i].seq < recorded[j].seq })
	for i := 1; i < len(recorded); i++ {
		if recorded[i-1].id >= recorded[i].id {
			t.Fatalf("mint order and lexicographic order disagree at seq %d/%d: %q (seq %d) >= %q (seq %d)",
				recorded[i-1].seq, recorded[i].seq, recorded[i-1].id, recorded[i-1].seq, recorded[i].id, recorded[i].seq)
		}
	}
}

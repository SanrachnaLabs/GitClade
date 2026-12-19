package engine

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"math/rand"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

func randomSHA(rng *rand.Rand) string {
	const hexDigits = "0123456789abcdef"
	b := make([]byte, 40)
	for i := range b {
		b[i] = hexDigits[rng.Intn(16)]
	}
	return string(b)
}

func headRef(i int) string { return fmt.Sprintf("refs/heads/projects/apps/p%04d/_b/main", i) }

// randomRefs makes n branch heads and a few tombstones, sorted by name.
func randomRefs(rng *rand.Rand, n int) []git.FeedRef {
	var refs []git.FeedRef
	for i := 0; i < n; i++ {
		refs = append(refs, git.FeedRef{Name: headRef(i), SHA: randomSHA(rng)})
		if i%7 == 0 {
			refs = append(refs, git.FeedRef{Name: fmt.Sprintf("refs/clade/deleted/apps/p%04d/_b/main/%d", i, 1000+i), SHA: randomSHA(rng)})
		}
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Name < refs[j].Name })
	return refs
}

// mutate changes, removes and adds a few refs, tombstones included.
func mutate(rng *rand.Rand, refs []git.FeedRef) []git.FeedRef {
	out := append([]git.FeedRef(nil), refs...)
	for k := rng.Intn(4) + 1; k > 0; k-- {
		switch op := rng.Intn(5); {
		case op <= 1 && len(out) > 0: // a branch moves
			out[rng.Intn(len(out))].SHA = randomSHA(rng)
		case op == 2 && len(out) > 1: // a ref disappears
			i := rng.Intn(len(out))
			out = append(out[:i], out[i+1:]...)
		case op == 3: // a branch appears
			out = append(out, git.FeedRef{Name: headRef(10000 + rng.Intn(100000)), SHA: randomSHA(rng)})
		default: // a deletion leaves a tombstone
			out = append(out, git.FeedRef{Name: fmt.Sprintf("refs/clade/deleted/apps/q%d/_b/main/%d", rng.Intn(1000000), rng.Int63n(1<<40)), SHA: randomSHA(rng)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	// Drop duplicate names the random additions may have made.
	dedup := out[:0]
	for i, r := range out {
		if i == 0 || r.Name != out[i-1].Name {
			dedup = append(dedup, r)
		}
	}
	return dedup
}

func saveState(t *testing.T, s *Store, refs []git.FeedRef, base *feedState) *feedState {
	t.Helper()
	id, content := encodeSnapshot(refs)
	if err := s.saveSnapshot(context.Background(), id, content, refs, base); err != nil {
		t.Fatal(err)
	}
	got, err := s.loadSnapshot(id)
	if err != nil {
		t.Fatalf("load %s: %v", id, err)
	}
	if want := sortedFeedRefs(refs); !reflect.DeepEqual(got.refs, want) && !(len(got.refs) == 0 && len(want) == 0) {
		t.Fatalf("state %s rebuilt wrong:\n got %d refs\nwant %d refs", id, len(got.refs), len(want))
	}
	return got
}

func isDeltaFile(t *testing.T, s *Store, id string) bool {
	t.Helper()
	data, err := os.ReadFile(s.snapshotPath(id))
	if err != nil {
		t.Fatal(err)
	}
	return bytes.HasPrefix(data, []byte(deltaHeaderPrefix))
}

func chainOf(t *testing.T, s *Store, id string) []string {
	t.Helper()
	sn, err := s.loadSnapshot(id)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(sn.chain))
	for i, link := range sn.chain {
		ids[i] = link.id
	}
	return ids
}

// Deltas must give back exactly the refs they were made from, whatever the
// base: random changes, deletions and tombstones, against the previous state
// or an older one, with short chains so full snapshots recur.
func TestSnapshotDeltasReconstructExactly(t *testing.T) {
	for seed := int64(1); seed <= 3; seed++ {
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed))
			s := projectStore(t)
			s.snapshotTuning = &snapshotTuning{maxChain: 5, minFullBytes: 0, capBytes: 1 << 40}
			states := []*feedState{saveState(t, s, randomRefs(rng, 150), nil)}
			deltas, fulls := 0, 1
			for round := 0; round < 250; round++ {
				base := states[len(states)-1]
				if rng.Intn(4) == 0 { // a cursor from earlier
					base = states[rng.Intn(len(states))]
				}
				next := mutate(rng, base.refs)
				state := saveState(t, s, next, base)
				if state.id == base.id {
					continue
				}
				if state.depth() > 5 {
					t.Fatalf("chain of %d files exceeds the limit", len(state.chain))
				}
				if isDeltaFile(t, s, state.id) {
					deltas++
				} else {
					fulls++
				}
				states = append(states, state)
			}
			if deltas < 100 || fulls < 5 {
				t.Fatalf("%d deltas and %d fulls: the test is not exercising both", deltas, fulls)
			}
			// Every cursor ever handed out still reads back, after all the rest.
			for _, st := range states {
				again, err := s.loadSnapshot(st.id)
				if err != nil || !reflect.DeepEqual(again.refs, st.refs) {
					t.Fatalf("state %s changed or broke: %v", st.id, err)
				}
			}
		})
	}
}

// A state can empty out and refill: the delta of everything removed is valid.
func TestSnapshotDeltaToAnEmptyAndBack(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	s := projectStore(t)
	s.snapshotTuning = &snapshotTuning{maxChain: 4, minFullBytes: 0, capBytes: 1 << 40}
	full := saveState(t, s, randomRefs(rng, 20), nil)
	empty := saveState(t, s, nil, full)
	back := saveState(t, s, full.refs, empty)
	if back.id != full.id || len(empty.refs) != 0 {
		t.Fatalf("empty = %v, back = %s want %s", empty.refs, back.id, full.id)
	}
}

func TestSnapshotsAreFullWhenADeltaWouldNotPay(t *testing.T) {
	rng := rand.New(rand.NewSource(9))
	s := projectStore(t) // default tuning
	small := saveState(t, s, randomRefs(rng, 10), nil)
	if next := saveState(t, s, mutate(rng, small.refs), small); isDeltaFile(t, s, next.id) {
		t.Fatal("a tiny state was stored as a delta")
	}
	big := saveState(t, s, randomRefs(rng, 400), nil)
	one := saveState(t, s, mutate(rng, big.refs), big)
	if !isDeltaFile(t, s, one.id) {
		t.Fatal("a one-change state was stored in full")
	}
	// Most of the refs moved: the delta is as big as the state.
	moved := append([]git.FeedRef(nil), big.refs...)
	for i := range moved {
		if i%2 == 0 {
			moved[i].SHA = randomSHA(rng)
		}
	}
	if half := saveState(t, s, moved, big); isDeltaFile(t, s, half.id) {
		t.Fatal("a state with half its refs changed was stored as a delta")
	}
	// The chain is capped, so a long run of single changes is full now and then.
	cur, depthSeen, fulls := one, 0, 0
	for i := 0; i < 3*DefaultSnapshotChain; i++ {
		cur = saveState(t, s, mutate(rng, cur.refs), cur)
		depthSeen = max(depthSeen, cur.depth())
		if !isDeltaFile(t, s, cur.id) {
			fulls++
		}
	}
	if depthSeen != DefaultSnapshotChain || fulls < 2 {
		t.Fatalf("deepest chain %d, %d full snapshots in %d states", depthSeen, fulls, 3*DefaultSnapshotChain)
	}
}

func expiredWith(t *testing.T, s *Store, id, text string) {
	t.Helper()
	_, err := s.Changes(context.Background(), ChangesOptions{Since: id})
	if clierr.From(err).Code != clierr.CursorExpired {
		t.Fatalf("cursor %s: err = %v, want CURSOR_EXPIRED", id[:8], err)
	}
	if !strings.Contains(err.Error()+strings.Join(clierr.From(err).Details, " "), text) {
		t.Fatalf("cursor %s: error %q lacks %q", id[:8], err, text)
	}
}

// Whatever happens to a link, the cursor expires; it never answers wrongly.
func TestSnapshotBrokenChainExpiresTheCursor(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	build := func(t *testing.T) (*Store, []*feedState) {
		s := projectStore(t)
		states := []*feedState{saveState(t, s, randomRefs(rng, 300), nil)}
		for i := 0; i < 3; i++ {
			next := saveState(t, s, mutate(rng, states[i].refs), states[i])
			if !isDeltaFile(t, s, next.id) {
				t.Fatal("expected a delta")
			}
			states = append(states, next)
		}
		return s, states
	}
	gz := func(content string) []byte {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		w.Write([]byte(content))
		w.Close()
		return buf.Bytes()
	}

	t.Run("base gone", func(t *testing.T) {
		s, st := build(t)
		os.Remove(s.snapshotPath(st[0].id))
		for _, id := range []string{st[1].id, st[3].id} {
			expiredWith(t, s, id, "which is gone")
		}
	})
	t.Run("middle link gone", func(t *testing.T) {
		s, st := build(t)
		os.Remove(s.snapshotPath(st[1].id))
		expiredWith(t, s, st[3].id, st[1].id)
		// Links below the gap still work.
		if _, err := s.readSnapshot(st[0].id); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("middle link garbage", func(t *testing.T) {
		s, st := build(t)
		os.WriteFile(s.snapshotPath(st[2].id), append([]byte(deltaHeaderPrefix+st[1].id+"\n"), "not gzip"...), 0644)
		expiredWith(t, s, st[3].id, "gzip")
	})
	t.Run("middle link swapped for another valid delta", func(t *testing.T) {
		s, st := build(t)
		other := saveState(t, s, mutate(rng, st[0].refs), st[0])
		data, _ := os.ReadFile(s.snapshotPath(other.id))
		// Same shape, different content, and under a base that fits: the
		// rebuilt state can only fail the hash.
		os.WriteFile(s.snapshotPath(st[2].id), bytes.Replace(data, []byte(st[0].id), []byte(st[1].id), 1), 0644)
		expiredWith(t, s, st[3].id, "does not match")
		expiredWith(t, s, st[2].id, "does not match")
	})
	t.Run("base replaced by another valid full snapshot", func(t *testing.T) {
		s, st := build(t)
		_, content := encodeSnapshot(mutate(rng, st[0].refs))
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		w.Write(content)
		w.Close()
		os.WriteFile(s.snapshotPath(st[0].id), buf.Bytes(), 0644)
		expiredWith(t, s, st[0].id, "does not match")
		expiredWith(t, s, st[2].id, "does not match")
	})
	t.Run("bad delta line", func(t *testing.T) {
		s, st := build(t)
		os.WriteFile(s.snapshotPath(st[1].id), append([]byte(deltaHeaderPrefix+st[0].id+"\n"), gz("?refs/heads/x oops\n")...), 0644)
		expiredWith(t, s, st[1].id, "bad delta line")
	})
	t.Run("bad header", func(t *testing.T) {
		s, st := build(t)
		os.WriteFile(s.snapshotPath(st[1].id), []byte(deltaHeaderPrefix+"zzz\n"), 0644)
		expiredWith(t, s, st[1].id, "bad base")
	})
	t.Run("loop", func(t *testing.T) {
		s, st := build(t)
		os.WriteFile(s.snapshotPath(st[1].id), append([]byte(deltaHeaderPrefix+st[1].id+"\n"), gz("")...), 0644)
		expiredWith(t, s, st[1].id, "loops")
	})
}

func TestSnapshotValidatesAnIntermediateStateBeforeApplyingLaterDeltas(t *testing.T) {
	rng := rand.New(rand.NewSource(16))
	s := projectStore(t)
	base := saveState(t, s, randomRefs(rng, 100), nil)
	refs := append([]git.FeedRef(nil), base.refs...)
	refs[0].SHA = randomSHA(rng)
	middle := saveState(t, s, refs, base)
	refs[0].SHA = randomSHA(rng)
	tip := saveState(t, s, refs, middle)

	// The later delta overwrites the damaged ref, so comparing only the tip's
	// hash would accept this chain.
	if err := s.writeSnapshot(s.snapshotPath(middle.id), deltaHeaderPrefix+base.id+"\n", nil); err != nil {
		t.Fatal(err)
	}
	expiredWith(t, s, tip.id, middle.id)
	if issues := verifySnapshotIssues(t, s); len(issues) != 2 {
		t.Fatalf("verify reported %d issues, want 2: %+v", len(issues), issues)
	}
	repaired := saveState(t, s, tip.refs, nil)
	if repaired.id != tip.id || repaired.depth() != 0 {
		t.Fatalf("repair returned %s at depth %d", repaired.id, repaired.depth())
	}
}

func TestSaveSnapshotAfterEvictionRevalidatesItsBase(t *testing.T) {
	s, ids := chainStore(t)
	full, err := s.loadSnapshot(ids[0])
	if err != nil {
		t.Fatal(err)
	}
	tip, err := s.loadSnapshot(ids[3])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pruneSnapshots(context.Background(), time.Time{}, 1); err != nil {
		t.Fatal(err)
	}

	// A poll might have read this base before maintain took the lock.
	// Recreating an old state must not depend on any of the evicted files.
	recreated := saveState(t, s, full.refs, tip)
	if recreated.id != full.id || recreated.depth() != 0 {
		t.Fatalf("recreated %s at depth %d", recreated.id, recreated.depth())
	}
}

func TestConcurrentSnapshotWritersAndEvictionKeepDependencies(t *testing.T) {
	s, ids := chainStore(t)
	states := make([]*feedState, len(ids))
	for i, id := range ids {
		var err error
		states[i], err = s.loadSnapshot(id)
		if err != nil {
			t.Fatal(err)
		}
	}
	total, _ := snapshotBytes(t, s)
	ctx := context.Background()
	const rounds = 30
	const writers = 3
	start := make(chan struct{})
	done := make(chan error, writers+1)
	for w := 0; w < writers; w++ {
		go func(offset int) {
			<-start
			for i := 0; i < rounds; i++ {
				state := states[(i+offset)%len(states)]
				base := states[(i+offset+1)%len(states)]
				_, content := encodeSnapshot(state.refs)
				if err := s.saveSnapshot(ctx, state.id, content, state.refs, base); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}(w)
	}
	go func() {
		<-start
		for i := 0; i < rounds; i++ {
			if _, err := s.pruneSnapshots(ctx, time.Time{}, total/2); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	close(start)
	for i := 0; i < writers+1; i++ {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if issues := verifySnapshotIssues(t, s); len(issues) != 0 {
		t.Fatalf("concurrent snapshot activity left unusable files: %+v", issues)
	}
}

func snapshotBytes(t *testing.T, s *Store) (total int64, count int) {
	t.Helper()
	entries, err := os.ReadDir(s.changesDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		total += info.Size()
		count++
	}
	return total, count
}

func verifySnapshotIssues(t *testing.T, s *Store) []Issue {
	t.Helper()
	result, err := s.Verify(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	var found []Issue
	for _, issue := range result.Issues {
		if issue.Kind == IssueBadSnapshot {
			found = append(found, issue)
		}
	}
	return found
}

func TestVerifyReportsBrokenDeltaLinks(t *testing.T) {
	rng := rand.New(rand.NewSource(4))
	s := projectStore(t)
	states := []*feedState{saveState(t, s, randomRefs(rng, 300), nil)}
	for i := 0; i < 4; i++ {
		states = append(states, saveState(t, s, mutate(rng, states[i].refs), states[i]))
	}
	if got := verifySnapshotIssues(t, s); len(got) != 0 {
		t.Fatalf("good chain: %+v", got)
	}
	// A link that is gone: the delta on top of it is reported, naming the link.
	os.Remove(s.snapshotPath(states[2].id))
	got := verifySnapshotIssues(t, s)
	// The delta on the gap and the leaf above it, which no longer rebuilds.
	if len(got) != 2 || got[0].Severity != SeverityWarning || got[1].Severity != SeverityWarning ||
		!strings.Contains(got[0].Detail, states[2].id) || !strings.Contains(got[1].Detail, states[2].id) ||
		!strings.Contains(got[0].Detail+got[1].Detail, "CURSOR_EXPIRED") {
		t.Fatalf("missing link: %+v", got)
	}
	// Restore the file, then damage it in a way only the rebuilt hash shows.
	rebuilt := saveState(t, s, states[2].refs, states[1])
	if rebuilt.id != states[2].id || len(verifySnapshotIssues(t, s)) != 0 {
		t.Fatal("could not restore the link")
	}
	_, content := encodeSnapshot(mutate(rng, states[0].refs))
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	w.Write(content)
	w.Close()
	os.WriteFile(s.snapshotPath(states[0].id), buf.Bytes(), 0644)
	got = verifySnapshotIssues(t, s)
	if len(got) < 2 {
		t.Fatalf("a swapped base should show on itself and on the chain's leaf: %+v", got)
	}
	// A delta file that isn't gzip behind its header.
	os.WriteFile(s.snapshotPath(states[1].id), []byte(deltaHeaderPrefix+states[0].id+"\nnope"), 0644)
	found := false
	for _, issue := range verifySnapshotIssues(t, s) {
		found = found || strings.Contains(issue.Subject, states[1].id) && strings.Contains(issue.Detail, "gzip")
	}
	if !found {
		t.Fatal("a delta that is not gzip is not reported")
	}
}

// chainStore builds one chain A <- B <- C <- D and one lone full E, each file
// with its own time, ids named by the returned order.
func chainStore(t *testing.T) (s *Store, id [5]string) {
	t.Helper()
	rng := rand.New(rand.NewSource(8))
	s = projectStore(t)
	a := saveState(t, s, randomRefs(rng, 300), nil)
	b := saveState(t, s, mutate(rng, a.refs), a)
	c := saveState(t, s, mutate(rng, b.refs), b)
	d := saveState(t, s, mutate(rng, c.refs), c)
	e := saveState(t, s, randomRefs(rng, 300), nil)
	id = [5]string{a.id, b.id, c.id, d.id, e.id}
	for _, i := range id[1:4] {
		if !isDeltaFile(t, s, i) {
			t.Fatal("expected a delta")
		}
	}
	return s, id
}

func setAges(t *testing.T, s *Store, ids []string, ages ...time.Duration) {
	t.Helper()
	for i, id := range ids {
		when := time.Now().Add(-ages[i])
		if err := os.Chtimes(s.snapshotPath(id), when, when); err != nil {
			t.Fatal(err)
		}
	}
}

func exists(s *Store, id string) bool {
	_, err := os.Stat(s.snapshotPath(id))
	return err == nil
}

func TestSnapshotCapEvictsLeastRecentlyUsedAndKeepsChainsReadable(t *testing.T) {
	s, id := chainStore(t)
	hour := time.Hour
	// The chain's base is the oldest file, but its newest dependent is the
	// most recent: the base is as alive as that.
	setAges(t, s, id[:], 50*hour, 40*hour, 30*hour, 2*hour, 10*hour)
	size := func(i string) int64 {
		info, err := os.Stat(s.snapshotPath(i))
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	total, _ := snapshotBytes(t, s)
	eSize := size(id[4])
	// Room for everything but the lone full snapshot E, the oldest-used one.
	capBytes := total - eSize
	s.snapshotTuning = &snapshotTuning{maxChain: DefaultSnapshotChain, minFullBytes: defaultMinDeltaFullBytes, capBytes: capBytes}
	result, err := s.Maintain(context.Background(), false)
	if err != nil || result.SnapshotsRemoved != 1 || result.SnapshotBytesRemoved != eSize {
		t.Fatalf("maintain = %+v, %v", result, err)
	}
	if exists(s, id[4]) || !exists(s, id[0]) || !exists(s, id[3]) {
		t.Fatalf("E should go, the chain stay")
	}
	expiredWith(t, s, id[4], "gone")
	for _, i := range id[:4] {
		if _, err := s.readSnapshot(i); err != nil {
			t.Fatalf("chain member %s: %v", i[:8], err)
		}
	}

	// A tighter cap: the chain is next. It goes dependents first, so every
	// file left is still readable at each step; here it can only go whole.
	s.snapshotTuning.capBytes = 1
	result, err = s.Maintain(context.Background(), false)
	if err != nil || result.SnapshotsRemoved != 4 {
		t.Fatalf("maintain under a 1 byte cap = %+v, %v", result, err)
	}
	if _, count := snapshotBytes(t, s); count != 0 {
		t.Fatalf("%d files left", count)
	}
}

func TestSnapshotCapNeverStrandsADelta(t *testing.T) {
	// Eviction under a cap, one file at a time: after each, every cursor still
	// there reads, or is already expired; none reads wrongly.
	rng := rand.New(rand.NewSource(12))
	s := projectStore(t)
	var states []*feedState
	cur := saveState(t, s, randomRefs(rng, 200), nil)
	states = append(states, cur)
	for i := 0; i < 80; i++ {
		cur = saveState(t, s, mutate(rng, cur.refs), cur)
		states = append(states, cur)
	}
	// Spread the times so LRU order is not the creation order everywhere.
	var ids []string
	var ages []time.Duration
	for i, st := range states {
		ids = append(ids, st.id)
		ages = append(ages, time.Duration((i*37)%101+1)*time.Hour)
	}
	setAges(t, s, ids, ages...)
	total, _ := snapshotBytes(t, s)
	for _, capBytes := range []int64{total * 3 / 4, total / 2, total / 4, total / 10, 1} {
		if _, err := s.pruneSnapshots(context.Background(), time.Time{}, capBytes); err != nil {
			t.Fatal(err)
		}
		left, _ := snapshotBytes(t, s)
		if left > capBytes {
			t.Fatalf("cap %d: %d bytes left", capBytes, left)
		}
		for _, st := range states {
			sn, err := s.loadSnapshot(st.id)
			if err == nil && !reflect.DeepEqual(sn.refs, st.refs) {
				t.Fatalf("cap %d: %s reads wrongly", capBytes, st.id[:8])
			}
			if err != nil && exists(s, st.id) {
				t.Fatalf("cap %d: %s is kept but unreadable: %v", capBytes, st.id[:8], err)
			}
		}
	}
	if _, count := snapshotBytes(t, s); count != 0 {
		t.Fatalf("%d files left under a 1 byte cap", count)
	}
}

func TestSnapshotAgeRemovalKeepsABaseWhileADependentLives(t *testing.T) {
	s, id := chainStore(t)
	day := 24 * time.Hour
	// Chain A<-B<-C<-D: only D is recent. E is old.
	setAges(t, s, id[:], 20*day, 19*day, 18*day, 2*day, 9*day)
	result, err := s.Maintain(context.Background(), false)
	if err != nil || result.SnapshotsRemoved != 1 || exists(s, id[4]) {
		t.Fatalf("maintain = %+v, %v", result, err)
	}
	for _, i := range id[:4] {
		if _, err := s.readSnapshot(i); err != nil {
			t.Fatalf("%s: %v", i[:8], err)
		}
	}
	// Everything idle: the whole chain goes together.
	setAges(t, s, id[:4], 20*day, 19*day, 18*day, 9*day)
	result, err = s.Maintain(context.Background(), false)
	if err != nil || result.SnapshotsRemoved != 4 || result.SnapshotBytesRemoved == 0 {
		t.Fatalf("maintain = %+v, %v", result, err)
	}
}

func TestUsingACursorProtectsItsDependencies(t *testing.T) {
	s, id := chainStore(t)
	setAges(t, s, id[:], 20*time.Hour, 10*time.Hour, time.Hour, 30*time.Minute, time.Minute)
	if _, err := s.readSnapshot(id[3]); err != nil {
		t.Fatal(err)
	}
	total, _ := snapshotBytes(t, s)
	result, err := s.pruneSnapshots(context.Background(), time.Time{}, total-1)
	if err != nil || result.Removed != 1 || exists(s, id[4]) {
		t.Fatalf("more recently read chain should survive eviction: %+v, %v", result, err)
	}
	if _, err := s.readSnapshot(id[3]); err != nil {
		t.Fatal(err)
	}
}

// A poller that sees one change per poll leaves little behind. The polls here
// run through Changes on a real store, each against the cursor the last one
// returned, and every cursor still reads at the end.
func TestPollingOneChangeAtATimeStaysSmall(t *testing.T) {
	ctx := context.Background()
	s := projectStore(t)
	seed := createProject(t, s, "apps/seed", map[string]string{"file": "one\n"})
	other := commitFile(t, s, seed, "agent:builder-1", "two\n").Head
	var input strings.Builder
	const branches, polls = 400, 120
	for i := 0; i < branches; i++ {
		// Give each branch a distinct commit so the full snapshot has to
		// store distinct SHAs. Import them in one Git process.
		message := fmt.Sprintf("branch %d", i)
		fmt.Fprintf(&input, "commit refs/heads/projects/apps/b-%04d/_b/main\ncommitter Bench <bench@example.com> 1 +0000\ndata %d\n%s\nfrom %s\n\n",
			i, len(message), message, seed.Head)
	}
	if _, err := s.Executor().Run(ctx, []string{"fast-import", "--quiet"}, git.RunOptions{Stdin: strings.NewReader(input.String())}); err != nil {
		t.Fatal(git.Failure(err))
	}
	first := newCursor(t, s)
	cursor, cursors := first, []string{first}
	for i := 0; i < polls; i++ {
		ref := fmt.Sprintf("refs/heads/projects/apps/b-%04d/_b/main", i)
		if _, err := s.Executor().Run(ctx, []string{"update-ref", "-m", "clade commit agent:bench", ref, other}, git.RunOptions{}); err != nil {
			t.Fatal(git.Failure(err))
		}
		result, err := s.Changes(ctx, ChangesOptions{Since: cursor})
		if err != nil || len(result.Changes) != 1 {
			t.Fatalf("poll %d = %+v, %v", i, result, err)
		}
		cursor = result.Cursor
		cursors = append(cursors, cursor)
	}
	total, count := snapshotBytes(t, s)
	fullSize, _ := os.Stat(s.snapshotPath(first))
	t.Logf("%d polls on %d branches: %d files, %d bytes (a full snapshot is %d bytes; all full would be %d)", polls, branches, count, total, fullSize.Size(), fullSize.Size()*int64(polls+1))
	if count != polls+1 {
		t.Fatalf("%d files for %d states", count, polls+1)
	}
	// Stored in full every state would take polls x the size of the first; with
	// deltas it is a few full snapshots and a few hundred bytes a poll.
	if bound := fullSize.Size()*(polls/(DefaultSnapshotChain+1)+2) + polls*512; total > bound {
		t.Fatalf("%d polls took %d bytes in %d files (one full snapshot is %d): over %d", polls, total, count, fullSize.Size(), bound)
	}
	if total*5 > fullSize.Size()*int64(polls) {
		t.Fatalf("%d bytes is not much under %d states in full (%d)", total, polls, fullSize.Size()*int64(polls))
	}
	// Every cursor still names its exact state: polling from an old one finds
	// the same single-change diffs in order.
	for _, i := range []int{0, 1, polls / 2, polls - 2} {
		result, err := s.Changes(ctx, ChangesOptions{Since: cursors[i], AllBranches: true, Limit: 1000})
		if err != nil || len(result.Changes) != polls-i || result.Cursor != cursors[polls] {
			t.Fatalf("catching up from cursor %d: %d changes, %v", i, len(result.Changes), err)
		}
	}
	if got := verifySnapshotIssues(t, s); len(got) != 0 {
		t.Fatalf("verify: %+v", got)
	}
}

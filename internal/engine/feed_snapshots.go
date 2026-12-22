package engine

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

// Change-feed snapshots (roadmap spec 12). A snapshot is the sorted list of
// every watched ref and its value; its id, the cursor, is the SHA-256 of that
// list. Storing every state in full would cost about 280 KB per state at
// 10,000 branches, so a state that differs little from the one its poll started
// from is stored as a delta against it:
//
//	.store/changes/<id>.snap  either   gzip("<ref> <sha>\n" ...)            a full snapshot
//	                          or       "#clade-delta <base-id>\n" gzip(ops)  a delta
//
// The ops of a delta are sorted lines "+<ref> <sha>" (the ref is new or has a
// new value) and "-<ref>" (the ref is gone). A delta file starts with a plain
// text line so that maintain and verify can learn its base without
// decompressing anything; a full snapshot starts with gzip's magic bytes, and
// every snapshot written before deltas existed is one.
//
// A cursor is read by following base links down to a full snapshot. We check
// the full snapshot against its id, then apply and check each delta in turn.
// A missing, damaged or swapped link expires every cursor that depends on it.

const (
	deltaHeaderPrefix   = "#clade-delta "
	deltaHeaderMax      = len(deltaHeaderPrefix) + 64 + 1
	snapshotLockTimeout = 30 * time.Second

	// DefaultSnapshotChain is the longest chain of deltas above a full snapshot:
	// a cursor is read with at most this many small files besides the full one.
	DefaultSnapshotChain = 8
	// A state whose list is under this many bytes is always stored in full:
	// a delta would save nothing worth a chain.
	defaultMinDeltaFullBytes = 4096
	// A delta whose operations take more than a quarter of the full list is not
	// worth its chain either; the state is stored in full.
	deltaMaxPercent = 25
	// DefaultSnapshotCap bounds .store/changes: maintain (and a write that
	// stored a full snapshot) evicts the least recently used snapshots above it.
	DefaultSnapshotCap int64 = 256 << 20
)

// snapshotTuning holds the knobs of the snapshot store. Production uses the
// defaults; engine tests set Store.snapshotTuning to exercise the edges.
type snapshotTuning struct {
	maxChain     int
	minFullBytes int
	capBytes     int64
}

func (s *Store) tuning() snapshotTuning {
	if s.snapshotTuning != nil {
		return *s.snapshotTuning
	}
	return snapshotTuning{maxChain: DefaultSnapshotChain, minFullBytes: defaultMinDeltaFullBytes, capBytes: DefaultSnapshotCap}
}

// feedState is a state read back: its refs (sorted) and the ids of the files it
// stands on, itself first and a full snapshot last.
type feedState struct {
	id    string
	refs  []git.FeedRef
	chain []snapshotLink
}

type snapshotLink struct {
	id   string
	info os.FileInfo
}

func (sn *feedState) depth() int { return len(sn.chain) - 1 }

// deltaOp is one line of a delta; an empty sha removes the ref.
type deltaOp struct{ name, sha string }

// snapshotError is a snapshot that can't be read: gone (the file or one it
// depends on) or damaged. Both make the cursor expire.
type snapshotError struct {
	gone bool
	msg  string
}

func (e *snapshotError) Error() string { return e.msg }

func (s *Store) changesDir() string { return filepath.Join(s.Root, ".store", "changes") }

func (s *Store) snapshotPath(id string) string {
	return filepath.Join(s.changesDir(), id+snapshotSuffix)
}

func feedRefsSorted(refs []git.FeedRef) bool {
	return sort.SliceIsSorted(refs, func(i, j int) bool { return refs[i].Name < refs[j].Name })
}

func sortedFeedRefs(refs []git.FeedRef) []git.FeedRef {
	if feedRefsSorted(refs) {
		return refs
	}
	sorted := append([]git.FeedRef(nil), refs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	return sorted
}

// encodeSnapshot returns the sorted "<ref> <sha>" lines and their SHA-256,
// which is the cursor.
func encodeSnapshot(refs []git.FeedRef) (string, []byte) {
	content := appendSnapshotLines(nil, sortedFeedRefs(refs))
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:]), content
}

func appendSnapshotLines(content []byte, refs []git.FeedRef) []byte {
	size := 0
	for _, ref := range refs {
		size += len(ref.Name) + len(ref.SHA) + 2
	}
	content = slices.Grow(content, size)
	for _, ref := range refs {
		content = append(content, ref.Name...)
		content = append(content, ' ')
		content = append(content, ref.SHA...)
		content = append(content, '\n')
	}
	return content
}

func gunzipAll(data []byte) ([]byte, error) {
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("not gzip: %w", err)
	}
	defer reader.Close()
	content, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("bad gzip data: %w", err)
	}
	return content, nil
}

// parseFullLines reads the sorted "<ref> <sha>" lines of a full snapshot.
func parseFullLines(content []byte) ([]git.FeedRef, error) {
	if len(content) == 0 {
		return nil, nil
	}
	lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
	refs := make([]git.FeedRef, 0, len(lines))
	for _, line := range lines {
		name, sha, found := strings.Cut(line, " ")
		if !found || name == "" || !validFeedSHA(sha) {
			return nil, fmt.Errorf("bad line %q", line)
		}
		if len(refs) > 0 && refs[len(refs)-1].Name >= name {
			return nil, errors.New("lines are not sorted")
		}
		refs = append(refs, git.FeedRef{Name: name, SHA: sha})
	}
	return refs, nil
}

func validFeedSHA(sha string) bool { return isHex(sha) && (len(sha) == 40 || len(sha) == 64) }

// parseDeltaLines reads the sorted operations of a delta.
func parseDeltaLines(content []byte) ([]deltaOp, error) {
	var ops []deltaOp
	if len(content) == 0 {
		return ops, nil
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(content), "\n"), "\n") {
		var op deltaOp
		switch {
		case strings.HasPrefix(line, "-") && len(line) > 1 && !strings.Contains(line, " "):
			op.name = line[1:]
		case strings.HasPrefix(line, "+"):
			name, sha, found := strings.Cut(line[1:], " ")
			if !found || name == "" || !validFeedSHA(sha) {
				return nil, fmt.Errorf("bad delta line %q", line)
			}
			op = deltaOp{name, sha}
		default:
			return nil, fmt.Errorf("bad delta line %q", line)
		}
		if len(ops) > 0 && ops[len(ops)-1].name >= op.name {
			return nil, errors.New("delta lines are not sorted")
		}
		ops = append(ops, op)
	}
	return ops, nil
}

// splitSnapshot separates a delta file's header line from its gzip body.
// A file without the header is a full snapshot and comes back whole.
func splitSnapshot(data []byte) (base string, body []byte, isDelta bool, err error) {
	if !bytes.HasPrefix(data, []byte(deltaHeaderPrefix)) {
		return "", data, false, nil
	}
	end := bytes.IndexByte(data[:min(len(data), deltaHeaderMax)], '\n')
	if end < 0 {
		return "", nil, true, errors.New("delta header is not terminated")
	}
	base = string(data[len(deltaHeaderPrefix):end])
	if !cursorPattern.MatchString(base) {
		return "", nil, true, fmt.Errorf("delta names a bad base %q", base)
	}
	return base, data[end+1:], true, nil
}

// ParseSnapshot reads the bytes of a full snapshot file and checks them
// against the id in its name: gzip, then sorted "<ref> <sha>" lines hashing to
// the id. A delta file is refused here; the store reads those with its chain.
func ParseSnapshot(data []byte, id string) ([]git.FeedRef, error) {
	content, err := gunzipAll(data)
	if err != nil {
		return nil, err
	}
	if !snapshotMatches(content, id) {
		return nil, errors.New("content does not match its name")
	}
	return parseFullLines(content)
}

// loadSnapshot reads the state a cursor names, following delta links. It
// touches nothing. The error is a *snapshotError, or a store I/O failure.
func (s *Store) loadSnapshot(id string) (*feedState, error) {
	return s.loadSnapshotFrom(id, nil)
}

// loadSnapshotFrom can reuse a verified base. Callers supplying one must hold
// the snapshot lock and have checked that all its files still match.
func (s *Store) loadSnapshotFrom(id string, known *feedState) (*feedState, error) {
	maxChain := s.tuning().maxChain
	var chain []snapshotLink
	var deltas [][]deltaOp // tip first
	var refs []git.FeedRef
	var content []byte
	for cur := id; ; {
		if len(chain) > maxChain {
			return nil, &snapshotError{msg: fmt.Sprintf("its chain of deltas is longer than %d files", maxChain)}
		}
		if known != nil && cur == known.id {
			chain = append(chain, known.chain...)
			refs = known.refs
			break
		}
		path := s.snapshotPath(cur)
		data, info, err := readSnapshotFile(path)
		if errors.Is(err, os.ErrNotExist) {
			if cur == id {
				return nil, &snapshotError{gone: true, msg: "its snapshot is gone"}
			}
			return nil, &snapshotError{gone: true, msg: "it depends on the snapshot " + cur + ", which is gone"}
		}
		var damaged *snapshotError
		if errors.As(err, &damaged) {
			return nil, damaged
		}
		if err != nil {
			return nil, storeIOError("read change snapshot", path, err)
		}
		chain = append(chain, snapshotLink{id: cur, info: info})
		base, body, isDelta, err := splitSnapshot(data)
		if err != nil {
			return nil, &snapshotError{msg: err.Error()}
		}
		content, err = gunzipAll(body)
		if err != nil {
			return nil, &snapshotError{msg: err.Error()}
		}
		if isDelta {
			for _, link := range chain {
				if link.id == base {
					return nil, &snapshotError{msg: "the snapshot chain loops at " + base}
				}
			}
			ops, err := parseDeltaLines(content)
			if err != nil {
				return nil, &snapshotError{msg: err.Error()}
			}
			deltas = append(deltas, ops)
			cur = base
			continue
		}
		if !snapshotMatches(content, cur) {
			return nil, &snapshotError{msg: "snapshot " + cur + " content does not match its name"}
		}
		refs, err = parseFullLines(content)
		if err != nil {
			return nil, &snapshotError{msg: err.Error()}
		}
		break
	}
	if len(chain)-1 > maxChain {
		return nil, &snapshotError{msg: fmt.Sprintf("its chain of deltas is longer than %d files", maxChain)}
	}
	var merged [2][]git.FeedRef
	for i := len(deltas) - 1; i >= 0; i-- {
		merged[i%2] = mergeOps(merged[i%2][:0], refs, deltas[i])
		refs = merged[i%2]
		content = appendSnapshotLines(content[:0], refs)
		if !snapshotMatches(content, chain[i].id) {
			return nil, &snapshotError{msg: "snapshot " + chain[i].id + " rebuilt from its delta does not match its name"}
		}
	}
	return &feedState{id: id, refs: refs, chain: chain}, nil
}

func readSnapshotFile(path string) ([]byte, os.FileInfo, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, &snapshotError{msg: path + " is not a regular file"}
	}
	data, err := io.ReadAll(file)
	return data, info, err
}

func snapshotMatches(content []byte, id string) bool {
	sum := sha256.Sum256(content)
	var encoded [sha256.Size * 2]byte
	hex.Encode(encoded[:], sum[:])
	return string(encoded[:]) == id
}

func mergeOps(out, base []git.FeedRef, ops []deltaOp) []git.FeedRef {
	if cap(out) < len(base) {
		out = make([]git.FeedRef, 0, len(base)+len(ops))
	}
	i, j := 0, 0
	for i < len(base) || j < len(ops) {
		switch {
		case j == len(ops) || i < len(base) && base[i].Name < ops[j].name:
			out = append(out, base[i])
			i++
		case i == len(base) || ops[j].name < base[i].Name:
			if ops[j].sha != "" {
				out = append(out, git.FeedRef{Name: ops[j].name, SHA: ops[j].sha})
			}
			j++
		default:
			if ops[j].sha != "" {
				out = append(out, git.FeedRef{Name: base[i].Name, SHA: ops[j].sha})
			}
			i++
			j++
		}
	}
	return out
}

// readSnapshot loads the state a --since cursor names and marks it as used.
// Maintenance carries that timestamp through its dependencies.
func (s *Store) readSnapshot(id string) (*feedState, error) {
	sn, err := s.loadSnapshot(id)
	var bad *snapshotError
	if errors.As(err, &bad) {
		if bad.gone {
			return nil, cursorExpired(id, "is unknown or expired: "+bad.msg)
		}
		e := cursorExpired(id, "can't be used: its snapshot is damaged").(*clierr.Error)
		e.Details = []string{bad.msg}
		return nil, e
	}
	if err != nil {
		return nil, err
	}
	s.touchSnapshot(id)
	return sn, nil
}

// touchSnapshot records last use for age and LRU eviction. Updating only the
// cursor file is enough: its timestamp protects every base it depends on.
func (s *Store) touchSnapshot(id string) {
	now := time.Now()
	_ = os.Chtimes(s.snapshotPath(id), now, now)
}

// snapshotBase reads only the header of a snapshot file: the base it names
// (empty for a full snapshot, or a file too damaged to tell).
func snapshotBase(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, deltaHeaderMax)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return "", err
	}
	base, _, isDelta, perr := splitSnapshot(buf[:n])
	if !isDelta || perr != nil {
		return "", nil
	}
	return base, nil
}

// saveSnapshot returns once the id names a usable snapshot. Writers and
// eviction share a lock so a writer cannot add a child to a base being pruned
// or create a cycle by reusing a cursor that disappeared during the poll.
func (s *Store) saveSnapshot(ctx context.Context, id string, content []byte, refs []git.FeedRef, base *feedState) error {
	if base != nil && id == base.id && s.snapshotChainCurrent(base) {
		return nil // readSnapshot already validated and refreshed the chain
	}

	held, err := lock.Acquire(ctx, lock.SnapshotsPath(s.Root), lock.Exclusive, snapshotLockTimeout)
	if err != nil {
		return err
	}
	defer held.Release()

	var current *feedState
	if base != nil && s.snapshotChainCurrent(base) {
		current = base
	}
	_, err = s.loadSnapshotFrom(id, current)
	if err == nil {
		s.touchSnapshot(id)
		return nil
	}
	var unusable *snapshotError
	if !errors.As(err, &unusable) {
		return err
	}

	tune := s.tuning()
	header, body := "", content
	// Recheck the complete base while eviction is excluded. A broken existing
	// snapshot is repaired in full so its former descendants cannot form a cycle.
	if unusable.gone && current != nil && current.depth() < tune.maxChain && len(content) >= tune.minFullBytes {
		ops := encodeDelta(current.refs, sortedFeedRefs(refs))
		if len(ops)*100 <= len(content)*deltaMaxPercent {
			header, body = deltaHeaderPrefix+current.id+"\n", ops
		}
	}
	if err := s.writeSnapshot(s.snapshotPath(id), header, body); err != nil {
		return err
	}
	if header == "" {
		s.enforceSnapshotCap(ctx, id)
	}
	return nil
}

func (s *Store) snapshotChainCurrent(state *feedState) bool {
	for _, link := range state.chain {
		info, err := os.Stat(s.snapshotPath(link.id))
		if err != nil || !os.SameFile(link.info, info) || link.info.Size() != info.Size() {
			return false
		}
	}
	return true
}

func encodeDelta(old, now []git.FeedRef) []byte {
	var out bytes.Buffer
	for _, d := range diffRefs(old, now) {
		if d.new == "" {
			out.WriteString("-" + d.ref + "\n")
		} else {
			out.WriteString("+" + d.ref + " " + d.new + "\n")
		}
	}
	return out.Bytes()
}

// writeSnapshot writes the file: temp file, fsync, rename, so a reader never
// sees half a file. header is plain text before the gzip body (deltas only).
func (s *Store) writeSnapshot(path, header string, body []byte) (err error) {
	if err := os.MkdirAll(s.changesDir(), 0755); err != nil {
		return storeIOError("create change snapshot directory", s.changesDir(), err)
	}
	tmpDir := filepath.Join(s.Root, ".store", "tmp")
	tmp, err := os.CreateTemp(tmpDir, "snapshot-")
	if err != nil {
		return storeIOError("create change snapshot", tmpDir, err)
	}
	defer func() {
		if err != nil {
			os.Remove(tmp.Name())
		}
	}()
	if header != "" {
		_, err = tmp.WriteString(header)
	}
	// A zero header time keeps the bytes the same for the same content.
	zip := gzip.NewWriter(tmp)
	if err == nil {
		_, err = zip.Write(body)
	}
	if err == nil {
		err = zip.Close()
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0644)
	}
	if err != nil {
		return storeIOError("write change snapshot", tmp.Name(), err)
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return storeIOError("save change snapshot", path, err)
	}
	// Make the rename durable before a cursor naming it is handed out.
	if dir, openErr := os.Open(s.changesDir()); openErr == nil {
		_ = dir.Sync()
		dir.Close()
	}
	return nil
}

// --- removal -----------------------------------------------------------

// snapshotNode is one file of the folder, for deciding what to remove.
type snapshotNode struct {
	id     string
	size   int64
	mtime  time.Time
	parent string // id of the base, if it is a delta
	// used is when the file or anything standing on it was last used: a base
	// is as alive as its newest dependent, since removing it would break that.
	used  time.Time
	depth int
}

// scanSnapshots lists the .snap files with their size, time and base.
func (s *Store) scanSnapshots(ctx context.Context) (map[string]*snapshotNode, int64, error) {
	entries, err := os.ReadDir(s.changesDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, storeIOError("read change snapshots", s.changesDir(), err)
	}
	nodes := make(map[string]*snapshotNode, len(entries))
	var total int64
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		id, ok := strings.CutSuffix(entry.Name(), snapshotSuffix)
		if !ok || entry.IsDir() {
			continue
		}
		path := filepath.Join(s.changesDir(), entry.Name())
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, 0, storeIOError("inspect change snapshot", path, err)
		}
		parent, err := snapshotBase(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		// A file that can't be read names no base here, but it still ages out.
		if err != nil && !errors.Is(err, os.ErrPermission) {
			return nil, 0, storeIOError("read change snapshot", path, err)
		}
		nodes[id] = &snapshotNode{id: id, size: info.Size(), mtime: info.ModTime(), parent: parent, used: info.ModTime()}
		total += info.Size()
	}
	// Walk each delta's chain upward; the guard keeps a loop in damaged files
	// from running forever.
	walk := s.tuning().maxChain
	for _, n := range nodes {
		steps := 0
		for p := nodes[n.parent]; p != nil && steps < walk; p = nodes[p.parent] {
			if n.mtime.After(p.used) {
				p.used = n.mtime
			}
			steps++
			n.depth = steps
		}
	}
	return nodes, total, nil
}

// SnapshotPrune is what a removal pass did.
type snapshotPrune struct {
	Removed int
	Bytes   int64
	// Notes name the files that couldn't be removed.
	Notes []string
}

// pruneSnapshots serializes eviction with writers. The lock is limited to
// snapshot files; it is never held while running Git.
func (s *Store) pruneSnapshots(ctx context.Context, cutoff time.Time, capBytes int64) (snapshotPrune, error) {
	held, err := lock.Acquire(ctx, lock.SnapshotsPath(s.Root), lock.Exclusive, snapshotLockTimeout)
	if err != nil {
		return snapshotPrune{}, err
	}
	defer held.Release()
	return s.pruneSnapshotFiles(ctx, cutoff, capBytes, "")
}

// pruneSnapshotFiles removes idle snapshots and then the least recently used
// until the folder is within capBytes. The only protected file is the freshly
// written full snapshot, if there is one.
func (s *Store) pruneSnapshotFiles(ctx context.Context, cutoff time.Time, capBytes int64, keep string) (snapshotPrune, error) {
	nodes, total, err := s.scanSnapshots(ctx)
	if err != nil || len(nodes) == 0 || cutoff.IsZero() && (capBytes <= 0 || total <= capBytes) {
		return snapshotPrune{}, err
	}

	order := make([]*snapshotNode, 0, len(nodes))
	for _, n := range nodes {
		order = append(order, n)
	}
	// A dependent's use counts toward its base's use. When tied, remove
	// dependents first, even if the pass is canceled partway through.
	sort.Slice(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if !a.used.Equal(b.used) {
			return a.used.Before(b.used)
		}
		if a.depth != b.depth {
			return a.depth > b.depth
		}
		return a.id < b.id
	})
	var result snapshotPrune
	for _, n := range order {
		if (cutoff.IsZero() || !n.used.Before(cutoff)) && (capBytes <= 0 || total <= capBytes) {
			break
		}
		if n.id == keep {
			continue
		}
		if err := ctx.Err(); err != nil {
			return result, err
		}
		path := s.snapshotPath(n.id)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			// One stuck file must not stop the rest of the cleanup.
			result.Notes = append(result.Notes, fmt.Sprintf("could not remove change snapshot: %v", err))
			continue
		}
		result.Removed++
		result.Bytes += n.size
		total -= n.size
	}
	return result, nil
}

// enforceSnapshotCap is the cheap check a write makes after storing a full
// snapshot: sum the folder, and evict only if it is over the cap. Best effort:
// maintain is the backstop, so errors are dropped.
func (s *Store) enforceSnapshotCap(ctx context.Context, keep string) {
	capBytes := s.tuning().capBytes
	if capBytes <= 0 {
		return
	}
	entries, err := os.ReadDir(s.changesDir())
	if err != nil {
		return
	}
	var total int64
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil && !entry.IsDir() && strings.HasSuffix(entry.Name(), snapshotSuffix) {
			total += info.Size()
		}
	}
	if total > capBytes {
		_, _ = s.pruneSnapshotFiles(ctx, time.Time{}, capBytes, keep)
	}
}

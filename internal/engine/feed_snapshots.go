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
	"sort"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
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
// A cursor is read by following base links down to a full snapshot, applying
// the deltas, and checking the SHA-256 of the result against the id. The id
// check covers every link: a missing, damaged or swapped link can only make the
// cursor expire, never give a wrong answer.

const (
	deltaHeaderPrefix = "#clade-delta "
	deltaHeaderMax    = len(deltaHeaderPrefix) + 64 + 1

	// DefaultSnapshotChain is the longest chain of deltas above a full snapshot:
	// a cursor is read with at most this many small files besides the full one.
	DefaultSnapshotChain = 32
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
	chain []string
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
	sorted := sortedFeedRefs(refs)
	var content bytes.Buffer
	for _, r := range sorted {
		content.WriteString(r.Name)
		content.WriteByte(' ')
		content.WriteString(r.SHA)
		content.WriteByte('\n')
	}
	sum := sha256.Sum256(content.Bytes())
	return hex.EncodeToString(sum[:]), content.Bytes()
}

func gunzipAll(data []byte) ([]byte, error) {
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("not gzip: %w", err)
	}
	content, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("bad gzip data: %w", err)
	}
	return content, nil
}

// parseFullLines reads the sorted "<ref> <sha>" lines of a full snapshot.
func parseFullLines(content []byte) ([]git.FeedRef, error) {
	var refs []git.FeedRef
	if len(content) == 0 {
		return refs, nil
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(content), "\n"), "\n") {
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
	if sum := sha256.Sum256(content); hex.EncodeToString(sum[:]) != id {
		return nil, errors.New("content does not match its name")
	}
	return parseFullLines(content)
}

// loadSnapshot reads the state a cursor names, following delta links. It
// touches nothing. The error is a *snapshotError, or a store I/O failure.
func (s *Store) loadSnapshot(id string) (*feedState, error) {
	maxChain := 2*s.tuning().maxChain + 2 // reads tolerate more than writes make
	var chain []string
	var deltas [][]deltaOp // tip first
	for cur := id; ; {
		if len(chain) > maxChain {
			return nil, &snapshotError{msg: fmt.Sprintf("its chain of deltas is longer than %d files", maxChain)}
		}
		path := s.snapshotPath(cur)
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			if cur == id {
				return nil, &snapshotError{gone: true, msg: "its snapshot is gone"}
			}
			return nil, &snapshotError{gone: true, msg: "it depends on the snapshot " + cur + ", which is gone"}
		}
		if err != nil {
			return nil, storeIOError("read change snapshot", path, err)
		}
		chain = append(chain, cur)
		base, body, isDelta, err := splitSnapshot(data)
		if err != nil {
			return nil, &snapshotError{msg: err.Error()}
		}
		content, err := gunzipAll(body)
		if err != nil {
			return nil, &snapshotError{msg: err.Error()}
		}
		if isDelta {
			ops, err := parseDeltaLines(content)
			if err != nil {
				return nil, &snapshotError{msg: err.Error()}
			}
			deltas = append(deltas, ops)
			cur = base
			continue
		}
		refs, err := parseFullLines(content)
		if err != nil {
			return nil, &snapshotError{msg: err.Error()}
		}
		if len(deltas) == 0 {
			if sum := sha256.Sum256(content); hex.EncodeToString(sum[:]) != id {
				return nil, &snapshotError{msg: "content does not match its name"}
			}
			return &feedState{id: id, refs: refs, chain: chain}, nil
		}
		refs = applyDeltas(refs, deltas)
		if rebuilt, _ := encodeSnapshot(refs); rebuilt != id {
			return nil, &snapshotError{msg: "the state rebuilt from its chain of deltas does not match its name"}
		}
		return &feedState{id: id, refs: refs, chain: chain}, nil
	}
}

// applyDeltas applies deltas, given newest first, to the sorted refs of the
// full snapshot under them.
func applyDeltas(base []git.FeedRef, deltas [][]deltaOp) []git.FeedRef {
	if len(deltas) == 1 {
		return mergeOps(base, deltas[0])
	}
	overlay := map[string]string{}
	for i := len(deltas) - 1; i >= 0; i-- {
		for _, op := range deltas[i] {
			overlay[op.name] = op.sha
		}
	}
	ops := make([]deltaOp, 0, len(overlay))
	for name, sha := range overlay {
		ops = append(ops, deltaOp{name, sha})
	}
	sort.Slice(ops, func(i, j int) bool { return ops[i].name < ops[j].name })
	return mergeOps(base, ops)
}

func mergeOps(base []git.FeedRef, ops []deltaOp) []git.FeedRef {
	out := make([]git.FeedRef, 0, len(base)+len(ops))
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

// readSnapshot loads the state a --since cursor names and marks every file it
// stands on as in use. A snapshot that is gone or damaged is CURSOR_EXPIRED.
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
	for _, link := range sn.chain {
		s.touchSnapshot(link)
	}
	return sn, nil
}

// touchSnapshot marks a snapshot as in use, so maintain's seven days count
// from the last poll that used it and a quiet store can't lose its cursor.
// It writes at most once an hour; a failure only shortens the cursor's life.
func (s *Store) touchSnapshot(id string) {
	path := s.snapshotPath(id)
	if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) > snapshotTouchAfter {
		now := time.Now()
		_ = os.Chtimes(path, now, now)
	}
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

// saveSnapshot stores the state unless a usable file for it exists. refs and
// content are the state and its encoding (from encodeSnapshot); base is the
// state the poll started from, which the file is stored against when that is
// worth it. It reports whether a full snapshot was written.
func (s *Store) saveSnapshot(ctx context.Context, id string, content []byte, refs []git.FeedRef, base *feedState) error {
	path := s.snapshotPath(id)
	if info, err := os.Stat(path); err == nil {
		usable := true
		if parent, err := snapshotBase(path); err == nil && parent != "" {
			_, statErr := os.Stat(s.snapshotPath(parent))
			usable = statErr == nil
		}
		if usable {
			if time.Since(info.ModTime()) > snapshotTouchAfter {
				now := time.Now()
				if err := os.Chtimes(path, now, now); errors.Is(err, os.ErrNotExist) {
					usable = false // maintain removed it just now
				}
			}
			if usable {
				return nil
			}
		}
	}
	tune := s.tuning()
	header, body := "", content
	if base != nil && base.depth() < tune.maxChain && len(content) >= tune.minFullBytes {
		if _, err := os.Stat(s.snapshotPath(base.id)); err == nil {
			ops := encodeDelta(base.refs, sortedFeedRefs(refs))
			if len(ops)*100 <= len(content)*deltaMaxPercent {
				header, body = deltaHeaderPrefix+base.id+"\n", ops
			}
		}
	}
	if err := s.writeSnapshot(path, header, body); err != nil {
		return err
	}
	if header == "" {
		// A full snapshot is the moment the folder may have grown past its cap;
		// look at it now rather than only at maintain. Never at the new cursor.
		keep := []string{id}
		if base != nil {
			keep = append(keep, base.chain...)
		}
		s.enforceSnapshotCap(ctx, keep)
	}
	return nil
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
		if err != nil {
			return nil, 0, storeIOError("read change snapshot", path, err)
		}
		nodes[id] = &snapshotNode{id: id, size: info.Size(), mtime: info.ModTime(), parent: parent, used: info.ModTime()}
		total += info.Size()
	}
	// Walk each delta's chain upward; the guard keeps a loop in damaged files
	// from running forever.
	walk := 2*s.tuning().maxChain + 2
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
}

// pruneSnapshots removes snapshots last used before cutoff (a zero cutoff
// removes none by age), then the least recently used until the folder is within
// capBytes (zero or less: no cap). A base stays as long as anything standing on
// it does, and ids in keep (and what they stand on) are never removed.
func (s *Store) pruneSnapshots(ctx context.Context, cutoff time.Time, capBytes int64, keep []string) (snapshotPrune, error) {
	nodes, total, err := s.scanSnapshots(ctx)
	if err != nil || len(nodes) == 0 {
		return snapshotPrune{}, err
	}
	protected := map[string]bool{}
	for _, id := range keep {
		for steps := 0; id != "" && !protected[id] && steps < 2*s.tuning().maxChain+2; steps++ {
			protected[id] = true
			if n := nodes[id]; n != nil {
				id = n.parent
			} else {
				break
			}
		}
	}
	var result snapshotPrune
	remove := func(n *snapshotNode) error {
		path := s.snapshotPath(n.id)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return storeIOError("remove change snapshot", path, err)
		}
		result.Removed++
		result.Bytes += n.size
		total -= n.size
		delete(nodes, n.id)
		return nil
	}
	var rest []*snapshotNode
	for _, n := range nodes {
		if !cutoff.IsZero() && n.used.Before(cutoff) && !protected[n.id] {
			continue
		}
		rest = append(rest, n)
	}
	if !cutoff.IsZero() {
		for _, n := range nodes {
			if n.used.Before(cutoff) && !protected[n.id] {
				if err := ctx.Err(); err != nil {
					return result, err
				}
				if err := remove(n); err != nil {
					return result, err
				}
			}
		}
	}
	if capBytes <= 0 || total <= capBytes {
		return result, nil
	}
	// Least recently used first; among equals the dependents go before their
	// bases, which is what keeps every remaining delta readable.
	sort.Slice(rest, func(i, j int) bool {
		a, b := rest[i], rest[j]
		if !a.used.Equal(b.used) {
			return a.used.Before(b.used)
		}
		if a.depth != b.depth {
			return a.depth > b.depth
		}
		return a.id < b.id
	})
	for _, n := range rest {
		if total <= capBytes {
			break
		}
		if protected[n.id] || nodes[n.id] == nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if err := remove(n); err != nil {
			return result, err
		}
	}
	return result, nil
}

// enforceSnapshotCap is the cheap check a write makes after storing a full
// snapshot: sum the folder, and evict only if it is over the cap. Best effort:
// maintain is the backstop, so errors are dropped.
func (s *Store) enforceSnapshotCap(ctx context.Context, keep []string) {
	capBytes := s.tuning().capBytes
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
		_, _ = s.pruneSnapshots(ctx, time.Time{}, capBytes, keep)
	}
}

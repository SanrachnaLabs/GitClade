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
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/patterns"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// The change feed (02, clade changes). It keeps no event log: a cursor names
// a saved list of every watched ref and its value, and the feed is that list
// compared with the refs now, plus the reflog of the refs that differ.

const (
	// DefaultChangesLimit and MaxChangesLimit bound the lines of one call.
	DefaultChangesLimit = 1000
	MaxChangesLimit     = 10000
	// MaxChangesWait is the longest --wait; the refs are re-read every second.
	MaxChangesWait = 5 * time.Minute

	maxChangesPatterns = 100
	maxPatternBytes    = 1024
	// SnapshotMaxAge is how long an unused snapshot is kept before maintain
	// removes it; a snapshot in use is touched at most once an hour.
	SnapshotMaxAge     = 7 * 24 * time.Hour
	snapshotTouchAfter = time.Hour
	snapshotSuffix     = ".snap"

	headRefPrefix = "refs/heads/projects/"
	// Reflog ops that this feed names itself.
	opExternal = "external"
	opUnknown  = "unknown"
	opDelete   = "delete"
)

type ChangesOptions struct {
	// Since is a cursor from an earlier call. Empty returns only a fresh cursor.
	Since string
	// Projects are gitignore-style patterns; a project matching none is left out.
	Projects []string
	// AllBranches includes every branch; the default is main only.
	AllBranches bool
	// Limit caps the changes returned; 0 means DefaultChangesLimit.
	Limit int
	// Wait holds the call open until something changes, at most this long.
	Wait time.Duration
}

// ChangeUpdate is one reflog entry of a changed branch. Old or New is empty
// when the branch didn't exist before, or doesn't exist any more.
type ChangeUpdate struct {
	Time     time.Time
	Op       string
	Actor    string
	Old, New string
}

// Change is one changed branch. Old and New are its value at the cursor and
// now (empty for absent); Time, Op and Actor come from its latest update.
type Change struct {
	Project, Branch string
	Old, New        string
	Time            time.Time
	Op, Actor       string
	Updates         []ChangeUpdate

	// What Changes needs to hold this change back when --limit cuts it: the
	// branch's head ref, and for a deleted branch the new tombstone refs.
	head       refChange
	tombstones []string
}

type ChangesResult struct {
	// Changes are in time order, oldest first, cut to the limit.
	Changes []Change
	// Omitted counts the changes cut by the limit. The cursor does not cover
	// them: it is the refs now with each omitted branch held at its value in
	// the --since snapshot, so the next call reports them.
	Omitted int
	// Cursor is the state the returned changes lead to: the refs now, except
	// for the omitted branches.
	Cursor string
}

func cursorExpired(cursor, reason string) error {
	return &clierr.Error{Code: clierr.CursorExpired, Message: "the cursor " + cursor + " " + reason,
		Hints: []clierr.Hint{
			clierr.Command("Start again; this prints a new cursor: ", "changes"),
			clierr.Command("Catch up once with: ", "list"),
		}, Data: map[string]any{"cursor": cursor}}
}

var cursorPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Changes answers "what changed since this cursor". It takes no lock and
// writes at most one snapshot file under .store/changes.
func (s *Store) Changes(ctx context.Context, opts ChangesOptions) (ChangesResult, error) {
	if err := validateChangesOptions(&opts); err != nil {
		return ChangesResult{}, err
	}
	if opts.Since == "" {
		refs, err := s.Executor().FeedRefs(ctx)
		if err != nil {
			return ChangesResult{}, err
		}
		id, content := encodeSnapshot(refs)
		return ChangesResult{Cursor: id}, s.saveSnapshot(id, content)
	}
	since, err := s.readSnapshot(opts.Since)
	if err != nil {
		return ChangesResult{}, err
	}
	deadline := time.Now().Add(opts.Wait)
	interval := time.Second
	if s.changesPoll > 0 {
		interval = s.changesPoll
	}
	selected := map[string]bool{} // project -> matches --project, cached across polls
	for {
		refs, err := s.Executor().FeedRefs(ctx)
		if err != nil {
			return ChangesResult{}, err
		}
		id, content := encodeSnapshot(refs)
		var changes []Change
		if id != opts.Since {
			changes, err = s.feedChanges(ctx, since, refs, opts, selected)
			if err != nil {
				return ChangesResult{}, err
			}
		}
		if len(changes) > 0 || !time.Now().Before(deadline) {
			result := ChangesResult{Changes: changes, Cursor: id}
			if len(changes) > opts.Limit {
				result.Omitted = len(changes) - opts.Limit
				result.Changes = changes[:opts.Limit]
				// Hand out a cursor that leaves the cut changes pending.
				id, content = encodeSnapshot(holdBack(refs, changes[opts.Limit:]))
				result.Cursor = id
			}
			return result, s.saveSnapshot(id, content)
		}
		timer := time.NewTimer(min(interval, time.Until(deadline)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ChangesResult{}, ctx.Err()
		case <-timer.C:
		}
	}
}

// holdBack returns the refs as they are now, except that each omitted branch
// keeps the value it had in the --since snapshot (absent if it didn't exist
// then), and the new tombstones of an omitted deletion are left out. The next
// call then finds those changes, and the tombstones that name the deletion's
// op and actor, as new. Branches shown, hidden by the filters, and every other
// ref stay at their current value.
func holdBack(refs []git.FeedRef, omitted []Change) []git.FeedRef {
	held := make(map[string]string, len(omitted))
	for _, c := range omitted {
		held[c.head.ref] = c.head.old
		for _, t := range c.tombstones {
			held[t] = ""
		}
	}
	out := make([]git.FeedRef, 0, len(refs)+len(omitted))
	for _, r := range refs {
		value, isHeld := held[r.Name]
		if !isHeld {
			out = append(out, r)
			continue
		}
		if value != "" {
			out = append(out, git.FeedRef{Name: r.Name, SHA: value})
		}
		delete(held, r.Name)
	}
	// An omitted branch that no longer exists is not in refs: put back its
	// old value.
	for name, value := range held {
		if value != "" {
			out = append(out, git.FeedRef{Name: name, SHA: value})
		}
	}
	return out
}

func validateChangesOptions(opts *ChangesOptions) error {
	if opts.Since != "" && !cursorPattern.MatchString(opts.Since) {
		return &clierr.Error{Code: clierr.InvalidArgument, Message: "--since needs a cursor printed by clade changes: 64 lowercase hex characters",
			Hints: []clierr.Hint{clierr.Command("Get one with: ", "changes")}}
	}
	if opts.Limit == 0 {
		opts.Limit = DefaultChangesLimit
	}
	if opts.Limit < 1 || opts.Limit > MaxChangesLimit {
		return &clierr.Error{Code: clierr.InvalidArgument, Message: fmt.Sprintf("--limit must be between 1 and %d", MaxChangesLimit)}
	}
	if opts.Wait < 0 || opts.Wait > MaxChangesWait {
		return &clierr.Error{Code: clierr.InvalidArgument, Message: "--wait must be between 0 and 5m",
			Hints: []clierr.Hint{clierr.Say("Use for example --wait 30s, and call again for a longer wait.")}}
	}
	if opts.Wait > 0 && opts.Since == "" {
		return &clierr.Error{Code: clierr.InvalidArgument, Message: "--wait needs --since: without a cursor there is nothing to wait for",
			Hints: []clierr.Hint{clierr.Command("Get a cursor first: ", "changes")}}
	}
	if len(opts.Projects) > maxChangesPatterns {
		return &clierr.Error{Code: clierr.InvalidArgument, Message: fmt.Sprintf("at most %d --project patterns", maxChangesPatterns)}
	}
	for _, pattern := range opts.Projects {
		if strings.TrimSpace(pattern) == "" || len(pattern) > maxPatternBytes || strings.ContainsAny(pattern, "\x00\n\r") || strings.HasPrefix(pattern, "#") {
			return &clierr.Error{Code: clierr.InvalidArgument, Message: fmt.Sprintf("invalid --project pattern %q", pattern),
				Hints: []clierr.Hint{clierr.Say("Use a gitignore-style pattern such as apps/* (non-empty, one line, no leading #).")}}
		}
	}
	return nil
}

// parseBranchRef parses refs/heads/projects/<project>/_b/<branch> name.
func parseBranchRef(ref string) (project, branch string, ok bool) {
	rest, found := strings.CutPrefix(ref, headRefPrefix)
	if !found {
		return "", "", false
	}
	project, branch, found = strings.Cut(rest, "/_b/")
	if !found || validate.ProjectID(project) != nil || validate.BranchName(branch) != nil {
		return "", "", false
	}
	return project, branch, true
}

// parseTombstoneRef parses refs/clade/deleted/<project>/_b/<branch>/<stamp>.
func parseTombstoneRef(ref string) (project, branch, stamp string, ok bool) {
	rest, found := strings.CutPrefix(ref, "refs/clade/deleted/")
	if !found {
		return "", "", "", false
	}
	project, rest, found = strings.Cut(rest, "/_b/")
	slash := strings.LastIndex(rest, "/")
	if !found || slash < 0 {
		return "", "", "", false
	}
	branch, stamp = rest[:slash], rest[slash+1:]
	if validate.ProjectID(project) != nil || validate.BranchName(branch) != nil || stamp == "" || len(stamp) > 19 || strings.Trim(stamp, "0123456789") != "" {
		return "", "", "", false
	}
	return project, branch, stamp, true
}

// refChange is one watched ref that differs between the cursor and now.
type refChange struct{ ref, old, new string }

type branchKey struct{ project, branch string }

// feedChanges compares the snapshot with the refs now and describes each
// changed branch that passes the filters, oldest change first.
func (s *Store) feedChanges(ctx context.Context, since []git.FeedRef, now []git.FeedRef, opts ChangesOptions, selected map[string]bool) ([]Change, error) {
	// Branches that were deleted get their op and actor from the tombstone
	// that appeared in the same transaction (see deletionOf).
	tombstones := map[branchKey][]refChange{}
	var heads []refChange
	for _, d := range diffRefs(since, now) {
		if project, branch, stamp, ok := parseTombstoneRef(d.ref); ok {
			if d.old == "" && d.new != "" {
				key := branchKey{project, branch}
				tombstones[key] = append(tombstones[key], refChange{ref: d.ref, new: stamp})
			}
		} else if _, branch, ok := parseBranchRef(d.ref); ok && (opts.AllBranches || branch == MainBranch) {
			heads = append(heads, d)
		}
	}
	if len(heads) == 0 {
		return nil, nil
	}
	if len(opts.Projects) > 0 {
		var unknown []string
		for _, h := range heads {
			project, _, _ := parseBranchRef(h.ref)
			if _, seen := selected[project]; !seen {
				selected[project] = false
				unknown = append(unknown, project)
			}
		}
		sort.Strings(unknown)
		unknown = compact(unknown)
		if len(unknown) > 0 {
			matches, err := patterns.Select(ctx, s, opts.Projects, unknown)
			if err != nil {
				return nil, err
			}
			for i, project := range unknown {
				selected[project] = matches[i]
			}
		}
		kept := heads[:0]
		for _, h := range heads {
			if project, _, _ := parseBranchRef(h.ref); selected[project] {
				kept = append(kept, h)
			}
		}
		heads = kept
	}
	// The newest new tombstone of a deleted branch names its deletion.
	deletionOf := map[string]string{}
	var reflogRefs []string
	for _, h := range heads {
		if h.new != "" {
			reflogRefs = append(reflogRefs, h.ref)
			continue
		}
		project, branch, _ := parseBranchRef(h.ref)
		var newest refChange
		for _, t := range tombstones[branchKey{project, branch}] {
			if len(t.new) > len(newest.new) || len(t.new) == len(newest.new) && t.new > newest.new {
				newest = t
			}
		}
		if newest.ref != "" {
			deletionOf[h.ref] = newest.ref
			reflogRefs = append(reflogRefs, newest.ref)
		}
	}
	logs, err := s.Executor().Reflogs(ctx, reflogRefs)
	if err != nil {
		return nil, err
	}
	observed := time.Now().UTC().Truncate(time.Second)
	changes := make([]Change, 0, len(heads))
	for _, h := range heads {
		project, branch, _ := parseBranchRef(h.ref)
		c := Change{Project: project, Branch: branch, Old: h.old, New: h.new, head: h}
		if h.new == "" {
			for _, t := range tombstones[branchKey{project, branch}] {
				c.tombstones = append(c.tombstones, t.ref)
			}
			c.Updates = deletionUpdates(h, logs[deletionOf[h.ref]], deletionOf[h.ref] != "", observed)
		} else {
			c.Updates = headUpdates(h, logs[h.ref], observed)
		}
		last := c.Updates[len(c.Updates)-1]
		c.Time, c.Op, c.Actor = last.Time, last.Op, last.Actor
		changes = append(changes, c)
	}
	sort.SliceStable(changes, func(i, j int) bool {
		a, b := changes[i], changes[j]
		if !a.Time.Equal(b.Time) {
			return a.Time.Before(b.Time)
		}
		if a.Project != b.Project {
			return a.Project < b.Project
		}
		return a.Branch < b.Branch
	})
	return changes, nil
}

func compact(sorted []string) []string {
	out := sorted[:0]
	for i, v := range sorted {
		if i == 0 || v != sorted[i-1] {
			out = append(out, v)
		}
	}
	return out
}

// diffRefs merges two lists sorted by name into the refs that differ.
func diffRefs(old, now []git.FeedRef) []refChange {
	var changes []refChange
	i, j := 0, 0
	for i < len(old) || j < len(now) {
		switch {
		case j == len(now) || i < len(old) && old[i].Name < now[j].Name:
			changes = append(changes, refChange{ref: old[i].Name, old: old[i].SHA})
			i++
		case i == len(old) || now[j].Name < old[i].Name:
			changes = append(changes, refChange{ref: now[j].Name, new: now[j].SHA})
			j++
		default:
			if old[i].SHA != now[j].SHA {
				changes = append(changes, refChange{ref: now[j].Name, old: old[i].SHA, new: now[j].SHA})
			}
			i++
			j++
		}
	}
	return changes
}

// reflogMessage matches what every clade ref update writes (01 §3):
// "clade <op> <kind>:<id>".
var reflogMessage = regexp.MustCompile(`^clade ([a-z][a-z-]*) ((?:user|agent|system):[A-Za-z0-9._-]{1,64})$`)

// entryOp reads a reflog message. A message that isn't clade's own, or no
// message at all, is an external change: raw git wrote it.
func entryOp(message string) (op, actor string) {
	if m := reflogMessage.FindStringSubmatch(message); m != nil {
		return m[1], m[2]
	}
	return opExternal, ""
}

// headUpdates lists what happened to a branch that still exists, oldest
// first. The refs are the truth: entries only explain them, and anything the
// reflog doesn't account for ends as one `unknown` update, so the change
// itself is never lost.
func headUpdates(h refChange, entries []git.ReflogEntry, observed time.Time) []ChangeUpdate {
	// A commit may land between reading the refs and the reflog; entries past
	// the value this call saw belong to the next call.
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].SHA == h.new {
			entries = entries[:i+1]
			break
		}
	}
	start := 0
	if h.old != "" {
		for i := len(entries) - 1; i >= 0; i-- {
			if entries[i].SHA == h.old {
				start = i + 1
				break
			}
		}
		// Not found: the branch was deleted and made again (a deletion wipes
		// its reflog), or old entries expired. Every entry is newer than the
		// cursor then, so all of them count.
	}
	var updates []ChangeUpdate
	previous := h.old
	for _, e := range entries[start:] {
		op, actor := entryOp(e.Message)
		updates = append(updates, ChangeUpdate{Time: e.Time, Op: op, Actor: actor, Old: previous, New: e.SHA})
		previous = e.SHA
	}
	if previous != h.new {
		at := observed
		if len(entries) > 0 {
			at = entries[len(entries)-1].Time
		}
		updates = append(updates, ChangeUpdate{Time: at, Op: opUnknown, Old: previous, New: h.new})
	}
	return updates
}

// deletionUpdates describes a branch whose ref is gone. A deletion wipes
// the branch's reflog (reftable drops a deleted ref's log), so the record is
// the tombstone ref created in the same transaction, whose reflog says
// "clade delete <actor>". With no tombstone only raw git can have removed it.
func deletionUpdates(h refChange, tombstoneLog []git.ReflogEntry, hasTombstone bool, observed time.Time) []ChangeUpdate {
	update := ChangeUpdate{Time: observed, Op: opExternal, Old: h.old}
	if hasTombstone {
		update.Op = opUnknown
		if len(tombstoneLog) > 0 {
			last := tombstoneLog[len(tombstoneLog)-1]
			update.Time = last.Time
			if op, actor := entryOp(last.Message); op == opDelete {
				update.Op, update.Actor = op, actor
			} else {
				update.Op = op
			}
		}
	}
	return []ChangeUpdate{update}
}

// --- snapshots ---------------------------------------------------------

func (s *Store) changesDir() string { return filepath.Join(s.Root, ".store", "changes") }

func (s *Store) snapshotPath(id string) string {
	return filepath.Join(s.changesDir(), id+snapshotSuffix)
}

// encodeSnapshot returns the sorted "<ref> <sha>" lines and their SHA-256,
// which is the cursor.
func encodeSnapshot(refs []git.FeedRef) (string, []byte) {
	sorted := refs
	if !sort.SliceIsSorted(refs, func(i, j int) bool { return refs[i].Name < refs[j].Name }) {
		sorted = append([]git.FeedRef(nil), refs...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	}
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

// ParseSnapshot reads a snapshot file's bytes and checks them against the
// id in its name: gzip, then sorted "<ref> <sha>" lines hashing to the id.
func ParseSnapshot(data []byte, id string) ([]git.FeedRef, error) {
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("not gzip: %w", err)
	}
	content, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("bad gzip data: %w", err)
	}
	if sum := sha256.Sum256(content); hex.EncodeToString(sum[:]) != id {
		return nil, errors.New("content does not match its name")
	}
	var refs []git.FeedRef
	for _, line := range strings.Split(strings.TrimSuffix(string(content), "\n"), "\n") {
		if line == "" && len(content) == 0 {
			break
		}
		name, sha, found := strings.Cut(line, " ")
		if !found || name == "" || !isHex(sha) || len(sha) != 40 && len(sha) != 64 {
			return nil, fmt.Errorf("bad line %q", line)
		}
		if len(refs) > 0 && refs[len(refs)-1].Name >= name {
			return nil, errors.New("lines are not sorted")
		}
		refs = append(refs, git.FeedRef{Name: name, SHA: sha})
	}
	return refs, nil
}

func (s *Store) readSnapshot(id string) ([]git.FeedRef, error) {
	data, err := os.ReadFile(s.snapshotPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, cursorExpired(id, "is unknown or expired: its snapshot is gone")
	}
	if err != nil {
		return nil, storeIOError("read change snapshot", s.snapshotPath(id), err)
	}
	refs, err := ParseSnapshot(data, id)
	if err != nil {
		e := cursorExpired(id, "can't be used: its snapshot is damaged").(*clierr.Error)
		e.Details = []string{err.Error()}
		return nil, e
	}
	s.touchSnapshot(id)
	return refs, nil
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

// saveSnapshot writes the snapshot unless it already exists: temp file,
// fsync, rename, so a reader never sees half a file. Readers take no lock.
func (s *Store) saveSnapshot(id string, content []byte) error {
	path := s.snapshotPath(id)
	if info, err := os.Stat(path); err == nil {
		if time.Since(info.ModTime()) > snapshotTouchAfter {
			now := time.Now()
			if err := os.Chtimes(path, now, now); errors.Is(err, os.ErrNotExist) {
				return s.writeSnapshot(path, content) // maintain removed it just now
			}
		}
		return nil
	}
	return s.writeSnapshot(path, content)
}

func (s *Store) writeSnapshot(path string, content []byte) (err error) {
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
	// A zero header time keeps the bytes the same for the same content.
	zip := gzip.NewWriter(tmp)
	if _, err = zip.Write(content); err == nil {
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

// removeOldSnapshots deletes snapshots not written or used since cutoff.
func (s *Store) removeOldSnapshots(ctx context.Context, cutoff time.Time) (int, error) {
	entries, err := os.ReadDir(s.changesDir())
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, storeIOError("read change snapshots", s.changesDir(), err)
	}
	removed := 0
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), snapshotSuffix) {
			continue
		}
		path := filepath.Join(s.changesDir(), entry.Name())
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return removed, storeIOError("inspect change snapshot", path, err)
		}
		if info.ModTime().Before(cutoff) {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return removed, storeIOError("remove old change snapshot", path, err)
			}
			removed++
		}
	}
	return removed, nil
}

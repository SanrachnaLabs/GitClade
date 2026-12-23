package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// Rollout records (roadmap spec 22): .store/rollouts/<template>/<unixNano>.json.
// A record is written when a rollout starts and rewritten after every project
// (temp file, fsync, rename), so a killed run still has one. It is advisory:
// forks --missing reads the latest one to say why a fork wasn't updated, and
// nothing reads it to decide what to change.

// RolloutRecordMaxAge is how long maintain keeps a record.
const RolloutRecordMaxAge = 90 * 24 * time.Hour

type rolloutRecord struct {
	Template   string                `json:"template"`
	Branch     string                `json:"branch"`
	Commit     string                `json:"commit"`
	StartedAt  string                `json:"startedAt"`
	FinishedAt *string               `json:"finishedAt"`
	Actor      string                `json:"actor"`
	Session    string                `json:"session,omitempty"`
	Policy     string                `json:"policy"`
	BranchName string                `json:"branchName,omitempty"`
	Results    []rolloutRecordResult `json:"results"`
}

type rolloutRecordResult struct {
	Project   string `json:"project"`
	Result    string `json:"result"`
	Code      string `json:"code,omitempty"`
	Head      string `json:"head,omitempty"`
	Branch    string `json:"branch,omitempty"`
	Conflicts int    `json:"conflicts,omitempty"`
}

// rolloutsDir is the folder of all records.
func (s *Store) rolloutsDir() string { return filepath.Join(s.Root, ".store", "rollouts") }

// rolloutDir is the folder of one template's records. The template is a
// validated project ID: lowercase segments joined by /, so it can't climb out
// of the folder, and no segment can look like a record's <n>.json name.
func (s *Store) rolloutDir(template string) (string, error) {
	if err := validate.ProjectID(template); err != nil {
		return "", err
	}
	return filepath.Join(s.rolloutsDir(), filepath.FromSlash(template)), nil
}

// rolloutRecorder keeps the record of one rollout. Its methods are called
// with the rollout's mutex held.
type rolloutRecorder struct {
	s      *Store
	path   string
	record rolloutRecord
	dryRun bool
	err    error
}

func newRolloutRecorder(s *Store, opts Options, plan *rolloutPlan, dryRun bool) *rolloutRecorder {
	now := time.Now()
	if opts.Now != nil {
		now = opts.Now()
	}
	return &rolloutRecorder{s: s, dryRun: dryRun, record: rolloutRecord{
		Template: plan.template, Branch: plan.branch, Commit: plan.commit, StartedAt: now.UTC().Format(time.RFC3339),
		Actor: opts.Actor.String(), Session: opts.Session, Policy: plan.policy, BranchName: plan.branchName, Results: []rolloutRecordResult{},
	}}
}

// start picks the record's name and writes it with no results. A failure
// here stops the rollout before anything changed.
func (r *rolloutRecorder) start() error {
	if r.dryRun {
		return nil
	}
	dir, err := r.s.rolloutDir(r.record.Template)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return storeIOError("create rollout record directory", dir, err)
	}
	// Claim the name with O_EXCL. A separate existence check and a later
	// write would let two rollouts that start together pick the same name.
	stamp := time.Now().UnixNano()
	for {
		r.path = filepath.Join(dir, strconv.FormatInt(stamp, 10)+".json")
		f, err := os.OpenFile(r.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if err == nil {
			if err := f.Close(); err != nil {
				return storeIOError("create rollout record", r.path, err)
			}
			break
		}
		if !errors.Is(err, fs.ErrExist) {
			return storeIOError("create rollout record", r.path, err)
		}
		stamp++
	}
	return r.write()
}

func (r *rolloutRecorder) write() error {
	return writeJSONFile(r.path, r.record, "rollout record")
}

func (r *rolloutRecorder) add(p RolloutProject) {
	if r.dryRun {
		return
	}
	result := rolloutRecordResult{Project: p.Project, Result: p.Result, Code: p.Code, Branch: p.Branch, Conflicts: len(p.Conflicts)}
	if p.Result == RolloutUpdated {
		result.Head = p.Head
	}
	r.record.Results = append(r.record.Results, result)
	if err := r.write(); err != nil && r.err == nil {
		r.err = err
	}
}

func (r *rolloutRecorder) finish() {
	if r.dryRun {
		return
	}
	done := time.Now().UTC().Format(time.RFC3339)
	r.record.FinishedAt = &done
	if err := r.write(); err != nil && r.err == nil {
		r.err = err
	}
}

func (r *rolloutRecorder) failure() string {
	if r.err == nil {
		return ""
	}
	return clierr.From(r.err).Message
}

// rolloutRecordPaths lists a template's records, newest first. A name that
// isn't <unixNano>.json is not a record.
func (s *Store) rolloutRecordPaths(template string) []string {
	dir, err := s.rolloutDir(template)
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	type named struct {
		path  string
		stamp int64
	}
	var records []named
	for _, entry := range entries {
		stamp, ok := recordStamp(entry.Name())
		if !ok || entry.IsDir() {
			continue
		}
		records = append(records, named{filepath.Join(dir, entry.Name()), stamp})
	}
	sort.Slice(records, func(i, j int) bool { return records[i].stamp > records[j].stamp })
	paths := make([]string, len(records))
	for i, r := range records {
		paths[i] = r.path
	}
	return paths
}

func recordStamp(name string) (int64, bool) {
	digits, ok := strings.CutSuffix(name, ".json")
	if !ok || digits == "" {
		return 0, false
	}
	stamp, err := strconv.ParseInt(digits, 10, 64)
	return stamp, err == nil && stamp > 0
}

type cachedRecord struct {
	modTime time.Time
	size    int64
	record  *rolloutRecord
}

// readRolloutRecord parses a record, or returns nil for one that is missing
// or unreadable: records are advisory and read without a lock. Parsed records
// are kept while the file is unchanged, so forks --missing over many children
// reads each file once.
func (s *Store) readRolloutRecord(path string) *rolloutRecord {
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	if cached, ok := s.rolloutCache.Load(path); ok {
		if c := cached.(cachedRecord); c.modTime.Equal(info.ModTime()) && c.size == info.Size() {
			return c.record
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var record rolloutRecord
	if json.Unmarshal(data, &record) != nil || validate.ProjectID(record.Template) != nil || !hexSHA.MatchString(record.Commit) {
		s.rolloutCache.Store(path, cachedRecord{info.ModTime(), info.Size(), nil})
		return nil
	}
	s.rolloutCache.Store(path, cachedRecord{info.ModTime(), info.Size(), &record})
	return &record
}

// removeOldRollouts deletes records written before cutoff (by the time in
// their name), leftover temporary files of that age, and the template folders
// that end up empty. It returns how many records it removed.
func (s *Store) removeOldRollouts(ctx context.Context, cutoff time.Time, notes *[]string) (int, error) {
	root := s.rolloutsDir()
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	removed := 0
	var dirs []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if path == root {
				return err
			}
			// One folder that can't be read must not stop the rest.
			*notes = append(*notes, fmt.Sprintf("could not clean up rollout records at %s: %v", path, err))
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			dirs = append(dirs, path)
			return nil
		}
		if stamp, ok := recordStamp(entry.Name()); ok {
			if time.Unix(0, stamp).Before(cutoff) {
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					*notes = append(*notes, fmt.Sprintf("could not remove old rollout record: %v", err))
					return nil
				}
				s.rolloutCache.Delete(path)
				removed++
			}
			return nil
		}
		if strings.HasPrefix(entry.Name(), ".tmp-") {
			if info, err := entry.Info(); err == nil && info.ModTime().Before(cutoff) {
				_ = os.Remove(path)
			}
		}
		return nil
	})
	if err != nil {
		return removed, err
	}
	// Deepest folders first; os.Remove leaves one that still has something in it.
	for i := len(dirs) - 1; i > 0; i-- {
		_ = os.Remove(dirs[i])
	}
	return removed, nil
}

// updateBranch reports a branch of the project that has an update containing
// rev in progress or finished but not merged: what a rollout's
// --conflicts-to-branch leaves. It returns the branch name (the first by name
// when several qualify).
func (s *Store) updateBranch(ctx context.Context, project, rev string) (string, error) {
	branches, err := s.Executor().ProjectBranches(ctx, project)
	if err != nil {
		return "", err
	}
	ex := s.Executor()
	main := branches[0].Head
	for _, b := range branches[1:] {
		if state, err := s.readMergeState(project, b.Name); err == nil && state != nil && state.IsUpdate() && !state.FilesPending && state.Base == b.Head {
			if ok, err := ex.IsAncestor(ctx, rev, state.FromCommit); err != nil {
				return "", err
			} else if ok {
				return b.Name, nil
			}
		}
		has, err := ex.IsAncestor(ctx, rev, b.Head)
		if err != nil {
			return "", err
		}
		if !has {
			continue
		}
		merged, err := ex.IsAncestor(ctx, b.Head, main)
		if err != nil {
			return "", err
		}
		if !merged {
			return b.Name, nil
		}
	}
	return "", nil
}

// RolloutReason is why the latest rollout covering a commit left a project
// without it.
type RolloutReason struct {
	Code string // for example DIRTY_WORKSPACE
	At   time.Time
}

// rolloutReason returns the reason the latest rollout of the project's
// template that covers rev recorded for the project, or nil. A record covers
// rev when its commit F contains rev, on the template branch the project
// follows; the newest covering record that mentions the project decides. A
// project the record shows as updated or up to date has no reason.
func (s *Store) rolloutReason(ctx context.Context, project, rev string) (*RolloutReason, error) {
	head, err := s.Executor().ProjectHead(ctx, project)
	if err != nil {
		return nil, err
	}
	lineage, _, err := s.lineageOf(ctx, project, head, false)
	if err != nil || lineage.Parent == nil {
		return nil, err
	}
	parent := lineage.Parent
	for _, path := range s.rolloutRecordPaths(parent.Project) {
		record := s.readRolloutRecord(path)
		if record == nil || record.Template != parent.Project || record.Branch != parent.Branch {
			continue
		}
		var found *rolloutRecordResult
		for i := range record.Results {
			if record.Results[i].Project == project {
				found = &record.Results[i]
			}
		}
		if found == nil {
			continue
		}
		if covers, err := s.Executor().IsAncestor(ctx, rev, record.Commit); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		} else if !covers {
			continue
		}
		at, _ := time.Parse(time.RFC3339, record.StartedAt)
		switch found.Result {
		case RolloutSkipped:
			return &RolloutReason{Code: found.Code, At: at}, nil
		case RolloutConflict:
			return &RolloutReason{Code: "conflict", At: at}, nil
		}
		return nil, nil
	}
	return nil, nil
}

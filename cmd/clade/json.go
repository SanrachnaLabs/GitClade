package main

import (
	"encoding/base64"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// --json output (05 §7). Every top-level object carries schema; later
// versions of schema 1 only add fields, never rename, remove or retype them.
// Optional fields are left out when they don't apply. SHAs are full, times
// are RFC 3339 UTC, and counts are numbers.
const schemaVersion = 1

type noteJSON struct {
	Schema int    `json:"schema"`
	Note   string `json:"note"`
}

// pageJSON is the last line of a list that has another page.
type pageJSON struct {
	Schema     int    `json:"schema"`
	NextCursor string `json:"next_cursor"`
}

type hintJSON struct {
	Text string   `json:"text"`
	Argv []string `json:"argv,omitempty"`
}

func hintsJSON(hints ...clierr.Hint) []hintJSON {
	result := make([]hintJSON, len(hints))
	for i, hint := range hints {
		result[i] = hintJSON{Text: hint.Text, Argv: hint.Argv}
	}
	return result
}

func timeJSON(t time.Time) string { return t.UTC().Format(time.RFC3339) }

type changeJSON struct {
	Status  string `json:"status"`
	Path    string `json:"path"`
	Added   int64  `json:"added"`
	Removed int64  `json:"removed"`
	Binary  bool   `json:"binary"`
}

// summaryJSON is embedded, so its fields sit beside the result's own.
// Changes lists at most the files text output lists; totals are complete.
type summaryJSON struct {
	FilesChanged   int          `json:"files_changed"`
	Added          int64        `json:"added"`
	Removed        int64        `json:"removed"`
	Changes        []changeJSON `json:"changes"`
	ChangesOmitted int          `json:"changes_omitted,omitempty"`
}

func newSummaryJSON(summary engine.ChangeSummary, limit int) summaryJSON {
	result := summaryJSON{FilesChanged: len(summary.Changes), Added: summary.Additions, Removed: summary.Deletions, Changes: []changeJSON{}}
	for i, change := range summary.Changes {
		if i == limit {
			result.ChangesOmitted = len(summary.Changes) - limit
			break
		}
		result.Changes = append(result.Changes, changeJSON{Status: change.Status, Path: change.Path, Added: change.Additions, Removed: change.Deletions, Binary: change.Binary})
	}
	return result
}

type originJSON struct {
	Project string `json:"project,omitempty"`
	Branch  string `json:"branch"`
	Commit  string `json:"commit"`
}

// forkOrigin parses a Clade-Forked-From value, <project>@<branch>@<sha>.
func forkOrigin(value string) *originJSON {
	parts := strings.Split(value, "@")
	if len(parts) != 3 {
		return nil
	}
	return &originJSON{Project: parts[0], Branch: parts[1], Commit: parts[2]}
}

// mergeOrigin parses a Clade-Merged-From value, <branch>@<sha>.
func mergeOrigin(value string) *originJSON {
	at := strings.LastIndex(value, "@")
	if at < 0 {
		return nil
	}
	return &originJSON{Branch: value[:at], Commit: value[at+1:]}
}

type initJSON struct {
	Schema   int      `json:"schema"`
	Root     string   `json:"root"`
	Patterns []string `json:"patterns"`
}

type projectJSON struct {
	Schema     int         `json:"schema"`
	Project    string      `json:"project"`
	Branch     string      `json:"branch"`
	Head       string      `json:"head"`
	Workspace  string      `json:"workspace"`
	ForkedFrom *originJSON `json:"forked_from,omitempty"`
	Notes      []string    `json:"notes,omitempty"`
}

type listItemJSON struct {
	Schema   int    `json:"schema"`
	Project  string `json:"project"`
	Head     string `json:"head"`
	Branches int    `json:"branches"`
	Updated  string `json:"updated"`
}

type createdJSON struct {
	At         string            `json:"at"`
	Actor      string            `json:"actor"`
	Session    string            `json:"session,omitempty"`
	From       string            `json:"from"`
	FromCommit string            `json:"from_commit"`
	Meta       map[string]string `json:"meta,omitempty"`
}

// branchJSON is a branch list line (with schema and project) or an entry of
// info's branches (without them).
type branchJSON struct {
	Schema       int          `json:"schema,omitempty"`
	Project      string       `json:"project,omitempty"`
	Name         string       `json:"name"`
	Head         string       `json:"head"`
	Workspace    string       `json:"workspace"`
	Updated      string       `json:"updated"`
	Ahead        *int         `json:"ahead,omitempty"`
	AheadCapped  bool         `json:"ahead_capped,omitempty"`
	Behind       *int         `json:"behind,omitempty"`
	BehindCapped bool         `json:"behind_capped,omitempty"`
	Merging      string       `json:"merging,omitempty"`
	Created      *createdJSON `json:"created,omitempty"`
}

// cappedCount turns the engine's 1001 ("more than 1000") into 1000 and a flag.
func cappedCount(n int) (*int, bool) {
	if n > 1000 {
		capped := 1000
		return &capped, true
	}
	return &n, false
}

func newBranchJSON(b engine.BranchInfo) branchJSON {
	result := branchJSON{Name: b.Name, Head: b.Head, Workspace: b.Workspace, Updated: timeJSON(b.Updated), Merging: b.Merging}
	if b.Name != engine.MainBranch {
		result.Ahead, result.AheadCapped = cappedCount(b.Ahead)
		result.Behind, result.BehindCapped = cappedCount(b.Behind)
	}
	if c := b.Created; c != nil {
		result.Created = &createdJSON{At: timeJSON(c.CreatedAt), Actor: c.Actor, Session: c.Session, From: c.From, FromCommit: c.FromCommit}
		if len(c.Meta) > 0 {
			result.Created.Meta = map[string]string{}
			for _, m := range c.Meta {
				result.Created.Meta[m.Key] = m.Value
			}
		}
	}
	return result
}

type infoJSON struct {
	Schema           int          `json:"schema"`
	Project          string       `json:"project"`
	Branch           string       `json:"branch"`
	Workspace        string       `json:"workspace"`
	Head             string       `json:"head"`
	Updated          string       `json:"updated"`
	ForkedFrom       *originJSON  `json:"forked_from,omitempty"`
	WorkspaceMissing bool         `json:"workspace_missing"`
	Branches         []branchJSON `json:"branches"`
	Hints            []hintJSON   `json:"hints,omitempty"`
	// Lineage (spec 20): parent is who the project was forked from, upstream
	// the same while it follows it, forks how many projects have it as parent.
	Parent      *forkParentJSON  `json:"parent,omitempty"`
	Upstream    *forkParentJSON  `json:"upstream,omitempty"`
	Emancipated *emancipatedJSON `json:"emancipated,omitempty"`
	Forks       int              `json:"forks,omitempty"`
	// Owned are the patterns of the branch head's .clade-own, as written
	// (spec 23); OwnedError is set when that file doesn't parse.
	Owned      []string `json:"owned"`
	OwnedError string   `json:"owned_error,omitempty"`
}

type deletedBranchJSON struct {
	Branch    string `json:"branch"`
	Ref       string `json:"ref"`
	Tombstone string `json:"tombstone"`
	Trash     string `json:"trash,omitempty"`
}

type deleteJSON struct {
	Schema   int                 `json:"schema"`
	Project  string              `json:"project"`
	Branches []deletedBranchJSON `json:"branches"`
	Notes    []string            `json:"notes,omitempty"`
}

type conflictJSON struct {
	Path    string `json:"path"`
	Kind    string `json:"kind"`
	Message string `json:"message,omitempty"`
}

type mergeStateJSON struct {
	From       string `json:"from"`
	FromCommit string `json:"from_commit"`
	Base       string `json:"base"`
	StartedAt  string `json:"started_at"`
	StartedBy  string `json:"started_by"`
	// Op is "update" while an update is in progress, with its Source (spec 21).
	Op         string          `json:"op,omitempty"`
	Source     *forkParentJSON `json:"source,omitempty"`
	Conflicts  []conflictJSON  `json:"conflicts"`
	Unresolved []string        `json:"unresolved"`
}

type statusJSON struct {
	Schema  int    `json:"schema"`
	Project string `json:"project"`
	Branch  string `json:"branch"`
	Head    string `json:"head"`
	State   string `json:"state"`
	summaryJSON
	Merging *mergeStateJSON `json:"merging,omitempty"`
	Hints   []hintJSON      `json:"hints,omitempty"`
	Notes   []string        `json:"notes,omitempty"`
}

type commitJSON struct {
	Schema    int         `json:"schema"`
	Project   string      `json:"project"`
	Branch    string      `json:"branch"`
	Committed bool        `json:"committed"`
	Head      string      `json:"head"`
	Previous  string      `json:"previous"`
	Merged    *originJSON `json:"merged,omitempty"`
	// Updated is set when the commit finished an update (spec 21).
	Updated *originJSON `json:"updated,omitempty"`
	summaryJSON
	Notes []string `json:"notes,omitempty"`
}

type logEntryJSON struct {
	Schema  int      `json:"schema"`
	SHA     string   `json:"sha"`
	Parents []string `json:"parents"`
	Time    string   `json:"time"`
	Actor   string   `json:"actor"`
	Session string   `json:"session,omitempty"`
	Op      string   `json:"op,omitempty"`
	// Pushed is set for a commit that came through git, which has no
	// Clade-Op; its op is then commit. PushedBy is the pusher when that is
	// not the author (roadmap spec 30).
	Pushed       bool        `json:"pushed,omitempty"`
	PushedBy     string      `json:"pushed_by,omitempty"`
	Branch       string      `json:"branch,omitempty"`
	Subject      string      `json:"subject"`
	Body         string      `json:"body,omitempty"`
	ForkedFrom   *originJSON `json:"forked_from,omitempty"`
	RestoredFrom string      `json:"restored_from,omitempty"`
	MergedFrom   *originJSON `json:"merged_from,omitempty"`
	// UpdatedFrom is set for ops update and update-skip, EmancipatedFrom for
	// emancipate (roadmap specs 21 and 23; read from history since spec 20).
	UpdatedFrom     *originJSON       `json:"updated_from,omitempty"`
	EmancipatedFrom *forkParentJSON   `json:"emancipated_from,omitempty"`
	Meta            map[string]string `json:"meta,omitempty"`
	*summaryJSON
}

func newLogEntryJSON(entry engine.LogEntry, stat bool) logEntryJSON {
	c := entry.Commit
	result := logEntryJSON{
		Schema: schemaVersion, SHA: c.SHA, Parents: append([]string{}, c.Parents...), Time: timeJSON(c.Time), Actor: logActor(c),
		Session: c.Session, Op: c.Op, Branch: c.Branch, Subject: c.Subject, Body: c.Body, Meta: c.Metadata,
	}
	if c.Op == "" {
		result.Op, result.Pushed, result.PushedBy = "commit", true, shownPusher(entry)
	}
	if c.Op == "fork" {
		result.ForkedFrom = forkOrigin(c.ForkedFrom)
	}
	if c.Op == "restore" {
		result.RestoredFrom = c.RestoredFrom
	}
	if c.Op == "merge" {
		result.MergedFrom = mergeOrigin(c.MergedFrom)
	}
	if c.Op == "update" || c.Op == "update-skip" {
		result.UpdatedFrom = forkOrigin(c.UpdatedFrom)
	}
	if c.Op == "emancipate" {
		if project, branch, ok := strings.Cut(c.EmancipatedFrom, "@"); ok {
			result.EmancipatedFrom = &forkParentJSON{Project: project, Branch: branch}
		}
	}
	if stat {
		summary := newSummaryJSON(entry.Summary, len(entry.Summary.Changes))
		result.summaryJSON = &summary
	}
	return result
}

type diffJSON struct {
	Schema int    `json:"schema"`
	From   string `json:"from"`
	To     string `json:"to"`
	summaryJSON
	Patch        *string  `json:"patch,omitempty"`
	PatchOmitted []string `json:"patch_omitted,omitempty"`
}

type catJSON struct {
	Schema    int    `json:"schema"`
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	Offset    int64  `json:"offset"`
	End       int64  `json:"end"`
	Truncated bool   `json:"truncated"`
	Binary    bool   `json:"binary"`
	// Encoding is "utf-8" or "base64"; with Content, it is left out when a
	// binary file was not printed (no --binary).
	Encoding string  `json:"encoding,omitempty"`
	Content  *string `json:"content,omitempty"`
}

func newCatJSON(path string, offset int64, result engine.CatResult) catJSON {
	out := catJSON{Schema: schemaVersion, Path: path, Size: result.Size, Offset: offset, End: result.End, Truncated: result.Truncated, Binary: result.BinaryNotice}
	if result.BinaryNotice {
		out.End = offset
		return out
	}
	content := string(result.Data)
	out.Encoding = "utf-8"
	if !utf8.Valid(result.Data) {
		content = base64.StdEncoding.EncodeToString(result.Data)
		out.Encoding, out.Binary = "base64", true
	}
	out.Content = &content
	return out
}

type lsEntryJSON struct {
	Schema     int    `json:"schema"`
	Path       string `json:"path"`
	Type       string `json:"type"`
	Mode       string `json:"mode"`
	SHA        string `json:"sha"`
	Size       *int64 `json:"size,omitempty"`
	Executable bool   `json:"executable"`
}

func newLSEntryJSON(entry git.TreeEntry) lsEntryJSON {
	result := lsEntryJSON{Schema: schemaVersion, Path: strings.TrimSuffix(entry.Path, "/"), Type: entry.Type, Mode: entry.Mode, SHA: entry.SHA, Executable: entry.Mode == "100755"}
	if entry.Type == "blob" {
		size := entry.Size
		result.Size = &size
	}
	return result
}

type restoreJSON struct {
	Schema  int    `json:"schema"`
	Project string `json:"project"`
	Branch  string `json:"branch"`
	Target  string `json:"target"`
	// Outcome is already_at, restored (a new commit) or reset (the workspace
	// went back to the head, no commit). With dry_run it is what would happen.
	Outcome   string `json:"outcome"`
	DryRun    bool   `json:"dry_run"`
	NewCommit bool   `json:"new_commit"`
	Head      string `json:"head,omitempty"`
	summaryJSON
	MergeAborted  string `json:"merge_aborted,omitempty"`
	DiscardedTree string `json:"discarded_tree,omitempty"`
	Recover       string `json:"recover,omitempty"`
}

type branchCreateJSON struct {
	Schema    int      `json:"schema"`
	Project   string   `json:"project"`
	Branch    string   `json:"branch"`
	Head      string   `json:"head"`
	Workspace string   `json:"workspace"`
	Notes     []string `json:"notes,omitempty"`
}

type branchDeleteJSON struct {
	Schema    int      `json:"schema"`
	Project   string   `json:"project"`
	Branch    string   `json:"branch"`
	Merged    bool     `json:"merged"`
	Ref       string   `json:"ref"`
	Tombstone string   `json:"tombstone,omitempty"`
	Trash     string   `json:"trash,omitempty"`
	Notes     []string `json:"notes,omitempty"`
}

type mergeJSON struct {
	Schema     int    `json:"schema"`
	Project    string `json:"project"`
	From       string `json:"from"`
	Into       string `json:"into"`
	FromCommit string `json:"from_commit"`
	// Outcome is up_to_date, fast_forward, merged or conflict.
	Outcome  string `json:"outcome"`
	DryRun   bool   `json:"dry_run"`
	Previous string `json:"previous"`
	Head     string `json:"head,omitempty"`
	*summaryJSON
	Conflicts []conflictJSON `json:"conflicts,omitempty"`
	Workspace string         `json:"workspace,omitempty"`
}

type objectsJSON struct {
	Loose int64 `json:"loose"`
	Packs int64 `json:"packs"`
	Bytes int64 `json:"bytes"`
}

type maintainJSON struct {
	Schema       int         `json:"schema"`
	Mode         string      `json:"mode"`
	Before       objectsJSON `json:"before"`
	After        objectsJSON `json:"after"`
	TrashRemoved int         `json:"trash_removed"`
	TmpRemoved   int         `json:"tmp_removed"`
	// SnapshotsRemoved counts change-feed snapshots expired or evicted by maintain.
	SnapshotsRemoved int `json:"snapshots_removed"`
	// SnapshotBytesRemoved is the size on disk of those snapshots.
	SnapshotBytesRemoved int64 `json:"snapshot_bytes_removed"`
	// RolloutsRemoved counts rollout records older than 90 days (spec 22).
	RolloutsRemoved int `json:"rollouts_removed"`
	// LineageRefreshed counts lineage cache files maintain wrote (spec 20).
	LineageRefreshed int   `json:"lineage_refreshed"`
	DurationMS       int64 `json:"duration_ms"`
	// Notes name what couldn't be cleaned up.
	Notes []string `json:"notes,omitempty"`
}

type exportJSON struct {
	Schema  int    `json:"schema"`
	Project string `json:"project"`
	Branch  string `json:"branch"`
	Commit  string `json:"commit"`
	Format  string `json:"format"`
	To      string `json:"to"`
	Files   int    `json:"files"`
	Bytes   int64  `json:"bytes"`
}

type cloneJSON struct {
	Schema   int    `json:"schema"`
	Project  string `json:"project"`
	Dir      string `json:"dir"`
	Branch   string `json:"branch"`
	Origin   string `json:"origin"`
	Upstream string `json:"upstream,omitempty"`
	Actor    string `json:"actor,omitempty"`
}

type refJSON struct {
	Schema  int    `json:"schema"`
	Project string `json:"project"`
	Branch  string `json:"branch"`
	Ref     string `json:"ref"`
	Head    string `json:"head"`
}

type gitDirJSON struct {
	Schema int    `json:"schema"`
	GitDir string `json:"git_dir"`
}

type pushJSON struct {
	Schema  int    `json:"schema"`
	Project string `json:"project"`
	Branch  string `json:"branch"`
	// Remote is the URL without a password, and for https without a user.
	Remote             string  `json:"remote"`
	As                 string  `json:"as"`
	Outcome            string  `json:"outcome"`
	Head               string  `json:"head"`
	PreviousRemoteHead *string `json:"previous_remote_head"`
	CommitsSent        int     `json:"commits_sent"`
	Actor              string  `json:"actor"`
}

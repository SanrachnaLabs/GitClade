package main

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

func logActor(c git.Commit) string {
	if c.Actor != "" {
		return c.Actor
	}
	return c.Author
}

// shownName is a name for a terminal. The author of a commit that came through
// git may hold anything, so control characters, those that reorder a line and
// bytes that aren't UTF-8 are shown escaped. JSON has the name as it is.
func shownName(name string) string {
	var b strings.Builder
	for i := 0; i < len(name); {
		r, size := utf8.DecodeRuneInString(name[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02x`, name[i])
		case unicode.IsControl(r) || unicode.In(r, unicode.Bidi_Control, unicode.Zl, unicode.Zp):
			quoted := strconv.QuoteRune(r)
			b.WriteString(quoted[1 : len(quoted)-1])
		default:
			b.WriteString(name[i : i+size])
		}
		i += size
	}
	return b.String()
}

// shownMessage is shownName for a line of a commit message, which may hold tabs
// and, when it was written on Windows, end with a carriage return.
func shownMessage(line string) string {
	parts := strings.Split(strings.TrimSuffix(line, "\r"), "\t")
	for i, part := range parts {
		parts[i] = shownName(part)
	}
	return strings.Join(parts, "\t")
}

func logOp(c git.Commit) string {
	if c.Op == "" {
		// A commit that came through git has no Clade-Op (spec 30).
		return "commit"
	}
	return c.Op
}

// shownPusher is who pushed a commit, when that is not who made it.
func shownPusher(entry engine.LogEntry) string {
	if entry.PushedBy == "" || entry.PushedBy == logActor(entry.Commit) {
		return ""
	}
	return entry.PushedBy
}

func shortOrigin(value string) string {
	parts := strings.Split(value, "@")
	if len(parts) == 3 && len(parts[2]) >= 12 {
		return parts[0] + "@" + parts[2][:12]
	}
	return value
}

func printFullCommit(out output, c git.Commit, pushedBy string) {
	out.Result("commit %s\n", c.SHA)
	if len(c.Parents) > 0 {
		parents := make([]string, len(c.Parents))
		for i, sha := range c.Parents {
			parents[i] = sha[:12]
		}
		out.Result("parents: %s\n", strings.Join(parents, " "))
	}
	out.Result("op: %s", logOp(c))
	if c.Op == "fork" && c.ForkedFrom != "" {
		out.Result("   forked from: %s", shortOrigin(c.ForkedFrom))
	}
	if (c.Op == "update" || c.Op == "update-skip") && c.UpdatedFrom != "" {
		out.Result("   updated from: %s", shortOrigin(c.UpdatedFrom))
	}
	if c.Op == "emancipate" && c.EmancipatedFrom != "" {
		out.Result("   emancipated from: %s", c.EmancipatedFrom)
	}
	if c.Op == "restore" && len(c.RestoredFrom) >= 12 {
		out.Result("   restored from: %s", c.RestoredFrom[:12])
	}
	if c.Branch != "" && c.Branch != engine.MainBranch {
		out.Result("   branch: %s", c.Branch)
	}
	if c.Op == "merge" && c.MergedFrom != "" {
		merged := c.MergedFrom
		if at := strings.LastIndex(merged, "@"); at >= 0 && len(merged)-at-1 > 12 {
			merged = merged[:at+13]
		}
		out.Result("   merged from: %s", merged)
	}
	out.Result("\nactor: %s", shownName(logActor(c)))
	if c.Session != "" {
		out.Result("   session: %s", c.Session)
	}
	if pushedBy != "" {
		out.Result("   pushed by: %s", pushedBy)
	}
	out.Result("\ndate: %s\n", c.Time.UTC().Format(time.RFC3339))
	if len(c.Metadata) > 0 {
		keys := make([]string, 0, len(c.Metadata))
		for key := range c.Metadata {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		pairs := make([]string, len(keys))
		for i, key := range keys {
			pairs[i] = key + "=" + c.Metadata[key]
		}
		out.Result("meta: %s\n", strings.Join(pairs, " "))
	}
	out.Result("\n    %s\n", shownMessage(c.Subject))
	if c.Body != "" {
		for _, line := range strings.Split(c.Body, "\n") {
			out.Result("    %s\n", shownMessage(line))
		}
	}
}

func runLog(ctx context.Context, inv invocation) error {
	v := inv.flags
	page, err := inv.store.Log(ctx, inv.args[0], engine.LogOptions{
		Branch: v.branch, Revision: v.rev, Path: v.path, Cursor: v.cursor, Limit: v.limit, Stat: v.stat,
	})
	if err != nil {
		return err
	}
	if inv.output.json {
		for _, entry := range page.Entries {
			if err := inv.output.JSON(newLogEntryJSON(entry, v.stat)); err != nil {
				return err
			}
		}
		return nextPageJSON(inv.output, page.NextCursor)
	}
	actorWidth, opWidth := 0, 0
	for _, entry := range page.Entries {
		if n := utf8.RuneCountInString(shownName(logActor(entry.Commit))); n > actorWidth {
			actorWidth = n
		}
		if n := utf8.RuneCountInString(logOp(entry.Commit)); n > opWidth {
			opWidth = n
		}
	}
	for i, entry := range page.Entries {
		c := entry.Commit
		if v.full {
			if i > 0 {
				inv.output.Result("\n")
			}
			printFullCommit(inv.output, c, shownPusher(entry))
		} else {
			subject := shownMessage(shortSubject(c.Subject))
			if pusher := shownPusher(entry); pusher != "" {
				subject += " (pushed by " + pusher + ")"
			}
			inv.output.Result("%s  %s  %-*s  %-*s  %s\n", c.SHA[:12], c.Time.UTC().Format(time.RFC3339), actorWidth, shownName(logActor(c)), opWidth, logOp(c), subject)
		}
		if v.stat {
			if len(entry.Summary.Changes) == 0 {
				inv.output.Result("no changes\n")
			} else {
				inv.output.Result("%s\n", formatTotals(entry.Summary))
			}
			printChanges(inv.output, entry.Summary, len(entry.Summary.Changes), "")
		}
	}
	if page.NextCursor != "" {
		next := "clade log " + inv.args[0] + branchArgs(v.branch) + " --cursor " + page.NextCursor
		if v.revSet {
			next += " --rev " + shellArgument(v.rev)
		}
		if v.pathSet {
			next += " --path " + shellArgument(v.path)
		}
		if v.limitSet {
			next += " --limit " + strconv.Itoa(v.limit)
		}
		if v.full {
			next += " --full"
		}
		if v.stat {
			next += " --stat"
		}
		inv.output.Note("more commits; next page: %s", next)
	}
	return nil
}

func runDiff(ctx context.Context, inv invocation) error {
	v := inv.flags
	result, err := inv.store.Diff(ctx, inv.options, inv.args[0], engine.DiffOptions{
		Branch: v.branch, From: v.from, To: v.to, Paths: v.paths, Patch: v.patch, Context: v.context, MaxBytes: v.maxBytes,
	})
	if err != nil {
		return err
	}
	if inv.output.json {
		out := diffJSON{Schema: schemaVersion, From: result.From, To: result.To, summaryJSON: newSummaryJSON(result.Summary, len(result.Summary.Changes)), PatchOmitted: result.Omitted}
		if v.patch {
			patch := string(result.Patch)
			out.Patch = &patch
		}
		return inv.output.JSON(out)
	}
	to := result.To
	if to != "WORKSPACE" {
		to = to[:12]
	}
	inv.output.Result("from: %s\nto: %s\n", result.From[:12], to)
	if len(result.Summary.Changes) == 0 {
		inv.output.Result("no changes\n")
	} else {
		inv.output.Result("%s\n", formatTotals(result.Summary))
		printChanges(inv.output, result.Summary, len(result.Summary.Changes), "")
	}
	if v.patch {
		inv.output.Result("\n%s", result.Patch)
	}
	if len(result.Omitted) > 0 {
		paths := result.Omitted
		if len(paths) > 20 {
			paths = paths[:20]
		}
		omitted := strings.Join(paths, " ")
		if len(result.Omitted) > 20 {
			omitted += " and " + strconv.Itoa(len(result.Omitted)-20) + " more"
		}
		inv.output.Note("patch truncated; omitted: %s; rerun with --path to see them", omitted)
	}
	return nil
}

func runCat(ctx context.Context, inv invocation) error {
	v := inv.flags
	result, err := inv.store.Cat(ctx, inv.args[0], inv.args[1], engine.CatOptions{
		Branch: v.branch, Revision: v.rev, Offset: v.offset, MaxBytes: v.maxBytes, Binary: v.binary,
	})
	if err != nil {
		return err
	}
	if inv.output.json {
		return inv.output.JSON(newCatJSON(inv.args[1], v.offset, result))
	}
	if result.BinaryNotice {
		inv.output.Result("binary file, %d bytes; use --binary to print it\n", result.Size)
		return nil
	}
	if _, err := inv.output.stdout.Write(result.Data); err != nil {
		return err
	}
	if result.Truncated {
		inv.output.Note("truncated at %d of %d bytes; continue with --offset %d", result.End, result.Size, result.End)
	}
	return nil
}

func entrySize(entry git.TreeEntry) string {
	if entry.Type == "tree" {
		return "-"
	}
	return strconv.FormatInt(entry.Size, 10)
}

func runLS(ctx context.Context, inv invocation) error {
	v := inv.flags
	path := ""
	if len(inv.args) > 1 {
		path = inv.args[1]
	}
	page, err := inv.store.LS(ctx, inv.args[0], engine.LSOptions{Branch: v.branch, Revision: v.rev, Path: path, Cursor: v.cursor, Recursive: v.recursive, Limit: v.limit})
	if err != nil {
		return err
	}
	if inv.output.json {
		for _, entry := range page.Entries {
			if err := inv.output.JSON(newLSEntryJSON(entry)); err != nil {
				return err
			}
		}
		return nextPageJSON(inv.output, page.NextCursor)
	}
	width := 1
	for _, entry := range page.Entries {
		if n := len(entrySize(entry)); n > width {
			width = n
		}
	}
	for _, entry := range page.Entries {
		if v.long {
			executable := "-"
			if entry.Mode == "100755" {
				executable = "x"
			}
			inv.output.Result("%*s  %s  %s\n", width, entrySize(entry), executable, entry.Path)
		} else {
			inv.output.Result("%s\n", entry.Path)
		}
	}
	if page.NextCursor != "" {
		next := "clade ls " + inv.args[0] + branchArgs(v.branch)
		if len(inv.args) > 1 && !strings.HasPrefix(path, "-") {
			next += " " + shellArgument(path)
		}
		next += " --cursor " + page.NextCursor
		if v.revSet {
			next += " --rev " + shellArgument(v.rev)
		}
		if v.recursive {
			next += " -r"
		}
		if v.long {
			next += " -l"
		}
		if v.limitSet {
			next += " --limit " + strconv.Itoa(v.limit)
		}
		if strings.HasPrefix(path, "-") {
			next += " -- " + shellArgument(path)
		}
		inv.output.Note("more entries; next page: %s", next)
	}
	return nil
}

// logSubjectWidth bounds the subject in the one-line log. Messages have no
// subject limit; log --full prints the whole message.
const logSubjectWidth = 100

func shortSubject(subject string) string {
	runes := []rune(subject)
	if len(runes) <= logSubjectWidth {
		return subject
	}
	return string(runes[:logSubjectWidth-1]) + "…"
}

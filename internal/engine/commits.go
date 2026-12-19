package engine

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

type commitInput struct {
	Tree, Parent, Message, Op string
	// SecondParent is set only for merge commits (the merged branch's head).
	SecondParent             string
	Branch                   string // "" means main
	RestoredFrom, ForkedFrom string
	MergedFrom               string
	// UpdatedFrom is the Clade-Updated-From value, for update and update-skip.
	UpdatedFrom string
	// EmancipatedFrom is the Clade-Emancipated-From value, <project>@<branch>.
	EmancipatedFrom string
	Metadata        []validate.MetadataEntry
}

func (s *Store) writeCommit(ctx context.Context, opts Options, input commitInput) (string, error) {
	if err := opts.RequireActor(); err != nil {
		return "", err
	}
	if err := ValidateSession(opts.Session); err != nil {
		return "", err
	}
	message, err := validate.CommitMessage(input.Message)
	if err != nil {
		return "", err
	}
	if err := validate.Metadata(input.Metadata); err != nil {
		return "", err
	}
	lines := []string{message, "", "Clade-Actor: " + opts.Actor.String()}
	if opts.Session != "" {
		lines = append(lines, "Clade-Session: "+opts.Session)
	}
	branch := input.Branch
	if branch == "" {
		branch = MainBranch
	}
	lines = append(lines, "Clade-Op: "+input.Op, "Clade-Branch: "+branch)
	if input.RestoredFrom != "" {
		lines = append(lines, "Clade-Restored-From: "+input.RestoredFrom)
	}
	if input.ForkedFrom != "" {
		lines = append(lines, "Clade-Forked-From: "+input.ForkedFrom)
	}
	if input.MergedFrom != "" {
		lines = append(lines, "Clade-Merged-From: "+input.MergedFrom)
	}
	if input.UpdatedFrom != "" {
		lines = append(lines, "Clade-Updated-From: "+input.UpdatedFrom)
	}
	if input.EmancipatedFrom != "" {
		lines = append(lines, "Clade-Emancipated-From: "+input.EmancipatedFrom)
	}
	metadata := append([]validate.MetadataEntry(nil), input.Metadata...)
	sort.Slice(metadata, func(i, j int) bool { return metadata[i].Key < metadata[j].Key })
	for _, entry := range metadata {
		lines = append(lines, "Clade-Meta-"+entry.Key+": "+entry.Value)
	}
	now := time.Now()
	if opts.Now != nil {
		now = opts.Now()
	}
	args := []string{"commit-tree", input.Tree}
	if input.Parent != "" {
		args = append(args, "-p", input.Parent)
	}
	if input.SecondParent != "" {
		args = append(args, "-p", input.SecondParent)
	}
	out, err := s.Executor().Run(ctx, args, git.RunOptions{Stdin: strings.NewReader(strings.Join(lines, "\n") + "\n"), Identity: &git.CommitIdentity{
		AuthorName: opts.Actor.String(), AuthorEmail: opts.Actor.ID + "@" + opts.Actor.Kind + ".clade.invalid", CommitterName: "clade", CommitterEmail: "clade@system.clade.invalid", Time: now,
	}})
	if err != nil {
		return "", git.Failure(err)
	}
	return strings.TrimSpace(string(out)), nil
}

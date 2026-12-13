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
	RestoredFrom, ForkedFrom  string
	Metadata                  []validate.MetadataEntry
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
	lines = append(lines, "Clade-Op: "+input.Op, "Clade-Branch: main")
	if input.RestoredFrom != "" {
		lines = append(lines, "Clade-Restored-From: "+input.RestoredFrom)
	}
	if input.ForkedFrom != "" {
		lines = append(lines, "Clade-Forked-From: "+input.ForkedFrom)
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
	out, err := s.Executor().Run(ctx, args, git.RunOptions{Stdin: strings.NewReader(strings.Join(lines, "\n") + "\n"), Identity: &git.CommitIdentity{
		AuthorName: opts.Actor.String(), AuthorEmail: opts.Actor.ID + "@" + opts.Actor.Kind + ".clade.invalid", CommitterName: "clade", CommitterEmail: "clade@system.clade.invalid", Time: now,
	}})
	if err != nil {
		return "", git.Failure(err)
	}
	return strings.TrimSpace(string(out)), nil
}

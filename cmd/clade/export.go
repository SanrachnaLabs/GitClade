package main

import (
	"context"
	"fmt"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
)

func runExport(ctx context.Context, inv invocation) error {
	v := inv.flags
	if inv.output.json && v.to == engine.ExportStdout {
		return &clierr.Error{Code: clierr.InvalidArgument, Message: "--json can't be combined with --to -: stdout carries the archive",
			Hints: []clierr.Hint{clierr.Say("Write the archive to a file with --to <path>, or drop --json.")}}
	}
	result, err := inv.store.Export(ctx, inv.args[0], engine.ExportOptions{Branch: v.branch, Revision: v.rev, To: v.to, Format: v.format}, inv.output.stdout)
	if err != nil {
		return err
	}
	if inv.output.json {
		return inv.output.JSON(exportJSON{Schema: schemaVersion, Project: result.Project, Branch: result.Branch, Commit: result.Commit,
			Format: result.Format, To: result.To, Files: result.Files, Bytes: result.Bytes})
	}
	// With --to -, stdout holds the archive; the summary goes to stderr.
	summary, to := inv.output.stdout, result.To
	if to == engine.ExportStdout {
		summary, to = inv.output.stderr, "stdout"
	}
	fmt.Fprintf(summary, "exported %s@%s (%s) to %s\n%d %s, %s\n", result.Project, result.Branch, result.Commit, to,
		result.Files, plural(result.Files, "file", "files"), formatBytes(result.Bytes))
	return nil
}

func runRef(ctx context.Context, inv invocation) error {
	v := inv.flags
	if v.gitDir {
		if len(inv.args) != 0 || v.branchSet {
			return clierr.Usage("ref --git-dir takes no project or branch")
		}
		if inv.output.json {
			return inv.output.JSON(gitDirJSON{Schema: schemaVersion, GitDir: inv.store.GitDir})
		}
		inv.output.Result("%s\n", inv.store.GitDir)
		return nil
	}
	if len(inv.args) != 1 {
		return clierr.Usage("wrong number of arguments for ref")
	}
	result, err := inv.store.Ref(ctx, inv.args[0], v.branch)
	if err != nil {
		return err
	}
	if inv.output.json {
		return inv.output.JSON(refJSON{Schema: schemaVersion, Project: result.Project, Branch: result.Branch, Ref: result.Ref, Head: result.Head})
	}
	inv.output.Result("%s\n", result.Ref)
	return nil
}

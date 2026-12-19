package git

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
)

// CommitReader reads single commits through one long-running `git cat-file
// --batch` process, so reading the history of a whole fleet costs a few
// processes instead of one per project (roadmap spec 20, lineage). It is not
// safe for concurrent use.
//
// A commit read here is the same Commit that FirstParentLog returns for it:
// the commit object is turned into the record `git log --format` would have
// printed and goes through ParseCommits.
type CommitReader struct {
	e      *Executor
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	out    *bufio.Reader
	stderr *limitedBuffer
	cancel context.CancelFunc
	broken bool
	closed bool
}

// OpenCommitReader starts the batch process. Close it when done.
func (e *Executor) OpenCommitReader(ctx context.Context) (*CommitReader, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	cmd := e.command(ctx, []string{"cat-file", "--batch"}, RunOptions{ReadOnly: true})
	r := &CommitReader{e: e, cmd: cmd, cancel: cancel, stderr: &limitedBuffer{limit: maxStderrBytes}}
	cmd.Stderr = r.stderr
	var err error
	if r.stdin, err = cmd.StdinPipe(); err != nil {
		cancel()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	r.out = bufio.NewReaderSize(stdout, 64*1024)
	if err := cmd.Start(); err != nil {
		cancel()
		if unavailable := gitUnavailable(err); unavailable != nil {
			return nil, unavailable
		}
		return nil, Failure(&CommandError{ExitCode: -1, Cause: err})
	}
	return r, nil
}

// Read returns the commit sha. ok is false when git has no such commit (an
// object is missing, or it is not a commit): like FirstParentLog, the caller
// treats history it can't read as unreadable, not as an error of this process.
func (r *CommitReader) Read(ctx context.Context, sha string) (c Commit, ok bool, err error) {
	if r.broken || r.closed {
		return Commit{}, false, errors.New("commit reader is unusable")
	}
	c, ok, err = r.read(ctx, sha)
	if err != nil {
		r.broken = true
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Commit{}, false, ctxErr
		}
	}
	return c, ok, err
}

func (r *CommitReader) read(ctx context.Context, sha string) (Commit, bool, error) {
	if err := ctx.Err(); err != nil {
		return Commit{}, false, err
	}
	if _, err := io.WriteString(r.stdin, sha+"\n"); err != nil {
		return Commit{}, false, r.failure(err)
	}
	header, err := r.out.ReadString('\n')
	if err != nil {
		return Commit{}, false, r.failure(err)
	}
	fields := strings.Fields(header)
	if len(fields) == 2 && fields[1] == "missing" {
		return Commit{}, false, nil
	}
	if len(fields) != 3 {
		return Commit{}, false, fmt.Errorf("unexpected cat-file reply for %s: %q", sha, strings.TrimSpace(header))
	}
	size, err := strconv.Atoi(fields[2])
	if err != nil || size < 0 {
		return Commit{}, false, fmt.Errorf("unexpected cat-file reply for %s: %q", sha, strings.TrimSpace(header))
	}
	body := make([]byte, size+1)
	if _, err := io.ReadFull(r.out, body); err != nil {
		return Commit{}, false, r.failure(err)
	}
	if fields[1] != "commit" {
		return Commit{}, false, nil
	}
	record, ok := commitRecord(fields[0], string(body[:size]))
	if !ok {
		// A commit in an encoding other than UTF-8, or one in a shape this
		// reader doesn't know: let git format it.
		commit, err := r.e.ReadCommit(ctx, sha)
		if err != nil {
			return Commit{}, false, nil
		}
		return commit, true, nil
	}
	commits, err := ParseCommits([]byte(record))
	if err != nil || len(commits) != 1 {
		return Commit{}, false, fmt.Errorf("invalid commit %s", sha)
	}
	return commits[0], true, nil
}

// commitRecord renders a raw commit object as the record commitFormat gives:
// hash, parents, committer time, author name and message, NUL separated. ok is
// false for a commit with an encoding header, whose message git would convert.
func commitRecord(sha, raw string) (string, bool) {
	headers, message, _ := strings.Cut(raw, "\n\n")
	var parents []string
	var author, committer string
	for _, line := range strings.Split(headers, "\n") {
		key, value, _ := strings.Cut(line, " ")
		switch key {
		case "parent":
			parents = append(parents, value)
		case "author":
			author = value
		case "committer":
			committer = value
		case "encoding":
			return "", false
		}
	}
	name, _, found := strings.Cut(author, "<")
	end := strings.LastIndex(committer, ">")
	stamp := strings.Fields(committer[max(end+1, 0):])
	if !found || end < 0 || len(stamp) < 1 {
		return "", false
	}
	return sha + "\x00" + strings.Join(parents, " ") + "\x00" + stamp[0] + "\x00" + strings.TrimRight(name, " ") + "\x00" + message + "\x00", true
}

// failure turns a broken pipe into git's own diagnostics where there are any.
func (r *CommitReader) failure(err error) error {
	_ = r.stdin.Close()
	_ = r.cmd.Wait()
	r.cancel()
	r.closed = true
	if detail := strings.TrimSpace(r.stderr.String()); detail != "" {
		return Failure(&CommandError{ExitCode: 128, Stderr: detail, Cause: err})
	}
	return err
}

// Close ends the process.
func (r *CommitReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	_ = r.stdin.Close()
	if r.broken {
		r.cancel()
	}
	_ = r.cmd.Wait()
	r.cancel()
	return nil
}

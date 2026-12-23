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

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

// BlobReader streams blobs through one long-running `git cat-file --batch`
// process, so a large tree costs one process and never sits in memory whole.
// It is not safe for concurrent use.
type BlobReader struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	out    *bufio.Reader
	stderr *limitedBuffer
	cancel context.CancelFunc
	broken bool
	closed bool
}

// OpenBlobReader starts the batch process. Close it when done.
func (e *Executor) OpenBlobReader(ctx context.Context) (*BlobReader, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	cmd := e.command(ctx, []string{"cat-file", "--batch"}, RunOptions{ReadOnly: true})
	r := &BlobReader{cmd: cmd, cancel: cancel, stderr: &limitedBuffer{limit: maxStderrBytes}}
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

// Copy writes the content of blob oid to dst. The blob must be exactly size
// bytes, as ls-tree reported it; nothing is written to dst otherwise, so a
// caller that already announced the size (a tar header) can trust it.
func (r *BlobReader) Copy(ctx context.Context, oid string, size int64, dst io.Writer) error {
	if r.broken || r.closed {
		return errors.New("blob reader is unusable")
	}
	err := r.copy(ctx, oid, size, dst)
	if err != nil {
		r.broken = true
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
	}
	return err
}

func (r *BlobReader) copy(ctx context.Context, oid string, size int64, dst io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := io.WriteString(r.stdin, oid+"\n"); err != nil {
		return r.failure(err)
	}
	header, err := r.out.ReadString('\n')
	if err != nil {
		return r.failure(err)
	}
	fields := strings.Fields(header)
	if len(fields) != 3 || fields[0] != oid || fields[1] != "blob" {
		return fmt.Errorf("unexpected cat-file reply for %s: %q", oid, strings.TrimSpace(header))
	}
	got, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || got != size {
		return fmt.Errorf("blob %s has %s bytes; tree says %d", oid, fields[2], size)
	}
	if _, err := io.CopyN(dst, r.out, size); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return r.failure(err)
		}
		return err
	}
	if b, err := r.out.ReadByte(); err != nil || b != '\n' {
		return r.failure(fmt.Errorf("cat-file reply for %s is not newline-terminated", oid))
	}
	return nil
}

// failure turns a broken pipe into git's own diagnostics where there are any.
func (r *BlobReader) failure(err error) error {
	_ = r.stdin.Close()
	_ = r.cmd.Wait()
	r.cancel()
	r.closed = true
	if detail := strings.TrimSpace(r.stderr.String()); detail != "" {
		return Failure(&CommandError{ExitCode: 128, Stderr: detail, Cause: err})
	}
	return err
}

// Close ends the process. After a failed Copy it kills the process instead of
// waiting for it.
func (r *BlobReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	_ = r.stdin.Close()
	if r.broken {
		r.cancel()
	}
	err := r.cmd.Wait()
	r.cancel()
	var exitErr *exec.ExitError
	if err != nil && !r.broken && errors.As(err, &exitErr) {
		return Failure(&CommandError{ExitCode: exitErr.ExitCode(), Stderr: r.stderr.String(), Cause: err})
	}
	return nil
}

// StreamBlob runs read over the content of blob oid as git writes it, so the
// caller keeps only what it needs. When read returns before the end, git is
// stopped, and that is no failure. Git failing on its own is one, whatever read
// made of what it got.
func (e *Executor) StreamBlob(ctx context.Context, oid string, read func(io.Reader) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	running, stop := context.WithCancel(ctx)
	defer stop()
	cmd := e.command(running, []string{"cat-file", "blob", oid}, RunOptions{ReadOnly: true})
	stderr := &limitedBuffer{limit: maxStderrBytes}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return startFailure(err)
	}
	out := &endReader{r: stdout}
	readErr := read(out)
	if !out.ended {
		stop()
	}
	// Wait also after stopping git, so that no process is left behind.
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// After the end, any failure is git's. Before it, only an exit of its own
	// is: being killed here is how it was stopped.
	if waitErr != nil && (out.ended || (cmd.ProcessState.Exited() && !cmd.ProcessState.Success())) {
		return commandFailure(waitErr, stderr.String())
	}
	return readErr
}

// endReader remembers that its reader was read to the end.
type endReader struct {
	r     io.Reader
	ended bool
}

func (r *endReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.ended = r.ended || err != nil
	return n, err
}

// ExportEntries lists every tracked file of a commit in tree order, with full
// paths, modes and sizes; directories are not listed. A gitlink (a nested
// repository) can't be exported and fails with NESTED_REPOSITORY.
func (e *Executor) ExportEntries(ctx context.Context, commit string) ([]TreeEntry, error) {
	out, err := e.Run(ctx, []string{"--literal-pathspecs", "ls-tree", "--full-tree", "-z", "-l", "-r", commit, "--"}, RunOptions{ReadOnly: true})
	if err != nil {
		return nil, Failure(err)
	}
	records, err := nulFields(out)
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		if header, path, ok := strings.Cut(record, "\t"); ok && strings.HasPrefix(header, "160000 ") {
			return nil, &clierr.Error{Code: clierr.NestedRepository, Message: fmt.Sprintf("%q is a nested repository (gitlink) and can't be exported", path),
				Data: map[string]any{"paths": []string{path}}}
		}
	}
	return parseTreeEntries(out)
}

package git

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

// The git side of clade serve (spec 31): handing out packs of what a project
// may see, and taking a pushed pack into a quarantine.

var objectName = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// ValidObjectName reports whether s is a full lowercase object name.
func ValidObjectName(s string) bool { return objectName.MatchString(s) }

// ObjectTypes returns, for each of shas that is an object of this repository,
// its type ("commit", "tree", …); a missing object is left out.
func (e *Executor) ObjectTypes(ctx context.Context, shas []string) (map[string]string, error) {
	types := map[string]string{}
	if len(shas) == 0 {
		return types, nil
	}
	out, err := e.Run(ctx, []string{"cat-file", "--batch-check=%(objectname) %(objecttype)"},
		RunOptions{ReadOnly: true, Stdin: strings.NewReader(strings.Join(shas, "\n") + "\n")})
	if err != nil {
		return nil, Failure(err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] != "missing" {
			types[fields[0]] = fields[1]
		}
	}
	return types, nil
}

// NotReachable returns the commits of shas that are not in the history of any
// of tips (in the order of shas): the ones rev-list shows once everything
// reachable from tips is hidden. Every sha must be a commit that exists. With
// no tips, none is reachable.
func (e *Executor) NotReachable(ctx context.Context, shas, tips []string) ([]string, error) {
	if len(shas) == 0 {
		return nil, nil
	}
	if len(tips) == 0 {
		return append([]string(nil), shas...), nil
	}
	var input strings.Builder
	for _, sha := range shas {
		input.WriteString(sha + "\n")
	}
	input.WriteString("--not\n")
	for _, tip := range tips {
		input.WriteString(tip + "\n")
	}
	out, err := e.Run(ctx, []string{"rev-list", "--no-walk=unsorted", "--stdin"},
		RunOptions{ReadOnly: true, Stdin: strings.NewReader(input.String())})
	if err != nil {
		return nil, Failure(err)
	}
	// With --not, rev-list walks the history even under --no-walk and lists the
	// ancestors too. Those were not asked about, and may be another project's.
	shown := map[string]bool{}
	for _, sha := range strings.Fields(string(out)) {
		shown[sha] = true
	}
	var outside []string
	for _, sha := range shas {
		if shown[sha] {
			outside = append(outside, sha)
		}
	}
	return outside, nil
}

// StreamPack writes to w the pack of everything reachable from wants and from
// none of haves, the objects a client lacks. The pack may be thin: its deltas
// may be against objects reachable from haves, which the client has.
func (e *Executor) StreamPack(ctx context.Context, w io.Writer, wants, haves []string) error {
	var input strings.Builder
	for _, sha := range wants {
		input.WriteString(sha + "\n")
	}
	for _, sha := range haves {
		input.WriteString("^" + sha + "\n")
	}
	cmd := e.command(ctx, []string{"pack-objects", "--revs", "--stdout", "--thin", "--delta-base-offset", "-q"}, RunOptions{ReadOnly: true})
	cmd.Stdin = strings.NewReader(input.String())
	stderr := &limitedBuffer{limit: maxStderrBytes}
	cmd.Stdout, cmd.Stderr = w, stderr
	if err := cmd.Start(); err != nil {
		return startFailure(err)
	}
	err := cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return commandFailure(err, stderr.String())
	}
	return nil
}

// Quarantine is a folder of objects of its own, made for one pushed pack. Git
// reads the store's objects through it, and writes only to the quarantine, so
// nothing reaches the store until the push has passed every check.
type Quarantine struct {
	// Dir is the quarantine's folder; its objects are in Dir/objects.
	Dir string
	// Objects is the number of objects of the pack indexed into it.
	Objects int
}

// NewQuarantine makes an empty quarantine folder under parent.
func NewQuarantine(parent string) (*Quarantine, error) {
	if err := os.MkdirAll(parent, 0755); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(parent, "quarantine-")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(dir, "objects", "pack"), 0700); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return &Quarantine{Dir: dir}, nil
}

// Remove deletes the quarantine and everything in it.
func (q *Quarantine) Remove() { _ = os.RemoveAll(q.Dir) }

// ObjectDir is the folder git writes the quarantine's objects to.
func (q *Quarantine) ObjectDir() string { return filepath.Join(q.Dir, "objects") }

// Overlay returns an executor on the store's repository that reads the
// quarantine's objects and the store's, and writes only to the quarantine.
func (q *Quarantine) Overlay(store Config) *Executor {
	config := store
	config.ObjectDir = q.ObjectDir()
	config.Alternates = []string{filepath.Join(store.GitDir, "objects")}
	return New(config)
}

// Own returns an executor that sees the quarantine's objects and nothing else:
// what it has is exactly what the client sent.
func (q *Quarantine) Own(store Config) *Executor {
	config := store
	config.ObjectDir = q.ObjectDir()
	config.Alternates = nil
	return New(config)
}

// PackProblem says why git refused a pushed pack.
type PackProblem struct {
	// Missing is set when the pack leans on an object it doesn't carry: a
	// link to an object nobody has, or a delta against one it left out.
	Missing bool
	// Message is git's first line, bounded.
	Message string
}

func (p *PackProblem) Error() string { return "pack refused: " + p.Message }

// IndexPack reads a pack from r and indexes it into the quarantine, checking
// every object (--fsck-objects). It deliberately lacks --strict, which also
// checks that every object an object points at exists: that check reads the
// store, so it would answer differently for a name the store has and for one
// nobody has, and a client could tell them apart (spec 31, "no oracle"). What
// the pack points at is judged afterwards, by FirstStrayObject, with one answer
// for both. It lacks --fix-thin as well: a pack with a delta against an object
// it doesn't carry fails the same way whether the store has that base or not,
// and can't be completed from the store, so a client can't smuggle in content
// by naming an object it doesn't have. A refused pack is a *PackProblem.
func (q *Quarantine) IndexPack(ctx context.Context, store Config, r io.Reader) error {
	e := q.Overlay(store)
	_, err := e.Run(ctx, []string{"index-pack", "--stdin", "--fsck-objects"}, RunOptions{Stdin: r})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if failure, ok := err.(*CommandError); ok {
			return packProblem(failure.Stderr)
		}
		return err
	}
	packs, _ := filepath.Glob(filepath.Join(q.ObjectDir(), "pack", "*.pack"))
	if len(packs) != 1 {
		return &PackProblem{Message: "the pack was not stored"}
	}
	header := make([]byte, 12)
	f, err := os.Open(packs[0])
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := io.ReadFull(f, header); err != nil {
		return &PackProblem{Message: "the pack has no header"}
	}
	q.Objects = int(binary.BigEndian.Uint32(header[8:12]))
	return nil
}

func packProblem(stderr string) error {
	first := ""
	for _, line := range strings.Split(stderr, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			first = line
			break
		}
	}
	problem := &PackProblem{Message: first}
	if len(problem.Message) > 200 {
		problem.Message = clierr.Prefix(problem.Message, 200) + "…"
	}
	// A delta against an object the pack doesn't carry (a thin pack). Git says
	// the same whether that base is in the store or nowhere; the message kept
	// is a fixed one, so none of git's words about the base are passed on.
	if strings.Contains(stderr, "unresolved delta") {
		problem.Missing = true
		problem.Message = "the pack has a delta against an object it does not carry"
	}
	return problem
}

// FirstStrayObject finds an object a push needs but did not send. It walks
// every object reachable from any of tips and not from exclude (the objects the
// push is bringing) and returns the first one the pack did not carry itself, or "" when
// the pack carries all of them. A pack that doesn't hold all of them leans on
// objects already in the store, which may be another project's, or on ones
// nobody has: the walk is what makes a pushed tree unable to point at a blob it
// didn't send. packObjects is the number of objects the pack carries.
//
// The answer must not tell an object another project has from one nobody has
// (spec 31, "no oracle"), so it is built to be the same for both:
//
//   - the walk runs with --missing=print, so an object nobody has is listed
//     (as "?name") rather than failing the walk;
//   - an object counts as sent when own, which sees the quarantine alone, has
//     it: present in the store but not sent, and nonexistent, are one case;
//   - only the first such object in walk order is returned. What follows it may
//     lie below it (a foreign tree's contents, which an absent tree has no way
//     to show), and it is the one whose referrer the pack did carry, so its name
//     is one the client wrote itself;
//   - it carries no path: git knows where it found a present object and not
//     always where a missing one was meant to be.
//
// The walk stops after packObjects+1 objects: the pack holds at most
// packObjects of them, so one of those is not in it, and nothing more is read
// of a foreign history. A tip nobody has fails the walk (or is listed missing);
// either way it is reported as the tip itself (with several tips, the first).
func FirstStrayObject(ctx context.Context, overlay, own *Executor, tips, exclude []string, packObjects int) (string, error) {
	var input strings.Builder
	input.WriteString(strings.Join(tips, "\n") + "\n--not\n")
	for _, sha := range exclude {
		input.WriteString(sha + "\n")
	}
	walkCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := overlay.command(walkCtx, []string{"rev-list", "--objects", "--missing=print", "--stdin"}, RunOptions{ReadOnly: true})
	cmd.Stdin = strings.NewReader(input.String())
	stderr := &limitedBuffer{limit: maxStderrBytes}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", startFailure(err)
	}
	var listed []string
	reader := bufio.NewReaderSize(stdout, 64*1024)
	stoppedEarly := false
	for {
		line, err := reader.ReadString('\n')
		if line != "" {
			sha, _, _ := strings.Cut(strings.TrimSpace(strings.TrimPrefix(line, "?")), " ")
			listed = append(listed, sha)
			if len(listed) > packObjects {
				stoppedEarly = true
				cancel()
				break
			}
		}
		if err != nil {
			break
		}
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if waitErr != nil && !stoppedEarly {
		return tips[0], nil
	}
	if len(listed) == 0 {
		return "", nil
	}
	present, err := own.ObjectTypes(ctx, listed)
	if err != nil {
		return "", err
	}
	for _, sha := range listed {
		if _, ok := present[sha]; !ok {
			return sha, nil
		}
	}
	return "", nil
}

// InstallPack stores a pack read from r in e's repository the way git's
// receive-pack does: its header count decides, fewer than UnpackLimit objects
// become loose objects (unpack-objects) and more are kept as one pack
// (index-pack), both completing thin deltas from the repository's own objects.
// strict makes git check every object.
func InstallPack(ctx context.Context, e *Executor, r io.Reader, strict bool) (CopyResult, error) {
	header := make([]byte, 12)
	if _, err := io.ReadFull(r, header); err != nil {
		if ctx.Err() != nil {
			return CopyResult{}, ctx.Err()
		}
		return CopyResult{}, fmt.Errorf("pack has no header")
	}
	result := CopyResult{Objects: int(binary.BigEndian.Uint32(header[8:12]))}
	if string(header[:4]) != "PACK" {
		return CopyResult{}, fmt.Errorf("data is not a pack")
	}
	args := []string{"unpack-objects", "-q"}
	if result.Objects >= UnpackLimit {
		result.Packed = true
		args = []string{"index-pack", "--stdin", "--fix-thin"}
	}
	if strict {
		args = append(args, "--strict")
	}
	cmd := e.command(ctx, args, RunOptions{})
	cmd.Stdin = io.MultiReader(bytes.NewReader(header), r)
	var out bytes.Buffer
	stderr := &limitedBuffer{limit: maxStderrBytes}
	cmd.Stdout, cmd.Stderr = &out, stderr
	if err := cmd.Start(); err != nil {
		return CopyResult{}, startFailure(err)
	}
	err := cmd.Wait()
	if ctx.Err() != nil {
		return CopyResult{}, ctx.Err()
	}
	if err != nil {
		return CopyResult{}, commandFailure(err, stderr.String())
	}
	return result, nil
}

// BuildPack writes to w a pack of everything reachable from tips and from none
// of exclude, with no delta against an object outside the pack (not thin): a
// receiver that can't complete a pack from its own objects takes it whole.
// It returns how many objects the pack carries.
func (e *Executor) BuildPack(ctx context.Context, w io.Writer, tips, exclude []string) (int, error) {
	var input strings.Builder
	for _, sha := range tips {
		input.WriteString(sha + "\n")
	}
	for _, sha := range exclude {
		input.WriteString("^" + sha + "\n")
	}
	cmd := e.command(ctx, []string{"pack-objects", "--revs", "--stdout", "--delta-base-offset", "-q"}, RunOptions{ReadOnly: true})
	cmd.Stdin = strings.NewReader(input.String())
	stderr := &limitedBuffer{limit: maxStderrBytes}
	cmd.Stderr = stderr
	counter := &headerCounter{w: w}
	cmd.Stdout = counter
	if err := cmd.Start(); err != nil {
		return 0, startFailure(err)
	}
	err := cmd.Wait()
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if err != nil {
		return 0, commandFailure(err, stderr.String())
	}
	return counter.objects(), nil
}

// headerCounter forwards a pack to w and remembers the object count of its
// header.
type headerCounter struct {
	w      io.Writer
	header []byte
}

func (c *headerCounter) Write(p []byte) (int, error) {
	if len(c.header) < 12 {
		c.header = append(c.header, p[:min(len(p), 12-len(c.header))]...)
	}
	return c.w.Write(p)
}

func (c *headerCounter) objects() int {
	if len(c.header) < 12 {
		return 0
	}
	return int(binary.BigEndian.Uint32(c.header[8:12]))
}

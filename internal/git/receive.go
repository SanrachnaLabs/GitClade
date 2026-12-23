package git

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// The git side of receiving a push made through git (spec 30). The checks run
// in the clone, whose objects are not in the store yet, so everything here is
// a method of an Executor that may point at either repository.

// PushedCommit is one commit of a push as the checks read it.
type PushedCommit struct {
	SHA     string
	Parents []string
	Tree    string
	// Author is the author's name, as the commit has it.
	Author string
	// Message is the raw message, exactly as git shows %B.
	Message string
}

// BranchRefHeads lists every branch ref of a validated project ID: names are
// what follows /_b/ in each, in git's order, also a name clade can't read, and
// heads has the head of each branch that it can. Unlike ProjectBranches it
// reads no commit, so it stays quick with thousands of branches. Without main
// there is no project.
func (e *Executor) BranchRefHeads(ctx context.Context, project string) (names []string, heads map[string]string, err error) {
	if err := validate.ProjectID(project); err != nil {
		return nil, nil, err
	}
	prefix := headRefPrefix + project + "/_b/"
	out, err := e.Run(ctx, []string{"for-each-ref", "--format=%(refname)%00%(objectname)", prefix}, RunOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, Failure(err)
	}
	heads = map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		ref, sha, _ := strings.Cut(line, "\x00")
		name, found := strings.CutPrefix(ref, prefix)
		if !found {
			continue
		}
		names = append(names, name)
		if validate.BranchName(name) == nil {
			heads[name] = sha
		}
	}
	if heads["main"] == "" {
		return nil, nil, projectNotFound(project)
	}
	return names, heads, nil
}

// NewCommits lists the commits reachable from any of tips and from none of
// exclude, parents before children.
func (e *Executor) NewCommits(ctx context.Context, tips, exclude []string) (commits []PushedCommit, err error) {
	// With nothing to start from, git log would start at HEAD.
	if len(tips) == 0 {
		return nil, nil
	}
	var input strings.Builder
	input.WriteString(strings.Join(tips, "\n") + "\n--not\n")
	for _, sha := range exclude {
		input.WriteString(sha + "\n")
	}
	out, err := e.Run(ctx, []string{"log", "--stdin", "--topo-order", "--reverse", "--no-show-signature",
		"--format=%H%x00%P%x00%T%x00%an%x00%B%x00"},
		RunOptions{ReadOnly: true, Stdin: strings.NewReader(input.String())})
	if err != nil {
		return nil, Failure(err)
	}
	fields := strings.Split(string(out), "\x00")
	if (len(fields)-1)%5 != 0 || strings.TrimSpace(fields[len(fields)-1]) != "" {
		return nil, fmt.Errorf("invalid commit record")
	}
	for i := 0; i < len(fields)-1; i += 5 {
		commits = append(commits, PushedCommit{SHA: strings.TrimSpace(fields[i]), Parents: strings.Fields(fields[i+1]),
			Tree: fields[i+2], Author: fields[i+3], Message: fields[i+4]})
	}
	return commits, nil
}

// RawChange is one line of git's raw diff output.
type RawChange struct {
	OldMode, NewMode, OldSHA, NewSHA string
	// Status is A, D, M or T (renames are off).
	Status, Path string
}

// DiffPair asks for the changes of Commit against Parent; an empty Parent
// means a root commit, shown against the empty tree.
type DiffPair struct{ Commit, Parent string }

// PairChanges returns, for each commit of the pairs, the union of its raw
// changes against the parents named. Commits without any change are absent.
func (e *Executor) PairChanges(ctx context.Context, pairs []DiffPair) (map[string][]RawChange, error) {
	result := map[string][]RawChange{}
	if len(pairs) == 0 {
		return result, nil
	}
	var input strings.Builder
	for _, pair := range pairs {
		input.WriteString(pair.Commit)
		if pair.Parent != "" {
			input.WriteString(" " + pair.Parent)
		}
		input.WriteString("\n")
	}
	out, err := e.Run(ctx, []string{"diff-tree", "--stdin", "-r", "-z", "--raw", "--no-renames", "--no-abbrev", "--root"},
		RunOptions{ReadOnly: true, Stdin: strings.NewReader(input.String())})
	if err != nil {
		return nil, Failure(err)
	}
	tokens := strings.Split(string(out), "\x00")
	current := ""
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		if token == "" {
			continue
		}
		if token[0] != ':' {
			current = strings.TrimSpace(token)
			continue
		}
		fields := strings.Fields(token[1:])
		if len(fields) != 5 || i+1 >= len(tokens) || current == "" {
			return nil, fmt.Errorf("invalid raw diff record")
		}
		i++
		result[current] = append(result[current], RawChange{OldMode: fields[0], NewMode: fields[1], OldSHA: fields[2], NewSHA: fields[3], Status: fields[4], Path: tokens[i]})
	}
	return result, nil
}

// ObjectSizes returns the size of each named blob that exists; a missing
// object is left out.
func (e *Executor) ObjectSizes(ctx context.Context, shas []string) (map[string]int64, error) {
	sizes := map[string]int64{}
	if len(shas) == 0 {
		return sizes, nil
	}
	out, err := e.Run(ctx, []string{"cat-file", "--batch-check=%(objectname) %(objecttype) %(objectsize)"},
		RunOptions{ReadOnly: true, Stdin: strings.NewReader(strings.Join(shas, "\n") + "\n")})
	if err != nil {
		return nil, Failure(err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[1] != "blob" {
			continue
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid object size")
		}
		sizes[fields[0]] = size
	}
	return sizes, nil
}

// ExistingObjects returns the subset of shas that are objects of this repository.
func (e *Executor) ExistingObjects(ctx context.Context, shas []string) (map[string]bool, error) {
	present := map[string]bool{}
	if len(shas) == 0 {
		return present, nil
	}
	out, err := e.Run(ctx, []string{"cat-file", "--batch-check=%(objectname) %(objecttype)"},
		RunOptions{ReadOnly: true, Stdin: strings.NewReader(strings.Join(shas, "\n") + "\n")})
	if err != nil {
		return nil, Failure(err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] != "missing" {
			present[fields[0]] = true
		}
	}
	return present, nil
}

// StoreIgnored reports which of paths the store's ignore rules match, and only
// those rules: the executor must have an empty WorkTree and a disposable
// IndexFile, so no .gitignore of any project is read (01 §8, sources 2 and 3).
func (e *Executor) StoreIgnored(ctx context.Context, paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	out, err := e.Run(ctx, []string{"check-ignore", "--no-index", "--stdin", "-z"},
		RunOptions{ReadOnly: true, Stdin: strings.NewReader(strings.Join(paths, "\x00") + "\x00"), AllowedExitCodes: []int{1}})
	if err != nil {
		return nil, Failure(err)
	}
	return splitNUL(out), nil
}

// RevListObjects walks every object reachable from tip and not from exclude. It
// fails when one is missing, so it proves a commit is complete in this repository.
func (e *Executor) RevListObjects(ctx context.Context, tip string, exclude []string) error {
	var input strings.Builder
	input.WriteString(tip + "\n--not\n")
	for _, sha := range exclude {
		input.WriteString(sha + "\n")
	}
	_, err := e.Run(ctx, []string{"rev-list", "--objects", "--quiet", "--stdin"}, RunOptions{ReadOnly: true, Stdin: strings.NewReader(input.String())})
	return Failure(err)
}

// UnpackLimit is git's own transfer.unpackLimit default: a push of fewer
// objects is stored as loose objects, a larger one as a pack of its own.
const UnpackLimit = 100

// CopyResult says how a push's objects were stored.
type CopyResult struct {
	// Objects is the number of objects the push sent.
	Objects int
	// Packed is true when they were kept as one new pack (index-pack), false
	// when they became loose objects (unpack-objects).
	Packed bool
}

// CopyObjects sends the objects of tip that the store lacks from the clone into
// the store, as git's receive-pack does: pack-objects in the clone, and the
// pack's header says how many objects follow. Fewer than UnpackLimit are
// written as loose objects by unpack-objects, so many small pushes never pile
// up packs; more are kept whole by index-pack. The pack is a thin one (its
// deltas may use objects of exclude), which both commands complete from the
// store's own objects. Neither process runs a hook.
//
// unpack-objects reads a stream, so Run can't repeat it when maintenance takes
// the folder it is writing to (objectDirRemoved). Both processes are started
// again instead: pack-objects reads the same commits, and an object that was
// already written is simply left as it is.
func CopyObjects(ctx context.Context, clone, store *Executor, tip string, exclude []string) (CopyResult, error) {
	for attempt := 0; ; attempt++ {
		result, err := copyObjects(ctx, clone, store, tip, exclude)
		if !repeatable(attempt, err) {
			return result, err
		}
		if err := pauseBeforeRepeat(ctx, attempt); err != nil {
			return CopyResult{}, err
		}
	}
}

// copyObjects is one try of CopyObjects.
func copyObjects(ctx context.Context, clone, store *Executor, tip string, exclude []string) (CopyResult, error) {
	var input strings.Builder
	input.WriteString(tip + "\n")
	for _, sha := range exclude {
		input.WriteString("^" + sha + "\n")
	}
	pack := clone.command(ctx, []string{"pack-objects", "--revs", "--stdout", "--thin", "--delta-base-offset", "-q"}, RunOptions{ReadOnly: true})
	pack.Stdin = strings.NewReader(input.String())
	packErr := &limitedBuffer{limit: maxStderrBytes}
	pack.Stderr = packErr
	stream, err := pack.StdoutPipe()
	if err != nil {
		return CopyResult{}, err
	}
	if err := pack.Start(); err != nil {
		return CopyResult{}, startFailure(err)
	}
	// Whatever happens, the pack-objects process is reaped and its pipe closed
	// (a consumer that stopped early must not leave it blocked on a full pipe).
	finish := func() error {
		_ = stream.Close()
		return pack.Wait()
	}
	header := make([]byte, 12)
	if _, err := io.ReadFull(stream, header); err != nil {
		packWait := finish()
		if ctx.Err() != nil {
			return CopyResult{}, ctx.Err()
		}
		if packWait != nil {
			return CopyResult{}, commandFailure(packWait, packErr.String())
		}
		return CopyResult{}, fmt.Errorf("pack-objects produced no pack header")
	}
	result := CopyResult{Objects: int(binary.BigEndian.Uint32(header[8:12]))}
	args := []string{"unpack-objects", "-q", "--strict"}
	if string(header[:4]) != "PACK" || result.Objects >= UnpackLimit {
		result.Packed = true
		args = []string{"index-pack", "--stdin", "--fix-thin", "--strict"}
	}
	consumer := store.command(ctx, args, RunOptions{})
	consumer.Stdin = io.MultiReader(bytes.NewReader(header), stream)
	var consumerOut bytes.Buffer
	consumerErr := &limitedBuffer{limit: maxStderrBytes}
	consumer.Stdout, consumer.Stderr = &consumerOut, consumerErr
	if err := consumer.Start(); err != nil {
		_ = finish()
		return CopyResult{}, startFailure(err)
	}
	consumerWait := consumer.Wait()
	packWait := finish()
	if ctx.Err() != nil {
		return CopyResult{}, ctx.Err()
	}
	// A consumer that stopped early breaks pack-objects' pipe, so its own
	// error is the one that says what happened.
	if consumerWait != nil && repeatable(0, commandFailure(consumerWait, consumerErr.String())) {
		return CopyResult{}, commandFailure(consumerWait, consumerErr.String())
	}
	if packWait != nil {
		return CopyResult{}, commandFailure(packWait, packErr.String())
	}
	if consumerWait != nil {
		return CopyResult{}, commandFailure(consumerWait, consumerErr.String())
	}
	return result, nil
}

func startFailure(err error) error {
	if unavailable := gitUnavailable(err); unavailable != nil {
		return unavailable
	}
	return err
}

func commandFailure(err error, stderr string) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return Failure(&CommandError{ExitCode: exit.ExitCode(), Stderr: stderr, Cause: err})
	}
	return err
}

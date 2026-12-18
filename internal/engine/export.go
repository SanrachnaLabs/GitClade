package engine

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// ExportStdout as ExportOptions.To writes the archive to the stdout writer.
const ExportStdout = "-"

const (
	// exportTempMarker joins the target name and a random suffix. The temporary
	// path is a sibling of the target, outside the store, so maintain never
	// sees it; a later export to the same target removes stale ones.
	exportTempMarker = ".clade-tmp-"
	exportStaleAfter = 24 * time.Hour
	// maxSymlinkTarget bounds a symlink blob read into memory.
	maxSymlinkTarget = 64 * 1024
)

type ExportOptions struct {
	Branch, Revision string
	// To is a directory (format dir), an archive file, or ExportStdout.
	To string
	// Format is dir (the default), tar or tgz.
	Format string
}

type ExportResult struct {
	Project, Branch, Commit, Format, To string
	// Files counts exported files and symlinks; Bytes is their content size.
	Files int
	Bytes int64
}

// Export writes exactly the tracked files of one committed revision. It reads
// objects only: no lock is taken, and the workspace is never looked at.
// stdout receives the archive when To is ExportStdout.
func (s *Store) Export(ctx context.Context, project string, in ExportOptions, stdout io.Writer) (ExportResult, error) {
	if err := validate.ProjectID(project); err != nil {
		return ExportResult{}, err
	}
	format := in.Format
	if format == "" {
		format = "dir"
	}
	if format != "dir" && format != "tar" && format != "tgz" {
		return ExportResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: fmt.Sprintf("export format %q must be dir, tar or tgz", format)}
	}
	if in.To == "" {
		return ExportResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "export needs a target path"}
	}
	if in.To == ExportStdout && format == "dir" {
		return ExportResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "a directory can't be written to stdout",
			Hints: []clierr.Hint{clierr.Say("Use --format tar or --format tgz with --to -, or give --to a path.")}}
	}
	target := in.To
	if target != ExportStdout {
		var err error
		if target, err = filepath.Abs(target); err != nil {
			return ExportResult{}, storeIOError("resolve export target", in.To, err)
		}
		// Nothing is created or removed before this check passes.
		if err := s.refuseTargetInsideStore(project, target); err != nil {
			return ExportResult{}, err
		}
	}
	branch, err := selectBranch(in.Branch)
	if err != nil {
		return ExportResult{}, err
	}
	revision := in.Revision
	if revision == "" {
		revision = "HEAD"
	}
	sha, err := s.committedRevision(ctx, project, branch, revision)
	if err != nil {
		return ExportResult{}, err
	}
	commit, err := s.Executor().ReadCommit(ctx, sha)
	if err != nil {
		return ExportResult{}, err
	}
	result := ExportResult{Project: project, Branch: branch, Commit: sha, Format: format, To: target}
	entries, err := s.Executor().ExportEntries(ctx, sha)
	if err != nil {
		return ExportResult{}, err
	}
	if format == "dir" {
		err = s.exportDir(ctx, entries, target, commit.Time, &result)
	} else {
		err = s.exportArchive(ctx, entries, target, format == "tgz", commit.Time, stdout, &result)
	}
	if err != nil {
		return ExportResult{}, err
	}
	return result, nil
}

// refuseTargetInsideStore rejects a target that is the store root or below it,
// comparing real paths so a symlinked parent can't hide it. An export there
// would land in a project workspace, where the next commit would version it,
// or in clade's own directory.
func (s *Store) refuseTargetInsideStore(project, target string) error {
	root, err := realPath(s.Root)
	if err != nil {
		return storeIOError("resolve store root", s.Root, err)
	}
	real, err := realPath(target)
	if err != nil {
		return storeIOError("resolve export target", target, err)
	}
	if rel, err := filepath.Rel(root, real); err != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return &clierr.Error{Code: clierr.InvalidArgument, Message: "--to " + target + " is inside the store " + s.Root,
			Data:  map[string]any{"path": target},
			Hints: []clierr.Hint{clierr.Say("Export outside the store root, for example /tmp/" + path.Base(project) + ".")}}
	}
	return nil
}

// maxSymlinkHops bounds symlink chains followed by realPath.
const maxSymlinkHops = 40

// realPath resolves symlinks in an absolute path that may not exist yet: the
// nearest existing ancestor is resolved and the missing segments are appended.
// A dangling symlink is followed to where it points.
func realPath(p string) (string, error) {
	p = filepath.Clean(p)
	var rest []string
	for hops := 0; ; {
		resolved, err := filepath.EvalSymlinks(p)
		if err == nil {
			for i := len(rest) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, rest[i])
			}
			return resolved, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if info, statErr := os.Lstat(p); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
			// Dangling: continue from the link's target.
			if hops++; hops > maxSymlinkHops {
				return "", err
			}
			link, readErr := os.Readlink(p)
			if readErr != nil {
				return "", readErr
			}
			if !filepath.IsAbs(link) {
				link = filepath.Join(filepath.Dir(p), link)
			}
			p = filepath.Clean(link)
			continue
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", err
		}
		rest = append(rest, filepath.Base(p))
		p = parent
	}
}

func exportTargetExists(path, reason string) error {
	return &clierr.Error{Code: clierr.ExportTargetExists, Message: path + " " + reason,
		Data:  map[string]any{"path": path},
		Hints: []clierr.Hint{clierr.Say("Choose a new path, or remove " + path + " first.")}}
}

// removeEmptyTargetError explains a failed removal of the empty target: only a
// directory that was filled meanwhile is EXPORT_TARGET_EXISTS; anything else
// (a mount point, missing permission) is an I/O failure.
func removeEmptyTargetError(target string, err error) error {
	if errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, fs.ErrExist) {
		return exportTargetExists(target, "already exists and is not an empty directory")
	}
	return storeIOError("replace empty export target", target, err)
}

func (s *Store) exportDir(ctx context.Context, entries []git.TreeEntry, target string, mtime time.Time, result *ExportResult) error {
	replaceEmpty := false
	info, err := os.Lstat(target)
	switch {
	case err == nil:
		if !info.IsDir() {
			return exportTargetExists(target, "already exists and is not a directory")
		}
		names, err := os.ReadDir(target)
		if err != nil {
			return storeIOError("read export target", target, err)
		}
		if len(names) > 0 {
			return exportTargetExists(target, "already exists and is not an empty directory")
		}
		replaceEmpty = true
	case !errors.Is(err, fs.ErrNotExist):
		return storeIOError("inspect export target", target, err)
	}
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return storeIOError("create export parent directory", parent, err)
	}
	removeStaleExportTemps(parent, filepath.Base(target))
	tmp, err := os.MkdirTemp(parent, filepath.Base(target)+exportTempMarker+"*")
	if err != nil {
		return storeIOError("create temporary export directory", parent, err)
	}
	done := false
	defer func() {
		if !done {
			_ = os.RemoveAll(tmp)
		}
	}()
	sink := &dirSink{root: tmp, mtime: mtime, made: map[string]bool{}}
	if err := s.writeExport(ctx, entries, sink, result); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if replaceEmpty {
		// Renaming onto a directory is only portable when it is gone. If
		// someone filled it meanwhile, Remove fails and nothing is replaced.
		if err := os.Remove(target); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return removeEmptyTargetError(target, err)
		}
	}
	if err := os.Rename(tmp, target); err != nil {
		if _, statErr := os.Lstat(target); statErr == nil {
			return exportTargetExists(target, "already exists and is not an empty directory")
		}
		return storeIOError("move export into place", target, err)
	}
	done = true
	return nil
}

func (s *Store) exportArchive(ctx context.Context, entries []git.TreeEntry, target string, compress bool, mtime time.Time, stdout io.Writer, result *ExportResult) error {
	if target == ExportStdout {
		if stdout == nil {
			return errors.New("export to stdout needs a writer")
		}
		return s.writeArchive(ctx, entries, stdout, compress, mtime, result)
	}
	if _, err := os.Lstat(target); err == nil {
		return exportTargetExists(target, "already exists")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return storeIOError("inspect export target", target, err)
	}
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return storeIOError("create export parent directory", parent, err)
	}
	removeStaleExportTemps(parent, filepath.Base(target))
	file, err := os.CreateTemp(parent, filepath.Base(target)+exportTempMarker+"*")
	if err != nil {
		return storeIOError("create temporary export file", parent, err)
	}
	defer func() {
		// Still there only on failure: success removes the temporary name.
		_ = file.Close()
		_ = os.Remove(file.Name())
	}()
	if err := s.writeArchive(ctx, entries, file, compress, mtime, result); err != nil {
		return err
	}
	if err := file.Chmod(0o644); err != nil {
		return storeIOError("set export file mode", file.Name(), err)
	}
	if err := file.Close(); err != nil {
		return storeIOError("write export file", file.Name(), err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// A hard link refuses to replace an existing file, so a target created
	// meanwhile is never overwritten. Where links aren't supported, fall back
	// to a rename after checking again.
	if err := os.Link(file.Name(), target); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return exportTargetExists(target, "already exists")
		}
		if _, statErr := os.Lstat(target); statErr == nil {
			return exportTargetExists(target, "already exists")
		}
		if err := os.Rename(file.Name(), target); err != nil {
			return storeIOError("move export into place", target, err)
		}
	}
	return nil
}

func (s *Store) writeArchive(ctx context.Context, entries []git.TreeEntry, out io.Writer, compress bool, mtime time.Time, result *ExportResult) error {
	buffered := bufio.NewWriterSize(out, 256*1024)
	var top io.Writer = buffered
	var zip *gzip.Writer
	if compress {
		zip = gzip.NewWriter(buffered)
		zip.ModTime = mtime
		top = zip
	}
	sink := &tarSink{tw: tar.NewWriter(top), mtime: mtime, made: map[string]bool{}}
	if err := s.writeExport(ctx, entries, sink, result); err != nil {
		return err
	}
	if zip != nil {
		if err := zip.Close(); err != nil {
			return err
		}
	}
	return buffered.Flush()
}

// exportSink receives the files of an export in tree order.
type exportSink interface {
	File(path string, executable bool, size int64, write func(io.Writer) error) error
	Symlink(path, target string) error
	// Close finishes the output; it is called once, after the last entry.
	Close() error
}

// writeExport streams every entry through one cat-file process.
func (s *Store) writeExport(ctx context.Context, entries []git.TreeEntry, sink exportSink, result *ExportResult) error {
	var blobs *git.BlobReader
	if len(entries) > 0 {
		var err error
		if blobs, err = s.Executor().OpenBlobReader(ctx); err != nil {
			return err
		}
		defer blobs.Close()
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := validate.WorkspacePath(entry.Path, false); err != nil {
			return err
		}
		switch entry.Mode {
		case "100644", "100755":
			err := sink.File(entry.Path, entry.Mode == "100755", entry.Size, func(w io.Writer) error {
				return blobs.Copy(ctx, entry.SHA, entry.Size, w)
			})
			if err != nil {
				return err
			}
		case "120000":
			if entry.Size > maxSymlinkTarget {
				return fmt.Errorf("symlink %s has an unreasonable target size", entry.Path)
			}
			var target bytes.Buffer
			if err := blobs.Copy(ctx, entry.SHA, entry.Size, &target); err != nil {
				return err
			}
			if err := sink.Symlink(entry.Path, target.String()); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unexpected file mode %s for %s", entry.Mode, entry.Path)
		}
		result.Files++
		result.Bytes += entry.Size
	}
	if blobs != nil {
		if err := blobs.Close(); err != nil {
			return err
		}
	}
	return sink.Close()
}

// dirSink writes into a temporary directory. Files are created exclusively and
// symlinks are only created, never followed.
type dirSink struct {
	root  string
	mtime time.Time
	// made lists directories created so far, as slash paths relative to root.
	made map[string]bool
}

func (d *dirSink) abs(rel string) string { return filepath.Join(d.root, filepath.FromSlash(rel)) }

func (d *dirSink) mkdirs(rel string) error {
	if rel == "" || rel == "." || d.made[rel] {
		return nil
	}
	if err := d.mkdirs(path.Dir(rel)); err != nil {
		return err
	}
	abs := d.abs(rel)
	if err := os.Mkdir(abs, 0o755); err != nil {
		if info, statErr := os.Lstat(abs); !errors.Is(err, fs.ErrExist) || statErr != nil || !info.IsDir() {
			return storeIOError("create export directory", abs, err)
		}
	}
	if err := os.Chmod(abs, 0o755); err != nil {
		return storeIOError("set export directory mode", abs, err)
	}
	d.made[rel] = true
	return nil
}

func (d *dirSink) File(rel string, executable bool, size int64, write func(io.Writer) error) error {
	if err := d.mkdirs(path.Dir(rel)); err != nil {
		return err
	}
	abs := d.abs(rel)
	f, err := os.OpenFile(abs, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return storeIOError("create export file", abs, err)
	}
	if err := write(f); err != nil {
		_ = f.Close()
		return err
	}
	mode := os.FileMode(0o644)
	if executable {
		mode = 0o755
	}
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return storeIOError("set export file mode", abs, err)
	}
	if err := f.Close(); err != nil {
		return storeIOError("write export file", abs, err)
	}
	if err := os.Chtimes(abs, d.mtime, d.mtime); err != nil {
		return storeIOError("set export file time", abs, err)
	}
	return nil
}

func (d *dirSink) Symlink(rel, target string) error {
	if err := d.mkdirs(path.Dir(rel)); err != nil {
		return err
	}
	if err := os.Symlink(target, d.abs(rel)); err != nil {
		return storeIOError("create export symlink", d.abs(rel), err)
	}
	return nil
}

func (d *dirSink) Close() error {
	if err := os.Chmod(d.root, 0o755); err != nil {
		return storeIOError("set export directory mode", d.root, err)
	}
	// Writing into a directory changes its time, so set directory times last,
	// deepest first.
	dirs := make([]string, 0, len(d.made))
	for rel := range d.made {
		dirs = append(dirs, rel)
	}
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, rel := range dirs {
		if err := os.Chtimes(d.abs(rel), d.mtime, d.mtime); err != nil {
			return storeIOError("set export directory time", d.abs(rel), err)
		}
	}
	if err := os.Chtimes(d.root, d.mtime, d.mtime); err != nil {
		return storeIOError("set export directory time", d.root, err)
	}
	return nil
}

// tarSink writes a tar stream, with an entry for each directory before the
// first file inside it.
type tarSink struct {
	tw    *tar.Writer
	mtime time.Time
	made  map[string]bool
}

func (t *tarSink) mkdirs(rel string) error {
	if rel == "" || rel == "." || t.made[rel] {
		return nil
	}
	if err := t.mkdirs(path.Dir(rel)); err != nil {
		return err
	}
	t.made[rel] = true
	return t.tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: rel + "/", Mode: 0o755, ModTime: t.mtime})
}

func (t *tarSink) File(rel string, executable bool, size int64, write func(io.Writer) error) error {
	if err := t.mkdirs(path.Dir(rel)); err != nil {
		return err
	}
	mode := int64(0o644)
	if executable {
		mode = 0o755
	}
	if err := t.tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: rel, Mode: mode, Size: size, ModTime: t.mtime}); err != nil {
		return err
	}
	return write(t.tw)
}

func (t *tarSink) Symlink(rel, target string) error {
	if err := t.mkdirs(path.Dir(rel)); err != nil {
		return err
	}
	return t.tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: rel, Linkname: target, Mode: 0o777, ModTime: t.mtime})
}

func (t *tarSink) Close() error { return t.tw.Close() }

// removeStaleExportTemps deletes leftovers of earlier exports to the same
// target that were killed before they could clean up.
func removeStaleExportTemps(parent, base string) {
	names, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	prefix := base + exportTempMarker
	for _, name := range names {
		if !strings.HasPrefix(name.Name(), prefix) {
			continue
		}
		if info, err := name.Info(); err == nil && time.Since(info.ModTime()) > exportStaleAfter {
			_ = os.RemoveAll(filepath.Join(parent, name.Name()))
		}
	}
}

type RefResult struct {
	Project, Branch, Ref, Head string
}

// Ref names a branch's ref for plain git. The branch must exist.
func (s *Store) Ref(ctx context.Context, project, branch string) (RefResult, error) {
	if err := validate.ProjectID(project); err != nil {
		return RefResult{}, err
	}
	branch, err := selectBranch(branch)
	if err != nil {
		return RefResult{}, err
	}
	head, err := s.Executor().BranchHead(ctx, project, branch)
	if err != nil {
		return RefResult{}, err
	}
	return RefResult{Project: project, Branch: branch, Ref: s.BranchRef(project, branch), Head: head}, nil
}

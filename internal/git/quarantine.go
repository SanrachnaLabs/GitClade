package git

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Keep moves the quarantine's objects into the store. Each file is complete and
// named by its content, so one that is there already is replaced by its equal,
// and an interrupted Keep leaves only whole objects.
func (q *Quarantine) Keep(store Config) error {
	from, to := q.ObjectDir(), filepath.Join(store.GitDir, "objects")
	folders, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, folder := range folders {
		// Loose objects are in xx/, packs (git streams a huge file into one) in
		// pack/.
		if !folder.IsDir() || (len(folder.Name()) != 2 && folder.Name() != "pack") {
			continue
		}
		// A folder the store doesn't have moves in one step, which matters for
		// the first commit of a large project. Rename fails if it is there.
		if len(folder.Name()) == 2 && os.Rename(filepath.Join(from, folder.Name()), filepath.Join(to, folder.Name())) == nil {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(from, folder.Name()))
		if err != nil {
			return err
		}
		var names []string
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Name(), "tmp_") {
				names = append(names, entry.Name())
			}
		}
		// git finds a pack by its index, so the index goes last.
		slices.SortStableFunc(names, func(a, b string) int {
			return strings.Count(a, ".idx") - strings.Count(b, ".idx")
		})
		for _, name := range names {
			if err := move(filepath.Join(from, folder.Name(), name), filepath.Join(to, folder.Name(), name)); err != nil {
				return err
			}
		}
	}
	return nil
}

// move renames a file into an object folder, which maintenance may remove while
// it is empty (see objectDirRemoved).
func move(from, to string) error {
	for attempt := 0; ; attempt++ {
		err := os.Rename(from, to)
		if !errors.Is(err, fs.ErrNotExist) || attempt == objectDirRetries {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(to), 0777); err != nil {
			return err
		}
	}
}

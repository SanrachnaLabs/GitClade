package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// StoreConfig is what <root>/.store/config sets. It is a file in git's config
// format, and a store need not have one.
type StoreConfig struct {
	// MaxFileBytes is the largest file clade stores (limits.maxFileSize).
	MaxFileBytes int64
	// TrashKeepDays is how long maintain leaves trash (trash.keepDays).
	TrashKeepDays int64
}

const (
	DefaultMaxFileBytes  int64 = 100 << 20
	DefaultTrashKeepDays int64 = 7
)

// configName is how messages name the file: from the store root, because a
// server's answers reach clients, which are told no paths on its disk.
const configName = ".store/config"

// configCache is the last content of the file and what it said.
type configCache struct {
	mu     sync.Mutex
	data   []byte
	read   bool
	config StoreConfig
	err    error
}

// Config reads .store/config. The file is read at each use, so that an edit
// needs no restart of a server, and git parses it only when its bytes differ
// from the last time: at most once in a command. Without the file no git
// process runs.
func (s *Store) Config(ctx context.Context) (StoreConfig, error) {
	defaults := StoreConfig{MaxFileBytes: DefaultMaxFileBytes, TrashKeepDays: DefaultTrashKeepDays}
	data, err := os.ReadFile(filepath.Join(s.Root, ".store", "config"))
	if errors.Is(err, os.ErrNotExist) {
		return defaults, nil
	}
	if err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err // without the path
		}
		return StoreConfig{}, invalidConfig("can't be read: " + err.Error())
	}
	c := &s.configCache
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.read && bytes.Equal(c.data, data) {
		return c.config, c.err
	}
	config, err := s.parseConfig(ctx, data, defaults)
	if err != nil && clierr.From(err).Code != clierr.InvalidConfig {
		return StoreConfig{}, err // git didn't run to its end: try again next time
	}
	c.data, c.read, c.config, c.err = data, true, config, err
	return config, err
}

func (s *Store) parseConfig(ctx context.Context, data []byte, config StoreConfig) (StoreConfig, error) {
	out, err := s.Executor().Run(ctx, []string{"config", "--file", "-", "--no-includes", "--list", "-z"}, git.RunOptions{Stdin: bytes.NewReader(data), ReadOnly: true})
	if err != nil {
		var failed *git.CommandError
		if ctx.Err() == nil && errors.As(err, &failed) {
			problem, _, _ := strings.Cut(strings.TrimPrefix(failed.Stderr, "fatal: "), "\n")
			// The message starts with the file, so git's "in standard input" goes.
			return StoreConfig{}, invalidConfig(strings.ReplaceAll(problem, " in standard input", ""))
		}
		return StoreConfig{}, git.Failure(err)
	}
	// Each entry is "key\nvalue", or just the key when it has no "=".
	for _, entry := range strings.Split(string(out), "\x00") {
		if entry == "" {
			continue
		}
		key, value, _ := strings.Cut(entry, "\n")
		n, ok := configNumber(value)
		switch key {
		case "limits.maxfilesize":
			if !ok || n < 1 {
				return StoreConfig{}, invalidConfig(fmt.Sprintf("invalid value %q for limits.maxFileSize: it is a number of bytes above 0, which may end in k, m or g", value))
			}
			config.MaxFileBytes = n
		case "trash.keepdays":
			if !ok || n < 0 {
				return StoreConfig{}, invalidConfig(fmt.Sprintf("invalid value %q for trash.keepDays: it is a number of days, 0 or more", value))
			}
			config.TrashKeepDays = n
		default:
			// A mistyped key that did nothing would be worse than an error.
			return StoreConfig{}, invalidConfig(fmt.Sprintf("unknown key %q", key))
		}
	}
	return config, nil
}

// configNumber reads a whole number as git does: k, m and g multiply by 1024.
func configNumber(value string) (int64, bool) {
	unit := int64(1)
	if value != "" {
		switch value[len(value)-1] {
		case 'k', 'K':
			unit = 1 << 10
		case 'm', 'M':
			unit = 1 << 20
		case 'g', 'G':
			unit = 1 << 30
		}
	}
	if unit > 1 {
		value = value[:len(value)-1]
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n > math.MaxInt64/unit || n < math.MinInt64/unit {
		return 0, false
	}
	return n * unit, true
}

func invalidConfig(problem string) error {
	return &clierr.Error{Code: clierr.InvalidConfig, Message: configName + ": " + problem,
		Hints: []clierr.Hint{clierr.Say("Fix or remove " + configName + " in the store. Its keys are limits.maxFileSize and trash.keepDays.")}}
}

// readableBytes names a size in the largest unit that holds it exactly.
func readableBytes(n int64) string {
	for _, unit := range []struct {
		size int64
		name string
	}{{1 << 30, "GiB"}, {1 << 20, "MiB"}, {1 << 10, "KiB"}} {
		if n >= unit.size && n%unit.size == 0 {
			return fmt.Sprintf("%d %s", n/unit.size, unit.name)
		}
	}
	return fmt.Sprintf("%d bytes", n)
}

package git

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

type Version struct{ Major, Minor, Patch int }

func (v Version) String() string { return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch) }

var versionPattern = regexp.MustCompile(`^git version ([0-9]+)\.([0-9]+)(?:\.([0-9]+))?(?:[ .-].*)?$`)

func ParseVersion(output string) (Version, error) {
	match := versionPattern.FindStringSubmatch(strings.TrimSpace(output))
	if match == nil {
		return Version{}, unsupportedVersion("could not parse git version")
	}
	var numbers [3]int
	for i := range numbers {
		if match[i+1] == "" {
			continue
		}
		n, err := strconv.Atoi(match[i+1])
		if err != nil {
			return Version{}, unsupportedVersion("could not parse git version")
		}
		numbers[i] = n
	}
	return Version{Major: numbers[0], Minor: numbers[1], Patch: numbers[2]}, nil
}

func (e *Executor) Version(ctx context.Context) (Version, error) {
	output, err := e.Run(ctx, []string{"--version"}, RunOptions{ReadOnly: true})
	if err != nil {
		return Version{}, Failure(err)
	}
	return ParseVersion(string(output))
}

func CheckVersion(version Version) error {
	if version.Major < 2 || (version.Major == 2 && version.Minor < 45) {
		return unsupportedVersion("git " + version.String() + " is older than the required 2.45")
	}
	return nil
}

func (e *Executor) CheckVersion(ctx context.Context) error {
	key, keyErr := gitExecutableKey()
	version, err := e.Version(ctx)
	if err != nil {
		return err
	}
	if err := CheckVersion(version); err != nil {
		return err
	}
	if after, err := gitExecutableKey(); keyErr == nil && err == nil && key == after {
		e.saveVersion(versionCache{Executable: key, Version: version})
	}
	return nil
}

type executableKey struct {
	Path        string
	Size, Mtime int64
}

type versionCache struct {
	Executable executableKey
	Version    Version
}

func gitExecutableKey() (executableKey, error) {
	path, err := exec.LookPath("git")
	if err != nil {
		return executableKey{}, err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return executableKey{}, err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return executableKey{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return executableKey{}, err
	}
	return executableKey{Path: path, Size: info.Size(), Mtime: info.ModTime().UnixNano()}, nil
}

// CheckVersionCached treats every cache failure as a miss. Init deliberately
// calls CheckVersion instead. No lock is needed: concurrent atomic replacements
// can at worst cause another version check.
func (e *Executor) CheckVersionCached(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	key, keyErr := gitExecutableKey()
	if keyErr == nil {
		file, err := os.Open(e.versionCachePath())
		if err == nil {
			data, readErr := io.ReadAll(io.LimitReader(file, 4096))
			_ = file.Close()
			var cached versionCache
			if readErr == nil && json.Unmarshal(data, &cached) == nil && cached.Executable == key && CheckVersion(cached.Version) == nil {
				return nil
			}
		}
	}
	return e.CheckVersion(ctx)
}

func (e *Executor) versionCachePath() string {
	return filepath.Join(e.config.Root, ".store", "tmp", "git-version")
}

func (e *Executor) saveVersion(cached versionCache) {
	data, err := json.Marshal(cached)
	if err != nil {
		return
	}
	file, err := os.CreateTemp(filepath.Dir(e.versionCachePath()), "git-version-")
	if err != nil {
		return
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr == nil && closeErr == nil {
		_ = os.Rename(file.Name(), e.versionCachePath())
	}
}

func unsupportedVersion(message string) error {
	return &clierr.Error{
		Code: clierr.GitUnsupported, Message: message,
		Hints: []clierr.Hint{clierr.Say("Install git 2.45 or newer and put it on PATH.")},
	}
}

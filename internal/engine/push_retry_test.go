package engine

import (
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

// failingGit puts a git in front of PATH whose first `fails` unpack-objects
// stop with message, without reading their input, as git does when maintenance
// takes the folder it writes to. The returned func counts its calls.
func failingGit(t *testing.T, message string, fails int) func() int {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	script := `#!/bin/sh
case " $* " in *" unpack-objects "*)
	echo x >> '` + calls + `'
	if [ "$(wc -l < '` + calls + `')" -le ` + strconv.Itoa(fails) + ` ]; then
		echo '` + message + `' >&2
		echo 'fatal: failed to write object' >&2
		exit 128
	fi ;;
esac
exec '` + real + `' "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() int {
		data, _ := os.ReadFile(calls)
		return strings.Count(string(data), "\n")
	}
}

// Maintenance can remove the folder a small push's objects are being written
// to; git can't repeat unpack-objects itself, so the push runs it again.
func TestSmallPushRepeatsTheCopyMaintenanceBroke(t *testing.T) {
	const removed = "error: unable to create temporary file: "
	for _, test := range []struct {
		name, message string
		fails, calls  int
		moves         bool
	}{
		{"once", removed + "No such file or directory", 1, 2, true},
		{"once on macOS", removed + "Invalid argument", 1, 2, true},
		{"another error", removed + "Permission denied", 1, 1, false},
		{"every time", removed + "No such file or directory", 100, 11, false},
	} {
		for _, server := range []bool{false, true} {
			name := "local " + test.name
			if server {
				name = "server " + test.name
			}
			t.Run(name, func(t *testing.T) {
				f := refusedPushFixture(t)
				// Too large for a pipe's buffer: pack-objects is still writing
				// when unpack-objects stops, and fails too.
				large := make([]byte, 1<<20)
				if _, err := rand.Read(large); err != nil {
					t.Fatal(err)
				}
				tip := f.c.commit("new.bin", string(large), "Add new")
				calls := failingGit(t, test.message, test.fails)
				err := f.push(t, context.Background(), server, MainBranch, tip, f.p.Head)
				if got := calls(); got != test.calls {
					t.Errorf("unpack-objects ran %d times, want %d", got, test.calls)
				}
				head := branchHead(t, f.s, f.p.Project, MainBranch)
				if !test.moves {
					wantCode(t, err, clierr.GitFailed)
					if head != f.p.Head {
						t.Errorf("main moved to %s", head)
					}
					return
				}
				if err != nil {
					t.Fatalf("push: %v %v", err, clierr.From(err).Details)
				}
				if head != tip || len(f.stored(t, tip, "new.bin")) != 3 {
					t.Errorf("main = %s, stored %v", head, f.stored(t, tip, "new.bin"))
				}
			})
		}
	}
}

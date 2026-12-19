package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestLooseWritesSurviveObjectDirRemoval hammers loose-object writers while
// maintenance removes empty objects/xx directories, the way repack -d and
// prune do (spec 04 §5). A writer that has just created a directory can lose
// it again before it opens its temporary file; git then fails with ENOENT or
// (macOS) EINVAL. Executor.Run must absorb that, so every write succeeds.
func TestLooseWritesSurviveObjectDirRemoval(t *testing.T) {
	e := testExecutor(t)
	objects := filepath.Join(e.config.GitDir, "objects")
	const writers = 6
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	stop := make(chan struct{})
	var background sync.WaitGroup
	var removed atomic.Int64
	// The real thing: repack -d / prune-packed / prune in a loop.
	background.Add(2)
	go func() {
		defer background.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := e.Maintain(ctx, false); err != nil {
				t.Errorf("maintain: %v", err)
				return
			}
		}
	}()
	// The same rmdir, as fast as possible, so the window is hit every run.
	go func() {
		defer background.Done()
		names := make([]string, 256)
		for i := range names {
			names[i] = filepath.Join(objects, fmt.Sprintf("%02x", i))
		}
		for {
			select {
			case <-stop:
				return
			default:
			}
			for _, name := range names {
				if os.Remove(name) == nil { // fails unless empty
					removed.Add(1)
				}
			}
		}
	}()
	var writes atomic.Int64
	var failures atomic.Int64
	var group sync.WaitGroup
	deadline := time.Now().Add(4 * time.Second)
	for w := 0; w < writers; w++ {
		group.Add(1)
		go func(w int) {
			defer group.Done()
			for i := 0; time.Now().Before(deadline); i++ {
				_, err := e.Run(ctx, []string{"hash-object", "-w", "--stdin"}, RunOptions{
					Stdin: strings.NewReader(fmt.Sprintf("writer %d object %d\n", w, i)),
				})
				writes.Add(1)
				if err != nil {
					failures.Add(1)
					t.Errorf("writer %d write %d: %v", w, i, Failure(err))
					return
				}
			}
		}(w)
	}
	group.Wait()
	close(stop)
	background.Wait()
	if failures.Load() > 0 {
		t.Fatalf("%d of %d writes failed", failures.Load(), writes.Load())
	}
	t.Logf("%d writes, %d object directories removed under them", writes.Load(), removed.Load())
}

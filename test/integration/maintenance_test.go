package integration

import (
	"fmt"
	"strconv"
	"testing"
)

func TestMaintainWhileTenProcessesCommit(t *testing.T) {
	root := store(t)
	for i := 0; i < 10; i++ {
		mustRun(t, root, "create", fmt.Sprintf("apps/p-%d", i))
	}
	stop, ready := make(chan struct{}), make(chan struct{})
	type maintenanceResult struct {
		runs    int
		failure *result
	}
	done := make(chan maintenanceResult, 1)
	go func() {
		runs := 0
		for {
			args := []string{"maintain"}
			if runs%2 == 0 {
				args = append(args, "--full")
			}
			r := run(root, args...)
			if runs == 0 {
				close(ready)
			}
			runs++
			if r.code != 0 {
				done <- maintenanceResult{runs, &r}
				return
			}
			select {
			case <-stop:
				done <- maintenanceResult{runs, nil}
				return
			default:
			}
		}
	}()
	<-ready
	results := parallel(10, func(i int) result {
		return collect(workerCommand(root, "writer", fmt.Sprintf("apps/p-%d", i), strconv.Itoa(i), "30s"))
	})
	close(stop)
	maintenance := <-done
	if maintenance.failure != nil || maintenance.runs < 2 {
		t.Fatalf("maintenance ran %d times: %+v", maintenance.runs, maintenance.failure)
	}
	for i, r := range results {
		if r.code != 0 {
			t.Fatalf("writer %d: %+v", i, r)
		}
		project := fmt.Sprintf("apps/p-%d", i)
		if count := gitRun(t, root, "rev-list", "--count", mainRef(project)); count != "11" {
			t.Fatalf("project %d: %s commits; want 11", i, count)
		}
		if got := mustRun(t, root, "cat", project, "writer-"+strconv.Itoa(i)).stdout; got != "10\n" {
			t.Fatalf("project %d content: %q", i, got)
		}
		mustRun(t, root, "log", project, "--stat")
	}
	fsck(t, root)
}

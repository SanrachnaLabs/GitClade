package engine

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// BenchmarkChangesPoll10000 times one `clade changes --since` call, without
// the process start, on a store with 10,000 branches (roadmap spec 12: under
// 200 ms with one of them changed). The refs are written straight with git:
// the poll reads refs, not workspaces.
func BenchmarkChangesPoll10000(b *testing.B) {
	ctx := context.Background()
	s, err := Init(ctx, Options{Root: b.TempDir()}, []string{"apps/**/"})
	if err != nil {
		b.Fatal(err)
	}
	seed, err := s.Create(ctx, projectOptions(), "apps/seed", CreateOptions{Message: "Seed"})
	if err != nil {
		b.Fatal(err)
	}
	other, err := s.Create(ctx, projectOptions(), "apps/seed-two", CreateOptions{Message: "Seed two", Adopt: false})
	if err != nil {
		b.Fatal(err)
	}
	var input strings.Builder
	for i := 0; i < 10000; i++ {
		fmt.Fprintf(&input, "create refs/heads/projects/apps/bench-%05d/_b/main %s\n", i, seed.Head)
	}
	if _, err := s.Executor().Run(ctx, []string{"update-ref", "-m", "clade create agent:bench", "--stdin"}, git.RunOptions{Stdin: strings.NewReader(input.String())}); err != nil {
		b.Fatal(git.Failure(err))
	}
	cursor, err := s.Changes(ctx, ChangesOptions{})
	if err != nil {
		b.Fatal(err)
	}

	b.Run("NoChange", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			result, err := s.Changes(ctx, ChangesOptions{Since: cursor.Cursor})
			if err != nil || len(result.Changes) != 0 || result.Cursor != cursor.Cursor {
				b.Fatalf("poll = %+v, %v", result, err)
			}
		}
	})

	if _, err := s.Executor().Run(ctx, []string{"update-ref", "-m", "clade commit agent:bench", "refs/heads/projects/apps/bench-04242/_b/main", other.Head}, git.RunOptions{}); err != nil {
		b.Fatal(git.Failure(err))
	}
	b.Run("OneChanged", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			result, err := s.Changes(ctx, ChangesOptions{Since: cursor.Cursor})
			if err != nil || len(result.Changes) != 1 || result.Changes[0].Project != "apps/bench-04242" {
				b.Fatalf("poll = %+v, %v", result, err)
			}
		}
	})

	rolling, err := s.Changes(ctx, ChangesOptions{})
	if err != nil {
		b.Fatal(err)
	}
	// Keep stepping forward across testing's calibration runs too. This
	// exercises growing chains and full checkpoints, with a fresh cursor
	// written by each timed poll.
	iteration := 0
	b.Run("RollingOneChange", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			if iteration%10000 == 4242 {
				iteration++
			}
			index := iteration % 10000
			head := other.Head
			if iteration/10000%2 == 1 {
				head = seed.Head
			}
			iteration++
			project := fmt.Sprintf("apps/bench-%05d", index)
			ref := "refs/heads/projects/" + project + "/_b/main"
			if _, err := s.Executor().Run(ctx, []string{"update-ref", "-m", "clade commit agent:bench", ref, head}, git.RunOptions{}); err != nil {
				b.Fatal(git.Failure(err))
			}
			b.StartTimer()
			result, err := s.Changes(ctx, ChangesOptions{Since: rolling.Cursor})
			if err != nil || len(result.Changes) != 1 || result.Changes[0].Project != project {
				b.Fatalf("poll = %+v, %v", result, err)
			}
			rolling = result
		}
	})
}

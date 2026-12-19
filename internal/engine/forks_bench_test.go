package engine

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// fleet builds a store with `templates` templates of `forks` children each.
// One fork per template is real (create, then fork); the rest are refs
// pointing at that fork commit, written in one git call, since forks reads
// refs and history, not workspaces (the same shortcut as the change-feed
// benchmark).
func fleet(b *testing.B, templates, forks int) *Store {
	b.Helper()
	ctx := context.Background()
	s, err := Init(ctx, Options{Root: b.TempDir()}, []string{"apps/**/", "templates/*/"})
	if err != nil {
		b.Fatal(err)
	}
	var refs strings.Builder
	for t := 0; t < templates; t++ {
		template := fmt.Sprintf("templates/t%02d", t)
		if _, err := s.Create(ctx, projectOptions(), template, CreateOptions{Message: "Template"}); err != nil {
			b.Fatal(err)
		}
		first := fmt.Sprintf("apps/t%02d-c000", t)
		fork, err := s.Fork(ctx, projectOptions(), template, first, ForkOptions{})
		if err != nil {
			b.Fatal(err)
		}
		for i := 1; i < forks; i++ {
			fmt.Fprintf(&refs, "create refs/heads/projects/apps/t%02d-c%03d/_b/main %s\n", t, i, fork.Head)
		}
	}
	if _, err := s.Executor().Run(ctx, []string{"update-ref", "-m", "clade fork agent:bench", "--stdin"}, git.RunOptions{Stdin: strings.NewReader(refs.String())}); err != nil {
		b.Fatal(git.Failure(err))
	}
	return s
}

func dropLineageCaches(b *testing.B, s *Store) {
	b.Helper()
	if err := os.RemoveAll(s.Root + "/.store/lineage"); err != nil {
		b.Fatal(err)
	}
}

// BenchmarkForks100Children times `clade forks` on a template with 100
// children, without the process start (roadmap spec 20: under 1 s). Warm is
// the usual case, with every cache current. Cold has no caches, so every
// project's history is walked.
func BenchmarkForks100Children(b *testing.B) {
	s := fleet(b, 1, 100)
	ctx := context.Background()
	check := func(b *testing.B) {
		page, err := s.Forks(ctx, "templates/t00", ForksOptions{Limit: 200})
		if err != nil || len(page.Rows) != 100 {
			b.Fatalf("forks = %d rows, %v", len(page.Rows), err)
		}
	}
	check(b) // writes the caches
	b.Run("Warm", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			check(b)
		}
	})
	b.Run("Cold", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			dropLineageCaches(b, s)
			b.StartTimer()
			check(b)
		}
	})
	b.Run("MissingWarm", func(b *testing.B) {
		head := mainHead2(b, s, "templates/t00")
		check(b)
		for i := 0; i < b.N; i++ {
			page, err := s.ForksMissing(ctx, "templates/t00", MissingOptions{Revision: head, Limit: 200, All: true})
			if err != nil || len(page.Rows) != 100 {
				b.Fatalf("missing = %d rows, %v", len(page.Rows), err)
			}
		}
	})
}

func mainHead2(b *testing.B, s *Store, project string) string {
	b.Helper()
	head, err := s.Executor().ProjectHead(context.Background(), project)
	if err != nil {
		b.Fatal(err)
	}
	return head
}

// BenchmarkForksTemplates1000 times `clade forks --templates` on 1,000
// projects (10 templates with 99 forks each, and the templates): under 2 s.
func BenchmarkForksTemplates1000(b *testing.B) {
	s := fleet(b, 10, 99)
	ctx := context.Background()
	check := func(b *testing.B) {
		page, err := s.Templates(ctx, 200, "")
		if err != nil || len(page.Rows) != 10 || page.Rows[0].Forks != 99 {
			b.Fatalf("templates = %+v, %v", page.Rows, err)
		}
	}
	check(b)
	b.Run("Warm", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			check(b)
		}
	})
	b.Run("Cold", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			dropLineageCaches(b, s)
			b.StartTimer()
			check(b)
		}
	})
}

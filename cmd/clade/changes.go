package main

import (
	"context"
	"strconv"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/engine"
)

func runChanges(ctx context.Context, inv invocation) error {
	v := inv.flags
	limit := v.limit
	if v.limitSet && limit == 0 {
		limit = -1 // 0 means "default" to the engine; an explicit 0 is an error
	}
	result, err := inv.store.Changes(ctx, engine.ChangesOptions{
		Since: v.since, Projects: v.projects, AllBranches: v.allBranches, Limit: limit, Wait: v.wait,
	})
	if err != nil {
		return err
	}
	if inv.output.json {
		for _, c := range result.Changes {
			if err := inv.output.JSON(newFeedChangeJSON(c)); err != nil {
				return err
			}
		}
		if result.Omitted > 0 {
			inv.output.Note("%d more %s not shown; the next call with this cursor picks up from there. clade list shows every current head.",
				result.Omitted, plural(result.Omitted, "change", "changes"))
		}
		return inv.output.JSON(feedCursorJSON{Schema: schemaVersion, Cursor: result.Cursor, Omitted: result.Omitted})
	}
	rows := make([][6]string, len(result.Changes))
	var width [5]int
	for i, c := range result.Changes {
		actor := c.Actor
		if actor == "" {
			actor = "-"
		}
		if earlier := len(c.Updates) - 1; earlier > 0 {
			actor += " (+" + strconv.Itoa(earlier) + " earlier)"
		}
		rows[i] = [6]string{timeJSON(c.Time), c.Project, c.Branch, shortOrDash(c.Old) + ".." + shortOrDash(c.New), c.Op, actor}
		for col := 0; col < 5; col++ {
			width[col] = max(width[col], len(rows[i][col]))
		}
	}
	for _, row := range rows {
		var line strings.Builder
		for col := 0; col < 5; col++ {
			line.WriteString(row[col])
			line.WriteString(strings.Repeat(" ", width[col]-len(row[col])+2))
		}
		line.WriteString(row[5])
		inv.output.Result("%s\n", line.String())
	}
	if result.Omitted > 0 {
		inv.output.Note("%d more %s not shown; the next call with the cursor below picks up from there. clade list shows every current head.",
			result.Omitted, plural(result.Omitted, "change", "changes"))
	}
	inv.output.Result("cursor: %s\n", result.Cursor)
	return nil
}

func shortOrDash(sha string) string {
	if sha == "" {
		return "-"
	}
	return sha[:min(12, len(sha))]
}

type feedUpdateJSON struct {
	Time  string  `json:"time"`
	Op    string  `json:"op"`
	Actor string  `json:"actor,omitempty"`
	Old   *string `json:"old"`
	New   *string `json:"new"`
}

type feedChangeJSON struct {
	Schema  int              `json:"schema"`
	Project string           `json:"project"`
	Branch  string           `json:"branch"`
	Old     *string          `json:"old"`
	New     *string          `json:"new"`
	Time    string           `json:"time"`
	Op      string           `json:"op"`
	Actor   string           `json:"actor,omitempty"`
	Updates []feedUpdateJSON `json:"updates"`
}

type feedCursorJSON struct {
	Schema  int    `json:"schema"`
	Cursor  string `json:"cursor"`
	Omitted int    `json:"omitted,omitempty"`
}

// nullable is a SHA, or JSON null for a branch that doesn't exist.
func nullable(sha string) *string {
	if sha == "" {
		return nil
	}
	return &sha
}

func newFeedChangeJSON(c engine.Change) feedChangeJSON {
	out := feedChangeJSON{Schema: schemaVersion, Project: c.Project, Branch: c.Branch, Old: nullable(c.Old), New: nullable(c.New),
		Time: timeJSON(c.Time), Op: c.Op, Actor: c.Actor, Updates: []feedUpdateJSON{}}
	for _, u := range c.Updates {
		out.Updates = append(out.Updates, feedUpdateJSON{Time: timeJSON(u.Time), Op: u.Op, Actor: u.Actor, Old: nullable(u.Old), New: nullable(u.New)})
	}
	return out
}

package main

import (
	"context"
	"fmt"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/git"
)

func runMaintain(ctx context.Context, inv invocation) error {
	result, err := inv.store.Maintain(ctx, inv.flags.full)
	if err != nil {
		return err
	}
	mode := "default"
	if result.Full {
		mode = "full"
	}
	if inv.output.json {
		return inv.output.JSON(maintainJSON{Schema: schemaVersion, Mode: mode,
			Before:       objectsJSON{Loose: result.Before.Loose, Packs: result.Before.Packs, Bytes: result.Before.Bytes},
			After:        objectsJSON{Loose: result.After.Loose, Packs: result.After.Packs, Bytes: result.After.Bytes},
			TrashRemoved: result.TrashRemoved, TmpRemoved: result.TmpRemoved, SnapshotsRemoved: result.SnapshotsRemoved, SnapshotBytesRemoved: result.SnapshotBytesRemoved, RolloutsRemoved: result.RolloutsRemoved, LineageRefreshed: result.LineageRefreshed, DurationMS: result.Duration.Milliseconds(), Notes: result.Notes})
	}
	inv.output.Result("maintained store (%s)\nobjects: %s -> %s\ntrash removed: %d\ntmp removed: %d\nsnapshots removed: %d\nrollouts removed: %d\nlineage refreshed: %d\ntook: %s\n",
		mode, formatObjectStats(result.Before), formatObjectStats(result.After), result.TrashRemoved, result.TmpRemoved, result.SnapshotsRemoved, result.RolloutsRemoved, result.LineageRefreshed, result.Duration.Round(100*time.Millisecond))
	for _, note := range result.Notes {
		inv.output.Note("%s", note)
	}
	return nil
}

func formatObjectStats(stats git.ObjectStats) string {
	noun := "packs"
	if stats.Packs == 1 {
		noun = "pack"
	}
	return fmt.Sprintf("%d loose, %d %s, %.1f MiB", stats.Loose, stats.Packs, noun, float64(stats.Bytes)/(1024*1024))
}

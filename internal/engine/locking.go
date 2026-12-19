package engine

// Lock order for all commands (S = shared, X = exclusive, - = none):
//
// Command                         Creation  Project  Name  Branch
// create, fork                    X         X        -     X (main)
// delete                          X         X        -     X (all, main first, then sorted)
// status, commit, restore         -         S        -     X
// diff --to WORKSPACE             -         S        -     X
// merge                           -         S        -     X (--into only)
// update, update --all-forks-of   -         S        -     X (target only; a rollout takes these per project and holds none across projects)
// emancipate, rejoin              -         S        -     X (main)
// branch create, branch delete    -         S        X     X
// list, info, log, cat, ls, diff  -         -        -     -
// branch list                     -         -        -     -
// init, help                      -         -        -     -
// maintain                        -         -        -     - (maintenance X, no wait)
//
// The name lock is per first segment of a branch name, so creating or
// deleting "agent" and "agent/x" never interleave; other names run in parallel.
// Acquire left to right, release right to left. init owns a new store through
// exclusive mkdir; fork builds its private scratch workspace before locking.
// Read commands use immutable committed snapshots and never acquire a flock.
// Heads for workspace operations must be read AFTER acquiring their locks, so
// a commit waiting behind delete cannot recreate the deleted project's ref.

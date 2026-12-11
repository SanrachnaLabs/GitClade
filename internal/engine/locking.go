package engine

// Lock order for all commands (S = shared, X = exclusive, - = none):
//
// Command                         Creation  Project  Branch
// create, fork, delete            X         X        X
// status, commit, restore         -         S        X
// diff --to WORKSPACE             -         S        X
// list, info, log, cat, ls, diff   -         -        -
// init, help                      -         -        -
// maintain                        -         -        - (maintenance X, no wait)
//
// Acquire left to right, release right to left. init owns a new store through
// exclusive mkdir; fork builds its private scratch workspace before locking.
// Read commands use immutable committed snapshots and never acquire a flock.
// Heads for workspace operations must be read AFTER acquiring their locks, so
// a commit waiting behind delete cannot recreate the deleted project's ref.

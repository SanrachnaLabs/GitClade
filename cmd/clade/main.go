package main

import (
	"context"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/SanrachnaLabs/GitClade/internal/remotehelper"
)

func main() {
	os.Exit(mainExitCode())
}

func mainExitCode() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The first signal asks the command to stop, or to finish what it can't
	// leave half done. A second one ends clade the usual way.
	context.AfterFunc(ctx, stop)
	// Git runs clade:: URLs through a program called git-remote-clade. It is the
	// same binary, started under that name (spec 30).
	if filepath.Base(os.Args[0]) == remotehelper.Name {
		return remotehelper.Run(ctx, os.Args[1:], remotehelper.Env{In: os.Stdin, Out: os.Stdout, Err: os.Stderr, Getenv: os.Getenv})
	}
	return newApp(os.Stdout, os.Stderr, os.Getenv).run(ctx, os.Args[1:])
}

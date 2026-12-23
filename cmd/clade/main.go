package main

import (
	"context"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/remotehelper"
)

func main() {
	os.Exit(mainExitCode())
}

func mainExitCode() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Git runs clade:: URLs through a program called git-remote-clade. It is the
	// same binary, started under that name (spec 30).
	helper := filepath.Base(os.Args[0]) == remotehelper.Name
	// The first signal asks the command to stop, or to finish what it can't
	// leave half done. A second one ends clade the usual way.
	context.AfterFunc(ctx, func() {
		// Git passes the signal that ends it on to its helper, which so gets
		// one Ctrl-C twice, at once. Those two are one.
		if helper {
			time.Sleep(time.Second)
		}
		stop()
	})
	if helper {
		return remotehelper.Run(ctx, os.Args[1:], remotehelper.Env{In: os.Stdin, Out: os.Stdout, Err: os.Stderr, Getenv: os.Getenv})
	}
	return newApp(os.Stdout, os.Stderr, os.Getenv).run(ctx, os.Args[1:])
}

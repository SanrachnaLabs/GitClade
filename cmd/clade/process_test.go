package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/engine"
)

var cliTestDir string

func TestMain(m *testing.M) {
	code := m.Run()
	if cliTestDir != "" {
		_ = os.RemoveAll(cliTestDir)
	}
	os.Exit(code)
}

var cliScratch = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "clade-cli-")
	cliTestDir = dir
	return dir, err
})

var cliFixture = sync.OnceValues(func() (string, error) {
	dir, err := cliScratch()
	if err != nil {
		return "", err
	}
	root := filepath.Join(dir, "store")
	_, err = engine.Init(context.Background(), engine.Options{Root: root}, []string{"apps/**/", "templates/*/"})
	return root, err
})

// Build the executable once for the tests that run it or its remote helper.
var buildClade = sync.OnceValues(func() (string, error) {
	dir, err := cliScratch()
	if err != nil {
		return "", err
	}
	binary := filepath.Join(dir, "clade")
	goTool := filepath.Join(runtime.GOROOT(), "bin", "go")
	if output, err := exec.Command(goTool, "build", "-o", binary, ".").CombinedOutput(); err != nil {
		return "", fmt.Errorf("build clade: %w\n%s", err, output)
	}
	if err := os.Symlink(binary, filepath.Join(dir, engine.HelperName)); err != nil {
		return "", err
	}
	return binary, nil
})

func builtClade(t *testing.T) string {
	t.Helper()
	binary, err := buildClade()
	if err != nil {
		t.Fatal(err)
	}
	return binary
}

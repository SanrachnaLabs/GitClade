package serve

import (
	"bytes"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// A push that has started to change files finishes even when the grace period
// is over (04 §6), so Serve has to wait for it: the process ends after Serve,
// and would leave the branch without its workspace, or the other way round.
func TestForcedShutdownWaitsForAPushPastThePointOfNoReturn(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.ShutdownGrace = 100 * time.Millisecond })
	head := f.create("apps/x", map[string]string{"a": "a\n"})
	tok := f.token("t", "agent:t", true, "apps/x")

	// A git in front of the real one takes a while to move the ref.
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	began, ended := filepath.Join(dir, "began"), filepath.Join(dir, "ended")
	script := "#!/bin/sh\ncase \" $* \" in *' update-ref '*) : >'" + began + "'; sleep 1; '" + realGit + "' \"$@\"; s=$?; : >'" + ended + "'; exit $s;; esac\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	url, stop, served := running(t, f)
	req, err := http.NewRequest("POST", url+"/v1/projects/apps/x/push", bytes.NewReader(pushBody(t, update("refs/heads/new", "", head), nil)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	go func() {
		// The connection is cut, so there may be no answer.
		if resp, err := (&http.Client{Timeout: patience}).Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	for deadline := time.Now().Add(patience); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(began); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the push never got to its ref")
		}
	}
	stop()
	await(t, served, "Serve to return")
	if _, err := os.Stat(ended); err != nil {
		t.Errorf("Serve returned while the push was being applied: %v", err)
	}
	f.awaitEvent("shutdown_forced")
}

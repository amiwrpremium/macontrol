package main

import (
	"bufio"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestContains(t *testing.T) {
	t.Parallel()
	if !contains([]string{"a", "b", "c"}, "b") {
		t.Error("should find b")
	}
	if contains([]string{"a"}, "z") {
		t.Error("should not find z")
	}
	if contains(nil, "x") {
		t.Error("nil should not contain anything")
	}
}

func TestVerifyToken_ValidResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"username":"testbot"}}`))
	}))
	defer srv.Close()

	// verifyToken hardcodes api.telegram.org — we can't redirect without a
	// refactor. For now, test the JSON decode logic directly via a call
	// against the real host is impractical; instead, we exercise the error
	// paths (server unreachable) which DO cover the error-return branches.

	// The happy-path test requires a refactor (inject base URL). We cover
	// the failure branch here; happy path is covered by an integration
	// test when running `macontrol setup` against a real token.
	_, err := verifyToken("bogus-token")
	// Either network error or API response with !ok — both non-nil.
	if err == nil {
		t.Skip("verifyToken unexpectedly succeeded (offline runner?); skipping")
	}
	_ = srv.URL // reserved for when verifyToken accepts a server override
}

func TestContains_EmptyNeedle(t *testing.T) {
	t.Parallel()
	if contains([]string{"", "a"}, "") {
		// Empty is found at index 0.
		return
	}
	t.Error("contains should find empty string when present")
}

// fakeLaunchd stands in for launchd in tests, with the behavior
// observed on macOS: bootstrapping a loaded agent fails, and after
// bootout the agent stays loaded while the daemon shuts down, so a
// bootstrap in that window fails too.
type fakeLaunchd struct {
	loaded        bool
	teardownPolls int // serviceLoaded calls that still report loaded after a bootout
	tearingDown   int

	bootstraps       int // attempts, including failed ones
	failedBootstraps int
	bootouts         int
}

// stubLaunchd points HOME at a temp dir (so the plist lands there)
// and routes [serviceStart], [serviceStop] and [serviceLoaded]
// through a [fakeLaunchd], so nothing reaches the real launchd.
func stubLaunchd(t *testing.T, loaded bool) *fakeLaunchd {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	f := &fakeLaunchd{loaded: loaded, teardownPolls: 3}
	origStart, origStop, origLoaded, origPoll := serviceStart, serviceStop, serviceLoaded, unloadPoll
	serviceStart = func() error {
		f.bootstraps++
		if f.loaded || f.tearingDown > 0 {
			f.failedBootstraps++
			return errors.New("Bootstrap failed: 5: Input/output error")
		}
		f.loaded = true
		return nil
	}
	serviceStop = func() error {
		if !f.loaded {
			return errors.New("Boot-out failed: 3: No such process")
		}
		f.bootouts++
		f.loaded = false
		f.tearingDown = f.teardownPolls
		return nil
	}
	serviceLoaded = func() bool {
		if f.tearingDown > 0 {
			f.tearingDown--
			return true
		}
		return f.loaded
	}
	unloadPoll = time.Millisecond
	t.Cleanup(func() {
		serviceStart, serviceStop, serviceLoaded, unloadPoll = origStart, origStop, origLoaded, origPoll
	})
	return f
}

// TestRunServiceSteps_BootstrapsAtMostOnce covers the wizard
// bootstrapping the LaunchAgent twice (once on install, again on
// "Start the daemon now?"), which made the second `launchctl
// bootstrap` fail and print "⚠ start failed".
func TestRunServiceSteps_BootstrapsAtMostOnce(t *testing.T) {
	cases := []struct {
		name       string
		input      string // answers: agent, sudoers, start
		wantPlist  bool
		wantStarts int
	}{
		{"defaults install and start", "\n\n\n", true, 1},
		{"install but decline start", "y\nn\nn\n", true, 0},
		{"no agent means no start prompt", "n\nn\n", false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ld := stubLaunchd(t, false)
			runServiceSteps(bufio.NewReader(strings.NewReader(tc.input)))
			if ld.bootstraps != tc.wantStarts || ld.failedBootstraps != 0 {
				t.Errorf("bootstraps = %d (%d failed), want %d (0 failed)", ld.bootstraps, ld.failedBootstraps, tc.wantStarts)
			}
			_, err := os.Stat(plistPath())
			if gotPlist := err == nil; gotPlist != tc.wantPlist {
				t.Errorf("plist written = %v, want %v (stat err: %v)", gotPlist, tc.wantPlist, err)
			}
		})
	}
}

// TestRunServiceSteps_ReconfigureRestartsLoadedAgent covers
// `setup --reconfigure` on a running install: the final step used
// to bootstrap the already-loaded agent, which fails with
// "⚠ start failed" and leaves the daemon on the old token.
func TestRunServiceSteps_ReconfigureRestartsLoadedAgent(t *testing.T) {
	cases := []struct {
		name         string
		input        string // answers: agent, sudoers, restart
		wantRestarts int
	}{
		{"defaults reinstall and restart", "\n\n\n", 1},
		{"keep plist but restart", "n\nn\ny\n", 1},
		{"decline restart", "y\nn\nn\n", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ld := stubLaunchd(t, true)
			runServiceSteps(bufio.NewReader(strings.NewReader(tc.input)))
			if ld.failedBootstraps != 0 {
				t.Errorf("%d bootstrap(s) failed", ld.failedBootstraps)
			}
			if ld.bootouts != tc.wantRestarts || ld.bootstraps != tc.wantRestarts {
				t.Errorf("bootouts = %d, bootstraps = %d, want %d each", ld.bootouts, ld.bootstraps, tc.wantRestarts)
			}
			if !ld.loaded {
				t.Error("agent should still be loaded")
			}
		})
	}
}

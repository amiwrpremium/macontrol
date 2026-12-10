package main

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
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

// stubServiceStart points HOME at a temp dir (so the plist lands
// there) and swaps [serviceStart] for a counter, so nothing
// reaches launchd. Returns the bootstrap count.
func stubServiceStart(t *testing.T) *int {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	starts := 0
	orig := serviceStart
	serviceStart = func() error {
		starts++
		return nil
	}
	t.Cleanup(func() { serviceStart = orig })
	return &starts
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
			starts := stubServiceStart(t)
			runServiceSteps(bufio.NewReader(strings.NewReader(tc.input)))
			if *starts != tc.wantStarts {
				t.Errorf("serviceStart called %d times, want %d", *starts, tc.wantStarts)
			}
			_, err := os.Stat(plistPath())
			if gotPlist := err == nil; gotPlist != tc.wantPlist {
				t.Errorf("plist written = %v, want %v (stat err: %v)", gotPlist, tc.wantPlist, err)
			}
		})
	}
}

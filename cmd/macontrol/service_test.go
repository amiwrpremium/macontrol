package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPlistPath_UsesHomeLaunchAgents(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	got := plistPath()
	want := filepath.Join(tmp, "Library", "LaunchAgents", plistName)
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if !strings.HasSuffix(got, ".plist") {
		t.Errorf("expected .plist suffix")
	}
}

func TestPlistLabel_Canonical(t *testing.T) {
	if plistLabel != "com.amiwrpremium.macontrol" {
		t.Errorf("plist label = %q", plistLabel)
	}
}

func TestServiceInstall_WritesPlistAndBootstrapsOnce(t *testing.T) {
	ld := stubLaunchd(t, false)
	if err := serviceInstall(); err != nil {
		t.Fatal(err)
	}
	if ld.bootstraps != 1 || ld.bootouts != 0 {
		t.Errorf("bootstraps = %d, bootouts = %d, want 1 and 0", ld.bootstraps, ld.bootouts)
	}
	body, err := os.ReadFile(plistPath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), plistLabel) {
		t.Errorf("plist missing label:\n%s", body)
	}
}

// Re-running `service install` on a loaded agent (e.g. after the
// binary moved) used to fail with "Bootstrap failed: 5".
func TestServiceInstall_RestartsLoadedAgent(t *testing.T) {
	ld := stubLaunchd(t, true)
	if err := serviceInstall(); err != nil {
		t.Fatal(err)
	}
	if ld.bootouts != 1 || ld.bootstraps != 1 || ld.failedBootstraps != 0 {
		t.Errorf("bootouts = %d, bootstraps = %d (%d failed), want 1, 1 (0 failed)",
			ld.bootouts, ld.bootstraps, ld.failedBootstraps)
	}
}

// serviceRestart must wait for the agent to unload after bootout;
// bootstrapping straight away fails while the daemon shuts down.
func TestServiceRestart_WaitsForUnload(t *testing.T) {
	ld := stubLaunchd(t, true)
	ld.teardownPolls = 5
	if err := serviceRestart(); err != nil {
		t.Fatal(err)
	}
	if ld.bootstraps != 1 || ld.failedBootstraps != 0 || !ld.loaded {
		t.Errorf("bootstraps = %d (%d failed), loaded = %v; want one clean bootstrap",
			ld.bootstraps, ld.failedBootstraps, ld.loaded)
	}
}

func TestServiceRestart_TimesOutIfAgentNeverUnloads(t *testing.T) {
	ld := stubLaunchd(t, true)
	ld.teardownPolls = 1 << 30
	orig := unloadTimeout
	unloadTimeout = 20 * time.Millisecond
	t.Cleanup(func() { unloadTimeout = orig })
	err := serviceRestart()
	if err == nil || !strings.Contains(err.Error(), "still loaded") {
		t.Fatalf("want a still-loaded timeout error, got %v", err)
	}
	if ld.bootstraps != 0 {
		t.Errorf("bootstrapped %d times before the agent unloaded", ld.bootstraps)
	}
}

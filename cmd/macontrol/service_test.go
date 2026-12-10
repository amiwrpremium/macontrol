package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	starts := stubServiceStart(t)
	if err := serviceInstall(); err != nil {
		t.Fatal(err)
	}
	if *starts != 1 {
		t.Errorf("serviceStart called %d times, want 1", *starts)
	}
	body, err := os.ReadFile(plistPath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), plistLabel) {
		t.Errorf("plist missing label:\n%s", body)
	}
}

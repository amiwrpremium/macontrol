package main

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestLooksLikeFlag(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		"":                  false,
		"-":                 true,
		"--log-level=debug": true,
		"-x":                true,
		"bogus":             false,
	}
	for arg, want := range cases {
		if got := looksLikeFlag(arg); got != want {
			t.Errorf("looksLikeFlag(%q) = %v, want %v", arg, got, want)
		}
	}
}

// TestMain_EmptyArg runs main() in a child process as
// `macontrol ""`, which used to panic with "index out of range"
// on os.Args[1][0]. It must report an unknown subcommand instead.
func TestMain_EmptyArg(t *testing.T) {
	if os.Getenv("MACONTROL_TEST_MAIN_EMPTY_ARG") == "1" {
		os.Args = []string{"macontrol", ""}
		main()
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestMain_EmptyArg$")
	cmd.Env = append(os.Environ(), "MACONTROL_TEST_MAIN_EMPTY_ARG=1")
	out, err := cmd.CombinedOutput()
	if strings.Contains(string(out), "panic:") {
		t.Fatalf("main panicked on an empty argument:\n%s", out)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
		t.Fatalf("want exit status 2, got %v\n%s", err, out)
	}
	if !strings.Contains(string(out), `unknown subcommand ""`) {
		t.Errorf("missing unknown-subcommand error:\n%s", out)
	}
}

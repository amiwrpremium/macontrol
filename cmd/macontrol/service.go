package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

// LaunchAgent identity used by every `macontrol service`
// subcommand. Both constants are the source of truth — the
// plist body itself (see [plistBody] in assets.go) reads
// plistLabel as its <key>Label</key> value, and plistName is
// the file basename under ~/Library/LaunchAgents/.
//
// Changing either breaks existing installs (the bootstrap path
// uses Label and the path uses Name); a rename needs a
// migration story (uninstall old, install new).
const (
	// plistLabel is the LaunchAgent's <Label>, used by
	// `launchctl bootstrap` / `bootout` to identify the
	// service.
	plistLabel = "com.amiwrpremium.macontrol"

	// plistName is the .plist file basename written under
	// ~/Library/LaunchAgents/.
	plistName = "com.amiwrpremium.macontrol.plist"
)

// runService is the implementation of `macontrol service
// {install|uninstall|start|stop|status|logs}`. Dispatches the
// args[0] subcommand to the matching helper.
//
// Routing rules (args[0] — first match wins):
//  1. "install"   → write the plist + bootstrap. See
//     [serviceInstall].
//  2. "uninstall" → bootout + delete the plist. See
//     [serviceUninstall].
//  3. "start"     → launchctl bootstrap. See [serviceStart].
//  4. "stop"      → launchctl bootout. See [serviceStop].
//  5. "status"    → launchctl print. See [serviceStatus].
//  6. "logs"      → tail -f the daemon log. See [serviceLogs].
//
// Empty args prints usage + exits 2; unknown subcommands route
// to [fatalf] (exits 1 with the macontrol-setup-prefixed
// message).
// serviceSubcommands maps each `macontrol service <sub>` name to
// the handler that runs it. Each handler owns its own stdout and
// fatalf-exits on error; runService itself only dispatches.
var serviceSubcommands = map[string]func(){
	"install":   runServiceInstall,
	"uninstall": runServiceUninstall,
	"start":     runServiceStart,
	"stop":      runServiceStop,
	"status":    serviceStatus,
	"logs":      serviceLogs,
}

func runService(args []string) {
	if len(args) == 0 {
		fmt.Println("usage: macontrol service {install|uninstall|start|stop|status|logs}")
		os.Exit(2)
	}
	h, ok := serviceSubcommands[args[0]]
	if !ok {
		fatalf("unknown service subcommand: %s", args[0])
	}
	h()
}

// runServiceInstall wraps [serviceInstall] with the fatalf +
// success-line reporting.
func runServiceInstall() {
	if err := serviceInstall(); err != nil {
		fatalf("service install: %v", err)
	}
	fmt.Println("installed.")
}

// runServiceUninstall wraps [serviceUninstall] with the same
// fatalf + success-line treatment.
func runServiceUninstall() {
	if err := serviceUninstall(); err != nil {
		fatalf("service uninstall: %v", err)
	}
	fmt.Println("uninstalled.")
}

// runServiceStart wraps [serviceStart] with fatalf-on-error.
// No success line — launchctl silently bootstraps when it works.
func runServiceStart() {
	if err := serviceStart(); err != nil {
		fatalf("service start: %v", err)
	}
}

// runServiceStop wraps [serviceStop] with fatalf-on-error.
func runServiceStop() {
	if err := serviceStop(); err != nil {
		fatalf("service stop: %v", err)
	}
}

// plistPath returns the absolute path where the LaunchAgent
// plist is (or will be) installed —
// $HOME/Library/LaunchAgents/<plistName>.
//
// The home-dir lookup ignores its error; on a host without a
// resolvable home (extremely rare on macOS) the function
// returns "Library/LaunchAgents/…" as a relative path, which
// then fails downstream when launchctl tries to read it. The
// failure surface is acceptable because the wizard already
// caught the no-home case earlier.
func plistPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", plistName)
}

// serviceInstall writes the LaunchAgent plist via
// [writeLaunchAgentPlist] and loads it: [serviceStart] when the
// agent isn't loaded yet, [serviceRestart] when it is (re-running
// install after the binary moved), so launchd rereads the
// rewritten plist instead of failing to bootstrap a loaded agent.
// Backs `macontrol service install`.
//
// Returns the first error from either step.
func serviceInstall() error {
	if err := writeLaunchAgentPlist(); err != nil {
		return err
	}
	if serviceLoaded() {
		return serviceRestart()
	}
	return serviceStart()
}

// writeLaunchAgentPlist writes the LaunchAgent plist to
// [plistPath] without loading it. launchd picks it up at the
// next login; [serviceStart] loads it now.
//
// Behavior:
//  1. Creates ~/Library/LaunchAgents/ with mode 0o750 if it
//     doesn't exist.
//  2. Resolves the macontrol binary path via [os.Executable]
//     so the plist's ProgramArguments references the actual
//     daemon binary, not whatever the user later moves it to.
//  3. Renders the plist body via [plistBody] (defined in
//     assets.go) with the binary path + the log directory.
//  4. Writes the plist with mode 0o600 (per launchd's
//     expectation that user LaunchAgents not be world-
//     readable).
//
// Returns the first error from any step.
func writeLaunchAgentPlist() error {
	path := plistPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	body := plistBody(binary, filepath.Join(home, "Library", "Logs", "macontrol"))
	return os.WriteFile(path, []byte(body), 0o600)
}

// serviceUninstall reverses [serviceInstall]: best-effort
// stops the running daemon via [serviceStop], then removes the
// plist file.
//
// Behavior:
//   - Stop errors are intentionally swallowed — uninstall must
//     succeed even when the agent isn't running.
//   - Returns the file-removal error verbatim. The most common
//     case is "no such file" when uninstall is run on an
//     already-uninstalled host; that's a noisy success but
//     not strictly broken.
func serviceUninstall() error {
	_ = serviceStop()
	path := plistPath()
	return os.Remove(path)
}

// serviceStart bootstraps the macontrol LaunchAgent into the
// current GUI session via `launchctl bootstrap gui/<uid>
// <plist-path>`.
//
// Behavior:
//   - Uses [os.Getuid] for the GUI session id (gui/<uid>),
//     which is the modern launchctl idiom for per-user agents
//     since macOS 10.10.
//   - Wires stdout/stderr to the wizard's TTY so the user
//     sees launchctl's own diagnostics.
//   - Returns the launchctl exit error verbatim. Common
//     failure: "Bootstrap failed: 5: Input/output error" when
//     the plist is malformed or already loaded.
//
// A variable rather than a func so tests can count bootstraps
// without touching launchd.
var serviceStart = func() error {
	uid := strconv.Itoa(os.Getuid())
	cmd := exec.Command("launchctl", "bootstrap", "gui/"+uid, plistPath())
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// serviceStop boots the macontrol LaunchAgent OUT of the
// current GUI session via `launchctl bootout gui/<uid>/
// <label>`.
//
// Behavior:
//   - Same `gui/<uid>` idiom as [serviceStart].
//   - Wires stdout/stderr to the wizard's TTY.
//   - Returns the launchctl exit error verbatim. "Boot-out
//     failed: 3: No such process" when the agent isn't loaded —
//     typically a no-op success from the user's POV.
//   - Returns as soon as launchd has sent SIGTERM, while the
//     daemon may still be shutting down; see [serviceRestart].
//
// A variable rather than a func so tests can fake launchd.
var serviceStop = func() error {
	uid := strconv.Itoa(os.Getuid())
	cmd := exec.Command("launchctl", "bootout", "gui/"+uid+"/"+plistLabel)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// serviceLoaded reports whether launchd has the agent loaded in
// the current GUI session, i.e. whether `launchctl print
// gui/<uid>/<label>` succeeds. It exits 113 once the agent is
// gone. A variable so tests can fake launchd.
var serviceLoaded = func() bool {
	uid := strconv.Itoa(os.Getuid())
	return exec.Command("launchctl", "print", "gui/"+uid+"/"+plistLabel).Run() == nil
}

// unloadTimeout caps how long [serviceRestart] waits for the
// agent to disappear after bootout, and unloadPoll is how often
// it checks. launchd escalates SIGTERM to SIGKILL after the job's
// ExitTimeOut, so a hung daemon still goes away in bounded time.
// Variables so tests can shorten them.
var (
	unloadTimeout = 30 * time.Second
	unloadPoll    = 100 * time.Millisecond
)

// serviceRestart reloads a loaded agent so launchd rereads the
// plist and the daemon rereads its Keychain settings: bootout,
// wait for the agent to unload, bootstrap.
//
// The wait is required. `launchctl bootout` returns as soon as
// launchd sends SIGTERM, and while the daemon shuts down the
// agent still counts as loaded, so an immediate bootstrap fails
// with "Bootstrap failed: 5: Input/output error" — the same error
// as bootstrapping an agent that was never stopped.
//
// Returns the bootout error if the agent is still loaded, a
// timeout error after [unloadTimeout], or the bootstrap error.
func serviceRestart() error {
	if err := serviceStop(); err != nil && serviceLoaded() {
		return err
	}
	deadline := time.Now().Add(unloadTimeout)
	for serviceLoaded() {
		if time.Now().After(deadline) {
			return fmt.Errorf("%s still loaded %v after launchctl bootout", plistLabel, unloadTimeout)
		}
		time.Sleep(unloadPoll)
	}
	return serviceStart()
}

// serviceStatus prints the launchctl status block for the
// macontrol agent via `launchctl print gui/<uid>/<label>`.
//
// Behavior:
//   - Wires stdout/stderr to the wizard's TTY so the user
//     sees launchctl's verbose status block (PID, last exit
//     reason, throttle history, etc.).
//   - Errors are silently ignored — `launchctl print` returns
//     non-zero when the agent isn't loaded, which we treat as
//     a valid "no status" rather than a failure.
//
// Returns nothing; the side-effect is the printed block.
func serviceStatus() {
	uid := strconv.Itoa(os.Getuid())
	cmd := exec.Command("launchctl", "print", "gui/"+uid+"/"+plistLabel)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	_ = cmd.Run()
}

// serviceLogs runs `tail -n 200 -f` on the daemon's log file
// at ~/Library/Logs/macontrol/macontrol.log. Blocks until
// the user Ctrl-C's tail.
//
// Behavior:
//   - Wires stdout/stderr to the wizard's TTY so the user
//     sees the live log stream.
//   - Errors are silently ignored — the typical failure is
//     "no such file" before the daemon has run for the first
//     time, and the message tail prints is informative
//     enough.
//
// Returns nothing; blocks for the duration of the tail.
func serviceLogs() {
	home, _ := os.UserHomeDir()
	path := filepath.Join(home, "Library", "Logs", "macontrol", "macontrol.log")
	cmd := exec.Command("tail", "-n", "200", "-f", path)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	_ = cmd.Run()
}

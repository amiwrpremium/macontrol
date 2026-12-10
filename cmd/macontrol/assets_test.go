package main

import (
	"encoding/xml"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestPlistBody_IsValidXML(t *testing.T) {
	body := plistBody("/opt/homebrew/bin/macontrol", "/Users/x/Library/Logs/macontrol")
	var out struct {
		XMLName xml.Name `xml:"plist"`
	}
	if err := xml.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("plist not valid XML: %v", err)
	}
	if !strings.Contains(body, plistLabel) {
		t.Errorf("missing label")
	}
	if !strings.Contains(body, "/opt/homebrew/bin/macontrol") {
		t.Errorf("missing binary path")
	}
	if !strings.Contains(body, "/Users/x/Library/Logs/macontrol/macontrol.log") {
		t.Errorf("missing log path")
	}
}

func TestPlistBody_KeepAliveAndRunAtLoad(t *testing.T) {
	body := plistBody("/x", "/y")
	for _, want := range []string{"RunAtLoad", "KeepAlive", "StandardOutPath", "StandardErrorPath", "EnvironmentVariables"} {
		if !strings.Contains(body, want) {
			t.Errorf("plist missing %q key", want)
		}
	}
}

func TestSudoersBody_ContainsAllSixBinaries(t *testing.T) {
	body := sudoersBody()
	for _, bin := range []string{"pmset", "shutdown", "wdutil", "powermetrics", "systemsetup", "sntp"} {
		if !strings.Contains(body, bin) {
			t.Errorf("sudoers missing %q", bin)
		}
	}
}

// sudoersRule is one "user ALL=(root) NOPASSWD: /path [args…]"
// line, reduced to the command path and its pinned arguments.
type sudoersRule struct {
	path string
	args []string // nil = any arguments allowed
}

// parseSudoersRules extracts the NOPASSWD command specs from a
// sudoers file body. user is substituted for REPLACE_ME so the
// repo sample and the rendered body compare equal.
func parseSudoersRules(t *testing.T, body, user string) []sudoersRule {
	t.Helper()
	var rules []sudoersRule
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		_, spec, ok := strings.Cut(line, "NOPASSWD:")
		if !ok {
			t.Fatalf("unexpected sudoers line %q", line)
		}
		if who := strings.Fields(line)[0]; who != user && who != "REPLACE_ME" {
			t.Errorf("rule %q is for user %q, want %q", line, who, user)
		}
		f := strings.Fields(spec)
		r := sudoersRule{path: f[0]}
		if len(f) > 1 {
			r.args = f[1:]
		}
		rules = append(rules, r)
	}
	return rules
}

// sudoCall is a `<x>.Sudo(ctx, "name", "arg", …)` call site found
// in the daemon's source.
type sudoCall struct {
	pos         string
	name        string
	args        []string // leading string-literal arguments
	allLiterals bool     // false when a later argument is a variable
}

// findSudoCalls parses every non-test Go file under the repo's
// cmd/ and internal/ trees and returns each `.Sudo(` call whose
// command name is a string literal.
func findSudoCalls(t *testing.T) []sudoCall {
	t.Helper()
	var calls []sudoCall
	fset := token.NewFileSet()
	for _, root := range []string{"../../cmd", "../../internal"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Sudo" || len(call.Args) < 2 {
					return true
				}
				c := sudoCall{pos: fset.Position(call.Pos()).String(), allLiterals: true}
				for i, a := range call.Args[1:] {
					lit, ok := a.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						c.allLiterals = false
						if i == 0 {
							t.Errorf("%s: Sudo command name is not a string literal; extend this test to verify it", c.pos)
							return true
						}
						break
					}
					s, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatalf("%s: %v", c.pos, err)
					}
					if i == 0 {
						c.name = s
					} else {
						c.args = append(c.args, s)
					}
				}
				calls = append(calls, c)
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return calls
}

// TestSudoersBody_GrantsEverySudoCall guards against a feature
// shelling out via runner.Sudo (i.e. `sudo -n`) to a command the
// installed sudoers entry doesn't cover, which fails at runtime
// with "a password is required" (as Tools → Sync time did when
// sntp was missing).
func TestSudoersBody_GrantsEverySudoCall(t *testing.T) {
	rules := parseSudoersRules(t, sudoersBody(), currentUser())
	calls := findSudoCalls(t)
	if len(calls) == 0 {
		t.Fatal("found no Sudo call sites; is the source walk broken?")
	}
	for _, c := range calls {
		granted := false
		for _, r := range rules {
			if filepath.Base(r.path) != c.name {
				continue
			}
			if r.args == nil || (c.allLiterals && slices.Equal(r.args, c.args)) {
				granted = true
				break
			}
		}
		if !granted {
			t.Errorf("%s: sudo %s %s is not granted by sudoersBody()", c.pos, c.name, strings.Join(c.args, " "))
		}
	}
}

// TestSudoersSample_MatchesBody keeps sudoers.d/macontrol.sample
// (shipped in the brew formula for manual installs) in step with
// what `macontrol setup` writes.
func TestSudoersSample_MatchesBody(t *testing.T) {
	sample, err := os.ReadFile("../../sudoers.d/macontrol.sample")
	if err != nil {
		t.Fatal(err)
	}
	user := currentUser()
	got := parseSudoersRules(t, strings.ReplaceAll(string(sample), "REPLACE_ME", user), user)
	want := parseSudoersRules(t, sudoersBody(), user)
	if len(got) != len(want) {
		t.Fatalf("sample has %d rules, sudoersBody() has %d", len(got), len(want))
	}
	for i := range want {
		if got[i].path != want[i].path || !slices.Equal(got[i].args, want[i].args) {
			t.Errorf("rule %d: sample %v, sudoersBody() %v", i, got[i], want[i])
		}
	}
}

func TestSudoersBody_NoPassword(t *testing.T) {
	body := sudoersBody()
	if !strings.Contains(body, "NOPASSWD") {
		t.Error("sudoers entry should specify NOPASSWD")
	}
}

func TestSudoersBody_NotBlanket(t *testing.T) {
	body := sudoersBody()
	if strings.Contains(body, "ALL=(ALL) NOPASSWD: ALL") {
		t.Error("sudoers entry must not grant blanket ALL")
	}
}

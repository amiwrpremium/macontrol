# CI

GitHub Actions workflows that run on every push and PR. Live under
`.github/workflows/`.

## Workflows

### `ci.yml` — lint, test, build, vuln scan

Triggers: push to `master`, pull requests against `master`.

Jobs:

| Job | Runs on | Does |
|---|---|---|
| `lint` | ubuntu-latest | `golangci-lint run` (v2 binary, latest) |
| `test` (matrix) | ubuntu-latest, macos-latest | `go test -race -coverprofile=coverage.out ./...` |
| `build` | ubuntu-latest | `GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" ./cmd/macontrol` |
| `vuln` | ubuntu-latest | `govulncheck ./...` |

The `test` matrix runs the same suite on Linux and macOS-on-arm64.
Linux catches the bulk of regressions cheaply; macos-latest catches
darwin-specific issues (rarely; almost everything goes through
`runner.Fake`).

Coverage is uploaded as an artifact from the ubuntu-latest run for
inspection. A non-blocking `Enforce coverage floor` step runs
`go-test-coverage --config=.testcoverage.yml` — currently
`continue-on-error: true`, will be flipped to blocking once history is
stable.

### `pr-title.yml` — Conventional Commits enforcement

Trigger: PR opened, edited, reopened, or synchronized.

Validates the PR title against the type/scope allowlist defined in
the workflow file (see [Conventional Commits](conventional-commits.md)).

Fails the PR if:

- Title doesn't start with a valid type (`feat`, `fix`, `perf`,
  `refactor`, `docs`, `test`, `build`, `ci`, `chore`, `revert`).
- Subject starts with a capital letter.
- Format is otherwise broken.

### `codeql.yml` — security scanning

Triggers: push to `master`, PR against `master`, weekly cron (Mondays
07:00 UTC).

Runs GitHub's CodeQL static analyzer against the Go source. Findings
appear in the repo's Security tab.

Most issues CodeQL finds are false positives for a Go project (CodeQL
was originally built for Java/JavaScript and is most accurate there).
We still run it because it occasionally catches real issues, and it's
free for public repos.

### `release-please.yml` — version management

Trigger: push to `master`.

Runs `googleapis/release-please-action`. Reads conventional-commit
messages since the last tag and:

- Computes the next version (semver bump based on commit types).
- Opens (or updates) a "chore(release): vX.Y.Z" PR with the version
  bump and CHANGELOG entry.

When the release PR is merged, release-please tags the new version,
which fires `release.yml`.

See [Releasing](releasing.md) for the full flow.

### `release.yml` — GoReleaser

Trigger: tag push matching `v*`.

Runs GoReleaser:

- Cross-compiles `darwin/arm64` with `-trimpath` and stripped symbols.
- Packages the binary + LaunchAgent plist + sudoers sample into a
  tarball.
- Computes SHA-256 checksums.
- Creates the GitHub Release with the changelog as release notes.
- Pushes the formula update to `amiwrpremium/homebrew-tap` using the
  `HOMEBREW_TAP_TOKEN` secret.

Required secrets: `HOMEBREW_TAP_TOKEN` (a fine-grained PAT with
write on `amiwrpremium/homebrew-tap`).

## Status checks required by branch protection

The `master-branch-protection` ruleset
([`.github/rulesets/branch-master.json`](../../.github/rulesets/branch-master.json))
requires these checks to pass before a PR can be merged:

- `Lint`
- `Test (ubuntu-latest)`
- `Test (macos-latest)`
- `Build (darwin/arm64)`
- `Vulnerability scan`
- `Fuzz (short)`
- `Analyze (Go)`
- `extra-lint required`
- `gosec security scanner`
- `review`
- `scan history`
- `scan`
- `trivy filesystem`
- `trivy secrets`
- `trivy config (IaC)`
- `go-licenses`
- `Conventional Commits`

A required check is matched by its job name, so renaming a job (or a
matrix value that appears in the name) needs the same change in the
ruleset, or every PR stays blocked waiting for a check that never
reports.

Branches do **not** have to be up to date with `master` before merging
(`strict_required_status_checks_policy: false`). A PR whose required
checks passed on an older base can merge, and auto-merge fires, without
a rebase. With release-please and Renovate auto-merge, the strict rule
left every other open PR `BEHIND` after each merge and re-ran its full
CI, and release PRs (which release-please only refreshes when their
notes change) stalled. Master's push CI still runs after every merge.
Use **Update branch** (`gh pr update-branch <n>`) when a PR touches
code that changed on `master` since it was opened.

### Automatic retry for macOS capacity misses

`Test (macos-latest)` stays required, but GitHub's hosted macOS arm64
pool sometimes runs out of capacity: the job never gets a runner and,
after about 15 minutes, ends `cancelled` with the annotation "The job
was not acquired by Runner of type hosted even after multiple
attempts". [`ci-retry.yml`](../../.github/workflows/ci-retry.yml)
re-runs only that job, at most twice per CI run, and only when the
annotation matches, the run is still the newest one for its branch, and
its commit is still the branch tip (so superseded runs are never
revived). To see what it would decide for a given run without
re-running anything:

```bash
gh workflow run ci-retry.yml -f run_id=<CI run id> -f dry_run=true
```

If all automatic attempts miss, re-run the job by hand:
`gh run rerun <run id> --failed`.

## What runs when

| Event | ci.yml | pr-title.yml | codeql.yml | release-please.yml | release.yml |
|---|---|---|---|---|---|
| Push to `master` | ✅ | ❌ | ✅ | ✅ | ❌ |
| PR against `master` | ✅ | ✅ | ✅ | ❌ | ❌ |
| Tag push `v*` | ❌ | ❌ | ❌ | ❌ | ✅ |
| Weekly cron | ❌ | ❌ | ✅ | ❌ | ❌ |

## Caching

`actions/setup-go` with `cache: true` caches both the Go module cache
and the build cache by `go.sum` hash. Saves about 30 seconds per run
on cache hit.

## Concurrency

`ci.yml` uses:

```yaml
concurrency:
  group: ci-${{ github.ref }}
  cancel-in-progress: true
```

Pushing a new commit to a PR cancels the previous CI run for that
PR. Saves CI minutes when iterating fast.

## Failure modes

### Lint fails

Usually a real lint issue. Either:

```bash
make lint        # see the issue locally
make lint-fix    # auto-fix where possible
make fmt         # gofumpt formatting
```

…then commit the fix.

If the fix isn't auto-applicable (revive comment requirements, gocritic
warnings about exitAfterDefer, etc.), see the linter's docs.

### Test (macos-latest) fails but ubuntu passes

Some macOS-specific behavior that the test missed. Common causes:

- A test that depended on Linux-specific subprocess behavior (rare,
  since `runner.Fake` doesn't actually shell out).
- Timing-sensitive code where macOS's scheduler differs from Linux.

Reproduce locally on a Mac if you have one. If not, add `t.Skip`
under `runtime.GOOS != "linux"` if the test is fundamentally
Linux-specific.

### Build fails

Usually a Go version mismatch. The CI uses `go-version-file: go.mod`,
which installs exactly the version in the `go` directive. If you
bumped go.mod to a version that's not yet released, CI can't fetch a
matching toolchain.

Fix: stay on a released version in go.mod. Because CI installs that
exact patch release, the vulnerability scan fails once a newer Go patch
ships stdlib security fixes. Renovate keeps the directive current: Go
patch releases (e.g. 1.27.5 → 1.27.6) open a `fix(deps)` PR at any time
and auto-merge once CI is green; Go minor releases (1.27 → 1.28) open a
separate PR labelled `review-required`, because `.golangci.yml`
`run.go` and the docs have to move with them.

### Vulnerability scan fails

`govulncheck` found a CVE in a dep. Either:

- Bump the dep to a version with the fix: `go get
  golang.org/x/foo@latest && go mod tidy`.
- If no fix exists yet, document the issue in a comment and add
  `//gocritic:disable` (or accept the failure) until upstream
  releases.

### Conventional Commits fails

The PR title isn't valid. See
[Conventional Commits → Examples](conventional-commits.md#examples).

## Adding a new workflow

1. Create `.github/workflows/<name>.yml`.
2. Use `actions/setup-go@v5` with `go-version-file: go.mod`.
3. Use `actions/checkout@v4`.
4. Pin actions to major version (`@v5`), let Dependabot bump them.
5. If it should block PRs, add it to the branch-protection required
   checks (manual UI step).

## Dependency updates (Renovate)

[`renovate.json`](../../renovate.json) drives dependency updates on a
weekly schedule. `.github/dependabot.yml` only covers security alerts.

| What | PR | Merges |
|---|---|---|
| Go modules, minor/patch | one grouped `fix(deps)` PR | auto-merge when CI is green |
| Go modules, major | separate PR, `major` label | manual review |
| `go` directive in go.mod, patch | `fix(deps)` PR at any time | auto-merge (stdlib security fixes) |
| `go` directive, minor | separate PR, `review-required` label | manual review |
| GitHub Actions, minor/patch | grouped `chore(deps)` PR | auto-merge |
| GitHub Actions, major | separate PR, `major` label | manual review |
| `go install …@vX.Y.Z` tool pins in workflows (govulncheck, go-test-coverage, go-licenses, gosec) | in the GitHub Actions PR | auto-merge |
| a new major of a `go install` tool | waits for approval on the Dependency Dashboard | approve, then change the `/vN` import path by hand |

## Token health check

[`token-expiry.yml`](../../.github/workflows/token-expiry.yml) runs
every Monday (and on demand) against `RELEASE_PLEASE_PAT`,
`HOMEBREW_TAP_TOKEN` and `SCORECARD_TOKEN`. It reports a token that is
missing, invalid, or expires within 14 days, and checks that the two
tokens that push can actually write where they need to (a token that is
valid but scoped to the wrong repository only fails at release time).
Problems go to a single issue titled "CI PAT secrets are expiring or
invalid", which closes itself once every token passes again. See
[releasing.md](releasing.md#required-configuration) for each token's
required access.

## Troubleshooting CI

- **"Resource not accessible by integration"** — the `GITHUB_TOKEN`
  doesn't have the permission needed. Check the workflow's `permissions:`
  block. release-please needs `contents: write` and `pull-requests:
  write`.
- **"context deadline exceeded"** during `actions/setup-go` — GitHub's
  cache infrastructure is having a moment. Re-run the workflow.
- **"checks_run was not found"** — branch protection is asking for a
  check that doesn't exist. Either rename the check in the workflow
  or remove it from required checks.

## Local CI emulation

```bash
# Run lint exactly the way CI does
golangci-lint run --timeout 5m

# Run tests with race detector
go test -race -coverprofile=coverage.out ./...

# Cross-compile sanity
GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /tmp/macontrol ./cmd/macontrol

# Vuln scan
govulncheck ./...
```

If all four pass locally, CI will pass.

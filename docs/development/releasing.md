# Releasing

The release flow is fully automated. You don't tag manually; you don't
build manually; you don't update CHANGELOG.md manually. You merge a
PR.

## The cycle

```text
Devs merge feature/fix PRs to master
        │
        ▼
release-please reads commits since last tag
        │
        ▼
Opens (or updates) a "chore(release): vX.Y.Z" PR
        │  - updates CHANGELOG.md from commits
        │  - .release-please-manifest.json bumped
        ▼
Maintainer merges the release PR
        │
        ▼
release-please tags vX.Y.Z and drafts a GitHub Release
        │
        ▼
release.yml fires on the tag push
        │  - GoReleaser builds darwin/arm64 binary
        │  - packages tarball + checksums
        │  - uploads to the GitHub Release
        │  - commits Formula/macontrol.rb to homebrew-tap
        ▼
Users: brew upgrade macontrol
```

No manual steps after merging the release PR. ~3 minutes from merge
to "available via brew upgrade".

## What triggers a release

`release-please` decides whether to open / update the release PR
based on what's been merged to `master` since the last tag:

| Commit type | Effect |
|---|---|
| `feat:` | Opens release PR with **minor** bump |
| `fix:`, `perf:` | Opens release PR with **patch** bump |
| `refactor:`, `revert:` | Opens release PR with **patch** bump (reverts can be major if reverting a feat) |
| `feat!:` (breaking change) | **Major** bump |
| `docs:`, `test:`, `build:`, `ci:`, `chore:` | No release PR opened (these are hidden from CHANGELOG) |

So merging only `docs:` and `chore:` PRs won't accumulate a release.
You need at least one `feat:`, `fix:`, or `perf:` to trigger a new
release.

## The release PR

Looks like:

```text
Title: chore(release): 0.2.0

Body:
🤖 I have created a release *beep* *boop*
---

## 0.2.0 (2026-05-15)

### Features

- (sound) add input volume control (#42)
- (display) DDC support for external monitors (#48)

### Bug Fixes

- (wifi) handle missing en0 on Macs without built-in Wi-Fi (#43)

### Performance

- (runner) reuse exec.Cmd buffers across calls (#46)

---

This PR was generated with Release Please.
```

Files changed in the release PR:

- `.release-please-manifest.json` — bumped (`0.1.0` → `0.2.0`)
- `CHANGELOG.md` — new section prepended

The version embedded in the binary comes from the git tag at build
time (via `git describe` in the Makefile, or
`-X main.version={{ .Version }}` in `.goreleaser.yaml`) — there is
no separate version file to keep in sync.

You can edit the PR's body if you want to add release notes beyond the
auto-generated CHANGELOG (e.g. upgrade notes, breaking-change
guidance). The body becomes the GitHub Release body when the PR is
merged.

## Merging the release PR

```bash
gh pr merge <release-pr-number> --squash --delete-branch
```

Or merge via the GitHub UI. **Squash-merge** specifically — that's
what triggers the tag push (the squashed commit's message has the
`Release-As: …` annotation that release-please uses to recognize the
release commit).

After merge:

1. release-please creates the tag `v0.2.0`.
2. release-please creates a draft GitHub Release.
3. The tag push triggers `release.yml`.
4. GoReleaser builds and uploads.
5. The formula in `homebrew-tap` updates.

You can watch progress in the Actions tab.

## What GoReleaser produces

Per release:

- `macontrol_<version>_darwin_arm64.tar.gz` — the binary plus the
  LaunchAgent plist template, sudoers sample, README, CHANGELOG,
  LICENSE.
- `checksums.txt` — SHA-256 of the tarball.
- A GitHub Release with the changelog as the body, install instructions
  in the footer, and both files attached.
- `Formula/macontrol.rb` committed to `amiwrpremium/homebrew-tap`
  with the new version + checksum.

After the homebrew-tap commit, `brew update && brew upgrade
macontrol` works for users.

## Required configuration

Repository secrets used by the release and Scorecard pipelines:

| Secret | Used by | Scope |
|---|---|---|
| `RELEASE_PLEASE_PAT` | `release-please.yml` | Fine-grained PAT, `amiwrpremium/macontrol` only, `Contents: Read and write` + `Pull requests: Read and write`. Tag created by this PAT triggers `release.yml` (the workflow's default `GITHUB_TOKEN` doesn't cascade — see GitHub's anti-recursion rule). |
| `HOMEBREW_TAP_TOKEN` | `release.yml` (GoReleaser) | Fine-grained PAT, **`amiwrpremium/homebrew-tap`** only (not `macontrol`), `Contents: Read and write`. Used to push the formula update. |
| `SCORECARD_TOKEN` | `scorecards.yml` | Fine-grained PAT, `amiwrpremium/macontrol` only, `Administration: Read`. |

[`token-expiry.yml`](../../.github/workflows/token-expiry.yml) checks
all three every Monday: missing, invalid (401), expiring within 14
days, and, for the two tokens that push, whether they can actually
write to their repository. It opens one tracking issue and closes it
once every token passes. Run it on demand after rotating a token:
`gh workflow run token-expiry.yml`.

Pick a long expiry when you create these tokens. Fine-grained PATs
default to 30 days, which is how all three expired in 2026.

If `RELEASE_PLEASE_PAT` is missing or expired:

- The `release-please.yml` job fails with `Bad credentials` when trying
  to push commits or create the tag.
- No release PR opens (or the existing one stops updating).
- Fix: rotate the PAT (see runbook below), then re-run the failed
  `release-please` run (`gh run rerun <id>`); re-runs read the current
  secret.

If `HOMEBREW_TAP_TOKEN` is missing, expired, or scoped wrong:

- `release.yml` fails in the GoReleaser step at `homebrew formula`, and
  the `SLSA provenance` job is skipped. The GitHub Release itself is
  already published with the tarball, checksums, SBOMs and signatures.
- **401 `Bad credentials`**: the token is expired, revoked or wrong.
  Create a new one and update the secret.
- **403 `Resource not accessible by personal access token`**: the token
  is valid but can't write to `amiwrpremium/homebrew-tap`, usually
  because it was created for `macontrol` or with read-only Contents.
  Edit the existing token at
  <https://github.com/settings/personal-access-tokens> (repository
  access and permissions can be changed in place; the token value, and
  so the secret, stays the same).
- To ship the formula for a release that already failed, update
  `Formula/macontrol.rb` in the tap by hand: change only `version`, the
  download `url` and `sha256` (from the release's `checksums.txt`),
  commit it as `chore(tap): macontrol vX.Y.Z`. That is what GoReleaser
  would have written as long as `.goreleaser.yaml` didn't change
  between the two tags. v1.0.3 was finished this way.

### `RELEASE_PLEASE_PAT` rotation

Fine-grained PATs expire after at most 1 year. Set a calendar
reminder ~11 months out. To rotate:

1. Generate a new fine-grained PAT under
   <https://github.com/settings/personal-access-tokens/new>:
   - Repository access: only `amiwrpremium/macontrol`
   - Permissions: `Contents: Read and write`, `Pull requests: Read and write`
2. Replace the secret:
   ```bash
   echo 'github_pat_…' | gh secret set RELEASE_PLEASE_PAT --repo amiwrpremium/macontrol
   ```
3. Delete the old PAT under
   <https://github.com/settings/personal-access-tokens>.
4. Verify by pushing an empty commit to master and watching
   release-please.yml run cleanly.

## Initial-version override

The first release was pinned to v0.1.0 (release-please's default
for Go is v1.0.0, which overclaims for a brand-new bot). The pin
lives in `release-please-config.json`:

```json
"packages": {
  ".": {
    "package-name": "macontrol",
    "initial-version": "0.1.0"
  }
}
```

`initial-version` is consulted only on the first release. After v0.1.0
is tagged, this field is ignored — subsequent releases follow the
standard semver bump rules.

When the project graduates to v1.0.0 (stable API, breaking changes
managed via SemVer):

- Either merge a PR with a `feat!:` commit (auto-bumps to 1.0.0).
- Or manually edit `.release-please-manifest.json` to `{".": "1.0.0"}`
  in a release PR.

## Hotfix releases

If a release ships with a critical bug:

1. Branch from the release tag:
   ```bash
   git switch -c hotfix/critical-thing v0.2.0
   ```
2. Apply the fix as a `fix:` commit.
3. Open a PR to master.
4. After it merges, release-please opens a `chore(release): 0.2.1`
   PR.
5. Merge that. v0.2.1 ships.

This works because release-please reads the full commit history, not
just the recent push.

## Release frequency

No fixed cadence. Releases ship when there's something worth
shipping. Typical pattern:

- Patch releases (v0.2.1) — within hours of a regression being
  reported and fixed.
- Minor releases (v0.3.0) — when 3–5 new features have accumulated.
- Major releases (v1.0.0+) — when API stability is committed.

Don't accumulate features for weeks before releasing. Small frequent
releases keep the CHANGELOG digestible.

## Verifying a release

After the release.yml run completes:

1. **GitHub Release exists**:
   ```
   https://github.com/amiwrpremium/macontrol/releases/tag/v0.2.0
   ```
   Should show the changelog, the tarball, and `checksums.txt`.

2. **Homebrew tap updated**:
   ```
   https://github.com/amiwrpremium/homebrew-tap/blob/master/Formula/macontrol.rb
   ```
   `version` and `sha256` should match the new release.

3. **Brew install works**:
   ```bash
   brew update
   brew info macontrol         # shows new version
   brew upgrade macontrol      # installs it
   macontrol --version         # confirms
   ```

4. **Manual install works**:
   ```bash
   curl -fsSL https://raw.githubusercontent.com/amiwrpremium/macontrol/master/scripts/install.sh | sh
   ```
   Should download the new tarball and install.

If any of these are wrong, the `release.yml` log has details. Common
issues:

- **HOMEBREW_TAP_TOKEN expired** — generate a new one, update the
  secret, manually edit the formula or wait for next release.
- **Tarball missing files** — check `.goreleaser.yaml` `archives.files`
  list.
- **Checksum mismatch** — almost never; would be a GoReleaser bug.

## What if the cascade DOESN'T work

You merged the release-please PR but `release.yml` never fired —
the GitHub Release stays empty (no assets) and the tap formula
isn't bumped. Symptom: `gh run list --workflow=release.yml --limit 1`
shows no new run.

Most likely causes, in order:

1. **`RELEASE_PLEASE_PAT` reverted to `GITHUB_TOKEN`.** Tags pushed
   by `GITHUB_TOKEN` don't cascade. Verify with:
   ```bash
   grep token: .github/workflows/release-please.yml
   # should print: token: ${{ secrets.RELEASE_PLEASE_PAT }}
   ```
   Fix: restore the PAT reference.

2. **`RELEASE_PLEASE_PAT` expired or has wrong scope.** The
   `release-please.yml` job log shows a 401/403 from GitHub. Fix:
   rotate per the runbook above.

3. **Ruleset blocks the tag push.** The `release-tags` ruleset
   blocks `deletion` / `non_fast_forward` / `update`, but **not**
   `create`. If someone added a `create` rule, release-please will
   fail to push the tag. Fix: remove `create` from the ruleset's
   rules, or add the PAT user as a bypass actor.

### Manual recovery

If you need to ship now while debugging:

```bash
# The tag exists (release-please created it). Manually trigger
# release.yml against it. Requires temporarily adding
# `workflow_dispatch:` to release.yml's `on:` block, OR fall back
# to the legacy ruleset-off / delete-and-recreate-tag dance.
```

The legacy dance (used for v0.1.0 → v0.1.3 before `RELEASE_PLEASE_PAT`
landed) is:

```bash
# 1. Disable the release-tags ruleset
gh api repos/amiwrpremium/macontrol/rulesets/<id> \
  | jq '.enforcement = "disabled" | {name, target, enforcement, conditions, rules, bypass_actors}' \
  | gh api repos/amiwrpremium/macontrol/rulesets/<id> -X PUT --input -

# 2. Delete the empty release + tag
gh release delete v0.X.Y --repo amiwrpremium/macontrol --cleanup-tag --yes

# 3. Recreate the tag and push (real git push DOES cascade)
git tag v0.X.Y <merge-commit-sha>
git push origin v0.X.Y

# 4. Re-enable the ruleset (flip "disabled" back to "active")
```

This is the original workaround documented in the project's git
history (PRs #15, #17, #18). Should not be needed in normal
operation post-PR-#19.

## Skipping a release

To merge `feat:` commits without triggering a release (rare):

- Use type `chore:` instead. Loses CHANGELOG entry but no release PR
  opens.
- Or merge the feat normally, then close the release PR without
  merging — release-please will reopen it on the next push.

## Manually creating a release

If automation breaks and you need to ship now:

```bash
# Tag manually
git tag -a v0.2.1 -m "v0.2.1"
git push origin v0.2.1
```

The tag push triggers `release.yml`. GoReleaser handles the rest. The
release PR (if open) becomes stale — close it, release-please will
re-sync on the next push.

This bypasses release-please's CHANGELOG generation, so you'd need to
edit `CHANGELOG.md` by hand.

## Yanking a release

GitHub doesn't actually delete releases (they leave a "yanked" marker).
Procedure:

1. Edit the release on GitHub, mark it as `pre-release` (un-pins it
   from "latest").
2. Delete the tarball assets if they're harmful.
3. Update the homebrew-tap formula to point at the previous version
   (manually edit the .rb file in the tap repo).
4. Open a hotfix to master and ship the next patch release.

`brew upgrade macontrol` then naturally rolls users to the patched
version.

Tags themselves are protected by the `release-tags` ruleset and can't
be deleted. That's intentional — never let a published release tag
disappear.

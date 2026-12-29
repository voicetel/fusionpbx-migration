# Releasing fusionpbx-migration

Releases are tagged `vMAJOR.MINOR.PATCH` on `master`. Pushing a tag triggers
the Release workflow (`.github/workflows/release.yml`), which builds both
binaries (`fusion-migrate`, `fusion-runtime`) for linux/amd64 and linux/arm64
and attaches them to a GitHub release with a `SHA256SUMS` file.

## Procedure

1. **Changelog.** Every user-visible change lands with a `CHANGELOG.md`
   "Unreleased" entry. Before a release, move that section to a version
   heading: `## vX.Y.Z — YYYY-MM-DD`. Features and fixes both landed → bump
   the minor; fixes only → bump the patch.
2. **Gate.** On the release commit, run:
   ```sh
   make check      # gofmt, vet, race-enabled tests, golangci-lint
   make security   # gosec, govulncheck, deadcode
   make verify     # the reference scenario suite
   ```
   All must pass. (`make check` needs `$HOME/go/bin` on PATH for
   golangci-lint.)
3. **Merge.** Open a pull request with the changelog and documentation
   changes, and merge it to `master` (the repository's normal route). The
   commit message is `Release vX.Y.Z`.
4. **Tag.** On the merge commit, cut an **annotated** tag:
   ```sh
   git tag -a vX.Y.Z -m "fusionpbx-migration vX.Y.Z" && git push origin refs/tags/vX.Y.Z
   ```
   The tag message names the release; the workflow does the rest.
5. **Verify.** Watch the Release workflow run (`gh run watch <id>
   --exit-status`), then check the release: `gh release view vX.Y.Z` — it
   must be published (not draft) with five assets:
   `fusion-migrate_linux_{amd64,arm64}`, `fusion-runtime_linux_{amd64,arm64}`,
   `SHA256SUMS`. Run a downloaded `fusion-migrate version` and
   `fusion-runtime --version`: both must print the tag without `+dirty`, which `go build` takes from the checkout.

## Rules

- The tag goes on `master`'s merge commit only, and only after the gate has
  passed for that exact commit.
- Never re-tag or move a published tag. If the release has a defect, fix on
  `master` and cut the next patch version.
- Re-releasing an existing tag is possible with the workflow's
  `workflow_dispatch` (`tag` input), but is for rebuilding a broken release,
  not for changing its contents.
- A correction to a published release's notes goes into `CHANGELOG.md` on `master`
  first and then onto the page (`gh release edit vX.Y.Z --notes-file`). The
  workflow takes the notes from the tag's own changelog, so after deleting and
  publishing a release again, put the notes from `master` back, and check with
  `gh release list` that the newest version is still marked Latest.

## What a release does *not* do

A release publishes binaries for operators to download. It does not deploy
anything: a `fusion-runtime` instance is stood up per migrated site as part
of the cutover (see `docs/cutover-runbook.md` and
`docs/runtime-deployment.md`).

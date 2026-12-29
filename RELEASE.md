# Releasing pgmigrate

pgmigrate has three Go modules in one repository:

- Root library module: `github.com/peterldowns/pgmigrate` (`.`)
- CLI module: `github.com/peterldowns/pgmigrate/cmd/pgmigrate` (`cmd/pgmigrate`)
- Example app module: `github.com/peterldowns/pgmigrate/example` (`example`)

`cmd/pgmigrate` and `example` live in separate `go.mod` files so library consumers (`go get github.com/peterldowns/pgmigrate`) do not pull in CLI or example dependencies (`cobra`, `charm.land/log`, `pgtestdb`, etc.). Both submodules use `replace` directives pointing at the root library so they always build and test against local changes without `go.work`, and releases ship under a single `vX.Y.Z` tag.

## Release Workflow

1. **Prepare the version bump on a branch:**
   ```sh
   mise run //:release-prepare v0.5.0
   ```
   This updates `VERSION` and the latest version badge in `README.md` (and inserts a `CHANGELOG.md` stub if present), tidies all modules, and verifies consistency with `mise run //:release-check`.

2. **Open a PR, wait for CI, and merge to `main`.**

3. **Tag and publish from `main`:**
   ```sh
   git checkout main && git pull --ff-only
   mise run //:release-publish -- --dry-run
   mise run //:release-publish
   ```
   This creates and pushes the annotated tag `v0.5.0` and warms `proxy.golang.org` (`.info`, `.mod`, `.zip`) for `github.com/peterldowns/pgmigrate@v0.5.0`.

4. **CI publishes artifacts automatically on the `v0.5.0` tag:**
   - `.github/workflows/release.yaml` runs GoReleaser to publish static binaries (`pgmigrate-{darwin,linux}-{amd64,arm64}`) and `checksums.txt` to the GitHub Release.
   - `.github/workflows/docker.yaml` builds and pushes multi-arch (`linux/amd64`, `linux/arm64`) images to `ghcr.io/peterldowns/pgmigrate`.

## Local Snapshot Builds

To test the GoReleaser build locally without publishing:

```sh
mise run //:snapshot
```

## Recovery & Troubleshooting

- **Never delete or force-push a tag after `sum.golang.org` has indexed it.**
  The Go checksum database (`sum.golang.org`) is append-only and immutable. Once a tag is fetched through `proxy.golang.org`, retagging it with different contents causes checksum mismatch errors for downstream users. Fix the issue on `main` and cut a new patch version instead.
- **Tag pushed on the wrong commit (not yet indexed):**
  If a tag has not yet been requested from `proxy.golang.org` or recorded in `sum.golang.org`, remove it locally and remotely (`git tag -d vX.Y.Z && git push origin :refs/tags/vX.Y.Z`), fix the issue, and re-run `mise run //:release-publish`.
- **`proxy.golang.org` returns 404 or stale data:**
  GitHub tags can take a moment to propagate. Wait briefly and re-run `mise run //:release-goproxy`.

# Releasing pgmigrate

pgmigrate uses a multi-module repository layout:

- Root library module: `github.com/peterldowns/pgmigrate` (`.`)
- CLI module: `github.com/peterldowns/pgmigrate/cmd/pgmigrate` (`cmd/pgmigrate`)
- Example app module: `github.com/peterldowns/pgmigrate/example` (`example`)

## Why Releases Are Two-Phase

Unlike library-only submodules, `cmd/pgmigrate` is a `package main` module installed by users via `go install github.com/peterldowns/pgmigrate/cmd/pgmigrate@<version>` and `go get -tool`. Go rejects `replace` directives in `main` modules installed by version, so `cmd/pgmigrate/go.mod` and `example/go.mod` must never contain `replace` directives.

Because of that:

- During local development and CI, `go.work` connects `.`, `./cmd/pgmigrate`, and `./example` so changes across modules test together, while `mise run //:test-standalone` (`GOWORK=off go test -race -count=1 ./...`) verifies the root library compiles and passes tests on its own.
- During a release, the root tag (`vX.Y.Z`) must be pushed and indexed on `proxy.golang.org` first so `cmd/pgmigrate/go.mod` and `example/go.mod` can require `vX.Y.Z` and compute real `go.sum` entries via `go mod tidy`.

## Release Workflow

### Phase 1: Root library (`vX.Y.Z`)

1. **Prepare the version bump on a branch:**
   ```sh
   mise run //:release-prepare v0.5.0
   ```
   This updates `VERSION` and the latest version badge in `README.md` (and inserts a `CHANGELOG.md` stub if present), runs `mise run //:tidy`, and verifies consistency with `mise run //:release-check`. Submodule `go.mod` files intentionally stay on the previous released root version during Phase 1 so `go mod tidy` succeeds in CI.

2. **Open a PR, wait for CI, and merge to `main`.**

3. **Tag and publish the root module from `main`:**
   ```sh
   git checkout main && git pull --ff-only
   mise run //:release-publish-root -- --dry-run
   mise run //:release-publish-root
   ```
   This creates and pushes the annotated tag `v0.5.0` and warms `proxy.golang.org` (`.info`, `.mod`, `.zip`) for `github.com/peterldowns/pgmigrate@v0.5.0`.

### Phase 2: Submodules (`cmd/pgmigrate/vX.Y.Z` and `example/vX.Y.Z`)

4. **Bump and tidy submodules on a branch:**
   ```sh
   mise run //:release-prepare-submodules
   ```
   This verifies `v0.5.0` exists on `origin`, updates `cmd/pgmigrate/go.mod` and `example/go.mod` to require `github.com/peterldowns/pgmigrate v0.5.0`, runs `mise run //:tidy` to update `go.mod`/`go.sum`, and runs `mise run //:release-check`.

5. **Open a PR, wait for CI, and merge to `main`.**

6. **Tag and publish the submodules from `main`:**
   ```sh
   git checkout main && git pull --ff-only
   mise run //:release-publish-submodules -- --dry-run
   mise run //:release-publish-submodules
   ```
   This creates annotated tags `cmd/pgmigrate/v0.5.0` and `example/v0.5.0`, pushes them atomically, and warms `proxy.golang.org` for both submodules.

## Recovery & Troubleshooting

- **Never delete or force-push a tag after `sum.golang.org` has indexed it.**
  The Go checksum database (`sum.golang.org`) is append-only and immutable. Once a tag is fetched through `proxy.golang.org`, retagging it with different contents causes checksum mismatch errors for downstream users. Fix the issue on `main` and cut a new patch version instead.
- **Tag pushed on the wrong commit (not yet indexed):**
  If a tag has not yet been requested from `proxy.golang.org` or recorded in `sum.golang.org`, remove it locally and remotely (`git tag -d <tag> && git push origin :refs/tags/<tag>`), fix the issue, and re-run the publish command.
- **`proxy.golang.org` returns 404 or stale data:**
  GitHub tags can take a moment to propagate. Wait briefly and re-run `mise run //:release-goproxy` (or pass `--root-only` / `--submodules-only`).

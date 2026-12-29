#!/usr/bin/env bash
# Self-contained fixture tests for scripts/release.sh.
# Compatible with macOS stock Bash 3.2+.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
RELEASE_SCRIPT="${SCRIPT_DIR}/release.sh"

PASS_COUNT=0
FAIL_COUNT=0
TMP_ROOT="$(mktemp -d)"
cleanup() {
	rm -rf "$TMP_ROOT"
}
trap cleanup EXIT

pass() {
	PASS_COUNT=$((PASS_COUNT + 1))
	printf '  PASS: %s\n' "$1"
}

fail() {
	FAIL_COUNT=$((FAIL_COUNT + 1))
	printf '  FAIL: %s\n' "$1" >&2
}

assert_eq() {
	local name="$1" expected="$2" actual="$3"
	if [ "$expected" = "$actual" ]; then
		pass "$name"
	else
		fail "${name} (expected '${expected}', got '${actual}')"
	fi
}

assert_contains() {
	local name="$1" haystack="$2" needle="$3"
	if grep -F -q -- "$needle" <<< "$haystack"; then
		pass "$name"
	else
		fail "${name} (expected output to contain '${needle}', got '${haystack}')"
	fi
}

assert_succeeds() {
	local name="$1"
	shift
	local out
	if out="$("$@" 2>&1)"; then
		pass "$name"
	else
		fail "${name} (unexpected failure: ${out})"
	fi
}

assert_fails() {
	local name="$1"
	local expected_substr="$2"
	shift 2
	local out
	if out="$("$@" 2>&1)"; then
		fail "${name} (expected failure, but succeeded: ${out})"
	else
		if [ -z "$expected_substr" ] || grep -F -q -- "$expected_substr" <<< "$out"; then
			pass "$name"
		else
			fail "${name} (failed as expected, but missing '${expected_substr}' in: ${out})"
		fi
	fi
}

# Create a fresh fixture repo with a local bare remote.
# Echoes "<repo_dir>|<bare_dir>".
create_fixture() {
	local name="$1"
	local base="${TMP_ROOT}/${name}"
	local dir="${base}/repo"
	local bare="${base}/origin.git"
	mkdir -p "${dir}/scripts" "${dir}/cmd/pgmigrate" "${dir}/example"
	cp "$RELEASE_SCRIPT" "${dir}/scripts/release.sh"
	chmod +x "${dir}/scripts/release.sh"

	printf 'v0.4.0\n' > "${dir}/VERSION"
	cat > "${dir}/README.md" <<'EOF'
# pgmigrate

![Latest Version](https://badgers.space/badge/latest%20version/v0.4.0/blueviolet?corner_radius=m)
EOF

	cat > "${dir}/go.mod" <<'EOF'
module github.com/peterldowns/pgmigrate

go 1.24.0
EOF

	cat > "${dir}/cmd/pgmigrate/go.mod" <<'EOF'
module github.com/peterldowns/pgmigrate/cmd/pgmigrate

go 1.25.8

require (
	github.com/peterldowns/pgmigrate v0.0.0
)

replace github.com/peterldowns/pgmigrate => ../..
EOF

	cat > "${dir}/example/go.mod" <<'EOF'
module github.com/peterldowns/pgmigrate/example

go 1.25.8

require (
	github.com/peterldowns/pgmigrate v0.0.0
)

replace github.com/peterldowns/pgmigrate => ..
EOF

	git init -q --bare "$bare"
	git -C "$dir" init -q
	git -C "$dir" config user.email "test@example.com"
	git -C "$dir" config user.name "Test User"
	git -C "$dir" checkout -q -b main
	git -C "$dir" remote add origin "$bare"
	git -C "$dir" add .
	git -C "$dir" commit -q -m "initial commit"
	git -C "$dir" push -q -u origin main

	printf '%s|%s\n' "$dir" "$bare"
}

# Create a fake `go` stub in a bin directory that logs calls and succeeds.
create_fake_go_bin() {
	local bin_dir="$1"
	local log_file="$2"
	mkdir -p "$bin_dir"
	cat > "${bin_dir}/go" <<EOF
#!/usr/bin/env bash
printf 'PWD=%s GOWORK=%s ARGS=%s\n' "\$PWD" "\${GOWORK:-}" "\$*" >> "${log_file}"
exit 0
EOF
	chmod +x "${bin_dir}/go"
}

# Create a fake `curl` stub that logs fetched URLs and succeeds.
create_fake_curl_bin() {
	local bin_dir="$1"
	local log_file="$2"
	mkdir -p "$bin_dir"
	cat > "${bin_dir}/curl" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >> "${log_file}"
exit 0
EOF
	chmod +x "${bin_dir}/curl"
}

printf 'Running scripts/release_test.sh...\n'

# ---------------------------------------------------------------------------
# 1. modules & tags
# ---------------------------------------------------------------------------
pair="$(create_fixture basic)"
fx="${pair%|*}"

expected_modules=".
cmd/pgmigrate
example"
assert_eq "modules lists root and sorted submodules" "$expected_modules" "$("${fx}/scripts/release.sh" modules)"
assert_eq "tags prints root release tag from VERSION" "v0.4.0" "$("${fx}/scripts/release.sh" tags)"
assert_eq "tags accepts explicit prerelease version" "v1.2.3-rc.1" "$("${fx}/scripts/release.sh" tags v1.2.3-rc.1)"
assert_fails "tags rejects invalid version" "invalid version" "${fx}/scripts/release.sh" tags "0.4.0"

# ---------------------------------------------------------------------------
# 2. check validation rules
# ---------------------------------------------------------------------------
assert_succeeds "check passes on valid fixture" "${fx}/scripts/release.sh" check
assert_succeeds "check --publish passes on clean main" "${fx}/scripts/release.sh" check --publish

# Bad VERSION
pair="$(create_fixture bad-version)"
fx_ver="${pair%|*}"
printf '0.4.0\n' > "${fx_ver}/VERSION"
assert_fails "check rejects VERSION without v prefix" "not valid semver" "${fx_ver}/scripts/release.sh" check

# Tracked go.work rejected
pair="$(create_fixture tracked-gowork)"
fx_gw="${pair%|*}"
cat > "${fx_gw}/go.work" <<'EOF'
go 1.25.8

use (
	.
	./cmd/pgmigrate
	./example
)
EOF
git -C "$fx_gw" add go.work
assert_fails "check rejects tracked go.work" "go.work must not be tracked in git" "${fx_gw}/scripts/release.sh" check

# Untracked local go.work allowed (not committed)
git -C "$fx_gw" rm -q --cached go.work
assert_succeeds "check allows untracked local go.work" "${fx_gw}/scripts/release.sh" check

# Missing replace directive in submodule
pair="$(create_fixture missing-replace)"
fx_norep="${pair%|*}"
cat > "${fx_norep}/cmd/pgmigrate/go.mod" <<'EOF'
module github.com/peterldowns/pgmigrate/cmd/pgmigrate

go 1.25.8

require (
	github.com/peterldowns/pgmigrate v0.0.0
)
EOF
assert_fails "check rejects missing replace directive" "missing replace directive 'github.com/peterldowns/pgmigrate => ../..'" "${fx_norep}/scripts/release.sh" check

# Wrong replace path in submodule
pair="$(create_fixture wrong-replace)"
fx_badrep="${pair%|*}"
cat > "${fx_badrep}/cmd/pgmigrate/go.mod" <<'EOF'
module github.com/peterldowns/pgmigrate/cmd/pgmigrate

go 1.25.8

require (
	github.com/peterldowns/pgmigrate v0.0.0
)

replace github.com/peterldowns/pgmigrate => ..
EOF
assert_fails "check rejects wrong replace relative path" "unexpected replace directive" "${fx_badrep}/scripts/release.sh" check

# Extra unexpected replace directive in block form
pair="$(create_fixture extra-replace)"
fx_extrep="${pair%|*}"
cat > "${fx_extrep}/example/go.mod" <<'EOF'
module github.com/peterldowns/pgmigrate/example

go 1.25.8

require (
	github.com/peterldowns/pgmigrate v0.0.0
)

replace (
	github.com/peterldowns/pgmigrate => ..
	github.com/other/pkg => /tmp/other
)
EOF
assert_fails "check rejects extra replace directive" "unexpected replace directive 'github.com/other/pkg => /tmp/other'" "${fx_extrep}/scripts/release.sh" check

# Block-form replace with only expected root replace succeeds
cat > "${fx_extrep}/example/go.mod" <<'EOF'
module github.com/peterldowns/pgmigrate/example

go 1.25.8

require (
	github.com/peterldowns/pgmigrate v0.0.0
)

replace (
	github.com/peterldowns/pgmigrate => ..
)
EOF
assert_succeeds "check accepts block-form root replace directive" "${fx_extrep}/scripts/release.sh" check

# Submodule go version older than root
pair="$(create_fixture old-sub-go)"
fx_subgo="${pair%|*}"
cat > "${fx_subgo}/example/go.mod" <<'EOF'
module github.com/peterldowns/pgmigrate/example

go 1.23.0

require (
	github.com/peterldowns/pgmigrate v0.0.0
)

replace github.com/peterldowns/pgmigrate => ..
EOF
assert_fails "check rejects submodule go version older than root" "older than root go version" "${fx_subgo}/scripts/release.sh" check

# Missing direct require for root
pair="$(create_fixture missing-req)"
fx_req="${pair%|*}"
cat > "${fx_req}/example/go.mod" <<'EOF'
module github.com/peterldowns/pgmigrate/example

go 1.25.8

replace github.com/peterldowns/pgmigrate => ..
EOF
assert_fails "check rejects missing root require" "missing direct require" "${fx_req}/scripts/release.sh" check

# README badge mismatch
pair="$(create_fixture bad-readme)"
fx_rdm="${pair%|*}"
cat > "${fx_rdm}/README.md" <<'EOF'
![Latest Version](https://badgers.space/badge/latest%20version/v0.3.9/blueviolet?corner_radius=m)
EOF
assert_fails "check rejects README badge mismatch" "latest version badge 'v0.3.9' != VERSION 'v0.4.0'" "${fx_rdm}/scripts/release.sh" check

# CHANGELOG checks
pair="$(create_fixture changelog)"
fx_cl="${pair%|*}"
cat > "${fx_cl}/CHANGELOG.md" <<'EOF'
# Changelog

## v0.3.0 (2025-01-01)
- old change
EOF
assert_fails "check rejects missing CHANGELOG heading" 'missing heading "## v0.4.0"' "${fx_cl}/scripts/release.sh" check

cat > "${fx_cl}/CHANGELOG.md" <<'EOF'
# Changelog

## v0.4.0 (2026-01-01)
- TODO: fill in

## v0.3.0 (2025-01-01)
- old change
EOF
assert_fails "check rejects CHANGELOG TODO" 'still contains TODO' "${fx_cl}/scripts/release.sh" check

cat > "${fx_cl}/CHANGELOG.md" <<'EOF'
# Changelog

## v0.4.0 (2026-01-01)
- real change
EOF
assert_succeeds "check passes with clean CHANGELOG" "${fx_cl}/scripts/release.sh" check

# --publish guards: dirty tree, wrong branch, remote failure, existing tag
pair="$(create_fixture publish-guards)"
fx_pg="${pair%|*}"
echo "dirty" > "${fx_pg}/README.md"
assert_fails "check --publish rejects dirty tree" "working tree is not clean" "${fx_pg}/scripts/release.sh" check --publish
git -C "$fx_pg" checkout -q -- README.md

git -C "$fx_pg" checkout -q -b feature/test
assert_fails "check --publish rejects non-main branch" "required release branch 'main'" "${fx_pg}/scripts/release.sh" check --publish
git -C "$fx_pg" checkout -q main

git -C "$fx_pg" remote set-url origin "${TMP_ROOT}/does-not-exist.git"
assert_fails "check --publish fails on unreachable origin" "failed to query remote tags from origin" "${fx_pg}/scripts/release.sh" check --publish

# ---------------------------------------------------------------------------
# 3. tidy uses each module's own go version with GOWORK=off
# ---------------------------------------------------------------------------
pair="$(create_fixture tidy)"
fx_tidy="${pair%|*}"
fake_bin="${TMP_ROOT}/fake-go-bin"
go_log="${TMP_ROOT}/go.log"
create_fake_go_bin "$fake_bin" "$go_log"
assert_succeeds "tidy succeeds with fake go" env PATH="${fake_bin}:${PATH}" "${fx_tidy}/scripts/release.sh" tidy
log_content="$(cat "$go_log")"
assert_contains "tidy runs root with go 1.24.0 and GOWORK=off" "$log_content" "PWD=${fx_tidy} GOWORK=off ARGS=mod tidy -go=1.24.0 -compat=1.24.0"
assert_contains "tidy runs cmd/pgmigrate with go 1.25.8 and GOWORK=off" "$log_content" "PWD=${fx_tidy}/cmd/pgmigrate GOWORK=off ARGS=mod tidy -go=1.25.8 -compat=1.25.8"
assert_contains "tidy runs example with go 1.25.8 and GOWORK=off" "$log_content" "PWD=${fx_tidy}/example GOWORK=off ARGS=mod tidy -go=1.25.8 -compat=1.25.8"

# ---------------------------------------------------------------------------
# 4. prepare + CHANGELOG stub + snapshot tag exclusion + E2E publish
# ---------------------------------------------------------------------------
pair="$(create_fixture e2e)"
fx_e2e="${pair%|*}"
bare_e2e="${pair#*|}"

# Seed an existing release tag, a commit, a +commit snapshot tag, and another commit.
git -C "$fx_e2e" tag -a v0.4.0 -m "Release v0.4.0"
printf 'a\n' > "${fx_e2e}/notes.txt"
git -C "$fx_e2e" add notes.txt
git -C "$fx_e2e" commit -q -m "feat: first change after v0.4.0"
git -C "$fx_e2e" tag "v0.4.0+commit.abc1234"
printf 'b\n' >> "${fx_e2e}/notes.txt"
git -C "$fx_e2e" add notes.txt
git -C "$fx_e2e" commit -q -m "fix: second change after snapshot"

cat > "${fx_e2e}/CHANGELOG.md" <<'EOF'
# Changelog

## v0.4.0 (2025-10-01)
- previous release
EOF
chmod 640 "${fx_e2e}/CHANGELOG.md"
git -C "$fx_e2e" add CHANGELOG.md
git -C "$fx_e2e" commit -q -m "docs: add changelog"
git -C "$fx_e2e" push -q origin main

fake_e2e_bin="${TMP_ROOT}/fake-e2e-bin"
e2e_go_log="${TMP_ROOT}/e2e-go.log"
e2e_curl_log="${TMP_ROOT}/e2e-curl.log"
create_fake_go_bin "$fake_e2e_bin" "$e2e_go_log"
create_fake_curl_bin "$fake_e2e_bin" "$e2e_curl_log"

assert_succeeds "prepare bumps to v0.5.0" env PATH="${fake_e2e_bin}:${PATH}" "${fx_e2e}/scripts/release.sh" prepare v0.5.0
assert_eq "prepare updates VERSION" "v0.5.0" "$(tr -d '[:space:]' < "${fx_e2e}/VERSION")"
assert_contains "prepare updates README badge" "$(cat "${fx_e2e}/README.md")" "latest%20version/v0.5.0/"
cl_text="$(cat "${fx_e2e}/CHANGELOG.md")"
assert_contains "prepare inserts CHANGELOG heading" "$cl_text" "## v0.5.0 ("
assert_contains "prepare includes commits before +commit snapshot tag" "$cl_text" "feat: first change after v0.4.0"
assert_contains "prepare includes commits after +commit snapshot tag" "$cl_text" "fix: second change after snapshot"

# Verify CHANGELOG permissions preserved (640).
if [ "$(uname -s)" = "Darwin" ]; then
	cl_mode="$(stat -f '%Lp' "${fx_e2e}/CHANGELOG.md")"
else
	cl_mode="$(stat -c '%a' "${fx_e2e}/CHANGELOG.md")"
fi
assert_eq "prepare preserves CHANGELOG.md permissions" "640" "$cl_mode"

# Commit prepared changes on main.
git -C "$fx_e2e" add VERSION README.md CHANGELOG.md
git -C "$fx_e2e" commit -q -m "chore: prepare v0.5.0"
git -C "$fx_e2e" push -q origin main

# Pre-tag validation rejects bad GOPROXY env before creating any tag.
assert_fails "publish validates GOPROXY_ATTEMPTS before tagging" "GOPROXY_ATTEMPTS" \
	env PATH="${fake_e2e_bin}:${PATH}" GOPROXY_ATTEMPTS=0 "${fx_e2e}/scripts/release.sh" publish
assert_fails "no local tag created after invalid GOPROXY_ATTEMPTS" "" \
	git -C "$fx_e2e" rev-parse -q --verify refs/tags/v0.5.0

# Dry-run succeeds without creating tags.
assert_succeeds "publish --dry-run succeeds" \
	env PATH="${fake_e2e_bin}:${PATH}" "${fx_e2e}/scripts/release.sh" publish --dry-run
assert_fails "publish --dry-run creates no local tag" "" \
	git -C "$fx_e2e" rev-parse -q --verify refs/tags/v0.5.0

# Real publish tags, pushes to bare remote, and warms goproxy.
assert_succeeds "publish tags, pushes, and warms goproxy" \
	env PATH="${fake_e2e_bin}:${PATH}" GOPROXY_URL="https://proxy.example" GOPROXY_DELAY=0 \
	"${fx_e2e}/scripts/release.sh" publish
assert_succeeds "v0.5.0 exists on bare origin" \
	git -C "$bare_e2e" rev-parse -q --verify refs/tags/v0.5.0

curl_log="$(cat "$e2e_curl_log")"
assert_contains "publish warms .info" "$curl_log" "https://proxy.example/github.com/peterldowns/pgmigrate/@v/v0.5.0.info"
assert_contains "publish warms .mod" "$curl_log" "https://proxy.example/github.com/peterldowns/pgmigrate/@v/v0.5.0.mod"
assert_contains "publish warms .zip" "$curl_log" "https://proxy.example/github.com/peterldowns/pgmigrate/@v/v0.5.0.zip"

# Re-running publish now fails because tag already exists.
assert_fails "second publish rejects existing tag" "already exists locally" \
	env PATH="${fake_e2e_bin}:${PATH}" "${fx_e2e}/scripts/release.sh" publish

# Real repo check sanity.
assert_succeeds "check passes on actual repository" "$RELEASE_SCRIPT" check

printf '\nResults: %d passed, %d failed\n' "$PASS_COUNT" "$FAIL_COUNT"
if [ "$FAIL_COUNT" -ne 0 ]; then
	exit 1
fi

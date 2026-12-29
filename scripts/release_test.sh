#!/usr/bin/env bash
# Self-contained test suite for scripts/release.sh (Bash 3.2+ compatible).

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
RELEASE_SCRIPT="${SCRIPT_DIR}/release.sh"
TMP_ROOT="${TMPDIR:-/tmp}"
TMP_BASE="$(mktemp -d "${TMP_ROOT%/}/pgmigrate-release-test.XXXXXX")"
trap 'rm -rf "$TMP_BASE"' EXIT

PASS_COUNT=0
FAIL_COUNT=0

pass() {
	PASS_COUNT=$((PASS_COUNT + 1))
	printf 'PASS: %s\n' "$1"
}

fail() {
	FAIL_COUNT=$((FAIL_COUNT + 1))
	printf 'FAIL: %s\n' "$1" >&2
	if [ "$#" -ge 2 ]; then
		printf '      %s\n' "$2" >&2
	fi
}

assert_eq() {
	local name="$1"
	local expected="$2"
	local actual="$3"
	if [ "$expected" = "$actual" ]; then
		pass "$name"
	else
		fail "$name" "expected: $(printf '%q' "$expected") | actual: $(printf '%q' "$actual")"
	fi
}

assert_contains() {
	local name="$1"
	local haystack="$2"
	local needle="$3"
	if grep -Fq -- "$needle" <<< "$haystack"; then
		pass "$name"
	else
		fail "$name" "expected output to contain: ${needle} | got: ${haystack}"
	fi
}

assert_not_contains() {
	local name="$1"
	local haystack="$2"
	local needle="$3"
	if grep -Fq -- "$needle" <<< "$haystack"; then
		fail "$name" "expected output NOT to contain: ${needle} | got: ${haystack}"
	else
		pass "$name"
	fi
}

assert_fails() {
	local name="$1"
	local expected_substr="$2"
	shift 2
	local out
	if out="$("$@" 2>&1)"; then
		fail "$name" "expected non-zero exit, got 0 (output: ${out})"
		return
	fi
	if [ -n "$expected_substr" ] && ! grep -Fq -- "$expected_substr" <<< "$out"; then
		fail "$name" "expected error containing '${expected_substr}', got: ${out}"
		return
	fi
	pass "$name"
}

# Create a minimal realistic pgmigrate-like fixture repo.
create_fixture() {
	local name="$1"
	local dir="${TMP_BASE}/${name}"
	mkdir -p "${dir}/scripts" "${dir}/cmd/pgmigrate" "${dir}/cmd/helper" "${dir}/example"
	cp "$RELEASE_SCRIPT" "${dir}/scripts/release.sh"
	chmod +x "${dir}/scripts/release.sh"

	printf 'v0.4.0\n' > "${dir}/VERSION"

	cat > "${dir}/go.mod" <<'EOF'
module github.com/example/pgmigrate

go 1.24.0
EOF

	cat > "${dir}/go.work" <<'EOF'
go 1.25.8

use (
	.
	./cmd/pgmigrate
	./example
)
EOF

	cat > "${dir}/README.md" <<'EOF'
# pgmigrate
![Latest Version](https://badgers.space/badge/latest%20version/v0.4.0/blueviolet?corner_radius=m)
Historical note: v0.4.0 added multi-schema support.
EOF

	cat > "${dir}/cmd/pgmigrate/go.mod" <<'EOF'
module github.com/example/pgmigrate/cmd/pgmigrate

go 1.25.8

require (
	github.com/example/pgmigrate v0.4.0 // direct dep
)
EOF

	cat > "${dir}/example/go.mod" <<'EOF'
module github.com/example/pgmigrate/example

go 1.25.8

require github.com/example/pgmigrate v0.4.0
EOF

	# cmd/helper intentionally has no go.mod
	printf 'package helper\n' > "${dir}/cmd/helper/helper.go"

	printf '%s\n' "$dir"
}

init_git_with_remote() {
	local dir="$1"
	local remote_dir="${dir}.bare.git"
	git init --bare -b main "$remote_dir" >/dev/null 2>&1 || git init --bare "$remote_dir" >/dev/null 2>&1
	git --git-dir="$remote_dir" config user.email "test@example.com"
	git --git-dir="$remote_dir" config user.name "Test User"
	git -C "$dir" init -b main >/dev/null 2>&1 || {
		git -C "$dir" init >/dev/null 2>&1
		git -C "$dir" checkout -b main >/dev/null 2>&1
	}
	git -C "$dir" config user.email "test@example.com"
	git -C "$dir" config user.name "Test User"
	git -C "$dir" add -A
	git -C "$dir" commit -m "initial commit" >/dev/null
	git -C "$dir" remote add origin "$remote_dir"
	git -C "$dir" push -u origin main >/dev/null 2>&1
	printf '%s\n' "$remote_dir"
}

make_stub_go() {
	local bin_dir="$1"
	local log_file="$2"
	local real_go
	real_go="$(command -v go || true)"
	mkdir -p "$bin_dir"
	cat > "${bin_dir}/go" <<EOF
#!/usr/bin/env bash
printf 'PWD=%s GOPROXY=%s GOWORK=%s ARGS=%s\n' "\$PWD" "\${GOPROXY:-}" "\${GOWORK:-}" "\$*" >> "${log_file}"
if [ "\$1" = "mod" ] && [ "\$2" = "edit" ] && [ -n "${real_go}" ]; then
	exec "${real_go}" "\$@"
fi
exit 0
EOF
	chmod +x "${bin_dir}/go"
}

make_stub_curl() {
	local bin_dir="$1"
	local log_file="$2"
	local mode="${3:-ok}" # ok | fail-once | always-fail
	mkdir -p "$bin_dir"
	cat > "${bin_dir}/curl" <<EOF
#!/usr/bin/env bash
count_file="${log_file}.count"
count=0
if [ -f "\$count_file" ]; then
	count="\$(cat "\$count_file")"
fi
count=\$((count + 1))
printf '%s\n' "\$count" > "\$count_file"
printf '%s\n' "\$*" >> "${log_file}"
case "${mode}" in
	ok) exit 0 ;;
	fail-once)
		if [ "\$count" -eq 1 ]; then
			exit 22
		fi
		exit 0
		;;
	always-fail) exit 22 ;;
esac
EOF
	chmod +x "${bin_dir}/curl"
}

# 1. Smoke check against the real repo
assert_contains "real repo check passes" "$("$RELEASE_SCRIPT" check)" "OK:"
assert_contains "real repo modules lists cmd/pgmigrate" "$("$RELEASE_SCRIPT" modules)" "cmd/pgmigrate"
assert_contains "real repo modules lists example" "$("$RELEASE_SCRIPT" modules)" "example"

# 2. modules & tags discovery
fx="$(create_fixture discovery)"
expected_mods=".
cmd/pgmigrate
example"
assert_eq "modules discovers root and submodules (excluding cmd/helper)" "$expected_mods" "$("${fx}/scripts/release.sh" modules)"

expected_tags="v0.4.0
cmd/pgmigrate/v0.4.0
example/v0.4.0"
assert_eq "tags defaults to VERSION" "$expected_tags" "$("${fx}/scripts/release.sh" tags)"
assert_contains "tags accepts explicit version" "$("${fx}/scripts/release.sh" tags v1.2.3-rc.1)" "cmd/pgmigrate/v1.2.3-rc.1"
assert_fails "tags rejects invalid version" "invalid version" "${fx}/scripts/release.sh" tags 1.2.3
assert_fails "tags rejects multiline version" "invalid version" "${fx}/scripts/release.sh" tags $'v1.2.3\ninvalid'
assert_fails "tags rejects numeric prerelease with leading zero" "invalid version" "${fx}/scripts/release.sh" tags v1.2.3-01

# 3. check happy path (aligned & phase-1 pending)
assert_contains "fixture check passes when aligned" "$("${fx}/scripts/release.sh" check)" "OK: v0.4.0"

fx_phase1="$(create_fixture phase1-ok)"
printf 'v0.5.0\n' > "${fx_phase1}/VERSION"
sed -i.bak 's|latest%20version/v0.4.0/|latest%20version/v0.5.0/|' "${fx_phase1}/README.md" && rm -f "${fx_phase1}/README.md.bak"
assert_contains "check allows submodules on older published version during phase 1" "$("${fx_phase1}/scripts/release.sh" check)" "submodules pending root release"

# 4. check failure cases
fx_bad="$(create_fixture bad-version)"
printf 'not-semver\n' > "${fx_bad}/VERSION"
assert_fails "check rejects invalid VERSION" "not valid semver" "${fx_bad}/scripts/release.sh" check

fx_replace="$(create_fixture has-replace)"
cat >> "${fx_replace}/cmd/pgmigrate/go.mod" <<'EOF'

replace github.com/example/pgmigrate => ../..
EOF
assert_fails "check rejects replace directive in submodule go.mod" "must not contain replace directives" "${fx_replace}/scripts/release.sh" check

fx_newer="$(create_fixture submod-newer)"
cat > "${fx_newer}/example/go.mod" <<'EOF'
module github.com/example/pgmigrate/example

go 1.25.8

require github.com/example/pgmigrate v0.5.0
EOF
assert_fails "check rejects submodule requiring version newer than VERSION" "newer than VERSION" "${fx_newer}/scripts/release.sh" check

fx_indirect="$(create_fixture indirect-req)"
cat > "${fx_indirect}/example/go.mod" <<'EOF'
module github.com/example/pgmigrate/example

go 1.25.8

require github.com/example/pgmigrate v0.4.0 // indirect
EOF
assert_fails "check rejects indirect root require" "must not be marked indirect" "${fx_indirect}/scripts/release.sh" check

fx_go_old="$(create_fixture submod-go-older)"
cat > "${fx_go_old}/example/go.mod" <<'EOF'
module github.com/example/pgmigrate/example

go 1.23.0

require github.com/example/pgmigrate v0.4.0
EOF
assert_fails "check rejects submodule go version older than root" "older than root go.mod" "${fx_go_old}/scripts/release.sh" check

fx_work_go="$(create_fixture work-go-older)"
cat > "${fx_work_go}/go.work" <<'EOF'
go 1.24.0

use (
	.
	./cmd/pgmigrate
	./example
)
EOF
assert_fails "check rejects go.work go version older than submodule" "older than module go version" "${fx_work_go}/scripts/release.sh" check

fx_work_miss="$(create_fixture work-missing)"
cat > "${fx_work_miss}/go.work" <<'EOF'
go 1.25.8

use (
	.
	./cmd/pgmigrate
)
EOF
assert_fails "check rejects missing submodule in go.work" "missing discovered submodule './example'" "${fx_work_miss}/scripts/release.sh" check

fx_work_stale="$(create_fixture work-stale)"
cat > "${fx_work_stale}/go.work" <<'EOF'
go 1.25.8

use (
	.
	./cmd/pgmigrate
	./example
	./does/not/exist
)
EOF
assert_fails "check rejects stale entry in go.work" "does/not/exist/go.mod does not exist" "${fx_work_stale}/scripts/release.sh" check

fx_badge="$(create_fixture bad-badge)"
printf '# pgmigrate\n![Latest Version](https://badgers.space/badge/latest%%20version/v0.3.0/blueviolet)\n' > "${fx_badge}/README.md"
assert_fails "check rejects mismatched README badge" "latest version badge is 'v0.3.0'" "${fx_badge}/scripts/release.sh" check

# Optional CHANGELOG.md checks
fx_cl="$(create_fixture changelog-inline)"
printf '# Changelog\n\nSee ## [v0.4.0] for notes.\n' > "${fx_cl}/CHANGELOG.md"
assert_fails "check rejects inline non-heading changelog mention when CHANGELOG.md exists" "CHANGELOG.md does not contain" "${fx_cl}/scripts/release.sh" check

# 5. tidy uses each module's own go directive and re-tidies all modules after go work sync
fx_tidy="$(create_fixture tidy-test)"
touch "${fx_tidy}/go.work.sum"
tidy_log="${TMP_BASE}/tidy.log"
make_stub_go "${TMP_BASE}/bin-tidy" "$tidy_log"
PATH="${TMP_BASE}/bin-tidy:${PATH}" "${fx_tidy}/scripts/release.sh" tidy >/dev/null
tidy_calls="$(cat "$tidy_log")"
assert_contains "tidy runs root go mod tidy with root go 1.24.0" "$tidy_calls" "PWD=${fx_tidy} GOPROXY= GOWORK= ARGS=mod tidy -go=1.24.0 -compat=1.24.0"
assert_contains "tidy runs cmd/pgmigrate go mod tidy with 1.25.8" "$tidy_calls" "PWD=${fx_tidy}/cmd/pgmigrate GOPROXY= GOWORK= ARGS=mod tidy -go=1.25.8 -compat=1.25.8"
assert_contains "tidy runs example go mod tidy with 1.25.8" "$tidy_calls" "PWD=${fx_tidy}/example GOPROXY= GOWORK= ARGS=mod tidy -go=1.25.8 -compat=1.25.8"
assert_not_contains "tidy skips cmd/helper" "$tidy_calls" "cmd/helper"
assert_contains "tidy runs go work sync" "$tidy_calls" "ARGS=work sync"
tidy_after_sync="$(awk 'seen { print } /ARGS=work sync/ { seen = 1 }' "$tidy_log")"
assert_contains "tidy re-tidies root after go work sync" "$tidy_after_sync" "PWD=${fx_tidy} GOPROXY= GOWORK= ARGS=mod tidy -go=1.24.0 -compat=1.24.0"
assert_contains "tidy re-tidies cmd/pgmigrate after go work sync" "$tidy_after_sync" "PWD=${fx_tidy}/cmd/pgmigrate GOPROXY= GOWORK= ARGS=mod tidy -go=1.25.8 -compat=1.25.8"
assert_contains "tidy re-tidies example after go work sync" "$tidy_after_sync" "PWD=${fx_tidy}/example GOPROXY= GOWORK= ARGS=mod tidy -go=1.25.8 -compat=1.25.8"
if [ ! -e "${fx_tidy}/go.work.sum" ]; then
	pass "tidy removes go.work.sum"
else
	fail "tidy removes go.work.sum" "go.work.sum still exists"
fi

# 6. Phase 1 prepare (updates VERSION, README, optional CHANGELOG; preserves permissions & submodules)
fx_prep="$(create_fixture prepare-test)"
printf '# Changelog\n\n## [v0.4.0] - 2025-10-20\nInitial.\n' > "${fx_prep}/CHANGELOG.md"
chmod 0644 "${fx_prep}/CHANGELOG.md"
init_git_with_remote "$fx_prep" >/dev/null

assert_fails "prepare rejects same version" "same as current VERSION" "${fx_prep}/scripts/release.sh" prepare --no-tidy v0.4.0
git -C "$fx_prep" tag cmd/pgmigrate/v0.5.0
assert_fails "prepare rejects existing submodule tag" "already exists locally" "${fx_prep}/scripts/release.sh" prepare --no-tidy v0.5.0
git -C "$fx_prep" tag -d cmd/pgmigrate/v0.5.0 >/dev/null

"${fx_prep}/scripts/release.sh" prepare --no-tidy v0.5.0 >/dev/null
assert_eq "prepare updates VERSION" "v0.5.0" "$(cat "${fx_prep}/VERSION")"
readme_after="$(cat "${fx_prep}/README.md")"
assert_contains "prepare updates README badge" "$readme_after" "latest%20version/v0.5.0/"
assert_contains "prepare preserves historical README text" "$readme_after" "Historical note: v0.4.0"
assert_contains "prepare leaves cmd/pgmigrate/go.mod at previous root version" "$(cat "${fx_prep}/cmd/pgmigrate/go.mod")" "github.com/example/pgmigrate v0.4.0"
assert_contains "prepare leaves example/go.mod at previous root version" "$(cat "${fx_prep}/example/go.mod")" "github.com/example/pgmigrate v0.4.0"
changelog_after="$(cat "${fx_prep}/CHANGELOG.md")"
assert_contains "prepare inserts CHANGELOG stub" "$changelog_after" "## [v0.5.0]"
assert_contains "prepare inserts CHANGELOG TODO marker" "$changelog_after" "<!-- TODO:"
changelog_perm="$(stat -f '%Lp' "${fx_prep}/CHANGELOG.md" 2>/dev/null || stat -c '%a' "${fx_prep}/CHANGELOG.md")"
assert_eq "prepare preserves CHANGELOG.md permissions (0644)" "644" "$changelog_perm"
assert_contains "prepare leaves check passing" "$("${fx_prep}/scripts/release.sh" check)" "OK: v0.5.0"
git -C "$fx_prep" add -A && git -C "$fx_prep" commit -m "prepare v0.5.0" >/dev/null && git -C "$fx_prep" push origin main >/dev/null 2>&1
assert_fails "check --publish-root rejects unfilled CHANGELOG TODO" "unfilled '<!-- TODO:'" "${fx_prep}/scripts/release.sh" check --publish-root

# 7. goproxy ordering, scopes, timeout, and retry
fx_gp="$(create_fixture goproxy-test)"
gp_dry_out="$("${fx_gp}/scripts/release.sh" goproxy --dry-run v0.4.0)"
assert_contains "goproxy --dry-run prints root .info URL with --max-time" "$gp_dry_out" "DRY RUN: curl -fsSL --max-time 30 https://proxy.golang.org/github.com/example/pgmigrate/@v/v0.4.0.info"
assert_contains "goproxy --dry-run prints root .mod URL with --max-time" "$gp_dry_out" "DRY RUN: curl -fsSL --max-time 30 https://proxy.golang.org/github.com/example/pgmigrate/@v/v0.4.0.mod"
assert_contains "goproxy --dry-run prints root .zip URL with --max-time" "$gp_dry_out" "DRY RUN: curl -fsSL --max-time 30 https://proxy.golang.org/github.com/example/pgmigrate/@v/v0.4.0.zip"
assert_contains "goproxy --dry-run prints cmd/pgmigrate URL" "$gp_dry_out" "https://proxy.golang.org/github.com/example/pgmigrate/cmd/pgmigrate/@v/v0.4.0.info"
assert_contains "goproxy --dry-run prints example URL" "$gp_dry_out" "https://proxy.golang.org/github.com/example/pgmigrate/example/@v/v0.4.0.zip"

gp_root_only="$("${fx_gp}/scripts/release.sh" goproxy --root-only --dry-run v0.4.0)"
assert_contains "goproxy --root-only includes root" "$gp_root_only" "github.com/example/pgmigrate/@v/v0.4.0.info"
assert_not_contains "goproxy --root-only excludes submodules" "$gp_root_only" "cmd/pgmigrate"

gp_sub_only="$("${fx_gp}/scripts/release.sh" goproxy --submodules-only --dry-run v0.4.0)"
assert_not_contains "goproxy --submodules-only excludes root" "$gp_sub_only" "github.com/example/pgmigrate/@v/v0.4.0.info"
assert_contains "goproxy --submodules-only includes cmd/pgmigrate" "$gp_sub_only" "cmd/pgmigrate/@v/v0.4.0.info"
assert_contains "goproxy --submodules-only includes example" "$gp_sub_only" "example/@v/v0.4.0.zip"

gp_log="${TMP_BASE}/goproxy.log"
make_stub_curl "${TMP_BASE}/bin-gp" "$gp_log" ok
PATH="${TMP_BASE}/bin-gp:${PATH}" "${fx_gp}/scripts/release.sh" goproxy --retries 2 --delay 0 v0.4.0 >/dev/null
gp_order="$(awk '{ print $NF }' "$gp_log")"
expected_gp_order="https://proxy.golang.org/github.com/example/pgmigrate/@v/v0.4.0.info
https://proxy.golang.org/github.com/example/pgmigrate/@v/v0.4.0.mod
https://proxy.golang.org/github.com/example/pgmigrate/@v/v0.4.0.zip
https://proxy.golang.org/github.com/example/pgmigrate/cmd/pgmigrate/@v/v0.4.0.info
https://proxy.golang.org/github.com/example/pgmigrate/cmd/pgmigrate/@v/v0.4.0.mod
https://proxy.golang.org/github.com/example/pgmigrate/cmd/pgmigrate/@v/v0.4.0.zip
https://proxy.golang.org/github.com/example/pgmigrate/example/@v/v0.4.0.info
https://proxy.golang.org/github.com/example/pgmigrate/example/@v/v0.4.0.mod
https://proxy.golang.org/github.com/example/pgmigrate/example/@v/v0.4.0.zip"
assert_eq "goproxy warms root first then submodules (.info, .mod, .zip)" "$expected_gp_order" "$gp_order"
assert_contains "goproxy passes --max-time to curl" "$(cat "$gp_log")" "--max-time 30"

gp_env_log="${TMP_BASE}/goproxy-env.log"
make_stub_curl "${TMP_BASE}/bin-gp-env" "$gp_env_log" ok
GOPROXY_BASE_URL="https://example.proxy/" GOPROXY_RETRIES=2 GOPROXY_RETRY_DELAY=0 GOPROXY_TIMEOUT=15 PATH="${TMP_BASE}/bin-gp-env:${PATH}" "${fx_gp}/scripts/release.sh" goproxy v0.4.0 >/dev/null
assert_contains "goproxy respects GOPROXY_BASE_URL" "$(cat "$gp_env_log")" "https://example.proxy/github.com/example/pgmigrate/@v/v0.4.0.info"
assert_contains "goproxy respects GOPROXY_TIMEOUT" "$(cat "$gp_env_log")" "--max-time 15"

gp_retry_log="${TMP_BASE}/goproxy-retry.log"
make_stub_curl "${TMP_BASE}/bin-gp-retry" "$gp_retry_log" fail-once
PATH="${TMP_BASE}/bin-gp-retry:${PATH}" "${fx_gp}/scripts/release.sh" goproxy --retries 2 --delay 0 v0.4.0 >/dev/null
assert_eq "goproxy retries after transient failure" "10" "$(awk 'END { print NR }' "$gp_retry_log")"

gp_fail_log="${TMP_BASE}/goproxy-fail.log"
make_stub_curl "${TMP_BASE}/bin-gp-fail" "$gp_fail_log" always-fail
assert_fails "goproxy fails after exhausting retries" "after 2 attempt" env PATH="${TMP_BASE}/bin-gp-fail:${PATH}" "${fx_gp}/scripts/release.sh" goproxy --retries 2 --delay 0 v0.4.0
assert_fails "goproxy rejects invalid retries" "positive integer" "${fx_gp}/scripts/release.sh" goproxy --retries 0
assert_fails "goproxy rejects invalid timeout" "positive integer" "${fx_gp}/scripts/release.sh" goproxy --timeout 0

# 8. Two-phase publish guards & end-to-end bare-remote workflow
fx="$(create_fixture two-phase-e2e)"
remote_dir="$(init_git_with_remote "$fx")"

# Start Phase 1: prepare v0.5.0
"${fx}/scripts/release.sh" prepare --no-tidy v0.5.0 >/dev/null
assert_fails "publish-root rejects dirty tree" "working tree is not clean" "${fx}/scripts/release.sh" publish-root --skip-goproxy

git -C "$fx" add -A
git -C "$fx" commit -m "release: v0.5.0" >/dev/null
assert_fails "publish-root rejects unpushed HEAD" "does not match origin/main" "${fx}/scripts/release.sh" publish-root --skip-goproxy
git -C "$fx" push origin main >/dev/null 2>&1

# Wrong branch rejected
git -C "$fx" checkout -b feature >/dev/null 2>&1
assert_fails "publish-root rejects non-main branch" "must publish from branch 'main'" "${fx}/scripts/release.sh" publish-root --skip-goproxy
git -C "$fx" checkout main >/dev/null 2>&1

# Phase 2 blocked before Phase 1 root tag exists
assert_fails "prepare-submodules blocked before root tag exists on remote" "root tag 'v0.5.0' does not exist" "${fx}/scripts/release.sh" prepare-submodules --no-tidy
assert_fails "publish-submodules blocked before root tag exists" "root tag 'v0.5.0' does not exist" "${fx}/scripts/release.sh" publish-submodules --skip-goproxy

# Regression: ls-remote --tags failures guarded cleanly
real_git="$(command -v git)"
fail_tags_bin="${TMP_BASE}/bin-git-fail-tags"
mkdir -p "$fail_tags_bin"
cat > "${fail_tags_bin}/git" <<EOF
#!/usr/bin/env bash
case " \$* " in
	*" ls-remote --tags "*) exit 128 ;;
esac
exec "${real_git}" "\$@"
EOF
chmod +x "${fail_tags_bin}/git"
if ls_remote_out="$(PATH="${fail_tags_bin}:${PATH}" "${fx}/scripts/release.sh" check --publish-root 2>&1)"; then
	fail "check --publish-root fails when ls-remote --tags fails" "expected non-zero exit"
else
	assert_contains "check --publish-root records ls-remote --tags failure via check_fail" "$ls_remote_out" "FAIL: failed to query remote 'origin' for tags"
	assert_contains "check --publish-root completes consistency check summary" "$ls_remote_out" "1 consistency check(s) failed"
fi
assert_fails "prepare reports ls-remote --tags failure cleanly" "failed to query remote 'origin' for tags" env PATH="${fail_tags_bin}:${PATH}" "${fx}/scripts/release.sh" prepare --no-tidy v0.6.0
assert_eq "prepare did not mutate VERSION on ls-remote --tags failure" "v0.5.0" "$(cat "${fx}/VERSION")"

# Regression: publish-root validates GOPROXY env vars and curl availability BEFORE creating any tags
assert_fails "publish-root rejects invalid GOPROXY_RETRIES before tagging" "positive integer" env GOPROXY_RETRIES=0 "${fx}/scripts/release.sh" publish-root
assert_eq "publish-root with invalid GOPROXY_RETRIES creates no local tags" "" "$(git -C "$fx" tag -l)"
assert_fails "publish-root rejects invalid GOPROXY_RETRY_DELAY before tagging" "non-negative integer" env GOPROXY_RETRY_DELAY=nope "${fx}/scripts/release.sh" publish-root
assert_fails "publish-root rejects invalid GOPROXY_TIMEOUT before tagging" "positive integer" env GOPROXY_TIMEOUT=0 "${fx}/scripts/release.sh" publish-root

no_curl_bin="${TMP_BASE}/bin-nocurl"
mkdir -p "$no_curl_bin"
for tool in bash git awk grep sort dirname cat rm mktemp date sleep; do
	tool_path="$(command -v "$tool" || true)"
	if [ -n "$tool_path" ]; then
		ln -s "$tool_path" "${no_curl_bin}/${tool}"
	fi
done
assert_fails "publish-root rejects missing curl before tagging" "curl command not found" env PATH="$no_curl_bin" "${fx}/scripts/release.sh" publish-root
assert_eq "publish-root with missing curl creates no local tags" "" "$(git -C "$fx" tag -l)"
dry_nocurl_out="$(PATH="$no_curl_bin" "${fx}/scripts/release.sh" publish-root --dry-run)"
assert_contains "publish-root --dry-run does not require curl" "$dry_nocurl_out" "DRY RUN: would create annotated tag(s)"

# Publish Phase 1 (root tag v0.5.0)
pub_root_log="${TMP_BASE}/publish-root-curl.log"
make_stub_curl "${TMP_BASE}/bin-pub-root" "$pub_root_log" ok
PATH="${TMP_BASE}/bin-pub-root:${PATH}" "${fx}/scripts/release.sh" publish-root >/dev/null

root_sha="$(git -C "$fx" rev-parse HEAD)"
assert_eq "remote root tag v0.5.0 is annotated" "tag" "$(git --git-dir="$remote_dir" cat-file -t "refs/tags/v0.5.0")"
assert_eq "remote root tag v0.5.0 points to Phase 1 HEAD" "$root_sha" "$(git --git-dir="$remote_dir" rev-parse "refs/tags/v0.5.0^{commit}")"
expected_root_urls="https://proxy.golang.org/github.com/example/pgmigrate/@v/v0.5.0.info
https://proxy.golang.org/github.com/example/pgmigrate/@v/v0.5.0.mod
https://proxy.golang.org/github.com/example/pgmigrate/@v/v0.5.0.zip"
assert_eq "publish-root warms only root module (.info, .mod, .zip)" "$expected_root_urls" "$(awk '{ print $NF }' "$pub_root_log")"

# publish-submodules still blocked until submodules are bumped to v0.5.0
assert_fails "publish-submodules rejects submodules still on v0.4.0" "expected v0.5.0 (run prepare-submodules first)" "${fx}/scripts/release.sh" publish-submodules --skip-goproxy

# Phase 2: prepare-submodules (with stub go that delegates `go mod edit`)
sub_tidy_log="${TMP_BASE}/sub-tidy.log"
make_stub_go "${TMP_BASE}/bin-sub-go" "$sub_tidy_log"
PATH="${TMP_BASE}/bin-sub-go:${PATH}" "${fx}/scripts/release.sh" prepare-submodules >/dev/null
assert_contains "prepare-submodules updates cmd/pgmigrate/go.mod" "$(cat "${fx}/cmd/pgmigrate/go.mod")" "github.com/example/pgmigrate v0.5.0"
assert_contains "prepare-submodules updates example/go.mod" "$(cat "${fx}/example/go.mod")" "github.com/example/pgmigrate v0.5.0"
assert_contains "prepare-submodules runs tidy" "$(cat "$sub_tidy_log")" "ARGS=work sync"

git -C "$fx" add -A
git -C "$fx" commit -m "release(submodules): v0.5.0" >/dev/null
git -C "$fx" push origin main >/dev/null 2>&1

# Publish Phase 2 (submodule tags)
pub_sub_log="${TMP_BASE}/publish-sub-curl.log"
make_stub_curl "${TMP_BASE}/bin-pub-sub" "$pub_sub_log" ok
PATH="${TMP_BASE}/bin-pub-sub:${PATH}" "${fx}/scripts/release.sh" publish-submodules >/dev/null

sub_sha="$(git -C "$fx" rev-parse HEAD)"
for tag in cmd/pgmigrate/v0.5.0 example/v0.5.0; do
	assert_eq "remote tag ${tag} is annotated" "tag" "$(git --git-dir="$remote_dir" cat-file -t "refs/tags/${tag}")"
	assert_eq "remote tag ${tag} points to Phase 2 HEAD" "$sub_sha" "$(git --git-dir="$remote_dir" rev-parse "refs/tags/${tag}^{commit}")"
done
expected_sub_urls="https://proxy.golang.org/github.com/example/pgmigrate/cmd/pgmigrate/@v/v0.5.0.info
https://proxy.golang.org/github.com/example/pgmigrate/cmd/pgmigrate/@v/v0.5.0.mod
https://proxy.golang.org/github.com/example/pgmigrate/cmd/pgmigrate/@v/v0.5.0.zip
https://proxy.golang.org/github.com/example/pgmigrate/example/@v/v0.5.0.info
https://proxy.golang.org/github.com/example/pgmigrate/example/@v/v0.5.0.mod
https://proxy.golang.org/github.com/example/pgmigrate/example/@v/v0.5.0.zip"
assert_eq "publish-submodules warms submodule URLs (.info, .mod, .zip)" "$expected_sub_urls" "$(awk '{ print $NF }' "$pub_sub_log")"

# Publish with --skip-goproxy does not invoke curl
fx_skip="$(create_fixture publish-skip)"
remote_skip="$(init_git_with_remote "$fx_skip")"
skip_log="${TMP_BASE}/publish-skip-curl.log"
make_stub_curl "${TMP_BASE}/bin-skip" "$skip_log" ok
PATH="${TMP_BASE}/bin-skip:${PATH}" "${fx_skip}/scripts/release.sh" publish-root --skip-goproxy >/dev/null
assert_eq "publish-root --skip-goproxy pushes root tag" "v0.4.0" "$(git --git-dir="$remote_skip" tag -l)"
if [ ! -e "$skip_log" ]; then
	pass "publish-root --skip-goproxy does not invoke curl"
else
	fail "publish-root --skip-goproxy does not invoke curl" "curl was called: $(cat "$skip_log")"
fi

printf '\nResults: %d passed, %d failed\n' "$PASS_COUNT" "$FAIL_COUNT"
if [ "$FAIL_COUNT" -ne 0 ]; then
	exit 1
fi

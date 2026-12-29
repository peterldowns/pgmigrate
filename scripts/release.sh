#!/usr/bin/env bash
# Release automation for github.com/peterldowns/pgmigrate.
#
# Repository layout:
# - Root library module (`.`) tagged and published as `vX.Y.Z`.
# - Submodules (`cmd/pgmigrate`, `example`) isolate CLI/example dependencies
#   from library consumers and use `replace` directives pointing at the root
#   module so everything builds and tests locally without `go.work`.
# - Pushing a `vX.Y.Z` tag triggers GoReleaser (`.github/workflows/release.yaml`)
#   and Docker builds (`.github/workflows/docker.yaml`).
#
# Compatible with macOS stock Bash 3.2+.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
VERSION_FILE="${REPO_ROOT}/VERSION"
README_FILE="${REPO_ROOT}/README.md"
CHANGELOG_FILE="${REPO_ROOT}/CHANGELOG.md"

RELEASE_BRANCH="${RELEASE_BRANCH:-main}"
GOPROXY_URL="${GOPROXY_URL:-https://proxy.golang.org}"
GOPROXY_ATTEMPTS="${GOPROXY_ATTEMPTS:-12}"
GOPROXY_DELAY="${GOPROXY_DELAY:-5}"
GOPROXY_CURL_TIMEOUT="${GOPROXY_CURL_TIMEOUT:-30}"

usage() {
	cat <<'EOF'
Usage: scripts/release.sh <command> [args]

Commands:
  modules                            List all discovered Go module directories
  tags [VERSION]                     List release tag for VERSION (default: VERSION file)
  check [--publish]                  Validate VERSION, go.mod files, README badge, CHANGELOG
  tidy                               Tidy root and all submodule go.mod/go.sum files
  prepare <VERSION>                  Bump VERSION/README/CHANGELOG stub, tidy, and check
  publish [--dry-run] [--skip-goproxy]
                                     Create and push vX.Y.Z tag, then warm proxy.golang.org
  goproxy [VERSION]                  Warm proxy.golang.org for the root module at VERSION
  help                               Show this help message

Environment overrides:
  RELEASE_BRANCH        Expected git branch for publish (default: main)
  GOPROXY_URL           Go proxy base URL (default: https://proxy.golang.org)
  GOPROXY_ATTEMPTS      Retry attempts per proxy URL (default: 12)
  GOPROXY_DELAY         Seconds between proxy retries (default: 5)
  GOPROXY_CURL_TIMEOUT  Max seconds per curl request (default: 30)
EOF
}

die() {
	printf 'error: %s\n' "$*" >&2
	exit 1
}

info() {
	printf '%s\n' "$*"
}

is_positive_int() {
	local val="$1"
	[[ "$val" =~ ^[1-9][0-9]*$ ]]
}

is_non_negative_int() {
	local val="$1"
	[[ "$val" =~ ^[0-9]+$ ]]
}

validate_goproxy_env() {
	if ! command -v curl >/dev/null 2>&1; then
		die "curl is required for Go proxy warming (pass --skip-goproxy to skip)"
	fi
	if ! is_positive_int "$GOPROXY_ATTEMPTS"; then
		die "GOPROXY_ATTEMPTS must be a positive integer (got '${GOPROXY_ATTEMPTS}')"
	fi
	if ! is_non_negative_int "$GOPROXY_DELAY"; then
		die "GOPROXY_DELAY must be a non-negative integer (got '${GOPROXY_DELAY}')"
	fi
	if ! is_positive_int "$GOPROXY_CURL_TIMEOUT"; then
		die "GOPROXY_CURL_TIMEOUT must be a positive integer (got '${GOPROXY_CURL_TIMEOUT}')"
	fi
}

# Validate strict semver with leading 'v' (e.g. v0.5.0, v1.2.3-rc.1).
is_valid_semver() {
	local ver="$1"
	if [[ "$ver" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$ ]]; then
		return 0
	fi
	return 1
}

# Compare two dotted Go toolchain versions (e.g. 1.24.0 vs 1.25.8).
# Echoes -1 if a < b, 0 if a == b, 1 if a > b.
compare_go_versions() {
	local a="$1"
	local b="$2"
	local a1 a2 a3 b1 b2 b3
	IFS='.' read -r a1 a2 a3 <<EOF
${a}
EOF
	IFS='.' read -r b1 b2 b3 <<EOF
${b}
EOF
	a1="${a1:-0}"
	a2="${a2:-0}"
	a3="${a3:-0}"
	b1="${b1:-0}"
	b2="${b2:-0}"
	b3="${b3:-0}"

	if (( 10#$a1 != 10#$b1 )); then
		if (( 10#$a1 < 10#$b1 )); then printf '%s\n' "-1"; else printf '%s\n' "1"; fi
		return
	fi
	if (( 10#$a2 != 10#$b2 )); then
		if (( 10#$a2 < 10#$b2 )); then printf '%s\n' "-1"; else printf '%s\n' "1"; fi
		return
	fi
	if (( 10#$a3 != 10#$b3 )); then
		if (( 10#$a3 < 10#$b3 )); then printf '%s\n' "-1"; else printf '%s\n' "1"; fi
		return
	fi
	printf '%s\n' "0"
}

read_version() {
	if [ ! -f "$VERSION_FILE" ]; then
		die "VERSION file not found at ${VERSION_FILE}"
	fi
	local ver
	ver="$(tr -d '[:space:]' < "$VERSION_FILE")"
	if [ -z "$ver" ]; then
		die "VERSION file is empty"
	fi
	printf '%s\n' "$ver"
}

# Read the `module <path>` directive from a go.mod file.
read_gomod_module() {
	local gomod="$1"
	awk '
		/^[[:space:]]*module[[:space:]]+/ {
			sub(/^[[:space:]]*module[[:space:]]+/, "")
			sub(/[[:space:]]*(\/\/.*)?$/, "")
			gsub(/^"|"$/, "")
			print
			exit
		}
	' "$gomod"
}

# Read the `go <version>` directive from a go.mod file.
read_gomod_go_version() {
	local gomod="$1"
	awk '
		/^[[:space:]]*go[[:space:]]+/ {
			sub(/^[[:space:]]*go[[:space:]]+/, "")
			sub(/[[:space:]]*(\/\/.*)?$/, "")
			print
			exit
		}
	' "$gomod"
}

# Check whether a go.mod directly requires a given module path (not `// indirect`).
# Prints the version if found, empty otherwise.
read_gomod_direct_require() {
	local gomod="$1"
	local target="$2"
	awk -v target="$target" '
		/^[[:space:]]*require[[:space:]]*\(/ { in_req = 1; next }
		in_req && /^[[:space:]]*\)/ { in_req = 0; next }
		in_req {
			if ($0 ~ /\/\/[[:space:]]*indirect/) next
			line = $0
			sub(/\/\/.*$/, "", line)
			n = split(line, f)
			if (n >= 2 && f[1] == target) {
				print f[2]
				exit
			}
		}
		/^[[:space:]]*require[[:space:]]+[^()]/ {
			if ($0 ~ /\/\/[[:space:]]*indirect/) next
			line = $0
			sub(/^[[:space:]]*require[[:space:]]+/, "", line)
			sub(/\/\/.*$/, "", line)
			n = split(line, f)
			if (n >= 2 && f[1] == target) {
				print f[2]
				exit
			}
		}
	' "$gomod"
}

# List all replace directives in a go.mod as `<old_module> => <new_target>` lines.
list_gomod_replaces() {
	local gomod="$1"
	awk '
		/^[[:space:]]*replace[[:space:]]*\(/ { in_rep = 1; next }
		in_rep && /^[[:space:]]*\)/ { in_rep = 0; next }
		in_rep {
			line = $0
			sub(/\/\/.*$/, "", line)
			if (line ~ /=>/) {
				split(line, parts, /=>/)
				n1 = split(parts[1], lhs)
				n2 = split(parts[2], rhs)
				if (n1 >= 1 && n2 >= 1) {
					print lhs[1] " => " rhs[1]
				}
			}
		}
		/^[[:space:]]*replace[[:space:]]+[^()]/ {
			line = $0
			sub(/^[[:space:]]*replace[[:space:]]+/, "", line)
			sub(/\/\/.*$/, "", line)
			if (line ~ /=>/) {
				split(line, parts, /=>/)
				n1 = split(parts[1], lhs)
				n2 = split(parts[2], rhs)
				if (n1 >= 1 && n2 >= 1) {
					print lhs[1] " => " rhs[1]
				}
			}
		}
	' "$gomod"
}

# Compute relative path from a submodule directory back to REPO_ROOT.
relative_path_to_root() {
	local dir="$1"
	local rel=".."
	local rest="$dir"
	while [[ "$rest" == */* ]]; do
		rel="${rel}/.."
		rest="${rest#*/}"
	done
	printf '%s\n' "$rel"
}

# Discover submodule directories relative to REPO_ROOT (sorted, one per line).
discover_submodules() {
	local gomod rel
	local found=()
	for gomod in "${REPO_ROOT}"/cmd/*/go.mod "${REPO_ROOT}"/example/go.mod; do
		[ -f "$gomod" ] || continue
		rel="${gomod#"${REPO_ROOT}/"}"
		rel="${rel%/go.mod}"
		found+=("$rel")
	done
	if [ "${#found[@]}" -gt 0 ]; then
		printf '%s\n' "${found[@]}" | LC_ALL=C sort
	fi
}

# List all module directories (`.` first, then sorted submodules).
list_modules() {
	printf '%s\n' "."
	discover_submodules
}

# Read latest version from README.md badgers.space badge.
read_readme_badge_version() {
	if [ ! -f "$README_FILE" ]; then
		return 0
	fi
	awk '
		match($0, /https:\/\/badgers\.space\/badge\/latest%20version\/[^\/]+\//) {
			s = substr($0, RSTART, RLENGTH)
			sub(/^https:\/\/badgers\.space\/badge\/latest%20version\//, "", s)
			sub(/\/$/, "", s)
			print s
			exit
		}
	' "$README_FILE"
}

# Update latest version badge in README.md.
update_readme_badge() {
	local new_version="$1"
	if [ ! -f "$README_FILE" ]; then
		die "README.md not found at ${README_FILE}"
	fi
	local current
	current="$(read_readme_badge_version)"
	if [ -z "$current" ]; then
		die "could not find latest version badge in ${README_FILE}"
	fi
	if [ "$current" = "$new_version" ]; then
		return 0
	fi
	local tmp
	tmp="$(mktemp "${README_FILE}.XXXXXX")"
	awk -v old="$current" -v new="$new_version" '
		{
			target = "https://badgers.space/badge/latest%20version/" old "/"
			replacement = "https://badgers.space/badge/latest%20version/" new "/"
			idx = index($0, target)
			if (idx > 0) {
				$0 = substr($0, 1, idx - 1) replacement substr($0, idx + length(target))
			}
			print
		}
	' "$README_FILE" > "$tmp"
	mv "$tmp" "$README_FILE"
}

# Check CHANGELOG.md if present: heading exists and has no TODO placeholders.
check_changelog() {
	local version="$1"
	if [ ! -f "$CHANGELOG_FILE" ]; then
		return 0
	fi
	local has_heading
	has_heading="$(awk -v ver="$version" '
		$0 ~ ("^##[[:space:]]+" ver "([[:space:]]|$)") { found = 1; exit }
		END { print found + 0 }
	' "$CHANGELOG_FILE")"
	if [ "$has_heading" -ne 1 ]; then
		printf 'CHANGELOG.md: missing heading "## %s"\n' "$version"
		return 1
	fi
	local has_todo
	has_todo="$(awk -v ver="$version" '
		$0 ~ ("^##[[:space:]]+" ver "([[:space:]]|$)") { in_sec = 1; next }
		in_sec && /^##[[:space:]]/ { in_sec = 0 }
		in_sec && /TODO/ { found = 1; exit }
		END { print found + 0 }
	' "$CHANGELOG_FILE")"
	if [ "$has_todo" -eq 1 ]; then
		printf 'CHANGELOG.md: section "## %s" still contains TODO\n' "$version"
		return 1
	fi
	return 0
}

# Insert a CHANGELOG.md stub for `version` if CHANGELOG.md exists and lacks it.
insert_changelog_stub() {
	local version="$1"
	if [ ! -f "$CHANGELOG_FILE" ]; then
		return 0
	fi
	local has_heading
	has_heading="$(awk -v ver="$version" '
		$0 ~ ("^##[[:space:]]+" ver "([[:space:]]|$)") { found = 1; exit }
		END { print found + 0 }
	' "$CHANGELOG_FILE")"
	if [ "$has_heading" -eq 1 ]; then
		return 0
	fi

	local prev_tag commits
	prev_tag="$(git -C "$REPO_ROOT" describe --tags --abbrev=0 --match 'v[0-9]*' --exclude '*+commit.*' 2>/dev/null || true)"
	if [ -n "$prev_tag" ]; then
		commits="$(git -C "$REPO_ROOT" log --no-merges --pretty=format:'- %s (%h)' "${prev_tag}..HEAD" 2>/dev/null || true)"
	else
		commits="$(git -C "$REPO_ROOT" log --no-merges --pretty=format:'- %s (%h)' -n 20 HEAD 2>/dev/null || true)"
	fi
	if [ -z "$commits" ]; then
		commits="- TODO: summarize changes"
	fi

	local today
	today="$(date -u +%Y-%m-%d)"
	local tmp
	tmp="$(mktemp "${CHANGELOG_FILE}.XXXXXX")"
	# Copy existing permissions onto temp file before overwriting.
	cp -p "$CHANGELOG_FILE" "$tmp"
	{
		awk '
			!inserted && /^##[[:space:]]/ {
				exit
			}
			{ print }
		' "$CHANGELOG_FILE"
		printf '## %s (%s)\n\n%s\n\n' "$version" "$today" "$commits"
		awk '
			/^##[[:space:]]/ { started = 1 }
			started { print }
		' "$CHANGELOG_FILE"
	} > "$tmp"
	mv "$tmp" "$CHANGELOG_FILE"
}

# Encode uppercase letters per Go module proxy escaping rules (A -> !a).
goproxy_escape() {
	local input="$1"
	local out="" i ch lower
	for ((i = 0; i < ${#input}; i++)); do
		ch="${input:$i:1}"
		case "$ch" in
			[A-Z])
				lower="$(printf '%s' "$ch" | tr '[:upper:]' '[:lower:]')"
				out="${out}!${lower}"
				;;
			*)
				out="${out}${ch}"
				;;
		esac
	done
	printf '%s\n' "$out"
}

fetch_goproxy_url() {
	local url="$1"
	local attempt=1
	while [ "$attempt" -le "$GOPROXY_ATTEMPTS" ]; do
		if curl -fsSL --max-time "$GOPROXY_CURL_TIMEOUT" "$url" >/dev/null 2>&1; then
			info "  ok: ${url}"
			return 0
		fi
		if [ "$attempt" -lt "$GOPROXY_ATTEMPTS" ]; then
			info "  waiting (${attempt}/${GOPROXY_ATTEMPTS}): ${url}"
			sleep "$GOPROXY_DELAY"
		fi
		attempt=$((attempt + 1))
	done
	printf 'error: failed to fetch %s after %s attempts\n' "$url" "$GOPROXY_ATTEMPTS" >&2
	return 1
}

warm_goproxy() {
	local version="$1"
	validate_goproxy_env
	local root_mod escaped_mod escaped_ver base
	root_mod="$(read_gomod_module "${REPO_ROOT}/go.mod")"
	[ -n "$root_mod" ] || die "root go.mod missing module directive"

	escaped_mod="$(goproxy_escape "$root_mod")"
	escaped_ver="$(goproxy_escape "$version")"
	base="${GOPROXY_URL%/}/${escaped_mod}/@v/${escaped_ver}"

	info "Warming Go proxy for ${root_mod}@${version}..."
	fetch_goproxy_url "${base}.info"
	fetch_goproxy_url "${base}.mod"
	fetch_goproxy_url "${base}.zip"
}

cmd_modules() {
	list_modules
}

cmd_tags() {
	local version="${1:-}"
	if [ -z "$version" ]; then
		version="$(read_version)"
	fi
	if ! is_valid_semver "$version"; then
		die "invalid version '${version}' (expected vMAJOR.MINOR.PATCH[-prerelease])"
	fi
	printf '%s\n' "$version"
}

cmd_tidy() {
	if [ $# -gt 0 ]; then
		die "tidy accepts no arguments (got: $*)"
	fi
	local dir gomod mod_go
	while IFS= read -r dir; do
		[ -n "$dir" ] || continue
		if [ "$dir" = "." ]; then
			gomod="${REPO_ROOT}/go.mod"
		else
			gomod="${REPO_ROOT}/${dir}/go.mod"
		fi
		mod_go="$(read_gomod_go_version "$gomod")"
		[ -n "$mod_go" ] || die "${gomod}: missing go directive"
		info "tidying ${dir} (go ${mod_go})"
		(cd "${REPO_ROOT}/${dir}" && GOWORK=off go mod tidy -go="$mod_go" -compat="$mod_go")
	done < <(list_modules)
}

cmd_check() {
	local publish=0
	while [ $# -gt 0 ]; do
		case "$1" in
			--publish)
				publish=1
				;;
			*)
				die "unknown check option: $1"
				;;
		esac
		shift
	done

	local errors=0
	check_fail() {
		printf 'check failed: %s\n' "$*" >&2
		errors=$((errors + 1))
	}

	local version=""
	if [ ! -f "$VERSION_FILE" ]; then
		check_fail "VERSION file not found"
	else
		version="$(tr -d '[:space:]' < "$VERSION_FILE")"
		if ! is_valid_semver "$version"; then
			check_fail "VERSION '${version}' is not valid semver (expected vMAJOR.MINOR.PATCH[-prerelease])"
		fi
	fi

	local root_gomod="${REPO_ROOT}/go.mod"
	local root_mod="" root_go=""
	if [ ! -f "$root_gomod" ]; then
		check_fail "root go.mod not found"
	else
		root_mod="$(read_gomod_module "$root_gomod")"
		root_go="$(read_gomod_go_version "$root_gomod")"
		if [ -z "$root_mod" ]; then
			check_fail "root go.mod: missing module directive"
		fi
		if [ -z "$root_go" ]; then
			check_fail "root go.mod: missing go directive"
		fi
	fi

	# Ensure go.work is not committed in git (submodules use replace directives).
	if [ -f "${REPO_ROOT}/go.work" ] && git -C "$REPO_ROOT" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
		if git -C "$REPO_ROOT" ls-files --error-unmatch go.work >/dev/null 2>&1; then
			check_fail "go.work must not be tracked in git (submodules use replace directives)"
		fi
	fi

	local sub_count=0
	local dir gomod mod_path mod_go req_ver expected_rel rep found_root_replace
	while IFS= read -r dir; do
		[ -n "$dir" ] || continue
		sub_count=$((sub_count + 1))
		gomod="${REPO_ROOT}/${dir}/go.mod"

		mod_path="$(read_gomod_module "$gomod")"
		if [ -n "$root_mod" ] && [ "$mod_path" != "${root_mod}/${dir}" ]; then
			check_fail "${dir}/go.mod: module path '${mod_path}' != expected '${root_mod}/${dir}'"
		fi

		mod_go="$(read_gomod_go_version "$gomod")"
		if [ -z "$mod_go" ]; then
			check_fail "${dir}/go.mod: missing go directive"
		elif [ -n "$root_go" ] && [ "$(compare_go_versions "$mod_go" "$root_go")" = "-1" ]; then
			check_fail "${dir}/go.mod: go directive '${mod_go}' is older than root go version '${root_go}'"
		fi

		if [ -n "$root_mod" ]; then
			req_ver="$(read_gomod_direct_require "$gomod" "$root_mod")"
			if [ -z "$req_ver" ]; then
				check_fail "${dir}/go.mod: missing direct require for ${root_mod}"
			fi

			expected_rel="$(relative_path_to_root "$dir")"
			found_root_replace=0
			while IFS= read -r rep; do
				[ -n "$rep" ] || continue
				if [ "$rep" = "${root_mod} => ${expected_rel}" ]; then
					found_root_replace=1
				else
					check_fail "${dir}/go.mod: unexpected replace directive '${rep}' (expected only '${root_mod} => ${expected_rel}')"
				fi
			done < <(list_gomod_replaces "$gomod")
			if [ "$found_root_replace" -ne 1 ]; then
				check_fail "${dir}/go.mod: missing replace directive '${root_mod} => ${expected_rel}'"
			fi
		fi
	done < <(discover_submodules)

	# README.md version badge check.
	if [ ! -f "$README_FILE" ]; then
		check_fail "README.md not found"
	elif [ -n "$version" ]; then
		local badge_ver
		badge_ver="$(read_readme_badge_version)"
		if [ -z "$badge_ver" ]; then
			check_fail "README.md: latest version badge not found"
		elif [ "$badge_ver" != "$version" ]; then
			check_fail "README.md: latest version badge '${badge_ver}' != VERSION '${version}'"
		fi
	fi

	# Optional CHANGELOG.md check.
	if [ -f "$CHANGELOG_FILE" ] && [ -n "$version" ]; then
		local changelog_err
		if ! changelog_err="$(check_changelog "$version")"; then
			check_fail "$changelog_err"
		fi
	fi

	if [ "$publish" -eq 1 ]; then
		if ! git -C "$REPO_ROOT" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
			check_fail "not inside a git repository"
		else
			if [ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]; then
				check_fail "working tree is not clean; commit or stash changes before publishing"
			fi

			local cur_branch
			cur_branch="$(git -C "$REPO_ROOT" rev-parse --abbrev-ref HEAD)"
			if [ "$cur_branch" != "$RELEASE_BRANCH" ]; then
				check_fail "current branch '${cur_branch}' != required release branch '${RELEASE_BRANCH}'"
			fi

			if [ -n "$version" ]; then
				if git -C "$REPO_ROOT" rev-parse -q --verify "refs/tags/${version}" >/dev/null 2>&1; then
					check_fail "tag '${version}' already exists locally"
				fi

				local remote_tags
				if ! remote_tags="$(git -C "$REPO_ROOT" ls-remote --tags origin 2>&1)"; then
					check_fail "failed to query remote tags from origin: ${remote_tags}"
				elif printf '%s\n' "$remote_tags" | awk -v ref="refs/tags/${version}" '$2 == ref { found = 1 } END { exit !found }'; then
					check_fail "tag '${version}' already exists on origin"
				fi
			fi
		fi
	fi

	if [ "$errors" -gt 0 ]; then
		die "${errors} check(s) failed"
	fi

	info "OK: ${version} (${root_mod} + ${sub_count} submodules)"
}

cmd_prepare() {
	if [ $# -ne 1 ]; then
		die "usage: scripts/release.sh prepare <VERSION>"
	fi
	local new_version="$1"
	if ! is_valid_semver "$new_version"; then
		die "invalid version '${new_version}' (expected vMAJOR.MINOR.PATCH[-prerelease])"
	fi

	local cur_version=""
	if [ -f "$VERSION_FILE" ]; then
		cur_version="$(tr -d '[:space:]' < "$VERSION_FILE")"
	fi
	if [ "$cur_version" = "$new_version" ]; then
		die "VERSION is already ${new_version}"
	fi
	if git -C "$REPO_ROOT" rev-parse -q --verify "refs/tags/${new_version}" >/dev/null 2>&1; then
		die "tag '${new_version}' already exists locally"
	fi

	info "Preparing release ${new_version} (was ${cur_version:-unset})..."
	printf '%s\n' "$new_version" > "$VERSION_FILE"
	update_readme_badge "$new_version"
	insert_changelog_stub "$new_version"

	cmd_tidy
	cmd_check

	cat <<EOF

Prepared ${new_version}. Next steps:
  1. Review the diff (and edit CHANGELOG.md if present).
  2. Commit on a branch, open a PR, wait for CI, and merge to ${RELEASE_BRANCH}.
  3. On ${RELEASE_BRANCH}, run:
       mise run //:release-publish -- --dry-run
       mise run //:release-publish
EOF
}

cmd_publish() {
	local dry_run=0
	local skip_goproxy=0
	while [ $# -gt 0 ]; do
		case "$1" in
			--dry-run)
				dry_run=1
				;;
			--skip-goproxy)
				skip_goproxy=1
				;;
			*)
				die "unknown publish option: $1"
				;;
		esac
		shift
	done

	if [ "$skip_goproxy" -eq 0 ]; then
		validate_goproxy_env
	fi

	cmd_check --publish

	local version
	version="$(read_version)"

	if [ "$dry_run" -eq 1 ]; then
		info "[dry-run] Would create annotated tag: ${version}"
		info "[dry-run] Would push tag to origin: refs/tags/${version}"
		if [ "$skip_goproxy" -eq 0 ]; then
			info "[dry-run] Would warm ${GOPROXY_URL} for $(read_gomod_module "${REPO_ROOT}/go.mod")@${version}"
		fi
		return 0
	fi

	info "Creating annotated tag ${version}..."
	git -C "$REPO_ROOT" tag -a "$version" -m "Release ${version}"

	info "Pushing tag ${version} to origin..."
	if ! git -C "$REPO_ROOT" push origin "refs/tags/${version}"; then
		info "Push failed; rolling back local tag ${version}..."
		git -C "$REPO_ROOT" tag -d "$version" >/dev/null 2>&1 || true
		die "failed to push tag ${version} to origin"
	fi

	if [ "$skip_goproxy" -eq 0 ]; then
		warm_goproxy "$version"
	fi

	info "Published ${version}. GitHub Actions will build binaries (release.yaml) and Docker images (docker.yaml)."
}

cmd_goproxy() {
	if [ $# -gt 1 ]; then
		die "usage: scripts/release.sh goproxy [VERSION]"
	fi
	local version="${1:-}"
	if [ -z "$version" ]; then
		version="$(read_version)"
	fi
	if ! is_valid_semver "$version"; then
		die "invalid version '${version}' (expected vMAJOR.MINOR.PATCH[-prerelease])"
	fi
	warm_goproxy "$version"
}

main() {
	local cmd="${1:-help}"
	shift || true
	case "$cmd" in
		modules)
			cmd_modules "$@"
			;;
		tags)
			cmd_tags "$@"
			;;
		check)
			cmd_check "$@"
			;;
		tidy)
			cmd_tidy "$@"
			;;
		prepare)
			cmd_prepare "$@"
			;;
		publish)
			cmd_publish "$@"
			;;
		goproxy)
			cmd_goproxy "$@"
			;;
		help|-h|--help)
			usage
			;;
		*)
			usage >&2
			die "unknown command: ${cmd}"
			;;
	esac
}

main "$@"

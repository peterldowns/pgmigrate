---
name: migrate-to-testy
description: Migrate Go tests from Testify assert and require to Testy, preserving failure behavior, diagnostics, and comparison semantics. Use when adopting Testy or extending a team's synced helpers.
---

# Migrate Go tests to Testy

## Locate the helpers

Inspect `go.mod`, existing tests, and local `check`, `assert`, and `common` packages. Reuse the project's destination and version. Prefer a team-owned copy when adding shared helpers. Don't install a second copy.

If adopting from scratch, use a pinned CLI release with `go run github.com/peterldowns/testy/cmd/testy@vX.Y.Z sync [destination]` (omit brackets; default `internal/testy`, relative to the module root), or build the CLI from a Testy checkout with `tools=$(mktemp -d) && go build -o "$tools/testy" ./cmd/testy && export PATH="$tools:$PATH"` and run `testy sync [destination]`, then `go mod tidy`. For direct library use instead, `go get github.com/peterldowns/testy@latest` and import its subpackages. Check that the selected version provides the helpers you need.

## Convert one package at a time

1. Inventory Testify imports, aliases, dot imports, `New(t)` receivers, suite methods, local wrappers, and boolean return uses. Record the affected package's test results before changing it. There is no AST codemod; inspect each call rather than replacing package names globally.
2. Map **Testify `assert` to Testy `check`** (`t.Error`, returns `bool`) and **Testify `require` to Testy `assert`** (`t.FailNow`). Preserve branches, short-circuiting, and the order of prerequisites. Never move a fatal assertion into a worker goroutine. Keep unrelated mocks and suites in place.
3. Preserve failure messages, including `f` variants. Testy's `check` and `assert` functions do not accept extra message arguments (`opts...` are `cmp.Option` values). When a message adds context not already clear from the failure line or diff, keep it with `t.Run`, `t.Logf`, or by checking the `bool` returned from `check.*` and calling `t.Errorf` or `t.Fatalf` on failure. Keep argument evaluation order if expressions have side effects.

```go
// Testify
require.NoError(t, err, "fetch order %d", id)
if assert.NotNil(t, order) {
    assert.Equal(t, id, order.ID)
}

// Testy
if !check.NoError(t, err) {
    t.Fatalf("fetch order %d", id)
}
if check.NotNil(t, order) {
    check.Equal(t, id, order.ID)
}
```

## Preserve what the test proves

Use the package selected above for each call. Keep `want` before `got`.

- `Equal` and `NotEqual` use go-cmp. Check type inference, custom `Equal` methods, unexported fields, and nil versus empty collections. Don't introduce lossy casts, ignore fields, or equate empty and nil just to get a pass. Pointer identity is `True(t, a == b)`, not deep equality.
- For like-typed floats, `InDelta` becomes `Equal(t, want, got, cmpopts.EquateApprox(0, delta))`. For times, `WithinDuration` becomes `Equal(t, want, got, cmpopts.EquateApproxTime(delta))`. Import `github.com/google/go-cmp/cmp/cmpopts`. Review zero times, NaNs, and mixed numeric types separately; retain an explicit predicate if the option changes the contract.
- `Contains` / `NotContains` are for strings; slices use `In` / `NotIn(t, item, slice)` and maps use `HasKey` / `NotHasKey(t, m, key)`. `ElementsMatch` / `NotElementsMatch` preserve duplicate counts and equate nil with empty while ignoring order. Use `JSONEqual` / `NotJSONEqual` for JSON strings, not byte-for-byte equality; both require valid JSON, compare numbers exactly as `json.Number` (unlike Testify's `float64` decoding), and pass original spellings to options.
- `Len` can use `Equal(t, n, len(v))`. `Zero` and `NotZero` test the Go zero value of the argument's static type, not general emptiness: an allocated empty map isn't zero, and `var v any = 0` is non-zero because the interface isn't nil (unlike Testify, which inspects the concrete value). Check the concrete value when that's what matters.
- `Nil` and `NotNil` inspect typed nils. `Error` and `NoError` test the error interface itself: a typed nil pointer inside an `error` is non-nil. Don't substitute one pair for the other.
- Keep `ErrorIs` / `NotErrorIs` for chain matching and `ErrorAs` / `NotErrorAs` for type matching. Pass a valid target, e.g. `var e *fs.PathError; assert.ErrorAs(t, err, &e)`. Preserve exact messages with `EqualError` / `NotEqualError` and substring checks with `ErrorContains` / `NotErrorContains` (all require a non-nil, non-typed-nil error). Use `testy.EquateErrorMessages()` as a `cmp.Option` only when text equality is the intended contract, never as a substitute for identity or type.
- If there's no equivalent, preserve the original strength and diagnostics with explicit Go or a local helper. Don't weaken or delete an assertion. Report any calls left unmigrated and why.

## Extend and verify

For repeated domain checks, add a regular `.go` file in the synced `check` package outside managed `test_*.go` files. Export a function taking `t common.T` first, call `t.Helper()`, and return a `bool` from the check. Run `testy generate [destination]` for missing fatal wrappers in `assert/test_generated.go`, then `testy lint [destination]`. Don't edit generated wrappers. For build-constrained checks (including OS/arch filename suffixes), write the matching assertion by hand with matching build constraints; `generate` refuses to emit unconditional wrappers for them. Avoid importing the package under test into shared helpers if that would create a cycle; use an external `_test` package, simpler arguments, or a test-local helper.

Format changed Go files, run tests for the migrated packages and affected callers, and compare failures with the baseline. Review the diff for lost messages, changed fatality, skipped checks, and broadened tolerances. Remove Testify dependencies only when no longer used. For upgrades, preview `testy sync --diff`, sync with the selected version, regenerate and lint, then use `testy sync --check` to detect drift. If a sync is interrupted, rerun the same command with the same CLI version to resume it. Keep the manifest, `TESTY_LICENSE`, and `TESTY_SKILL.md` with the synced files. `testy skill` prints this skill.

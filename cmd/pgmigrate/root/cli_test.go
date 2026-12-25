package root_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib" // pgx driver for postgres
	"github.com/peterldowns/testy/check"

	"github.com/peterldowns/pgmigrate/internal/withdb"
)

var cliBinPath string

func TestMain(m *testing.M) {
	tmpDir, err := os.MkdirTemp("", "pgmigrate-cli-test-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to create temp dir: %v\n", err)
		os.Exit(1)
	}

	binName := "pgmigrate"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	cliBinPath = filepath.Join(tmpDir, binName)

	buildCmd := exec.Command("go", "build", "-o", cliBinPath, "..")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "failed to build pgmigrate binary: %v\n%s\n", err, out)
		_ = os.RemoveAll(tmpDir)
		os.Exit(1)
	}

	code := m.Run()
	_ = os.RemoveAll(tmpDir)
	os.Exit(code)
}

type cliResult struct {
	stdout   string
	stderr   string
	exitCode int
}

func runCLI(t *testing.T, cwd string, extraEnv []string, args ...string) cliResult {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), cliBinPath, args...)
	cmd.Dir = cwd

	env := make([]string, 0, len(os.Environ())+len(extraEnv))
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "PGM_") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, extraEnv...)
	cmd.Env = env

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			t.Fatalf("failed to execute pgmigrate %v: %v", args, err)
		}
	}

	return cliResult{
		stdout:   stdoutBuf.String(),
		stderr:   stderrBuf.String(),
		exitCode: exitCode,
	}
}

func parseJSONLines(t *testing.T, output string) []map[string]any {
	t.Helper()
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return nil
	}
	lines := strings.Split(trimmed, "\n")
	records := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("expected valid JSON log line, got %q: %v", line, err)
		}
		records = append(records, rec)
	}
	return records
}

func findLogRecord(records []map[string]any, msg string) (map[string]any, bool) {
	for _, rec := range records {
		if m, ok := rec["msg"].(string); ok && m == msg {
			return rec, true
		}
	}
	return nil, false
}

func withDBURL(t *testing.T, cb func(ctx context.Context, db *sql.DB, dbURL string)) {
	t.Helper()
	ctx := t.Context()
	err := withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
		var dbname string
		if err := db.QueryRowContext(ctx, "SELECT current_database()").Scan(&dbname); err != nil {
			return err
		}
		dbURL := fmt.Sprintf("postgres://postgres:password@localhost:5433/%s?sslmode=disable", dbname)
		cb(ctx, db, dbURL)
		return nil
	})
	check.Nil(t, err)
}

func writeFile(t *testing.T, filePath, content string) {
	t.Helper()
	err := os.WriteFile(filePath, []byte(content), 0o600)
	check.Nil(t, err)
}

func TestCLINew(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	migDir := filepath.Join(cwd, "migrations")
	check.Nil(t, os.MkdirAll(migDir, 0o750))

	// Initial migration without --create: reports 00001_initial, does not create file.
	res := runCLI(t, cwd, nil, "--migrations", migDir, "--log-format", "json", "new")
	check.Equal(t, 0, res.exitCode)
	records := parseJSONLines(t, res.stdout)
	check.Equal(t, 1, len(records))
	check.Equal(t, "00001_initial", records[0]["id"])
	_, statErr := os.Stat(filepath.Join(migDir, "00001_initial.sql"))
	check.True(t, errors.Is(statErr, os.ErrNotExist))

	// Initial migration with --create --bare: creates file and prints bare path.
	res = runCLI(t, cwd, nil, "--migrations", migDir, "new", "--create", "--bare")
	check.Equal(t, 0, res.exitCode)
	firstPath := strings.TrimSpace(res.stdout)
	check.True(t, strings.HasSuffix(firstPath, "00001_initial.sql"))
	firstBytes, err := os.ReadFile(firstPath)
	check.Nil(t, err)
	check.True(t, len(firstBytes) > 0)

	// Subsequent migration with positional name and --create.
	res = runCLI(t, cwd, nil, "--migrations", migDir, "--log-format", "json", "new", "add_users", "--create")
	check.Equal(t, 0, res.exitCode)
	records = parseJSONLines(t, res.stdout)
	check.Equal(t, 1, len(records))
	check.Equal(t, "00002_add_users", records[0]["id"])
	_, statErr = os.Stat(filepath.Join(migDir, "00002_add_users.sql"))
	check.Nil(t, statErr)

	// Subsequent migration with --bare and default name (without --create).
	res = runCLI(t, cwd, nil, "--migrations", migDir, "new", "--bare")
	check.Equal(t, 0, res.exitCode)
	thirdPath := strings.TrimSpace(res.stdout)
	check.True(t, strings.HasSuffix(thirdPath, "00003_generated.sql"))
	_, statErr = os.Stat(thirdPath)
	check.True(t, errors.Is(statErr, os.ErrNotExist))
}

func TestCLIMigrationWorkflow(t *testing.T) {
	t.Parallel()

	withDBURL(t, func(ctx context.Context, db *sql.DB, dbURL string) {
		cwd := t.TempDir()
		migDir := filepath.Join(cwd, "migrations")
		check.Nil(t, os.MkdirAll(migDir, 0o750))

		// Create initial and second migrations via `new --create --bare`.
		res := runCLI(t, cwd, nil, "--migrations", migDir, "new", "--create", "--bare")
		check.Equal(t, 0, res.exitCode)
		mig1 := strings.TrimSpace(res.stdout)
		writeFile(t, mig1, "CREATE TABLE public.users (id integer PRIMARY KEY, name text NOT NULL);\n")

		res = runCLI(t, cwd, nil, "--migrations", migDir, "new", "add_posts", "--create", "--bare")
		check.Equal(t, 0, res.exitCode)
		mig2 := strings.TrimSpace(res.stdout)
		writeFile(t, mig2, "CREATE TABLE public.posts (id integer PRIMARY KEY, user_id integer NOT NULL REFERENCES public.users(id));\n")

		// `plan` lists both unapplied migrations in order.
		res = runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "--log-format", "json", "plan")
		check.Equal(t, 0, res.exitCode)
		planRecords := parseJSONLines(t, res.stdout)
		check.Equal(t, 2, len(planRecords))
		check.Equal(t, "00001_initial", planRecords[0]["msg"])
		check.Equal(t, "00002_add_posts", planRecords[1]["msg"])

		// `applied` before migrating returns empty output.
		res = runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "--log-format", "json", "applied")
		check.Equal(t, 0, res.exitCode)
		check.Equal(t, "", strings.TrimSpace(res.stdout))

		// `migrate` applies both migrations.
		res = runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "--log-format", "json", "migrate")
		check.Equal(t, 0, res.exitCode)

		// Verify tables actually exist in Postgres.
		var count int
		check.Nil(t, db.QueryRowContext(ctx, "SELECT count(*) FROM public.users").Scan(&count))
		check.Equal(t, 0, count)
		check.Nil(t, db.QueryRowContext(ctx, "SELECT count(*) FROM public.posts").Scan(&count))
		check.Equal(t, 0, count)

		// `plan` is now empty.
		res = runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "--log-format", "json", "plan")
		check.Equal(t, 0, res.exitCode)
		check.Equal(t, "", strings.TrimSpace(res.stdout))

		// `applied` lists both applied migrations with checksums.
		res = runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "--log-format", "json", "applied")
		check.Equal(t, 0, res.exitCode)
		appliedRecords := parseJSONLines(t, res.stdout)
		check.Equal(t, 2, len(appliedRecords))
		check.Equal(t, "00001_initial", appliedRecords[0]["msg"])
		check.Equal(t, "00002_add_posts", appliedRecords[1]["msg"])
		check.True(t, appliedRecords[0]["checksum"] != "")

		// `verify` succeeds cleanly with empty output.
		res = runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "verify")
		check.Equal(t, 0, res.exitCode)
		check.Equal(t, "", strings.TrimSpace(res.stdout))

		// Mutate migration file to trigger checksum mismatch; `verify` exits non-zero cleanly.
		writeFile(t, mig1, "CREATE TABLE public.users (id integer PRIMARY KEY, name text NOT NULL); -- modified\n")
		res = runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "--log-format", "json", "verify")
		check.Equal(t, 1, res.exitCode)
		check.False(t, strings.Contains(res.stderr, "panic:"))
		verifyRecords := parseJSONLines(t, res.stdout)
		check.Equal(t, 1, len(verifyRecords))
		check.Equal(t, "00001_initial", verifyRecords[0]["migration_id"])
		check.Equal(t, "found applied migration with a different checksum", verifyRecords[0]["msg"])
	})
}

func TestCLIOps(t *testing.T) {
	t.Parallel()

	withDBURL(t, func(_ context.Context, _ *sql.DB, dbURL string) {
		cwd := t.TempDir()
		migDir := filepath.Join(cwd, "migrations")
		check.Nil(t, os.MkdirAll(migDir, 0o750))

		writeFile(t, filepath.Join(migDir, "00001_initial.sql"), "CREATE TABLE public.accounts (id integer PRIMARY KEY);\n")
		writeFile(t, filepath.Join(migDir, "00002_add_items.sql"), "CREATE TABLE public.items (id integer PRIMARY KEY);\n")

		res := runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "migrate")
		check.Equal(t, 0, res.exitCode)

		// `ops mark-unapplied` removes record so `applied` drops it and `plan` shows it.
		res = runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "ops", "mark-unapplied", "00002_add_items")
		check.Equal(t, 0, res.exitCode)

		res = runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "--log-format", "json", "applied")
		check.Equal(t, 0, res.exitCode)
		appliedRecords := parseJSONLines(t, res.stdout)
		check.Equal(t, 1, len(appliedRecords))
		check.Equal(t, "00001_initial", appliedRecords[0]["msg"])

		res = runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "--log-format", "json", "plan")
		check.Equal(t, 0, res.exitCode)
		planRecords := parseJSONLines(t, res.stdout)
		check.Equal(t, 1, len(planRecords))
		check.Equal(t, "00002_add_items", planRecords[0]["msg"])

		// `ops mark-applied` restores the record without re-running SQL.
		res = runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "ops", "mark-applied", "00002_add_items")
		check.Equal(t, 0, res.exitCode)

		res = runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "--log-format", "json", "applied")
		check.Equal(t, 0, res.exitCode)
		appliedRecords = parseJSONLines(t, res.stdout)
		check.Equal(t, 2, len(appliedRecords))

		res = runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "--log-format", "json", "plan")
		check.Equal(t, 0, res.exitCode)
		check.Equal(t, "", strings.TrimSpace(res.stdout))

		// `ops set-checksum` sets a custom checksum, causing `verify` to fail.
		const fakeChecksum = "deadbeefdeadbeefdeadbeefdeadbeef"
		res = runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "ops", "set-checksum", "00001_initial", fakeChecksum)
		check.Equal(t, 0, res.exitCode)

		res = runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "--log-format", "json", "applied")
		check.Equal(t, 0, res.exitCode)
		appliedRecords = parseJSONLines(t, res.stdout)
		rec, found := findLogRecord(appliedRecords, "00001_initial")
		check.True(t, found)
		check.Equal(t, fakeChecksum, rec["checksum"])

		res = runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "verify")
		check.Equal(t, 1, res.exitCode)

		// `ops recalculate-checksum` restores the real checksum, making `verify` pass again.
		res = runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "ops", "recalculate-checksum", "00001_initial")
		check.Equal(t, 0, res.exitCode)

		res = runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "verify")
		check.Equal(t, 0, res.exitCode)
	})
}

func TestCLIDump(t *testing.T) {
	t.Parallel()

	withDBURL(t, func(_ context.Context, _ *sql.DB, dbURL string) {
		cwd := t.TempDir()
		migDir := filepath.Join(cwd, "migrations")
		check.Nil(t, os.MkdirAll(migDir, 0o750))

		writeFile(t, filepath.Join(migDir, "00001_initial.sql"), strings.Join([]string{
			"CREATE TABLE public.users (id integer PRIMARY KEY, name text NOT NULL);",
			"CREATE TABLE public.ignored_audit (id integer PRIMARY KEY);",
			"CREATE TABLE public.status_enum (code text PRIMARY KEY);",
			"INSERT INTO public.status_enum (code) VALUES ('active'), ('archived');",
		}, "\n")+"\n")

		res := runCLI(t, cwd, nil, "--database", dbURL, "--migrations", migDir, "migrate")
		check.Equal(t, 0, res.exitCode)

		// Dump to stdout.
		res = runCLI(t, cwd, nil, "--database", dbURL, "dump")
		check.Equal(t, 0, res.exitCode)
		stdoutDump := res.stdout
		check.True(t, strings.Contains(stdoutDump, "CREATE TABLE public.users"))
		check.True(t, strings.Contains(stdoutDump, "CREATE TABLE public.ignored_audit"))

		// Dump with --out flag.
		outFlagPath := filepath.Join(cwd, "flag_schema.sql")
		res = runCLI(t, cwd, nil, "--database", dbURL, "dump", "--out", outFlagPath)
		check.Equal(t, 0, res.exitCode)
		check.Equal(t, "", res.stdout)
		flagDumpBytes, err := os.ReadFile(outFlagPath)
		check.Nil(t, err)
		check.Equal(t, stdoutDump, string(flagDumpBytes))

		// Dump with positional file argument.
		posArgPath := filepath.Join(cwd, "pos_schema.sql")
		res = runCLI(t, cwd, nil, "--database", dbURL, "dump", posArgPath)
		check.Equal(t, 0, res.exitCode)
		check.Equal(t, "", res.stdout)
		posDumpBytes, err := os.ReadFile(posArgPath)
		check.Nil(t, err)
		check.Equal(t, stdoutDump, string(posDumpBytes))

		// Config-driven dump options (out, header, footer, exclude_objects, data).
		cfgContent := fmt.Sprintf(`database: %q
dump:
  out: configured_schema.sql
  schema_names:
    - public
  exclude_objects:
    - public.ignored_audit
  header:
    - "-- custom dump header"
  footer:
    - "-- custom dump footer"
  data:
    - name: status_enum
`, dbURL)
		writeFile(t, filepath.Join(cwd, ".pgmigrate.yaml"), cfgContent)

		res = runCLI(t, cwd, nil, "dump")
		check.Equal(t, 0, res.exitCode)
		check.Equal(t, "", res.stdout)

		cfgDumpBytes, err := os.ReadFile(filepath.Join(cwd, "configured_schema.sql"))
		check.Nil(t, err)
		cfgDump := string(cfgDumpBytes)
		check.True(t, strings.HasPrefix(cfgDump, "-- custom dump header\n"))
		check.True(t, strings.HasSuffix(strings.TrimSpace(cfgDump), "-- custom dump footer"))
		check.True(t, strings.Contains(cfgDump, "CREATE TABLE public.users"))
		check.False(t, strings.Contains(cfgDump, "ignored_audit"))
		check.True(t, strings.Contains(cfgDump, "INSERT INTO"))
		check.True(t, strings.Contains(cfgDump, "'active'"))

		// Regression: `dump --out` pointing to a directory fails cleanly without panic.
		dirTarget := filepath.Join(cwd, "not_a_file")
		check.Nil(t, os.MkdirAll(dirTarget, 0o750))
		res = runCLI(t, cwd, nil, "--database", dbURL, "dump", "--out", dirTarget)
		check.NotEqual(t, 0, res.exitCode)
		check.True(t, strings.Contains(res.stderr, "error:"))
		check.False(t, strings.Contains(res.stderr, "panic:"))
		check.False(t, strings.Contains(res.stdout, "panic:"))
	})
}

func TestCLIConfigAndLoggingRegressions(t *testing.T) {
	t.Parallel()

	t.Run("unknown YAML key rejected without panic", func(t *testing.T) {
		t.Parallel()
		cwd := t.TempDir()
		cfgPath := filepath.Join(cwd, "bad.yaml")
		writeFile(t, cfgPath, "unknown_yaml_key: hello\n")

		res := runCLI(t, cwd, nil, "--configfile", cfgPath, "config")
		check.NotEqual(t, 0, res.exitCode)
		check.True(t, strings.Contains(res.stderr, "unknown_yaml_key"))
		check.False(t, strings.Contains(res.stderr, "panic:"))
		check.False(t, strings.Contains(res.stdout, "panic:"))
	})

	t.Run("empty config file succeeds", func(t *testing.T) {
		t.Parallel()
		cwd := t.TempDir()
		cfgPath := filepath.Join(cwd, "empty.yaml")
		writeFile(t, cfgPath, "")

		res := runCLI(t, cwd, nil, "--configfile", cfgPath, "config")
		check.Equal(t, 0, res.exitCode)
		check.True(t, strings.Contains(res.stdout, "config-file"))
		check.False(t, strings.Contains(res.stderr, "panic:"))
	})

	t.Run("comments-only config file succeeds", func(t *testing.T) {
		t.Parallel()
		cwd := t.TempDir()
		cfgPath := filepath.Join(cwd, "comments.yaml")
		writeFile(t, cfgPath, "# leading comment\n# another comment\n")

		res := runCLI(t, cwd, nil, "--configfile", cfgPath, "config")
		check.Equal(t, 0, res.exitCode)
		check.True(t, strings.Contains(res.stdout, "config-file"))
		check.False(t, strings.Contains(res.stderr, "panic:"))
	})

	t.Run("missing explicit configfile fails cleanly", func(t *testing.T) {
		t.Parallel()
		cwd := t.TempDir()
		missingPath := filepath.Join(cwd, "does-not-exist.yaml")

		res := runCLI(t, cwd, nil, "--configfile", missingPath, "config")
		check.NotEqual(t, 0, res.exitCode)
		check.True(t, strings.Contains(res.stderr, "read config"))
		check.False(t, strings.Contains(res.stderr, "panic:"))
		check.False(t, strings.Contains(res.stdout, "panic:"))
	})

	t.Run("invalid log-format fails cleanly", func(t *testing.T) {
		t.Parallel()
		cwd := t.TempDir()

		res := runCLI(t, cwd, nil, "--log-format", "bogus", "config")
		check.NotEqual(t, 0, res.exitCode)
		check.True(t, strings.Contains(res.stderr, "unknown log format"))
		check.False(t, strings.Contains(res.stderr, "panic:"))
		check.False(t, strings.Contains(res.stdout, "panic:"))
	})

	t.Run("PGM_LOGFORMAT produces JSON logs", func(t *testing.T) {
		t.Parallel()
		cwd := t.TempDir()

		res := runCLI(t, cwd, []string{"PGM_LOGFORMAT=json"}, "config")
		check.Equal(t, 0, res.exitCode)
		records := parseJSONLines(t, res.stdout)
		rec, found := findLogRecord(records, "log-format")
		check.True(t, found)
		check.Equal(t, true, rec["is_set"])
		check.Equal(t, "json", rec["value"])
	})

	t.Run("PGM_LOG_FORMAT produces JSON logs", func(t *testing.T) {
		t.Parallel()
		cwd := t.TempDir()

		res := runCLI(t, cwd, []string{"PGM_LOG_FORMAT=json"}, "config")
		check.Equal(t, 0, res.exitCode)
		records := parseJSONLines(t, res.stdout)
		rec, found := findLogRecord(records, "log-format")
		check.True(t, found)
		check.Equal(t, true, rec["is_set"])
		check.Equal(t, "json", rec["value"])
	})

	t.Run("log format precedence between flag, PGM_LOGFORMAT, and PGM_LOG_FORMAT", func(t *testing.T) {
		t.Parallel()
		cwd := t.TempDir()

		// PGM_LOGFORMAT=text takes precedence over PGM_LOG_FORMAT=json.
		res := runCLI(t, cwd, []string{"PGM_LOGFORMAT=text", "PGM_LOG_FORMAT=json"}, "config")
		check.Equal(t, 0, res.exitCode)
		firstLine := strings.Split(strings.TrimSpace(res.stdout), "\n")[0]
		var unused map[string]any
		check.NotEqual(t, nil, json.Unmarshal([]byte(firstLine), &unused))
		check.True(t, strings.Contains(res.stdout, "log-format"))
		check.True(t, strings.Contains(res.stdout, "value=text"))

		// PGM_LOGFORMAT=json takes precedence over PGM_LOG_FORMAT=text.
		res = runCLI(t, cwd, []string{"PGM_LOGFORMAT=json", "PGM_LOG_FORMAT=text"}, "config")
		check.Equal(t, 0, res.exitCode)
		records := parseJSONLines(t, res.stdout)
		rec, found := findLogRecord(records, "log-format")
		check.True(t, found)
		check.Equal(t, "json", rec["value"])

		// Explicit --log-format flag takes precedence over PGM_LOGFORMAT.
		res = runCLI(t, cwd, []string{"PGM_LOGFORMAT=json"}, "--log-format", "text", "config")
		check.Equal(t, 0, res.exitCode)
		firstLine = strings.Split(strings.TrimSpace(res.stdout), "\n")[0]
		check.NotEqual(t, nil, json.Unmarshal([]byte(firstLine), &unused))
		check.True(t, strings.Contains(res.stdout, "value=text"))
	})

	t.Run("config command respects log_format json from config file", func(t *testing.T) {
		t.Parallel()
		cwd := t.TempDir()
		writeFile(t, filepath.Join(cwd, ".pgmigrate.yaml"), "log_format: json\n")

		res := runCLI(t, cwd, nil, "config")
		check.Equal(t, 0, res.exitCode)
		records := parseJSONLines(t, res.stdout)

		logFmtRec, found := findLogRecord(records, "log-format")
		check.True(t, found)
		check.Equal(t, true, logFmtRec["is_set"])
		check.Equal(t, "json", logFmtRec["value"])

		cfgRec, found := findLogRecord(records, "config-file")
		check.True(t, found)
		check.Equal(t, true, cfgRec["is_set"])
	})
}

package shared

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"charm.land/log/v2"
	"gopkg.in/yaml.v3"

	"github.com/peterldowns/pgmigrate"
	"github.com/peterldowns/pgmigrate/internal/schema"
)

type Flags struct {
	LogFormat  *string // see logger.go
	Database   *string // see root.go
	Migrations *string // see root.go
	TableName  *string // see root.go
	ConfigFile *string // see root.go
}
type Config struct {
	Database   string            `yaml:"database"`
	Migrations string            `yaml:"migrations"`
	LogFormat  LogFormat         `yaml:"log_format"`
	TableName  string            `yaml:"table_name"`
	Dump       schema.DumpConfig `yaml:"dump"`
}

type StateT struct {
	Flags  Flags
	Config Config
}

var State StateT

func (state *StateT) Parse() error {
	state.Config = Config{}
	cf := state.Configfile()
	if !cf.IsSet() {
		return nil
	}
	contents, err := os.ReadFile(cf.Value())
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(contents))
	dec.KnownFields(true)
	if err := dec.Decode(&state.Config); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("parse config: %w", err)
	}
	return nil
}

func (state StateT) Configfile() Variable[string] {
	return NewVariable(
		"config-file",
		*state.Flags.ConfigFile,
		os.Getenv("PGM_CONFIGFILE"),
		CheckPath(".pgmigrate.yaml"), // in cwd
		RepoPath(".pgmigrate.yaml"),  // in repo root
		"",                           // default to missing
	)
}

func (state StateT) Database() Variable[string] {
	return NewVariable(
		"database",
		*state.Flags.Database,
		os.Getenv("PGM_DATABASE"),
		state.Config.Database,
		"", // default to missing
	)
}

func (state StateT) LogFormat() Variable[LogFormat] {
	return NewVariable(
		"log-format",
		LogFormat(*state.Flags.LogFormat),
		LogFormat(os.Getenv("PGM_LOGFORMAT")),
		LogFormat(os.Getenv("PGM_LOG_FORMAT")),
		state.Config.LogFormat,
		LogFormatText, // default
	)
}

func (state StateT) Migrations() Variable[string] {
	return NewVariable(
		"migrations",
		*state.Flags.Migrations,
		os.Getenv("PGM_MIGRATIONS"),
		state.Config.Migrations,
		"", // default to missing
	)
}

func (state StateT) TableName() Variable[string] {
	return NewVariable(
		"table-name",
		*state.Flags.TableName,
		os.Getenv("PGM_TABLENAME"),
		state.Config.TableName,
		pgmigrate.DefaultTableName, // default
	)
}

func (state StateT) Logger() (*log.Logger, LogAdapter, error) {
	var logger *log.Logger
	format := state.LogFormat().Value()
	switch format {
	case LogFormatText:
		logger = log.NewWithOptions(os.Stdout, log.Options{Formatter: log.TextFormatter})
	case LogFormatJSON:
		logger = log.NewWithOptions(os.Stdout, log.Options{Formatter: log.JSONFormatter})
	default:
		return nil, LogAdapter{}, fmt.Errorf("unknown log format: %s", format)
	}
	return logger, LogAdapter{logger}, nil
}

func RepoPath(p string) string {
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return ""
	}
	rootConfig := filepath.Join(strings.TrimSpace(string(root)), p)
	return CheckPath(rootConfig)
}

func CheckPath(p string) string {
	p, err := filepath.Abs(p)
	if err != nil {
		return ""
	}
	info, err := os.Stat(p)
	if err != nil || info.IsDir() {
		return ""
	}
	return p
}

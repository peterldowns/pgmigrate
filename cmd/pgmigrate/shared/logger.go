package shared

import (
	"context"

	"charm.land/log/v2"

	"github.com/peterldowns/pgmigrate"
)

type LogFormat string

const (
	LogFormatJSON LogFormat = "json"
	LogFormatText LogFormat = "text"
)

type LogAdapter struct {
	*log.Logger
}

func (l LogAdapter) Log(_ context.Context, level pgmigrate.LogLevel, msg string, fields ...pgmigrate.LogField) {
	args := make([]any, 0, 2*len(fields))
	for _, field := range fields {
		args = append(args, field.Key, field.Value)
	}
	switch level {
	case pgmigrate.LogLevelDebug:
		l.Debug(msg, args...)
	case pgmigrate.LogLevelInfo:
		l.Info(msg, args...)
	case pgmigrate.LogLevelError:
		l.Error(msg, args...)
	case pgmigrate.LogLevelWarning:
		l.Warn(msg, args...)
	}
}

package schema

import (
	"testing"

	"github.com/peterldowns/pgmigrate/internal/testy/check"
)

func TestMatchIdentifierGlob(t *testing.T) {
	t.Parallel()

	cases := []struct {
		pattern    string
		schemaName string
		objectName string
		want       bool
	}{
		{pattern: "*", schemaName: "public", objectName: "events", want: true},
		{pattern: "*", schemaName: "archive", objectName: "logs", want: true},
		{pattern: "public.*", schemaName: "public", objectName: "events", want: true},
		{pattern: "public.*", schemaName: "archive", objectName: "events", want: false},
		{pattern: "*.events", schemaName: "archive", objectName: "events", want: true},
		{pattern: "*.events", schemaName: "archive", objectName: "logs", want: false},
		{pattern: "events", schemaName: "public", objectName: "events", want: true},
		{pattern: "events", schemaName: "archive", objectName: "events", want: false},
		{pattern: "events_*", schemaName: "public", objectName: "events_2025", want: true},
		{pattern: "events_*", schemaName: "public", objectName: "other_2025", want: false},
		{pattern: "*_events", schemaName: "public", objectName: "app_events", want: true},
		{pattern: "public.logs_*_v*", schemaName: "public", objectName: "logs_app_v2", want: true},
		{pattern: "public.Order", schemaName: "public", objectName: "Order", want: true},
		{pattern: `public."Order"`, schemaName: "public", objectName: "Order", want: true},
		{pattern: `public."Ord*"`, schemaName: "public", objectName: "Order", want: true},
		{pattern: `"MySchema".*`, schemaName: "MySchema", objectName: "Order", want: true},
	}

	for _, tc := range cases {
		check.Equal(t, tc.want, matchIdentifierGlob(tc.pattern, tc.schemaName, tc.objectName))
	}
}

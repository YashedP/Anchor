package telemetry

import (
	"errors"
	"reflect"
	"strconv"
)

// sqliteDriver is the import path of the SQLite driver the template supports.
// It is compared by name, so an app without SQLite does not get the driver as a
// dependency.
const sqliteDriver = "modernc.org/sqlite"

// sqlitePrimaryCode masks SQLite's extended result codes down to the primary
// one (https://www.sqlite.org/rescode.html).
const sqlitePrimaryCode = 0xff

// SQLiteKind is ErrorKind for an error SQLite answered with, by its result
// code: "sqlite_busy", "sqlite_locked", "sqlite_constraint_unique". It is "" for
// any other error. A code without a name here is "sqlite_" and its primary code.
func SQLiteKind(err error) string {
	var coded interface {
		error
		Code() int
	}
	if !errors.As(err, &coded) || !isSQLiteError(coded) {
		return ""
	}

	if name := sqliteConstraintName(coded.Code()); name != "" {
		return "sqlite_constraint_" + name
	}

	return "sqlite_" + sqlitePrimaryName(coded.Code()&sqlitePrimaryCode)
}

func isSQLiteError(err error) bool {
	kind := reflect.TypeOf(err)

	return kind.Kind() == reflect.Pointer && kind.Elem().PkgPath() == sqliteDriver
}

//nolint:mnd // SQLite's own numbers, each beside its name.
func sqliteConstraintName(extended int) string {
	switch extended {
	case 275:
		return "check"
	case 787:
		return "foreign_key"
	case 1299:
		return "not_null"
	case 1555:
		return "primary_key"
	case 1811:
		return "trigger"
	case 2067:
		return "unique"
	case 2579:
		return "rowid"
	default:
		return ""
	}
}

//nolint:mnd // SQLite's own numbers, each beside its name.
func sqlitePrimaryName(code int) string {
	switch code {
	case 1:
		return "error"
	case 5:
		return "busy"
	case 6:
		return "locked"
	case 8:
		return "readonly"
	case 9:
		return "interrupt"
	case 10:
		return "io_error"
	case 11:
		return "corrupt"
	case 13:
		return "full"
	case 14:
		return "cannot_open"
	case 19:
		return "constraint"
	case 26:
		return "not_a_database"
	default:
		return strconv.Itoa(code)
	}
}

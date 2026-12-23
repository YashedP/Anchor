package telemetry

import (
	"context"
	"database/sql/driver"
	"strings"

	"github.com/XSAM/otelsql"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
)

const (
	// maxStatementScan bounds how much of a statement is read to name it.
	maxStatementScan = 4096
	// maxTableName is PostgreSQL's identifier limit. With the longest
	// operation it also caps the span name.
	maxTableName = 63
	// maxCommonTables is how many WITH names are remembered.
	maxCommonTables = 8
	// maxInsertWords is how many words may stand between INSERT and INTO, as
	// in SQLite's INSERT OR REPLACE INTO.
	maxInsertWords = 2

	opSelect  = "SELECT"
	opInsert  = "INSERT"
	opUpdate  = "UPDATE"
	opDelete  = "DELETE"
	opMerge   = "MERGE"
	opReplace = "REPLACE"
	opWith    = "WITH"
)

// statementSpanName names a statement's span for what it does, such as
// "SELECT jobs": the operation and the main table. It falls back to the
// operation, then to the library's name. Nothing else of the statement, such
// as a literal, can reach the name. Spans that hold no statement, such as
// sql.tx.commit, keep the library's name.
func statementSpanName(_ context.Context, method otelsql.Method, query string) string {
	if !runsStatement(method) {
		return string(method)
	}

	operation, table := parseStatement(query)

	switch {
	case operation == "":
		return string(method)
	case table == "":
		return operation
	default:
		return operation + " " + table
	}
}

// statementAttributes adds the standard attributes for what the name says.
func statementAttributes(_ context.Context, method otelsql.Method, query string, _ []driver.NamedValue) []attribute.KeyValue {
	if !runsStatement(method) {
		return nil
	}

	operation, table := parseStatement(query)

	switch {
	case operation == "":
		return nil
	case table == "":
		return []attribute.KeyValue{semconv.DBOperationName(operation)}
	default:
		return []attribute.KeyValue{semconv.DBOperationName(operation), semconv.DBCollectionName(table)}
	}
}

func runsStatement(method otelsql.Method) bool {
	switch method {
	case otelsql.MethodConnExec, otelsql.MethodConnQuery, otelsql.MethodStmtExec, otelsql.MethodStmtQuery:
		return true
	default:
		return false
	}
}

// parseStatement reads the operation and main table off the start of a
// statement. It is not a SQL parser: it skips comments, literals and nested
// parentheses, and leaves the table out whenever it is not sure.
func parseStatement(query string) (string, string) {
	scan := newSQLScanner(query)

	first := scan.next()
	for first.kind == sqlSymbol && first.text == "(" {
		scan.depth = 0 // (SELECT ...) UNION (SELECT ...): the inside is the statement.
		first = scan.next()
	}

	operation := knownOperation(first)
	if operation != opWith {
		return operation, mainTable(&scan, operation)
	}

	outer, common, ok := outerOperation(&scan)
	if !ok {
		return opWith, ""
	}

	table := mainTable(&scan, outer)
	if common.contains(table) {
		table = "" // Rows of a WITH query are not a table.
	}

	return outer, table
}

// knownOperation returns the statement's first word in upper case if it is one
// of a fixed list, and "" if not.
func knownOperation(token sqlToken) string {
	if token.kind != sqlWord {
		return ""
	}

	for _, known := range [...]string{
		opSelect, opInsert, opUpdate, opDelete, opWith, opMerge, opReplace,
		"SET", "BEGIN", "COMMIT", "ROLLBACK", "SAVEPOINT", "RELEASE", "START", "END",
		"VALUES", "LOCK", "CALL", "DO", "COPY", "TRUNCATE", "REFRESH", "EXPLAIN",
		"CREATE", "ALTER", "DROP", "COMMENT", "GRANT", "REVOKE", "SHOW", "RESET", "DISCARD",
		"LISTEN", "UNLISTEN", "NOTIFY", "ANALYZE", "VACUUM", "REINDEX", "CLUSTER", "CHECKPOINT",
		"PREPARE", "EXECUTE", "DEALLOCATE", "DECLARE", "FETCH", "CLOSE", "PRAGMA", "ATTACH", "DETACH",
	} {
		if token.is(known) {
			return known
		}
	}

	return ""
}

// commonTables holds the names a WITH clause defines.
type commonTables struct {
	names [maxCommonTables]string
	count int
}

func (c *commonTables) add(name string) {
	if c.count < len(c.names) {
		c.names[c.count] = name
	}

	c.count++
}

// contains also answers yes when there were more names than are remembered.
func (c *commonTables) contains(table string) bool {
	if c.count > len(c.names) {
		return true
	}

	for _, name := range c.names[:c.count] {
		if strings.EqualFold(name, table) {
			return true
		}
	}

	return false
}

// outerOperation skips the queries of a WITH clause and returns the operation
// that follows them. A keyword counts only after a closing parenthesis, since
// a WITH query may itself be called "update".
func outerOperation(scan *sqlScanner) (string, commonTables, bool) {
	var common commonTables

	expectName := true
	closed := false

	for {
		token := scan.next()
		if token.kind == sqlEnd {
			return "", common, false
		}

		if scan.depth > 0 {
			continue
		}

		if token.kind == sqlSymbol {
			closed = token.text == ")"
			expectName = token.text == ","

			continue
		}

		if closed {
			switch operation := knownOperation(token); operation {
			case opSelect, opInsert, opUpdate, opDelete, opMerge:
				return operation, common, true
			}
		}

		if expectName && !token.is("RECURSIVE") {
			common.add(token.text)

			expectName = false
		}

		closed = false
	}
}

func mainTable(scan *sqlScanner, operation string) string {
	switch operation {
	case opSelect:
		return selectTable(scan)
	case opInsert, opReplace, opMerge:
		return insertTable(scan)
	case opUpdate:
		return updateTable(scan)
	case opDelete:
		if !scan.next().is("FROM") {
			return ""
		}

		table, _ := scan.table(scan.next())

		return table
	default:
		return ""
	}
}

// selectTable finds the first table of the outermost FROM.
func selectTable(scan *sqlScanner) string {
	var previous sqlToken

	for {
		token := scan.next()
		// Below zero: the parenthesis around the statement was closed.
		if token.kind == sqlEnd || scan.depth < 0 {
			return ""
		}

		// "a IS DISTINCT FROM b" and a column written t.from are not the clause.
		if scan.depth == 0 && token.is("FROM") && !previous.is("DISTINCT") && previous.text != "." {
			break
		}

		previous = token
	}

	table, following := scan.table(scan.next())
	if following.kind == sqlSymbol && following.text == "(" {
		return "" // A function, such as generate_series(...).
	}

	return table
}

func insertTable(scan *sqlScanner) string {
	token := scan.next()
	for range maxInsertWords {
		if token.is("INTO") {
			break
		}

		token = scan.next()
	}

	if !token.is("INTO") {
		return ""
	}

	table, _ := scan.table(scan.next())

	return table
}

func updateTable(scan *sqlScanner) string {
	token := scan.next()
	if token.is("OR") { // SQLite: UPDATE OR IGNORE t.
		scan.next()

		token = scan.next()
	}

	table, _ := scan.table(token)

	return table
}

type sqlTokenKind int

const (
	sqlEnd sqlTokenKind = iota
	sqlWord
	sqlQuoted
	sqlLiteral
	sqlSymbol
)

type sqlToken struct {
	kind sqlTokenKind
	text string
}

// is reports whether the token is the given unquoted keyword, in any case.
func (t sqlToken) is(keyword string) bool {
	return t.kind == sqlWord && len(t.text) == len(keyword) && strings.EqualFold(t.text, keyword)
}

// tableName returns the token as a table name, or "" if it does not look like
// a plain identifier. The database folds unquoted names, so they are lowered.
func (t sqlToken) tableName() string {
	if t.kind != sqlWord && t.kind != sqlQuoted {
		return ""
	}

	if t.text == "" || len(t.text) > maxTableName || isDigit(t.text[0]) || t.text[0] == '$' {
		return ""
	}

	for i := range len(t.text) {
		if !isWordByte(t.text[i]) || t.text[i] >= 0x80 {
			return ""
		}
	}

	if t.kind == sqlWord {
		return strings.ToLower(t.text)
	}

	return t.text
}

// sqlScanner splits the start of a statement into tokens without allocating.
type sqlScanner struct {
	text string
	at   int
	// cut says that text is only the start of the statement, so a token that
	// touches its end may be incomplete.
	cut   bool
	depth int
}

func newSQLScanner(query string) sqlScanner {
	if len(query) > maxStatementScan {
		return sqlScanner{text: query[:maxStatementScan], cut: true}
	}

	return sqlScanner{text: query}
}

// table reads a table name, which may be schema-qualified, starting at token,
// and also returns the token after it.
func (s *sqlScanner) table(token sqlToken) (string, sqlToken) {
	if token.is("ONLY") || token.is("LATERAL") {
		token = s.next()
	}

	following := s.next()
	for following.kind == sqlSymbol && following.text == "." {
		token = s.next()
		following = s.next()
	}

	return token.tableName(), following
}

// next returns the next token and keeps the parenthesis depth. A semicolon
// ends the statement.
func (s *sqlScanner) next() sqlToken {
	s.skipBlank()

	if s.at >= len(s.text) {
		return sqlToken{}
	}

	start := s.at

	switch char := s.text[start]; {
	case char == ';':
		s.at = len(s.text)

		return sqlToken{}
	case char == '\'':
		return s.quoted(sqlLiteral, char, false)
	case char == '"' || char == '`':
		return s.quoted(sqlQuoted, char, false)
	case char == '$' && s.dollarQuoted():
		return sqlToken{kind: sqlLiteral}
	case isWordByte(char):
		return s.word()
	default:
		s.at++

		switch char {
		case '(':
			s.depth++
		case ')':
			s.depth--
		}

		return sqlToken{kind: sqlSymbol, text: s.text[start:s.at]}
	}
}

func (s *sqlScanner) word() sqlToken {
	start := s.at
	for s.at < len(s.text) && isWordByte(s.text[s.at]) {
		s.at++
	}

	word := s.text[start:s.at]

	if s.at == len(s.text) && s.cut {
		return sqlToken{}
	}

	// E'...' is a string in which a backslash escapes the quote.
	if len(word) == 1 && (word == "E" || word == "e") && s.at < len(s.text) && s.text[s.at] == '\'' {
		return s.quoted(sqlLiteral, '\'', true)
	}

	return sqlToken{kind: sqlWord, text: word}
}

// quoted reads up to the closing quote; a doubled quote stands for itself.
func (s *sqlScanner) quoted(kind sqlTokenKind, quote byte, backslash bool) sqlToken {
	s.at++
	start := s.at

	for s.at < len(s.text) {
		switch {
		case backslash && s.text[s.at] == '\\':
			s.at++
		case s.text[s.at] != quote:
		case s.at+1 < len(s.text) && s.text[s.at+1] == quote:
			s.at++
		default:
			s.at++

			return sqlToken{kind: kind, text: s.text[start : s.at-1]}
		}

		s.at++
	}

	s.at = len(s.text)

	return sqlToken{}
}

// dollarQuoted skips a PostgreSQL $$...$$ or $tag$...$tag$ string, and reports
// whether one started here. $1 is a parameter, not a string.
func (s *sqlScanner) dollarQuoted() bool {
	tagEnd := s.at + 1
	for tagEnd < len(s.text) && s.text[tagEnd] != '$' && isWordByte(s.text[tagEnd]) {
		tagEnd++
	}

	if tagEnd >= len(s.text) || s.text[tagEnd] != '$' || isDigit(s.text[s.at+1]) {
		return false
	}

	tag := s.text[s.at : tagEnd+1]

	length := strings.Index(s.text[tagEnd+1:], tag)
	if length < 0 {
		s.at = len(s.text)

		return true
	}

	s.at = tagEnd + 1 + length + len(tag)

	return true
}

// skipBlank skips whitespace and comments.
func (s *sqlScanner) skipBlank() {
	for s.at < len(s.text) {
		rest := s.text[s.at:]

		switch {
		case isSpace(rest[0]):
			s.at++
		case strings.HasPrefix(rest, "--"):
			s.skipPast(rest, "\n")
		case strings.HasPrefix(rest, "/*"):
			s.skipPast(rest, "*/")
		default:
			return
		}
	}
}

func (s *sqlScanner) skipPast(rest, end string) {
	length := strings.Index(rest, end)
	if length < 0 {
		s.at = len(s.text)

		return
	}

	s.at += length + len(end)
}

func isSpace(char byte) bool {
	return char == ' ' || (char >= '\t' && char <= '\r')
}

func isDigit(char byte) bool {
	return char >= '0' && char <= '9'
}

// isWordByte accepts every byte of a non-ASCII letter, so such a name stays
// one token; tableName then refuses it.
func isWordByte(char byte) bool {
	return char == '_' || char == '$' || char >= 0x80 || isDigit(char) ||
		(char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z')
}

// Package guidetest holds the tables of the guide for investigators
// (docs/guides/investigating.md) to the code. It is for tests only.
package guidetest

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Row is one row of a table, its cells in order.
type Row []string

var codeSpan = regexp.MustCompile("`([^`]+)`")

// Tables returns the rows of every table marked with
//
//	<!-- table: name -->
//
// on a line before it, in all the files. An app adds its own rows in a table of
// its own with the same mark. The header row is left out.
func Tables(tb testing.TB, root string, files []string, name string) []Row {
	tb.Helper()

	var (
		rows  []Row
		found bool
	)

	for _, file := range files {
		text, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			tb.Fatal(err)
		}

		mark := "<!-- table: " + name + " -->"
		for _, after := range strings.Split(string(text), mark)[1:] {
			found = true

			rows = append(rows, tableRows(after)...)
		}
	}

	if !found {
		tb.Errorf("no table is marked <!-- table: %s --> in %v", name, files)
	}

	return rows
}

// tableRows are the rows of the first table in text, without its two header lines.
func tableRows(text string) []Row {
	const headerLines = 2

	var rows []Row

	lines := 0

	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			if lines > 0 {
				break
			}

			continue
		}

		lines++
		if lines <= headerLines {
			continue
		}

		row := Row{}
		for cell := range strings.SplitSeq(strings.Trim(line, "|"), "|") {
			row = append(row, strings.TrimSpace(cell))
		}

		rows = append(rows, row)
	}

	return rows
}

// Cell is the text of a cell, "" when the row is shorter.
func (r Row) Cell(at int) string {
	if at < len(r) {
		return r[at]
	}

	return ""
}

// Words are the `quoted` words of a cell.
func (r Row) Words(at int) []string {
	matches := codeSpan.FindAllStringSubmatch(r.Cell(at), -1)
	words := make([]string, 0, len(matches))

	for _, match := range matches {
		words = append(words, match[1])
	}

	return words
}

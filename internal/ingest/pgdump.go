package ingest

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
)

// pgdumpSource parses a plain-text pg_dump file: CREATE TABLE statements for
// schema and COPY … FROM stdin blocks for data. Only v_* tables are kept.
//
// pg_dump's COPY format is tab-separated with backslash escapes; \N is NULL.
// See the PostgreSQL docs for pg_dump's plain-text format.
type pgdumpSource struct {
	path     string
	policy   Policy
	columns  map[string][]string            // table → ordered columns
	boolCols map[string]map[string]bool     // table → boolean columns (from CREATE TABLE)
	data     map[string][]map[string]string // table → rows (captured tables only)
	counts   map[string]int                 // table → row count (every table)
	droppedColumns
}

var (
	copyPrefix = "COPY "
	copySuffix = " FROM stdin;"
	ctblPrefix = "CREATE TABLE "
	ctblSuffix = " ("
)

// pg_dump puts these comments at the start and the end of a plain dump.
const (
	dumpStart = "-- PostgreSQL database dump"
	dumpEnd   = "-- PostgreSQL database dump complete"
)

// parseCopyLine parses "COPY [public.]table [(col, …)] FROM stdin;".
// ok is false for lines that are not a table COPY in this form.
func parseCopyLine(line string) (table string, cols []string, ok bool) {
	if !strings.HasPrefix(line, copyPrefix) || !strings.HasSuffix(line, copySuffix) {
		return "", nil, false
	}
	mid := strings.TrimSuffix(strings.TrimPrefix(line, copyPrefix), copySuffix)
	if i := strings.Index(mid, " ("); i >= 0 && strings.HasSuffix(mid, ")") {
		for _, c := range strings.Split(mid[i+2:len(mid)-1], ", ") {
			cols = append(cols, strings.Trim(c, `"`))
		}
		mid = mid[:i]
	}
	table = unqualify(mid)
	return table, cols, isSafeTableName(table)
}

// parseCreateTableLine parses "CREATE TABLE [public.]v_x (".
func parseCreateTableLine(line string) (table string, ok bool) {
	if !strings.HasPrefix(line, ctblPrefix) || !strings.HasSuffix(line, ctblSuffix) {
		return "", false
	}
	table = unqualify(strings.TrimSuffix(strings.TrimPrefix(line, ctblPrefix), ctblSuffix))
	if !strings.HasPrefix(table, "v_") || !isSafeTableName(table) {
		return "", false
	}
	return table, true
}

// booleanTypeToken reports whether a CREATE TABLE column line declares a
// boolean column: the type is the second field of "\tname type …," and
// FusionPBX master declares its flags as `boolean` (the 4.4.0-baseline
// had them as text, where pg_dump already writes true/false verbatim).
func booleanTypeToken(columnLine string) bool {
	fields := strings.Fields(strings.TrimSpace(columnLine))
	if len(fields) < 2 {
		return false
	}
	typ := strings.TrimRight(strings.ToLower(fields[1]), ",")
	return typ == "boolean" || typ == "bool"
}

// unqualify strips a schema qualifier and any quoting: public."v_x" → v_x.
func unqualify(s string) string {
	s = strings.Trim(s, `"`)
	if i := strings.IndexByte(s, '.'); i >= 0 {
		s = s[i+1:]
	}
	return strings.Trim(s, `"`)
}

func openPGDump(path string, policy Policy) (Source, error) {
	src := &pgdumpSource{
		path:     path,
		policy:   policy,
		columns:  map[string][]string{},
		boolCols: map[string]map[string]bool{},
		data:     map[string][]map[string]string{},
		counts:   map[string]int{},

		droppedColumns: droppedColumns{},
	}
	if err := src.parse(); err != nil {
		return nil, err
	}
	if len(src.columns) == 0 && len(src.counts) == 0 {
		return nil, fmt.Errorf("ingest: %s contains no v_* CREATE TABLE or COPY blocks — not a FusionPBX plain pg_dump?", path)
	}
	return src, nil
}

func (p *pgdumpSource) Backend() Backend { return BackendPGDump }

func (p *pgdumpSource) parse() error {
	f, err := os.Open(p.path) // #nosec G304 -- operator-supplied path
	if err != nil {
		return fmt.Errorf("ingest: open %s: %w", p.path, err)
	}
	defer func() { _ = f.Close() }()
	// No line-length cap: a COPY row may carry megabytes of base64 media.
	// Rows of excluded tables are counted and discarded line by line.
	rd := bufio.NewReaderSize(f, 1<<20)

	inCopy := false
	capture := false
	skipCopy := false // inside a non-v_/unrecognized COPY block: skip rows until \.
	var copyTable string
	var activeCols []string // columns of the COPY block being read
	var curTable string     // inside CREATE TABLE
	lineNo := 0
	unfinished := false // dumpStart was read, and no dumpEnd since

	for {
		line, err := readLine(rd)
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("ingest: read %s: %w", p.path, err)
		}
		lineNo++
		switch {
		case inCopy:
			if line == `\.` {
				inCopy, skipCopy = false, false
				copyTable = ""
				activeCols = nil
				continue
			}
			if skipCopy {
				continue
			}
			p.counts[copyTable]++
			if !capture {
				continue
			}
			row, err := decodeCopyRow(line, activeCols)
			if err != nil {
				return fmt.Errorf("ingest: %s:%d: COPY %s: %w", p.path, lineNo, copyTable, err)
			}
			// t/f → true/false for columns the CREATE TABLE declared
			// boolean (pg_dump's COPY format for booleans).
			for _, col := range activeCols {
				if !p.boolCols[copyTable][col] {
					continue
				}
				switch row[col] {
				case "t":
					row[col] = "true"
				case "f":
					row[col] = "false"
				}
			}
			p.data[copyTable] = append(p.data[copyTable], pruneColumns(p.policy.mediaColumns(copyTable), row))
		case line == dumpStart:
			unfinished = true
		case line == dumpEnd:
			unfinished = false
		case strings.HasPrefix(line, "COPY "):
			table, cols, ok := parseCopyLine(line)
			if !ok {
				if strings.HasSuffix(line, copySuffix) {
					// A COPY block for a table name we do not parse (or cannot
					// safely use): still skip its data rows until \. so they
					// are never interpreted as SQL.
					inCopy, skipCopy, capture = true, true, false
					copyTable, activeCols = "", nil
				}
				continue // not a table COPY we understand
			}
			if !strings.HasPrefix(table, "v_") {
				// Non-FusionPBX table: its rows are arbitrary text and must
				// never reach the SQL branch below.
				inCopy, skipCopy, capture = true, true, false
				copyTable, activeCols = "", nil
				continue
			}
			skipCopy = false
			if len(cols) == 0 {
				cols = p.columns[table] // column order from CREATE TABLE
			}
			if len(cols) == 0 {
				return fmt.Errorf("ingest: %s: COPY %s has no known column list", p.path, table)
			}
			if _, ok := p.columns[table]; !ok {
				p.columns[table] = cols
			}
			if capture = p.policy.Captures(table); capture {
				p.note(table, p.policy.mediaColumns(table), cols)
			}
			if _, ok := p.data[table]; !ok && capture {
				p.data[table] = nil
			}
			p.counts[table] += 0
			inCopy, copyTable, activeCols = true, table, cols
		case strings.HasPrefix(line, "INSERT INTO "):
			fields := strings.Fields(line)
			if len(fields) >= 3 {
				if t := unqualify(fields[2]); strings.HasPrefix(t, "v_") {
					return fmt.Errorf("ingest: %s uses INSERT statements (pg_dump --inserts / --column-inserts); "+
						"re-dump with the default COPY format (pg_dump -Fp without --inserts)", p.path)
				}
			}
		case strings.HasPrefix(line, "CREATE TABLE "):
			table, ok := parseCreateTableLine(line)
			if !ok {
				continue
			}
			curTable = table
			if _, ok := p.columns[curTable]; !ok {
				p.columns[curTable] = []string{}
			}
		case curTable != "" && strings.HasPrefix(line, ");"):
			curTable = ""
		case curTable != "":
			// A column line starts with a tab: "\tname type …,"
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "--") {
				continue
			}
			name := trimmed
			if i := strings.IndexAny(name, " \t"); i > 0 {
				name = name[:i]
			}
			name = strings.Trim(name, `"`)
			// Skip table constraints.
			switch strings.ToUpper(name) {
			case "CONSTRAINT", "PRIMARY", "UNIQUE", "FOREIGN", "CHECK", "EXCLUDE":
				continue
			}
			if isSafeTableName(name) {
				p.columns[curTable] = append(p.columns[curTable], name)
				// Remember boolean columns: pg_dump writes their COPY values
				// as t/f, and the rest of the pipeline (and FusionPBX's own
				// dialplans) expect true/false.
				if typ := booleanTypeToken(trimmed); typ {
					if p.boolCols[curTable] == nil {
						p.boolCols[curTable] = map[string]bool{}
					}
					p.boolCols[curTable][name] = true
				}
			}
		}
	}
	if inCopy {
		table := copyTable
		if table == "" {
			table = "(non-v_ block)"
		}
		return fmt.Errorf("ingest: %s: COPY %s is truncated (no terminating \\.) — the dump file is incomplete", p.path, table)
	}
	if unfinished {
		return fmt.Errorf("ingest: %s is truncated (no %q at its end): the tables after the cut would be missing; copy or dump it again", p.path, dumpEnd)
	}
	return nil
}

// readLine reads one line of any length without its trailing newline.
func readLine(rd *bufio.Reader) (string, error) {
	line, err := rd.ReadString('\n')
	if err == io.EOF && line != "" {
		err = nil
	}
	if err != nil {
		return "", err
	}
	line = strings.TrimSuffix(line, "\n")
	return strings.TrimSuffix(line, "\r"), nil
}

// decodeCopyRow splits one COPY data line on tabs and unescapes pg_dump's
// backslash sequences. \N (a whole field) is NULL → "".
func decodeCopyRow(line string, cols []string) (map[string]string, error) {
	fields := strings.Split(line, "\t")
	if len(fields) != len(cols) {
		return nil, fmt.Errorf("row has %d fields, want %d columns", len(fields), len(cols))
	}
	row := make(map[string]string, len(cols))
	for i, f := range fields {
		v, err := unescapeCopyField(f)
		if err != nil {
			return nil, fmt.Errorf("column %s: %w", cols[i], err)
		}
		row[cols[i]] = v
	}
	return row, nil
}

func unescapeCopyField(f string) (string, error) {
	if f == `\N` {
		return "", nil
	}
	if !strings.Contains(f, `\`) {
		return f, nil
	}
	var b strings.Builder
	b.Grow(len(f))
	for i := 0; i < len(f); i++ {
		if f[i] != '\\' || i == len(f)-1 {
			b.WriteByte(f[i])
			continue
		}
		i++
		switch f[i] {
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'v':
			b.WriteByte('\v')
		case '\\':
			b.WriteByte('\\')
		case 'x': // \xHH hex byte (rare)
			if i+2 < len(f) {
				n, err := strconv.ParseUint(f[i+1:i+3], 16, 8)
				if err == nil {
					b.WriteByte(byte(n))
					i += 2
					continue
				}
			}
			b.WriteByte('\\')
			b.WriteByte('x')
		default: // \NNN octal
			j := i
			for j < len(f) && j < i+3 && f[j] >= '0' && f[j] <= '7' {
				j++
			}
			if j > i {
				n, err := strconv.ParseUint(f[i:j], 8, 8)
				if err == nil {
					b.WriteByte(byte(n))
					i = j - 1
					continue
				}
			}
			b.WriteByte('\\')
			b.WriteByte(f[i])
		}
	}
	return b.String(), nil
}

func (p *pgdumpSource) Tables() ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for t := range p.columns {
		seen[t] = true
		out = append(out, t)
	}
	for t := range p.counts {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (p *pgdumpSource) Captures(table string) bool { return p.policy.Captures(table) }

func (p *pgdumpSource) MediaColumns(table string) []string { return p.policy.mediaColumns(table) }

func (p *pgdumpSource) Rows(table string) ([]map[string]string, error) {
	if !strings.HasPrefix(table, "v_") {
		return nil, fmt.Errorf("ingest: refusing non-v_ table %q from dump", table)
	}
	if !p.policy.Captures(table) {
		return nil, fmt.Errorf("ingest: table %s is excluded by the capture policy", table)
	}
	return p.data[table], nil
}

func (p *pgdumpSource) Count(table string) (int, error) { return p.counts[table], nil }

func (p *pgdumpSource) DetectVersion() (string, error) {
	return detectVersionFrom(p)
}

func (p *pgdumpSource) Close() error { return nil }

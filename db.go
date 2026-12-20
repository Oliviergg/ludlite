package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DB wraps a pool whose sessions are read-only by default. Every query runs in
// its own READ ONLY transaction with a statement timeout and is rolled back.
type DB struct {
	pool    *pgxpool.Pool
	timeout time.Duration
}

func OpenDB(ctx context.Context, url string, timeout time.Duration) (*DB, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("URL de base invalide : %w", err)
	}
	cfg.ConnConfig.RuntimeParams["application_name"] = "ludlite"
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	cfg.ConnConfig.RuntimeParams["TimeZone"] = "UTC"
	// Extended protocol without a statement cache: a single statement per call,
	// and no stale plans when the schema changes.
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
	cfg.MaxConns = 8
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connexion impossible : %w", err)
	}
	return &DB{pool: pool, timeout: timeout}, nil
}

func (d *DB) Close() { d.pool.Close() }

type Column struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type Result struct {
	Columns   []Column `json:"columns"`
	Rows      [][]any  `json:"rows"`
	RowCount  int      `json:"row_count"`
	Truncated bool     `json:"truncated,omitempty"`
	ElapsedMs int64    `json:"elapsed_ms"`
}

type QueryOpts struct {
	Limit   int // max rows returned
	MaxCell int // truncate long text cells (0 = no truncation)
}

var allowedFirst = map[string]bool{"select": true, "with": true, "values": true, "table": true, "explain": true, "show": true}

// firstKeyword returns the first SQL word, skipping whitespace, comments and
// opening parentheses.
func firstKeyword(sql string) string {
	s := sql
	for {
		s = strings.TrimLeftFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '(' })
		switch {
		case strings.HasPrefix(s, "--"):
			i := strings.IndexByte(s, '\n')
			if i < 0 {
				return ""
			}
			s = s[i+1:]
		case strings.HasPrefix(s, "/*"):
			i := strings.Index(s, "*/")
			if i < 0 {
				return ""
			}
			s = s[i+2:]
		default:
			end := strings.IndexFunc(s, func(r rune) bool { return !unicode.IsLetter(r) })
			if end < 0 {
				end = len(s)
			}
			return strings.ToLower(s[:end])
		}
	}
}

func cleanSQL(sql string) string {
	return strings.TrimRightFunc(strings.TrimSpace(sql), func(r rune) bool { return r == ';' || unicode.IsSpace(r) })
}

// Query runs one read-only statement. SELECT-like statements go through a
// cursor so that only Limit+1 rows are ever fetched.
func (d *DB) Query(ctx context.Context, sql string, args []any, o QueryOpts) (*Result, error) {
	sql = cleanSQL(sql)
	kw := firstKeyword(sql)
	if !allowedFirst[kw] {
		return nil, fmt.Errorf("seules les lectures sont acceptées (SELECT, WITH, VALUES, TABLE, EXPLAIN, SHOW) ; reçu : %q", kw)
	}
	if o.Limit <= 0 {
		o.Limit = 50
	}
	start := time.Now()
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL statement_timeout = %d", d.timeout.Milliseconds())); err != nil {
		return nil, err
	}

	textFmt := pgx.QueryResultFormats{pgx.TextFormatCode}
	var rows pgx.Rows
	if kw == "explain" || kw == "show" {
		rows, err = tx.Query(ctx, sql, append([]any{textFmt}, args...)...)
	} else {
		const prefix = "DECLARE _ludlite NO SCROLL CURSOR FOR "
		if _, err = tx.Exec(ctx, prefix+sql, args...); err != nil {
			return nil, pgErr(err, sql, len(prefix))
		}
		rows, err = tx.Query(ctx, fmt.Sprintf("FETCH %d FROM _ludlite", o.Limit+1), textFmt)
	}
	if err != nil {
		return nil, pgErr(err, sql, 0)
	}
	defer rows.Close()

	tm := tx.Conn().TypeMap()
	fds := rows.FieldDescriptions()
	res := &Result{Columns: make([]Column, len(fds)), Rows: [][]any{}}
	oids := make([]uint32, len(fds))
	for i, fd := range fds {
		oids[i] = fd.DataTypeOID
		name := fmt.Sprintf("oid:%d", fd.DataTypeOID)
		if t, ok := tm.TypeForOID(fd.DataTypeOID); ok {
			name = t.Name
		}
		res.Columns[i] = Column{Name: fd.Name, Type: name}
	}
	for rows.Next() {
		if len(res.Rows) >= o.Limit {
			res.Truncated = true
			break
		}
		raw := rows.RawValues()
		row := make([]any, len(raw))
		for i, b := range raw {
			row[i] = convert(b, oids[i], o.MaxCell)
		}
		res.Rows = append(res.Rows, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, pgErr(err, sql, 0)
	}
	res.RowCount = len(res.Rows)
	res.ElapsedMs = time.Since(start).Milliseconds()
	return res, nil
}

var numRe = regexp.MustCompile(`^-?\d+(\.\d+)?([eE][-+]?\d+)?$`)

// convert turns a text-format value into a JSON-friendly Go value.
func convert(b []byte, oid uint32, maxCell int) any {
	if b == nil {
		return nil
	}
	s := string(b)
	switch oid {
	case 20, 21, 23, 26, 700, 701, 1700: // ints, oid, floats, numeric
		if numRe.MatchString(s) {
			return json.Number(s)
		}
		return s
	case 16:
		return s == "t"
	case 114, 3802: // json, jsonb
		if maxCell > 0 && len(s) > maxCell {
			return truncate(s, maxCell)
		}
		return json.RawMessage(b)
	case 1114, 1184: // timestamp, timestamptz -> ISO 8601
		s = strings.Replace(s, " ", "T", 1)
		if n := len(s); n > 3 && (s[n-3] == '+' || s[n-3] == '-') && strings.Contains(s, "T") {
			s += ":00"
		}
		return s
	}
	if maxCell > 0 && len(s) > maxCell {
		return truncate(s, maxCell)
	}
	return s
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// pgErr formats a Postgres error with what an agent needs to fix the query.
func pgErr(err error, sql string, offset int) error {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s (SQLSTATE %s)", pe.Message, pe.Code)
	if pe.Detail != "" {
		fmt.Fprintf(&b, " ; détail : %s", pe.Detail)
	}
	if pe.Hint != "" {
		fmt.Fprintf(&b, " ; indice : %s", pe.Hint)
	}
	if p := int(pe.Position) - 1 - offset; p >= 0 && p < len(sql) {
		from := max(0, p-30)
		to := min(len(sql), p+30)
		fmt.Fprintf(&b, " ; vers : «%s»", strings.ReplaceAll(sql[from:to], "\n", " "))
	}
	return errors.New(b.String())
}

// ---------- named parameters (:name) ----------

var paramTypes = map[string]string{
	"text": "text", "int": "bigint", "number": "numeric", "date": "date", "bool": "boolean",
}

// BindNamed rewrites :name placeholders into $n::type and returns the args.
// Strings, quoted identifiers, comments, dollar-quoted bodies and :: casts are
// left alone. Every :name used must be declared in types.
func BindNamed(sql string, types map[string]string, values map[string]any) (string, []any, error) {
	var out strings.Builder
	idx := map[string]int{}
	var args []any
	n := len(sql)
	for i := 0; i < n; {
		c := sql[i]
		switch {
		case c == '\'':
			escapes := i > 0 && (sql[i-1] == 'E' || sql[i-1] == 'e')
			j := i + 1
			for j < n {
				if escapes && sql[j] == '\\' {
					j += 2
					continue
				}
				if sql[j] == '\'' {
					if j+1 < n && sql[j+1] == '\'' {
						j += 2
						continue
					}
					break
				}
				j++
			}
			j = min(j+1, n)
			out.WriteString(sql[i:j])
			i = j
		case c == '"':
			j := i + 1
			for j < n && !(sql[j] == '"' && (j+1 >= n || sql[j+1] != '"')) {
				if sql[j] == '"' {
					j++
				}
				j++
			}
			j = min(j+1, n)
			out.WriteString(sql[i:j])
			i = j
		case c == '-' && i+1 < n && sql[i+1] == '-':
			j := strings.IndexByte(sql[i:], '\n')
			if j < 0 {
				j = n - i
			}
			out.WriteString(sql[i : i+j])
			i += j
		case c == '/' && i+1 < n && sql[i+1] == '*':
			depth, j := 1, i+2
			for j < n && depth > 0 {
				if strings.HasPrefix(sql[j:], "/*") {
					depth++
					j += 2
				} else if strings.HasPrefix(sql[j:], "*/") {
					depth--
					j += 2
				} else {
					j++
				}
			}
			out.WriteString(sql[i:j])
			i = j
		case c == '$':
			if m := dollarTag.FindString(sql[i:]); m != "" {
				end := strings.Index(sql[i+len(m):], m)
				j := n
				if end >= 0 {
					j = i + len(m) + end + len(m)
				}
				out.WriteString(sql[i:j])
				i = j
			} else {
				out.WriteByte(c)
				i++
			}
		case c == ':' && i+1 < n && sql[i+1] == ':':
			out.WriteString("::")
			i += 2
		case c == ':' && i+1 < n && isIdentStart(sql[i+1]):
			j := i + 1
			for j < n && isIdent(sql[j]) {
				j++
			}
			name := sql[i+1 : j]
			typ, ok := types[name]
			if !ok {
				return "", nil, fmt.Errorf("paramètre :%s non déclaré (ajoute un filtre %q au dashboard)", name, name)
			}
			k, seen := idx[name]
			if !seen {
				v, err := coerce(values[name], typ)
				if err != nil {
					return "", nil, fmt.Errorf("paramètre :%s : %w", name, err)
				}
				args = append(args, v)
				k = len(args)
				idx[name] = k
			}
			fmt.Fprintf(&out, "$%d::%s", k, paramTypes[typ])
			i = j
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String(), args, nil
}

var dollarTag = regexp.MustCompile(`^\$[A-Za-z_]?[A-Za-z0-9_]*\$`)

func isIdentStart(c byte) bool { return c == '_' || (c|0x20 >= 'a' && c|0x20 <= 'z') }
func isIdent(c byte) bool      { return isIdentStart(c) || (c >= '0' && c <= '9') }

// coerce converts a filter value (from JSON or a query string) to the Go type
// pgx encodes for the declared parameter type. Empty means NULL.
func coerce(v any, typ string) (any, error) {
	if v == nil {
		return nil, nil
	}
	s, isStr := v.(string)
	if isStr && strings.TrimSpace(s) == "" {
		return nil, nil
	}
	switch typ {
	case "text":
		if isStr {
			return s, nil
		}
		return fmt.Sprint(v), nil
	case "int":
		switch x := v.(type) {
		case float64:
			return int64(x), nil
		case int:
			return int64(x), nil
		case int64:
			return x, nil
		case json.Number:
			return x.Int64()
		}
		return strconv.ParseInt(strings.TrimSpace(fmt.Sprint(v)), 10, 64)
	case "number":
		switch x := v.(type) {
		case float64:
			return x, nil
		case int:
			return float64(x), nil
		}
		return strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(v)), 64)
	case "bool":
		if b, ok := v.(bool); ok {
			return b, nil
		}
		return strconv.ParseBool(strings.TrimSpace(fmt.Sprint(v)))
	case "date":
		if t, ok := v.(time.Time); ok {
			return t, nil
		}
		t, err := time.Parse("2006-01-02", strings.TrimSpace(fmt.Sprint(v))[:min(10, len(strings.TrimSpace(fmt.Sprint(v))))])
		if err != nil {
			return nil, fmt.Errorf("date attendue au format AAAA-MM-JJ")
		}
		return t, nil
	}
	return nil, fmt.Errorf("type %q inconnu (text, int, number, date, bool)", typ)
}

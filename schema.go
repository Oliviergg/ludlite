package main

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

type TableInfo struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Rows    int64  `json:"rows_estimate"`
	Comment string `json:"comment,omitempty"`
}

// ro runs fn inside a read-only transaction with the statement timeout.
func (d *DB) ro(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL statement_timeout = %d", d.timeout.Milliseconds())); err != nil {
		return err
	}
	return fn(tx)
}

func (d *DB) ListTables(ctx context.Context, schema, search string) ([]TableInfo, error) {
	const q = `
select format('%I.%I', n.nspname, c.relname),
       case c.relkind when 'v' then 'view' when 'm' then 'matview' when 'f' then 'foreign' else 'table' end,
       greatest(c.reltuples, 0)::bigint,
       coalesce(obj_description(c.oid, 'pg_class'), '')
from pg_class c join pg_namespace n on n.oid = c.relnamespace
where c.relkind in ('r','p','v','m','f')
  and not c.relispartition
  and n.nspname not in ('pg_catalog','information_schema')
  and n.nspname not like 'pg\_toast%' and n.nspname not like 'pg\_temp%'
  and ($1::text is null or n.nspname = $1)
  and ($2::text is null or c.relname ilike '%' || $2 || '%' or obj_description(c.oid, 'pg_class') ilike '%' || $2 || '%')
  and has_table_privilege(c.oid, 'SELECT')
order by n.nspname = 'public' desc, 1
limit 500`
	var out []TableInfo
	err := d.ro(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, q, nilIfEmpty(schema), nilIfEmpty(search))
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (TableInfo, error) {
			var t TableInfo
			return t, r.Scan(&t.Name, &t.Kind, &t.Rows, &t.Comment)
		})
		return err
	})
	return out, err
}

type ColumnInfo struct {
	Name       string  `json:"name"`
	Type       string  `json:"type"`
	Nullable   bool    `json:"nullable"`
	Default    string  `json:"default,omitempty"`
	Comment    string  `json:"comment,omitempty"`
	NullFrac   float64 `json:"null_frac,omitempty"`
	Distinct   int64   `json:"distinct_estimate,omitempty"`
	CommonVals string  `json:"common_values,omitempty"`
}

type TableDetail struct {
	Name         string       `json:"name"`
	Kind         string       `json:"kind"`
	Rows         int64        `json:"rows_estimate"`
	Comment      string       `json:"comment,omitempty"`
	Columns      []ColumnInfo `json:"columns"`
	Constraints  []string     `json:"constraints,omitempty"`
	ReferencedBy []string     `json:"referenced_by,omitempty"`
	Indexes      []string     `json:"indexes,omitempty"`
	ViewDef      string       `json:"view_definition,omitempty"`
	Sample       *Result      `json:"sample,omitempty"`
	Notes        []Note       `json:"notes,omitempty"`
}

func (d *DB) DescribeTable(ctx context.Context, name string, sample int) (*TableDetail, error) {
	t := &TableDetail{}
	err := d.ro(ctx, func(tx pgx.Tx) error {
		var oid *uint32
		var nsp, rel, kind string
		if err := tx.QueryRow(ctx, `select to_regclass($1)::oid`, name).Scan(&oid); err != nil {
			return err
		}
		if oid == nil {
			return fmt.Errorf("table %q introuvable : utilise list_tables (forme schema.table)", name)
		}
		err := tx.QueryRow(ctx, `
select format('%I.%I', n.nspname, c.relname), n.nspname, c.relname, c.relkind::text,
       greatest(c.reltuples,0)::bigint, coalesce(obj_description(c.oid,'pg_class'),''),
       case when c.relkind in ('v','m') then pg_get_viewdef(c.oid) else '' end
from pg_class c join pg_namespace n on n.oid = c.relnamespace where c.oid = $1`, *oid).
			Scan(&t.Name, &nsp, &rel, &kind, &t.Rows, &t.Comment, &t.ViewDef)
		if err != nil {
			return err
		}
		t.Kind = map[string]string{"v": "view", "m": "matview", "f": "foreign"}[kind]
		if t.Kind == "" {
			t.Kind = "table"
		}
		t.ViewDef = truncate(t.ViewDef, 3000)

		rows, err := tx.Query(ctx, `
select a.attname, format_type(a.atttypid, a.atttypmod), not a.attnotnull,
       coalesce(pg_get_expr(ad.adbin, ad.adrelid), ''), coalesce(col_description(a.attrelid, a.attnum), ''),
       coalesce(s.null_frac, 0)::float8, coalesce(s.n_distinct, 0)::float8, coalesce(s.mcv, '')
from pg_attribute a
left join pg_attrdef ad on ad.adrelid = a.attrelid and ad.adnum = a.attnum
left join lateral (
  select null_frac, n_distinct, most_common_vals::text as mcv from pg_stats s
  where s.schemaname = $2 and s.tablename = $3 and s.attname = a.attname
  order by s.inherited limit 1) s on true
where a.attrelid = $1 and a.attnum > 0 and not a.attisdropped
order by a.attnum`, *oid, nsp, rel)
		if err != nil {
			return err
		}
		t.Columns, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ColumnInfo, error) {
			var c ColumnInfo
			var nd float64
			if err := r.Scan(&c.Name, &c.Type, &c.Nullable, &c.Default, &c.Comment, &c.NullFrac, &nd, &c.CommonVals); err != nil {
				return c, err
			}
			if nd < 0 {
				nd = -nd * float64(t.Rows)
			}
			c.Distinct = int64(nd)
			c.CommonVals = truncate(c.CommonVals, 200)
			return c, nil
		})
		if err != nil {
			return err
		}

		strs := func(q string) ([]string, error) {
			rows, err := tx.Query(ctx, q, *oid)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if t.Constraints, err = strs(`select conname || ': ' || pg_get_constraintdef(oid) from pg_constraint where conrelid = $1 and contype in ('p','u','f') order by contype, conname`); err != nil {
			return err
		}
		if t.ReferencedBy, err = strs(`select conrelid::regclass::text || ': ' || pg_get_constraintdef(oid) from pg_constraint where confrelid = $1 and contype = 'f' order by 1`); err != nil {
			return err
		}
		if t.Indexes, err = strs(`select pg_get_indexdef(indexrelid) from pg_index where indrelid = $1 order by 1`); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if sample > 0 {
		res, err := d.Query(ctx, "select * from "+t.Name, nil, QueryOpts{Limit: sample, MaxCell: 120})
		if err == nil {
			t.Sample = res
		}
	}
	return t, nil
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

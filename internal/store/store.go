// Package store is the SQLite layer: schema, models and small query helpers.
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

type DB struct{ *sql.DB }

type Q interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func Open(path string) (*DB, error) {
	v := url.Values{"_txlock": {"immediate"}, "_pragma": {"busy_timeout(10000)", "journal_mode(WAL)", "foreign_keys(1)", "synchronous(NORMAL)"}}
	db, err := sql.Open("sqlite", "file:"+path+"?"+v.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	return &DB{db}, nil
}

func (d *DB) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

type model interface{ table() string }

type meta struct {
	cols []string
	idx  []int
}

var metas sync.Map

func metaOf(t reflect.Type) *meta {
	if m, ok := metas.Load(t); ok {
		return m.(*meta)
	}
	m := &meta{}
	for i := range t.NumField() {
		if c := t.Field(i).Tag.Get("db"); c != "" {
			m.cols, m.idx = append(m.cols, c), append(m.idx, i)
		}
	}
	metas.Store(t, m)
	return m
}

func All[T model](ctx context.Context, q Q, tail string, args ...any) ([]T, error) {
	var zero T
	m := metaOf(reflect.TypeOf(zero))
	t := zero.table()
	rows, err := q.QueryContext(ctx, "SELECT "+t+"."+strings.Join(m.cols, ", "+t+".")+" FROM "+t+" "+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var v T
		rv, ptrs := reflect.ValueOf(&v).Elem(), make([]any, len(m.idx))
		for i, f := range m.idx {
			ptrs[i] = rv.Field(f).Addr().Interface()
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func One[T model](ctx context.Context, q Q, tail string, args ...any) (T, error) {
	all, err := All[T](ctx, q, tail+" LIMIT 1", args...)
	if err == nil && len(all) == 0 {
		err = sql.ErrNoRows
	}
	if err != nil {
		var zero T
		return zero, err
	}
	return all[0], nil
}

func Insert[T model](ctx context.Context, q Q, v *T) error {
	rv := reflect.ValueOf(v).Elem()
	m := metaOf(rv.Type())
	var cols []string
	var args []any
	id := -1
	for i, c := range m.cols {
		if c == "id" {
			id = m.idx[i]
			continue
		}
		cols, args = append(cols, c), append(args, rv.Field(m.idx[i]).Interface())
	}
	res, err := q.ExecContext(ctx, "INSERT INTO "+(*v).table()+" ("+strings.Join(cols, ",")+") VALUES (?"+strings.Repeat(",?", len(cols)-1)+")", args...)
	if err != nil {
		return err
	}
	if id >= 0 {
		n, err := res.LastInsertId()
		if err != nil {
			return err
		}
		rv.Field(id).SetInt(n)
	}
	return nil
}

func Int(ctx context.Context, q Q, query string, args ...any) (int64, error) {
	var n sql.NullInt64
	err := q.QueryRowContext(ctx, query, args...).Scan(&n)
	return n.Int64, err
}

func Exec(ctx context.Context, q Q, query string, args ...any) (int64, error) {
	r, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

func In(ids []int64) (string, []any) {
	if len(ids) == 0 {
		return "(NULL)", nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return "(?" + strings.Repeat(",?", len(ids)-1) + ")", args
}

func Now() int64 { return time.Now().Unix() }

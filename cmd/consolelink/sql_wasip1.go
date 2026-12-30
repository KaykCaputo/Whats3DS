//go:build wasip1

package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"time"
	"unsafe"

	"whats3ds/internal/inbox"
)

// The Go pool owns one connection. The console host owns its SQLite statements.
//
//go:wasmimport ctr dbopen
func dbopen() int32

//go:wasmimport ctr dbclose
func dbclose() int32

//go:wasmimport ctr prepare
func prepare(q *byte, n uint32, used *uint32) int32

//go:wasmimport ctr finalize
func finalize(s int32) int32

//go:wasmimport ctr bind
func bind(s, i, kind int32, number int64, data *byte, n uint32) int32

//go:wasmimport ctr step
func step(s int32) int32

//go:wasmimport ctr columns
func columns(s int32) int32

//go:wasmimport ctr coltype
func coltype(s, i int32) int32

//go:wasmimport ctr colint
func colint(s, i int32) int64

//go:wasmimport ctr colbytes
func colbytes(s, i, kind int32, data *byte, n uint32) int32

//go:wasmimport ctr changes
func changes() int32

//go:wasmimport ctr inboxrev
func inboxRevision() uint64

//go:wasmimport ctr lastid
func lastid() int64

type ctrDriver struct{}
type connection struct{}
type transaction struct{ c connection }
type cursor struct {
	s     int32
	names []string
}
type result struct{ id, count int64 }

func (r result) LastInsertId() (int64, error) { return r.id, nil }
func (r result) RowsAffected() (int64, error) { return r.count, nil }

func sqlError(code int32) error {
	if code == 0 {
		return nil
	}
	if code&0xff == 7 {
		return inbox.ErrStorageMemory
	}
	return fmt.Errorf("SQLite error %d", code)
}
func (ctrDriver) Open(string) (driver.Conn, error) {
	if err := sqlError(dbopen()); err != nil {
		return nil, err
	}
	return connection{}, nil
}
func (connection) Close() error { return sqlError(dbclose()) }
func (connection) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("explicit prepared statements unsupported")
}
func (c connection) Begin() (driver.Tx, error) {
	_, err := c.ExecContext(context.Background(), "BEGIN", nil)
	return transaction{c}, err
}
func (t transaction) Commit() error {
	_, err := t.c.ExecContext(context.Background(), "COMMIT", nil)
	if err != nil {
		// database/sql considers the Tx finished even if SQLite kept it open.
		// SQLite may already have rolled back after an allocation failure.
		_, _ = t.c.ExecContext(context.Background(), "ROLLBACK", nil)
	}
	return err
}
func (t transaction) Rollback() error {
	_, err := t.c.ExecContext(context.Background(), "ROLLBACK", nil)
	return err
}
func bindings(s int32, args []driver.NamedValue) error {
	for _, a := range args {
		var kind int32
		var n int64
		var data *byte
		var size int
		switch v := a.Value.(type) {
		case nil:
			kind = 5
		case int64:
			kind = 1
			n = v
		case bool:
			kind = 1
			if v {
				n = 1
			}
		case []byte:
			kind = 4
			data, size = unsafe.SliceData(v), len(v)
			if v == nil {
				kind = 5
			}
		case string:
			kind = 3
			data, size = unsafe.StringData(v), len(v)
		case time.Time:
			kind = 3
			text := v.Format(time.RFC3339Nano)
			data, size = unsafe.StringData(text), len(text)
		default:
			return fmt.Errorf("unsupported SQLite value %T", v)
		}
		if err := sqlError(bind(s, int32(a.Ordinal), kind, n, data, uint32(size))); err != nil {
			return err
		}
	}
	return nil
}
func (connection) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	for len(q) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var used uint32
		s := prepare(unsafe.StringData(q), uint32(len(q)), &used)
		if s < 0 {
			return nil, sqlError(-s)
		}
		if used == 0 {
			return nil, errors.New("SQLite consumed no SQL")
		}
		q = q[used:]
		if s == 0 {
			continue
		}
		err := bindings(s, args)
		if err == nil {
			rc := step(s)
			for rc == 100 {
				rc = step(s)
			}
			if rc != 101 {
				err = sqlError(rc)
			}
		}
		closeErr := sqlError(finalize(s))
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
	}
	return result{lastid(), int64(changes())}, nil
}
func columnBytes(s, i, kind int32) ([]byte, error) {
	n := colbytes(s, i, kind, nil, 0)
	if n < 0 || n > 4<<20 {
		return nil, errors.New("SQLite column exceeds console memory budget")
	}
	b := make([]byte, n)
	if n > 0 && colbytes(s, i, kind, unsafe.SliceData(b), uint32(n)) != n {
		return nil, errors.New("SQLite column read failed")
	}
	return b, nil
}
func (connection) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var used uint32
	s := prepare(unsafe.StringData(q), uint32(len(q)), &used)
	if s < 0 {
		return nil, sqlError(-s)
	}
	if s == 0 {
		return nil, errors.New("SQLite query contains no statement")
	}
	if err := bindings(s, args); err != nil {
		finalize(s)
		return nil, err
	}
	r := &cursor{s: s, names: make([]string, columns(s))}
	for i := range r.names {
		b, err := columnBytes(s, int32(i), 0)
		if err != nil {
			r.Close()
			return nil, err
		}
		r.names[i] = string(b)
	}
	return r, nil
}
func (r *cursor) Columns() []string { return r.names }
func (r *cursor) Close() error      { return sqlError(finalize(r.s)) }
func (r *cursor) Next(dest []driver.Value) error {
	rc := step(r.s)
	if rc == 101 {
		return io.EOF
	}
	if rc != 100 {
		return sqlError(rc)
	}
	for i := range dest {
		k := coltype(r.s, int32(i))
		switch k {
		case 1:
			dest[i] = colint(r.s, int32(i))
		case 3, 4:
			b, err := columnBytes(r.s, int32(i), k)
			if err != nil {
				return err
			}
			if k == 3 {
				dest[i] = string(b)
			} else {
				dest[i] = b
			}
		case 5:
			dest[i] = nil
		default:
			return errors.New("unsupported SQLite column type")
		}
	}
	return nil
}
func init() { sql.Register("ctr-sqlite", ctrDriver{}) }

// Copy the bounded SQLite blob straight into the inactive view, without a
// temporary driver buffer and a second database/sql copy.
func loadViewPreview(ctx context.Context, s inbox.Store, key inbox.MediaKey, view []byte, slot int) error {
	if len(view) != inbox.ViewPhotoSize || slot < 0 || slot >= inbox.ViewMediaSlots {
		return errors.New("invalid preview slot")
	}
	at := inbox.ViewAvatarSize + slot*inbox.MediaStride
	view[at] = 0
	conn, err := s.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(raw any) error {
		c, ok := raw.(connection)
		if !ok {
			return errors.New("expected console SQLite driver")
		}
		rows, err := c.QueryContext(ctx, inbox.CachedPreviewQuery, []driver.NamedValue{
			{Ordinal: 1, Value: s.Account},
			{Ordinal: 2, Value: key.JID},
			{Ordinal: 3, Value: key.ID},
			{Ordinal: 4, Value: int64(inbox.PreviewBytes)},
			{Ordinal: 5, Value: int64(inbox.AvatarStride - 1)},
		})
		if err != nil {
			return err
		}
		defer rows.Close()
		stmt := rows.(*cursor).s
		if rc := step(stmt); rc != 100 {
			if rc == 101 {
				return sql.ErrNoRows
			}
			return sqlError(rc)
		}
		n := colbytes(stmt, 0, 4, nil, 0)
		if n != inbox.PreviewBytes && n != inbox.AvatarStride-1 {
			return errors.New("unexpected preview size")
		}
		pixels := view[at+1 : at+1+int(n)]
		if colbytes(stmt, 0, 4, unsafe.SliceData(pixels), uint32(n)) != n {
			return errors.New("preview read failed")
		}
		inbox.PutViewMedia(view, slot, pixels)
		return nil
	})
}

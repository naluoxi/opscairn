// Package jdbcworker owns the local JDBC subprocess protocol. It has no HTTP or
// AI entry point. Callers must authorize, seal and audit every operation.
package jdbcworker

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"
)

const (
	protocolVersion  = 7
	maxRequestBytes  = 4 * 1024 * 1024
	maxResponseBytes = 2 * 1024 * 1024
	maxSQLBytes      = 64 * 1024
	maxRows          = 500
	maxCellBytes     = 64 * 1024
	maxResultBytes   = 2 * 1024 * 1024
)

const (
	opReady byte = iota + 1
	opOpen
	opExecute
	opBegin
	opCommit
	opRollback
	opClose
	opCancel
	opAbort
	opRetire
	opLoad
	opFetch
	opCloseCursor
	opIdle
)

var (
	ErrProtocol    = errors.New("invalid JDBC worker protocol")
	ErrUnavailable = errors.New("JDBC runtime unavailable")
	ErrLost        = errors.New("JDBC worker lost; dispatched outcome may be unknown")
	ErrConflict    = errors.New("JDBC connection revision conflict")
)

type Limits struct {
	Rows        int
	CellBytes   int
	ResultBytes int
}

func (l Limits) normalized() (Limits, error) {
	if l == (Limits{}) {
		l = Limits{maxRows, maxCellBytes, maxResultBytes}
	}
	if l.Rows < 1 || l.Rows > maxRows || l.CellBytes < 1 || l.CellBytes > maxCellBytes || l.ResultBytes < 1024 || l.ResultBytes > maxResultBytes {
		return l, ErrProtocol
	}
	return l, nil
}

// LongText and LongBinary select JDBC streaming bind APIs. Input frames remain
// bounded separately from output values; these do not permit unbounded reads.
type Parameter struct {
	Kind    byte
	Data    []byte
	Integer int64
}

const (
	Null byte = iota
	Text
	Binary
	Integer
	LongText
	LongBinary
)

type Cell struct {
	Kind      byte   `json:"kind"`
	Data      []byte `json:"data,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	ReadError bool   `json:"read_error,omitempty"`
}

type Column struct {
	Name         string `json:"name"`
	Type         string `json:"type"`
	SourceSchema string `json:"-"`
	SourceTable  string `json:"-"`
	SourceColumn string `json:"-"`
}

type Result struct {
	// Dispatched is confirmed only when Known is true. Unknown outcomes must
	// never be inferred unexecuted from its zero value.
	Dispatched       bool     `json:"dispatched"`
	Code             string   `json:"code"`
	VendorCode       int32    `json:"vendor_code,omitempty"`
	SQLState         string   `json:"sql_state,omitempty"`
	Message          string   `json:"message,omitempty"`
	Severity         string   `json:"severity,omitempty"`
	Detail           string   `json:"detail,omitempty"`
	Hint             string   `json:"hint,omitempty"`
	Position         int32    `json:"position,omitempty"`
	Known            bool     `json:"known"`
	Manual           bool     `json:"manual_mode"`
	Affected         int64    `json:"affected"`
	Cursor           uint64   `json:"-"`
	CursorPage       uint64   `json:"-"`
	TransactionState string   `json:"transaction_state,omitempty"`
	Columns          []Column `json:"columns,omitempty"`
	Rows             [][]Cell `json:"rows,omitempty"`
	MoreRows         bool     `json:"more_rows,omitempty"`
	Revision         uint64   `json:"revision"`
	Handle           uint64   `json:"-"`
}

// Failure retains typed native diagnostics. Never log its request or credentials.
type Failure struct{ Result Result }

func (e *Failure) Error() string {
	return fmt.Sprintf("%s (vendor=%d)", e.Result.Code, e.Result.VendorCode)
}

func (r Result) failure() error {
	switch r.Code {
	case "ok", "jdbc_cancel_requested", "jdbc_cancel_finished":
		return nil
	case "jdbc_conflict":
		return ErrConflict
	case "jdbc_connection_lost":
		return ErrLost
	default:
		return &Failure{Result: r}
	}
}

type wireHeader struct {
	Generation [16]byte
	ID         uint64
	Operation  byte
	Handle     uint64
	Revision   uint64
}

type encoder struct {
	bytes.Buffer
	err error
}

func (e *encoder) value(v any) {
	if e.err == nil {
		e.err = binary.Write(&e.Buffer, binary.BigEndian, v)
	}
}
func (e *encoder) data(v []byte) {
	e.value(uint32(len(v)))
	if e.err == nil {
		_, e.err = e.Write(v)
	}
}
func (e *encoder) text(v string) { e.data([]byte(v)) }
func (e *encoder) header(h wireHeader) {
	e.value(uint32(0x4f434a57))
	e.value(uint16(protocolVersion))
	e.value(h.Generation)
	e.value(h.ID)
	e.value(h.Operation)
	e.value(h.Handle)
	e.value(h.Revision)
}

type decoder struct {
	*bytes.Reader
	err error
}

func (d *decoder) value(v any) {
	if d.err == nil {
		d.err = binary.Read(d.Reader, binary.BigEndian, v)
	}
}
func (d *decoder) data(max int) []byte {
	var n uint32
	d.value(&n)
	if d.err != nil {
		return nil
	}
	if n > uint32(max) || int(n) > d.Len() {
		d.err = ErrProtocol
		return nil
	}
	v := make([]byte, int(n))
	_, d.err = io.ReadFull(d.Reader, v)
	return v
}
func (d *decoder) text(max int) string {
	v := d.data(max)
	if d.err == nil && !utf8.Valid(v) {
		d.err = ErrProtocol
	}
	return string(v)
}
func (d *decoder) header() wireHeader {
	var magic uint32
	var version uint16
	var h wireHeader
	d.value(&magic)
	d.value(&version)
	d.value(&h.Generation)
	d.value(&h.ID)
	d.value(&h.Operation)
	d.value(&h.Handle)
	d.value(&h.Revision)
	if magic != 0x4f434a57 || version != protocolVersion {
		d.err = ErrProtocol
	}
	return h
}

func readFrame(r io.Reader) ([]byte, error) {
	var n uint32
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return nil, err
	}
	if n < 47 || n > maxResponseBytes {
		return nil, ErrProtocol
	}
	data := make([]byte, int(n))
	_, err := io.ReadFull(r, data)
	return data, err
}

func decodeResult(d *decoder, h wireHeader) Result {
	r := Result{Handle: h.Handle, Revision: h.Revision}
	r.Code = d.text(64)
	d.value(&r.Known)
	d.value(&r.Dispatched)
	d.value(&r.Manual)
	d.value(&r.MoreRows)
	d.value(&r.VendorCode)
	r.SQLState = d.text(16)
	r.Message = d.text(maxCellBytes)
	r.Severity = d.text(maxCellBytes)
	r.Detail = d.text(maxCellBytes)
	r.Hint = d.text(maxCellBytes)
	d.value(&r.Position)
	d.value(&r.Affected)
	d.value(&r.Cursor)
	d.value(&r.CursorPage)
	r.TransactionState = d.text(16)
	var columns, rows uint32
	d.value(&columns)
	if columns > 4096 {
		d.err = ErrProtocol
		return r
	}
	for i := uint32(0); i < columns && d.err == nil; i++ {
		r.Columns = append(r.Columns, Column{
			Name: d.text(1024), Type: d.text(256),
			SourceSchema: d.text(1024), SourceTable: d.text(1024), SourceColumn: d.text(1024),
		})
	}
	d.value(&rows)
	if rows > maxRows {
		d.err = ErrProtocol
		return r
	}
	for i := uint32(0); i < rows && d.err == nil; i++ {
		row := make([]Cell, int(columns))
		for j := range row {
			d.value(&row[j].Kind)
			d.value(&row[j].Truncated)
			d.value(&row[j].ReadError)
			row[j].Data = d.data(maxCellBytes)
			if row[j].Kind > Binary || row[j].Kind == Null && len(row[j].Data) > 0 || row[j].Kind == Text && !utf8.Valid(row[j].Data) {
				d.err = ErrProtocol
			}
		}
		r.Rows = append(r.Rows, row)
	}
	if d.Len() != 0 {
		d.err = ErrProtocol
	}
	return r
}

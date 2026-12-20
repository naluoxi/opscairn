package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// Each collector reads all four tables serially, reusing its reader across samples.
type connectionCounter struct {
	reader *bufio.Reader
}

func (c *connectionCounter) count(ctx context.Context, protocol string) *uint32 {
	return c.procConnectionCount(ctx, "/proc/net", protocol)
}

func (c *connectionCounter) procConnectionCount(ctx context.Context, dir, protocol string) *uint32 {
	var total uint32
	for _, name := range []string{protocol, protocol + "6"} {
		if ctx.Err() != nil {
			return nil
		}
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			// An IPv4-only kernel has no IPv6 tables. A denied or partially
			// missing table on an IPv6 host must not become a smaller count.
			if name != protocol && errors.Is(err, os.ErrNotExist) {
				if _, err := os.Stat(filepath.Join(dir, "if_inet6")); errors.Is(err, os.ErrNotExist) {
					return &total
				}
			}
			return nil
		}
		rows, err := c.countSocketRows(ctx, f)
		f.Close()
		if err != nil {
			return nil
		}
		total += rows
	}
	return &total
}

// Count each nonempty row after the header, including listeners and TIME_WAIT.
// ReadSlice keeps storage bounded even for tables with very long rows.
func (c *connectionCounter) countSocketRows(ctx context.Context, table io.Reader) (uint32, error) {
	if c.reader == nil {
		c.reader = bufio.NewReaderSize(table, 16*1024)
	} else {
		c.reader.Reset(table)
	}
	var count uint32
	header, nonempty := true, false
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		part, err := c.reader.ReadSlice('\n')
		nonempty = nonempty || len(bytes.TrimSpace(part)) != 0
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil && err != io.EOF {
			return 0, err
		}
		if header {
			if !nonempty {
				return 0, io.ErrUnexpectedEOF
			}
			header = false
		} else if nonempty {
			count++
		}
		if err == io.EOF {
			return count, nil
		}
		nonempty = false
	}
}

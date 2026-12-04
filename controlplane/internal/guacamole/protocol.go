// Package guacamole handles the bounded Guacamole wire protocol. Connection
// parameters are generated only by the server, never forwarded from a browser.
package guacamole

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

var ErrProtocol = errors.New("invalid_guacamole_protocol")

const MaxInstruction = 2 << 20

type Instruction []string

type Reader struct{ input *bufio.Reader }

func NewReader(r io.Reader) *Reader { return &Reader{bufio.NewReader(r)} }

func (r *Reader) Read() (Instruction, error) {
	var values Instruction
	total := 0
	for len(values) < 160 {
		n, digits := 0, 0
		for {
			b, err := r.input.ReadByte()
			if err != nil {
				return nil, err
			}
			total++
			if b == '.' && digits > 0 {
				break
			}
			if b < '0' || b > '9' || digits >= 8 {
				return nil, ErrProtocol
			}
			n = n*10 + int(b-'0')
			digits++
			if n > MaxInstruction {
				return nil, ErrProtocol
			}
		}
		var value strings.Builder
		for i := 0; i < n; i++ {
			ch, bytes, err := r.input.ReadRune()
			if err != nil {
				return nil, err
			}
			total += bytes
			if (ch == utf8.RuneError && bytes == 1) || total > MaxInstruction {
				return nil, ErrProtocol
			}
			value.WriteRune(ch)
		}
		values = append(values, value.String())
		b, err := r.input.ReadByte()
		if err != nil {
			return nil, err
		}
		if b == ';' && values[0] != "" {
			return values, nil
		}
		// The empty opcode is reserved by WebSocketTunnel for its own ping/UUID.
		if b == ';' && values[0] == "" && (len(values) == 2 || (len(values) == 3 && values[1] == "ping")) {
			return values, nil
		}
		if b != ',' {
			return nil, ErrProtocol
		}
	}
	return nil, ErrProtocol
}

func Write(w io.Writer, values ...string) error {
	if len(values) == 0 || len(values) > 160 {
		return ErrProtocol
	}
	var out strings.Builder
	for i, value := range values {
		if !utf8.ValidString(value) {
			return ErrProtocol
		}
		if i > 0 {
			out.WriteByte(',')
		}
		fmt.Fprintf(&out, "%d.%s", utf8.RuneCountInString(value), value)
		if out.Len() > MaxInstruction {
			return ErrProtocol
		}
	}
	out.WriteByte(';')
	_, err := io.WriteString(w, out.String())
	return err
}

// ClientFilter excludes connection changes, files, arbitrary pipes and dynamic
// arguments. Only display input and a bounded plain-text clipboard may pass.
type ClientFilter struct {
	clipboard map[string]int
}

func (f *ClientFilter) Validate(in Instruction) error {
	if len(in) == 0 {
		return ErrProtocol
	}
	number := func(i int, max int64) bool {
		if i >= len(in) {
			return false
		}
		n, err := strconv.ParseInt(in[i], 10, 64)
		return err == nil && n >= 0 && n <= max
	}
	valid := false
	switch in[0] {
	case "key":
		valid = len(in) == 3 && number(1, 0xffffffff) && number(2, 1)
	case "mouse":
		valid = len(in) == 4 && number(1, 16384) && number(2, 16384) && number(3, 31)
	case "size":
		valid = (len(in) == 3 || len(in) == 4) && number(1, 7680) && number(2, 4320) && in[1] != "0" && in[2] != "0"
		if len(in) == 4 {
			valid = valid && number(3, 300)
		}
	case "sync":
		valid = (len(in) == 2 || len(in) == 3) && number(1, 1<<62)
		if len(in) == 3 {
			valid = valid && number(2, 1<<62)
		}
	case "ack":
		valid = len(in) == 4 && number(1, 255) && len(in[2]) <= 256 && number(3, 0xffff)
	case "clipboard":
		valid = len(in) == 3 && number(1, 255) && in[2] == "text/plain" && len(f.clipboard) == 0
		if valid {
			f.clipboard = map[string]int{in[1]: 0}
		}
	case "blob":
		if len(in) != 3 {
			return ErrProtocol
		}
		used, ok := f.clipboard[in[1]]
		data, err := base64.StdEncoding.DecodeString(in[2])
		valid = ok && err == nil && used+len(data) <= 256<<10
		if valid {
			f.clipboard[in[1]] += len(data)
		}
	case "end":
		if len(in) == 2 {
			_, valid = f.clipboard[in[1]]
			delete(f.clipboard, in[1])
		}
	case "nop", "disconnect":
		valid = len(in) == 1
	case "":
		valid = len(in) == 3 && in[1] == "ping" && number(2, 1<<62)
	}
	if !valid {
		return ErrProtocol
	}
	return nil
}

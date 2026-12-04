package guacamole

import (
	"errors"
	"io"
	"slices"
	"strings"
)

var ErrConnection = errors.New("rdp_connection_failed")

// Handshake runs before the browser is connected. It never accepts a browser's
// select/connect/argv, and never returns the argument list or credentials.
func Handshake(stream io.ReadWriter, params map[string]string) (*Reader, error) {
	if err := Write(stream, "select", "rdp"); err != nil {
		return nil, err
	}
	reader := NewReader(stream)
	args, err := reader.Read()
	if err != nil || len(args) < 3 || args[0] != "args" || !strings.HasPrefix(args[1], "VERSION_") {
		return nil, ErrProtocol
	}
	if params["cert-fingerprints"] == "" || !slices.Contains(args[2:], "cert-fingerprints") {
		return nil, ErrCertificate
	}
	for _, values := range []Instruction{{"size", "1280", "800", "96"}, {"audio"}, {"video"}, {"image", "image/png", "image/jpeg"}} {
		if err := Write(stream, values...); err != nil {
			return nil, err
		}
	}
	connect := Instruction{"connect", "VERSION_1_5_0"}
	for _, name := range args[2:] {
		connect = append(connect, params[name])
	}
	if err := Write(stream, connect...); err != nil {
		return nil, err
	}
	for i := range connect {
		connect[i] = ""
	}
	for {
		in, err := reader.Read()
		if err != nil {
			return nil, err
		}
		if in[0] == "error" || in[0] == "required" {
			return nil, connectionError(in)
		}
		if in[0] == "ready" {
			return reader, nil
		}
	}
}

var ErrCertificate = errors.New("rdp_certificate_untrusted")
var ErrAuthentication = errors.New("rdp_authentication_failed")

func connectionError(in Instruction) error {
	if len(in) > 1 && strings.HasPrefix(in[1], "SSL/TLS connection failed") {
		return ErrCertificate
	}
	if len(in) > 2 && (in[2] == "769" || in[2] == "771") {
		return ErrAuthentication
	}
	return ErrConnection
}

// AwaitDisplay distinguishes guacd's protocol-ready message from a completed RDP
// authentication. Buffer only the first bounded display frame for the browser.
func AwaitDisplay(reader *Reader) ([]Instruction, error) {
	var frame []Instruction
	bytes, display := 0, false
	for len(frame) < 4096 {
		in, err := reader.Read()
		if err != nil {
			return nil, err
		}
		if in[0] == "error" || in[0] == "required" {
			return nil, connectionError(in)
		}
		for _, value := range in {
			bytes += len(value)
		}
		if bytes > 4<<20 {
			return nil, ErrProtocol
		}
		frame = append(frame, in)
		switch in[0] {
		case "img", "png", "jpeg", "webp", "rect", "cfill":
			display = true
		case "sync":
			if display {
				return frame, nil
			}
		}
	}
	return nil, ErrProtocol
}

func ErrorCode(err error) string {
	switch {
	case errors.Is(err, ErrCertificate):
		return "certificate_untrusted"
	case errors.Is(err, ErrAuthentication):
		return "authentication_failed"
	case errors.Is(err, ErrProtocol):
		return "protocol_error"
	default:
		return "connection_failed"
	}
}

func UserMessage(err error) string {
	switch ErrorCode(err) {
	case "certificate_untrusted":
		return "RDP 服务器身份发生变化，请联系管理员核对后确认。"
	case "authentication_failed":
		return "RDP 认证失败，请管理员检查连接账号。"
	default:
		return "RDP 连接失败，请检查权限、目标和桥接服务。"
	}
}

package guacamole

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net"
	"time"
)

// ProbeCertificate negotiates RDP TLS only. It never sends NLA credentials or
// authenticates a user. The subsequent guacd connection still checks this pin.
func ProbeCertificate(ctx context.Context, conn net.Conn) (string, error) {
	defer conn.Close()
	deadline := time.Now().Add(10 * time.Second)
	if end, ok := ctx.Deadline(); ok && end.Before(deadline) {
		deadline = end
	}
	if conn.SetDeadline(deadline) != nil {
		return "", ErrConnection
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	request := []byte{3, 0, 0, 19, 14, 0xe0, 0, 0, 0, 0, 0, 1, 0, 8, 0, 11, 0, 0, 0}
	if _, err := conn.Write(request); err != nil {
		return "", ErrConnection
	}
	header := make([]byte, 4)
	if _, err := io.ReadFull(conn, header); err != nil || header[0] != 3 || header[1] != 0 {
		return "", ErrProtocol
	}
	length := int(binary.BigEndian.Uint16(header[2:]))
	if length < 19 || length > 256 {
		return "", ErrProtocol
	}
	response := make([]byte, length-4)
	if _, err := io.ReadFull(conn, response); err != nil || response[1] != 0xd0 {
		return "", ErrProtocol
	}
	negotiation := response[len(response)-8:]
	protocol := binary.LittleEndian.Uint32(negotiation[4:])
	if negotiation[0] != 2 || binary.LittleEndian.Uint16(negotiation[2:]) != 8 || (protocol != 1 && protocol != 2 && protocol != 8) {
		return "", ErrCertificate
	}
	// TOFU deliberately observes an untrusted certificate without sending secrets.
	client := tls.Client(conn, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12})
	if client.HandshakeContext(ctx) != nil || len(client.ConnectionState().PeerCertificates) == 0 {
		return "", ErrCertificate
	}
	sum := sha256.Sum256(client.ConnectionState().PeerCertificates[0].Raw)
	return hex.EncodeToString(sum[:]), nil
}

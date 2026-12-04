package personalspace

import (
	"encoding/binary"
	"io"
	"net"
	"time"
)

// A disconnected CIFS mount can stall path lookup while the kernel waits for
// TCP to reconnect. Answer only an unauthenticated SMB2 NEGOTIATE, with an
// error. No session is created and no bytes reach the Owner.
func rejectCIFSReconnect(conn net.Conn) {
	const (
		headerSize     = 64
		negotiateSize  = 36
		errorSize      = 9
		statusRejected = 0xc00000bb // STATUS_NOT_SUPPORTED
	)
	var request [4 + headerSize]byte
	var response [4 + headerSize + errorSize]byte
	binary.BigEndian.PutUint32(response[:4], headerSize+errorSize)
	copy(response[4:8], "\xfeSMB")
	binary.LittleEndian.PutUint16(response[8:10], headerSize)
	binary.LittleEndian.PutUint32(response[12:16], statusRejected)
	binary.LittleEndian.PutUint16(response[18:20], 1) // CreditResponse
	binary.LittleEndian.PutUint32(response[20:24], 1) // SMB2_FLAGS_SERVER_TO_REDIR
	binary.LittleEndian.PutUint16(response[68:70], errorSize)
	for {
		if conn.SetDeadline(time.Now().Add(30*time.Second)) != nil {
			return
		}
		if _, err := io.ReadFull(conn, request[:]); err != nil {
			return
		}
		size := binary.BigEndian.Uint32(request[:4])
		header := request[4:]
		if size < headerSize+negotiateSize || size > 64*1024 ||
			string(header[:4]) != "\xfeSMB" ||
			binary.LittleEndian.Uint16(header[4:6]) != headerSize ||
			binary.LittleEndian.Uint16(header[12:14]) != 0 || // SMB2 NEGOTIATE
			binary.LittleEndian.Uint32(header[16:20]) != 0 || // Flags
			binary.LittleEndian.Uint32(header[20:24]) != 0 { // NextCommand
			return
		}
		if _, err := io.CopyN(io.Discard, conn, int64(size-headerSize)); err != nil {
			return
		}
		copy(response[28:36], header[24:32]) // MessageId
		if _, err := conn.Write(response[:]); err != nil {
			return
		}
	}
}

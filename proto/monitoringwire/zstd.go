// Package monitoringwire encodes negotiated, independent monitoring messages.
package monitoringwire

import (
	"errors"
	"sync"

	"github.com/klauspost/compress/zstd"
)

const (
	Capability     = "monitoring-zstd-v1"
	MinBytes       = 1 << 10
	MaxMetricBytes = 4 << 20 // gRPC receive limit for the complete AgentMessage.
	windowSize     = 128 << 10
)

// EncodeAll and DecodeAll support concurrent use. Share their bounded scratch
// space across connections and only initialize the direction actually used.
var encoder = sync.OnceValues(func() (*zstd.Encoder, error) {
	return zstd.NewWriter(nil,
		zstd.WithEncoderConcurrency(1),
		zstd.WithEncoderLevel(zstd.SpeedFastest),
		zstd.WithWindowSize(windowSize),
		zstd.WithLowerEncoderMem(true))
})

var decoder = sync.OnceValues(func() (*zstd.Decoder, error) {
	return zstd.NewReader(nil,
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxMemory(MaxMetricBytes),
		zstd.WithDecoderMaxWindow(windowSize),
		zstd.WithDecodeAllCapLimit(true))
})

// Compress returns an owned frame, or nil to send the original message.
func Compress(src []byte) []byte {
	if len(src) < MinBytes || len(src) > MaxMetricBytes {
		return nil
	}
	enc, err := encoder()
	if err != nil {
		return nil
	}
	// Most compressed reports fit in 2 KiB, even for hosts with many NICs.
	frame := enc.EncodeAll(src, make([]byte, 0, min(len(src), 2<<10)))
	if len(frame)*10 > len(src)*9 {
		return nil
	}
	return frame
}

var errInvalidFrame = errors.New("invalid monitoring zstd frame")

// Decompress limits both the wire bytes and the original payload. EncodeAll
// includes a content size, so a small report need not reserve the entire limit.
func Decompress(data []byte, limit int) ([]byte, error) {
	if limit <= 0 || limit > MaxMetricBytes || len(data) > limit {
		return nil, errInvalidFrame
	}
	var h zstd.Header
	blocks, err := h.DecodeAndStrip(data)
	if err != nil || !h.HasFCS || h.FrameContentSize == 0 || h.FrameContentSize > uint64(limit) ||
		h.WindowSize > windowSize || (h.SingleSegment && h.FrameContentSize > windowSize) ||
		!singleFrame(blocks, h.HasCheckSum) {
		return nil, errInvalidFrame
	}
	dec, err := decoder()
	if err != nil {
		return nil, err
	}
	out, err := dec.DecodeAll(data, make([]byte, 0, int(h.FrameContentSize)))
	if err != nil {
		return nil, err
	}
	return out, nil
}

// DecodeAll accepts concatenated and skippable frames. Walk the three-byte
// block headers (RFC 8878 §3.1.1.2) to require exactly one frame on the wire.
func singleFrame(blocks []byte, checksum bool) bool {
	for len(blocks) >= 3 {
		header := int(blocks[0]) | int(blocks[1])<<8 | int(blocks[2])<<16
		size := header >> 3
		if (header>>1)&3 == 1 { // RLE stores just one byte.
			size = 1
		}
		if size > len(blocks)-3 {
			return false
		}
		blocks = blocks[3+size:]
		if header&1 != 0 {
			if checksum {
				return len(blocks) == 4
			}
			return len(blocks) == 0
		}
	}
	return false
}

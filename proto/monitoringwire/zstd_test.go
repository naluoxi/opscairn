package monitoringwire

import (
	"bytes"
	"math/rand/v2"
	"strconv"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestCompressionSelection(t *testing.T) {
	if Compress(make([]byte, MinBytes-1)) != nil || Compress(make([]byte, MaxMetricBytes+1)) != nil {
		t.Fatal("compressed an out-of-range message")
	}
	// A short repetitive prefix saves a few bytes but falls short of 10%.
	mixed := make([]byte, 4096)
	rand.NewChaCha8([32]byte{}).Read(mixed[256:])
	enc, err := encoder()
	if err != nil {
		t.Fatal(err)
	}
	if n := len(enc.EncodeAll(mixed, nil)); n >= len(mixed) || n*10 <= len(mixed)*9 {
		t.Fatalf("expected marginal compression, got %d bytes", n)
	}
	if Compress(mixed) != nil {
		t.Fatal("sent a frame with less than 10% savings")
	}
	for _, n := range []int{MinBytes, windowSize, windowSize + 1, 1 << 20, MaxMetricBytes} {
		src := bytes.Repeat([]byte("eth0"), (n+3)/4)[:n]
		frame := Compress(src)
		plain, err := Decompress(frame, n)
		if err != nil || !bytes.Equal(src, plain) {
			t.Fatalf("%d-byte round trip: %v", n, err)
		}
		if _, err := Decompress(frame, n-1); err == nil {
			t.Fatalf("accepted %d bytes beyond decoded limit", n)
		}
	}
}

func TestInvalidFrames(t *testing.T) {
	src := bytes.Repeat([]byte("smart"), 512)
	frame := Compress(src)
	corrupt := bytes.Clone(frame)
	corrupt[len(corrupt)-1] ^= 1
	skip := []byte{0x50, 0x2a, 0x4d, 0x18, 0, 0, 0, 0}
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithWindowSize(2*windowSize))
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	for name, data := range map[string][]byte{
		"empty":         nil,
		"not zstd":      src,
		"bad checksum":  corrupt,
		"truncated":     frame[:len(frame)-1],
		"trailing byte": append(bytes.Clone(frame), 0),
		"trailing skip": append(bytes.Clone(frame), skip...),
		"leading skip":  append(bytes.Clone(skip), frame...),
		"two frames":    append(bytes.Clone(frame), frame...),
		"zero length":   enc.EncodeAll(nil, nil),
		"large segment": enc.EncodeAll(make([]byte, 2*windowSize), nil),
		"large window":  enc.EncodeAll(make([]byte, 3*windowSize), nil),
	} {
		if out, err := Decompress(data, MaxMetricBytes); err == nil || out != nil {
			t.Errorf("%s: returned %d bytes with error %v", name, len(out), err)
		}
	}
	for _, limit := range []int{-1, 0, len(frame) - 1, MaxMetricBytes + 1} {
		if out, err := Decompress(frame, limit); err == nil || out != nil {
			t.Fatalf("limit %d: expected rejection", limit)
		}
	}
}

func TestDeclaredFrameSize(t *testing.T) {
	var h zstd.Header
	blocks, err := h.DecodeAndStrip(Compress(bytes.Repeat([]byte("abcd"), 1024)))
	if err != nil {
		t.Fatal(err)
	}
	h.SingleSegment, h.WindowSize = false, windowSize
	for _, n := range []uint64{0, 1024, 4097, MaxMetricBytes + 1, ^uint64(0)} {
		h.FrameContentSize = n
		header, err := h.AppendTo(nil)
		if err != nil {
			t.Fatal(err)
		}
		if out, err := Decompress(append(header, blocks...), MaxMetricBytes); err == nil || out != nil {
			t.Fatalf("accepted invalid content size %d", n)
		}
	}
}

func TestIndependentFrames(t *testing.T) {
	for i := range 8 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			src := bytes.Repeat([]byte{byte(i)}, 2048)
			frozen := Compress(src)
			for j := range 32 {
				src[0] = byte(j)
				if out, err := Decompress(Compress(src), len(src)); err != nil || !bytes.Equal(out, src) {
					t.Fatalf("concurrent round trip: %v", err)
				}
			}
			src[0] = byte(i)
			if out, err := Decompress(frozen, len(src)); err != nil || !bytes.Equal(out, src) {
				t.Fatalf("queued frame changed after reuse: %v", err)
			}
		})
	}
}

func FuzzDecompress(f *testing.F) {
	f.Add(Compress(bytes.Repeat([]byte("net"), 512)))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		out, err := Decompress(data, 4096)
		if err == nil && (len(out) == 0 || len(out) > 4096) || err != nil && out != nil {
			t.Fatalf("unexpected decode result: %d bytes, %v", len(out), err)
		}
	})
}

package auth

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"testing"
)

func appearanceTestPNG(t *testing.T, width, height int, transparent bool) []byte {
	t.Helper()
	picture := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			alpha := uint8(255)
			if transparent && x == 0 {
				alpha = 64
			}
			picture.SetNRGBA(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: 80, A: alpha})
		}
	}
	var output bytes.Buffer
	if err := png.Encode(&output, picture); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func appearanceTestPNGChunk(kind string, payload []byte) []byte {
	chunk := make([]byte, len(payload)+12)
	binary.BigEndian.PutUint32(chunk[:4], uint32(len(payload)))
	copy(chunk[4:8], kind)
	copy(chunk[8:], payload)
	binary.BigEndian.PutUint32(chunk[len(chunk)-4:], crc32.ChecksumIEEE(chunk[4:len(chunk)-4]))
	return chunk
}

func appearanceTestRIFF(chunks ...[]byte) []byte {
	output := []byte("RIFF\x00\x00\x00\x00WEBP")
	for _, chunk := range chunks {
		output = append(output, chunk...)
	}
	binary.LittleEndian.PutUint32(output[4:8], uint32(len(output)-8))
	return output
}

func appearanceTestWebPChunk(kind string, payload []byte) []byte {
	chunk := make([]byte, 8+len(payload)+len(payload)%2)
	copy(chunk[:4], kind)
	binary.LittleEndian.PutUint32(chunk[4:8], uint32(len(payload)))
	copy(chunk[8:], payload)
	return chunk
}

func TestAppearanceImageFormatsAndResize(t *testing.T) {
	// Generated 2x3 single-color lossless WebP fixtures, opaque and transparent.
	for _, input := range []struct {
		data      string
		mediaType string
	}{
		{"UklGRh4AAABXRUJQVlA4TBEAAAAvAYAAAAdQmVJUq/+BiOh/AAA=", "image/jpeg"},
		{"UklGRh4AAABXRUJQVlA4TBEAAAAvAYAAEAdQmVJUq2CBiOh/AAA=", "image/png"},
	} {
		raw, err := base64.StdEncoding.DecodeString(input.data)
		if err != nil {
			t.Fatal(err)
		}
		output, err := normalizeAppearanceImage("page", raw)
		if err != nil || output.MediaType != input.mediaType || output.Width != 2 || output.Height != 3 {
			t.Fatalf("WebP normalization: %+v %v", output, err)
		}
		if _, _, err := image.Decode(bytes.NewReader(output.Data)); err != nil {
			t.Fatalf("normalized WebP output did not decode: %v", err)
		}
	}
	for _, slot := range []string{"avatar", "page", "workspace", "terminal"} {
		for _, transparent := range []bool{false, true} {
			output, err := normalizeAppearanceImage(slot, appearanceTestPNG(t, 16, 10, transparent))
			want := "image/jpeg"
			if slot == "avatar" || transparent {
				want = "image/png"
			}
			if err != nil || output.MediaType != want || output.Width != 16 || output.Height != 10 {
				t.Fatalf("%s transparency=%v: %+v %v", slot, transparent, output, err)
			}
			picture, format, err := image.Decode(bytes.NewReader(output.Data))
			if err != nil || "image/"+format != want || picture.Bounds().Dx() != output.Width || picture.Bounds().Dy() != output.Height {
				t.Fatalf("encoded output dimensions/format: %s %v", format, err)
			}
		}
	}
	output, err := normalizeAppearanceImage("avatar", appearanceTestPNG(t, 1024, 512, true))
	if err != nil || output.Width != 512 || output.Height != 256 || len(output.Data) > 1<<20 {
		t.Fatalf("avatar resize: %dx%d, %d bytes: %v", output.Width, output.Height, len(output.Data), err)
	}
	for _, dimensions := range [][2]int{{3000, 3000}, {8192, 1}, {1, 8192}, {4000, 3000}, {2560, 2560}} {
		width, height := appearanceImageSize(dimensions[0], dimensions[1], 2560, 4_000_000)
		if width <= 0 || height <= 0 || width > 2560 || height > 2560 || int64(width)*int64(height) > 4_000_000 || width > dimensions[0] || height > dimensions[1] {
			t.Fatalf("unsafe background resize %v -> %dx%d", dimensions, width, height)
		}
	}
}

func TestAppearanceImageNormalizesLargeQuadrantPNGs(t *testing.T) {
	// Match web/tests/appearance-media-fixtures.mjs's opaque canvas quadrants.
	colors := []color.NRGBA{
		{R: 232, G: 24, B: 24, A: 255},
		{R: 24, G: 232, B: 24, A: 255},
		{R: 24, G: 24, B: 232, A: 255},
		{R: 232, G: 232, B: 24, A: 255},
	}
	for _, input := range []struct {
		slot          string
		width, height int
		mediaType     string
		limit         int
	}{
		{"avatar", 1024, 640, "image/png", 1 << 20},
		{"page", 3000, 2000, "image/jpeg", 3 << 20},
	} {
		t.Run(input.slot, func(t *testing.T) {
			picture := image.NewNRGBA(image.Rect(0, 0, input.width, input.height))
			for index, value := range colors {
				x, y := index%2, index/2
				rectangle := image.Rect(x*input.width/2, y*input.height/2, (x+1)*input.width/2, (y+1)*input.height/2)
				draw.Draw(picture, rectangle, image.NewUniform(value), image.Point{}, draw.Src)
			}
			var encoded bytes.Buffer
			if err := png.Encode(&encoded, picture); err != nil {
				t.Fatal(err)
			}
			if encoded.Len() > MaxAppearanceImageBytes {
				t.Fatal("quadrant source unexpectedly exceeds byte cap", encoded.Len())
			}
			output, err := normalizeAppearanceImage(input.slot, encoded.Bytes())
			if err != nil {
				t.Fatalf("normal %dx%d PNG (%d bytes) rejected: %v", input.width, input.height, encoded.Len(), err)
			}
			if output.MediaType != input.mediaType || len(output.Data) > input.limit {
				t.Fatalf("unexpected output type/bytes: %s, %d", output.MediaType, len(output.Data))
			}
			pixels, _, err := image.Decode(bytes.NewReader(output.Data))
			if err != nil {
				t.Fatal(err)
			}
			for index, expected := range colors {
				x := (1 + index%2*2) * output.Width / 4
				y := (1 + index/2*2) * output.Height / 4
				actual := color.NRGBAModel.Convert(pixels.At(x, y)).(color.NRGBA)
				for channel, pair := range [][2]uint8{{actual.R, expected.R}, {actual.G, expected.G}, {actual.B, expected.B}, {actual.A, expected.A}} {
					if difference := int(pair[0]) - int(pair[1]); difference < -20 || difference > 20 {
						t.Fatalf("quadrant %d channel %d changed: %v want %v", index, channel, actual, expected)
					}
				}
			}
			t.Logf("%s %dx%d %d bytes -> %dx%d %s %d bytes", input.slot, input.width, input.height, encoded.Len(), output.Width, output.Height, output.MediaType, len(output.Data))
		})
	}
}

func appearanceTestEXIF(orientation uint16, order binary.ByteOrder) []byte {
	data := make([]byte, 26)
	copy(data[:2], "II")
	if order == binary.BigEndian {
		copy(data[:2], "MM")
	}
	order.PutUint16(data[2:4], 42)
	order.PutUint32(data[4:8], 8)
	order.PutUint16(data[8:10], 1)
	order.PutUint16(data[10:12], 0x0112)
	order.PutUint16(data[12:14], 3)
	order.PutUint32(data[14:18], 1)
	order.PutUint16(data[18:20], orientation)
	return append([]byte("Exif\x00\x00"), data...)
}

func appearanceTestJPEGSegment(marker byte, payload []byte) []byte {
	segment := make([]byte, len(payload)+4)
	segment[0], segment[1] = 0xff, marker
	binary.BigEndian.PutUint16(segment[2:4], uint16(len(payload)+2))
	copy(segment[4:], payload)
	return segment
}

func appearanceTestJPEG(t *testing.T) []byte {
	t.Helper()
	picture := image.NewGray(image.Rect(0, 0, 3, 2))
	for index := range 6 {
		picture.SetGray(index%3, index/3, color.Gray{Y: uint8(index * 40)})
	}
	var buffer bytes.Buffer
	if err := jpeg.Encode(&buffer, picture, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestAppearanceImageJPEGOrientation(t *testing.T) {
	raw := appearanceTestJPEG(t)
	original, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	orders := [][]int{
		{0, 1, 2, 3, 4, 5}, {2, 1, 0, 5, 4, 3}, {5, 4, 3, 2, 1, 0}, {3, 4, 5, 0, 1, 2},
		{0, 3, 1, 4, 2, 5}, {3, 0, 4, 1, 5, 2}, {5, 2, 4, 1, 3, 0}, {2, 5, 1, 4, 0, 3},
	}
	for orientation := uint16(1); orientation <= 8; orientation++ {
		t.Run(fmt.Sprint(orientation), func(t *testing.T) {
			var order binary.ByteOrder = binary.LittleEndian
			if orientation%2 == 0 {
				order = binary.BigEndian
			}
			input := append([]byte{}, raw[:2]...)
			input = append(input, appearanceTestJPEGSegment(0xe1, appearanceTestEXIF(orientation, order))...)
			input = append(input, raw[2:]...)
			output, err := normalizeAppearanceImage("avatar", input)
			width, height := 3, 2
			if orientation >= 5 {
				width, height = 2, 3
			}
			if err != nil || output.Width != width || output.Height != height || output.MediaType != "image/png" {
				t.Fatalf("orientation=%d: %+v %v", orientation, output, err)
			}
			picture, err := png.Decode(bytes.NewReader(output.Data))
			if err != nil {
				t.Fatal(err)
			}
			for index, source := range orders[orientation-1] {
				got := color.NRGBAModel.Convert(picture.At(index%width, index/width))
				want := color.NRGBAModel.Convert(original.At(source%3, source/3))
				if got != want {
					t.Fatalf("pixel %d: got %v want %v", index, got, want)
				}
			}
			if bytes.Contains(output.Data, []byte("Exif")) {
				t.Fatal("orientation metadata retained")
			}
		})
	}
}

func TestAppearanceImageRejectsMalformedAndAnimatedInput(t *testing.T) {
	picture := appearanceTestPNG(t, 3, 2, false)
	withPNGChunk := func(kind string) []byte {
		input := append([]byte{}, picture[:len(picture)-12]...)
		input = append(input, appearanceTestPNGChunk(kind, make([]byte, 8))...)
		return append(input, picture[len(picture)-12:]...)
	}
	webpRaw, err := base64.StdEncoding.DecodeString("UklGRh4AAABXRUJQVlA4TBEAAAAvAYAAAAdQmVJUq/+BiOh/AAA=")
	if err != nil {
		t.Fatal(err)
	}
	badVP8X := make([]byte, 10)
	badVP8X[0], badVP8X[4], badVP8X[7] = 2, 1, 2
	for _, input := range [][]byte{
		nil, []byte("<svg/>"), []byte("GIF89a"), picture[:20], append(append([]byte{}, picture...), 0),
		withPNGChunk("acTL"), withPNGChunk("fcTL"), withPNGChunk("fdAT"),
		appearanceTestRIFF(appearanceTestWebPChunk("VP8X", badVP8X), webpRaw[12:]),
		appearanceTestRIFF(webpRaw[12:], appearanceTestWebPChunk("ANIM", nil)),
		appearanceTestRIFF(webpRaw[12:], appearanceTestWebPChunk("ANMF", nil)),
		appearanceTestRIFF(webpRaw[12:], webpRaw[12:]),
		appearanceTestRIFF(appearanceTestWebPChunk("VP8L", []byte{0x2f, 1, 0x80, 0, 0})),
	} {
		if _, err := normalizeAppearanceImage("page", input); err != ErrAppearanceInvalid {
			t.Errorf("invalid image accepted (%d bytes): %v", len(input), err)
		}
	}
	if _, err := normalizeAppearanceImage("other", picture); err != ErrAppearanceInvalid {
		t.Fatal("unknown slot accepted", err)
	}
	if _, err := normalizeAppearanceImage("page", make([]byte, MaxAppearanceImageBytes+1)); err != ErrAppearanceTooLarge {
		t.Fatal("source byte limit ignored", err)
	}
	for _, dimensions := range [][2]uint32{{8193, 1}, {4001, 3000}} {
		header := make([]byte, 13)
		binary.BigEndian.PutUint32(header[:4], dimensions[0])
		binary.BigEndian.PutUint32(header[4:8], dimensions[1])
		header[8], header[9] = 8, 6
		input := []byte("\x89PNG\r\n\x1a\n")
		input = append(input, appearanceTestPNGChunk("IHDR", header)...)
		input = append(input, appearanceTestPNGChunk("IDAT", nil)...)
		input = append(input, appearanceTestPNGChunk("IEND", nil)...)
		if _, err := normalizeAppearanceImage("page", input); err != ErrAppearanceTooLarge {
			t.Fatalf("oversized header %v reached full decode: %v", dimensions, err)
		}
	}
	// A valid small header with corrupt pixel data must fail full decoding.
	brokenPixels := append([]byte{}, picture[:33]...)
	brokenPixels = append(brokenPixels, appearanceTestPNGChunk("IDAT", []byte("invalid compressed pixels"))...)
	brokenPixels = append(brokenPixels, appearanceTestPNGChunk("IEND", nil)...)
	if _, err := normalizeAppearanceImage("avatar", brokenPixels); err != ErrAppearanceInvalid {
		t.Fatal("header-only PNG validation accepted corrupt pixels", err)
	}
}

func TestAppearanceImageRejectsMalformedEXIFAndStripsMetadata(t *testing.T) {
	jpegRaw := appearanceTestJPEG(t)
	valid := appearanceTestEXIF(1, binary.LittleEndian)
	badOffset := append([]byte{}, valid...)
	binary.LittleEndian.PutUint32(badOffset[10:14], 0xffffffff)
	badCount := append([]byte{}, valid...)
	binary.LittleEndian.PutUint16(badCount[14:16], 0xffff)
	badType := append([]byte{}, valid...)
	binary.LittleEndian.PutUint16(badType[18:20], 4)
	for _, exif := range [][]byte{[]byte("Exif\x00"), []byte("Exif\x00\x00II"), badOffset, badCount, badType,
		appearanceTestEXIF(0, binary.LittleEndian), appearanceTestEXIF(9, binary.BigEndian)} {
		input := append([]byte{}, jpegRaw[:2]...)
		input = append(input, appearanceTestJPEGSegment(0xe1, exif)...)
		input = append(input, jpegRaw[2:]...)
		if _, err := normalizeAppearanceImage("page", input); err != ErrAppearanceInvalid {
			t.Errorf("malformed EXIF accepted: %x: %v", exif, err)
		}
	}
	duplicate := append([]byte{}, jpegRaw[:2]...)
	duplicate = append(duplicate, appearanceTestJPEGSegment(0xe1, valid)...)
	duplicate = append(duplicate, appearanceTestJPEGSegment(0xe1, valid)...)
	duplicate = append(duplicate, jpegRaw[2:]...)
	if _, err := normalizeAppearanceImage("page", duplicate); err != ErrAppearanceInvalid {
		t.Fatal("ambiguous duplicate EXIF accepted", err)
	}
	metadata := []byte("private-metadata-not-for-output")
	input := append([]byte{}, jpegRaw[:2]...)
	input = append(input, appearanceTestJPEGSegment(0xe2, metadata)...)
	input = append(input, jpegRaw[2:]...)
	output, err := normalizeAppearanceImage("page", input)
	if err != nil || bytes.Contains(output.Data, metadata) || output.MediaType != "image/jpeg" {
		t.Fatal("JPEG metadata was retained", err)
	}
	pngRaw := appearanceTestPNG(t, 4, 3, true)
	input = append([]byte{}, pngRaw[:33]...)
	input = append(input, appearanceTestPNGChunk("tEXt", metadata)...)
	input = append(input, pngRaw[33:]...)
	output, err = normalizeAppearanceImage("page", input)
	if err != nil || bytes.Contains(output.Data, metadata) || output.MediaType != "image/png" {
		t.Fatal("PNG metadata was retained", err)
	}
}

func TestAppearanceImageOutputLimitDoesNotReturnTruncatedImages(t *testing.T) {
	for _, limit := range []int{1 << 20, 3 << 20} {
		writer := appearanceImageWriter{limit: limit}
		if count, err := writer.Write(make([]byte, limit)); err != nil || count != limit {
			t.Fatal("writer rejected exact limit", count, err)
		}
		if count, err := writer.Write([]byte{1}); err != ErrAppearanceTooLarge || count != 0 || writer.buffer.Len() != limit {
			t.Fatal("writer truncated oversized chunk", count, err)
		}
	}
	for _, encode := range []func(*appearanceImageWriter) error{
		func(writer *appearanceImageWriter) error {
			return png.Encode(writer, image.NewNRGBA(image.Rect(0, 0, 2, 2)))
		},
		func(writer *appearanceImageWriter) error {
			return jpeg.Encode(writer, image.NewNRGBA(image.Rect(0, 0, 2, 2)), nil)
		},
	} {
		writer := appearanceImageWriter{limit: 4}
		if err := encode(&writer); err != ErrAppearanceTooLarge || writer.buffer.Len() > 4 {
			t.Fatal("encoder bypassed output byte limit", writer.buffer.Len(), err)
		}
	}
}

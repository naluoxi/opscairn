package auth

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"
	"slices"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/webp"
)

const (
	MaxAppearanceImageBytes  = 5 << 20
	MaxAppearanceUploadBytes = 36 << 20
)

type normalizedAppearanceImage struct {
	MediaType string
	Width     int
	Height    int
	Data      []byte
}

// NormalizeWallpaper applies the same static-image limits as personal page backgrounds.
// Only the normalized media leaves this function; it has no user/storage association.
func NormalizeWallpaper(ctx context.Context, raw []byte) (string, []byte, error) {
	select {
	case appearanceDecodeSlots <- struct{}{}:
		defer func() { <-appearanceDecodeSlots }()
	case <-ctx.Done():
		return "", nil, ctx.Err()
	}
	image, err := normalizeAppearanceImage("page", raw)
	return image.MediaType, image.Data, err
}

func normalizeAppearanceImage(slot string, raw []byte) (normalizedAppearanceImage, error) {
	if !slices.Contains(appearanceSlots, slot) && !slices.Contains(mobileAppearanceSlots, slot) {
		return normalizedAppearanceImage{}, ErrAppearanceInvalid
	}
	if len(raw) > MaxAppearanceImageBytes {
		return normalizedAppearanceImage{}, ErrAppearanceTooLarge
	}
	var (
		config      image.Config
		decoded     image.Image
		err         error
		orientation = 1
	)
	switch {
	case bytes.HasPrefix(raw, []byte("\x89PNG\r\n\x1a\n")):
		if err = checkAppearancePNG(raw); err != nil {
			return normalizedAppearanceImage{}, err
		}
		config, err = png.DecodeConfig(bytes.NewReader(raw))
		if err == nil {
			err = checkAppearanceDimensions(config.Width, config.Height)
		}
		if err == nil {
			decoded, err = png.Decode(bytes.NewReader(raw))
		}
	case bytes.HasPrefix(raw, []byte{0xff, 0xd8}):
		orientation, err = appearanceJPEGOrientation(raw)
		if err == nil {
			config, err = jpeg.DecodeConfig(bytes.NewReader(raw))
		}
		if err == nil {
			err = checkAppearanceDimensions(config.Width, config.Height)
		}
		if err == nil {
			decoded, err = jpeg.Decode(bytes.NewReader(raw))
		}
	case len(raw) >= 12 && string(raw[:4]) == "RIFF" && string(raw[8:12]) == "WEBP":
		if err = checkAppearanceWebP(raw); err != nil {
			return normalizedAppearanceImage{}, err
		}
		config, err = webp.DecodeConfig(bytes.NewReader(raw))
		if err == nil {
			err = checkAppearanceDimensions(config.Width, config.Height)
		}
		if err == nil {
			decoded, err = webp.Decode(bytes.NewReader(raw))
		}
	default:
		return normalizedAppearanceImage{}, ErrAppearanceInvalid
	}
	if err != nil {
		if err == ErrAppearanceTooLarge {
			return normalizedAppearanceImage{}, err
		}
		return normalizedAppearanceImage{}, ErrAppearanceInvalid
	}
	if decoded.Bounds().Dx() != config.Width || decoded.Bounds().Dy() != config.Height {
		return normalizedAppearanceImage{}, ErrAppearanceInvalid
	}
	pixels := orientAppearanceImage(decoded, orientation)
	maxEdge, maxPixels, outputLimit := 2560, 4_000_000, 3<<20
	if slot == "avatar" {
		maxEdge, maxPixels, outputLimit = 512, 512*512, 1<<20
	}
	width, height := appearanceImageSize(pixels.Bounds().Dx(), pixels.Bounds().Dy(), maxEdge, maxPixels)
	if width != pixels.Bounds().Dx() || height != pixels.Bounds().Dy() {
		resized := image.NewNRGBA(image.Rect(0, 0, width, height))
		xdraw.CatmullRom.Scale(resized, resized.Bounds(), pixels, pixels.Bounds(), draw.Src, nil)
		pixels = resized
	}
	output := appearanceImageWriter{limit: outputLimit}
	mediaType := "image/png"
	if slot == "avatar" || !pixels.Opaque() {
		err = png.Encode(&output, pixels)
	} else {
		mediaType = "image/jpeg"
		err = jpeg.Encode(&output, pixels, &jpeg.Options{Quality: 85})
	}
	if err != nil {
		if err == ErrAppearanceTooLarge {
			return normalizedAppearanceImage{}, err
		}
		return normalizedAppearanceImage{}, ErrAppearanceInvalid
	}
	return normalizedAppearanceImage{MediaType: mediaType, Width: width, Height: height, Data: output.buffer.Bytes()}, nil
}

func checkAppearanceDimensions(width, height int) error {
	if width <= 0 || height <= 0 {
		return ErrAppearanceInvalid
	}
	if width > 8192 || height > 8192 || int64(width)*int64(height) > 12_000_000 {
		return ErrAppearanceTooLarge
	}
	return nil
}

// Traverse the whole container, including chunks after the first image data.
// A static decoder alone can accept an APNG's default frame.
func checkAppearancePNG(raw []byte) error {
	for offset := 8; offset < len(raw); {
		if len(raw)-offset < 12 {
			return ErrAppearanceInvalid
		}
		length := uint64(binary.BigEndian.Uint32(raw[offset : offset+4]))
		if length+12 > uint64(len(raw)-offset) {
			return ErrAppearanceInvalid
		}
		kind := string(raw[offset+4 : offset+8])
		if kind == "acTL" || kind == "fcTL" || kind == "fdAT" {
			return ErrAppearanceInvalid
		}
		offset += int(length) + 12
		if kind == "IEND" {
			if length != 0 || offset != len(raw) {
				return ErrAppearanceInvalid
			}
			return nil
		}
	}
	return ErrAppearanceInvalid
}

func checkAppearanceWebP(raw []byte) error {
	if uint64(binary.LittleEndian.Uint32(raw[4:8]))+8 != uint64(len(raw)) {
		return ErrAppearanceInvalid
	}
	imageChunks := 0
	for offset := 12; offset < len(raw); {
		if len(raw)-offset < 8 {
			return ErrAppearanceInvalid
		}
		kind := string(raw[offset : offset+4])
		length := uint64(binary.LittleEndian.Uint32(raw[offset+4 : offset+8]))
		padded := length + length%2
		if padded+8 > uint64(len(raw)-offset) {
			return ErrAppearanceInvalid
		}
		switch kind {
		case "ANIM", "ANMF":
			return ErrAppearanceInvalid
		case "VP8X":
			if length != 10 || raw[offset+8]&2 != 0 {
				return ErrAppearanceInvalid
			}
		case "VP8 ", "VP8L":
			imageChunks++
		}
		offset += int(padded) + 8
	}
	if imageChunks != 1 {
		return ErrAppearanceInvalid
	}
	return nil
}

// Only TIFF IFD0's orientation is interpreted. Other metadata is never retained.
func appearanceEXIFOrientation(raw []byte) (int, error) {
	if len(raw) < 8 {
		return 0, ErrAppearanceInvalid
	}
	var order binary.ByteOrder
	switch string(raw[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 0, ErrAppearanceInvalid
	}
	if order.Uint16(raw[2:4]) != 42 {
		return 0, ErrAppearanceInvalid
	}
	offset := uint64(order.Uint32(raw[4:8]))
	if offset < 8 || offset+2 > uint64(len(raw)) {
		return 0, ErrAppearanceInvalid
	}
	count := uint64(order.Uint16(raw[offset : offset+2]))
	end := offset + 2 + count*12
	if end+4 > uint64(len(raw)) {
		return 0, ErrAppearanceInvalid
	}
	orientation, found := 1, false
	for position := offset + 2; position < end; position += 12 {
		entry := raw[position : position+12]
		if order.Uint16(entry[:2]) != 0x0112 {
			continue
		}
		if found || order.Uint16(entry[2:4]) != 3 || order.Uint32(entry[4:8]) != 1 {
			return 0, ErrAppearanceInvalid
		}
		orientation, found = int(order.Uint16(entry[8:10])), true
		if orientation < 1 || orientation > 8 {
			return 0, ErrAppearanceInvalid
		}
	}
	return orientation, nil
}

// JPEG markers between progressive scans can also contain APP1 metadata.
func appearanceJPEGOrientation(raw []byte) (int, error) {
	orientation, found, scanning := 1, false, false
	for offset := 2; offset < len(raw); {
		if scanning {
			next := bytes.IndexByte(raw[offset:], 0xff)
			if next < 0 {
				return 0, ErrAppearanceInvalid
			}
			offset += next
		}
		if raw[offset] != 0xff {
			return 0, ErrAppearanceInvalid
		}
		for offset < len(raw) && raw[offset] == 0xff {
			offset++
		}
		if offset >= len(raw) {
			return 0, ErrAppearanceInvalid
		}
		marker := raw[offset]
		offset++
		if scanning && (marker == 0 || marker >= 0xd0 && marker <= 0xd7) {
			continue
		}
		scanning = false
		if marker == 0xd9 {
			if offset != len(raw) {
				return 0, ErrAppearanceInvalid
			}
			return orientation, nil
		}
		if marker == 0 || marker == 0xd8 || marker >= 0xd0 && marker <= 0xd7 {
			return 0, ErrAppearanceInvalid
		}
		if marker == 1 {
			continue
		}
		if len(raw)-offset < 2 {
			return 0, ErrAppearanceInvalid
		}
		length := int(binary.BigEndian.Uint16(raw[offset : offset+2]))
		if length < 2 || length > len(raw)-offset {
			return 0, ErrAppearanceInvalid
		}
		payload := raw[offset+2 : offset+length]
		if marker == 0xe1 && bytes.HasPrefix(payload, []byte("Exif")) {
			if found || !bytes.HasPrefix(payload, []byte("Exif\x00\x00")) {
				return 0, ErrAppearanceInvalid
			}
			var err error
			orientation, err = appearanceEXIFOrientation(payload[6:])
			if err != nil {
				return 0, err
			}
			found = true
		}
		scanning = marker == 0xda
		offset += length
	}
	return 0, ErrAppearanceInvalid
}

func orientAppearanceImage(source image.Image, orientation int) *image.NRGBA {
	bounds := source.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	outputWidth, outputHeight := width, height
	if orientation >= 5 {
		outputWidth, outputHeight = height, width
	}
	output := image.NewNRGBA(image.Rect(0, 0, outputWidth, outputHeight))
	if orientation == 1 {
		draw.Draw(output, output.Bounds(), source, bounds.Min, draw.Src)
		return output
	}
	for y := 0; y < outputHeight; y++ {
		for x := 0; x < outputWidth; x++ {
			sx, sy := x, y
			switch orientation {
			case 2:
				sx = width - 1 - x
			case 3:
				sx, sy = width-1-x, height-1-y
			case 4:
				sy = height - 1 - y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, height-1-x
			case 7:
				sx, sy = width-1-y, height-1-x
			case 8:
				sx, sy = width-1-y, x
			}
			output.Set(x, y, source.At(bounds.Min.X+sx, bounds.Min.Y+sy))
		}
	}
	return output
}

func appearanceImageSize(width, height, maxEdge, maxPixels int) (int, int) {
	ratio := math.Min(1, math.Min(float64(maxEdge)/float64(width), float64(maxEdge)/float64(height)))
	ratio = math.Min(ratio, math.Sqrt(float64(maxPixels)/(float64(width)*float64(height))))
	return max(1, int(float64(width)*ratio)), max(1, int(float64(height)*ratio))
}

type appearanceImageWriter struct {
	buffer bytes.Buffer
	limit  int
}

func (w *appearanceImageWriter) Write(value []byte) (int, error) {
	if len(value) > w.limit-w.buffer.Len() {
		return 0, ErrAppearanceTooLarge
	}
	return w.buffer.Write(value)
}

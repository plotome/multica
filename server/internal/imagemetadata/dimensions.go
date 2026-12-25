// Package imagemetadata reads image headers without decoding pixel data.
package imagemetadata

import (
	"bytes"
	"encoding/binary"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"

	// Registered here so WebP support does not depend on another package
	// happening to import the decoder into the same binary.
	_ "golang.org/x/image/webp"
)

// HeaderBytes is how much of a file's start is enough for Dimensions when the
// whole file is not in memory. JPEG metadata can precede the size by hundreds
// of kilobytes; a longer prologue leaves the size unknown.
const HeaderBytes = 512 << 10

// Size is a displayed pixel size. The zero value means unknown.
type Size struct {
	Width  int32
	Height int32
}

// Dimensions returns the size displayed by browsers, including JPEG orientation.
// Unsupported or malformed files simply retain the unknown-size placeholder.
func Dimensions(data []byte) (Size, bool) {
	return DimensionsFromReadSeeker(bytes.NewReader(data))
}

// DimensionsFromReadSeeker reads only image headers (and EXIF orientation
// segments for JPEG) from rs without buffering the full stream in memory.
// It resets rs back to offset 0 before returning when seeking succeeds.
func DimensionsFromReadSeeker(rs io.ReadSeeker) (Size, bool) {
	if rs == nil {
		return Size{}, false
	}
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return Size{}, false
	}
	defer func() {
		_, _ = rs.Seek(0, io.SeekStart)
	}()

	cfg, format, err := image.DecodeConfig(rs)
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > math.MaxInt32 || cfg.Height > math.MaxInt32 {
		return Size{}, false
	}
	width, height := int32(cfg.Width), int32(cfg.Height)
	if format == "jpeg" {
		if _, err := rs.Seek(0, io.SeekStart); err == nil && jpegOrientationFromReader(rs) >= 5 {
			width, height = height, width
		}
	}
	return Size{Width: width, Height: height}, true
}

// jpegOrientationFromReader streams JPEG markers until APP1 EXIF or SOS without
// reading pixel data into memory.
func jpegOrientationFromReader(r io.Reader) int {
	var soi [2]byte
	if _, err := io.ReadFull(r, soi[:]); err != nil || soi[0] != 0xff || soi[1] != 0xd8 {
		return 1
	}
	var b [1]byte
	var lenBuf [2]byte
	for {
		if _, err := io.ReadFull(r, b[:]); err != nil || b[0] != 0xff {
			return 1
		}
		var marker byte
		for {
			if _, err := io.ReadFull(r, b[:]); err != nil {
				return 1
			}
			if b[0] != 0xff {
				marker = b[0]
				break
			}
		}
		if marker == 0xda || marker == 0xd9 {
			return 1
		}
		// Standalone markers without length fields (RST0..RST7, SOI, TEM).
		if (marker >= 0xd0 && marker <= 0xd7) || marker == 0x01 {
			continue
		}
		if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
			return 1
		}
		segLen := int(binary.BigEndian.Uint16(lenBuf[:]))
		if segLen < 2 {
			return 1
		}
		payloadLen := segLen - 2
		if marker == 0xe1 {
			payload := make([]byte, payloadLen)
			if _, err := io.ReadFull(r, payload); err != nil {
				return 1
			}
			if bytes.HasPrefix(payload, []byte("Exif\x00\x00")) {
				return tiffOrientation(payload[6:])
			}
			continue
		}
		if _, err := io.CopyN(io.Discard, r, int64(payloadLen)); err != nil {
			return 1
		}
	}
}

// JPEGOrientation returns the EXIF orientation (1-8) of a JPEG, or 1 when the
// data is not a JPEG or carries no valid orientation tag.
func JPEGOrientation(data []byte) int {
	if len(data) < 2 || data[0] != 0xff || data[1] != 0xd8 {
		return 1
	}
	for offset := 2; offset+4 <= len(data); {
		if data[offset] != 0xff {
			break
		}
		marker := data[offset+1]
		if marker == 0xff {
			offset++
			continue
		}
		if marker == 0xda || marker == 0xd9 {
			break
		}
		length := int(binary.BigEndian.Uint16(data[offset+2:]))
		end := offset + 2 + length
		if length < 2 || end > len(data) {
			break
		}
		payload := data[offset+4 : end]
		if marker == 0xe1 && bytes.HasPrefix(payload, []byte("Exif\x00\x00")) {
			return tiffOrientation(payload[6:])
		}
		offset = end
	}
	return 1
}

func tiffOrientation(data []byte) int {
	if len(data) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(data[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1
	}
	if order.Uint16(data[2:4]) != 42 {
		return 1
	}
	offset := uint64(order.Uint32(data[4:8]))
	if offset < 8 || offset+2 > uint64(len(data)) {
		return 1
	}
	count := int(order.Uint16(data[offset:]))
	for i := 0; i < count; i++ {
		entry := offset + 2 + uint64(i)*12
		if entry+12 > uint64(len(data)) {
			return 1
		}
		if order.Uint16(data[entry:]) != 0x0112 {
			continue
		}
		if order.Uint16(data[entry+2:]) != 3 || order.Uint32(data[entry+4:]) != 1 {
			return 1
		}
		if value := int(order.Uint16(data[entry+8:])); value >= 1 && value <= 8 {
			return value
		}
		return 1
	}
	return 1
}

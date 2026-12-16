package handler

import (
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
)

const (
	// DefaultMaxUploadSizeBytes is the default per-file upload cap (200 MiB).
	DefaultMaxUploadSizeBytes int64 = 200 << 20
	// HardMaxUploadSizeBytes bounds MULTICA_MAX_UPLOAD_SIZE against accidental
	// misconfiguration or integer overflow.
	HardMaxUploadSizeBytes int64 = 1 << 30 // 1 GiB

	// maxUploadSize keeps existing package tests readable as the default cap.
	maxUploadSize = DefaultMaxUploadSizeBytes

	// maxUploadMultipartOverhead reserves headroom for multipart boundaries and
	// form metadata inside the whole-request cap.
	maxUploadMultipartOverhead int64 = 1 << 20

	// maxUploadBodySize is the default whole-request cap matching maxUploadSize.
	maxUploadBodySize = maxUploadSize + maxUploadMultipartOverhead

	// maxUploadFormMemory bounds the RAM ParseMultipartForm keeps per request
	// before spilling large file parts to temporary files on disk.
	maxUploadFormMemory int64 = 16 << 20
)

// ConfiguredMaxUploadSizeBytes parses MULTICA_MAX_UPLOAD_SIZE (positive integer
// bytes, or KB/KiB, MB/MiB, GB/GiB using binary units). Invalid values log a
// warning and fall back to DefaultMaxUploadSizeBytes.
func ConfiguredMaxUploadSizeBytes(raw string) int64 {
	size, err := parseUploadSizeBytes(raw)
	if err != nil {
		slog.Warn("invalid MULTICA_MAX_UPLOAD_SIZE, using 200 MiB default", "error", err)
		return DefaultMaxUploadSizeBytes
	}
	return size
}

func parseUploadSizeBytes(raw string) (int64, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return DefaultMaxUploadSizeBytes, nil
	}
	i := 0
	for i < len(value) && value[i] >= '0' && value[i] <= '9' {
		i++
	}
	n, err := strconv.ParseInt(value[:i], 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("upload size must be a positive integer")
	}
	multiplier := int64(1)
	switch strings.ToLower(strings.TrimSpace(value[i:])) {
	case "", "b":
	case "kb", "kib":
		multiplier = 1 << 10
	case "mb", "mib":
		multiplier = 1 << 20
	case "gb", "gib":
		multiplier = 1 << 30
	default:
		return 0, fmt.Errorf("upload size must use bytes, KB/KiB, MB/MiB, or GB/GiB")
	}
	if n > HardMaxUploadSizeBytes/multiplier {
		return HardMaxUploadSizeBytes, nil
	}
	return n * multiplier, nil
}

// EffectiveMaxUploadSizeBytes resolves a configured limit (0 uses the default).
func EffectiveMaxUploadSizeBytes(size int64) int64 {
	if size <= 0 {
		return DefaultMaxUploadSizeBytes
	}
	return min(size, HardMaxUploadSizeBytes)
}

func formatUploadLimit(limit int64) string {
	switch {
	case limit%(1<<30) == 0:
		return fmt.Sprintf("%d GiB", limit/(1<<30))
	case limit%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", limit/(1<<20))
	case limit%(1<<10) == 0:
		return fmt.Sprintf("%d KiB", limit/(1<<10))
	default:
		return fmt.Sprintf("%d bytes", limit)
	}
}

func parseUploadForm(w http.ResponseWriter, r *http.Request) error {
	return parseUploadFormWithLimit(w, r, maxUploadSize)
}

func parseUploadFormWithLimit(w http.ResponseWriter, r *http.Request, limit int64) error {
	limit = EffectiveMaxUploadSizeBytes(limit)
	bodyLimit := limit + maxUploadMultipartOverhead
	r.Body = http.MaxBytesReader(w, r.Body, bodyLimit)
	if err := r.ParseMultipartForm(min(limit, maxUploadFormMemory)); err != nil {
		return err
	}
	for _, header := range r.MultipartForm.File["file"] {
		if header.Size > limit {
			return &http.MaxBytesError{Limit: limit}
		}
	}
	return nil
}

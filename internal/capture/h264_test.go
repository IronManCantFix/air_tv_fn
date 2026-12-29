package capture

import (
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestProbeSPSFixture(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "sps_1920x1080.h264"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}

	w, h, err := ProbeSPS(data)
	if err != nil {
		t.Fatalf("ProbeSPS failed: %v", err)
	}
	if w != 1920 || h != 1080 {
		t.Fatalf("ProbeSPS = (%d, %d), want (1920, 1080)", w, h)
	}

	// Verify 3-byte start code preceded by a non-SPS NAL (AUD).
	withPrefix := append([]byte{0x00, 0x00, 0x01, 0x09, 0xf0}, data[1:]...)
	w, h, err = ProbeSPS(withPrefix)
	if err != nil {
		t.Fatalf("ProbeSPS with 3-byte start code failed: %v", err)
	}
	if w != 1920 || h != 1080 {
		t.Fatalf("ProbeSPS(3-byte SC) = (%d, %d), want (1920, 1080)", w, h)
	}
}

func TestProbeSPSBaseline720p(t *testing.T) {
	// Real FFmpeg baseline 1280x720 SPS with emulation prevention bytes.
	sps720, err := hex.DecodeString("000000016742c01fd9005005bb0110000003001000000303c0f1832480")
	if err != nil {
		t.Fatalf("decode hex: %v", err)
	}
	w, h, err := ProbeSPS(sps720)
	if err != nil {
		t.Fatalf("ProbeSPS failed: %v", err)
	}
	if w != 1280 || h != 720 {
		t.Fatalf("ProbeSPS = (%d, %d), want (1280, 720)", w, h)
	}
}

func TestProbeSPSTruncated(t *testing.T) {
	full, err := os.ReadFile(filepath.Join("testdata", "sps_1920x1080.h264"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}

	// Truncating anywhere before the end of cropping fields must return an error, never panic.
	for cut := 0; cut <= 11; cut++ {
		if _, _, err := ProbeSPS(full[:cut]); err == nil {
			t.Fatalf("expected error for truncated SPS of length %d, got nil", cut)
		}
	}

	// Non-SPS Annex B stream returns ErrSPSNotFound.
	onlyPPS := []byte{0x00, 0x00, 0x00, 0x01, 0x68, 0xeb, 0xe3, 0xcb, 0x22, 0xc0}
	if _, _, err := ProbeSPS(onlyPPS); !errors.Is(err, ErrSPSNotFound) {
		t.Fatalf("expected ErrSPSNotFound, got %v", err)
	}
}

package stream

import (
	"strings"
	"testing"
)

func TestFFmpegArgsIsCopyOnly(t *testing.T) {
	checkCommon := func(t *testing.T, args []string) {
		t.Helper()
		joined := strings.Join(args, " ")
		required := []string{
			"-fflags nobuffer",
			"-probesize 131072",
			"-analyzeduration 500000",
			"-f h264",
			"-use_wallclock_as_timestamps 1",
			"-i pipe:0",
			"-an",
			"-c:v copy",
		}
		for _, want := range required {
			if !strings.Contains(joined, want) {
				t.Errorf("missing %q in ffmpeg args: %v", want, args)
			}
		}

		forbidden := []string{"libx264", "libx265", "-vf", "-filter:v", "-filter_complex"}
		for _, bad := range forbidden {
			for _, a := range args {
				if a == bad || strings.Contains(a, "libx264") {
					t.Errorf("forbidden transcode option %q found in args: %v", bad, args)
				}
			}
		}
	}

	t.Run("default rtmp with query auth", func(t *testing.T) {
		url := "rtmp://127.0.0.1:1935/airtv?user=p_1234&pass=secretpass"
		args, err := FFmpegArgs(url, "")
		if err != nil {
			t.Fatalf("FFmpegArgs(rtmp) failed: %v", err)
		}
		checkCommon(t, args)
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, "-f flv "+url) {
			t.Fatalf("expected flv rtmp output with query auth, got %v", args)
		}
	})

	t.Run("rtsp tcp", func(t *testing.T) {
		args, err := FFmpegArgs("rtsp://p_1234:secret@127.0.0.1:8554/airtv", "rtsp")
		if err != nil {
			t.Fatalf("FFmpegArgs(rtsp) failed: %v", err)
		}
		checkCommon(t, args)
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, "-f rtsp -rtsp_transport tcp -pkt_size 1200 rtsp://p_1234:secret@127.0.0.1:8554/airtv") {
			t.Fatalf("expected rtsp tcp output, got %v", args)
		}
	})

	t.Run("rejects invalid inputs", func(t *testing.T) {
		badCases := []struct {
			url   string
			proto string
		}{
			{"rtmp://192.168.1.10:1935/airtv", "rtmp"},
			{"rtmp://0.0.0.0:1935/airtv", "rtmp"},
			{"rtmp://localhost:1935/airtv", "rtmp"},
			{"rtmp://127.0.0.1/airtv", "rtmp"},
			{"rtmp://127.0.0.1:1935/", "rtmp"},
			{"http://127.0.0.1:1935/airtv", "rtmp"},
			{"rtmp://127.0.0.1:1935/airtv", "rtsp"},
			{"rtmp://127.0.0.1:1935/airtv", "srt"},
		}
		for _, tc := range badCases {
			if _, err := FFmpegArgs(tc.url, tc.proto); err == nil {
				t.Errorf("expected error for url=%q proto=%q, got nil", tc.url, tc.proto)
			}
		}
	})
}

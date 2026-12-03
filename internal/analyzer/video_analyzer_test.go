package analyzer

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCalculateQuality(t *testing.T) {
	cases := []struct {
		name          string
		video         *StreamInfo
		audio         []StreamInfo
		expectedLabel string
		minScore      int
	}{
		{
			name: "4K HEVC HDR10 TrueHD",
			video: &StreamInfo{
				Width:     3840,
				Height:    2160,
				CodecName: "hevc",
				HDRType:   "HDR10",
			},
			audio: []StreamInfo{
				{CodecName: "truehd", Channels: 8},
			},
			expectedLabel: "4K WEB-DL", // 100+15+15+20=150 -> 4K WEB-DL (140-159)
			minScore:      150,
		},
		{
			name: "4K AVC SDR AAC",
			video: &StreamInfo{
				Width:     3840,
				Height:    2160,
				CodecName: "h264",
				HDRType:   "",
			},
			audio: []StreamInfo{
				{CodecName: "aac", Channels: 2},
			},
			expectedLabel: "4K WEB-DL", // 100+8+0+5=113 -> 4K WEB-DL
			minScore:      113,
		},
		{
			name: "1080p HEVC HDR10 DTS-HD",
			video: &StreamInfo{
				Width:     1920,
				Height:    1080,
				CodecName: "hevc",
				HDRType:   "HDR10",
			},
			audio: []StreamInfo{
				{CodecName: "dts-hd", Channels: 8},
			},
			expectedLabel: "1080p WEB-DL", // 70+15+15+15=115 -> 1080p WEB-DL (100-119)
			minScore:      115,
		},
		{
			name: "1080p AVC SDR AC3",
			video: &StreamInfo{
				Width:     1920,
				Height:    1080,
				CodecName: "h264",
				HDRType:   "",
			},
			audio: []StreamInfo{
				{CodecName: "ac3", Channels: 6},
			},
			expectedLabel: "1080p WEBRip", // 70+8+0+8=86 -> 1080p WEBRip (80-99)
			minScore:      86,
		},
		{
			name: "720p AVC AAC",
			video: &StreamInfo{
				Width:     1280,
				Height:    720,
				CodecName: "h264",
				HDRType:   "",
			},
			audio: []StreamInfo{
				{CodecName: "aac", Channels: 2},
			},
			expectedLabel: "720p WEB-DL", // 50+8+0+5=63 -> 720p WEB-DL (60-79)
			minScore:      63,
		},
		{
			name: "4K Dolby Vision TrueHD Atmos",
			video: &StreamInfo{
				Width:     3840,
				Height:    2160,
				CodecName: "hevc",
				HDRType:   "Dolby Vision",
			},
			audio: []StreamInfo{
				{CodecName: "truehd", Channels: 8},
			},
			expectedLabel: "4K WEB-DL", // 100+15+20+20=155 -> 4K WEB-DL (140-159)
			minScore:      155,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			label, score := CalculateQuality(tc.video, tc.audio)
			assert.Equal(t, tc.expectedLabel, label, "Label mismatch")
			assert.GreaterOrEqual(t, score, tc.minScore, "Score too low")
		})
	}
}

func TestCalculateQuality_NilVideo(t *testing.T) {
	label, score := CalculateQuality(nil, []StreamInfo{})
	assert.Equal(t, "Unknown", label)
	assert.Equal(t, 0, score)
}

func TestDetectHDR(t *testing.T) {
	cases := []struct {
		name           string
		colorTransfer  string
		colorPrimaries string
		colorSpace     string
		expected       string
	}{
		{"HDR10 PQ", "smpte2084", "bt2020", "bt2020", "HDR10"},
		{"Dolby Vision", "dolby", "bt2020", "bt2020", "Dolby Vision"},
		{"HLG", "arib-std-b67", "bt2020", "bt2020", "HLG"},
		{"HDR10 via color space", "pq", "bt2020", "bt2020", "HDR10"},
		{"SDR", "bt709", "bt709", "bt709", ""},
		{"Unknown", "unknown", "unknown", "unknown", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := detectHDR(tc.colorTransfer, tc.colorPrimaries, tc.colorSpace)
			assert.Equal(t, tc.expected, result)
		})
	}
}

// makeTestVideo generates a real, small H.264/AAC video with ffmpeg so the
// analyzer is exercised against genuine container/stream data rather than a
// synthetic fixture.
func makeTestVideo(t *testing.T) string {
	t.Helper()

	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}

	path := filepath.Join(t.TempDir(), "sample.mp4")
	cmd := exec.Command(ffmpeg,
		"-v", "error",
		"-f", "lavfi", "-i", "testsrc=size=320x240:rate=25:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-shortest",
		"-y", path,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg could not encode sample video: %v (%s)", err, string(out))
	}
	return path
}

func TestRunFFProbe_RealVideo(t *testing.T) {
	path := makeTestVideo(t)

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat sample video: %v", err)
	}

	output, err := runFFProbe(context.Background(), path)
	if err != nil {
		t.Fatalf("runFFProbe: %v", err)
	}
	if len(output) == 0 {
		t.Fatal("runFFProbe returned empty output")
	}

	analysis, err := buildAnalysis(output, info.Size())
	if err != nil {
		t.Fatalf("buildAnalysis: %v", err)
	}

	if analysis.VideoStream == nil {
		t.Fatal("expected a video stream")
	}
	if analysis.VideoStream.CodecName != "h264" {
		t.Errorf("video codec = %q, want h264", analysis.VideoStream.CodecName)
	}
	if analysis.VideoStream.Width != 320 || analysis.VideoStream.Height != 240 {
		t.Errorf("resolution = %dx%d, want 320x240",
			analysis.VideoStream.Width, analysis.VideoStream.Height)
	}
	if len(analysis.AudioStreams) != 1 {
		t.Fatalf("audio streams = %d, want 1", len(analysis.AudioStreams))
	}
	if analysis.AudioStreams[0].CodecName != "aac" {
		t.Errorf("audio codec = %q, want aac", analysis.AudioStreams[0].CodecName)
	}
	if analysis.DurationSeconds <= 0 {
		t.Errorf("duration = %v, want > 0", analysis.DurationSeconds)
	}
	if analysis.ContainerFormat == "" {
		t.Error("container format should not be empty")
	}
	if analysis.OverallBitrate <= 0 {
		t.Errorf("overall bitrate = %d, want > 0", analysis.OverallBitrate)
	}
	if analysis.SizeBytes != info.Size() {
		t.Errorf("size = %d, want %d", analysis.SizeBytes, info.Size())
	}
	if analysis.QualityLabel == "" {
		t.Error("quality label should not be empty")
	}
	if analysis.QualityScore <= 0 {
		t.Errorf("quality score = %d, want > 0", analysis.QualityScore)
	}
	if analysis.AnalyzedAt == "" {
		t.Error("analyzed_at should be populated")
	}
}

func TestRunFFProbe_MissingFile(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}

	if _, err := runFFProbe(context.Background(), filepath.Join(t.TempDir(), "absent.mp4")); err == nil {
		t.Fatal("expected an error probing a missing file")
	}
}

func TestRunFFProbe_EmptySource(t *testing.T) {
	if _, err := runFFProbe(context.Background(), ""); err == nil {
		t.Fatal("expected an error for an empty source")
	}
}

func TestBuildAnalysis_RejectsNonVideo(t *testing.T) {
	if _, err := buildAnalysis([]byte(`{"streams":[{"index":0,"codec_type":"audio","codec_name":"aac"}],"format":{"format_name":"mp3"}}`), 1024); err == nil {
		t.Fatal("expected an error when no video stream is present")
	}
}

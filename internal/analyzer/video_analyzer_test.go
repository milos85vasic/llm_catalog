package analyzer

import (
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

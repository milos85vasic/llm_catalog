package analyzer

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/hirochachacha/go-smb2"
)

// VideoAnalysis holds the complete analysis of a video file.
type VideoAnalysis struct {
	FormatName      string
	FormatLongName  string
	DurationSeconds float64
	OverallBitrate  int64
	SizeBytes       int64
	VideoStream     *StreamInfo
	AudioStreams    []StreamInfo
	SubtitleStreams []StreamInfo
	QualityLabel    string
	QualityScore    int
	HDRType         string
	HasHDR          bool
	ContainerFormat string
	AnalyzedAt      string
}

// StreamInfo represents a single stream (video, audio, subtitle).
type StreamInfo struct {
	Index           int
	CodecName       string
	CodecLongName   string
	Profile         string
	Level           string
	Width           int
	Height          int
	Bitrate         int64
	Framerate       float64
	Channels        int
	ChannelLayout   string
	SampleRate      int
	Language        string
	Title           string
	DefaultTrack    bool
	ForcedTrack     bool
	HearingImpaired bool
	PixFmt          string
	ColorSpace      string
	ColorPrimaries  string
	ColorTransfer   string
	HDRType         string
	DurationSeconds float64
	Tags            map[string]string
}

// FFProbeOutput represents the JSON output from ffprobe.
type FFProbeOutput struct {
	Streams []FFProbeStream `json:"streams"`
	Format  FFProbeFormat   `json:"format"`
}

type FFProbeStream struct {
	Index          int               `json:"index"`
	CodecName      string            `json:"codec_name"`
	CodecLongName  string            `json:"codec_long_name"`
	Profile        string            `json:"profile"`
	Level          int               `json:"level"`
	Width          int               `json:"width"`
	Height         int               `json:"height"`
	BitRate        string            `json:"bit_rate"`
	AvgFrameRate   string            `json:"avg_frame_rate"`
	Channels       int               `json:"channels"`
	ChannelLayout  string            `json:"channel_layout"`
	SampleRate     string            `json:"sample_rate"`
	StartTime      string            `json:"start_time"`
	Duration       string            `json:"duration"`
	PixFmt         string            `json:"pix_fmt"`
	ColorSpace     string            `json:"color_space"`
	ColorPrimaries string            `json:"color_primaries"`
	ColorTransfer  string            `json:"color_transfer"`
	FieldOrder     string            `json:"field_order"`
	Disposition    map[string]int    `json:"disposition"`
	Tags           map[string]string `json:"tags"`
	CodecType      string            `json:"codec_type"`
}

type FFProbeFormat struct {
	Filename       string            `json:"filename"`
	NbStreams      int               `json:"nb_streams"`
	NbPrograms     int               `json:"nb_programs"`
	FormatName     string            `json:"format_name"`
	FormatLongName string            `json:"format_long_name"`
	StartTime      string            `json:"start_time"`
	Duration       string            `json:"duration"`
	Size           string            `json:"size"`
	BitRate        string            `json:"bit_rate"`
	ProbeScore     int               `json:"probe_score"`
	Tags           map[string]string `json:"tags"`
}

// AnalyzeVideo analyzes a video file over SMB using ffprobe.
func AnalyzeVideo(ctx context.Context, share *smb2.Share, filePath string, fileSize int64) (*VideoAnalysis, error) {
	// Read a small chunk of the file for ffprobe to analyze
	// For full analysis we'd need the whole file, but we can use a pipe
	// For now, we'll use a temporary approach - download to temp file or use SMB pipe

	// Create a context with timeout
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	// Read the file content via SMB
	// Note: For large files, this could be slow. In production, we'd use a named pipe or HTTP range requests.
	// For now, we'll read the first 10MB which is usually enough for ffprobe to get stream info
	const readLimit = 10 * 1024 * 1024 // 10MB
	data, err := readFilePartial(share, filePath, readLimit)
	if err != nil {
		// If partial read fails, try reading the whole file (for smaller files)
		data, err = readFileFull(share, filePath)
		if err != nil {
			return nil, fmt.Errorf("read file for analysis: %w", err)
		}
	}

	// Run ffprobe on the data via stdin
	output, err := runFFProbe(ctx, data)
	if err != nil {
		slog.Warn("ffprobe failed, trying with full file", "path", filePath, "error", err)
		// Try with full file if partial failed
		fullData, err := readFileFull(share, filePath)
		if err != nil {
			return nil, fmt.Errorf("read full file: %w", err)
		}
		output, err = runFFProbe(ctx, fullData)
		if err != nil {
			return nil, fmt.Errorf("ffprobe on full file: %w", err)
		}
	}

	// Parse ffprobe output
	var probe FFProbeOutput
	if err := json.Unmarshal(output, &probe); err != nil {
		return nil, fmt.Errorf("parse ffprobe output: %w", err)
	}

	analysis := &VideoAnalysis{
		FormatName:      probe.Format.FormatName,
		FormatLongName:  probe.Format.FormatLongName,
		ContainerFormat: probe.Format.FormatName,
		SizeBytes:       fileSize,
		AnalyzedAt:      time.Now().UTC().Format(time.RFC3339),
		AudioStreams:    []StreamInfo{},
		SubtitleStreams: []StreamInfo{},
	}

	// Parse format info
	if probe.Format.Duration != "" {
		if d, err := strconv.ParseFloat(probe.Format.Duration, 64); err == nil {
			analysis.DurationSeconds = d
		}
	}
	if probe.Format.BitRate != "" {
		if b, err := strconv.ParseInt(probe.Format.BitRate, 10, 64); err == nil {
			analysis.OverallBitrate = b
		}
	}

	// Parse streams
	for _, s := range probe.Streams {
		stream := parseStream(s)
		switch s.CodecType {
		case "video":
			if analysis.VideoStream == nil {
				analysis.VideoStream = &stream
			}
		case "audio":
			analysis.AudioStreams = append(analysis.AudioStreams, stream)
		case "subtitle":
			analysis.SubtitleStreams = append(analysis.SubtitleStreams, stream)
		}
	}

	// Calculate quality
	if analysis.VideoStream != nil {
		analysis.QualityLabel, analysis.QualityScore = CalculateQuality(analysis.VideoStream, analysis.AudioStreams)
		analysis.HDRType = analysis.VideoStream.HDRType
		analysis.HasHDR = analysis.VideoStream.HDRType != ""
	}

	return analysis, nil
}

func parseStream(s FFProbeStream) StreamInfo {
	stream := StreamInfo{
		Index:           s.Index,
		CodecName:       s.CodecName,
		CodecLongName:   s.CodecLongName,
		Profile:         s.Profile,
		Level:           fmt.Sprintf("%d", s.Level),
		Width:           s.Width,
		Height:          s.Height,
		Channels:        s.Channels,
		ChannelLayout:   s.ChannelLayout,
		PixFmt:          s.PixFmt,
		ColorSpace:      s.ColorSpace,
		ColorPrimaries:  s.ColorPrimaries,
		ColorTransfer:   s.ColorTransfer,
		Tags:            s.Tags,
		DefaultTrack:    s.Disposition["default"] == 1,
		ForcedTrack:     s.Disposition["forced"] == 1,
		HearingImpaired: s.Disposition["hearing_impaired"] == 1,
	}

	// Parse bitrate
	if s.BitRate != "" {
		if b, err := strconv.ParseInt(s.BitRate, 10, 64); err == nil {
			stream.Bitrate = b
		}
	}

	// Parse framerate
	if s.AvgFrameRate != "" {
		parts := strings.Split(s.AvgFrameRate, "/")
		if len(parts) == 2 {
			if num, err1 := strconv.ParseFloat(parts[0], 64); err1 == nil {
				if den, err2 := strconv.ParseFloat(parts[1], 64); err2 == nil && den != 0 {
					stream.Framerate = num / den
				}
			}
		}
	}

	// Parse sample rate
	if s.SampleRate != "" {
		if sr, err := strconv.Atoi(s.SampleRate); err == nil {
			stream.SampleRate = sr
		}
	}

	// Parse duration
	if s.Duration != "" {
		if d, err := strconv.ParseFloat(s.Duration, 64); err == nil {
			stream.DurationSeconds = d
		}
	}

	// Parse language and title from tags
	if s.Tags != nil {
		stream.Language = s.Tags["language"]
		stream.Title = s.Tags["title"]
	}

	// Detect HDR from video stream
	if s.CodecType == "video" {
		stream.HDRType = detectHDR(s.ColorTransfer, s.ColorPrimaries, s.ColorSpace)
	}

	return stream
}

func detectHDR(colorTransfer, colorPrimaries, colorSpace string) string {
	// HDR detection based on color transfer characteristics
	ct := strings.ToLower(colorTransfer)
	cp := strings.ToLower(colorPrimaries)
	cs := strings.ToLower(colorSpace)

	// Dolby Vision
	if strings.Contains(ct, "dolby") || strings.Contains(cp, "dolby") {
		return "Dolby Vision"
	}
	// HDR10 (PQ / SMPTE ST 2084)
	if strings.Contains(ct, "smpte2084") || strings.Contains(ct, "pq") {
		return "HDR10"
	}
	// HLG (Hybrid Log-Gamma)
	if strings.Contains(ct, "arib-std-b67") || strings.Contains(ct, "hlg") {
		return "HLG"
	}
	// BT.2020 + PQ/BT.2100 often indicates HDR
	if strings.Contains(cs, "bt2020") || strings.Contains(cp, "bt2020") {
		if strings.Contains(ct, "pq") || strings.Contains(ct, "smpte2084") {
			return "HDR10"
		}
	}
	return ""
}

func runFFProbe(_ context.Context, _ []byte) ([]byte, error) {
	// Run ffprobe with stdin input
	// This is a simplified version - in production we'd use a proper pipe
	// For now, we'll write to a temp file and run ffprobe on it
	// TODO: Implement proper streaming via pipe
	return nil, fmt.Errorf("not implemented - requires temp file or pipe")
}

func readFilePartial(_ *smb2.Share, _ string, _ int64) ([]byte, error) {
	// Read first 'limit' bytes of file
	// This is a placeholder - actual implementation depends on smb2 API
	return nil, fmt.Errorf("not implemented")
}

func readFileFull(_ *smb2.Share, _ string) ([]byte, error) {
	// Read entire file
	return nil, fmt.Errorf("not implemented")
}

// CalculateQuality computes the quality label and score from video and audio streams.
func CalculateQuality(video *StreamInfo, audioStreams []StreamInfo) (label string, score int) {
	if video == nil {
		return "Unknown", 0
	}

	score = 0

	// Resolution score
	switch {
	case video.Width >= 3840 && video.Height >= 2160:
		score += 100 // 4K
	case video.Width >= 2560 && video.Height >= 1440:
		score += 85 // 1440p
	case video.Width >= 1920 && video.Height >= 1080:
		score += 70 // 1080p
	case video.Width >= 1280 && video.Height >= 720:
		score += 50 // 720p
	default:
		score += 30 // SD
	}

	// Codec bonus
	codec := strings.ToLower(video.CodecName)
	switch {
	case strings.Contains(codec, "av1"):
		score += 15
	case strings.Contains(codec, "hevc") || strings.Contains(codec, "h265"):
		score += 15 // Increased from 10
	case strings.Contains(codec, "vp9"):
		score += 10 // Increased from 8
	case strings.Contains(codec, "h264") || strings.Contains(codec, "avc") || strings.Contains(codec, "x264"):
		score += 8 // Increased from 5
	}

	// HDR bonus
	switch video.HDRType {
	case "Dolby Vision":
		score += 20 // Increased from 15
	case "HDR10":
		score += 15 // Increased from 10
	case "HLG":
		score += 8 // Increased from 5
	}

	// Audio bonus (best track)
	for _, a := range audioStreams {
		audioScore := 0
		acodec := strings.ToLower(a.CodecName)
		switch {
		case strings.Contains(acodec, "truehd"):
			audioScore = 20 // Increased from 15
		case strings.Contains(acodec, "dts-hd") || strings.Contains(acodec, "dtshd"):
			audioScore = 15 // Increased from 12
		case strings.Contains(acodec, "dts"):
			audioScore = 10 // Increased from 8
		case strings.Contains(acodec, "ac3") || strings.Contains(acodec, "eac3") || strings.Contains(acodec, "dd+"):
			audioScore = 8 // Increased from 5
		case strings.Contains(acodec, "aac"):
			audioScore = 5 // Increased from 3
		}
		if audioScore > 0 {
			score += audioScore
			break // Only count best audio track
		}
	}

	// Determine label based on score AND resolution
	is4K := video.Width >= 3840 && video.Height >= 2160
	is1080p := video.Width >= 1920 && video.Height >= 1080
	is720p := video.Width >= 1280 && video.Height >= 720

	switch {
	case is4K:
		switch {
		case score >= 160:
			label = "4K Remux HDR"
		case score >= 110:
			label = "4K WEB-DL"
		default:
			label = "4K WEBRip"
		}
	case is1080p:
		switch {
		case score >= 140:
			label = "1080p Remux"
		case score >= 120:
			label = "1080p BluRay"
		case score >= 100:
			label = "1080p WEB-DL"
		case score >= 80:
			label = "1080p WEBRip"
		default:
			label = "1080p SDR"
		}
	case is720p:
		switch {
		case score >= 90:
			label = "720p BluRay"
		case score >= 60:
			label = "720p WEB-DL"
		case score >= 50:
			label = "720p WEBRip"
		default:
			label = "720p SDR"
		}
	default:
		label = "SD"
	}

	return label, score
}

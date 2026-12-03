package analyzer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hirochachacha/go-smb2"

	"llm-catalog/internal/smb"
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

// ReadSeekCloser is the file-handle contract ServeMedia needs: random access
// reads so net/http can answer Range requests by seeking instead of buffering,
// plus release of the underlying handle.
//
// Both *os.File and *smb2.File satisfy it.
type ReadSeekCloser interface {
	io.ReadSeeker
	io.Closer
}

// MediaSource is the minimal subset of a remote share that ServeMedia and the
// analysis pipeline actually depend on: metadata for validation, and the ability
// to open a fresh handle per request.
//
// This interface exists so the loopback-serving path can be tested against a real
// local directory instead of requiring a live SMB session.
//
// *smb2.Share offers both operations but cannot satisfy MediaSource directly:
// Go has no covariant return types and Share.Open returns a concrete *smb2.File.
// Use SMBShare to adapt one.
type MediaSource interface {
	Open(name string) (ReadSeekCloser, error)
	Stat(name string) (os.FileInfo, error)
}

// smbMediaSource adapts *smb2.Share to MediaSource.
type smbMediaSource struct{ share *smb2.Share }

// SMBShare adapts an *smb2.Share to the MediaSource interface.
func SMBShare(share *smb2.Share) MediaSource { return smbMediaSource{share: share} }

func (s smbMediaSource) Open(name string) (ReadSeekCloser, error) {
	if s.share == nil {
		return nil, fmt.Errorf("smb: nil share")
	}
	// Convert explicitly: returning (f, err) directly would give a non-nil
	// interface wrapping a nil *smb2.File on error.
	f, err := s.share.Open(name)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func (s smbMediaSource) Stat(name string) (os.FileInfo, error) {
	if s.share == nil {
		return nil, fmt.Errorf("smb: nil share")
	}
	return s.share.Stat(name)
}

// AnalyzeVideo analyzes a video file over SMB using ffprobe.
//
// The remote file is exposed to ffprobe through a loopback HTTP server that
// implements Range requests, backed by the SMB handle. ffprobe therefore seeks
// exactly the bytes it needs (typically a few megabytes of header data) instead
// of the whole file being downloaded. Very large files are never pulled into
// memory.
func AnalyzeVideo(ctx context.Context, share *smb2.Share, filePath string, fileSize int64) (*VideoAnalysis, error) {
	if share == nil {
		return nil, fmt.Errorf("analyze %s: nil share", filePath)
	}
	return AnalyzeVideoFrom(ctx, SMBShare(share), filePath, fileSize)
}

// AnalyzeVideoFrom is AnalyzeVideo against any MediaSource.
func AnalyzeVideoFrom(ctx context.Context, source MediaSource, filePath string, fileSize int64) (*VideoAnalysis, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	url, stop, err := ServeMediaFrom(source, filePath, fileSize)
	if err != nil {
		return nil, fmt.Errorf("expose %s to ffprobe: %w", filePath, err)
	}
	defer stop()

	output, err := runFFProbe(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("probe %s: %w", filePath, err)
	}

	return buildAnalysis(output, fileSize)
}

// buildAnalysis parses raw ffprobe JSON into a VideoAnalysis.
func buildAnalysis(output []byte, fileSize int64) (*VideoAnalysis, error) {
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

	if analysis.VideoStream == nil {
		return nil, fmt.Errorf("ffprobe reported no video stream in %s", probe.Format.FormatName)
	}

	analysis.QualityLabel, analysis.QualityScore = CalculateQuality(analysis.VideoStream, analysis.AudioStreams)
	analysis.HDRType = analysis.VideoStream.HDRType
	analysis.HasHDR = analysis.VideoStream.HDRType != ""

	return analysis, nil
}

// ServeMedia exposes an SMB file over a loopback HTTP server that honours Range
// requests, returning the URL and a stop function.
//
// Both ffprobe and ffmpeg accept HTTP sources and seek through Range requests, so
// exposing the remote file this way lets any external tool read exactly the bytes
// it needs. Nothing is downloaded to disk or buffered in memory, which makes it
// safe for multi-gigabyte films.
//
// The caller must call the returned stop function to release the listener.
//
// fileSize is accepted for call-site compatibility and is deliberately not used
// for serving: the real length comes from the opened handle, which is the only
// value that cannot be stale.
func ServeMedia(share *smb2.Share, filePath string, fileSize int64) (string, func(), error) {
	if share == nil {
		return "", nil, fmt.Errorf("serve %s: nil share", filePath)
	}
	return ServeMediaFrom(SMBShare(share), filePath, fileSize)
}

// ServeMediaFrom is ServeMedia against any MediaSource.
func ServeMediaFrom(source MediaSource, filePath string, fileSize int64) (string, func(), error) {
	if source == nil {
		return "", nil, fmt.Errorf("serve %s: nil media source", filePath)
	}
	if strings.TrimSpace(filePath) == "" {
		return "", nil, fmt.Errorf("serve: empty file path")
	}

	remotePath := smb.NormalizePath(filePath)

	info, err := source.Stat(remotePath)
	if err != nil {
		return "", nil, fmt.Errorf("stat %s: %w", filePath, err)
	}
	if info.IsDir() {
		return "", nil, fmt.Errorf("%s is a directory", filePath)
	}
	if info.Size() == 0 {
		return "", nil, fmt.Errorf("%s is empty", filePath)
	}

	modTime := info.ModTime()

	mux := http.NewServeMux()
	mux.HandleFunc("/media", func(w http.ResponseWriter, r *http.Request) {
		// A fresh handle per request: net/http seeks each request's reader
		// independently, and ffprobe/ffmpeg open several ranges concurrently.
		f, openErr := source.Open(remotePath)
		if openErr != nil {
			http.Error(w, openErr.Error(), http.StatusInternalServerError)
			return
		}
		defer f.Close()
		http.ServeContent(w, r, filePath, modTime, f)
	})

	// Listen last: every validation failure above returns before a port is bound,
	// so a rejected input can never leak a listener.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, fmt.Errorf("listen loopback: %w", err)
	}

	// ReadHeaderTimeout bounds a client that connects and never sends a request.
	// WriteTimeout stays unset on purpose: range responses stream for as long as
	// the reader takes, and ffmpeg reads far slower than ffprobe.
	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if serveErr := server.Serve(listener); serveErr != nil && serveErr != http.ErrServerClosed {
			slog.Warn("loopback media server stopped", "error", serveErr)
		}
	}()

	url := "http://" + listener.Addr().String() + "/media"

	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := server.Shutdown(ctx); err != nil {
				slog.Warn("loopback media server shutdown failed", "error", err)
			}
		})
	}

	return url, stop, nil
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

// runFFProbe runs ffprobe over the supplied source and returns its JSON output.
//
// source may be a local filesystem path, an HTTP(S) URL, or "pipe:N". ffprobe
// seeks the input for most containers, so a plain in-memory buffer cannot be
// used: callers pass a seekable source instead. When the caller does supply raw
// bytes, they are spooled to a temporary file first.
func runFFProbe(ctx context.Context, source string) ([]byte, error) {
	if source == "" {
		return nil, fmt.Errorf("ffprobe: empty source")
	}

	cmd := exec.CommandContext(ctx, "ffprobe",
		"-v", "error",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		"-show_chapters",
		source,
	)

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("ffprobe %s: %s", source, msg)
	}
	return out, nil
}

// CalculateQuality computes the quality label and score from video and audio streams.
func CalculateQuality(video *StreamInfo, audioStreams []StreamInfo) (label string, score int) {
	if video == nil {
		return "Unknown", 0
	}

	score = 0

	// Resolution score
	switch {
	case video.Width >= 3400 || video.Height >= 1900:
		score += 100 // 4K
	case video.Width >= 2500 || video.Height >= 1400:
		score += 85 // 1440p
	case video.Width >= 1800 || video.Height >= 1000:
		score += 70 // 1080p, including letterboxed 2.39:1 (1920x800..816)
	case video.Width >= 1200 || video.Height >= 680:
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

	// Determine label based on score AND resolution.
	//
	// Classify by WIDTH, with tolerance. Requiring the height to reach 1080
	// mislabels every letterboxed film: a 2.39:1 1080p release is 1920x800..816,
	// so a height>=1080 test reported 720p for the majority of a real library.
	is4K := video.Width >= 3400 || video.Height >= 1900
	is1080p := !is4K && (video.Width >= 1800 || video.Height >= 1000)
	is720p := !is4K && !is1080p && (video.Width >= 1200 || video.Height >= 680)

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

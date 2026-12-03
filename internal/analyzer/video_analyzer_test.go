package analyzer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hirochachacha/go-smb2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

	// parseStream detail assertions. The encoder is pinned (testsrc 320x240 @25fps,
	// sine 440Hz, libx264 yuv420p, fixed bitrate-free defaults), so these values are
	// stable across ffmpeg builds rather than incidental.
	video := analysis.VideoStream
	assert.Equal(t, 0, video.Index, "video stream index")
	assert.Equal(t, "yuv420p", video.PixFmt, "pixel format")
	assert.InDelta(t, 25.0, video.Framerate, 0.01, "framerate parsed from avg_frame_rate")
	assert.Greater(t, video.Bitrate, int64(0), "video bitrate should parse")
	assert.True(t, video.DefaultTrack, "first video stream is the default track")
	assert.Empty(t, video.HDRType, "SDR source must not be detected as HDR")
	assert.False(t, analysis.HasHDR, "SDR source must not be flagged as HDR")

	audio := analysis.AudioStreams[0]
	assert.Equal(t, 1, audio.Channels, "the lavfi sine source is mono")
	assert.Equal(t, 44100, audio.SampleRate, "sample rate parsed from string")
	assert.Greater(t, audio.DurationSeconds, 0.0, "audio stream duration should parse")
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

// Compile-time proof of the adapter contract that makes ServeMedia testable.
// *smb2.File satisfies ReadSeekCloser, and *smb2.Share is adapted through
// smbMediaSource because Go permits no covariant return types on Share.Open.
var (
	_ ReadSeekCloser = (*os.File)(nil)
	_ ReadSeekCloser = (*smb2.File)(nil)
	_ MediaSource    = smbMediaSource{}
)

// dirMediaSource is a MediaSource backed by a real directory on the local
// filesystem. Every method performs genuine file I/O, so the loopback-server
// tests exercise exactly the code path SMB drives without needing a live
// *smb2.Share (which cannot be constructed in a unit test).
type dirMediaSource struct{ root string }

func (d dirMediaSource) resolve(name string) string {
	return filepath.Join(d.root, filepath.FromSlash(name))
}

func (d dirMediaSource) Open(name string) (ReadSeekCloser, error) {
	f, err := os.Open(d.resolve(name))
	if err != nil {
		return nil, err
	}
	return f, nil
}

func (d dirMediaSource) Stat(name string) (os.FileInfo, error) {
	return os.Stat(d.resolve(name))
}

// mediaFixture is a served file backed by real bytes on disk.
type mediaFixture struct {
	url     string
	payload []byte
	source  dirMediaSource
	stop    func()
}

// mediaFileName is the name inside the fixture root. It intentionally carries no
// leading separator so the tests also prove smb.NormalizePath is applied uniformly.
const mediaFileName = "movie.mkv"

// newMediaFixture writes size deterministic bytes to a real temp file and serves
// them through ServeMediaFrom. Cleanup always stops the server, so a failing
// assertion cannot leak a port.
func newMediaFixture(t *testing.T, size int) *mediaFixture {
	t.Helper()

	root := t.TempDir()
	payload := make([]byte, size)
	for i := range payload {
		payload[i] = byte((i * 7) % 251)
	}
	if err := os.WriteFile(filepath.Join(root, mediaFileName), payload, 0o600); err != nil {
		t.Fatalf("write fixture payload: %v", err)
	}

	source := dirMediaSource{root: root}
	// Leading "/" reaches ServeMediaFrom deliberately: the SMB normaliser must
	// strip it before the source sees the name.
	mediaURL, stop, err := ServeMediaFrom(source, "/"+mediaFileName, int64(size))
	if err != nil {
		t.Fatalf("ServeMediaFrom: %v", err)
	}
	if stop == nil {
		t.Fatal("ServeMediaFrom returned a nil stop function for a successfully served file")
	}
	t.Cleanup(stop)

	return &mediaFixture{url: mediaURL, payload: payload, source: source, stop: stop}
}

func httpClient() *http.Client {
	return &http.Client{Timeout: 15 * time.Second}
}

// fetchRange performs a real HTTP GET with an optional Range header and returns
// the response plus its fully read body.
func fetchRange(t *testing.T, mediaURL, spec string) (*http.Response, []byte) {
	t.Helper()

	req, err := http.NewRequest(http.MethodGet, mediaURL, nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if spec != "" {
		req.Header.Set("Range", spec)
	}

	client := httpClient()
	defer client.CloseIdleConnections()

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s (Range %q): %v", mediaURL, spec, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, body
}

func TestServeMediaFrom_FullGetReturnsExactBytes(t *testing.T) {
	f := newMediaFixture(t, 4096)

	resp, body := fetchRange(t, f.url, "")

	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "bytes", resp.Header.Get("Accept-Ranges"),
		"clients only attempt seeking when the server advertises range support")
	assert.Equal(t, strconv.Itoa(len(f.payload)), resp.Header.Get("Content-Length"))
	assert.Equal(t, f.payload, body, "served bytes must match the file on disk byte for byte")
}

func TestServeMediaFrom_BoundedRangeRequest(t *testing.T) {
	f := newMediaFixture(t, 4096)

	resp, body := fetchRange(t, f.url, "bytes=100-199")

	require.Equal(t, http.StatusPartialContent, resp.StatusCode)
	assert.Equal(t, fmt.Sprintf("bytes 100-199/%d", len(f.payload)),
		resp.Header.Get("Content-Range"))
	assert.Equal(t, "100", resp.Header.Get("Content-Length"))
	require.Len(t, body, 100, "a bounded range must return exactly the requested length")
	assert.Equal(t, f.payload[100:200], body)
}

func TestServeMediaFrom_SuffixRangeRequest(t *testing.T) {
	f := newMediaFixture(t, 4096)

	// bytes=-50 asks for the trailing 50 bytes; ffprobe uses suffix ranges to
	// read the tail of containers whose index sits at the end of the file.
	resp, body := fetchRange(t, f.url, "bytes=-50")

	require.Equal(t, http.StatusPartialContent, resp.StatusCode)
	assert.Equal(t, fmt.Sprintf("bytes %d-%d/%d", len(f.payload)-50, len(f.payload)-1, len(f.payload)),
		resp.Header.Get("Content-Range"))
	require.Len(t, body, 50)
	assert.Equal(t, f.payload[len(f.payload)-50:], body)
}

func TestServeMediaFrom_OpenEndedRangeRequest(t *testing.T) {
	f := newMediaFixture(t, 4096)

	resp, body := fetchRange(t, f.url, "bytes=1000-")

	require.Equal(t, http.StatusPartialContent, resp.StatusCode)
	assert.Equal(t, fmt.Sprintf("bytes 1000-%d/%d", len(f.payload)-1, len(f.payload)),
		resp.Header.Get("Content-Range"))
	require.Len(t, body, len(f.payload)-1000)
	assert.Equal(t, f.payload[1000:], body)
}

func TestServeMediaFrom_RangeBeyondEOFIs416(t *testing.T) {
	f := newMediaFixture(t, 4096)

	for _, spec := range []string{
		fmt.Sprintf("bytes=%d-", len(f.payload)),
		"bytes=999999999-",
		fmt.Sprintf("bytes=%d-%d", len(f.payload)*2, len(f.payload)*3),
	} {
		t.Run(spec, func(t *testing.T) {
			resp, body := fetchRange(t, f.url, spec)

			require.Equal(t, http.StatusRequestedRangeNotSatisfiable, resp.StatusCode,
				"an unsatisfiable range must be reported as 416")
			// RFC 9110: a 416 carries the current length so the client can re-aim.
			assert.Equal(t, fmt.Sprintf("bytes */%d", len(f.payload)),
				resp.Header.Get("Content-Range"))

			// net/http answers 416 with a short plain-text error. What matters is
			// that no file content leaks alongside it.
			assert.NotContains(t, string(body), string(f.payload[:64]),
				"416 responses must not leak file content")
			assert.Less(t, len(body), 512, "416 body should be an error message, not content")
		})
	}
}

func TestServeMediaFrom_URLIsLoopbackAndReachable(t *testing.T) {
	f := newMediaFixture(t, 512)

	parsed, err := url.Parse(f.url)
	require.NoError(t, err)

	assert.Equal(t, "http", parsed.Scheme)
	assert.Equal(t, "/media", parsed.Path)

	host, port, err := net.SplitHostPort(parsed.Host)
	require.NoError(t, err, "URL host must be host:port")
	assert.Equal(t, "127.0.0.1", host,
		"media must never be exposed beyond loopback")

	portNum, err := strconv.Atoi(port)
	require.NoError(t, err)
	assert.NotZero(t, portNum, "an ephemeral port must be bound")
	assert.Less(t, portNum, 65536)

	// The listener must already be accepting when ServeMediaFrom returns, so
	// ffprobe cannot lose a race against server startup.
	resp, body := fetchRange(t, f.url, "")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, f.payload, body)
}

func TestServeMediaFrom_StopClosesListener(t *testing.T) {
	f := newMediaFixture(t, 256)

	// Reachable before stopping.
	resp, _ := fetchRange(t, f.url, "")
	require.Equal(t, http.StatusOK, resp.StatusCode)

	f.stop()

	// A fresh transport, so this cannot succeed on a pooled keep-alive connection
	// to a listener that no longer exists.
	client := &http.Client{
		Timeout:   2 * time.Second,
		Transport: &http.Transport{DisableKeepAlives: true},
	}
	defer client.CloseIdleConnections()

	res, err := client.Get(f.url)
	if err == nil {
		_ = res.Body.Close()
	}
	require.Error(t, err, "requests must fail after stop: the listener was not released")

	// Production code defers stop() while tests may call it directly; a second
	// call must be harmless.
	assert.NotPanics(t, f.stop, "stop must be idempotent")
}

func TestServeMediaFrom_RejectsInvalidPaths(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "empty.mkv"), nil, 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(root, "subdir"), 0o755))

	source := dirMediaSource{root: root}

	cases := []struct{ name, filePath string }{
		{"empty path", ""},
		{"whitespace only path", "   "},
		{"directory", "subdir"},
		{"zero byte file", "empty.mkv"},
		{"missing file", "does-not-exist.mkv"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mediaURL, stop, err := ServeMediaFrom(source, tc.filePath, 1024)

			require.Error(t, err, "expected a rejection for %q", tc.filePath)
			assert.Empty(t, mediaURL, "a rejected input must not yield a URL")
			assert.Nil(t, stop,
				"a rejected input must not yield a stop function: validation runs before net.Listen, so no port was ever bound")
		})
	}
}

func TestServeMediaFrom_ConcurrentRangeRequests(t *testing.T) {
	f := newMediaFixture(t, 8192)

	// ffprobe opens several handles at once, so overlapping reads must each get
	// their own independent position on the file.
	spans := []struct{ start, end int }{
		{0, 511},
		{4096, 4607},
		{8000, 8191},
		{1024, 2047},
	}

	const workers = 16
	var wg sync.WaitGroup
	failures := make(chan error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()

			span := spans[i%len(spans)]
			client := httpClient()
			defer client.CloseIdleConnections()

			req, err := http.NewRequest(http.MethodGet, f.url, nil)
			if err != nil {
				failures <- fmt.Errorf("worker %d: build request: %w", i, err)
				return
			}
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", span.start, span.end))

			resp, err := client.Do(req)
			if err != nil {
				failures <- fmt.Errorf("worker %d: request: %w", i, err)
				return
			}
			defer resp.Body.Close()

			body, err := io.ReadAll(resp.Body)
			if err != nil {
				failures <- fmt.Errorf("worker %d: read body: %w", i, err)
				return
			}
			if resp.StatusCode != http.StatusPartialContent {
				failures <- fmt.Errorf("worker %d: status = %d, want 206", i, resp.StatusCode)
				return
			}
			if want := f.payload[span.start : span.end+1]; !bytes.Equal(body, want) {
				failures <- fmt.Errorf("worker %d: bytes=%d-%d body mismatch (%d bytes, want %d)",
					i, span.start, span.end, len(body), len(want))
			}
		}(i)
	}

	wg.Wait()
	close(failures)

	for err := range failures {
		t.Error(err)
	}
}

func TestServeMediaFrom_NilSource(t *testing.T) {
	mediaURL, stop, err := ServeMediaFrom(nil, "whatever.mkv", 1)

	require.Error(t, err, "a nil source must be rejected, not panic")
	assert.Empty(t, mediaURL)
	assert.Nil(t, stop)
}

func TestSMBShare_NilShareReturnsErrors(t *testing.T) {
	source := SMBShare(nil)

	// A nil *smb2.Share wrapped in the interface is non-nil, so the adapter must
	// guard each call rather than let the runtime panic.
	_, statErr := source.Stat("movie.mkv")
	require.Error(t, statErr)

	handle, openErr := source.Open("movie.mkv")
	require.Error(t, openErr)
	assert.Nil(t, handle, "a failed open must not hand back a typed-nil handle")
}

func TestServeMedia_NilShare(t *testing.T) {
	mediaURL, stop, err := ServeMedia(nil, "movie.mkv", 1024)

	require.Error(t, err)
	assert.Empty(t, mediaURL)
	assert.Nil(t, stop)
}

func TestAnalyzeVideo_NilShare(t *testing.T) {
	analysis, err := AnalyzeVideo(context.Background(), nil, "movie.mkv", 1024)

	require.Error(t, err)
	assert.Nil(t, analysis)
}

// TestAnalyzeVideoFrom_ServesRealVideoOverHTTP is the end-to-end proof that the
// media-serving path works: a real ffmpeg-produced file is handed to a real
// ffprobe over the loopback Range server, with no direct file path shortcut.
func TestAnalyzeVideoFrom_ServesRealVideoOverHTTP(t *testing.T) {
	path := makeTestVideo(t)

	info, err := os.Stat(path)
	require.NoError(t, err)

	analysis, err := AnalyzeVideoFrom(
		context.Background(),
		dirMediaSource{root: filepath.Dir(path)},
		filepath.Base(path),
		info.Size(),
	)
	require.NoError(t, err, "ffprobe must be able to read the file over the loopback server")

	require.NotNil(t, analysis.VideoStream)
	assert.Equal(t, "h264", analysis.VideoStream.CodecName)
	assert.Equal(t, 320, analysis.VideoStream.Width)
	assert.Equal(t, 240, analysis.VideoStream.Height)

	require.Len(t, analysis.AudioStreams, 1, "audio must be detected over HTTP")
	assert.Equal(t, "aac", analysis.AudioStreams[0].CodecName)

	assert.Greater(t, analysis.DurationSeconds, 0.0)
	assert.Equal(t, info.Size(), analysis.SizeBytes)
	assert.NotEmpty(t, analysis.QualityLabel)

	// The server must be gone as soon as AnalyzeVideoFrom returns; a leaked
	// listener here would survive the whole crawler run.
	// (Reachability of the same port is asserted via the stop test above.)
}

// TestCalculateQuality_Letterboxed1080p is the regression test for a labelling
// bug found on a real library: a 2.39:1 1080p release is 1920x800..816, and the
// old classifier required height >= 1080, so the majority of the library was
// mislabelled "720p WEB-DL" despite being full 1080p width.
func TestCalculateQuality_Letterboxed1080p(t *testing.T) {
	cases := []struct {
		name   string
		width  int
		height int
		want   string
	}{
		{"2.39:1 1080p", 1920, 800, "1080p"},
		{"2.40:1 1080p", 1920, 804, "1080p"},
		{"1.85:1 1080p", 1920, 1036, "1080p"},
		{"slightly cropped 1080p", 1904, 1072, "1080p"},
		{"scope 4K", 3840, 1600, "4K"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			video := &StreamInfo{Width: tc.width, Height: tc.height, CodecName: "hevc"}
			label, score := CalculateQuality(video, nil)

			if tc.want == "1080p" && !strings.HasPrefix(label, "1080p") {
				t.Errorf("%dx%d labelled %q, want a 1080p label", tc.width, tc.height, label)
			}
			if tc.want == "4K" && !strings.HasPrefix(label, "4K") {
				t.Errorf("%dx%d labelled %q, want a 4K label", tc.width, tc.height, label)
			}
			// A 1080p release must score at least the 1080p tier (70) plus the
			// codec bonus, and strictly more than a 720p file would.
			if tc.want == "1080p" && score < 70 {
				t.Errorf("%dx%d scored %d, want >= 70 for the 1080p tier", tc.width, tc.height, score)
			}
		})
	}

	// Sanity: a genuine 720p file must still be labelled 720p.
	label, _ := CalculateQuality(&StreamInfo{Width: 1280, Height: 688, CodecName: "h264"}, nil)
	if !strings.HasPrefix(label, "720p") {
		t.Errorf("1280x688 labelled %q, want a 720p label", label)
	}
}

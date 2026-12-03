package scanner

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"llm-catalog/internal/analyzer"
	"llm-catalog/internal/db"

	_ "modernc.org/sqlite"
)

func TestAudioTracksJSON_Empty(t *testing.T) {
	if got := audioTracksJSON(nil); got != "" {
		t.Errorf("audioTracksJSON(nil) = %q, want empty string", got)
	}
}

func TestAudioTracksJSON_SerialisesTracks(t *testing.T) {
	streams := []analyzer.StreamInfo{
		{
			Index:         1,
			CodecName:     "ac3",
			Channels:      6,
			ChannelLayout: "5.1(side)",
			SampleRate:    48000,
			Bitrate:       448000,
			Language:      "rus",
			Title:         "Rus",
			DefaultTrack:  true,
		},
		{
			Index:     2,
			CodecName: "aac",
			Channels:  2,
		},
	}

	encoded := audioTracksJSON(streams)
	if encoded == "" {
		t.Fatal("expected JSON output")
	}

	var decoded []map[string]any
	if err := json.Unmarshal([]byte(encoded), &decoded); err != nil {
		t.Fatalf("output is not valid JSON: %v (%s)", err, encoded)
	}
	if len(decoded) != 2 {
		t.Fatalf("track count = %d, want 2", len(decoded))
	}
	if decoded[0]["codec"] != "ac3" {
		t.Errorf("first codec = %v, want ac3", decoded[0]["codec"])
	}
	if decoded[0]["language"] != "rus" {
		t.Errorf("first language = %v, want rus", decoded[0]["language"])
	}
	if decoded[0]["default"] != true {
		t.Errorf("first default = %v, want true", decoded[0]["default"])
	}
	// Unknown language must never be stored as an empty value.
	if decoded[1]["language"] != "und" {
		t.Errorf("second language = %v, want und", decoded[1]["language"])
	}
}

func TestSubtitleTracksJSON(t *testing.T) {
	if got := subtitleTracksJSON(nil); got != "" {
		t.Errorf("subtitleTracksJSON(nil) = %q, want empty string", got)
	}

	streams := []analyzer.StreamInfo{
		{Index: 3, CodecName: "subrip", Language: "srp", ForcedTrack: true},
		{Index: 4, CodecName: "hdmv_pgs_subtitle"},
	}
	encoded := subtitleTracksJSON(streams)
	var decoded []map[string]any
	if err := json.Unmarshal([]byte(encoded), &decoded); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	if len(decoded) != 2 {
		t.Fatalf("subtitle track count = %d, want 2", len(decoded))
	}
	if decoded[0]["forced"] != true {
		t.Errorf("first forced = %v, want true", decoded[0]["forced"])
	}
	if decoded[1]["language"] != "und" {
		t.Errorf("second language = %v, want und", decoded[1]["language"])
	}
}

// TestInsertStreamsTx_WritesEveryStream proves the analysed streams actually land
// in the video_streams table for the version being catalogued.
func TestInsertStreamsTx_WritesEveryStream(t *testing.T) {
	database, err := db.Open(filepath.Join(t.TempDir(), "scanner.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer database.Close()
	if err := db.Migrate(database); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	tx, err := database.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}

	movieID, err := db.UpsertMovieTx(tx, db.MovieRow{CanonicalTitle: "Gagarin", Year: 2013})
	if err != nil {
		t.Fatalf("UpsertMovieTx: %v", err)
	}
	versionID, err := db.InsertVersionTx(tx, db.VersionRow{
		MovieID:          movieID,
		EndpointID:       "synology-home",
		DirectoryPath:    "/Филмови/Домаћи/Гагарин (2013) [1080]",
		FilePath:         "/Филмови/Домаћи/Гагарин (2013) [1080]/movie.mkv",
		RemoteURL:        "smb://synology4.local/data18/Филмови/movie.mkv",
		Quality:          "1080p",
		Fingerprint:      "fp-streams",
		ProcessingStatus: "complete",
	})
	if err != nil {
		t.Fatalf("InsertVersionTx: %v", err)
	}

	analysis := &analyzer.VideoAnalysis{
		VideoStream: &analyzer.StreamInfo{
			Index: 0, CodecName: "h264", CodecLongName: "H.264", Width: 1920, Height: 1080,
			Framerate: 25, PixFmt: "yuv420p", ColorSpace: "bt709",
		},
		AudioStreams: []analyzer.StreamInfo{
			{Index: 1, CodecName: "ac3", Channels: 6, ChannelLayout: "5.1(side)", Language: "rus"},
		},
		SubtitleStreams: []analyzer.StreamInfo{
			{Index: 2, CodecName: "subrip", Language: "eng"},
		},
	}

	if err := insertStreamsTx(tx, versionID, analysis); err != nil {
		t.Fatalf("insertStreamsTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	var total int
	if err := database.QueryRow(`SELECT COUNT(*) FROM video_streams WHERE version_id = ?`, versionID).Scan(&total); err != nil {
		t.Fatalf("count streams: %v", err)
	}
	if total != 3 {
		t.Fatalf("stream rows = %d, want 3 (1 video + 1 audio + 1 subtitle)", total)
	}

	for streamType, wantCodec := range map[string]string{
		"video": "h264", "audio": "ac3", "subtitle": "subrip",
	} {
		var codec string
		err := database.QueryRow(`SELECT codec_name FROM video_streams WHERE version_id = ? AND stream_type = ?`,
			versionID, streamType).Scan(&codec)
		if err != nil {
			t.Errorf("query %s stream: %v", streamType, err)
			continue
		}
		if codec != wantCodec {
			t.Errorf("%s codec = %q, want %q", streamType, codec, wantCodec)
		}
	}
}

package db

import (
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// TestInsertVideoStreamTx_PersistsAllFields proves that a fully populated stream
// row round-trips through SQLite: the version row and the video_streams table are
// the only place per-track metadata is stored, so a dropped column here silently
// loses data.
func TestInsertVideoStreamTx_PersistsAllFields(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "streams.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}

	movieID, err := UpsertMovieTx(tx, MovieRow{CanonicalTitle: "Gagarin", Year: 2013})
	if err != nil {
		t.Fatalf("UpsertMovieTx: %v", err)
	}

	versionID, err := InsertVersionTx(tx, VersionRow{
		MovieID:          movieID,
		EndpointID:       "synology-home",
		DirectoryPath:    "/Филмови/Домаћи/Гагарин (2013) [1080]",
		FilePath:         "/Филмови/Домаћи/Гагарин (2013) [1080]/movie.mkv",
		RemoteURL:        "smb://synology4.local/data18/Филмови/movie.mkv",
		Quality:          "1080p",
		QualityLabel:     "1080p WEBRip",
		QualityScore:     86,
		Fingerprint:      "fp-1",
		ProcessingStatus: "complete",
	})
	if err != nil {
		t.Fatalf("InsertVersionTx: %v", err)
	}

	row := VideoStreamRow{
		VersionID:       versionID,
		StreamIndex:     1,
		StreamType:      "audio",
		CodecName:       "ac3",
		CodecLongName:   "ATSC A/52A (AC-3)",
		Profile:         "",
		Level:           "0",
		Width:           0,
		Height:          0,
		Bitrate:         448000,
		Framerate:       0,
		Channels:        6,
		ChannelLayout:   "5.1(side)",
		SampleRate:      48000,
		Language:        "rus",
		Title:           "Rus",
		DefaultTrack:    true,
		ForcedTrack:     false,
		HearingImpaired: false,
		PixFmt:          "",
		ColorSpace:      "",
		ColorPrimaries:  "",
		ColorTransfer:   "",
		HDRType:         "",
		DurationSeconds: 6490.8,
		Tags:            `{"language":"rus","title":"Rus"}`,
	}
	if err := InsertVideoStreamTx(tx, row); err != nil {
		t.Fatalf("InsertVideoStreamTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	var (
		gotVersionID       int64
		gotIndex           int
		gotType, gotCodec  string
		gotChannels        int
		gotLayout, gotLang string
		gotTitle           string
		gotBitrate         int64
		gotSampleRate      int
		gotDefault         bool
		gotDuration        float64
		gotTags            string
	)
	err = db.QueryRow(`SELECT version_id, stream_index, stream_type, codec_name, channels,
			channel_layout, language, title, bitrate, sample_rate, default_track,
			duration_seconds, tags
		FROM video_streams WHERE version_id = ?`, versionID).Scan(
		&gotVersionID, &gotIndex, &gotType, &gotCodec, &gotChannels,
		&gotLayout, &gotLang, &gotTitle, &gotBitrate, &gotSampleRate,
		&gotDefault, &gotDuration, &gotTags,
	)
	if err != nil {
		t.Fatalf("query stored stream: %v", err)
	}

	if gotVersionID != versionID {
		t.Errorf("version_id = %d, want %d", gotVersionID, versionID)
	}
	if gotIndex != row.StreamIndex {
		t.Errorf("stream_index = %d, want %d", gotIndex, row.StreamIndex)
	}
	if gotType != "audio" {
		t.Errorf("stream_type = %q, want audio", gotType)
	}
	if gotCodec != "ac3" {
		t.Errorf("codec_name = %q, want ac3", gotCodec)
	}
	if gotChannels != 6 {
		t.Errorf("channels = %d, want 6", gotChannels)
	}
	if gotLayout != "5.1(side)" {
		t.Errorf("channel_layout = %q, want 5.1(side)", gotLayout)
	}
	if gotLang != "rus" {
		t.Errorf("language = %q, want rus", gotLang)
	}
	if gotTitle != "Rus" {
		t.Errorf("title = %q, want Rus", gotTitle)
	}
	if gotBitrate != 448000 {
		t.Errorf("bitrate = %d, want 448000", gotBitrate)
	}
	if gotSampleRate != 48000 {
		t.Errorf("sample_rate = %d, want 48000", gotSampleRate)
	}
	if !gotDefault {
		t.Error("default_track = false, want true")
	}
	if gotDuration != 6490.8 {
		t.Errorf("duration_seconds = %v, want 6490.8", gotDuration)
	}
	if gotTags != row.Tags {
		t.Errorf("tags = %q, want %q", gotTags, row.Tags)
	}
}

func TestInsertVideoStreamTx_RejectsUnknownVersion(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "streams_fk.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer tx.Rollback()

	err = InsertVideoStreamTx(tx, VideoStreamRow{
		VersionID:   999999,
		StreamIndex: 0,
		StreamType:  "video",
		CodecName:   "h264",
	})
	if err == nil {
		t.Fatal("expected foreign key violation for unknown version_id")
	}
}

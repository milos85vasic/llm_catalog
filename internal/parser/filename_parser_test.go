package parser

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseFilename(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		dir      string
		expected ParsedFilename
	}{
		{
			name:  "YTS 1080p BluRay",
			input: "The.Gate.1987.1080p.BluRay.x264-[YTS.AG].mp4",
			dir:   "Видео/Зарубежные/The Gate",
			expected: ParsedFilename{
				Title:        "The Gate",
				Year:         1987,
				QualityHint:  "1080P",
				SourceHint:   "BluRay",
				CodecHint:    "AVC",
				ReleaseGroup: "YTS",
				Confidence:   0.95,
			},
		},
		{
			name:  "GalaxyRG WEB-DL",
			input: "Rebel.Moon.Part.One.2023.1080p.NF.WEBRip.DD5.1.x264-GalaxyRG.mkv",
			dir:   "Видео/Зарубежные/Rebel Moon",
			expected: ParsedFilename{
				Title:        "Rebel Moon",
				Year:         2023,
				QualityHint:  "1080P",
				SourceHint:   "WEBRip",
				CodecHint:    "AVC",
				AudioHint:    "DD+",
				ReleaseGroup: "GalaxyRG",
				Part:         1,
				Confidence:   0.95,
			},
		},
		{
			name:  "Cyrillic title",
			input: "Гагарин.Первый.в.космосе.2013.BDRip.1080p.Rus.mkv",
			dir:   "Видео/Отечественные/Гагарин (2013) [1080]",
			expected: ParsedFilename{
				Title:       "Гагарин Первый в космосе",
				Year:        2013,
				QualityHint: "1080P",
				SourceHint:  "BluRay",
				Confidence:  0.9,
			},
		},
		{
			name:  "Multi-part",
			input: "Movie.Name.2020.Part.1.1080p.BluRay.x264-GROUP.mkv",
			dir:   "",
			expected: ParsedFilename{
				Title:        "Movie Name",
				Year:         2020,
				QualityHint:  "1080P",
				SourceHint:   "BluRay",
				CodecHint:    "AVC",
				ReleaseGroup: "GROUP",
				Part:         1,
				Confidence:   0.9,
			},
		},
		{
			name:  "4K HEVC HDR",
			input: "Movie.2021.4K.UHD.BluRay.HEVC.TrueHD.Atmos-GROUP.mkv",
			dir:   "",
			expected: ParsedFilename{
				Title:        "Movie",
				Year:         2021,
				QualityHint:  "4K",
				SourceHint:   "BluRay",
				CodecHint:    "HEVC",
				AudioHint:    "TRUEHD",
				ReleaseGroup: "GROUP",
				Confidence:   0.95,
			},
		},
		{
			name:  "WEB-DL with edition",
			input: "Movie.2022.Directors.Cut.1080p.WEB-DL.DDP5.1.x264-GROUP.mkv",
			dir:   "",
			expected: ParsedFilename{
				Title:        "Movie",
				Year:         2022,
				QualityHint:  "1080P",
				SourceHint:   "WEB-DL",
				CodecHint:    "AVC",
				AudioHint:    "DD+",
				EditionHint:  "Director's Cut",
				ReleaseGroup: "GROUP",
				Confidence:   0.95,
			},
		},
		{
			name:  "TV Series",
			input: "Show.Name.S01E05.1080p.WEBRip.x264-GROUP.mkv",
			dir:   "",
			expected: ParsedFilename{
				Title:        "Show Name",
				IsTV:         true,
				Season:       1,
				Episode:      5,
				QualityHint:  "1080P",
				SourceHint:   "WEBRip",
				CodecHint:    "AVC",
				ReleaseGroup: "GROUP",
			},
		},
		{
			name:  "Simple filename with year",
			input: "The Matrix (1999).mkv",
			dir:   "",
			expected: ParsedFilename{
				Title:      "The Matrix",
				Year:       1999,
				Confidence: 0.6,
			},
		},
		{
			name:  "Release group EVO",
			input: "Movie.2020.1080p.BluRay.x264-EVO.mkv",
			dir:   "",
			expected: ParsedFilename{
				Title:        "Movie",
				Year:         2020,
				QualityHint:  "1080P",
				SourceHint:   "BluRay",
				CodecHint:    "AVC",
				ReleaseGroup: "EVO",
				Confidence:   0.9,
			},
		},
		{
			name:  "Release group SPARKS",
			input: "Movie.2021.1080p.WEB-DL.DDP5.1.H264-SPARKS.mkv",
			dir:   "",
			expected: ParsedFilename{
				Title:        "Movie",
				Year:         2021,
				QualityHint:  "1080P",
				SourceHint:   "WEB-DL",
				CodecHint:    "AVC",
				AudioHint:    "DD+",
				ReleaseGroup: "SPARKS",
				Confidence:   0.9,
			},
		},
		{
			name:  "No year in filename",
			input: "Some.Movie.1080p.BluRay.x264-GROUP.mkv",
			dir:   "",
			expected: ParsedFilename{
				Title:        "Some Movie",
				QualityHint:  "1080P",
				SourceHint:   "BluRay",
				CodecHint:    "AVC",
				ReleaseGroup: "GROUP",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := ParseFilename(tc.input, tc.dir)

			// Title (exact match)
			assert.Equal(t, tc.expected.Title, result.Title, "Title mismatch")

			// Year (exact match)
			assert.Equal(t, tc.expected.Year, result.Year, "Year mismatch")

			// QualityHint (case-insensitive)
			if tc.expected.QualityHint != "" {
				assert.Equal(t, strings.ToUpper(tc.expected.QualityHint), strings.ToUpper(result.QualityHint), "QualityHint mismatch")
			}

			// SourceHint
			assert.Equal(t, tc.expected.SourceHint, result.SourceHint, "SourceHint mismatch")

			// CodecHint
			if tc.expected.CodecHint != "" {
				assert.Equal(t, tc.expected.CodecHint, result.CodecHint, "CodecHint mismatch")
			}

			// AudioHint
			if tc.expected.AudioHint != "" {
				assert.Equal(t, tc.expected.AudioHint, result.AudioHint, "AudioHint mismatch")
			}

			// ReleaseGroup
			if tc.expected.ReleaseGroup != "" {
				assert.Equal(t, tc.expected.ReleaseGroup, result.ReleaseGroup, "ReleaseGroup mismatch")
			}

			// Part
			assert.Equal(t, tc.expected.Part, result.Part, "Part mismatch")

			// EditionHint
			if tc.expected.EditionHint != "" {
				assert.Equal(t, tc.expected.EditionHint, result.EditionHint, "EditionHint mismatch")
			}

			// IsTV
			assert.Equal(t, tc.expected.IsTV, result.IsTV, "IsTV mismatch")

			// Season/Episode for TV
			if tc.expected.IsTV {
				assert.Equal(t, tc.expected.Season, result.Season, "Season mismatch")
				assert.Equal(t, tc.expected.Episode, result.Episode, "Episode mismatch")
			}

			// Confidence (allow delta)
			if tc.expected.Confidence > 0 {
				assert.InDelta(t, tc.expected.Confidence, result.Confidence, 0.15, "Confidence mismatch")
			}
		})
	}
}

func TestParseFilenameEdgeCases(t *testing.T) {
	cases := []struct {
		name  string
		input string
		dir   string
		check func(t *testing.T, result ParsedFilename)
	}{
		{
			name:  "Empty filename",
			input: "",
			dir:   "",
			check: func(t *testing.T, result ParsedFilename) {
				assert.Equal(t, "", result.Title)
				assert.Equal(t, 0, result.Year)
			},
		},
		{
			name:  "Only extension",
			input: ".mkv",
			dir:   "",
			check: func(t *testing.T, result ParsedFilename) {
				assert.Equal(t, "", result.Title)
			},
		},
		{
			name:  "Year at start",
			input: "1999 The Matrix.mkv",
			dir:   "",
			check: func(t *testing.T, result ParsedFilename) {
				assert.Equal(t, 1999, result.Year)
				assert.Contains(t, result.Title, "Matrix")
			},
		},
		{
			name:  "Multiple years - picks first valid",
			input: "Movie 2020 2021.mkv",
			dir:   "",
			check: func(t *testing.T, result ParsedFilename) {
				assert.Equal(t, 2020, result.Year)
			},
		},
		{
			name:  "Filename with parentheses",
			input: "Movie (2020) [1080p].mkv",
			dir:   "",
			check: func(t *testing.T, result ParsedFilename) {
				assert.Equal(t, 2020, result.Year)
				assert.Equal(t, "1080P", result.QualityHint)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := ParseFilename(tc.input, tc.dir)
			tc.check(t, result)
		})
	}
}

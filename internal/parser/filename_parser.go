package parser

import (
	"fmt"
	"regexp"
	"strings"
)

// ParsedFilename holds the result of filename parsing.
type ParsedFilename struct {
	Title        string
	Year         int
	Confidence   float64
	QualityHint  string
	SourceHint   string
	CodecHint    string
	AudioHint    string
	EditionHint  string
	Part         int
	ReleaseGroup string
	IsTV         bool
	Season       int
	Episode      int
	RawParts     []string
}

// Known quality patterns
var qualityPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^(4k|2160p|uhd)$`),
	regexp.MustCompile(`(?i)^(1440p|1080p|720p|480p|576p)$`),
	regexp.MustCompile(`(?i)^(hd|sd)$`),
}

// Known source patterns
var sourcePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^(bluray|blu-ray|bdrip|bdr|bdremux)$`),
	regexp.MustCompile(`(?i)^(web-dl|webdl)$`),
	regexp.MustCompile(`(?i)^(webrip|web-rip)$`),
	regexp.MustCompile(`(?i)^(hdtv|hdtvrip)$`),
	regexp.MustCompile(`(?i)^(dvdrip|dvd|dvdremux)$`),
	regexp.MustCompile(`(?i)^(hdrip)$`),
	regexp.MustCompile(`(?i)^(tvrip)$`),
}

// Known codec patterns
var codecPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^(x265|h265|hevc)$`),
	regexp.MustCompile(`(?i)^(x264|h264|avc)$`),
	regexp.MustCompile(`(?i)^(vp9|vp8)$`),
	regexp.MustCompile(`(?i)^(av1)$`),
	regexp.MustCompile(`(?i)^(mpeg2|mpeg4)$`),
	regexp.MustCompile(`(?i)^(divx|xvid)$`),
}

// Known audio patterns
var audioPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^(truehd|dolby\s*truehd)$`),
	regexp.MustCompile(`(?i)^(atmos)$`),
	regexp.MustCompile(`(?i)^(dts-hd\s*ma|dts-hd|dtshd)$`),
	regexp.MustCompile(`(?i)^(dts\s*es|dts\s*96|dts)$`),
	regexp.MustCompile(`(?i)^(ddp|dd\+|eac3|ac3|dolby\s*digital\s*plus)$`),
	regexp.MustCompile(`(?i)^(aac|aac\s*lc|he-aac)$`),
	regexp.MustCompile(`(?i)^(flac)$`),
	regexp.MustCompile(`(?i)^(mp3)$`),
	regexp.MustCompile(`(?i)^(ac3|dd)$`),
	regexp.MustCompile(`(?i)^(dd5)$`),
	regexp.MustCompile(`(?i)^(ddp5)$`),
}

// Known edition patterns
var editionPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^(director'?s?\s*cut)$`),
	regexp.MustCompile(`(?i)^(extended\s*(cut|edition)?)$`),
	regexp.MustCompile(`(?i)^(theatrical\s*(cut|version)?)$`),
	regexp.MustCompile(`(?i)^(uncut|unrated)$`),
	regexp.MustCompile(`(?i)^(remastered)$`),
	regexp.MustCompile(`(?i)^(special\s*edition)$`),
	regexp.MustCompile(`(?i)^(collector'?s?\s*edition)$`),
	regexp.MustCompile(`(?i)^(anniversary\s*edition)$`),
	regexp.MustCompile(`(?i)^(limited\s*edition)$`),
	regexp.MustCompile(`(?i)^(criterion)$`),
	regexp.MustCompile(`(?i)^(directors?\s*cut)$`),
}

// Part patterns
var partPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^part[.\s_-]?(\d+)$`),
	regexp.MustCompile(`(?i)^cd[.\s_-]?(\d+)$`),
	regexp.MustCompile(`(?i)^disc[.\s_-]?(\d+)$`),
	regexp.MustCompile(`(?i)^part$`),
}

// Word number to digit mapping
var wordNumbers = map[string]int{
	"ONE": 1, "TWO": 2, "THREE": 3, "FOUR": 4, "FIVE": 5,
	"SIX": 6, "SEVEN": 7, "EIGHT": 8, "NINE": 9, "TEN": 10,
}

// TV patterns
var tvPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^(s|season)[.\s_-]?(\d+)$`),
	regexp.MustCompile(`(?i)^(e|ep|episode)[.\s_-]?(\d+)$`),
	regexp.MustCompile(`(?i)^(\d+)x(\d+)$`),
	regexp.MustCompile(`(?i)^s(\d+)e(\d+)$`),
}

// Year pattern
var yearPattern = regexp.MustCompile(`\b(19|20)\d{2}\b`)

// Common metadata tokens that are often split
var metadataTokens = map[string]bool{
	"NF": true, "NFWEB": true, "NFWEBRIP": true,
	"DD5": true, "DD5.1": true, "DDP5.1": true, "DDP5": true, "DD+": true, "DDP": true,
	"DTS": true, "DTSHD": true, "DTS-HD": true, "DTSHDMA": true,
	"TRUEHD": true, "ATMOS": true, "AC3": true, "DD": true, "AAC": true,
	"HEVC": true, "X265": true, "X264": true, "AVC": true, "H264": true, "H265": true,
	"VP9": true, "AV1": true,
	"WEB": true, "DL": true, "WEBDL": true, "WEB-DL": true,
	"WEBRIP": true, "WEB-RIP": true,
	"BLURAY": true, "BLU-RAY": true, "BDRIP": true, "BDR": true, "BDREMUX": true,
	"HDR": true, "HDR10": true, "DV": true, "DOVI": true, "DOLBYVISION": true,
	"REMUX":  true,
	"PROPER": true, "REPACK": true, "RERIP": true,
	"EXTENDED": true, "DIRECTORS": true, "DIRECTOR'S": true, "CUT": true,
	"UNRATED": true, "UNCUT": true,
	"RUSSIAN": true, "RUS": true, "ENG": true, "ENGLISH": true,
	"SUBBED": true, "SUBS": true,
	"GROUP": true, "GRP": true,
	"YTS": true, "YIFY": true, "AG": true, "MX": true, "LT": true, "AM": true,
	"GALAXYRG": true, "EVOLVE": true, "SPARKS": true, "NTB": true, "NTG": true,
	"GOPI": true, "SAHI": true,
	"DEFLATE": true, "EPSILON": true, "FRAMESTOR": true, "QMAN": true,
	"TAYTO": true, "CTRLHD": true, "DON": true, "HI10": true, "UHDBITS": true,
	"PART": true, "1": true, "2": true, "3": true, "4": true, "5": true, "6": true, "7": true, "8": true, "9": true,
}

// Additional metadata pattern detectors (regex-based, checked in first pass)
var metadataPatterns = []*regexp.Regexp{
	// File size: 1600MB, 1400MB, 4.7GB, etc.
	regexp.MustCompile(`(?i)^\d+(\.\d+)?(mb|gb)$`),
	// Bit depth: 10BIT, 12BIT, 8BIT
	regexp.MustCompile(`(?i)^\d+BIT$`),
	// Audio variants: AAC5, AAC2, DDP2, etc.
	regexp.MustCompile(`(?i)^(AAC|DDP|DD)(\d)$`),
	// Standalone codec parts: H (from H.264), 264, 265
	regexp.MustCompile(`^(H|264|265|X264|X265|HEVC|AVC)$`),
}
var releaseGroups = map[string]bool{
	"YTS": true, "YIFY": true, "YTS.AG": true, "YTS.MX": true, "YTS.LT": true, "YTS.AM": true,
	"AG": true, "MX": true, "LT": true, "AM": true,
	"GOPI": true, "SAHI": true,
	"GALAXYRG": true, "EVOLVE": true, "EVO": true, "SPARKS": true, "NTB": true, "NTG": true,
	"DEFLATE": true, "EPSILON": true, "FRAMESTOR": true, "QMAN": true,
	"TAYTO": true, "CTRLHD": true, "DON": true, "HI10": true, "UHDBITS": true,
	"HDC": true, "CHD": true, "HDS": true, "WIKI": true, "MIU": true,
	"RAF": true, "SIGMA": true, "MZABI": true, "TROLLHD": true, "HDB": true,
	"HDCLUB": true, "CHDBITS": true, "OURBITS": true, "HDTIME": true, "MTEAM": true,
	"HDCHINA": true, "TTG": true, "HDPOST": true, "HDAREA": true, "PTP": true,
	"KG": true, "SM": true, "ENIAHD": true, "PUBLICHD": true, "BARC0DE": true,
	"HDEX": true, "EBR": true, "ECISO": true, "GECKOS": true, "KILLERS": true,
	"LAMA": true, "MIST": true, "MRC": true, "N1C3": true, "NGB": true,
	"NODLABS": true, "NOGRP": true, "OBSIDIAN": true, "P2P": true,
	"PSYCHD": true, "RARBG": true, "REWARD": true, "ROVERS": true, "SA89": true,
	"SCREAM": true, "SECRECY": true, "SHADOW": true, "SIC": true, "SLEEPLESS": true,
	"SPRINTER": true, "STARS": true, "SWTYBLZ": true, "TERMINAL": true,
	"TITAN": true, "TOMMY": true, "TRIM": true, "TWISTED": true, "ULTRHD": true,
	"VENOM": true, "VISION": true, "W4F": true, "WB": true, "XEBEC": true, "ZQ": true,
	"GROUP": true, "GRP": true,
}

// ParseFilename parses a movie filename and extracts structured metadata.
func ParseFilename(filename, dirPath string) ParsedFilename {
	base := filename

	// Remove extension
	extIdx := strings.LastIndex(base, ".")
	if extIdx >= 0 {
		base = base[:extIdx]
	}

	// Normalize separators
	normalized := strings.NewReplacer(
		".", " ",
		"_", " ",
		"-", " ",
		"(", " ",
		")", " ",
		"[", " ",
		"]", " ",
		"{", " ",
		"}", " ",
	).Replace(base)

	// Split into parts
	parts := strings.Fields(normalized)
	var rawParts []string
	for _, p := range parts {
		if len(p) > 0 {
			rawParts = append(rawParts, p)
		}
	}

	result := ParsedFilename{
		RawParts:   rawParts,
		Confidence: 0.0,
	}

	// Track which parts are metadata
	isMetadata := make([]bool, len(parts))

	// First pass: identify all metadata tokens
	for i, part := range parts {
		upper := strings.ToUpper(part)

		// Check quality
		if result.QualityHint == "" {
			for _, re := range qualityPatterns {
				if re.MatchString(part) {
					result.QualityHint = normalizeQuality(part)
					isMetadata[i] = true
					break
				}
			}
		}

		// Check source
		if result.SourceHint == "" {
			for _, re := range sourcePatterns {
				if re.MatchString(part) {
					result.SourceHint = normalizeSource(part)
					isMetadata[i] = true
					break
				}
			}
		}

		// Check codec
		if result.CodecHint == "" {
			for _, re := range codecPatterns {
				if re.MatchString(part) {
					result.CodecHint = normalizeCodec(part)
					isMetadata[i] = true
					break
				}
			}
		}

		// Check audio
		if result.AudioHint == "" {
			for _, re := range audioPatterns {
				if re.MatchString(part) {
					result.AudioHint = normalizeAudio(part)
					isMetadata[i] = true
					break
				}
			}
		}

		// Check edition
		if result.EditionHint == "" {
			for _, re := range editionPatterns {
				if re.MatchString(part) {
					result.EditionHint = normalizeEdition(part)
					isMetadata[i] = true
					break
				}
			}
		}

		// Check part
		if result.Part == 0 {
			for _, re := range partPatterns {
				if re.MatchString(part) {
					matches := re.FindStringSubmatch(part)
					if len(matches) > 1 {
						var n int
						if _, err := fmt.Sscanf(matches[1], "%d", &n); err == nil {
							result.Part = n
						}
					}
					isMetadata[i] = true
					break
				}
			}
		}

		// Check TV
		if !result.IsTV {
			for _, re := range tvPatterns {
				if re.MatchString(part) {
					result.IsTV = true
					matches := re.FindStringSubmatch(part)
					if len(matches) >= 3 {
						if _, err := fmt.Sscanf(matches[1], "%d", &result.Season); err == nil {
						}
						if _, err := fmt.Sscanf(matches[2], "%d", &result.Episode); err == nil {
						}
					} else if len(matches) == 2 {
						if _, err := fmt.Sscanf(matches[1], "%d", &result.Episode); err == nil {
						}
					}
					isMetadata[i] = true
					break
				}
			}
		}

		// Check release group (case insensitive)
		if result.ReleaseGroup == "" {
			if releaseGroups[upper] {
				result.ReleaseGroup = part
				isMetadata[i] = true
			}
		}

		// Check common metadata tokens
		if metadataTokens[upper] {
			isMetadata[i] = true
		}

		// Check metadata patterns (size, bit depth, audio variants, codec parts)
		if !isMetadata[i] {
			for _, re := range metadataPatterns {
				if re.MatchString(part) {
					isMetadata[i] = true
					break
				}
			}
		}
	}

	// Special handling: "WEB" + "DL" = "WEB-DL"
	for i := 0; i < len(parts)-1; i++ {
		if strings.EqualFold(parts[i], "WEB") && strings.EqualFold(parts[i+1], "DL") {
			if result.SourceHint == "" {
				result.SourceHint = "WEB-DL"
			}
			isMetadata[i] = true
			isMetadata[i+1] = true
		}
	}

	// Special handling: "BD" + "RIP" = "BluRay"
	for i := 0; i < len(parts)-1; i++ {
		if strings.EqualFold(parts[i], "BD") && strings.EqualFold(parts[i+1], "RIP") {
			if result.SourceHint == "" {
				result.SourceHint = "BluRay"
			}
			isMetadata[i] = true
			isMetadata[i+1] = true
		}
	}

	// Second pass: handle "Part" + number/word, "Directors" + "Cut", release groups at end
	for i := 0; i < len(parts); i++ {
		// "Part" + number
		if strings.EqualFold(parts[i], "PART") && i+1 < len(parts) {
			if _, err := fmt.Sscanf(parts[i+1], "%d", new(int)); err == nil {
				if result.Part == 0 {
					fmt.Sscanf(parts[i+1], "%d", &result.Part)
				}
				isMetadata[i] = true
				isMetadata[i+1] = true
			} else {
				// Check for word numbers like "One", "Two"
				upper := strings.ToUpper(parts[i+1])
				if n, ok := wordNumbers[upper]; ok {
					if result.Part == 0 {
						result.Part = n
					}
					isMetadata[i] = true
					isMetadata[i+1] = true
				}
			}
		}
		// "Directors" + "Cut" = "Director's Cut"
		if strings.EqualFold(parts[i], "DIRECTORS") && i+1 < len(parts) && strings.EqualFold(parts[i+1], "CUT") {
			result.EditionHint = "Director's Cut"
			isMetadata[i] = true
			isMetadata[i+1] = true
		}
	}

	// Third pass: detect release group (prefer last occurrence, longest match)
	for i := len(parts) - 1; i >= 0; i-- {
		if result.ReleaseGroup == "" {
			upper := strings.ToUpper(parts[i])
			if releaseGroups[upper] {
				result.ReleaseGroup = parts[i]
				isMetadata[i] = true
				break
			}
		}
	}

	// Extract year (first valid year found)
	yearFound := false
	for i, part := range parts {
		if !yearFound && yearPattern.MatchString(part) {
			var y int
			if _, err := fmt.Sscanf(part, "%d", &y); err == nil && y >= 1900 && y <= 2100 {
				result.Year = y
				yearFound = true
				isMetadata[i] = true
				continue
			}
		}
	}

	// Context-aware digit restoration: a digit marked as metadata that is
	// adjacent to title words is likely part of the title (e.g., "Gate 2",
	// "Movie 1"), not a standalone part number.
	for i, part := range parts {
		if !isMetadata[i] {
			continue
		}
		if len(part) != 1 {
			continue
		}
		_, isDigit := part[0] >= '0' && part[0] <= '9', true
		if !isDigit {
			continue
		}
		leftTitle := i > 0 && !isMetadata[i-1]
		rightTitle := i < len(parts)-1 && !isMetadata[i+1]
		if leftTitle || rightTitle {
			isMetadata[i] = false
		}
	}

	// Build title from non-metadata parts
	var titleParts []string
	for i, part := range parts {
		if !isMetadata[i] {
			titleParts = append(titleParts, part)
		}
	}

	result.Title = strings.Join(titleParts, " ")
	result.Title = cleanupTitle(result.Title)

	// Calculate confidence
	result.Confidence = calculateConfidence(result)

	return result
}

func normalizeQuality(s string) string {
	upper := strings.ToUpper(s)
	switch upper {
	case "4K", "2160P", "UHD":
		return "4K"
	case "1440P", "1080P", "720P", "480P", "576P":
		return upper
	case "HD":
		return "720P"
	case "SD":
		return "480P"
	default:
		return upper
	}
}

func normalizeSource(s string) string {
	lower := strings.ToLower(s)
	switch {
	case strings.Contains(lower, "bluray") || strings.Contains(lower, "bdrip") || strings.Contains(lower, "bdr") || strings.Contains(lower, "bdremux"):
		return "BluRay"
	case strings.Contains(lower, "web-dl") || strings.Contains(lower, "webdl") || strings.Contains(lower, "web") && strings.Contains(lower, "dl"):
		return "WEB-DL"
	case strings.Contains(lower, "webrip") || strings.Contains(lower, "web-rip"):
		return "WEBRip"
	case strings.Contains(lower, "hdtv"):
		return "HDTV"
	case strings.Contains(lower, "dvd"):
		return "DVD"
	case strings.Contains(lower, "hdrip"):
		return "HDRip"
	default:
		return strings.Title(strings.ToLower(s))
	}
}

func normalizeCodec(s string) string {
	upper := strings.ToUpper(s)
	switch upper {
	case "X265", "H265", "HEVC":
		return "HEVC"
	case "X264", "H264", "AVC":
		return "AVC"
	case "VP9":
		return "VP9"
	case "AV1":
		return "AV1"
	default:
		return upper
	}
}

func normalizeAudio(s string) string {
	upper := strings.ToUpper(s)
	switch {
	case strings.Contains(upper, "TRUEHD") || strings.Contains(upper, "DOLBY TRUEHD"):
		return "TRUEHD"
	case strings.Contains(upper, "ATMOS"):
		return "ATMOS"
	case strings.Contains(upper, "DTS-HD") || strings.Contains(upper, "DTSHD"):
		return "DTS-HD MA"
	case strings.Contains(upper, "DTS"):
		return "DTS"
	case strings.Contains(upper, "DDP") || strings.Contains(upper, "DD+") || strings.Contains(upper, "EAC3") || strings.Contains(upper, "DOLBY DIGITAL PLUS") || strings.Contains(upper, "DD5"):
		return "DD+"
	case strings.Contains(upper, "AC3") || strings.Contains(upper, "DOLBY DIGITAL"):
		return "AC3"
	case strings.Contains(upper, "AAC"):
		return "AAC"
	case strings.Contains(upper, "FLAC"):
		return "FLAC"
	default:
		return upper
	}
}

func normalizeEdition(s string) string {
	lower := strings.ToLower(s)
	switch {
	case strings.Contains(lower, "director"):
		return "Director's Cut"
	case strings.Contains(lower, "extended"):
		return "Extended"
	case strings.Contains(lower, "theatrical"):
		return "Theatrical"
	case strings.Contains(lower, "uncut") || strings.Contains(lower, "unrated"):
		return "Uncut"
	case strings.Contains(lower, "remastered"):
		return "Remastered"
	case strings.Contains(lower, "special"):
		return "Special Edition"
	case strings.Contains(lower, "collector"):
		return "Collector's Edition"
	case strings.Contains(lower, "anniversary"):
		return "Anniversary Edition"
	case strings.Contains(lower, "limited"):
		return "Limited Edition"
	case strings.Contains(lower, "criterion"):
		return "Criterion"
	default:
		return strings.Title(strings.ToLower(s))
	}
}

func cleanupTitle(title string) string {
	// Remove any remaining metadata tokens from title
	words := strings.Fields(title)
	var cleaned []string
	for _, w := range words {
		upper := strings.ToUpper(w)
		// Skip known metadata tokens
		if metadataTokens[upper] {
			continue
		}
		// Skip quality patterns
		skip := false
		for _, re := range qualityPatterns {
			if re.MatchString(w) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		// Skip source patterns
		for _, re := range sourcePatterns {
			if re.MatchString(w) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		// Skip codec patterns
		for _, re := range codecPatterns {
			if re.MatchString(w) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		cleaned = append(cleaned, w)
	}
	return strings.Join(cleaned, " ")
}

func calculateConfidence(p ParsedFilename) float64 {
	confidence := 0.0

	// Base confidence
	if p.Title != "" {
		confidence += 0.2
	}
	if len(p.Title) > 3 {
		confidence += 0.1
	}

	// Year found
	if p.Year > 0 {
		confidence += 0.3
	}

	// Known source
	if p.SourceHint != "" {
		confidence += 0.15
	}

	// Known codec
	if p.CodecHint != "" {
		confidence += 0.1
	}

	// Release group recognized
	if p.ReleaseGroup != "" {
		confidence += 0.1
	}

	// Edition detected
	if p.EditionHint != "" {
		confidence += 0.05
	}

	// Cap at 1.0
	if confidence > 1.0 {
		confidence = 1.0
	}

	return confidence
}

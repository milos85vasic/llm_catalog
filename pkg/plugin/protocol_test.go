package plugin

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"llm-catalog/pkg/provider"
)

func TestEnvelopeRoundTrip(t *testing.T) {
	req := Request{
		Protocol: ProtocolVersion,
		ID:       18446744073709551615, // the largest id, to prove the field is 64-bit on the wire
		Method:   MethodSearch,
		Params:   json.RawMessage(`{"query":{"title":"matrix","year":1999}}`),
	}
	line, err := encodeLine(req)
	if err != nil {
		t.Fatalf("encodeLine: %v", err)
	}
	if !bytes.HasSuffix(line, []byte("\n")) {
		t.Fatalf("encoded request is not newline terminated: %q", line)
	}
	var got Request
	if err := json.Unmarshal(trimEOL(line), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Protocol != ProtocolVersion || got.ID != req.ID || got.Method != MethodSearch {
		t.Fatalf("round trip lost the envelope: %+v", got)
	}
	if string(got.Params) != string(req.Params) {
		t.Fatalf("round trip changed params: %s", got.Params)
	}
}

func TestRequestOmitsAbsentParams(t *testing.T) {
	line, err := encodeLine(Request{Protocol: ProtocolVersion, ID: 3, Method: MethodDescribe})
	if err != nil {
		t.Fatalf("encodeLine: %v", err)
	}
	if strings.Contains(string(line), "params") {
		t.Fatalf("a request with no params must not carry the field: %s", line)
	}
}

func TestResponseShapes(t *testing.T) {
	withResult, err := encodeLine(Response{ID: 5, Result: json.RawMessage(`{"state":"healthy"}`)})
	if err != nil {
		t.Fatalf("encode result response: %v", err)
	}
	if strings.Contains(string(withResult), `"error"`) {
		t.Fatalf("a result response must not carry an error field: %s", withResult)
	}
	withError, err := encodeLine(errorResponse(6, CodeNotFound, "no such film"))
	if err != nil {
		t.Fatalf("encode error response: %v", err)
	}
	if strings.Contains(string(withError), `"result"`) {
		t.Fatalf("an error response must not carry a result field: %s", withError)
	}
	var decoded Response
	if err := json.Unmarshal(trimEOL(withError), &decoded); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	if decoded.Error == nil || decoded.Error.Code != CodeNotFound || decoded.Error.Message != "no such film" {
		t.Fatalf("error response lost its body: %+v", decoded)
	}
}

func TestReadBoundedLine(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		limit      int
		bufSize    int
		want       []byte
		wantEOF    bool
		wantViolat bool
	}{
		{name: "simple", input: "hello\n", limit: 32, want: []byte("hello")},
		{name: "crlf", input: "hello\r\n", limit: 32, want: []byte("hello")},
		{name: "empty line", input: "\n", limit: 32, want: []byte{}},
		{name: "exactly at cap", input: "abcd\n", limit: 5, want: []byte("abcd")},
		{name: "one over cap", input: "abcde\n", limit: 5, wantViolat: true},
		{name: "longer than the reader buffer", input: strings.Repeat("x", 200) + "\n", limit: 4096, bufSize: 16,
			want: []byte(strings.Repeat("x", 200))},
		{name: "longer than the cap across many chunks", input: strings.Repeat("x", 200) + "\n", limit: 100, bufSize: 16,
			wantViolat: true},
		{name: "clean eof", input: "", limit: 32, wantEOF: true},
		{name: "eof mid line", input: "no newline", limit: 32, wantViolat: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var r *bufio.Reader
			if tc.bufSize > 0 {
				r = bufio.NewReaderSize(strings.NewReader(tc.input), tc.bufSize)
			} else {
				r = bufio.NewReader(strings.NewReader(tc.input))
			}
			got, err := readBoundedLine(r, tc.limit)
			switch {
			case tc.wantEOF:
				if !errors.Is(err, io.EOF) {
					t.Fatalf("want io.EOF, got %v", err)
				}
				return
			case tc.wantViolat:
				var v *ViolationError
				if !errors.As(err, &v) {
					t.Fatalf("want a ViolationError, got %v", err)
				}
				if !errors.Is(err, ErrProtocolViolation) {
					t.Fatalf("violation must satisfy errors.Is(ErrProtocolViolation): %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !bytes.Equal(got, tc.want) {
				t.Fatalf("read %q, want %q", got, tc.want)
			}
		})
	}
}

func TestEncodeLineRejectsOversizedPayload(t *testing.T) {
	payload := strings.Repeat("y", MaxLineBytes)
	_, err := encodeLine(map[string]string{"blob": payload})
	var v *ViolationError
	if !errors.As(err, &v) {
		t.Fatalf("want a ViolationError for an over-cap line, got %v", err)
	}
}

func TestDecodeLineRejectsMalformedJSON(t *testing.T) {
	var dst Request
	err := decodeLine([]byte(`{"id":`), &dst)
	var v *ViolationError
	if !errors.As(err, &v) {
		t.Fatalf("want a ViolationError for malformed JSON, got %v", err)
	}
}

func TestManifestValidate(t *testing.T) {
	valid := Manifest{
		ID:           "example",
		Name:         "Example",
		Version:      "1.0.0",
		Kind:         string(provider.KindMetadata),
		Capabilities: []string{string(provider.CapSearch), string(provider.CapDetails)},
		Protocol:     ProtocolVersion,
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("a complete manifest must validate: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*Manifest)
		field  string
	}{
		{name: "no protocol", mutate: func(m *Manifest) { m.Protocol = "" }, field: "protocol"},
		{name: "foreign protocol", mutate: func(m *Manifest) { m.Protocol = "v2" }, field: "protocol"},
		{name: "no id", mutate: func(m *Manifest) { m.ID = "" }, field: "id"},
		{name: "no name", mutate: func(m *Manifest) { m.Name = "" }, field: "name"},
		{name: "no version", mutate: func(m *Manifest) { m.Version = "" }, field: "version"},
		{name: "unknown kind", mutate: func(m *Manifest) { m.Kind = "telepathy" }, field: "kind"},
		{name: "unknown capability", mutate: func(m *Manifest) { m.Capabilities = []string{"telepathy"} }, field: "capabilities"},
		{name: "chat cannot travel", mutate: func(m *Manifest) { m.Capabilities = []string{string(provider.CapChat)} }, field: "capabilities"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := valid
			m.Capabilities = append([]string{}, valid.Capabilities...)
			tc.mutate(&m)
			err := m.Validate()
			var me *ManifestError
			if !errors.As(err, &me) {
				t.Fatalf("want a ManifestError, got %v", err)
			}
			if me.Field != tc.field {
				t.Fatalf("ManifestError names field %q, want %q (%v)", me.Field, tc.field, err)
			}
			if !errors.Is(err, ErrInvalidManifest) {
				t.Fatalf("ManifestError must satisfy errors.Is(ErrInvalidManifest): %v", err)
			}
		})
	}
}

func TestManifestDeclaresAndCapabilities(t *testing.T) {
	m := Manifest{Capabilities: []string{string(provider.CapSearch), string(provider.CapArtwork)}}
	if !m.Declares(provider.CapSearch) || !m.Declares(provider.CapArtwork) {
		t.Fatalf("manifest must declare the capabilities it lists: %+v", m)
	}
	if m.Declares(provider.CapDetails) || m.Declares(provider.CapAvailability) {
		t.Fatalf("manifest must not claim a capability it does not list: %+v", m)
	}
	caps := m.ProviderCapabilities()
	if len(caps) != 2 || caps[0] != provider.CapSearch || caps[1] != provider.CapArtwork {
		t.Fatalf("ProviderCapabilities must preserve declared order, got %v", caps)
	}
	if got := (Manifest{}).ProviderCapabilities(); len(got) != 0 {
		t.Fatalf("an empty manifest must report no capabilities, got %v", got)
	}
}

func TestManifestIdentity(t *testing.T) {
	m := Manifest{ID: "tmdb", Name: "TMDB", Version: "2.1.0", Kind: string(provider.KindMetadata)}
	id := m.Identity()
	if id.ID != "tmdb" || id.Name != "TMDB" || id.Version != "2.1.0" || id.Kind != provider.KindMetadata {
		t.Fatalf("Identity lost a field: %+v", id)
	}
}

func TestWithDefaults(t *testing.T) {
	if got := (Manifest{}).withDefaults().Protocol; got != ProtocolVersion {
		t.Fatalf("withDefaults must supply the host's protocol, got %q", got)
	}
	if got := (Manifest{Protocol: "explicit"}).withDefaults().Protocol; got != "explicit" {
		t.Fatalf("withDefaults must not overwrite a stated protocol, got %q", got)
	}
}

func TestDTOConversionsRoundTrip(t *testing.T) {
	query := provider.Query{Title: "Spirited Away", Year: 2001, IMDbID: "tt0245429", TMDBID: 129, Language: "ja"}
	if got := queryFromDTO(queryToDTO(query)); got != query {
		t.Fatalf("query round trip changed value: %+v", got)
	}

	ref := provider.Ref{TMDBID: 603, IMDbID: "tt0133093", SimklID: 7, TraktID: 8, WatchmodeID: 9, Title: "The Matrix", Year: 1999}
	if got := refFromDTO(refToDTO(ref)); got != ref {
		t.Fatalf("ref round trip changed value: %+v", got)
	}

	candidate := provider.Candidate{
		ProviderID: "reference", ProviderName: "Reference", Title: "The Matrix", Year: 1999,
		TMDBID: 603, IMDbID: "tt0133093", Overview: "…", PosterURL: "https://example.invalid/p.jpg", Score: 0.75,
	}
	if got := candidateFromDTO(candidateToDTO(candidate)); got != candidate {
		t.Fatalf("candidate round trip changed value: %+v", got)
	}

	record := provider.Record{
		Title: "The Matrix", OriginalTitle: "The Matrix", Year: 1999, Overview: "…", Runtime: 136,
		Genres: []string{"Action"}, TMDBID: 603, IMDbID: "tt0133093",
		PosterURL: "https://example.invalid/p.jpg", BackdropURL: "https://example.invalid/b.jpg", Rating: 8.2,
	}
	gotRecord := recordFromDTO(recordToDTO(record))
	if gotRecord.Title != record.Title || gotRecord.Runtime != record.Runtime || len(gotRecord.Genres) != 1 || gotRecord.Genres[0] != "Action" || gotRecord.Rating != record.Rating {
		t.Fatalf("record round trip changed value: %+v", gotRecord)
	}

	offers := []provider.Availability{{ProviderName: "ExampleStream", Region: "US", OfferType: "flatrate", Price: 3.99, Currency: "USD", URL: "https://example.invalid/w"}}
	if got := availabilityFromDTO(availabilityToDTO(offers)); len(got) != 1 || got[0] != offers[0] {
		t.Fatalf("availability round trip changed value: %+v", got)
	}

	art := []provider.Artwork{{Type: "poster", URL: "https://example.invalid/p.jpg", Width: 500, Height: 750, Language: "en"}}
	if got := artworkFromDTO(artworkToDTO(art)); len(got) != 1 || got[0] != art[0] {
		t.Fatalf("artwork round trip changed value: %+v", got)
	}
}

func TestIdentifierPresence(t *testing.T) {
	if (QueryDTO{}).hasIdentifier() {
		t.Fatal("an empty query identifies nothing")
	}
	if !(QueryDTO{TMDBID: 1}).hasIdentifier() || !(QueryDTO{IMDbID: "tt1"}).hasIdentifier() || !(QueryDTO{Title: "x"}).hasIdentifier() {
		t.Fatal("a query with any identifier must be usable")
	}
	if (RefDTO{}).hasIdentifier() {
		t.Fatal("an empty ref identifies nothing")
	}
	for _, ref := range []RefDTO{{TMDBID: 1}, {IMDbID: "tt1"}, {SimklID: 1}, {TraktID: 1}, {WatchmodeID: 1}, {Title: "x"}} {
		if !ref.hasIdentifier() {
			t.Fatalf("ref %+v carries an identifier and must be usable", ref)
		}
	}
}

func TestViolationErrorUnwraps(t *testing.T) {
	err := error(&ViolationError{Reason: "boom"})
	if !errors.Is(err, ErrProtocolViolation) {
		t.Fatalf("ViolationError must unwrap to ErrProtocolViolation: %v", err)
	}
	if !strings.Contains(err.Error(), "boom") {
		t.Fatalf("ViolationError must carry its reason: %v", err)
	}
}

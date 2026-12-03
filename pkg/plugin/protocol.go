// Package plugin implements the out-of-process provider protocol: a third party writes a
// provider in any language, runs it as a local process, and this service uses it exactly
// like a built-in provider.
//
// # Wire format (v1)
//
// Newline-delimited JSON over a Unix stream socket. One JSON object per line; one request
// is answered by exactly one response, on the same connection, in order:
//
//	--> {"protocol":"llm-catalog.provider.v1","id":7,"method":"search","params":{"query":{"title":"matrix"}}}
//	<-- {"id":7,"result":{"candidates":[...]}}
//	<-- {"id":7,"error":{"code":"not_found","message":"no candidate named ..."}}
//
// Newline framing was chosen over gRPC or HTTP because it needs no dependencies, no port
// arbitration and no TLS story on a single-tenant host, while remaining implementable in
// about forty lines in any language. Each line is bounded (see MaxLineBytes) so a
// misbehaving peer cannot exhaust memory; a line that breaks the cap, or a response whose
// id does not match the request, is a protocol violation and is reported as a typed error
// (ViolationError), never as a silent success.
//
// Methods: describe, health, search, details, availability, artwork. See the Method*
// constants for the params and result body of each. Unknown fields in a request or a
// response object are ignored, so future versions can add fields without breaking peers;
// unknown methods and unparseable params are rejected with a protocol error code.
//
// # Layering
//
// The package depends on pkg/provider and the standard library only. client.go adapts a
// socket to provider.Searcher/Detailer/AvailabilityReporter/ArtworkLister, server.go is the
// reference host a plugin author can read as an executable specification, and
// conformance.go is the suite every external provider must pass.
package plugin

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"llm-catalog/pkg/provider"
)

// ProtocolVersion is the protocol identifier that appears in every request and in the
// manifest. It is versioned independently of the service: a peer that does not recognise
// the string must refuse the connection rather than guess.
const ProtocolVersion = "llm-catalog.provider.v1"

// MaxLineBytes is the largest single request or response line accepted by either peer,
// including its terminating newline.
//
// The cap exists because newline framing has no length prefix: without it a peer could be
// asked to buffer an unbounded line. Payloads are intentionally small — artwork is passed
// as URLs, not bytes — so 1 MiB leaves generous headroom while keeping the worst case
// bounded. A longer line is a protocol violation, never a retry.
const MaxLineBytes = 1024 * 1024

// Method names. Each value is part of the protocol and must not change.
const (
	// MethodDescribe returns the manifest. It takes no params and needs no capability;
	// every peer must answer it, because the client cannot even name the provider without it.
	MethodDescribe = "describe"
	// MethodHealth reports the provider's condition. It takes no params and needs no
	// capability: an unhealthy provider must still be able to say why.
	MethodHealth = "health"
	// MethodSearch takes SearchParams and returns SearchResult.
	MethodSearch = "search"
	// MethodDetails takes RefParams and returns DetailsResult.
	MethodDetails = "details"
	// MethodAvailability takes RefParams and returns AvailabilityResult.
	MethodAvailability = "availability"
	// MethodArtwork takes RefParams and returns ArtworkResult.
	MethodArtwork = "artwork"
)

// Error codes carried by ErrorBody.Code.
//
// They are deliberately few: a caller's reaction is what matters, and every code maps to
// one of three reactions — retry later (internal), stop calling this capability
// (unsupported, unknown_method), or treat as a healthy no-match (not_found).
const (
	// CodeInvalidRequest reports a request the peer could not parse or validate: bad JSON,
	// a wrong protocol string, or params missing a required field.
	CodeInvalidRequest = "invalid_request"
	// CodeUnknownMethod reports a method this peer does not know.
	CodeUnknownMethod = "unknown_method"
	// CodeProtocolViolation reports a peer-side framing violation, e.g. a line that broke
	// the size cap. Peers close the connection after sending it: the framing can no longer
	// be trusted.
	CodeProtocolViolation = "protocol_violation"
	// CodeNotFound reports a definitive "I do not know this movie". It is not a failure:
	// callers map it to a healthy empty result.
	CodeNotFound = "not_found"
	// CodeUnsupported reports a capability the provider does not declare.
	CodeUnsupported = "unsupported"
	// CodeInternal reports a provider-side failure the caller may retry.
	CodeInternal = "internal"
)

// Request is one line sent from caller to provider.
//
// Protocol is repeated on every request rather than negotiated once, so a peer that
// accidentally talks to the wrong socket finds out on the first call instead of after a
// successful handshake. ID is chosen by the caller and echoed unchanged by the provider;
// the caller rejects the response if the id differs, which is how a desynchronised or
// one-line-late peer is detected.
type Request struct {
	Protocol string          `json:"protocol"`
	ID       uint64          `json:"id"`
	Method   string          `json:"method"`
	Params   json.RawMessage `json:"params,omitempty"`
}

// Response is one line sent from provider to caller. Exactly one of Result and Error is
// present; a response carrying both, or neither, is a protocol violation.
type Response struct {
	ID     uint64          `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *ErrorBody      `json:"error,omitempty"`
}

// ErrorBody is the provider-side error of a response.
//
// Message is for a human reading a log; nothing in this service branches on it, and callers
// must branch on Code only.
type ErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Manifest is a provider's self-description, returned by MethodDescribe.
//
// Capabilities is the list of capability strings the provider declares (see
// provider.Capability). The client trusts it to route calls and refuses to claim a
// capability the manifest does not name, so a provider cannot be called for work it did not
// promise to do.
type Manifest struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Version      string   `json:"version"`
	Kind         string   `json:"kind"`
	Capabilities []string `json:"capabilities"`
	Protocol     string   `json:"protocol"`
}

// Identity projects the manifest onto the service's provider identity. Kind is passed
// through as declared; Validate has already rejected anything outside provider's set.
func (m Manifest) Identity() provider.Identity {
	return provider.Identity{
		ID:      m.ID,
		Name:    m.Name,
		Version: m.Version,
		Kind:    provider.Kind(m.Kind),
	}
}

// ProviderCapabilities converts the declared capability strings into the service's
// capability type, in declared order. It does not validate: Validate is the gate, and a
// caller that has not validated has no business routing calls.
func (m Manifest) ProviderCapabilities() []provider.Capability {
	if len(m.Capabilities) == 0 {
		return []provider.Capability{}
	}
	caps := make([]provider.Capability, len(m.Capabilities))
	for i, c := range m.Capabilities {
		caps[i] = provider.Capability(c)
	}
	return caps
}

// Declares reports whether the manifest names c. It is the check that makes
// provider.ErrUnsupported truthful instead of decorative.
func (m Manifest) Declares(c provider.Capability) bool {
	for _, have := range m.Capabilities {
		if provider.Capability(have) == c {
			return true
		}
	}
	return false
}

// Validate rejects a manifest this service cannot honour.
//
// It is strict on purpose: a manifest is the provider's only promise, so an empty id, an
// unknown kind, a capability this protocol cannot carry, or a foreign protocol version must
// fail loudly at registration rather than produce a provider that misbehaves mid-scan.
func (m Manifest) Validate() error {
	switch {
	case m.Protocol == "":
		return &ManifestError{Field: "protocol", Problem: "is empty"}
	case m.Protocol != ProtocolVersion:
		return &ManifestError{Field: "protocol", Problem: fmt.Sprintf("is %q, want %q", m.Protocol, ProtocolVersion)}
	case m.ID == "":
		return &ManifestError{Field: "id", Problem: "is empty"}
	case m.Name == "":
		return &ManifestError{Field: "name", Problem: "is empty"}
	case m.Version == "":
		return &ManifestError{Field: "version", Problem: "is empty"}
	}

	switch provider.Kind(m.Kind) {
	case provider.KindMetadata, provider.KindAvailability, provider.KindArtwork, provider.KindLLM:
	default:
		return &ManifestError{Field: "kind", Problem: fmt.Sprintf("%q is not one of metadata, availability, artwork, llm", m.Kind)}
	}

	for _, c := range m.Capabilities {
		switch cap := provider.Capability(c); cap {
		case provider.CapSearch, provider.CapDetails, provider.CapAvailability, provider.CapArtwork:
		case provider.CapChat:
			// Declaring chat is not a lie, but no v1 method carries it. Accepting the manifest
			// would create a provider that claims a capability this transport can never serve.
			return &ManifestError{Field: "capabilities", Problem: `declares "chat", which protocol ` + ProtocolVersion + " does not carry"}
		default:
			return &ManifestError{Field: "capabilities", Problem: fmt.Sprintf("%q is not a known capability", c)}
		}
	}
	return nil
}

// withDefaults fills fields Serve may supply on a Go author's behalf. It never invents an
// identity or a capability: only the protocol string, because a host built with Serve speaks
// exactly one protocol and forgetting to repeat it is a typing mistake, not a decision.
func (m Manifest) withDefaults() Manifest {
	if m.Protocol == "" {
		m.Protocol = ProtocolVersion
	}
	return m
}

// QueryDTO is the wire form of provider.Query.
//
// Wire types are separate from the provider types so the JSON field names are frozen by
// this file rather than by Go field names: a rename inside pkg/provider must not silently
// change what a Python or Rust plugin has to send.
type QueryDTO struct {
	Title    string `json:"title"`
	Year     int    `json:"year,omitempty"`
	IMDbID   string `json:"imdb_id,omitempty"`
	TMDBID   int    `json:"tmdb_id,omitempty"`
	Language string `json:"language,omitempty"`
}

// RefDTO is the wire form of provider.Ref.
type RefDTO struct {
	TMDBID      int    `json:"tmdb_id,omitempty"`
	IMDbID      string `json:"imdb_id,omitempty"`
	SimklID     int    `json:"simkl_id,omitempty"`
	TraktID     int    `json:"trakt_id,omitempty"`
	WatchmodeID int    `json:"watchmode_id,omitempty"`
	Title       string `json:"title,omitempty"`
	Year        int    `json:"year,omitempty"`
}

// hasIdentifier reports whether a query carries anything a search could use. A search with
// no title and no id has no answer, so both peers reject it instead of matching everything.
func (q QueryDTO) hasIdentifier() bool {
	return q.Title != "" || q.TMDBID != 0 || q.IMDbID != ""
}

// CandidateDTO is the wire form of provider.Candidate.
type CandidateDTO struct {
	ProviderID   string  `json:"provider_id"`
	ProviderName string  `json:"provider_name"`
	Title        string  `json:"title"`
	Year         int     `json:"year,omitempty"`
	TMDBID       int     `json:"tmdb_id,omitempty"`
	IMDbID       string  `json:"imdb_id,omitempty"`
	Overview     string  `json:"overview,omitempty"`
	PosterURL    string  `json:"poster_url,omitempty"`
	Score        float64 `json:"score,omitempty"`
}

// RecordDTO is the wire form of provider.Record.
type RecordDTO struct {
	Title         string   `json:"title"`
	OriginalTitle string   `json:"original_title,omitempty"`
	Year          int      `json:"year,omitempty"`
	Overview      string   `json:"overview,omitempty"`
	Runtime       int      `json:"runtime,omitempty"`
	Genres        []string `json:"genres,omitempty"`
	TMDBID        int      `json:"tmdb_id,omitempty"`
	IMDbID        string   `json:"imdb_id,omitempty"`
	PosterURL     string   `json:"poster_url,omitempty"`
	BackdropURL   string   `json:"backdrop_url,omitempty"`
	Rating        float64  `json:"rating,omitempty"`
}

// AvailabilityDTO is the wire form of provider.Availability.
type AvailabilityDTO struct {
	ProviderName string  `json:"provider_name"`
	Region       string  `json:"region,omitempty"`
	OfferType    string  `json:"offer_type,omitempty"`
	Price        float64 `json:"price,omitempty"`
	Currency     string  `json:"currency,omitempty"`
	URL          string  `json:"url,omitempty"`
}

// ArtworkDTO is the wire form of provider.Artwork.
type ArtworkDTO struct {
	Type     string `json:"type"`
	URL      string `json:"url"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
	Language string `json:"language,omitempty"`
}

// SearchParams is the params body of MethodSearch.
type SearchParams struct {
	Query QueryDTO `json:"query"`
}

// RefParams is the params body of MethodDetails, MethodAvailability and MethodArtwork.
type RefParams struct {
	Ref RefDTO `json:"ref"`
}

// SearchResult is the result body of MethodSearch.
//
// Results are objects rather than bare arrays so v1 can grow a field (truncation flags,
// warnings) without breaking every peer — "an array became an object" cannot be made
// backward compatible.
type SearchResult struct {
	Candidates []CandidateDTO `json:"candidates"`
}

// DetailsResult is the result body of MethodDetails.
type DetailsResult struct {
	Record RecordDTO `json:"record"`
}

// AvailabilityResult is the result body of MethodAvailability.
type AvailabilityResult struct {
	Offers []AvailabilityDTO `json:"offers"`
}

// ArtworkResult is the result body of MethodArtwork.
type ArtworkResult struct {
	Artwork []ArtworkDTO `json:"artwork"`
}

// HealthResult is the result body of MethodHealth. RetryAfter is RFC 3339 when present.
type HealthResult struct {
	State      string `json:"state"`
	Reason     string `json:"reason,omitempty"`
	RetryAfter string `json:"retry_after,omitempty"`
}

func queryToDTO(q provider.Query) QueryDTO {
	return QueryDTO{Title: q.Title, Year: q.Year, IMDbID: q.IMDbID, TMDBID: q.TMDBID, Language: q.Language}
}

func queryFromDTO(q QueryDTO) provider.Query {
	return provider.Query{Title: q.Title, Year: q.Year, IMDbID: q.IMDbID, TMDBID: q.TMDBID, Language: q.Language}
}

func refToDTO(r provider.Ref) RefDTO {
	return RefDTO{
		TMDBID:      r.TMDBID,
		IMDbID:      r.IMDbID,
		SimklID:     r.SimklID,
		TraktID:     r.TraktID,
		WatchmodeID: r.WatchmodeID,
		Title:       r.Title,
		Year:        r.Year,
	}
}

func refFromDTO(r RefDTO) provider.Ref {
	return provider.Ref{
		TMDBID:      r.TMDBID,
		IMDbID:      r.IMDbID,
		SimklID:     r.SimklID,
		TraktID:     r.TraktID,
		WatchmodeID: r.WatchmodeID,
		Title:       r.Title,
		Year:        r.Year,
	}
}

// hasIdentifier reports whether a ref carries anything a provider could resolve.
//
// It is the validation both peers share: a details call with no id and no title can only
// produce a fabricated answer, so it is rejected as an invalid request instead.
func (r RefDTO) hasIdentifier() bool {
	return r.TMDBID != 0 || r.IMDbID != "" || r.SimklID != 0 || r.TraktID != 0 || r.WatchmodeID != 0 || r.Title != ""
}

func candidateToDTO(c provider.Candidate) CandidateDTO {
	return CandidateDTO{
		ProviderID:   c.ProviderID,
		ProviderName: c.ProviderName,
		Title:        c.Title,
		Year:         c.Year,
		TMDBID:       c.TMDBID,
		IMDbID:       c.IMDbID,
		Overview:     c.Overview,
		PosterURL:    c.PosterURL,
		Score:        c.Score,
	}
}

func candidateFromDTO(c CandidateDTO) provider.Candidate {
	return provider.Candidate{
		ProviderID:   c.ProviderID,
		ProviderName: c.ProviderName,
		Title:        c.Title,
		Year:         c.Year,
		TMDBID:       c.TMDBID,
		IMDbID:       c.IMDbID,
		Overview:     c.Overview,
		PosterURL:    c.PosterURL,
		Score:        c.Score,
	}
}

func candidatesFromDTO(in []CandidateDTO) []provider.Candidate {
	out := make([]provider.Candidate, len(in))
	for i, c := range in {
		out[i] = candidateFromDTO(c)
	}
	return out
}

func recordToDTO(r provider.Record) RecordDTO {
	return RecordDTO{
		Title:         r.Title,
		OriginalTitle: r.OriginalTitle,
		Year:          r.Year,
		Overview:      r.Overview,
		Runtime:       r.Runtime,
		Genres:        r.Genres,
		TMDBID:        r.TMDBID,
		IMDbID:        r.IMDbID,
		PosterURL:     r.PosterURL,
		BackdropURL:   r.BackdropURL,
		Rating:        r.Rating,
	}
}

func recordFromDTO(r RecordDTO) provider.Record {
	return provider.Record{
		Title:         r.Title,
		OriginalTitle: r.OriginalTitle,
		Year:          r.Year,
		Overview:      r.Overview,
		Runtime:       r.Runtime,
		Genres:        r.Genres,
		TMDBID:        r.TMDBID,
		IMDbID:        r.IMDbID,
		PosterURL:     r.PosterURL,
		BackdropURL:   r.BackdropURL,
		Rating:        r.Rating,
	}
}

func availabilityFromDTO(in []AvailabilityDTO) []provider.Availability {
	out := make([]provider.Availability, len(in))
	for i, a := range in {
		out[i] = provider.Availability{
			ProviderName: a.ProviderName,
			Region:       a.Region,
			OfferType:    a.OfferType,
			Price:        a.Price,
			Currency:     a.Currency,
			URL:          a.URL,
		}
	}
	return out
}

func availabilityToDTO(in []provider.Availability) []AvailabilityDTO {
	out := make([]AvailabilityDTO, len(in))
	for i, a := range in {
		out[i] = AvailabilityDTO{
			ProviderName: a.ProviderName,
			Region:       a.Region,
			OfferType:    a.OfferType,
			Price:        a.Price,
			Currency:     a.Currency,
			URL:          a.URL,
		}
	}
	return out
}

func artworkFromDTO(in []ArtworkDTO) []provider.Artwork {
	out := make([]provider.Artwork, len(in))
	for i, a := range in {
		out[i] = provider.Artwork{
			Type:     a.Type,
			URL:      a.URL,
			Width:    a.Width,
			Height:   a.Height,
			Language: a.Language,
		}
	}
	return out
}

func artworkToDTO(in []provider.Artwork) []ArtworkDTO {
	out := make([]ArtworkDTO, len(in))
	for i, a := range in {
		out[i] = ArtworkDTO{
			Type:     a.Type,
			URL:      a.URL,
			Width:    a.Width,
			Height:   a.Height,
			Language: a.Language,
		}
	}
	return out
}

// ErrProtocolViolation is the sentinel behind every ViolationError: a peer broke the framing
// rules, so the answer cannot be trusted and is never returned as data.
var ErrProtocolViolation = errors.New("plugin: protocol violation")

// ViolationError names a specific framing break — an oversized line, a mismatched id, a
// response with both result and error, unparseable JSON.
//
// It is a distinct type rather than a formatted sentinel so a caller can log Reason, and so
// tests can assert on the violation without matching prose.
type ViolationError struct {
	// Reason says what broke, in terms an operator can act on.
	Reason string
}

// Error implements error.
func (e *ViolationError) Error() string {
	return fmt.Sprintf("%v: %s", ErrProtocolViolation, e.Reason)
}

// Unwrap allows errors.Is(err, ErrProtocolViolation).
func (e *ViolationError) Unwrap() error { return ErrProtocolViolation }

// ErrInvalidManifest is the sentinel behind every ManifestError.
var ErrInvalidManifest = errors.New("plugin: invalid manifest")

// ManifestError names the manifest field that made a provider unusable.
type ManifestError struct {
	// Field is the offending manifest field name.
	Field string
	// Problem says what is wrong with it.
	Problem string
}

// Error implements error.
func (e *ManifestError) Error() string {
	return fmt.Sprintf("%v: %s %s", ErrInvalidManifest, e.Field, e.Problem)
}

// Unwrap allows errors.Is(err, ErrInvalidManifest).
func (e *ManifestError) Unwrap() error { return ErrInvalidManifest }

// readBoundedLine reads one newline-terminated line, refusing to buffer more than limit
// bytes and returning it without its terminator.
//
// It returns io.EOF only when the stream ended cleanly at a line boundary; EOF in the middle
// of a line is a ViolationError, because a truncated line means the peer died mid-write and
// the next byte on the wire, if any, is not a request. Allocation is bounded by limit either
// way: the loop stops as soon as the cap is crossed, so a hostile peer costs at most one
// line's worth of memory.
func readBoundedLine(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(buf)+len(chunk) > limit {
			return nil, &ViolationError{Reason: fmt.Sprintf("line exceeds the %d byte cap", limit)}
		}
		buf = append(buf, chunk...)
		switch {
		case err == nil:
			return trimEOL(buf), nil
		case errors.Is(err, bufio.ErrBufferFull):
			// The reader's buffer filled before a newline; keep accumulating under the cap.
		case errors.Is(err, io.EOF):
			if len(buf) == 0 {
				return nil, io.EOF
			}
			return nil, &ViolationError{Reason: fmt.Sprintf("connection closed after %d bytes without a terminating newline", len(buf))}
		default:
			return nil, err
		}
	}
}

// trimEOL strips one trailing newline and one preceding carriage return, so a peer that
// sends CRLF is accommodated without loosening the frame.
func trimEOL(b []byte) []byte {
	if n := len(b); n > 0 && b[n-1] == '\n' {
		b = b[:n-1]
	}
	if n := len(b); n > 0 && b[n-1] == '\r' {
		b = b[:n-1]
	}
	return b
}

// encodeLine marshals v and appends the newline terminator, refusing to build an over-cap
// line. Checking here as well as on read means a peer can never be sent a line it would
// have to reject.
func encodeLine(v any) ([]byte, error) {
	payload, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("plugin: encode: %w", err)
	}
	if len(payload)+1 > MaxLineBytes {
		return nil, &ViolationError{Reason: fmt.Sprintf("outgoing line of %d bytes exceeds the %d byte cap", len(payload)+1, MaxLineBytes)}
	}
	return append(payload, '\n'), nil
}

// decodeLine unmarshals one line, reporting malformed JSON as a protocol violation rather
// than an ordinary error: a peer that cannot produce JSON cannot be reasoned with.
func decodeLine(line []byte, dst any) error {
	if err := json.Unmarshal(line, dst); err != nil {
		return &ViolationError{Reason: fmt.Sprintf("malformed JSON: %v", err)}
	}
	return nil
}

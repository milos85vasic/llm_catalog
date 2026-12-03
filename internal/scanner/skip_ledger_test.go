package scanner

import "testing"

// A scan must be able to account for every file it saw. Before unchanged files were counted,
// a file already in the catalogue produced no output at all: it was skipped at Debug level
// and omitted from the summary, so an operator asking "what happened to this file?" got
// silence and could only conclude something was wrong.
//
// This happened for real: an 8 GB film that was present on the share, listed correctly, and
// already catalogued, looked like a vanished file for exactly this reason.
func TestSkipLedger_CountsUnchangedFilesSeparately(t *testing.T) {
	s := &Scanner{}

	s.recordUnchanged("a.mkv")
	s.recordUnchanged("b.mkv")

	disc, unidentified := s.skipCounts()
	if unchanged := s.unchangedCount(); unchanged != 2 {
		t.Fatalf("unchanged = %d, want 2", unchanged)
	}
	// Counting unchanged files must not be confused with refusing a file: those two are
	// different outcomes and an operator acts on them differently.
	if disc != 0 || unidentified != 0 {
		t.Fatalf("disc = %d, unidentified = %d, want 0 and 0", disc, unidentified)
	}
}

// The summary arithmetic must be exact, so "processed" minus the skip counters leaves nothing
// unexplained.
func TestSkipLedger_ReasonsAreAdditive(t *testing.T) {
	s := &Scanner{}

	s.recordUnchanged("u1.mkv")
	s.recordSkip(skipDiscInternal, "BDMV/STREAM/00001.m2ts", "disc internal")
	s.recordSkip(skipUnidentified, "extras/clip.mkv", "year is zero")

	disc, unidentified := s.skipCounts()
	unchanged := s.unchangedCount()
	if disc+unidentified+unchanged != 3 {
		t.Fatalf("disc(%d)+unidentified(%d)+unchanged(%d) = %d, want 3",
			disc, unidentified, unchanged, disc+unidentified+unchanged)
	}
}

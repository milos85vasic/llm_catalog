package smb

import "testing"

// Catalogue paths are stored with a leading slash, but go-smb2 rejects a leading
// separator once it converts them to backslashes. Every share operation must go
// through NormalizePath, otherwise Stat/Open fail with
// "leading '\' is not allowed in this operation".
func TestNormalizePath(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"root slash", "/", "."},
		{"empty", "", "."},
		{"film root", "/Филмови", "Филмови"},
		{"nested", "/Филмови/Домаћи/Гагарин (2013) [1080]/movie.mkv", "Филмови/Домаћи/Гагарин (2013) [1080]/movie.mkv"},
		{"already relative", "Филмови/movie.mkv", "Филмови/movie.mkv"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizePath(tc.in); got != tc.want {
				t.Errorf("NormalizePath(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestNormalizePath_NoLeadingSeparator(t *testing.T) {
	for _, in := range []string{"/a/b", "/Филмови/x.mkv", "/"} {
		got := NormalizePath(in)
		if len(got) > 0 && got[0] == '/' {
			t.Errorf("NormalizePath(%q) = %q still starts with '/'", in, got)
		}
	}
}

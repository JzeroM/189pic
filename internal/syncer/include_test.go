package syncer

import "testing"

func TestNormalizeIncludeRules(t *testing.T) {
	cases := map[string]string{
		"":                        "",
		"   ":                     "",
		"; ;":                     "",
		"libitv":                  "libitv",
		" libitv ":                "libitv",
		"libitv;4K":               "libitv;4K",
		" libitv ; ; 4K ; libitv": "libitv;4K",
		"libitv;LibITV":           "libitv;LibITV",
	}
	for in, want := range cases {
		if got := NormalizeIncludeRules(in); got != want {
			t.Errorf("NormalizeIncludeRules(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMatchIncludeCaseSensitiveSubstringOR(t *testing.T) {
	cases := []struct {
		name  string
		rules string
		want  bool
	}{
		{"anything.mkv", "", true},
		{"anything.mkv", " ; ", true},
		{"Movie.libitv.1080p.mkv", "libitv", true},
		{"Movie.Libitv.1080p.mkv", "libitv", false},
		{"Movie.libITV.mkv", "libitv", false},
		{"Movie.libitv.mkv", "LibITV", false},
		{"Movie.4K.libitv.mkv", "4k;libitv", true},   // OR: second matches
		{"Movie.4K.HDR.mkv", "4k;HDR", true},         // OR: second matches
		{"Movie.libitv.4K.mkv", "4k;libitv", true},   // OR: second matches
		{"Movie.other.mkv", "libitv;4K", false},      // none match
		{"libitv", "libitv", true},                   // bare name
		{"xlibitvy.mkv", "libitv", true},             // substring not prefix
		{"Movie.mkv", " ; libitv ; ", false},         // empty items ignored
		{"Movie.LibITV.mkv", "libitv;LibITV", true},  // second case variant matches
		{"Movie.Libitv.mkv", "libitv;LibITV", false}, // neither exact case matches
		{"Movie.libITV.mkv", "libitv;LibITV", false}, // neither exact case matches
	}
	for _, c := range cases {
		if got := MatchInclude(c.name, c.rules); got != c.want {
			t.Errorf("MatchInclude(%q,%q) = %v, want %v", c.name, c.rules, got, c.want)
		}
	}
}

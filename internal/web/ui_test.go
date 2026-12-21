package web

import (
	"strings"
	"testing"
)

// TestMobileResponsiveUI pins the mobile-browser adaptation: the viewport meta
// and the responsive breakpoints must stay present so the console stays usable
// on phones.
func TestMobileResponsiveUI(t *testing.T) {
	css, err := uiFS.ReadFile("ui/style.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"@media (max-width: 900px)",
		"@media (max-width: 560px)",
		"grid-template-columns: 1fr",
	} {
		if !strings.Contains(string(css), want) {
			t.Fatalf("style.css missing mobile rule %q", want)
		}
	}

	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(html), "name=\"viewport\"") {
		t.Fatal("index.html missing viewport meta for mobile")
	}
}

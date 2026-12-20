package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestUIElementReferencesExist: every element id referenced by app.js must
// exist in index.html. A single missing id used to throw at script load and
// freeze the whole UI ("网页无法点击"), so this is enforced by test.
func TestUIElementReferencesExist(t *testing.T) {
	base := filepath.Join("ui")
	html, err := os.ReadFile(filepath.Join(base, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	js, err := os.ReadFile(filepath.Join(base, "app.js"))
	if err != nil {
		t.Fatal(err)
	}
	idRe := regexp.MustCompile(`id="([^"]+)"`)
	htmlIDs := map[string]bool{}
	for _, m := range idRe.FindAllStringSubmatch(string(html), -1) {
		htmlIDs[m[1]] = true
	}
	refRe := regexp.MustCompile(`\$\('#([A-Za-z0-9_-]+)'\)`)
	missing := map[string]bool{}
	for _, m := range refRe.FindAllStringSubmatch(string(js), -1) {
		if !htmlIDs[m[1]] {
			missing[m[1]] = true
		}
	}
	if len(missing) > 0 {
		var names []string
		for n := range missing {
			names = append(names, n)
		}
		t.Fatalf("app.js references missing elements: %s", strings.Join(names, ", "))
	}
}

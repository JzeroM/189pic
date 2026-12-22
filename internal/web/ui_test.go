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

// TestParallelFilesProgressUI pins the per-file live progress rendering so
// parallel transfers show every file instead of only the last one updated.
func TestParallelFilesProgressUI(t *testing.T) {
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"function renderFiles(files)",
		"renderFiles(j.live.files)",
		"renderFiles(live.files)",
		"renderFiles(a.files)",
	} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
	css, err := uiFS.ReadFile("ui/style.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{".file-rows", ".file-row", ".progress.thin", ".file-row-meta"} {
		if !strings.Contains(string(css), want) {
			t.Fatalf("style.css missing %q", want)
		}
	}
}

func TestWashSettingsUI(t *testing.T) {
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"washEnabled", "washBytes", "saveWashBtn", "洗码（改文件指纹防秒传）", "首次启用洗码或修改尾巴长度后"} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("index.html missing %q", want)
		}
	}
	js, err := uiFS.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"washEnabled: $('#washEnabled').checked", "washBytes: Number($('#washBytes').value) || 4096"} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
}

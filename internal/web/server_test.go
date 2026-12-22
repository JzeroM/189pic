package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/store"
	"github.com/JzeroM/189pic/internal/syncer"
)

func TestCleanPath(t *testing.T) {
	cases := map[string]string{
		"":               "/",
		"/":              "/",
		"电影":             "/电影",
		"/影视/电影/":        "/影视/电影",
		`\影视\电影\`:        "/影视/电影",
		"  /a//b/../c  ": "/a/b/../c",
	}
	for in, want := range cases {
		if got := cleanPath(in); got != want {
			t.Errorf("cleanPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestJobInputValidateModes(t *testing.T) {
	// interval mode with 0 minutes = continuous watch
	job, err := (&jobInput{
		Name: "监控", SourcePath: "/测试", TargetPath: "/test",
		TriggerMode: "interval", IntervalMinutes: 0,
	}).validate()
	if err != nil || job.TriggerMode != "interval" || job.IntervalMinutes != 0 {
		t.Fatalf("interval 0: %+v err=%v", job, err)
	}

	// cron mode requires an expression
	if _, err := (&jobInput{
		Name: "定时", SourcePath: "/a", TargetPath: "/b",
		TriggerMode: "cron",
	}).validate(); err == nil {
		t.Fatal("cron without expression must fail")
	}
	job, err = (&jobInput{
		Name: "定时", SourcePath: "/a", TargetPath: "/b",
		TriggerMode: "cron", Cron: "0 */6 * * *",
	}).validate()
	if err != nil || job.TriggerMode != "cron" {
		t.Fatalf("cron mode: %+v err=%v", job, err)
	}

	// legacy input without mode: cron expression implies cron mode
	job, err = (&jobInput{
		Name: "旧", SourcePath: "/a", TargetPath: "/b", Cron: "@daily",
	}).validate()
	if err != nil || job.TriggerMode != "cron" {
		t.Fatalf("legacy cron: %+v err=%v", job, err)
	}

	// negative interval rejected
	if _, err := (&jobInput{
		Name: "负", SourcePath: "/a", TargetPath: "/b",
		TriggerMode: "interval", IntervalMinutes: -1,
	}).validate(); err == nil {
		t.Fatal("negative interval must fail")
	}

	// unknown mode rejected
	if _, err := (&jobInput{
		Name: "怪", SourcePath: "/a", TargetPath: "/b", TriggerMode: "weird",
	}).validate(); err == nil {
		t.Fatal("unknown mode must fail")
	}
}

func TestSessionRoundTrip(t *testing.T) {
	s := &Server{secret: []byte("test-secret")}
	rec := httptest.NewRecorder()
	s.setSession(rec)
	resp := rec.Result()
	cookies := resp.Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies = %d", len(cookies))
	}
	req := httptest.NewRequest("GET", "/api/me", nil)
	req.AddCookie(cookies[0])
	if !s.validSession(req) {
		t.Fatal("valid session rejected")
	}

	// Tampered signature must fail.
	parts := strings.Split(cookies[0].Value, ".")
	req2 := httptest.NewRequest("GET", "/api/me", nil)
	req2.AddCookie(&http.Cookie{Name: "q2t_session", Value: parts[0] + "." + strings.Repeat("0", len(parts[1]))})
	if s.validSession(req2) {
		t.Fatal("tampered session accepted")
	}
}

func TestSettingsWashRoundTrip(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logs, _ := logx.New("")
	s := &Server{st: st, logs: logs, engine: syncer.New(st, logs), secret: []byte("x"), mux: http.NewServeMux()}

	put := func(body string) int {
		rec := httptest.NewRecorder()
		s.saveSettings(rec, httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(body)))
		return rec.Code
	}
	if code := put(`{"washEnabled":true,"washBytes":12345}`); code != http.StatusOK {
		t.Fatalf("save status = %d", code)
	}
	cfg := st.Config()
	if !cfg.WashEnabled || cfg.WashBytes != 12345 {
		t.Fatalf("wash config = %+v", cfg)
	}

	get := func() map[string]any {
		rec := httptest.NewRecorder()
		s.getSettings(rec, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
		var m map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := get()
	if m["washEnabled"] != true || m["washBytes"].(float64) != 12345 {
		t.Fatalf("settings response = %v / %v", m["washEnabled"], m["washBytes"])
	}

	// Clamp low/high values; non-positive falls back to the 4096 default.
	if code := put(`{"washBytes":1}`); code != http.StatusOK {
		t.Fatalf("low save status = %d", code)
	}
	if got := st.Config().WashBytes; got != 19 {
		t.Fatalf("low washBytes = %d, want 19", got)
	}
	if code := put(`{"washBytes":99999999}`); code != http.StatusOK {
		t.Fatalf("high save status = %d", code)
	}
	if got := st.Config().WashBytes; got != 1<<20 {
		t.Fatalf("high washBytes = %d, want %d", got, 1<<20)
	}
	if code := put(`{"washBytes":0,"washEnabled":false}`); code != http.StatusOK {
		t.Fatalf("zero save status = %d", code)
	}
	if got := st.Config(); got.WashEnabled || got.WashBytes != 4096 {
		t.Fatalf("zero normalisation = %+v", got)
	}
}

func TestJobInputValidateIncludeRules(t *testing.T) {
	job, err := (&jobInput{
		Name: "包含规则", SourcePath: "/a", TargetPath: "/b",
		TriggerMode: "interval", IncludeRules: " libitv ; ; 4K ; libitv ",
	}).validate()
	if err != nil {
		t.Fatal(err)
	}
	if job.IncludeRules != "libitv;4K" {
		t.Fatalf("includeRules = %q, want libitv;4K", job.IncludeRules)
	}
	// Empty rules mean no filtering.
	job, err = (&jobInput{
		Name: "无规则", SourcePath: "/a", TargetPath: "/b", TriggerMode: "interval",
	}).validate()
	if err != nil || job.IncludeRules != "" {
		t.Fatalf("empty includeRules = %q err=%v", job.IncludeRules, err)
	}
}

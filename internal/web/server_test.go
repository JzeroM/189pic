package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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

package web

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestTransferTianyiAccountCreatedWithoutCredentials(t *testing.T) {
	srv, _, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)
	rec, body := doJSON(t, handler, "POST", "/api/accounts", `{"provider":"tianyi","name":"扫码天翼","remark":"仅扫码"}`, ck)
	if rec.Code != http.StatusOK || body["id"] == nil {
		t.Fatalf("create tianyi without creds = %d %s", rec.Code, rec.Body.String())
	}
	acct := body["account"].(map[string]any)
	if acct["loggedIn"] != false || acct["hasPassword"] != false || acct["status"] != "logged_out" {
		t.Fatalf("new tianyi account = %v", acct)
	}
	if stringContains(rec.Body.String(), `"password"`) || stringContains(rec.Body.String(), `"username"`) {
		t.Fatalf("empty credentials must not be echoed: %s", rec.Body.String())
	}
}

func TestTransferWebAccountCRUDAndDefault(t *testing.T) {
	srv, _, _ := newTestServer(t)
	handler := srv.Handler()
	ck := loginCookie(t, handler)

	rec, body := doJSON(t, handler, "POST", "/api/accounts", `{"provider":"quark","name":"夸克一号","cookie":"__puus=secret1"}`, ck)
	if rec.Code != http.StatusOK || body["id"] == nil {
		t.Fatalf("create quark = %d %s", rec.Code, rec.Body.String())
	}
	if body["account"].(map[string]any)["isDefault"] != true {
		t.Fatalf("first quark account must be default: %s", rec.Body.String())
	}
	q1 := int64(body["id"].(float64))
	rec, body = doJSON(t, handler, "POST", "/api/accounts", `{"provider":"quark","name":"夸克二号","cookie":"__puus=secret2"}`, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("create quark2 = %d %s", rec.Code, rec.Body.String())
	}
	if body["account"].(map[string]any)["isDefault"] != false {
		t.Fatalf("second account must not be default: %s", rec.Body.String())
	}
	q2 := int64(body["id"].(float64))
	// One-click default swap; only one default remains.
	if rec, body = doJSON(t, handler, "POST", "/api/accounts/"+itoa(q2)+"/default", `{}`, ck); rec.Code != http.StatusOK || body["account"].(map[string]any)["isDefault"] != true {
		t.Fatalf("set default = %d %s", rec.Code, rec.Body.String())
	}
	rec, body = doJSON(t, handler, "GET", "/api/accounts?provider=quark", ``, ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body.String())
	}
	if stringContains(rec.Body.String(), "__puus") || stringContains(rec.Body.String(), "secret") {
		t.Fatalf("cookie leaked: %s", rec.Body.String())
	}
	var list []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) != 2 {
		t.Fatalf("accounts = %v", list)
	}
	defs := 0
	for _, a := range list {
		if b, _ := a["isDefault"].(bool); b {
			defs++
			if int64(a["id"].(float64)) != q2 {
				t.Fatalf("wrong default: %v", a)
			}
		}
	}
	if defs != 1 {
		t.Fatalf("default count = %d list=%v", defs, list)
	}
	// Delete default promotes the remaining account.
	if rec, _ = doJSON(t, handler, "DELETE", "/api/accounts/"+itoa(q2), ``, ck); rec.Code != http.StatusOK {
		t.Fatalf("delete default = %d %s", rec.Code, rec.Body.String())
	}
	rec, body = doJSON(t, handler, "GET", "/api/accounts?provider=quark", ``, ck)
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) != 1 || list[0]["isDefault"] != true || int64(list[0]["id"].(float64)) != q1 {
		t.Fatalf("promoted default = %v", list)
	}
	// Tianyi default is independent from Quark default.
	rec, body = doJSON(t, handler, "POST", "/api/accounts", `{"provider":"tianyi","name":"天翼一号","username":"13800001234","password":"pw"}`, ck)
	if rec.Code != http.StatusOK || body["account"].(map[string]any)["isDefault"] != true {
		t.Fatalf("create tianyi = %d %s", rec.Code, rec.Body.String())
	}
	if stringContains(rec.Body.String(), "13800001234") || stringContains(rec.Body.String(), `"password"`) {
		t.Fatalf("tianyi secrets leaked: %s", rec.Body.String())
	}
	_ = http.StatusOK
}

func stringContains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

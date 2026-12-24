package syncer

import (
	"path/filepath"
	"testing"

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/store"
)

func TestMultiAccountSelectionAndIsolation(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.UpdateConfig(func(c *store.Config) { c.QuarkCookie = "__puus=legacy" }); err != nil {
		t.Fatal(err)
	}
	logs, err := logx.New(filepath.Join(dir, "logs"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(logs.Close)
	e := New(st, logs)
	t.Cleanup(e.ReloadScheduler)
	// Migration created a default quark account and legacy jobs bind to it.
	defaults, _ := st.CloudAccounts("quark")
	if len(defaults) != 1 || defaults[0].Cookie != "__puus=legacy" {
		t.Fatalf("default quark migration = %+v", defaults)
	}
	// Second account has its own cookie and client.
	id2, err := st.SaveCloudAccount(&store.CloudAccount{Provider: "quark", Name: "小号", Cookie: "__puus=second"})
	if err != nil {
		t.Fatal(err)
	}
	q1, err := e.QuarkForJob(&store.Job{QuarkAccountID: defaults[0].ID})
	if err != nil || q1.Cookie() != "__puus=legacy" {
		t.Fatalf("q1 = %v err=%v", q1, err)
	}
	q2, err := e.QuarkForJob(&store.Job{QuarkAccountID: id2})
	if err != nil || q2.Cookie() != "__puus=second" {
		t.Fatalf("q2 = %v err=%v", q2, err)
	}
	if q1 == q2 {
		t.Fatal("two accounts must not share one client")
	}
	if _, err := e.QuarkForJob(&store.Job{QuarkAccountID: 9999}); err == nil {
		t.Fatal("missing explicit account must error instead of silently falling back")
	}
	// Job with id 0 falls back to the first managed account client.
	q0, err := e.QuarkForJob(&store.Job{})
	if err != nil || q0 == nil || q0.Cookie() != "__puus=legacy" {
		t.Fatalf("default account fallback = %v err=%v", q0, err)
	}
	// Editing the account's cookie updates the cached account client.
	if err := st.SetCloudAccountQuarkCookie(id2, "__puus=rotated"); err != nil {
		t.Fatal(err)
	}
	e.InvalidateAccountClients(id2)
	q2b, _ := e.QuarkForJob(&store.Job{QuarkAccountID: id2})
	if q2b.Cookie() != "__puus=rotated" {
		t.Fatalf("rotated cookie = %q", q2b.Cookie())
	}
}

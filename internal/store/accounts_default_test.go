package store

import (
	"path/filepath"
	"testing"
)

func TestCloudAccountDefaultLifecycle(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	a1, err := st.SaveCloudAccount(&CloudAccount{Provider: "quark", Name: "Q1", Cookie: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	a2, err := st.SaveCloudAccount(&CloudAccount{Provider: "quark", Name: "Q2", Cookie: "c2"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := st.CloudAccount(a1)
	if !got.IsDefault {
		t.Fatalf("first account must be default: %+v", got)
	}
	got2, _ := st.CloudAccount(a2)
	if got2.IsDefault {
		t.Fatalf("second account must not be default: %+v", got2)
	}
	if err := st.SetDefaultCloudAccount(a2); err != nil {
		t.Fatal(err)
	}
	def, _ := st.DefaultCloudAccount("quark")
	if def == nil || def.ID != a2 {
		t.Fatalf("default = %+v", def)
	}
	all, _ := st.CloudAccounts("quark")
	defs := 0
	for _, a := range all {
		if a.IsDefault {
			defs++
			if a.ID != a2 {
				t.Fatalf("wrong default %+v", a)
			}
		}
	}
	if defs != 1 {
		t.Fatalf("default count = %d", defs)
	}
	// Tianyi default is independent.
	t1, _ := st.SaveCloudAccount(&CloudAccount{Provider: "tianyi", Name: "T1", Username: "u", Password: "p"})
	td, _ := st.DefaultCloudAccount("tianyi")
	if td == nil || td.ID != t1 || !td.IsDefault {
		t.Fatalf("tianyi default = %+v", td)
	}
	// Deleting the default promotes the remaining account of the same provider.
	if err := st.DeleteCloudAccount(a2); err != nil {
		t.Fatal(err)
	}
	got, _ = st.CloudAccount(a1)
	if !got.IsDefault {
		t.Fatalf("remaining account should be promoted: %+v", got)
	}
	if err := st.SetDefaultCloudAccount(99999); err == nil {
		t.Fatal("missing account must fail")
	}
}

func TestLocalQuarkNoAutoPlaceholderAndCleanup(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// No local account is auto-created.
	if id, err := st.EnsureDefaultLocalQuarkAccount(); err != nil || id != 0 {
		t.Fatalf("empty store default local id = %d err=%v", id, err)
	}
	if list, _ := st.CloudAccounts("local_quark"); len(list) != 0 {
		t.Fatalf("placeholder auto-created: %+v", list)
	}
	// Legacy empty placeholder is cleaned; a real account is kept.
	ph, _ := st.SaveCloudAccount(&CloudAccount{Provider: "local_quark", Name: "本地默认夸克账号"})
	real, _ := st.SaveCloudAccount(&CloudAccount{Provider: "local_quark", Name: "真实账号", Cookie: "__puus=x"})
	st.CleanupLegacyLocalPlaceholder()
	got, _ := st.CloudAccount(ph)
	if got != nil {
		t.Fatalf("empty placeholder was not cleaned: %+v", got)
	}
	if g, _ := st.CloudAccount(real); g == nil || g.Cookie != "__puus=x" {
		t.Fatalf("real account lost: %+v", g)
	}
	// Referenced placeholder is preserved.
	ph2, _ := st.SaveCloudAccount(&CloudAccount{Provider: "local_quark", Name: "本地默认夸克账号"})
	if _, err := st.SaveShareTask(&ShareTask{Name: "t", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/a", Extensions: "mp4", QuarkAccountID: ph2}); err != nil {
		t.Fatal(err)
	}
	st.CleanupLegacyLocalPlaceholder()
	if g, _ := st.CloudAccount(ph2); g == nil {
		t.Fatalf("referenced placeholder must be kept")
	}
}

package config

import "testing"

func TestAdminListParsing(t *testing.T) {
	t.Setenv("VERCEL", "1")
	t.Setenv("TELEGRAM_SUPER_ADMIN_ID", "")
	f := t.TempDir() + "/missing.yml"
	for _, raw := range []string{"[1,0]", "[1,-2]", "[1,1]", "[1,2.0]", "null", "bad", "[]", `[1,"2"]`} {
		t.Setenv("TELEGRAM_SUPER_ADMIN_IDS", raw)
		if _, err := LoadConfig(f); err == nil {
			t.Fatalf("accepted invalid list %q", raw)
		}
	}
	t.Setenv("TELEGRAM_SUPER_ADMIN_IDS", "[5000000001,6000000002]")
	if _, e := LoadConfig(f); e != nil {
		t.Fatal(e)
	}
	t.Setenv("TELEGRAM_SUPER_ADMIN_ID", "123")
	if _, e := LoadConfig(f); e == nil {
		t.Fatal("ambiguous admin settings")
	}
	t.Setenv("TELEGRAM_SUPER_ADMIN_IDS", "")
	if _, e := LoadConfig(f); e != nil {
		t.Fatal(e)
	}
}

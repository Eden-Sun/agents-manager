package config_test

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func TestQuotaClaudeSectionParsesLikeRust(t *testing.T) {
	cfg, err := config.Parse([]byte("[quota.claude]\nno_five_hour = [\"cc0\", \"cc1\"]\n[quota.claude.plan_label]\ncc0 = \"Ultra\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Quota.Claude.NoFiveHour, []string{"cc0", "cc1"}) || cfg.Quota.Claude.PlanLabel["cc0"] != "Ultra" {
		t.Fatalf("%+v", cfg.Quota)
	}
	none, err := config.Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(none.Quota.Claude.NoFiveHour) != 0 || len(none.Quota.Claude.PlanLabel) != 0 {
		t.Fatalf("absent section must be empty: %+v", none.Quota)
	}
}

func TestQuotaFreshHotReloadsAndReturnsACopy(t *testing.T) {
	r, p := openTestReader(t, "[quota.claude]\nno_five_hour = [\"cc0\"]\n")
	got := r.QuotaFresh(context.Background())
	if !reflect.DeepEqual(got.Claude.NoFiveHour, []string{"cc0"}) {
		t.Fatalf("%+v", got)
	}
	got.Claude.NoFiveHour[0] = "mutated"
	if again := r.QuotaFresh(context.Background()); again.Claude.NoFiveHour[0] != "cc0" {
		t.Fatal("QuotaFresh must hand out a copy")
	}
	if err := os.WriteFile(p, []byte("[quota.claude]\nno_five_hour = [\"cc1\"]\n[quota.claude.plan_label]\ncc2 = \"Ultra\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(p, future, future); err != nil {
		t.Fatal(err)
	}
	got = r.QuotaFresh(context.Background())
	if !reflect.DeepEqual(got.Claude.NoFiveHour, []string{"cc1"}) || got.Claude.PlanLabel["cc2"] != "Ultra" {
		t.Fatalf("[quota] must hot reload like Rust quota_fresh: %+v", got)
	}
}

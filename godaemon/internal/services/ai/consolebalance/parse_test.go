package consolebalance

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func on(day string) *string { return &day }

func TestBillingPagesAreReadInEitherLanguage(t *testing.T) {
	for name, row := range map[string]struct {
		page    string
		outcome parseOutcome
		want    billing
	}{
		"english": {
			"Console\nSettings\nBilling\n\nCredit balance\nRemaining balance for API usage\n\n$0.00\n$96.99 promotional credit available\n\nBuy credits\n\nPromotional credits\nRemaining balance    Applies to\n    Expires on    Date granted\n$96.99 of $100.00\nAgent SDK, API, Batch API, Playground, Managed Agents\n    11/15/2026    10/14/2026\n",
			parseOK, billing{0, 96.99, []grant{{96.99, 100, on("2026-11-15")}}},
		},
		"purchased and several promotions": {
			"Credit balance\n$1,234.50\n$30.00 promotional credit available\nPromotional credits\n$10.00 of $20.00\nAPI\n12/01/2026\n10/01/2026\n$20.00 of $50.00\nAPI\n01/31/2027 10/20/2026\n",
			parseOK, billing{1234.5, 30, []grant{{10, 20, on("2026-12-01")}, {20, 50, on("2027-01-31")}}},
		},
		"chinese": {
			"額度餘額\n\n$12.34\n$96.99 促銷額度可用\n\n促銷額度\n剩餘餘額    適用於\n到期日    發放日期\n$96.99 / $100.00\nAgent SDK、API\n2026年11月15日    2026年10月14日\n",
			parseOK, billing{12.34, 96.99, []grant{{96.99, 100, on("2026-11-15")}}},
		},
		"ISO dates in swapped columns": {
			"信用額度餘額\n$0.00\n$5.00 優惠額度可用\n$5.00 共 $10.00\n2026-10-14   2026-11-15\n",
			parseOK, billing{0, 5, []grant{{5, 10, on("2026-11-15")}}},
		},
		"no promotion summary line": {
			"Credit balance\n$3.00\n$1.50 of $2.00\n11/15/2026 10/14/2026\n$2.50 of $5.00\n12/15/2026 10/14/2026\n",
			parseOK, billing{3, 4, []grant{{1.5, 2, on("2026-11-15")}, {2.5, 5, on("2026-12-15")}}},
		},
		"no promotions":         {"Credit balance\n$7.25\nBuy credits\n", parseOK, billing{7.25, 0, []grant{}}},
		"signed out":            {"Welcome back\nContinue with Google\nContinue with email\n", parseLoggedOut, billing{}},
		"signed out in chinese": {"歡迎回來\n使用 Google 繼續\n使用電子郵件繼續\n", parseLoggedOut, billing{}},
		"some other page":       {"Something completely different\n$5.00\n", parseFailed, billing{}},
		"empty":                 {"", parseFailed, billing{}},
		"still loading":         {"Credit balance\nloading...\n", parseFailed, billing{}},
	} {
		if got, outcome := parseBilling(row.page); outcome != row.outcome || !reflect.DeepEqual(got, row.want) {
			t.Errorf("%s: got %+v (%v), want %+v (%v)", name, got, outcome, row.want, row.outcome)
		}
	}
}

func TestDatesAreFoundInWrittenAndNumericForms(t *testing.T) {
	for line, want := range map[string]string{
		"Nov 15, 2026  October 14 2026": "2026-11-15 2026-10-14",
		"25/12/2026":                    "2026-12-25",
		"$96.99 of $100.00":             "",
	} {
		var got []string
		for _, d := range findDates(line) {
			got = append(got, dayText(d))
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%q: got %v, want %q", line, got, want)
		}
	}
}

func TestCreditGrantsUseTheUsersOwnDay(t *testing.T) {
	taipei, err := time.LoadLocation("Asia/Taipei")
	if err != nil {
		t.Fatal(err)
	}
	const expires = 1_798_732_800
	if got := expiryDay(expires, taipei); got == nil || *got != "2027-01-01" {
		t.Errorf("in Taipei the credit expires on %v", got)
	}
	if got := expiryDay(expires, time.UTC); got == nil || *got != "2026-12-31" {
		t.Errorf("in UTC the credit expires on %v", got)
	}
	var doc any
	if err := serdejson.Unmarshal([]byte(`{"object":"credit_summary"}`), &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := creditGrants(doc, taipei); ok {
		t.Error("an answer without a total must not be read as a balance")
	}
}

func TestTheOrganizationIsTheConfiguredOneThenTheOnlyBusinessThenTheFirst(t *testing.T) {
	personal, one, two := organization{id: "org-p", personal: true}, organization{id: "org-1"}, organization{id: "org-2"}
	for _, row := range []struct {
		orgs             []organization
		configured, want string
	}{
		{[]organization{personal, one}, "", "org-1"},
		{[]organization{personal, one}, "org-p", "org-p"},
		{[]organization{personal, one}, "org-x", ""},
		{[]organization{personal, one, two}, "", "org-p"},
		{[]organization{personal}, "  ", "org-p"},
		{nil, "", ""},
	} {
		got := ""
		if org := pickOrganization(row.orgs, row.configured); org != nil {
			got = org.id
		}
		if got != row.want {
			t.Errorf("%v configured %q: got %q, want %q", row.orgs, row.configured, got, row.want)
		}
	}
}

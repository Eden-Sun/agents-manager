package claudeapi

import (
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const LedgerCap = 200

type Row struct {
	At           string
	UseCase      string
	Model        string
	Provider     string
	ElapsedMS    uint64
	ErrorKind    Kind
	InputTokens  uint64
	OutputTokens uint64
	StopReason   string
}

func newRow(useCase, model string, elapsedMS uint64, kind Kind, usage *Usage, stop string) Row {
	n := func(v *int64) uint64 {
		if v == nil || *v < 0 {
			return 0
		}
		return uint64(*v)
	}
	row := Row{At: db.Now(), UseCase: useCase, Model: model, Provider: ProviderOfModel(model), ElapsedMS: elapsedMS, ErrorKind: kind, StopReason: stop}
	if usage != nil {
		row.InputTokens, row.OutputTokens = n(usage.InputTokens), n(usage.OutputTokens)
	}
	return row
}

func opt(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (r Row) JSON() map[string]any {
	return map[string]any{
		"at": r.At, "use": r.UseCase, "model": r.Model, "provider": r.Provider, "ms": r.ElapsedMS, "ok": r.ErrorKind == "",
		"error_kind": opt(string(r.ErrorKind)), "input_tokens": r.InputTokens, "output_tokens": r.OutputTokens,
		"stop_reason": opt(r.StopReason),
	}
}

type totals struct {
	calls, ok, errors, inputTokens, outputTokens uint64
}

func (t *totals) add(r Row) {
	t.calls++
	if r.ErrorKind == "" {
		t.ok++
	} else {
		t.errors++
	}
	t.inputTokens += r.InputTokens
	t.outputTokens += r.OutputTokens
}

func (t *totals) json() map[string]any {
	if t == nil {
		t = &totals{}
	}
	return map[string]any{"calls": t.calls, "ok": t.ok, "errors": t.errors, "input_tokens": t.inputTokens, "output_tokens": t.outputTokens}
}

type providerUse struct{ provider, use string }

type Ledger struct {
	mu            sync.Mutex
	rows          []Row
	total         totals
	byUse         map[string]*totals
	byProvider    map[string]*totals
	byProviderUse map[providerUse]*totals
}

func bump[K comparable](m map[K]*totals, k K, r Row) map[K]*totals {
	if m == nil {
		m = map[K]*totals{}
	}
	if m[k] == nil {
		m[k] = &totals{}
	}
	m[k].add(r)
	return m
}

func (l *Ledger) Record(r Row) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total.add(r)
	l.byUse = bump(l.byUse, r.UseCase, r)
	l.byProvider = bump(l.byProvider, r.Provider, r)
	l.byProviderUse = bump(l.byProviderUse, providerUse{r.Provider, r.UseCase}, r)
	l.rows = append([]Row{r}, l.rows...)
	if len(l.rows) > LedgerCap {
		l.rows = l.rows[:LedgerCap]
	}
}

func (l *Ledger) Snapshot(limit int) map[string]any { return l.SnapshotFor(limit, "") }

func (l *Ledger) SnapshotFor(limit int, provider string) map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	sum := l.total.json()
	byUse := map[string]any{}
	if provider == "" {
		for k, v := range l.byUse {
			byUse[k] = v.json()
		}
	} else {
		sum = l.byProvider[provider].json()
		for k, v := range l.byProviderUse {
			if k.provider == provider {
				byUse[k.use] = v.json()
			}
		}
	}
	rows := []any{}
	for _, r := range l.rows {
		if len(rows) >= limit {
			break
		}
		if provider == "" || r.Provider == provider {
			rows = append(rows, r.JSON())
		}
	}
	return map[string]any{"totals": sum, "by_use": byUse, "rows": rows, "since": "daemon_start", "provider": opt(provider)}
}

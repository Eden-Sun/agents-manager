package pickrules

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"slices"
	"sync"
	"time"
)

const (
	KeepRows  = 500
	slackRows = 100
)

type Row struct {
	ID         int64    `json:"id"`
	At         string   `json:"at"`
	ProjectID  string   `json:"project_id"`
	FromBot    string   `json:"from_bot_id,omitempty"`
	Target     string   `json:"target"`
	Actual     string   `json:"actual_bot_id,omitempty"`
	Choice     string   `json:"rule_bot_id,omitempty"`
	IdleAlt    string   `json:"idle_alternative_bot_id,omitempty"`
	HardChoice *string  `json:"hard_rule_bot_id,omitempty"`
	Order      []string `json:"order,omitempty"`
	Candidates []Eval   `json:"candidates"`
	Mark       string   `json:"mark,omitempty"`
}

type Log struct {
	Path string

	mu      sync.Mutex
	loaded  bool
	rows    []Row
	onDisk  int
	nextID  int64
	loadErr error
}

func (l *Log) loadLocked() error {
	if l.loaded {
		return l.loadErr
	}
	raw, err := os.ReadFile(l.Path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	l.loaded = true
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for sc.Scan() {
		var r Row
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		l.rows = append(l.rows, r)
		l.nextID = max(l.nextID, r.ID)
	}
	l.loadErr = sc.Err()
	l.onDisk = len(l.rows)
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		l.onDisk = KeepRows + slackRows
	}
	l.trimLocked()
	return l.loadErr
}

func (l *Log) trimLocked() {
	if n := len(l.rows) - KeepRows; n > 0 {
		l.rows = slices.Delete(l.rows, 0, n)
	}
}

func (l *Log) Append(r Row) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.loadLocked(); err != nil {
		return err
	}
	l.nextID = max(l.nextID+1, time.Now().UnixMilli())
	r.ID = l.nextID
	l.rows = append(l.rows, r)
	l.trimLocked()
	if l.onDisk+1 >= KeepRows+slackRows {
		return l.rewriteLocked()
	}
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(l.Path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	l.onDisk++
	return errors.Join(err, f.Close())
}

func (l *Log) rewriteLocked() error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, r := range l.rows {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	tmp := l.Path + ".tmp"
	if err := os.WriteFile(tmp, b.Bytes(), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, l.Path); err != nil {
		return err
	}
	l.onDisk = len(l.rows)
	return nil
}

func (l *Log) Rows() ([]Row, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.loadLocked(); err != nil {
		return nil, err
	}
	return slices.Clone(l.rows), nil
}

var ErrNoRow = errors.New("pickrules: no such row")

func (l *Log) SetMark(id int64, mark string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.loadLocked(); err != nil {
		return err
	}
	i := slices.IndexFunc(l.rows, func(r Row) bool { return r.ID == id })
	if i < 0 {
		return ErrNoRow
	}
	l.rows[i].Mark = mark
	return l.rewriteLocked()
}

package joiner

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

const (
	FrameBytes  = 960
	frameTime   = 20 * time.Millisecond
	bufferDepth = 10
	unreadable  = -1
)

var (
	ErrEnded    = errors.New("meeting: the session has ended")
	ErrNotReady = errors.New("meeting: the gates stay closed until the meeting is ready")

	netError = regexp.MustCompile(`^net::[A-Z_]+$`)
)

type State = struct {
	Participants  int
	Met           bool
	Listen, Speak bool
	AloneUntil    time.Time
	Closings      uint64
}

type SlideMark = struct {
	Page  int     `json:"page"`
	Index int     `json:"index"`
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	W     float64 `json:"w"`
	H     float64 `json:"h"`
}

type SlideShow = struct {
	Deck int
	Mark *SlideMark
}

type SpeakerEvent = struct {
	Kind string
	Name string
	At   time.Time
}

type pageState struct {
	People  int   `json:"people"`
	Met     bool  `json:"met"`
	Alone   int64 `json:"alone"`
	Dropped bool  `json:"dropped"`
	Linked  bool  `json:"linked"`
	Asked   int   `json:"asked"`
	Expired bool  `json:"expired"`
	Form    bool  `json:"form"`
}

type session struct {
	times    JoinTiming
	j        *Joiner
	changes  chan State
	speakers chan SpeakerEvent
	heard    chan struct{}
	spoken   chan struct{}
	ending   chan struct{}
	done     chan struct{}
	over     chan error
	sending  sync.Mutex

	mu       sync.Mutex
	page     *cdp
	tab      string
	target   string
	joined   bool
	reason   string
	people   int
	met      bool
	alone    time.Time
	startAt  time.Time
	blocked  bool
	epoch    int64
	closings uint64
	listen   int64
	speak    int64
	silentAt time.Time
	in       [][]byte
	out      [][]byte
	told     State
}

func newSession(j *Joiner) *session {
	return &session{
		j: j, people: unreadable, told: State{Participants: unreadable}, changes: make(chan State, 1),
		speakers: make(chan SpeakerEvent, 64),
		heard:    make(chan struct{}, 1), spoken: make(chan struct{}, 1),
		ending: make(chan struct{}), done: make(chan struct{}), over: make(chan error, 1),
	}
}

func (s *session) Done() <-chan struct{} { return s.done }

func (s *session) Reason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reason
}

func (s *session) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state()
}

func (s *session) state() State {
	now := State{Participants: s.people, Met: s.met, Listen: s.listen != 0, Speak: s.speak != 0, Closings: s.closings}
	if s.people == 1 {
		now.AloneUntil = s.alone
	}
	return now
}

func (s *session) publish() {
	now := s.state()
	if now == s.told {
		return
	}
	s.told = now
	select {
	case <-s.changes:
	default:
	}
	s.changes <- now
}

func (s *session) Leave() {
	s.end(CodeLeft)
	<-s.done
}

func (s *session) shut() (changed bool) {
	changed = s.listen != 0 || s.speak != 0
	s.listen, s.speak, s.in, s.out = 0, 0, nil, nil
	if changed {
		s.closings++
	}
	return changed
}

func (s *session) end(reason string) {
	s.mu.Lock()
	if s.reason != "" {
		s.mu.Unlock()
		return
	}
	s.reason = reason
	s.alone = time.Time{}
	s.shut()
	s.publish()
	page, target := s.page, s.target
	s.mu.Unlock()
	close(s.ending)
	s.over <- failure(reason, "")
	close(s.over)
	go func() {
		defer gosafe.Recover("meeting browser close")
		defer close(s.done)
		defer s.j.slot.Unlock()
		if page != nil && target != "" {
			s.quit(page, target)
		}
		if page != nil {
			page.close()
		}
		if err := clearBrowser(s.j.cfg.Dir); err != nil {
			slog.Warn("meeting: the browser is not closed yet; the next start tries again", "error", err)
		}
		slog.Info("meeting: ended", "reason", reason)
	}()
}

func (s *session) quit(page *cdp, target string) {
	ctx, cancel := context.WithTimeout(context.Background(), s.j.timing.answer)
	defer cancel()
	var pressed bool
	if page.eval(ctx, target, "__am.quit()", &pressed) != nil {
		return
	}
	if pressed {
		time.Sleep(500 * time.Millisecond)
	}
	ctx, cancel = context.WithTimeout(context.Background(), s.j.timing.answer)
	defer cancel()
	_ = page.eval(ctx, target, "__am.drop()", nil)
}

func (s *session) watch(b *browser) {
	s.mu.Lock()
	s.page = b.page
	s.mu.Unlock()
	go func() {
		defer gosafe.Recover("meeting browser watch")
		select {
		case <-b.exited:
			s.end(CodeBrowserGone)
			s.j.discard(s)
		case <-s.done:
		}
	}()
}

func (s *session) event(session, method string, raw json.RawMessage) {
	s.mu.Lock()
	page, target, own := s.page, s.target, s.tab
	s.mu.Unlock()
	if method == "Target.targetCreated" && own != "" {
		var p struct {
			Info struct {
				ID   string `json:"targetId"`
				Type string `json:"type"`
			} `json:"targetInfo"`
		}
		if json.Unmarshal(raw, &p) == nil && p.Info.Type == "page" && p.Info.ID != own {
			if id, _, err := page.post("", "Target.closeTarget", map[string]any{"targetId": p.Info.ID}); err == nil {
				page.forget(id)
			}
		}
		return
	}
	if target == "" || session != target {
		return
	}
	switch method {
	case "Runtime.bindingCalled":
		var p struct {
			Name    string `json:"name"`
			Payload string `json:"payload"`
		}
		if json.Unmarshal(raw, &p) == nil && p.Name == "amSend" {
			s.fromPage(p.Payload)
		}
	case "Page.frameNavigated":
		var p struct {
			Frame struct {
				ParentID string `json:"parentId"`
				URL      string `json:"url"`
			} `json:"frame"`
		}
		if json.Unmarshal(raw, &p) == nil && p.Frame.ParentID == "" {
			s.navigated(p.Frame.URL)
		}
	case "Page.javascriptDialogOpening":
		var p struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(raw, &p)
		if id, _, err := page.post(target, "Page.handleJavaScriptDialog", map[string]any{"accept": p.Type == "beforeunload"}); err == nil {
			page.forget(id)
		}
	}
}

func (s *session) navigated(url string) {
	s.mu.Lock()
	joined := s.joined
	s.mu.Unlock()
	switch {
	case joined:
		s.end(CodeReloaded)
	case strings.HasPrefix(url, "https://"), strings.HasPrefix(url, "chrome-error://"), url == "about:blank":
	default:
		s.end(CodeInsecure)
	}
}

func (s *session) fromPage(payload string) {
	switch payload {
	case "alone":
		s.end(CodeAlone)
		return
	}
	if rest, ok := strings.CutPrefix(payload, "slides:"); ok {
		if s.j.cfg.SlidesEvent != nil {
			s.j.cfg.SlidesEvent(rest)
		}
		return
	}
	if payload == "lost" {
		s.mu.Lock()
		s.blocked = true
		s.mu.Unlock()
		s.closeGates()
		return
	}
	if rest, ok := strings.CutPrefix(payload, "spk:"); ok {
		s.speakerEvent(rest)
		return
	}
	tag, audio, ok := strings.Cut(payload, ":")
	epoch, err := strconv.ParseInt(tag, 10, 64)
	if !ok || err != nil || len(audio) != base64.StdEncoding.EncodedLen(FrameBytes) {
		return
	}
	frame, err := base64.StdEncoding.DecodeString(audio)
	if err != nil || len(frame) != FrameBytes {
		return
	}
	s.mu.Lock()
	if epoch == 0 || epoch != s.listen {
		s.mu.Unlock()
		return
	}
	s.in = enqueue(s.in, frame)
	s.mu.Unlock()
	signal(s.heard)
}

func cleanSpeakerName(raw string) string {
	s := strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return -1
		}
		return r
	}, raw))
	if r := []rune(s); len(r) > 80 {
		return strings.TrimSpace(string(r[:80]))
	}
	return s
}

func (s *session) speakerEvent(rest string) {
	now := time.Now().UTC()
	var ev SpeakerEvent
	switch {
	case rest == "none":
		ev = SpeakerEvent{Kind: "unavailable", At: now}
	case rest == "reset":
		ev = SpeakerEvent{Kind: "reset", At: now}
	case strings.HasPrefix(rest, "+"):
		name := cleanSpeakerName(rest[1:])
		if name == "" {
			return
		}
		ev = SpeakerEvent{Kind: "start", Name: name, At: now}
	case strings.HasPrefix(rest, "-"):
		name := cleanSpeakerName(rest[1:])
		if name == "" {
			return
		}
		ev = SpeakerEvent{Kind: "stop", Name: name, At: now}
	default:
		return
	}
	select {
	case s.speakers <- ev:
	default:
		for {
			select {
			case <-s.speakers:
			default:
				select {
				case s.speakers <- SpeakerEvent{Kind: "reset", At: now}:
				default:
				}
				return
			}
		}
	}
}

func enqueue(q [][]byte, frame []byte) [][]byte {
	if len(q) >= bufferDepth {
		q = q[1:]
	}
	return append(q, frame)
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (s *session) ReadFrame(ctx context.Context, frame *[FrameBytes]byte) error {
	for {
		s.mu.Lock()
		if s.reason != "" {
			s.mu.Unlock()
			return ErrEnded
		}
		if len(s.in) > 0 {
			copy(frame[:], s.in[0])
			s.in = s.in[1:]
			s.mu.Unlock()
			return nil
		}
		closed, now := s.listen == 0, time.Now()
		if now.Sub(s.silentAt) > 10*frameTime {
			s.silentAt = now
		}
		next := s.silentAt.Add(frameTime)
		if closed && !now.Before(next) {
			s.silentAt = next
			s.mu.Unlock()
			clear(frame[:])
			return nil
		}
		s.mu.Unlock()
		wait := next.Sub(now)
		if !closed {
			wait = time.Second
		}
		t := time.NewTimer(wait)
		select {
		case <-s.heard:
		case <-t.C:
		case <-s.ending:
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		}
		t.Stop()
	}
}

func (s *session) WriteFrame(frame *[FrameBytes]byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reason != "" {
		return ErrEnded
	}
	if s.speak != 0 {
		s.out = enqueue(s.out, append([]byte(nil), frame[:]...))
		signal(s.spoken)
	}
	return nil
}

func (s *session) speaker() {
	for {
		select {
		case <-s.spoken:
		case <-s.ending:
			return
		}
		for {
			s.mu.Lock()
			if len(s.out) == 0 || s.speak == 0 {
				s.mu.Unlock()
				break
			}
			frame, epoch := s.out[0], s.speak
			s.out = s.out[1:]
			s.mu.Unlock()
			js := fmt.Sprintf(`__am.push(%d,"%s")`, epoch, base64.StdEncoding.EncodeToString(frame))
			id, _, err := s.page.post(s.target, "Runtime.evaluate", evalParams{Expression: js})
			if err != nil {
				return
			}
			s.page.forget(id)
		}
	}
}

func (s *session) SetGates(ctx context.Context, listen, speak bool, seen uint64) error {
	s.mu.Lock()
	if s.reason != "" {
		s.mu.Unlock()
		return ErrEnded
	}
	if (listen || speak) && (!s.joined || s.blocked || seen != s.closings) {
		s.mu.Unlock()
		return ErrNotReady
	}
	if !listen {
		s.listen, s.in = 0, nil
	} else if s.listen == 0 {
		s.epoch++
		s.listen = s.epoch
	}
	if !speak {
		s.speak, s.out = 0, nil
	} else if s.speak == 0 {
		s.epoch++
		s.speak = s.epoch
	}
	s.publish()
	s.mu.Unlock()
	if err := s.tellPage(ctx); err != nil {
		s.closeGates()
		return err
	}
	return nil
}

func (s *session) Slides(ctx context.Context, cmd string, label string) (any, error) {
	s.mu.Lock()
	reason := s.reason
	s.mu.Unlock()
	if reason != "" {
		return nil, ErrEnded
	}
	var raw json.RawMessage
	cmdJSON, _ := json.Marshal(cmd)
	tokenJSON, _ := json.Marshal(s.j.profile.SlidesToken)
	labelJSON, _ := json.Marshal(label)
	js := fmt.Sprintf("__am.slides(%s,%s,%s)", cmdJSON, tokenJSON, labelJSON)
	if err := s.eval(js, &raw); err != nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *session) ShowSlide(ctx context.Context, page int, jpeg []byte, show ...SlideShow) (bool, error) {
	s.mu.Lock()
	reason := s.reason
	s.mu.Unlock()
	if reason != "" {
		return false, ErrEnded
	}
	body := map[string]any{"n": page, "b64": base64.StdEncoding.EncodeToString(jpeg)}
	if len(show) > 0 {
		body["deck"] = show[0].Deck
		if show[0].Mark != nil {
			body["mark"] = show[0].Mark
		}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return false, err
	}
	cmdJSON, _ := json.Marshal("page")
	tokenJSON, _ := json.Marshal(s.j.profile.SlidesToken)
	labelJSON, _ := json.Marshal(string(payload))
	js := fmt.Sprintf("__am.slides(%s,%s,%s)", cmdJSON, tokenJSON, labelJSON)
	var loaded bool
	if err := s.eval(js, &loaded); err != nil {
		return false, err
	}
	return loaded, nil
}

func (s *session) closeGates() {
	s.mu.Lock()
	changed := s.shut()
	s.publish()
	s.mu.Unlock()
	if changed {
		s.tellSoon()
	}
}

func (s *session) tellSoon() {
	signal(s.heard)
	go func() {
		defer gosafe.Recover("meeting gates")
		_ = s.tellPage(context.Background())
	}()
}

func (s *session) tellPage(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, s.j.timing.answer)
	defer cancel()
	s.sending.Lock()
	s.mu.Lock()
	js := fmt.Sprintf("__am.gates(%d,%d)", s.listen, s.speak)
	s.mu.Unlock()
	id, ch, err := s.page.post(s.target, "Runtime.evaluate", evalOf(js))
	s.sending.Unlock()
	if err != nil {
		return err
	}
	var r evalResult
	if err := s.page.await(ctx, "Runtime.evaluate", id, ch, &r); err != nil {
		return err
	}
	ok := false
	if err := r.into(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrNotReady
	}
	return nil
}

func (s *session) beat() (pageState, error) {
	ctx, cancel := context.WithTimeout(context.Background(), s.j.timing.answer)
	defer cancel()
	p := pageState{}
	err := s.page.eval(ctx, s.target, "__am.beat()", &p)
	if err != nil || p.People < 0 {
		p.People = unreadable
	}
	return p, err
}

func (s *session) aloneFor(left int64) {
	until := time.Now().UTC().Round(0).Add(time.Duration(left) * time.Millisecond)
	switch {
	case left < 0:
		s.alone = time.Time{}
	case s.alone.IsZero() || until.Sub(s.alone).Abs() > time.Second:
		s.alone = until
	}
}

func (s *session) guard() {
	t := s.j.timing
	var errorSince, lostSince time.Time
	for {
		p, err := s.beat()
		if err == nil && p.Expired {
			if p.Alone == 0 {
				s.end(CodeAlone)
			} else {
				s.end(CodeWatchdog)
			}
			return
		}
		waiting := p.People <= 1 && !p.Dropped
		s.mu.Lock()
		s.people = p.People
		if err == nil {
			s.blocked = p.Dropped
			s.met = p.Met
			s.aloneFor(p.Alone)
		}
		bad := err != nil || s.blocked
		changed := bad && s.shut()
		s.publish()
		s.mu.Unlock()
		if changed {
			s.tellSoon()
		}
		now := time.Now()
		if err == nil {
			errorSince = time.Time{}
		} else if errorSince.IsZero() {
			errorSince = now
		}
		if err != nil || p.Linked || waiting {
			lostSince = time.Time{}
		} else if lostSince.IsZero() {
			lostSince = now
		}
		if !errorSince.IsZero() && now.Sub(errorSince) >= t.grace {
			s.end(CodeWatchdog)
			return
		}
		if !lostSince.IsZero() && now.Sub(lostSince) >= t.relink {
			s.end(CodeConnectionLost)
			return
		}
		select {
		case <-s.ending:
			return
		case <-time.After(t.poll):
		}
	}
}

func (s *session) join(ctx context.Context, link, password, name string) *Error {
	t := s.j.timing
	if fail := s.open(ctx, link); fail != nil {
		return fail
	}
	start := time.Now()
	var missing string
	if !s.until(ctx, t.form, func(pageState, error) bool {
		var f struct{ Name, Password, Consent, Join bool }
		missing = "The page did not answer."
		if s.eval("__am.form()", &f) != nil {
			return false
		}
		var gone []string
		for _, part := range []struct {
			there bool
			name  string
		}{{f.Name, "name field"}, {f.Password, "password field"}, {f.Consent, "consent tick"}, {f.Join, "join button"}} {
			if !part.there {
				gone = append(gone, part.name)
			}
		}
		missing = "Missing: " + strings.Join(gone, ", ") + "."
		return len(gone) == 0
	}) {
		return failure(CodeFormChanged, missing)
	}
	for _, f := range []struct{ what, text string }{{"name", name}, {"password", password}} {
		if !s.fill(ctx, f.what, f.text) {
			return failure(CodeFormChanged, "The "+f.what+" field did not take the text.")
		}
	}
	s.times.Form = time.Since(start)
	start = time.Now()
	pressed := false
	if !s.until(ctx, 3*time.Second, func(pageState, error) bool {
		var ticked bool
		if s.eval("__am.ticked()", &ticked) == nil && !ticked && !pressed {
			if s.eval(`__am.press("consent")`, &pressed) == nil && pressed {
				return s.eval("__am.ticked()", &ticked) == nil && ticked
			}
		}
		return ticked
	}) {
		return failure(CodeFormChanged, "The consent tick stays empty.")
	}
	s.times.Consent = time.Since(start)
	start = time.Now()
	if !s.until(ctx, 3*time.Second, func(pageState, error) bool {
		var ok bool
		return s.eval(`__am.press("join")`, &ok) == nil && ok
	}) {
		return failure(CodeFormChanged, "The join button stays disabled.")
	}
	s.times.Join = time.Since(start)
	return s.admitted(ctx)
}

func (s *session) admitted(ctx context.Context) *Error {
	t := s.j.timing
	start := time.Now()
	var formSince, aloneSince time.Time
	code := ""
	s.until(ctx, t.joined, func(p pageState, err error) bool {
		if err != nil {
			p.People = unreadable
		}
		if p.People >= 0 && s.times.FirstCount == 0 {
			s.times.FirstCount = time.Since(start)
		}
		alone := err == nil && p.People == 1 && p.Alone >= 0 && !p.Form && !p.Dropped
		if !alone {
			aloneSince = time.Time{}
		} else if aloneSince.IsZero() {
			aloneSince = time.Now()
		}
		switch {
		case p.Expired:
			code = CodeWatchdog
		case p.People != 1 && !p.Form && p.Linked && p.Asked > 0, alone && time.Since(aloneSince) >= t.grace:
			s.mu.Lock()
			if s.reason == "" {
				if alone {
					s.times.AloneGrace = time.Since(aloneSince)
				}
				s.joined, s.people = true, p.People
				s.met = p.Met
				s.aloneFor(p.Alone)
				s.publish()
			}
			s.mu.Unlock()
			return true
		}
		if !p.Form || p.People != unreadable {
			formSince = time.Time{}
		} else if formSince.IsZero() {
			formSince = time.Now()
		} else if time.Since(formSince) >= t.refused {
			code = CodeRefused
		}
		return code != ""
	})
	s.mu.Lock()
	joined := s.joined && s.reason == ""
	s.mu.Unlock()
	switch {
	case joined:
		go func() {
			defer gosafe.Recover("meeting guard")
			defer s.end(CodeBrowserGone)
			s.guard()
		}()
		go func() {
			defer gosafe.Recover("meeting speaker")
			defer s.end(CodeBrowserGone)
			s.speaker()
		}()
		return nil
	case code != "":
		return failure(code, "")
	case ctx.Err() != nil:
		return failure(CodeCancelled, "")
	default:
		return failure(CodeNoAudio, "")
	}
}

func (s *session) open(ctx context.Context, link string) *Error {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, s.j.timing.load)
	defer cancel()
	var err error
	var ids struct {
		Context string `json:"browserContextId"`
		Target  string `json:"targetId"`
		Session string `json:"sessionId"`
	}
	type args = map[string]any
	target := ""
	do := func(method string, params any, out any) {
		if err == nil {
			err = s.page.call(ctx, target, method, params, out)
		}
	}
	do("Target.createBrowserContext", nil, &ids)
	do("Browser.setDownloadBehavior", args{"behavior": "deny", "browserContextId": ids.Context}, nil)
	for _, p := range []string{"camera", "microphone", "display-capture", "notifications", "geolocation", "clipboard-read"} {
		do("Browser.setPermission", args{"permission": args{"name": p}, "setting": "denied", "browserContextId": ids.Context}, nil)
	}
	do("Target.createTarget", args{"url": "about:blank", "browserContextId": ids.Context}, &ids)
	s.mu.Lock()
	s.tab = ids.Target
	s.mu.Unlock()
	do("Target.setDiscoverTargets", args{"discover": true}, nil)
	do("Target.attachToTarget", args{"targetId": ids.Target, "flatten": true}, &ids)
	target = ids.Session
	s.mu.Lock()
	s.target = target
	s.mu.Unlock()
	do("Page.enable", nil, nil)
	do("Runtime.enable", nil, nil)
	do("Page.setBypassCSP", args{"enabled": true}, nil)
	do("Emulation.setFocusEmulationEnabled", args{"enabled": true}, nil)
	do("Runtime.addBinding", args{"name": "amSend"}, nil)
	do("Page.addScriptToEvaluateOnNewDocument", args{"source": s.j.profile.script(s.j.timing, s.startAt)}, nil)
	if err != nil {
		if ctx.Err() != nil {
			return failure(CodeCancelled, "")
		}
		slog.Warn("meeting: the browser could not be prepared", "error", err)
		return failure(CodeBrowserFailed, "")
	}
	s.times.Tab = time.Since(start)
	start = time.Now()
	var nav struct {
		Error string `json:"errorText"`
	}
	do("Page.navigate", args{"url": link}, &nav)
	s.times.Load = time.Since(start)
	if err != nil || nav.Error != "" {
		if !netError.MatchString(nav.Error) {
			nav.Error = ""
		}
		return failure(CodePageFailed, nav.Error)
	}
	return nil
}

func (s *session) eval(js string, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), s.j.timing.answer)
	defer cancel()
	return s.page.eval(ctx, s.target, js, out)
}

func (s *session) until(ctx context.Context, limit time.Duration, ok func(pageState, error) bool) bool {
	delay := 10 * time.Millisecond
	for end := time.Now().Add(limit); ; delay = min(2*delay, 100*time.Millisecond) {
		if ctx.Err() != nil {
			return false
		}
		p, err := s.beat()
		if errors.Is(err, errBrowserGone) {
			return false
		}
		if ok(p, err) {
			return true
		}
		if time.Now().After(end) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-s.ending:
			return false
		case <-time.After(delay):
		}
	}
}

func (s *session) fill(ctx context.Context, what, text string) bool {
	want := len(utf16.Encode([]rune(text)))
	return s.until(ctx, 3*time.Second, func(pageState, error) bool {
		var focused bool
		if s.eval(`__am.focus("`+what+`")`, &focused) != nil || !focused {
			return false
		}
		ctx, cancel := context.WithTimeout(ctx, s.j.timing.answer)
		defer cancel()
		if s.page.call(ctx, s.target, "Input.insertText", map[string]any{"text": text}, nil) != nil {
			return false
		}
		n := 0
		return s.eval(`__am.length("`+what+`")`, &n) == nil && n == want
	})
}

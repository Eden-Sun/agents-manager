package calltalk

import (
	"testing"
	"time"
)

func TestSpeakerTimelineAttribution(t *testing.T) {
	base := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	at := func(sec float64) time.Time { return base.Add(time.Duration(sec * float64(time.Second))) }

	cases := []struct {
		name   string
		events []struct {
			kind, who string
			sec       float64
		}
		capAt  float64
		prevAt float64
		want   string
	}{
		{
			name:  "none_empty",
			capAt: 10,
			want:  "",
		},
		{
			name: "single_clear_overlap",
			events: []struct {
				kind, who string
				sec       float64
			}{
				{"start", "Alice", 8.0},
				{"stop", "Alice", 10.5},
			},
			capAt: 11.0,
			want:  "Alice",
		},
		{
			name: "handoff_clear_majority",
			events: []struct {
				kind, who string
				sec       float64
			}{
				{"start", "Alice", 8.0},
				{"stop", "Alice", 10.5},
				{"start", "Bob", 10.4},
				{"stop", "Bob", 10.7},
			},
			capAt: 11.0,
			want:  "Alice",
		},
		{
			name: "tie_exact",
			events: []struct {
				kind, who string
				sec       float64
			}{
				{"start", "Alice", 8.0},
				{"stop", "Alice", 10.0},
				{"start", "Bob", 8.0},
				{"stop", "Bob", 10.0},
			},
			capAt: 10.5,
			want:  "",
		},
		{
			name: "similar_overlap_never_guesses",
			events: []struct {
				kind, who string
				sec       float64
			}{
				{"start", "Alice", 8.0},
				{"stop", "Alice", 10.0},
				{"start", "Bob", 8.5},
				{"stop", "Bob", 10.0},
			},
			capAt: 10.5,
			want:  "",
		},
		{
			name: "late_caption_within_window",
			events: []struct {
				kind, who string
				sec       float64
			}{
				{"start", "Alice", 8.0},
				{"stop", "Alice", 10.0},
			},
			capAt: 12.5,
			want:  "Alice",
		},
		{
			name: "too_late_caption_unlabelled",
			events: []struct {
				kind, who string
				sec       float64
			}{
				{"start", "Alice", 8.0},
				{"stop", "Alice", 10.0},
			},
			capAt: 41.0,
			want:  "",
		},
		{
			name: "lost_stop_capped_so_later_speaker_wins",
			events: []struct {
				kind, who string
				sec       float64
			}{
				{"start", "A", 0.0},
				{"start", "B", 60.0},
				{"stop", "B", 62.0},
			},
			capAt: 63.0,
			want:  "B",
		},
		{
			name: "two_speaker_single_line_unlabelled",
			events: []struct {
				kind, who string
				sec       float64
			}{
				{"start", "A", 0.0},
				{"stop", "A", 11.0},
				{"start", "B", 11.0},
				{"stop", "B", 15.0},
			},
			capAt: 15.0,
			want:  "",
		},
		{
			name: "reset_closes_open_span_from_prior_document",
			events: []struct {
				kind, who string
				sec       float64
			}{
				{"start", "A", 0.0},
				{"reset", "", 5.0},
				{"start", "B", 10.0},
				{"stop", "B", 12.0},
			},
			prevAt: 6.0,
			capAt:  12.5,
			want:   "B",
		},
		{
			name: "monologue_with_keepalive_and_short_interjection_stays_A",
			events: []struct {
				kind, who string
				sec       float64
			}{
				{"start", "A", 0.0},
				{"start", "A", 10.0},
				{"start", "A", 20.0},
				{"start", "A", 30.0},
				{"start", "A", 40.0},
				{"start", "A", 50.0},
				{"start", "A", 60.0},
				{"start", "A", 70.0},
				{"start", "B", 70.0},
				{"stop", "B", 70.8},
			},
			prevAt: 60.0,
			capAt:  80.0,
			want:   "A",
		},
		{
			name: "quick_line_within_1s_does_not_inherit_prior_speaker",
			events: []struct {
				kind, who string
				sec       float64
			}{
				{"start", "A", 0.0},
				{"stop", "A", 20.0},
			},
			prevAt: 20.0,
			capAt:  20.8,
			want:   "",
		},
		{
			name: "prev_caption_clamps_window_to_second_speaker",
			events: []struct {
				kind, who string
				sec       float64
			}{
				{"start", "Alice", 8.0},
				{"stop", "Alice", 10.0},
				{"start", "Bob", 10.6},
				{"stop", "Bob", 12.0},
			},
			prevAt: 10.5,
			capAt:  12.3,
			want:   "Bob",
		},
		{
			name: "open_span_while_still_speaking",
			events: []struct {
				kind, who string
				sec       float64
			}{
				{"start", "Bob", 10.0},
			},
			capAt: 12.0,
			want:  "Bob",
		},
		{
			name: "redial_gap_then_new_speaker",
			events: []struct {
				kind, who string
				sec       float64
			}{
				{"start", "Alice", 10.0},
				{"stop", "Alice", 13.0},
				{"start", "Bob", 40.0},
				{"stop", "Bob", 43.0},
			},
			prevAt: 13.5,
			capAt:  43.5,
			want:   "Bob",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var tl SpeakerTimeline
			for _, ev := range tc.events {
				switch ev.kind {
				case "start":
					tl.Start(ev.who, at(ev.sec))
				case "stop":
					tl.Stop(ev.who, at(ev.sec))
				case "reset":
					tl.Reset(at(ev.sec))
				}
			}
			var prev time.Time
			if tc.prevAt > 0 {
				prev = at(tc.prevAt)
			}
			if got := tl.AttributeAt(at(tc.capAt), prev); got != tc.want {
				t.Fatalf("AttributeAt = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRecordMarkSpeakersSkipsClaudeAndIntro(t *testing.T) {
	base := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	var tl SpeakerTimeline
	tl.Start("Alice", base.Add(1*time.Second))
	tl.Stop("Alice", base.Add(3*time.Second))
	tl.Start("Bob", base.Add(10*time.Second))
	tl.Stop("Bob", base.Add(13*time.Second))

	rec := Record{
		Type:      ContentType,
		CallID:    "c1",
		StartedAt: stamp(base),
		Lines: []Line{
			{ID: "1", At: stamp(base.Add(2 * time.Second)), Who: WhoUser, Text: "在這場會議裡，你的名字是弱雞。"},
			{ID: "2", At: stamp(base.Add(3500 * time.Millisecond)), Who: WhoUser, Text: "哈囉大家好"},
			{ID: "3", At: stamp(base.Add(4 * time.Second)), Who: WhoClaude, Text: "你好"},
			{ID: "4", At: stamp(base.Add(13500 * time.Millisecond)), Who: WhoUser, Text: "換我說"},
		},
	}

	rec.markIntros([]span{{name: "弱雞", from: base, to: base.Add(3 * time.Second)}})
	if !rec.markSpeakers(&tl) {
		t.Fatal("expected speakers to change record")
	}
	if rec.Lines[0].Who != WhoAGM || rec.Lines[0].Speaker != "" {
		t.Fatalf("intro line got who=%q speaker=%q", rec.Lines[0].Who, rec.Lines[0].Speaker)
	}
	if rec.Lines[1].Speaker != "Alice" {
		t.Fatalf("line 1 speaker = %q, want Alice", rec.Lines[1].Speaker)
	}
	if rec.Lines[2].Speaker != "" {
		t.Fatalf("claude line speaker = %q, want empty", rec.Lines[2].Speaker)
	}
	if rec.Lines[3].Speaker != "Bob" {
		t.Fatalf("line 3 speaker = %q, want Bob", rec.Lines[3].Speaker)
	}
}

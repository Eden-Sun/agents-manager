use super::delivery::{box_state, echo_row_hits, BoxState};

const V92_MIDTURN: &str = include_str!("fixtures/grok-1.0.92-echo-midturn.txt");
const V104_MIDTURN: &str = include_str!("fixtures/grok-1.0.104-queue-midturn.txt");
const V104_TURN_START: &str = include_str!("fixtures/grok-1.0.104-queue-turn-start.txt");
const V104_LONG_MIDTURN: &str = include_str!("fixtures/grok-1.0.104-queue-long-midturn.txt");
const V104_LONG_TURN_START: &str = include_str!("fixtures/grok-1.0.104-queue-long-turn-start.txt");
const LONG: &str = "Line one of the queued long message with several words to wrap around the composer width for the test\nLine two continues the queued message and mentions the subagent wait case\nLine three ends it";
const LONG_FIRST_LINE: &str = "Line one of the queued long message with several words to wrap around the composer width for the test";

#[test]
fn grok_1_0_104_indented_echo_row_still_proves_a_single_line_prompt() {
    assert_eq!(echo_row_hits("grok", V104_TURN_START, "queued second message"), 1);
    assert_eq!(echo_row_hits("grok", V104_MIDTURN, "SLOW alpha"), 1);
}

#[test]
fn grok_1_0_92_column_zero_echo_row_is_still_recognised() {
    assert_eq!(echo_row_hits("grok", V92_MIDTURN, "SLOW alpha"), 1);
}

#[test]
fn grok_queued_row_is_not_an_echo_until_its_turn_starts() {
    assert_eq!(echo_row_hits("grok", V104_MIDTURN, "queued second message"), 0);
    assert_eq!(box_state("grok", V104_MIDTURN), BoxState::Empty);
    assert_eq!(box_state("grok", V104_TURN_START), BoxState::Empty);
}

#[test]
fn grok_1_0_104_long_multiline_queue_is_not_a_single_row_echo() {
    assert_eq!(echo_row_hits("grok", V104_LONG_MIDTURN, LONG_FIRST_LINE), 0);
    assert_eq!(echo_row_hits("grok", V104_LONG_TURN_START, LONG), 0);
    assert_eq!(echo_row_hits("grok", V104_LONG_TURN_START, LONG_FIRST_LINE), 0);
    assert_eq!(box_state("grok", V104_LONG_MIDTURN), BoxState::Empty);
    assert_eq!(box_state("grok", V104_LONG_TURN_START), BoxState::Empty);
}

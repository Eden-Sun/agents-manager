set -euo pipefail

fixture_dir=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$fixture_dir/../../../../.." && pwd)
IFS= read -r rust_bin < "$HOME/agm-rust-cmp/bin.path" || test -n "$rust_bin"
test -x "$rust_bin"

bwrap --unshare-all --die-with-parent --new-session --clearenv \
    --ro-bind /usr /usr --symlink usr/lib /lib --symlink usr/lib64 /lib64 --symlink usr/bin /bin \
    --dev /dev --proc /proc --tmpfs /tmp --dir /work \
    --ro-bind "$rust_bin" /work/rust-tests --ro-bind "$repo" /src \
    --setenv HOME /tmp/home --setenv TMPDIR /tmp --setenv PATH /usr/bin:/bin \
    --setenv CARGO_MANIFEST_DIR /src/daemon --chdir /work \
    /bin/sh -ec '
        mkdir -m 700 /tmp/home /tmp/fixture
        /work/rust-tests --test-threads 1 \
            a_muse_start_carries_its_flags_and_points_the_pane_at_the_staged_persona \
            a_local_muse_bot_gets_its_hooks_as_one_config_override \
            agy_start_pins_permissions_model_env_trust_and_hooks_in_the_fake_home \
            agy_resume_is_one_conversation_argv_and_fork_is_unsupported \
            an_agy_child_restarted_in_its_pane_reopens_its_conversation \
            the_fallback_closes_an_agy_turn_with_the_transcript_reply_not_the_screen \
            codex_resume_and_fork_pin_permissions_to_auto_approve \
            a_codex_fork_puts_the_subcommand_first \
            a_supported_codex_applies_model_effort_and_speed_in_one_line_and_reads_the_status_line_back \
            a_grok_bot_set_to_medium_does_not_persist_effort_with_a_slash \
            a_hookless_grok_child_records_its_exchanges_from_chat_history \
            a_resumed_hookless_grok_checks_the_session_it_bound \
            provider_fork_arguments_are_exact
        python3 /src/godaemon/cmd/agents-managerd-go/testdata/live-kinds/scenario.py \
            --root /tmp/fixture --rust-tests /work/rust-tests
    '

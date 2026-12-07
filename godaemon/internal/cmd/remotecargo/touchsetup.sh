
validate_target_cache_paths() {
  [ ! -L target ] || { echo 'agents-manager: refusing a Cargo target symlink' >&2; return 1; }
  [ ! -d target ] || {
    cache_symlink=$(find -P target -type l -print -quit) || return 1
    [ -z "$cache_symlink" ] || { echo 'agents-manager: refusing symlinks inside the Cargo target cache' >&2; return 1; }
  }
}
invalidate_target_fingerprints() {
  [ ! -L target ] || { echo 'agents-manager: refusing to invalidate through a target symlink' >&2; return 1; }
  [ ! -d target ] || {
    cache_symlink=$(find -P target -type l -print -quit) || return 1
    if [ -n "$cache_symlink" ]; then
      echo 'agents-manager: discarding Cargo target containing symlinks' >&2
      rm -rf -- target
      return
    fi
    find -P target -type d -name .fingerprint -prune -exec rm -rf -- '{}' +
    find -P target -type f -name '*.d' -exec rm -f -- '{}' +
  }
}
prepare_touch_stamp() {
  validate_target_cache_paths || return 1
  touch_now=$(LC_ALL=C date +%s.%N) || return 1
  touch_artifact_mtimes=
  if [ -d target ]; then
    touch_artifact_mtimes=$(LC_ALL=C find -P target -type f \( -path '*/.fingerprint/*' -o -name '*.d' -o -path '*/build/*/output' \) -printf '%T@\n') || return 1
  fi
  touch_artifact_max=$(printf '%s\n%s\n' "$touch_now" "$touch_artifact_mtimes" | LC_ALL=C awk '
    BEGIN { maximum = -1; valid = 1 }
    NF == 0 { next }
    NF != 1 || $1 !~ /^[0-9]+([.][0-9]+)?$/ { valid = 0; next }
    { if ($1 > maximum) maximum = $1 }
    END { if (!valid || maximum < 0) exit 1; printf "%.9f\n", maximum }
  ') || return 1
  LC_ALL=C awk -v now="$touch_now" -v artifact_max="$touch_artifact_max" 'BEGIN { exit !(artifact_max <= now) }' || return 1
  touch_stamp=$(LC_ALL=C awk -v now="$touch_now" -v artifact_max="$touch_artifact_max" 'BEGIN { maximum = now; if (artifact_max > maximum) maximum = artifact_max; printf "%.0f\n", int(maximum) + 1 }') || return 1
  [ -n "$touch_stamp" ]
}
touch_one_at_safe_mtime() {
  touch_path=./$1
  touch -m -d "@$touch_stamp" -- "$touch_path" || return 1
  touch_actual=$(LC_ALL=C find -P "$touch_path" -maxdepth 0 -printf '%T@') || return 1
  LC_ALL=C awk -v actual="$touch_actual" -v artifact_max="$touch_artifact_max" 'BEGIN { exit !(actual > artifact_max) }'
}
verify_touch_mtimes() {
  touch_source_mtimes=$(LC_ALL=C find -P . \( -path './target' -o -path './.git' -o -path './.claude' \) -prune -o \( -type f -o -type l \) -printf '%T@\n') || return 1
  printf '%s\n' "$touch_source_mtimes" | LC_ALL=C awk -v artifact_max="$touch_artifact_max" '
    NF == 0 { next }
    NF != 1 || $1 !~ /^[0-9]+([.][0-9]+)?$/ || $1 <= artifact_max { invalid = 1 }
    END { exit invalid }
  '
}
wait_for_touch_stamp() {
  touch_after=$(LC_ALL=C date +%s) || return 1
  if [ "$touch_after" -ge "$touch_stamp" ]; then return 0; fi
  sleep 1 || return 1
  touch_after=$(LC_ALL=C date +%s) || return 1
  [ "$touch_after" -ge "$touch_stamp" ]
}

printf 'AM_SYNC home %s\n' "$HOME"
case "${SHELL:-}" in */zsh) ba_rc=.zshrc; ba_sh=zsh ;; *) ba_rc=.bashrc; ba_sh=bash ;; esac
printf 'AM_SYNC shell %s\n' "$ba_sh"
if [ -f "$HOME/$ba_rc" ] && [ ! -L "$HOME/$ba_rc" ]; then
  grep -E '^[[:space:]]*(alias[[:space:]]+)?(cc[0-6]|co[0-6]|gk[0-6]|ag[1-6])=' "$HOME/$ba_rc" 2>/dev/null | sed 's/^/AM_ALIAS /'
fi
printf 'AM_SYNC end\n'

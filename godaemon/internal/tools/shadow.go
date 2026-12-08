package tools

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

func AgyIdentityHome(env map[string]string) (string, bool) {
	v := trimSpace(env["HOME"])
	if v == "" {
		return "", false
	}
	return v, true
}

func AgyShadowHomeSh(dir, realHome string) string {
	return "real=" + hosts.SHQuote(realHome) + "; dir=" + hosts.SHQuote(dir) + "\n" + agyShadowBody
}

const agyShadowBody = `[ -n "$real" ] && [ -n "$dir" ] && [ "$dir" != "$real" ] || exit 0
mkdir -p "$dir/.gemini" "$dir/.config" || exit 1
dirp=$(cd "$dir" 2>/dev/null && pwd -P)
for p in "$real"/.[!.]* "$real"/..?* "$real"/*; do
  [ -e "$p" ] || [ -L "$p" ] || continue
  [ "$p" != "$dir" ] || continue
  # 指回這個影子家目錄的連結（目錄改名後留下的舊名相容連結，例 ` + "`~/.agy-` → `.agy-ag1`" + `）不連進來：連了就是自己繞回自己。
  if [ -L "$p" ] && [ -d "$p" ] && [ -n "$dirp" ] && [ "$(cd "$p" 2>/dev/null && pwd -P)" = "$dirp" ]; then continue; fi
  n=${p##*/}
  case "$n" in .gemini|.config) continue ;; esac
  if [ "$n" = Library ] && [ -d "$p" ]; then
    # macOS：login Keychain 的位置是 ` + "`$HOME/Library/Keychains`" + `，整個 Library 連回去＝身份照樣讀到預設帳號的 token。
    # 所以 Library 自己建成真目錄，裡面的每一項連回真的 Library，唯獨 Keychains 不連（只移掉舊的整包連結，不碰目標）。
    [ -L "$dir/Library" ] && rm -f "$dir/Library"
    mkdir -p "$dir/Library" || exit 1
    for c in "$p"/.[!.]* "$p"/..?* "$p"/*; do
      [ -e "$c" ] || [ -L "$c" ] || continue
      cn=${c##*/}
      case "$cn" in Keychains) continue ;; esac
      [ -e "$dir/Library/$cn" ] || [ -L "$dir/Library/$cn" ] || ln -s "$c" "$dir/Library/$cn"
    done
    continue
  fi
  [ -e "$dir/$n" ] || [ -L "$dir/$n" ] || ln -s "$p" "$dir/$n"
done
for p in "$real"/.config/* "$real"/.config/.[!.]*; do
  [ -e "$p" ] || [ -L "$p" ] || continue
  n=${p##*/}
  [ "$n" != antigravity ] || continue
  [ -e "$dir/.config/$n" ] || [ -L "$dir/.config/$n" ] || ln -s "$p" "$dir/.config/$n"
done
# 首次啟動精靈（agy 1.5.9 實測：色彩頁→Terms 頁）的完成旗標在 ` + "`.gemini/antigravity-cli/cache/onboarding.json`" + `；
# 影子家目錄是空的所以每個身份第一次都會卡在精靈（AG Man 不代按）。真家目錄已完成的話把旗標檔**複製**過去
# （複製不連結：agy 會改寫它，各身份各一份；同意頁的選擇**不存在本機**（實測只有 onboarding.json 變 true），所以複製旗標不代任何人同意；不動憑證 antigravity-oauth-token 與 credential-user-scope，也沒有 Keychain）。
# 影子那份已經完成就不動；還沒完成（或沒有）才補，所以既有的影子家目錄下次啟動也會補上。
src="$real/.gemini/antigravity-cli/cache"; dst="$dir/.gemini/antigravity-cli/cache"
if grep -q '"onboardingComplete": *true' "$src/onboarding.json" 2>/dev/null \
   && ! grep -q '"onboardingComplete": *true' "$dst/onboarding.json" 2>/dev/null; then
  mkdir -p "$dst" && cp "$src/onboarding.json" "$dst/onboarding.json"
  [ -f "$src/nux_state.json" ] && [ ! -e "$dst/nux_state.json" ] && cp "$src/nux_state.json" "$dst/nux_state.json"
fi
# 首次精靈（色彩主題、資料蒐集同意、進專案的信任框）：agy 走完精靈時寫 ` + "`cache/onboarding.json`" + `（2026-11-15 實測：精靈期間
# 只動 credential-user-scope、settings.json 與這個檔，帳號端的同意設定在伺服器）。新的影子家目錄預先寫好完成旗標＝不跳精靈。
# 不替使用者同意：沒有走資料蒐集同意頁，就沒有送出任何同意（預設勾選的「Yes, I agree…」不會被按下）。
cfg="$dir/.gemini/antigravity-cli"
mkdir -p "$cfg/cache" "$dir/.gemini/config" || exit 1
ob="$cfg/cache/onboarding.json"
[ -e "$ob" ] || (umask 077; printf '{\n  "consumerOnboardingComplete": true,\n  "enterpriseOnboardingComplete": false,\n  "onboardingComplete": true\n}\n' > "$ob")
# settings.json：**複製**（不連結：agy 寫它是原子取代，連結會被換成一般檔）。帶著 AG Man 的 statusLine（狀態讀取）與 trustedWorkspaces。
st="$cfg/settings.json"
[ -e "$st" ] || [ ! -f "$real/.gemini/antigravity-cli/settings.json" ] || cp "$real/.gemini/antigravity-cli/settings.json" "$st"
# AG Man 的狀態 hook（hooks.json 與 hooks/）：缺了的話 AG Man 讀不到這個身份的 agy 狀態（精靈畫面也因此被判 idle）。
for n in hooks.json hooks; do
  src="$real/.gemini/config/$n"
  [ -e "$src" ] || [ -L "$src" ] || continue
  [ -e "$dir/.gemini/config/$n" ] || [ -L "$dir/.gemini/config/$n" ] || ln -s "$src" "$dir/.gemini/config/$n"
done
# AG Man 的狀態 hook（` + "`.gemini/config/hooks.json`" + `＋` + "`hooks/`" + `）與 ` + "`settings.json`" + ` 的 statusLine／trustedWorkspaces 只裝在真家目錄；
# 影子的 ` + "`.gemini`" + ` 是空的，AG Man 就讀不到 agy 的狀態（精靈畫面被判 idle 的原因之一）。hooks 連結回去（AG Man 換版會跟著更新）；
# settings.json 是 agy 會原子改寫的檔（symlink 會被換成一般檔），所以只在影子沒有（或只有空物件）時**複製**真的當種子。
# 這也讓真家目錄已信任的工作資料夾不再跳「Do you trust」框；之後新的信任由 trust.rs 寫進影子自己的檔。
mkdir -p "$dir/.gemini/config" || exit 1
for f in hooks.json hooks; do
  [ -e "$real/.gemini/config/$f" ] || continue
  [ -e "$dir/.gemini/config/$f" ] || [ -L "$dir/.gemini/config/$f" ] || ln -s "$real/.gemini/config/$f" "$dir/.gemini/config/$f"
done
rs="$real/.gemini/antigravity-cli/settings.json"; ds="$dir/.gemini/antigravity-cli/settings.json"
if [ -s "$rs" ] && { [ ! -e "$ds" ] || [ "$(tr -d ' \n\t' < "$ds" 2>/dev/null)" = "{}" ]; }; then
  mkdir -p "$dir/.gemini/antigravity-cli" && [ ! -L "$ds" ] && cp "$rs" "$ds"
fi
exit 0
`

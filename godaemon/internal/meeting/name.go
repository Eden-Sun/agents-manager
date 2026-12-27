package meeting

import (
	"log/slog"
	"strings"
	"unicode"
)

const (
	defaultName   = "弱雞"
	defaultSounds = "ruo/luo/nuo/rou ji/jin"
)

var readings = readingTable(map[string]string{
	"ruo": "若弱偌箬爇",
	"luo": "洛落羅罗蘿萝邏逻鑼锣籮箩騾骡螺裸駱骆絡络烙珞摞漯囉啰犖荦",
	"rou": "肉",
	"nuo": "諾诺挪糯懦儺傩搦喏",
	"ji": "雞鸡機机基積积擊击跡迹激姬飢饥肌譏讥磯矶畸稽緝缉羈羁箕嘰叽圾屐乩犄笄齎赍" +
		"及吉即急級级集極极疾籍輯辑棘寂嫉藉脊瘠亟戢楫殛汲岌笈佶幾几己擠挤戟麂" +
		"記记計计技季際际繼继紀纪寄既濟济劑剂忌績绩祭妓伎悸冀薊蓟暨驥骥覬觊髻鯽鲫霽霁稷",
	"jin": "金今斤津筋巾禁襟矜衿緊紧錦锦僅仅謹谨儘盡尽進进近晉晋浸勁劲燼烬靳覲觐縉缙噤瑾槿饉馑",
})

var notTheName = strings.NewReplacer(blanked(
	"若即若離", "若即若离", "若及時", "若及时", "若基於", "若基于", "若記得", "若记得", "若繼續", "若继续",
	"弱機率", "弱机率", "弱幾率", "弱几率", "弱積分", "弱积分", "減弱機", "减弱机", "薄弱機", "薄弱机", "諾基亞", "诺基亚",
	"邏輯", "逻辑",
	"雞肉", "鸡肉", "豬肉", "猪肉", "牛肉", "羊肉", "魚肉", "鱼肉", "肌肉", "骨肉", "皮肉", "血肉",
)...)

func blanked(words ...string) []string {
	var out []string
	for _, w := range words {
		out = append(out, w, "|")
	}
	return out
}

func readingTable(from map[string]string) map[rune]string {
	out := map[rune]string{}
	for sound, runes := range from {
		for _, r := range runes {
			out[r] = sound
		}
	}
	return out
}

type nameMatcher struct {
	text   string
	latin  bool
	sounds [][]string
}

func newNameMatcher(name string, sounds []string) nameMatcher {
	m := nameMatcher{latin: true}
	for _, r := range name {
		m.latin = m.latin && r <= unicode.MaxLatin1
	}
	m.text = m.plain(name)
	if name == defaultName && len(sounds) == 0 {
		sounds = []string{defaultSounds}
	}
	known := map[string]bool{}
	for _, s := range readings {
		known[s] = true
	}
	for _, one := range sounds {
		syllables := strings.Fields(strings.ToLower(one))
		ok := len(syllables) > 1
		for _, s := range syllables {
			for _, choice := range strings.Split(s, "/") {
				ok = ok && known[choice]
			}
		}
		if !ok {
			slog.Warn("meeting: a sound of the name is not usable", "sound", one)
			continue
		}
		m.sounds = append(m.sounds, syllables)
	}
	return m
}

func (m nameMatcher) plain(text string) string {
	words := strings.Fields(strings.ToLower(text))
	if m.latin {
		return strings.Join(words, " ")
	}
	return strings.Join(words, "")
}

func (m nameMatcher) in(text string) bool {
	return m.written(m.plain(text)) || m.sounded(text)
}

func (m nameMatcher) written(text string) bool {
	if m.text == "" {
		return false
	}
	if !m.latin {
		return strings.Contains(text, m.text)
	}
	word := func(r rune) bool { return r <= unicode.MaxLatin1 && (unicode.IsLetter(r) || unicode.IsDigit(r)) }
	for at := 0; ; {
		i := strings.Index(text[at:], m.text)
		if i < 0 {
			return false
		}
		at += i
		before, after := []rune(text[:at]), []rune(text[at+len(m.text):])
		if (len(before) == 0 || !word(before[len(before)-1])) && (len(after) == 0 || !word(after[0])) {
			return true
		}
		at += len(m.text)
	}
}

var nameAndYou = []string{"若即若離，", "若即若离，", "若即若離,", "若即若离,"}

func (m nameMatcher) sounded(text string) bool {
	text = strings.Join(strings.Fields(text), "")
	for _, heard := range nameAndYou {
		if rest, ok := strings.CutPrefix(text, heard); ok && rest != "" {
			if m.sounded(string([]rune(heard)[:2])) {
				return true
			}
		}
	}
	runes := []rune(notTheName.Replace(text))
	for i := range runes {
		for _, syllables := range m.sounds {
			ok := i+len(syllables) <= len(runes)
			for k := 0; ok && k < len(syllables); k++ {
				ok = strings.Contains("/"+syllables[k]+"/", "/"+readings[runes[i+k]]+"/")
			}
			if ok {
				return true
			}
		}
	}
	return false
}

func (m nameMatcher) is(text string) bool {
	runes := []rune(text)
	if text == strings.Join(strings.Fields(m.text), "") {
		return text != ""
	}
	if notTheName.Replace(text) != text {
		return false
	}
	for _, syllables := range m.sounds {
		ok := len(syllables) == len(runes)
		for i := 0; ok && i < len(syllables); i++ {
			ok = strings.Contains("/"+syllables[i]+"/", "/"+readings[runes[i]]+"/")
		}
		if ok {
			return true
		}
	}
	return false
}

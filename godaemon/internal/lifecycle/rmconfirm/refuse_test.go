package rmconfirm

import (
	"math/rand"
	"sort"
	"strings"
	"testing"
)

func TestRefusal(t *testing.T) {
	allowed := []string{
		"D=\"/tmp/claude-1000/x\"; rm -rf $D/*",
		"export D=/tmp/claude-1000/x; rm -rf $D/*",
		"rm -f \"${D:?}\"/*.png",
		"rm -f \"${D:?must be set}\"/\"$X\"/*.log",
		"rm -rf \"${D:?}\"/out/*",
		"rm -f \"${D:?}/out/x\"",
		"rm -f \"${D:?}\"/.*",
		"D=/tmp/claude-1000/x; rm -rf $D/*",
		"D=/tmp/claude-1000/x && rm -rf \"$D\"/*",
		"export D=/tmp/claude-1000/x; rm -rf ${D}/*",
		"D=\"/tmp/claude-1000/x\"; rm -rf \"${D}\"/*",
		"A=/tmp/a/b; B=/var/c/d; rm -rf $A/* $B/e/*",
		"D=/x; D=/tmp/a/b; rm -rf $D/*",
		"D=/tmp/a/b; rm -rf $D-old/*",
		"D=/tmp/a/b;rm -rf \"$D/c\"",
		"rm -rf /tmp/claude-1000/s/\"$ID\"/*",
		"rm -rf \"/tmp/claude-1000/$X/a\"",
		"rm -rf /srv/app/cache/x",
		"rm -rf /home/ubuntu/project/out/tmp/x",
		"rm -rf /Users/me/a/b/c",
		"rm -rf /mnt/c/data/app/cache",
		"rm -rf build/out",
		"rm -f dist/*.map",
	}
	refused := []string{
		"rm -rf ~/project/out/tmp/$X",
		"rm -rf \"${D:?}\"/out/$X",
		"rm -rf /tmp/claude-1000/$X/a",
		"rm -f /tmp/claude-1000/$X/a.png",
		"rm -rf /tmp/a/b/x-${N}_y",
		"rm -rf ~/proj/build/out/$X",
		"rm -f ~/project/out/$X",
		"rm -rf /home/ubuntu/project/out/tmp/$X",
		"rm -rf /var/lib/app/cache/$X",
		"rm -f /var/lib/$X",
		"  rm -rf /tmp/a/b/$X /tmp/c/d/$Y  ",
		"rm -r -f --verbose /tmp/a/b/$X",
		"rm -rf -- /tmp/a/b/$X",
		"rm -rf /tmp/a/b/$X -v",
		"rm -rf /tmp/a/.cache/$X",
		"rm -rf /srv/app/cache/$D",
		"rm -rf /srv/app/cache/$D/*",
		"rm -rf /srv/app/cache/x-$D",
		"rm -rf /mnt/c/Users/alice",
		"rm -rf /mnt/c/Users/alice/cache/x",
		"rm -rf /Volumes/data/Users/alice",
		"rm -rf /srv/home/app/cache/x",
		"rm -rf /home/ubuntu/home/x",
		"D=/mnt/c/Users/alice; rm -rf $D/*",
		"rm -rf /tmp/a/$path",
		"rm -rf /tmp/a/b/$fpath",
		"rm -rf /tmp/a/b/$signals",
		"rm -rf /tmp/a/b/\"$path\"",
		"rm -rf /tmp/a/b/${path}",
		"rm -rf \"/tmp/a/b/$path\"",
		"rm -rf /tmp/a/b/$USER",
		"rm -rf /tmp/a/b/x-$PATH",
		"rm -rf \"${HOME:?}\"",
		"rm -rf \"${D:?}\"/*",
		"rm -rf \"${PWD:?}\"",
		"rm -rf --no-preserve-root \"${D:?}\"",
		"rm -rf ${D:?}/*",
		"rm -rf \"${D:?}\"",
		"rm -f \"${D:?}\"",
		"rm -f \"${D:?}\"/",
		"rm -f ${D:?}/*.png",
		"rm -rf ${D:?}/out/*",
		"rm -f \"${IFS:?}\"/x",
		"rm -f \"${BASH_SOURCE:?}\"/x",
		"rm -f \"${LC_ALL:?}\"/x",
		"rm -f \"${_:?}\"/x",
		"rm -f \"${TMPDIR:?}\"/*",
		"rm -rf \"${D:?}\"/$X/out",
		"rm -rf \"${D:?}$X\"/out/*",
		"rm -f \"${D?}\"/*.png",
		"rm --no-preserve-root -rf /tmp/a/b/$X",
		"rm -rf /tmp/a/b/$X --no-preserve-root",
		"rm --no-pres -rf /tmp/a/b/$X",
		"rm --r /tmp/a/b/$X",
		"rm --interactive=never -rf /tmp/a/b/$X",
		"rm - /tmp/a/b/$X",
		"rm -rfx /tmp/a/b/$X",
		"rm -rf /tmp/a/$X../$Y../*",
		"rm -rf /tmp/a/${X:-../..}/*",
		"rm -rf /tmp/a/b/${X:-c}",
		"rm -rf /tmp/a/b/${X:=c}",
		"rm -rf /tmp/a/b/${X:+c}",
		"rm -rf /tmp/a/b/${X#c}",
		"rm -rf /tmp/a/b/${X%c}",
		"rm -rf /tmp/a/b/${X/c/d}",
		"rm -rf /tmp/a/b/${#X}",
		"rm -rf /tmp/a/b/${!X}",
		"rm -rf /tmp/a/b/c..d",
		"rm -rf /tmp/a/../../$X",
		"rm -rf \"/tmp/a/b/..\"",
		"D=/tmp/a/b/..; rm -rf $D/*",
		"rm -rf /tmp/a/b/$X\"..\"",
		"_=/tmp/a/b; rm -rf $_/*",
		"IFS=/tmp/a/b; rm -rf $IFS/*",
		"RANDOM=/tmp/a/b; rm -rf $RANDOM/*",
		"PATH=/tmp/a/b; rm -rf $PATH/*",
		"HOME=/tmp/a/b; rm -rf $HOME/*",
		"PWD=/tmp/a/b; rm -rf $PWD/*",
		"BASH_ENV=/tmp/a/b; rm -rf $BASH_ENV/*",
		"LC_ALL=/tmp/a/b; rm -rf $LC_ALL/*",
		"LANG=/tmp/a/b; rm -rf $LANG/*",
		"_x=/tmp/a/b; rm -rf $_x/*",
		"TMPDIR=/tmp/a/b; rm -rf $TMPDIR/*",
		"rm -rf /tmp/a/b/$_",
		"rm -rf /tmp/a/b/$1",
		"rm -rf /tmp/a/b/$@",
		"rm -rf /tmp/a/b/$*",
		"rm -rf /tmp/a/b/$?",
		"rm -rf /tmp/a/b/$$",
		"rm -rf /tmp/a/b/$!",
		"rm -rf /tmp/a/b/$-",
		"rm -rf /tmp/a/b/${1}",
		"rm -rf /tmp/a/b/${_}",
		"rm -rf /tmp/a/b/$#",
		"rm -rf project/$X",
		"rm -rf .ssh/$X",
		"rm -rf ~/project/agents-manager/$X/*",
		"rm -rf ~/.config/agents-manager/$X",
		"rm -rf build/$X",
		"rm -rf ./dist/${NAME}/*",
		"rm -f build/$X",
		"rm -rf /var/lib/$X",
		"rm -rf /var/tmp/$X",
		"rm -rf /private/tmp/$X/*",
		"rm -rf /home/ubuntu/project/out/$X",
		"rm -rf /Users/me/a/b/$X",
		"rm -rf /root/a/b/$X",
		"rm -f /home/ubuntu/project/$X",
		"rm -f ~/project/$X",
		"rm -rf $S/out/a/b/*.png",
		"rm -rf $HOME/a/b/c/$X",
		"rm -rf /tmp/a/b/long-na...",
		"rm -rf /tmp/a/b/long-na... /tmp/a/b/c",
		"rm -rf /tmp/a/b/long-na…",
		"rm -f $D/*",
		"rm -f \"$D\"/*",
		"rm -rf /tmp/$X/*",
		"rm -rf $S/out/*.png",
		"rm -rf $(echo /tmp/zz-none)/*",
		"rm -rf \"$(echo tmpdir2)\"",
		"rm -rf /",
		"rm -rf /*",
		"rm -rf ~",
		"rm -rf ~/",
		"rm -rf ~/*",
		"rm -rf ~/$X",
		"rm -rf ~other/a/b/c",
		"rm -rf $HOME",
		"rm -rf $HOME/*",
		"rm -rf ${HOME}/$X/*",
		"rm -rf /home/ubuntu/$X",
		"rm -rf /home/$U/a/b/c",
		"rm -rf /etc",
		"rm -rf /etc/nginx",
		"rm -rf /tmp/*.png",
		"rm -rf /tmp/a/b/$X /tmp/$Y",
		"rm -rf $X",
		"rm -rf $X*",
		"rm -rf *",
		"rm -rf .",
		"rm -rf ./$X",
		"rm -rf",
		"rm $FLAGS /tmp/a/b/c",
		"rm -$F /tmp/a/b/c",
		"rm -rf /tmp/a/b/{c,/}",
		"rm -rf /tmp/a/b\\ c/$X",
		"rm -rf /tmp/a/b/$X; echo done",
		"rm -rf /tmp/a/b/$X && rm -rf $Y/*",
		"cat list | rm -rf /tmp/a/b/$X",
		"rm -rf /tmp/a/b/$X &",
		"rm -rf /tmp/a/b/$X > /dev/null",
		"sudo rm -rf /tmp/a/b/$X",
		"command rm -rf /tmp/a/b/$X",
		"/bin/rm -rf /tmp/a/b/$X",
		"rm -rf /tmp/a/b/$X\nrm -rf /",
		"rm -rf /tmp/a/b/$X\r/c",
		"rm -rf /tmp/a/b/$(cat x",
		"rm -rf \"/tmp/a/b/$X",
		"",
		"D=/tmp; rm -rf $D/*",
		"D=/tmp/a/b; D=/tmp; rm -rf $D/*",
		"D=/; rm -rf $D/*",
		"D=//; rm -rf $D*",
		"D=/home/ubuntu; rm -rf $D/*",
		"D=/tmp/a/b rm -rf $D/*",
		"D=/tmp/a/b; E=/x rm -rf $D/*",
		"D=/tmp/a/b; D=$X; rm -rf $D/*",
		"D=/tmp/a/b; D=; rm -rf $D/*",
		"D=/tmp/a/b; unset D; rm -rf $D/*",
		"D=/tmp/a/b; rm -rf $E/*",
		"D=/tmp/a/b; rm -rf $Dx/*",
		"D=tmp/a/b; rm -rf $D/*",
		"D=/tmp/a/*; rm -rf $D",
		"D=/tmp/$X/b; rm -rf $D/*",
		"D=/tmp/a/`id`; rm -rf $D/*",
		"D=$(mktemp -d); rm -rf $D/*",
		"D=~/a/b; rm -rf $D/*",
		"D='/tmp/a /'; rm -rf $D*",
		"\"D\"=/tmp/a/b; rm -rf $D/*",
		"'D=/tmp/a/b'; rm -rf $D/*",
		"D=/tmp/a/b || rm -rf $D/*",
		"D=/tmp/a/b | rm -rf $D/*",
		"D=/tmp/a/b & rm -rf $D/*",
		"(D=/tmp/a/b; rm -rf $D/*)",
		"D=/tmp/a/b; cd $D; rm -rf $D/*",
		"cd /tmp/a/b && rm -rf ./x/y",
		"D=/tmp/a/b; sudo rm -rf $D/*",
		"D=/tmp/a/b; rm -rf $D/*; rm -rf $X/*",
		"D=/tmp/a/b; rm -rf $D/*; echo ok",
		"D=/tmp/a/b; rm -rf $D/*;",
		"D=/tmp/a/b;; rm -rf $D/*",
		"D=/tmp/a/b",
		"local D=/tmp/a/b; rm -rf $D/*",
		"D=/tmp/claude-1000/x\nrm -rf ${D}/*",
		"D='/tmp/claude-1000/x'; rm -rf $D/*",
		"rm -rf -- /tmp/a/b/$(cat /tmp/x || echo)",
		"rm -rf '/var/tmp/my dir'/x/$X",
		"rm -rf /home/ubuntu/project/out/tmp/`cat f`",
		"rm -rf /tmp/a/b=c/$X",
		"rm -f ./dist/*.map",
		"rm -rf /tmp/a/b/.'.'/.'.'/.'.'/*",
		"rm -rf /tmp/a/b/.$X./.$Y./.$Z./*",
		"rm -rf /tmp/a/b/$X.$Y./*",
		"rm -rf /tmp/a/b/.\"$X\"./*",
		"D=/tmp/a/.; rm -rf $D./*",
		"D=/tmp/a/.; rm -rf $D/*",
		"D=/tmp/a/b; rm -rf $D./*",
		"FUNCNAME=/tmp/a/b; rm -rf $FUNCNAME/*",
		"DIRSTACK=/tmp/a/b; rm -rf $DIRSTACK/*",
		"GROUPS=/tmp/a/b; rm -rf $GROUPS/*",
		"SRANDOM=/tmp/a/b; rm -rf $SRANDOM/*",
		"HISTCMD=/tmp/a/b; rm -rf $HISTCMD/*",
		"EPOCHSECONDS=/tmp/a/b; rm -rf $EPOCHSECONDS/*",
		"OPTIND=/tmp/a/b; rm -rf $OPTIND/*",
		"SHELLOPTS=/tmp/a/b; rm -rf $SHELLOPTS/*",
		"path=/tmp/a/b; rm -rf $path/*",
		"status=/tmp/a/b; rm -rf $status/*",
		"argv=/tmp/a/b; rm -rf $argv/*",
		"Path=/tmp/a/b; rm -rf $Path/*",
		"prompt=/tmp/a/b; rm -rf $prompt/*",
		"PS1=/tmp/a/b; rm -rf $PS1/*",
		"fpath=/tmp/a/b; rm -rf $fpath/*",
		"pipestatus=/tmp/a/b; rm -rf $pipestatus/*",
		"cdpath=/tmp/a/b; rm -rf $cdpath/*",
		"rm -f \"${path:?}\"/x",
		"rm -f \"${FUNCNAME:?}\"/x",
		"rm -f \"${status:?}\"/*.png",
		"rm -rf /users/me/a/b/$X",
		"rm -rf /HOME/u/a/b/$X",
		"rm -rf /Root/a/b/$X",
		"rm -rf \"${D:?}\"..",
		"rm -rf \"${D:?}\"*",
		"rm -rf \"${D:?}\"\"${E:?}\"/x",
		"rm -f \"${D:?}\"./x",
		"rm -f \"${D:?}\"/../x",
		"rm -rf /tmp/a/b/$X/.",
		"rm -rf /tmp/a/b/./$X",
		"rm -rf /tmp/a/b//$X",
		"rm -rf /tmp/a/b/$X/",
		"rm -rf /tmp/a/*/b",
		"rm -rf /tmp/a/b/*/$X",
		"rm -rf \"/tmp/a/b/*\"",
		"rm -rf \"~/a/b/c/$X\"",
		"rm -rf /tmp/a/b/$X.bak",
		"rm -rf /tmp/a/b/.$X",
		"rm -rf /tmp/a/b/$X$Y",
		"rm -rf /tmp/a/b/${X}${Y}",
		"rm -rf /tmp/a/b/\"$X\"x\"$Y\"",
		"rm -rf /tmp/a/\"b\"/$X",
		"rm -rf /tmp/a/b/\"x$X\"",
		"rm -rf /tmp/a/b/[ab]",
		"rm -rf /tmp/a/b/x,y",
		"rm -rf /tmp/a/b/x\ty",
		"rm -rf /tmp/a/b/é",
		"rm -rf /tmp/a/b/x%y",
		"rm -rf /tmp/a/b/x^y",
		"rm -rf /tmp/a/b/x#y",
		"rm -rf /tmp/a/b/x!y",
		"rm -rf /tmp/a/b/-x",
		"rm -rf -- -x/a",
		"rm -rf /tmp/a/b/+x",
		"rm -rf /tmp/a/b/~x",
		"rm -rf /tmp/a/b/x:y",
		"rm -rf /tmp/a/b/x=y",
		"rm -rf /tmp/a/b/{x}",
		"rm -rf /tmp/a/b/${X:?}",
		"rm -rf /tmp/a/b/\"${X:?a/b}\"",
		"D=/tmp/a/b; rm -rf /tmp/x/$D",
		"D=/tmp/a/b; rm -rf x$D/c",
		"D=/tmp/a/b; rm -rf ~/$D",
		"D=/tmp/a/b/; rm -rf $D/*",
		"D=/tmp/a/b.; rm -rf $D./*",
		"D=/tmp//a; rm -rf $D/*",
		"D=\"/tmp/a/b; rm -rf $D/*",
		"D=/tmp/a/b\"; rm -rf $D/*",
		"D = /tmp/a/b; rm -rf $D/*",
		"rm",
		"rm -rf --",
		"\"rm\" -rf /tmp/a/b/c",
		"rm \"-rf\" /tmp/a/b/c",
		"rm -rf /tmp/a/b/c ; ",
		"; rm -rf /tmp/a/b/c",
		"rm -rf /tmp/a/b/c & ",
		"rm -rf \"/tmp/a/b/c",
	}
	for _, command := range allowed {
		if reason := Refusal(command); reason != "" {
			t.Errorf("%q must be allowed: %s", command, reason)
		}
	}
	for _, command := range refused {
		if Refusal(command) == "" {
			t.Errorf("%q must be refused", command)
		}
	}
}

func TestUnquotedExpansionsAndUnverifiedHomeRoots(t *testing.T) {
	for _, command := range []string{
		"rm -rf /srv/app/cache/x",
		"rm -rf /srv/app/cache/x/*",
		"rm -rf /home/ubuntu/project/out/tmp/x",
		"rm -rf /Users/me/a/b/c",
		"rm -rf /tmp/claude-1000/s/\"$ID\"/*",
		"D=/srv/app/cache; rm -rf $D/*",
		"D=/srv/app/cache; rm -rf \"$D\"/*",
	} {
		if reason := Refusal(command); reason != "" {
			t.Errorf("%q must be allowed: %s", command, reason)
		}
	}
	for _, command := range []string{
		"rm -rf /srv/app/cache/$D",
		"rm -rf /srv/app/cache/$D/*",
		"rm -rf /srv/app/cache/${D}",
		"rm -rf /srv/app/cache/x-$D",
		"rm -rf /srv/app/cache/$D /srv/app/cache/x",
		"rm -rf /srv/app/cache/\"$D\"x$E",
		"D=/srv/app/cache; rm -rf /srv/app/cache/$E/*",
		"rm -rf /mnt/c/Users/alice",
		"rm -rf /mnt/c/Users/alice/cache/x",
		"rm -rf /Volumes/data/Users/alice",
		"rm -f /Volumes/data/home/alice/x",
		"rm -rf /srv/home/app/cache/x",
		"rm -rf /home/ubuntu/home/x",
		"rm -rf /srv/root/a/b/c",
		"D=/mnt/c/Users/alice; rm -rf $D/*",
	} {
		if Refusal(command) == "" {
			t.Errorf("%q must be refused", command)
		}
	}
}

func TestSpecialNamesAreOneSortedLowercaseTable(t *testing.T) {
	if !sort.StringsAreSorted(specialNames) {
		t.Fatal("specialNames must stay sorted: specialName searches it")
	}
	for i, name := range specialNames {
		if name != strings.ToLower(name) || i > 0 && name == specialNames[i-1] {
			t.Errorf("%q: lowercase and unique", name)
		}
	}
	for _, name := range []string{
		"FUNCNAME", "DIRSTACK", "GROUPS", "SRANDOM", "patchars", "dis_patchars", "functions_source", "dis_functions_source", "fpath", "signals", "path", "status", "argv", "Path", "IFS", "HOME", "PWD", "TMPDIR",
		"BASH_SOURCE", "COMP_WORDS", "HISTCMD", "LC_ALL", "ZSH_VERSION", "EPOCHSECONDS", "READLINE_LINE", "PROMPT", "prompt", "PS1", "ps4",
	} {
		if !specialName(name) {
			t.Errorf("%q must be special", name)
		}
	}
	for _, name := range []string{"D", "dir", "OUT", "tmp", "psx", "target_dir"} {
		if specialName(name) {
			t.Errorf("%q is an ordinary name", name)
		}
	}
}

func TestWhateverIsAllowedIsDeepAndHasNoDotOrEmptyComponent(t *testing.T) {
	pieces := []string{
		"rm", " ", " ", " ", "-rf", "-f", "-r", "--", "/", "/", "/", "/", "~/", "~", ".", ".", "..", "*", "?", "*.png", ".*",
		"tmp", "var", "home", "Users", "root", "u", "a", "b", "c", "x-1", ".cache", "$X", "${X}", "\"$X\"", "\"${X}\"", "\"${D:?}\"",
		"\"${D:? no}\"", "$D", "${D}", "\"$D\"", "$HOME", "\"", "D=/tmp/a/b", "D=/tmp", "D=/", "D=/home/u", "D=\"/var/x/y\"",
		"export ", ";", " && ", "=", ":", "{", "}", "$", "+", "-", "_", "&",
	}
	rng := rand.New(rand.NewSource(1))
	allowed := 0
	for range 200000 {
		var b strings.Builder
		if rng.Intn(3) == 0 {
			b.WriteString([]string{"D=/tmp/a/b; ", "D=/tmp; ", "D=/home/u/p && ", "export D=/var/x/y/z;"}[rng.Intn(4)])
		}
		b.WriteString("rm ")
		if rng.Intn(2) == 0 {
			b.WriteString("-rf ")
		}
		for n := 1 + rng.Intn(12); n > 0; n-- {
			b.WriteString(pieces[rng.Intn(len(pieces))])
		}
		command := b.String()
		targets, recursive, reason := decide(command)
		if reason != "" {
			continue
		}
		allowed++
		for _, target := range targets {
			lead := 0
			for i, p := range target.parts {
				text := p.pre + p.text + p.suf
				if p.kind == literal || p.kind == glob {
					if text == "" || strings.Trim(text, ".") == "" || strings.Contains(text, "..") {
						t.Fatalf("%q: component %q", command, text)
					}
				} else if strings.ContainsAny(text, "./") {
					t.Fatalf("%q: text beside an expansion %q", command, text)
				}
				if p.kind == glob && i != len(target.parts)-1 {
					t.Fatalf("%q: glob before the last component", command)
				}
				if p.kind == literal && lead == i {
					lead++
				}
			}
			switch target.root {
			case "/", "~/":
				floor := 2
				if target.root == "~/" && recursive {
					floor = 3
				}
				if lead < floor {
					t.Fatalf("%q: only %d literal components under %s", command, lead, target.root)
				}
				if first := strings.ToLower(target.parts[0].text); recursive && target.root == "/" && first != "tmp" && lead < 3 {
					t.Fatalf("%q: recursive outside /tmp with %d literal components", command, lead)
				} else if first == "home" || first == "users" || first == "root" {
					beyond := lead - 2
					if first == "root" {
						beyond = lead - 1
					}
					if beyond < floor || recursive && beyond < 3 {
						t.Fatalf("%q: %d literal components beyond the home directory", command, beyond)
					}
				}
			default:
				if target.parts[0].kind == proven {
					if len(target.parts) < 2 || recursive && target.parts[1].kind != literal {
						t.Fatalf("%q: a proven variable with nothing literal after it", command)
					}
					continue
				}
				for _, p := range target.parts {
					if p.kind == hole || p.kind == proven {
						t.Fatalf("%q: relative target with an expansion", command)
					}
				}
			}
		}
	}
	if allowed < 200 {
		t.Fatalf("only %d generated commands were allowed: the generator no longer exercises the allow path", allowed)
	}
}

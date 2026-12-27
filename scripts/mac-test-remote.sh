#!/usr/bin/env bash
set -uo pipefail

NOT_RUN=75
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export PATH="$HOME/.local/go/bin:$PATH"

skip() { echo "mac-test-remote: not run ($*)" >&2; exit "$NOT_RUN"; }
usage() {
    [ $# = 0 ] || echo "mac-test-remote: $*" >&2
    echo "usage: scripts/mac-test-remote.sh ./internal/pkg [./internal/pkg ...] [-- -test.run X -test.v]" >&2
    echo "       scripts/mac-test-remote.sh --shell scripts/some_test.sh" >&2
    exit 2
}

shell="" verbose=0 pkgs=() args=()
if [ "${1:-}" = --shell ]; then
    [ $# = 2 ] || usage "--shell takes one script"
    shell="${2#./}"
    case "/$shell/" in */../* | //*) usage "the script path must be relative to the repo root" ;; esac
    [ -f "$ROOT/$shell" ] || usage "no such script: $shell"
else
    while [ $# -gt 0 ] && [ "$1" != -- ]; do
        case "$1" in ./*) pkgs+=("$1") ;; *) usage "packages are given as ./path from godaemon: $1" ;; esac
        shift
    done
    [ "${#pkgs[@]}" -gt 0 ] || usage
    [ $# = 0 ] || shift
    for a in "$@"; do
        case "$a" in
            -test.v | -test.v=true | -test.v=test2json) verbose=1 ;;
            *) args+=("$a") ;;
        esac
    done
fi

target="${AGM_WEB_CHECK_SSH:-}"
conf="${AGM_WEB_CHECK_CONF:-$HOME/.config/agents-manager/web-check-remote}"
if [ -z "$target" ] && [ -f "$conf" ]; then IFS= read -r target <"$conf" || true; fi
[ -n "$target" ] || skip "no ssh target configured"
case "$target" in -* | *[[:space:]]*) skip "the configured ssh target is not usable" ;; esac

limit="${AGM_MAC_TEST_LIMIT:-900}"
beat_limit="${AGM_MAC_TEST_BEAT_LIMIT:-30}"
jobs="${AGM_MAC_TEST_JOBS:-4}"
for n in "$limit" "$beat_limit" "$jobs"; do
    case "$n" in '' | *[!0-9]*) skip "a limit is not a number" ;; esac
done
[ "$jobs" -ge 1 ] && [ "$jobs" -le 4 ] || skip "AGM_MAC_TEST_JOBS must be 1 to 4"
for tool in ssh git tar gzip timeout base64 perl; do
    command -v "$tool" >/dev/null 2>&1 || skip "$tool is missing here"
done
zip="gzip -3"
command -v pigz >/dev/null 2>&1 && zip="pigz -3"
nonce="$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
[ "${#nonce}" = 16 ] || skip "no random run id"

tmp="$(mktemp -d "${TMPDIR:-/tmp}/am-mac-test.XXXXXX")" || skip "no temp dir"
trap '/bin/rm -rf "${tmp:?}"' EXIT
mkdir -p "$tmp/p/bin" "$tmp/b" || skip "no temp dir"
now() { perl -MTime::HiRes=time -e 'printf "%.1f", time'; }
since() { perl -MTime::HiRes=time -e 'printf "%.1f", time - $ARGV[0]' "$1"; }

remote_ssh() {
    timeout --foreground -k 10 "$1" ssh -o BatchMode=yes -o ConnectTimeout=10 -o StrictHostKeyChecking=yes \
        -o UpdateHostKeys=no -o ServerAliveInterval=5 -o ServerAliveCountMax=3 -- "$target" "$2"
}
uid="$(remote_ssh 30 'echo "AGM_MAC_UID $(id -u)"' </dev/null 2>/dev/null | sed -n 's/^AGM_MAC_UID //p')"
case "$uid" in '' | *[!0-9]*) skip "the Mac is unreachable" ;; esac
base="${AGM_MAC_TEST_PARENT:-/private/tmp}/agm-mt-$uid"
case "$base" in /*) ;; *) skip "AGM_MAC_TEST_PARENT must be absolute" ;; esac
case "$base" in *[!A-Za-z0-9/._-]*) skip "AGM_MAC_TEST_PARENT has unusual characters" ;; esac

t="$(now)"
: >"$tmp/p/plan"
if [ -n "$shell" ]; then
    printf '1\tshell\t%s\t.\n' "$shell" >"$tmp/p/plan"
    runnable=1
else
    command -v go >/dev/null 2>&1 || skip "go is missing here"
    unset AGM_GO_LOCAL
    export GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 GOMAXPROCS="${AGM_MAC_TEST_BUILD_PROCS:-6}"
    cd "$ROOT/godaemon" || skip "no godaemon directory"
    go list -e -f '{{.ImportPath}}{{"\t"}}{{.Dir}}{{"\t"}}{{len .TestGoFiles}}{{len .XTestGoFiles}}{{"\t"}}{{if .Error}}error{{end}}' \
        "${pkgs[@]}" >"$tmp/list" || skip "go list failed"
    [ -s "$tmp/list" ] || usage "no packages match"
    i=0 top=0
    while IFS=$'\t' read -r path dir tests err; do
        [ -z "$err" ] || usage "go list cannot load $path"
        i=$((i + 1))
        rel="${dir#"$ROOT/"}"
        if [ "$tests" = 00 ]; then
            printf '%s\tnone\t%s\t%s\n' "$i" "${rel#godaemon/}" "$rel" >>"$tmp/p/plan"
            continue
        fi
        n=1
        while [ -e "$tmp/b/$n/${path##*/}" ]; do n=$((n + 1)); done
        mkdir -p "$tmp/b/$n" && : >"$tmp/b/$n/${path##*/}"
        printf '%s\n' "$path" >>"$tmp/b/$n.pkgs"
        [ "$n" -le "$top" ] || top=$n
        printf '%s\t%s\t%s\t%s\n' "$i" "$n/${path##*/}" "${rel#godaemon/}" "$rel" >>"$tmp/built"
    done <"$tmp/list"
    module="$(go list -m)" || skip "go list failed"
    source_path="-gcflags=$module/...=-trimpath=$ROOT=>$base/tree"
    n=1
    while [ "$n" -le "$top" ]; do
        mkdir -p "$tmp/o/$n"
        batch=()
        while IFS= read -r path; do batch+=("$path"); done <"$tmp/b/$n.pkgs"
        nice -n 10 go test -c -ldflags='-s -w' "$source_path" -o "$tmp/o/$n/" "${batch[@]}" 1>&2 ||
            echo "mac-test-remote: a package did not build" >&2
        n=$((n + 1))
    done
    runnable=0
    if [ -f "$tmp/built" ]; then
        while IFS=$'\t' read -r i bin name rel; do
            kind=nobuild
            if mv "$tmp/o/$bin.test" "$tmp/p/bin/$i" 2>/dev/null; then kind=go runnable=$((runnable + 1)); fi
            printf '%s\t%s\t%s\t%s\n' "$i" "$kind" "$name" "$rel" >>"$tmp/p/plan"
        done <"$tmp/built"
    fi
    unset GOOS GOARCH CGO_ENABLED GOMAXPROCS
    echo "mac-test-remote: built $runnable test binaries in $(since "$t")s" >&2
fi
if [ "$runnable" = 0 ]; then
    if grep -q $'\tnobuild\t' "$tmp/p/plan"; then
        echo "mac-test-remote: FAIL, nothing could be built" >&2
        exit 1
    fi
    echo "mac-test-remote: these packages have no test files for macOS" >&2
    exit 0
fi
: >"$tmp/p/args"
[ "${#args[@]}" = 0 ] || printf '%s\0' "${args[@]}" >"$tmp/p/args"

t="$(now)"
cd "$ROOT" || skip "no repo root"
git ls-files -z -- . ':!reports' ':(exclude,glob)docs/**/*.png' ':(exclude,glob)docs/**/*.jpg' \
    ':(exclude,glob)docs/**/*.gif' ':(exclude,glob)docs/**/*.mp4' >"$tmp/all" || skip "git ls-files failed"
while IFS= read -r -d '' f; do
    case "/$f" in
        */.env | */.env.* | *.pem | *.key | *.p12 | *.pfx | *.sqlite* | *.db | */.npmrc)
            echo "mac-test-remote: not sending $f" >&2
            continue
            ;;
    esac
    [ -f "$f" ] && [ ! -L "$f" ] && printf '%s\0' "$f"
done <"$tmp/all" >"$tmp/files"
if [ -n "$shell" ] && ! grep -qzxF -- "$shell" "$tmp/files"; then usage "not a tracked file: $shell"; fi
untracked="$(git ls-files -o --exclude-standard -- godaemon scripts | wc -l | tr -d ' ')"
[ "$untracked" = 0 ] || echo "mac-test-remote: $untracked untracked files under godaemon and scripts are not sent (git add -N sends them)" >&2
export COPYFILE_DISABLE=1
tar -cf "$tmp/p/tree.tar" --null -T "$tmp/files" || skip "tar failed"

cat >"$tmp/p/sandbox.sb" <<'SB'
(version 1)
(allow default)
(deny signal)
(allow signal (target same-sandbox))
(deny file-write*)
(allow file-write* (subpath (param "RUN")) (subpath "/dev/fd")
    (literal "/dev/null") (literal "/dev/zero") (literal "/dev/tty") (literal "/dev/ptmx")
    (literal "/dev/stdout") (literal "/dev/stderr"))
(deny file-read* (subpath (param "HOME")))
(deny file-read* file-write* file-ioctl (regex #"^/dev/ttys[0-9]+"))
(allow file-read* file-write* file-ioctl
    (require-all (regex #"^/dev/ttys[0-9]+") (extension "com.apple.sandbox.pty")))
(deny network*)
(allow network-bind network-inbound (local ip "localhost:*"))
(allow network-outbound (remote ip "localhost:*"))
(allow network* (local unix-socket (subpath (param "RUN"))) (remote unix-socket (subpath (param "RUN"))))
(deny process-exec (literal "/bin/launchctl") (literal "/usr/bin/open")
    (literal "/usr/bin/osascript") (literal "/usr/bin/security"))
(deny job-creation)
(deny appleevent-send)
(deny lsopen)
(deny mach-lookup (global-name "com.apple.SecurityServer") (global-name "com.apple.securityd.xpc")
    (global-name "com.apple.pasteboard.1"))
SB

cat >"$tmp/p/runner.pl" <<'PERL'
use strict;
use warnings;
use Fcntl;
use POSIX ();
use Socket;
use Time::HiRes qw(time sleep);

my ($nonce, $run, $base, $home, $outer, $jobs, $verbose) = @ARGV;
$| = 1;
my $bad = 0;
sub refuse { print "AGM_MAC_SKIP $nonce $_[0]\n"; exit 75 }

sub proof {
    my ($name, $allowed) = @_;
    my ($why, $ok) = ("$!", !$allowed && $!{EPERM});
    $why = "it was allowed" if $allowed;
    print "sandbox proof: $name: ", $ok ? "refused ($why)" : "NOT REFUSED ($why)", "\n";
    $bad = 1 unless $ok;
}
$! = 0;
proof("signal to an outside process", kill(0, $outer));
{
    my $file = "$base/proof-$nonce";
    my $made = sysopen(my $out, $file, O_WRONLY | O_CREAT | O_EXCL);
    proof("write outside the run directory", $made);
    unlink $file if $made;
}
proof("read of the real home", opendir(my $dir, $home));
{
    socket(my $sock, PF_INET, SOCK_STREAM, 0) or refuse("no socket: $!");
    fcntl($sock, F_SETFL, O_NONBLOCK);
    proof("connection to the outside", connect($sock, sockaddr_in(9, inet_aton("192.0.2.1"))));
}
refuse("the sandbox does not hold, no test was started") if $bad;
{
    my $child = fork;
    defined $child or refuse("cannot fork in the sandbox: $!");
    if (!$child) { sleep 20; POSIX::_exit(0) }
    kill("TERM", $child) or refuse("cannot signal an own child in the sandbox: $!");
    waitpid($child, 0);
    my ($srv, $cli);
    socket($srv, PF_INET, SOCK_STREAM, 0) && bind($srv, sockaddr_in(0, INADDR_LOOPBACK)) && listen($srv, 1)
        or refuse("cannot listen on localhost in the sandbox: $!");
    socket($cli, PF_INET, SOCK_STREAM, 0) && connect($cli, getsockname($srv))
        or refuse("cannot connect to localhost in the sandbox: $!");
    print "sandbox proof: own child, run directory and localhost: usable\n" if mkdir "$run/tree";
}
mkdir "$run/p/shim";
open(my $shim, ">", "$run/p/shim/mktemp") or refuse("cannot write in the run directory: $!");
print {$shim} "#!/bin/sh\ncase \"\$*\" in '' | -d | -q | -u | -dq | -qd | -du | '-d -q' | '-q -d') ",
    "exec /usr/bin/mktemp \"\$@\" \"\${TMPDIR:-$run}/tmp.XXXXXXXXXX\" ;; esac\nexec /usr/bin/mktemp \"\$@\"\n";
close $shim;
chmod 0755, "$run/p/shim/mktemp";
system("tar", "-xf", "$run/p/tree.tar", "-C", "$run/tree") == 0 or refuse("cannot unpack the tree");

open(my $plan, "<", "$run/p/plan") or refuse("no plan");
my @plan = map { chomp; [split /\t/] } <$plan>;
my @args = do { local $/ = "\0"; open(my $in, "<", "$run/p/args") or refuse("no arguments"); map { chomp; $_ } <$in> };
my %weight;
if (open(my $in, "<", "$run/tree/scripts/race-weights.tsv")) {
    while (<$in>) { $weight{$1 eq "pkg" ? $3 : "cmd/agents-managerd-go"} += $2 if /^(pkg|test) ([\d.]+) (\S+)/ }
}
my @queue = sort {
    ($weight{$b->[2]} // 0) <=> ($weight{$a->[2]} // 0) || -s "$run/p/bin/$b->[0]" <=> -s "$run/p/bin/$a->[0]"
} grep { $_->[1] eq "go" } @plan;
push @queue, grep { $_->[1] eq "shell" } @plan;
my (%running, %line);
my $failed = 0;
my $start = time;

sub start {
    my ($n, $kind, $name, $rel) = @{$_[0]};
    my $pid = fork;
    defined $pid or refuse("cannot fork: $!");
    if ($pid) { $running{$pid} = [$_[0], time]; return }
    my ($h, $t) = ("$run/h$n", "$run/$n");
    mkdir $h;
    mkdir $t;
    $ENV{HOME} = $h;
    $ENV{TMPDIR} = $t;
    $ENV{TMPPREFIX} = "$t/zsh";
    $ENV{XDG_CONFIG_HOME} = "$h/.config";
    $ENV{XDG_CACHE_HOME} = "$h/.cache";
    $ENV{XDG_DATA_HOME} = "$h/.local/share";
    $ENV{XDG_STATE_HOME} = "$h/.local/state";
    my $cwd = $rel eq "." ? "$run/tree" : "$run/tree/$rel";
    mkdir $cwd;
    $ENV{PWD} = $cwd;
    chdir $cwd or POSIX::_exit(126);
    open(STDIN, "<", "/dev/null");
    open(STDOUT, ">", "$run/o$n") or POSIX::_exit(126);
    open(STDERR, ">&", \*STDOUT);
    $SIG{$_} = "DEFAULT" for qw(HUP INT QUIT PIPE TERM);
    if ($kind eq "shell") { exec "/bin/bash", $name }
    else { exec "$run/p/bin/$n", "-test.paniconexit0", "-test.timeout=10m", "-test.v=test2json", @args }
    POSIX::_exit(126);
}

sub calls_ps {
    for my $file (glob("$_[0]/*_test.go")) {
        open(my $src, "<", $file) or next;
        while (<$src>) { return 1 if /"ps"|\bps -/ }
    }
    return 0;
}

sub finish {
    my ($job, $began, $status) = @_;
    my ($n, $kind, $name) = @$job;
    my $code = $status & 127 ? "signal " . ($status & 127) : "exit " . ($status >> 8);
    my ($passed, $done, $current, $last, @fail, @skip, @show, %hint) = (0, 0, "", "");
    open(my $in, "<", "$run/o$n");
    while (my $l = <$in>) {
        $l =~ s/\x16//g;
        my $noise = 0;
        if ($kind eq "go") {
            if ($l =~ /^\s*=== (?:RUN|CONT|NAME|PAUSE)\s+(\S*)/) { $current = $1; $noise = 1 }
            elsif ($l =~ /^\s*--- PASS: \S/) { $passed++ if $l =~ /^---/; $noise = 1 }
            elsif ($l =~ /^\s*--- FAIL: (\S+)/) { push @fail, $1 }
            elsif ($l =~ /^\s*--- SKIP: (\S+)/) {
                my $t = $1;
                push @skip, $current eq $t && $last =~ /\.go:\d+: (.+)/ ? "$t ($1)" : $t;
            }
            $done = 1 if $l eq "PASS\n";
            $last = $l unless $noise;
        }
        elsif ($l =~ /\bskip(?:ped|ping)?\b/i || $l =~ /略過/) { chomp(my $s = $l); push @skip, $s }
        $hint{"bash here-documents need /var/tmp"}++ if $l =~ /cannot create temp file for here document/;
        $hint{"ps cannot run"}++ if $l =~ /\bps: Operation not permitted|bin\/ps: operation not permitted/i;
        $hint{"mktemp -t ignores TMPDIR"}++ if $l =~ /mktemp: mk\w+ failed on/;
        $hint{"writes to /tmp or /var"}++ if $l =~ m{(?:^|[\s"])(?:/private)?/(?:tmp|var)/\S*: operation not permitted}i;
        $hint{"opens a directory above the run directory"}++ if $l =~ /openat .*: operation not permitted|Operation not permitted \(os error 1\)/;
        $hint{"unix socket path over 103 bytes"}++ if $l =~ /listen unix .*: bind: invalid argument/;
        push @show, $l if $verbose || !$noise;
    }
    my $ok = $status == 0 && ($kind eq "shell" || $done) && !@fail;
    $code = "ended without PASS" if $status == 0 && !$ok && !@fail;
    my $text = sprintf "%-4s  %s  %.1fs", $ok ? "ok" : "FAIL", $name, time - $began;
    $text .= @fail || @skip || $passed ? "  $passed passed" : "  no tests ran" if $kind eq "go";
    if (!$ok) {
        $failed = 1;
        my @leaf = grep { my $f = $_; !grep { index($_, "$f/") == 0 } @fail } @fail;
        $text .= sprintf "\n        failed (%s): %s", $code, @leaf ? join(", ", @leaf) : "no test named";
        $text .= "\n        seen in the output: $_ ($hint{$_}x)" for sort keys %hint;
    }
    $text .= "\n        skipped: $_" for @skip;
    if ($kind eq "go" && calls_ps("$run/tree/$job->[3]")) {
        $text .= "\n        note: its tests call ps, which cannot run here, so a pass may prove less";
    }
    $line{$n} = $text;
    if (!$ok || $verbose || $kind eq "shell") {
        my $cut = !$verbose && $kind eq "go" && @show > 300 ? @show - 300 : 0;
        print "\n===== $name\n";
        print "... $cut earlier lines left out, -- -test.v shows all\n" if $cut;
        print @show[$cut .. $#show];
    }
    else { printf "done %s\n", $name }
}

sub slots {
    my $load = `sysctl -n vm.loadavg` =~ /([\d.]+)/ ? $1 : 99;
    my $max = $load > 8 ? 1 : $load > 6 ? 2 : $jobs;
    return $max < $jobs ? $max : $jobs;
}

sub ours { grep { $_ != $$ && kill(0, $_) } 2 .. 99999 }

sub leave {
    open(my $out, ">", "$run/left") or return;
    print {$out} join(",", grep { getpgrp($_) != $$ } @_);
    close $out;
}
$SIG{TERM} = sub { leave(ours()); exit 75 };
my ($max, $asked) = (slots(), time);
while (@queue || %running) {
    if (time - $asked > 2) { ($max, $asked) = (slots(), time) }
    start(shift @queue) while @queue && keys %running < $max;
    my $pid = waitpid(-1, POSIX::WNOHANG());
    if ($pid > 0) { finish(@{delete $running{$pid}}, $?) if $running{$pid} }
    else { sleep 0.05 }
}
for my $job (@plan) {
    next unless $job->[1] eq "nobuild";
    $line{$job->[0]} = "FAIL  $job->[2]  did not build";
    $failed = 1;
}
print "\n===== summary\n";
print "$line{$_->[0]}\n" for grep { $line{$_->[0]} } sort { $a->[2] cmp $b->[2] } @plan;
my $none = grep { $_->[1] eq "none" } @plan;
print "$none packages have no test files for macOS\n" if $none;
printf "tests ran for %.1fs\n", time - $start;
$SIG{TERM} = "IGNORE";
my @left = ours();
leave(@left);
kill("KILL", grep { getpgrp($_) == $$ } @left);
exit $failed;
PERL

tar -cf - -C "$tmp/p" . | $zip >"$tmp/payload" || skip "tar failed"
size="$(wc -c <"$tmp/payload" | tr -d ' ')"
/bin/rm -rf "${tmp:?}/p" "${tmp:?}/o"
echo "mac-test-remote: packed $((size / 1048576)) MB in $(since "$t")s" >&2

remote="$(
    cat <<'REMOTE'
set -u
nonce=$1 limit=$2 beat_limit=$3 jobs=$4 verbose=$5 size=$6 base=$7
wpid=
owned=0
skip() { echo "AGM_MAC_SKIP $nonce $*"; exit 75; }
[ "$(uname -s)" = Darwin ] || skip "the target is not a Mac"
[ "$(id -u)" != 0 ] || skip "the target logs in as root"
home="$(cd "$HOME" && pwd -P)" || skip "no home directory"
lock="$base/lock"
run="$base/$(printf %.2s "$nonce")"
echo "AGM_MAC_MASK $nonce $( (echo "$home"; echo "$HOME"; id -un; hostname; hostname -s; scutil --get ComputerName; scutil --get LocalHostName) 2>/dev/null | base64 | tr -d '\n')"
wipe() {
    [ -d "$1" ] || return 0
    /bin/rm -rf "$1" 2>/dev/null && return 0
    chmod -R u+rwx "$1" 2>/dev/null
    /bin/rm -rf "$1"
}
cleanup() {
    if [ -n "$wpid" ]; then
        kill -TERM -- "-$wpid" 2>/dev/null
        for _ in 1 2 3 4 5 6 7 8 9 10; do
            kill -0 -- "-$wpid" 2>/dev/null || break
            sleep 0.2
        done
        kill -KILL -- "-$wpid" 2>/dev/null
    fi
    [ "$owned" = 1 ] || return 0
    if [ -s "$run/left" ]; then
        left="$(tr -cd '0-9,' <"$run/left")"
        ps -o pid=,stat=,etime=,comm= -p "$left" 2>/dev/null | awk '$2 !~ /^Z/ {print "WARNING: still running outside our process group, not killed: " $0}'
    fi
    /bin/rm -f "${base:?}/tree"
    wipe "${run:?}"
    /bin/rm -f "${base:?}/proof-${nonce:?}"
    /bin/rm -rf "${base:?}/lock"
}
trap cleanup EXIT
trap '' HUP PIPE
trap 'exit 75' INT TERM

command -v sandbox-exec >/dev/null 2>&1 || skip "sandbox-exec is missing there"
load="$(sysctl -n vm.loadavg | awk '{print $2}')"
free_mb="$(vm_stat | awk '/page size of/ {size=$8} /^Pages free:/ || /^Pages inactive:/ {sub(/\./,"",$NF); pages+=$NF} END {printf "%d", pages*size/1048576}')"
[ -n "$load" ] && [ -n "$free_mb" ] || skip "cannot read load or memory there"
[ -z "$(pgrep -x agm-call)" ] || skip "busy: an audio test (agm-call) is running there"
awk -v l="$load" 'BEGIN {exit !(l > 6)}' && skip "busy: load $load is above 6"
[ "$free_mb" -ge 3072 ] || skip "busy: ${free_mb} MB free+inactive is under 3 GB"

perl -e '
    my $dir = shift;
    mkdir($dir, 0700) or $!{EEXIST} or exit 1;
    my @s = lstat($dir) or exit 1;
    exit 1 unless ($s[2] & 0170000) == 0040000 && $s[4] == $< && ($s[2] & 07777) == 0700;
' "$base" || skip "$base is not a private directory of ours"
if ! mkdir "$lock" 2>/dev/null; then
    holder="" since=""
    read -r holder since <"$lock/owner" 2>/dev/null
    now="$(date +%s)"
    if [ -z "$since" ]; then
        [ -n "$(find "$lock" -maxdepth 0 -mmin +2 2>/dev/null)" ] || skip "another run holds the lock"
    elif kill -0 "$holder" 2>/dev/null && [ $((now - since)) -le "$(cat "$lock/limit" 2>/dev/null || echo 0)" ]; then
        skip "another run holds the lock"
    fi
    mv "$lock" "$base/stale-$nonce" 2>/dev/null || skip "another run holds the lock"
    /bin/rm -rf "${base:?}/stale-${nonce:?}"
    mkdir "$lock" 2>/dev/null || skip "another run holds the lock"
fi
owned=1
echo "$((limit + 420))" >"$lock/limit"
echo "$$ $(date +%s)" >"$lock/owner"
/bin/rm -f "$base/tree"
for old in "$base"/*; do
    [ "$old" = "$lock" ] || [ ! -d "$old" ] || wipe "${old:?}"
done
mkdir -p "$run/p" || skip "cannot create the run directory"
ln -s "$run/tree" "$base/tree" || skip "cannot link the tree"

perl -MTime::HiRes=time -e '
    my ($file, $left) = @ARGV;
    my ($start, $size) = (time, $left);
    open(my $out, ">", $file) or exit 1;
    binmode $out;
    while ($left > 0) {
        my $n = sysread(STDIN, my $buf, $left > 262144 ? 262144 : $left);
        exit 1 unless $n;
        print {$out} $buf or exit 1;
        $left -= $n;
    }
    close($out) or exit 1;
    printf "copied %.0f MB in %.1fs\n", $size / 1048576, time - $start;
' "$run/payload" "$size" || skip "the files did not arrive"
tar -xzf "$run/payload" -C "$run/p" || skip "cannot unpack the files"
/bin/rm -f "${run:?}/payload"

nice -n 10 perl -e 'setpgrp(0, 0); exec @ARGV or exit 126' \
    sandbox-exec -D RUN="$run" -D HOME="$home" \
    -f "$run/p/sandbox.sb" /usr/bin/env -i HOME="$run" TMPDIR="$run" LANG=en_US.UTF-8 GOMAXPROCS=4 \
    PATH="$run/p/shim":/Library/Developer/CommandLineTools/usr/bin:/usr/bin:/bin:/usr/sbin:/sbin \
    /usr/bin/perl "$run/p/runner.pl" "$nonce" "$run" "$base" "$home" "$$" "$jobs" "$verbose" </dev/null &
wpid=$!

perl -e '
    my ($pid, $limit, $beat) = @ARGV;
    my $start = time;
    my $last = time;
    my $in = "";
    vec($in, fileno(STDIN), 1) = 1;
    while (kill(0, $pid)) {
        exit 2 if time - $start >= $limit;
        exit 1 if time - $last >= $beat;
        my $ready = $in;
        if (select($ready, undef, undef, 0.3) > 0) {
            exit 1 unless sysread(STDIN, my $buf, 4096);
            $last = time;
        }
    }
' "$wpid" "$limit" "$beat_limit"
why=$?
case "$why" in
    0) ;;
    2) skip "time limit of ${limit}s reached" ;;
    *) skip "the caller went away" ;;
esac
wait "$wpid"
rc=$?
case "$rc" in
    0 | 1) echo "AGM_MAC_END $nonce $rc" ;;
    75) exit 75 ;;
    *) skip "the run ended without a result (exit $rc)" ;;
esac
REMOTE
)"

encoded="$(printf '%s' "$remote" | base64 | tr -d '\n')"
command_line="exec bash -c \"\$(printf %s $encoded | base64 --decode)\" agm-mac-test $nonce $limit $beat_limit $jobs $verbose $size $base 2>&1"
mask="$(printf '%s\n' "$target" "${target##*@}" "${target%%@*}"; timeout 10 ssh -G -- "$target" 2>/dev/null | sed -n 's/^hostname //p; s/^user //p')"

{
    cat "$tmp/payload"
    while kill -0 "$$" 2>/dev/null; do
        printf '.' || break
        sleep 1
    done
} 2>/dev/null | remote_ssh $((limit + 360)) "$command_line" 2>&1 | MASK="$mask" perl -MMIME::Base64 -e '
    $| = 1;
    my ($nonce, $file) = @ARGV;
    my @mask = split /\n/, $ENV{MASK};
    my $re;
    my $build = sub {
        my %seen;
        my @m = sort { length $b <=> length $a } grep { length && !$seen{$_}++ } @mask;
        $re = join "|", map { quotemeta } @m;
    };
    $build->();
    while (my $l = <STDIN>) {
        if ($l =~ /^AGM_MAC_MASK $nonce (\S+)$/) { push @mask, split /\n/, decode_base64($1); $build->(); next }
        if ($l =~ /^AGM_MAC_END $nonce (\d+)$/) { open(my $out, ">", $file); print {$out} $1; next }
        $l =~ s{(?<![A-Za-z0-9])($re)(?![A-Za-z0-9])}{substr($1, 0, 1) eq "/" ? "~" : "<mac>"}ge;
        $l =~ s/^AGM_MAC_SKIP $nonce /mac-test-remote: not run there: /;
        print $l;
    }
' "$nonce" "$tmp/rc"

[ -s "$tmp/rc" ] || skip "no result: refused, busy, unreachable, lost or timed out"
rc="$(cat "$tmp/rc")"
echo "mac-test-remote: finished with exit $rc, ${SECONDS}s in total" >&2
[ "$rc" = 0 ] && exit 0
exit 1

#!/bin/sh
# deploy/start.sh 시험. 가짜 docker와 가짜 망 명령만 쓴다: 실제 Docker, 포트, 이 컴퓨터의 IP를 보지 않는다.
# PATH에는 가짜 명령과 아래 TOOLS만 둔다. start.sh가 다른 명령에 기대면 여기서 실패한다.
# 다른 셸로 돌리려면: UNDER=dash sh scripts/start_test.sh
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(mktemp -d)"
trap 'rm -rf "$ROOT"' EXIT
trap 'exit 1' INT TERM
UNDER="$(command -v "${UNDER:-sh}")" || exit 2
TOOLS="sh sed grep awk tr cat dirname tail"

PASS=0; FAIL=0
check() { # 이름 조건(0이면 통과)
	if [ "$2" -eq 0 ]; then PASS=$((PASS + 1)); echo "ok   - $1"; else FAIL=$((FAIL + 1)); echo "FAIL - $1"; fi
}

REPO="$ROOT/my repo" # 빈칸이 든 폴더에서도 돌아야 한다
FAKE="$ROOT/fake"
mkdir -p "$ROOT/bin" "$ROOT/tools" "$REPO/deploy"
for t in $TOOLS; do ln -s "$(command -v "$t")" "$ROOT/tools/$t"; done
cp "$HERE"/../deploy/* "$REPO/deploy/"
PY="$(command -v python3)"

# 가짜 docker. $FAKE의 파일이 컨테이너의 상태다:
#   server, caddy   있으면 컨테이너가 있다. 글은 running, exited, created(만들었지만 켜지 못했다)
#   open            있으면 서버가 이 컴퓨터의 8377번 포트를 쥔다. 글은 여는 IP(모든 망이면 빈 줄)
#   cmd             서버 컨테이너의 명령, 한 줄에 하나
#   health, logs    /healthz의 답과 기록
#   next            켠 뒤의 /healthz
#   lag             새 링크가 기록에 보일 때까지 기록을 읽는 횟수
#   broken          off, denied, nocompose, mute(켜도 답하지 않는다)
#                   up(8377번을 잡지 못해 서버를 만들기만 한다), caddy(서버는 뜨고 Caddy가 포트를 잡지 못한다)
#   same            있으면 up이 서버를 다시 만들지 않는다(바뀐 것이 없을 때)
#   ports           다른 컨테이너가 연 포트
cat > "$ROOT/bin/docker" <<'D'
#!/bin/sh
PATH="$PATH:/bin:/usr/bin" # start.sh에는 없는 명령(rm)도 여기서는 쓴다
printf '%s\n' "$*" >> "$FAKE/calls"
broken="$(cat "$FAKE/broken" 2>/dev/null)"
started() {
	n=$(($(cat "$FAKE/count" 2>/dev/null || echo 0) + 1)); echo "$n" > "$FAKE/count"
	echo running > "$FAKE/server"
	url="$(sed -n '/^--public-url$/{n;p;}' "$FAKE/cmd")"
	[ "$broken" != mute ] || { : > "$FAKE/health"; echo "listen tcp: boom" >> "$FAKE/logs"; return; }
	cat "$FAKE/next" > "$FAKE/health"
	if grep -q '"setup"' "$FAKE/next"; then
		printf 'Open this link within 5 minutes.\n  %s/setup?code=NEW%02d-AAAAA\n' "$url" "$n" > "$FAKE/pending"
	fi
}
case "$1 ${2:-}" in
"compose version") [ "$broken" != nocompose ]; exit ;;
"ps "*)
	case "$broken" in
	off) echo "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?" >&2; exit 1 ;;
	denied) echo "permission denied while trying to connect to the Docker daemon socket" >&2; exit 1 ;;
	esac
	case "$*" in
	*publish=8377*project=orbit-mem* | *project=orbit-mem*publish=8377*)
		if [ -e "$FAKE/open" ] && [ "$(cat "$FAKE/server")" = running ]; then echo id-server; fi
		exit 0 ;;
	*publish=*)
		for p in $(cat "$FAKE/ports" 2>/dev/null); do case "$*" in *"publish=$p"*) echo other ;; esac; done
		exit 0 ;;
	*service=caddy*) what=caddy ;;
	*service=orbit-mem-server*) what=server ;;
	*) exit 0 ;;
	esac
	case "$*" in *project=orbit-mem\ * | *project=orbit-mem) ;; *) exit 0 ;; esac
	[ -e "$FAKE/$what" ] || exit 0
	case "$*" in *status=running*) [ "$(cat "$FAKE/$what")" = running ] || exit 0 ;; esac
	echo "id-$what" ;;
"inspect "*) case "$*" in *HostIp*) cat "$FAKE/open" 2>/dev/null || true ;; *StartedAt*) cat "$FAKE/count" 2>/dev/null || echo 0 ;; *) cat "$FAKE/cmd" ;; esac ;;
"compose "*)
	case " $* " in
	*" exec "*) # 표준 입력을 읽는 것은 실제와 같다. start.sh가 사람의 입력을 빼앗기면 안 된다
		cat > /dev/null
		[ "$(cat "$FAKE/server" 2>/dev/null)" = running ] && [ -s "$FAKE/health" ] || exit 1
		cat "$FAKE/health" ;;
	*" logs "*)
		if [ -s "$FAKE/pending" ]; then
			lag=$(cat "$FAKE/lag" 2>/dev/null || echo 0)
			if [ "$lag" -gt 0 ]; then echo $((lag - 1)) > "$FAKE/lag"; else cat "$FAKE/pending" >> "$FAKE/logs"; rm "$FAKE/pending"; fi
		fi
		cat "$FAKE/logs" ;;
	*" restart "*) started ;;
	*" up "*)
		printf 'DOMAIN=%s IP=%s BIND=%s\n' "${ORBIT_DOMAIN:-}" "${ORBIT_IP:-}" "${ORBIT_BIND:-}" > "$FAKE/env"
		case "$*" in *compose.ip.yaml*) url="http://${ORBIT_IP:?}:8377" ;; *) url="https://${ORBIT_DOMAIN:?}" ;; esac
		[ "$(sed -n '/^--public-url$/{n;p;}' "$FAKE/cmd" 2>/dev/null)" = "$url" ] || : > "$FAKE/logs" # 새 컨테이너다
		printf 'serve\n--listen\n0.0.0.0:8377\n--public-url\n%s\n' "$url" > "$FAKE/cmd"
		case "$*" in */compose.yaml*) rm -f "$FAKE/open"; echo created > "$FAKE/caddy" ;; *--remove-orphans*) rm -f "$FAKE/caddy" ;; esac
		case "$*" in *compose.ip.yaml*) echo "${ORBIT_BIND:-}" > "$FAKE/open" ;; *behind-proxy*) echo 127.0.0.1 > "$FAKE/open" ;; esac
		[ "$broken" != up ] || { echo created > "$FAKE/server"; echo "bind: address already in use" >&2; exit 1; }
		[ -e "$FAKE/same" ] || started
		case "$*" in */compose.yaml*)
			[ "$broken" != caddy ] || { echo "Bind for 0.0.0.0:80 failed: port is already allocated" >&2; exit 1; }
			echo running > "$FAKE/caddy" ;;
		esac ;;
	*) echo "가짜 docker가 모르는 명령: $*" >&2; exit 9 ;;
	esac ;;
*) echo "가짜 docker가 모르는 명령: $*" >&2; exit 9 ;;
esac
D

# 가짜 망 명령. listen에는 듣는 주소를 한 줄에 하나씩, ip에는 기본 경로의 IP를 적는다. 답의 꼴은 실제 명령의 것이다.
cat > "$ROOT/bin/uname" <<'D'
#!/bin/sh
echo "${FAKE_OS:-Linux}"
D
cat > "$ROOT/bin/ss" <<'D'
#!/bin/sh
echo 'State  Recv-Q Send-Q Local Address:Port Peer Address:PortProcess'
while read -r a; do echo "LISTEN 0      511          $a      0.0.0.0:*          "; done < "$FAKE/listen"
D
cat > "$ROOT/bin/netstat" <<'D'
#!/bin/sh
echo 'Active Internet connections (including servers)'
echo 'Proto Recv-Q Send-Q  Local Address          Foreign Address        (state)'
echo 'tcp4       0      0  192.168.0.10.50000     203.0.113.10.443       ESTABLISHED'
echo 'tcp4       0      0  192.168.0.10.443       203.0.113.10.50000     TIME_WAIT'
while read -r a; do echo "tcp4       0      0  $a       *.*                    LISTEN"; done < "$FAKE/listen"
D
cat > "$ROOT/bin/ip" <<'D'
#!/bin/sh
ip="$(cat "$FAKE/ip")"
case "$1 $ip" in
"-4 "*.*) echo "203.0.113.1 via 192.168.0.1 dev eth0 src $ip uid 1000"; echo "    cache" ;;
"-6 "*:*) echo "2001:db8::1 from :: via fe80::1 dev eth0 proto ra src $ip metric 100 pref medium" ;;
*) echo "RTNETLINK answers: Network is unreachable" >&2; exit 2 ;;
esac
D
cat > "$ROOT/bin/route" <<'D'
#!/bin/sh
[ -s "$FAKE/ip" ] || { echo "route: writing to routing socket: not in table" >&2; exit 0; }
printf '   route to: default\ndestination: default\n    gateway: 192.168.0.1\n  interface: en7\n'
D
cat > "$ROOT/bin/ifconfig" <<'D'
#!/bin/sh
[ "$1" = en7 ] || exit 1
printf 'en7: flags=8863<UP> mtu 1500\n\tinet6 fe80::1%%en7 prefixlen 64 scopeid 0xb\n\tinet %s netmask 0xffffff00 broadcast 192.168.0.255\n' "$(cat "$FAKE/ip")"
D
printf '#!/bin/sh\n' > "$ROOT/bin/sleep" # 기다리지 않는다
chmod +x "$ROOT"/bin/*

# 사람의 터미널: 가짜 터미널에서 돌리고 글을 넣는다. 글이 끝나면 Ctrl-D를 보낸다.
cat > "$ROOT/tty.py" <<'P'
import os, pty, sys
said = sys.argv[1].encode().decode("unicode_escape").encode("latin-1") + b"\x04"
pid, fd = pty.fork()
if pid == 0:
    os.execvp(sys.argv[2], sys.argv[2:])
os.write(fd, said)
while True:
    try:
        got = os.read(fd, 4096)
    except OSError:
        break
    if not got:
        break
    os.write(1, got.replace(b"\r\n", b"\n"))
sys.exit(os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1]))
P

SETUP='{"ok":true,"state":"setup","left":298}'
OPEN='{"ok":true,"state":"open"}'
fresh() { # 아무것도 없는 서버 컴퓨터
	[ ! -e "$FAKE/calls" ] || cat "$FAKE/calls" >> "$ROOT/all-calls"
	rm -rf "$FAKE"; mkdir "$FAKE"
	rm -f "$REPO/deploy/.env" "$REPO/deploy/compose.local.yaml"
	: > "$FAKE/calls"; : > "$FAKE/logs"; : > "$FAKE/listen"
	echo 192.168.0.10 > "$FAKE/ip"; echo "$SETUP" > "$FAKE/next"
}
server() { # 주소 healthz [caddy]: 이미 돌고 있는 서버. Caddy가 없으면 8377번을 연다
	case "$1${3:-}" in http:*) echo > "$FAKE/open" ;; *caddy) ;; *) echo 127.0.0.1 > "$FAKE/open" ;; esac
	echo running > "$FAKE/server"; echo "$2" > "$FAKE/health"
	printf 'serve\n--listen\n0.0.0.0:8377\n--public-url\n%s\n' "$1" > "$FAKE/cmd"
	printf 'old\n  %s/setup?code=OLD00-AAAAA\nx\n  %s/setup?code=OLD01-AAAAA\n2026/12/31 GET /setup 200\n' "$1" "$1" > "$FAKE/logs"
	[ -z "${3:-}" ] || echo running > "$FAKE/caddy"
}
env_file() { printf '%s\n' "$@" > "$REPO/deploy/.env"; }
in_env() { env -i PATH="$ROOT/bin:$ROOT/tools" HOME="$ROOT" FAKE="$FAKE" LANG="${L-ko_KR.UTF-8}" FAKE_OS="${FAKE_OS:-Linux}" ${EXTRA:-} "$@"; }
run() { in_env "$UNDER" "$REPO/deploy/start.sh" "$@" > "$ROOT/out" 2>&1 < /dev/null; RC=$?; }
typed() { # 넣을 글, 인자...
	said=$1; shift
	in_env "$PY" -I "$ROOT/tty.py" "$said" "$UNDER" "$REPO/deploy/start.sh" "$@" > "$ROOT/out" 2>&1 < /dev/null; RC=$?
}
says() { grep -qF -- "$1" "$ROOT/out"; }
called() { grep -q -- "$1" "$FAKE/calls"; }
untouched() { ! called ' up ' && ! called ' restart '; }
up_with() { [ "$(grep -c ' up ' "$FAKE/calls")" -eq 1 ] && grep ' up ' "$FAKE/calls" | grep -qF "/deploy/$1 "; }
up_env() { [ "$(cat "$FAKE/env" 2>/dev/null)" = "$1" ]; }
env_is() { [ "$(cat "$REPO/deploy/.env" 2>/dev/null)" = "$1" ]; }
show() { [ -z "${KEEP_OUT:-}" ] || { echo "--- $1 (코드 $RC)"; cat "$ROOT/out"; }; }

# 1. Docker가 없거나 쓸 수 없다
fresh; mv "$ROOT/bin/docker" "$ROOT/docker.away"
run 192.168.0.10; show "docker 없음"
[ "$RC" -eq 1 ] && says "Docker가 없습니다" && [ ! -e "$REPO/deploy/.env" ]; check "docker가 없으면 까닭을 말하고 끝난다" $?
mv "$ROOT/docker.away" "$ROOT/bin/docker"
for b in nocompose:"docker compose" off:"Docker가 꺼져" denied:"권한"; do
	fresh; echo "${b%%:*}" > "$FAKE/broken"
	run 192.168.0.10; show "$b"
	[ "$RC" -eq 1 ] && says "${b#*:}" && untouched && [ ! -e "$REPO/deploy/.env" ]; check "Docker를 쓸 수 없으면 까닭을 말하고 끝난다: ${b%%:*}" $?
done

# 2. 사람의 터미널이 아니고 주소도 없다
fresh; run; show "터미널 아님"
[ "$RC" -eq 2 ] && untouched && [ ! -e "$REPO/deploy/.env" ]; check "터미널이 아니고 주소가 없으면 켜지 않는다" $?
says "start.sh' mem.example.com" && says "start.sh' 192.168.0.10"; check "할 일을 알린다" $?

# 3. 주소를 인자로 준다
fresh; run 192.168.0.10; show "IP로 켬"
[ "$RC" -eq 0 ] && up_with compose.ip.yaml && env_is "ORBIT_IP=192.168.0.10"; check "IP면 compose.ip.yaml로 켜고 주소를 적어 둔다" $?
says "  http://192.168.0.10:8377/setup?code=NEW01-AAAAA" && says "5분 안에 이 링크를 열어 관리자 계정을 만드세요."; check "첫 설정 링크를 보인다" $?
says "암호화되지 않"; check "http는 암호화되지 않는다고 알린다" $?
! says "적으세요"; check "주소를 주면 묻지 않는다" $?
! called remove-orphans; check "치울 Caddy가 없으면 --remove-orphans를 쓰지 않는다" $?
fresh; run mem.example.com; show "도메인으로 켬"
[ "$RC" -eq 0 ] && up_with compose.yaml && env_is "ORBIT_DOMAIN=mem.example.com"; check "도메인이면 Caddy 구성으로 켠다" $?
says "  https://mem.example.com/setup?code=NEW01-AAAAA" && ! says "암호화되지 않"; check "링크가 https 도메인이다" $?
fresh; run a b; [ "$RC" -eq 2 ] && untouched; check "인자가 둘이면 쓰는 법을 보이고 끝난다" $?
fresh; run --help; show "도움말"; [ "$RC" -eq 0 ] && says "start.sh" && untouched; check "--help" $?

# 4. 주소의 꼴
while read -r given want; do
	fresh; run "$given"
	[ "$RC" -eq 0 ] && env_is "$(printf '%s' "$want" | tr , '\n')"; check "받는 주소: $given" $?
done <<'T'
https://mem.example.com/ ORBIT_DOMAIN=mem.example.com
MEM.Example.com ORBIT_DOMAIN=mem.example.com
http://192.168.0.10:8377/ ORBIT_IP=192.168.0.10
192.168.0.10:8377 ORBIT_IP=192.168.0.10
2001:db8::10 ORBIT_IP=[2001:db8::10]
http://[2001:db8::10]:8377 ORBIT_IP=[2001:db8::10]
localhost ORBIT_IP=localhost,ORBIT_BIND=127.0.0.1
127.0.0.1 ORBIT_IP=localhost,ORBIT_BIND=127.0.0.1
T
for given in http://mem.example.com https://192.168.0.10 mem.example.com:8443 192.168.0.10:80 192.168.0 192.168.0.256 192.168.0.010 \
	0.0.0.0 mem mem.example.com/path 'mem.example.com;id' 'mem example.com' '$(id).example.com' -mem.example.com mem..example.com ftp://mem.example.com '[2001:db8::10' '::' 2001:db8:0:0:0:0:0:10 2001:0db8::10 fe80::1 2001:db8::1::2 ''; do
	fresh; run "$given"
	[ "$RC" -eq 2 ] && untouched && [ ! -e "$REPO/deploy/.env" ]; check "받지 않는 주소: '$given'" $?
done

# 5. 80번과 443번 포트
for os in Linux:0.0.0.0:80 Linux:[::]:443 Linux:*:80 Darwin:*.80 Darwin:127.0.0.1.443; do
	fresh; echo "${os#*:}" > "$FAKE/listen"
	FAKE_OS=${os%%:*}; run mem.example.com
	[ "$RC" -eq 0 ] && up_with compose.behind-proxy.yaml && says "http://127.0.0.1:8377" && says "https://mem.example.com/setup?code="
	check "포트가 쓰이고 있으면 Caddy 없이 켜고 넘길 주소를 보인다: $os" $?
done
show "웹 서버 뒤"
for os in Linux:0.0.0.0:8080 Linux:0.0.0.0:1443 Darwin:*.8080 Darwin:*.1443; do
	fresh; echo "${os#*:}" > "$FAKE/listen"
	FAKE_OS=${os%%:*}; run mem.example.com
	up_with compose.yaml; check "다른 포트는 치지 않는다: $os" $?
done
FAKE_OS=Linux
fresh; echo 443 > "$FAKE/ports"; run mem.example.com
up_with compose.behind-proxy.yaml; check "다른 컨테이너가 연 포트도 본다" $?
fresh; mv "$ROOT/bin/ss" "$ROOT/ss.away"; echo '*.80' > "$FAKE/listen"; run mem.example.com
up_with compose.behind-proxy.yaml; check "ss가 없으면 netstat으로 본다" $?
mv "$ROOT/ss.away" "$ROOT/bin/ss"
fresh; server https://mem.example.com "$OPEN" caddy; env_file ORBIT_DOMAIN=mem.example.com
printf '0.0.0.0:80\n0.0.0.0:443\n' > "$FAKE/listen"; printf '80 443' > "$FAKE/ports"; echo "$OPEN" > "$FAKE/next"
run new.example.com
up_with compose.yaml; check "우리 Caddy가 쓰는 포트는 치지 않는다" $?
fresh; server https://mem.example.com "$SETUP"; echo exited > "$FAKE/caddy"; env_file ORBIT_DOMAIN=mem.example.com
echo 0.0.0.0:80 > "$FAKE/listen"; run
up_with compose.behind-proxy.yaml && called remove-orphans; check "포트를 빼앗겨 멈춘 Caddy는 치우고 웹 서버 뒤로 켠다" $?
fresh; server https://mem.example.com "$SETUP"; echo exited > "$FAKE/caddy"; env_file ORBIT_DOMAIN=mem.example.com; : > "$FAKE/same"
run
[ "$RC" -eq 0 ] && up_with compose.yaml && says "code=OLD01-AAAAA"; check "Caddy만 다시 켰으면 도는 서버의 링크를 그대로 보인다" $?

for os in Linux:0.0.0.0:8377 Darwin:*.8377; do
	fresh; echo "${os#*:}" > "$FAKE/listen"; env_file ORBIT_DOMAIN=mem.example.com; server https://mem.example.com "$OPEN" caddy
	FAKE_OS=${os%%:*}; run 192.168.0.10
	[ "$RC" -eq 1 ] && untouched && says 8377 && env_is ORBIT_DOMAIN=mem.example.com; check "8377번이 쓰이고 있으면 아무것도 바꾸지 않고 알린다: $os" $?
done
FAKE_OS=Linux; show "8377번이 쓰임"
fresh; echo 8377 > "$FAKE/ports"; run 192.168.0.10
[ "$RC" -eq 1 ] && untouched && [ ! -e "$REPO/deploy/.env" ]; check "다른 컨테이너가 8377번을 쓰는 것도 본다" $?
fresh; printf '0.0.0.0:80\n127.0.0.1:8377\n' > "$FAKE/listen"; run mem.example.com
[ "$RC" -eq 1 ] && untouched && [ ! -e "$REPO/deploy/.env" ]; check "웹 서버 뒤로 켤 때도 8377번을 본다" $?
fresh; env_file ORBIT_IP=192.168.0.10; server http://192.168.0.10:8377 "$OPEN"; echo 0.0.0.0:8377 > "$FAKE/listen"; echo "$OPEN" > "$FAKE/next"; run 192.168.0.20
[ "$RC" -eq 0 ] && up_with compose.ip.yaml; check "우리 서버가 쓰는 8377번은 치지 않는다" $?

# 6. 묻기
fresh; typed '\n'; show "Enter"
says "도메인이나 IP를 적으세요. 없으면 Enter(192.168.0.10):" && says "서버를 켭니다."; check "찾은 IP를 보이며 묻는다" $?
[ "$RC" -eq 0 ] && env_is "ORBIT_IP=192.168.0.10" && says "  http://192.168.0.10:8377/setup?code=NEW01-AAAAA"; check "Enter면 찾은 IP로 켠다" $?
fresh; FAKE_OS=Darwin; typed '\n'; FAKE_OS=Linux
[ "$RC" -eq 0 ] && env_is "ORBIT_IP=192.168.0.10"; check "macOS에서도 IP를 찾는다" $?
fresh; echo 2001:db8::10 > "$FAKE/ip"; typed '\n'
[ "$RC" -eq 0 ] && env_is "ORBIT_IP=[2001:db8::10]"; check "IPv6만 있으면 IPv6로 켠다" $?
for os in Linux Darwin; do
	fresh; : > "$FAKE/ip"; FAKE_OS=$os; typed '\n'; FAKE_OS=Linux
	[ "$RC" -eq 0 ] && says "Enter(localhost)" && [ "$(cat "$FAKE/env")" = "DOMAIN= IP=localhost BIND=127.0.0.1" ]; check "IP를 못 찾으면 localhost로, 이 컴퓨터에만 연다: $os" $?
done
show "IP를 못 찾음"
says "다른 컴퓨터에서 열려면" && says "start.sh' <IP>"; check "localhost로 켰으면 다른 컴퓨터에서 여는 법을 알린다" $?
fresh; echo 169.254.3.4 > "$FAKE/ip"; typed '\n'
says "Enter(localhost)"; check "쓸 수 없는 IP(169.254)는 권하지 않는다" $?
fresh; typed 'mem.example.com\n'
[ "$RC" -eq 0 ] && up_with compose.yaml && says "  https://mem.example.com/setup?code="; check "도메인을 적으면 도메인으로 켠다" $?
fresh; typed 'mem example\n192.168.0.20\n'; show "틀린 답"
[ "$RC" -eq 0 ] && env_is "ORBIT_IP=192.168.0.20"; check "틀린 답이면 까닭을 말하고 다시 묻는다" $?
fresh; typed ''
[ "$RC" -ne 0 ] && untouched && [ ! -e "$REPO/deploy/.env" ]; check "답 없이 닫으면 켜지 않는다" $?

# 7. 다시 돌리기
fresh; env_file ORBIT_IP=192.168.0.10; server http://192.168.0.10:8377 '{"ok":true,"state":"setup","left":203}'
run; show "첫 설정 중"
[ "$RC" -eq 0 ] && untouched && says "3분 23초" && says "code=OLD01-AAAAA" && ! says "OLD00"; check "첫 설정 중이면 지금 링크와 남은 시간을 보인다" $?
fresh; env_file ORBIT_IP=192.168.0.10; server http://192.168.0.10:8377 '{"ok":true,"state":"setup","left":41}'; typed '\n'
says "41초" && ! says "0분" && ! says "적으세요"; check "적어 둔 주소가 있으면 묻지 않는다" $?
fresh; env_file ORBIT_IP=192.168.0.10; server http://192.168.0.10:8377 '{"ok":true,"state":"closed"}'; echo 2 > "$FAKE/lag"
run; show "닫힘"
[ "$RC" -eq 0 ] && called ' restart ' && ! called ' up ' && says "code=NEW01-AAAAA" && ! says OLD; check "닫혔으면 다시 켜고, 기록이 늦어도 새 링크만 보인다" $?
fresh; env_file ORBIT_IP=192.168.0.10; server http://192.168.0.10:8377 '{"ok":true,"state":"closed"}'; echo 999 > "$FAKE/lag"
run; show "링크 없음"
[ "$RC" -eq 1 ] && ! says OLD && says "logs"; check "새 링크를 못 찾으면 옛 링크 대신 기록 보는 법을 보인다" $?
fresh; echo caddy > "$FAKE/broken"; run mem.example.com
[ "$RC" -eq 1 ] && says "port is already allocated" && ! says "setup?code"; check "Caddy가 포트를 잡지 못하면 그 까닭과 함께 끝난다" $?
rm "$FAKE/broken"; : > "$FAKE/same"; echo '{"ok":true,"state":"closed"}' > "$FAKE/health"; : > "$FAKE/calls"
run; show "Caddy가 실패하고 5분 뒤"
[ "$RC" -eq 0 ] && up_with compose.yaml && called ' restart ' && says "code=NEW02-AAAAA" && ! says NEW01; check "Caddy만 실패한 서버가 닫힌 뒤 다시 돌리면 다시 켜서 새 링크를 보인다" $?
fresh; env_file ORBIT_IP=192.168.0.10; server http://192.168.0.10:8377 '{"ok":true,"state":"closed"}'; echo '{"ok":true,"state":"closed"}' > "$FAKE/next"
run; show "다시 켜도 닫힘"
[ "$RC" -eq 1 ] && [ "$(grep -c ' restart ' "$FAKE/calls")" -eq 1 ] && says "닫혀 있습니다" && says "logs"; check "다시 켜도 닫혀 있으면 한 번만 켜고 기록 보는 법을 보인다" $?
fresh; env_file ORBIT_DOMAIN=mem.example.com; server https://mem.example.com "$OPEN" caddy
run; show "끝남"
[ "$RC" -eq 0 ] && untouched && says "  https://mem.example.com" && ! says "setup?code"; check "설정이 끝났으면 주소를 보인다" $?
fresh; env_file ORBIT_DOMAIN=mem.example.com; server https://mem.example.com '{"ok":true,"state":"halted"}' caddy
run; show "멈춤"
[ "$RC" -eq 1 ] && untouched && says "기억이나 사본" && says "orbit-mem_data" && ! says "setup?code"; check "멈췄으면 까닭과 할 일을 보인다" $?
fresh; env_file ORBIT_DOMAIN=mem.example.com; server https://mem.example.com '{"ok":true,"state":"unknown"}' caddy
run; show "읽지 못함"
[ "$RC" -eq 1 ] && untouched && says "docker compose -p orbit-mem logs"; check "상태를 읽지 못했으면 기록 보는 법을 보인다" $?
says "계정 파일을 읽지 못했습니다"; check "계정을 읽지 못한 것은 그렇게 말한다" $?
fresh; env_file ORBIT_DOMAIN=mem.example.com; server https://mem.example.com '{"ok":true,"state":"paused"}' caddy
run; show "모르는 상태"
[ "$RC" -eq 1 ] && untouched && says paused && says "logs" && ! says "계정 파일"; check "모르는 상태는 그 이름과 기록 보는 법을 보인다" $?
fresh; env_file ORBIT_DOMAIN=mem.example.com; server https://mem.example.com '{"ok":true}' caddy
run; show "옛 버전"
[ "$RC" -eq 0 ] && untouched && says "https://mem.example.com" && says "옛 버전"; check "첫 설정이 없던 버전의 서버는 건드리지 않는다" $?
fresh; env_file ORBIT_DOMAIN=mem.example.com; server https://mem.example.com '{"ok":true}'; echo exited > "$FAKE/caddy"
run; show "옛 버전, Caddy 멈춤"
[ "$RC" -eq 1 ] && untouched && says "옛 버전" && says "새 버전으로 올리기"; check "옛 버전이면 Caddy가 멈췄어도 말없이 올리지 않는다" $?
fresh; env_file ORBIT_DOMAIN=mem.example.com; server https://mem.example.com '{"ok":true}' caddy
run 192.168.0.10
[ "$RC" -eq 1 ] && untouched && says "새 버전으로 올리기" && env_is ORBIT_DOMAIN=mem.example.com; check "옛 버전이면 주소를 바꾸지 않고, 적어 둔 것도 그대로 둔다" $?

# 8. 주소 바꾸기와 적어 두기
fresh; env_file '# 시간대' TZ=Asia/Seoul ORBIT_IP=localhost ORBIT_BIND=127.0.0.1; server http://localhost:8377 "$OPEN"; echo "$OPEN" > "$FAKE/next"
run mem.example.com; show "주소 바꾸기"
[ "$RC" -eq 0 ] && up_with compose.yaml && env_is "# 시간대
TZ=Asia/Seoul
ORBIT_DOMAIN=mem.example.com"; check "주소를 다시 주면 바꾸고, 다른 값은 그대로 둔다" $?
says "orbit-mem login https://mem.example.com"; check "주소가 바뀌면 연결한 컴퓨터가 할 일을 알린다" $?
fresh; env_file ORBIT_DOMAIN=mem.example.com; server https://mem.example.com "$OPEN" caddy; echo "$OPEN" > "$FAKE/next"
run 192.168.0.10
up_with compose.ip.yaml && called remove-orphans && env_is "ORBIT_IP=192.168.0.10"; check "도메인에서 IP로 바꾸면 쓰지 않는 Caddy를 치운다" $?
says "암호화되지 않"; check "쓰던 서버를 IP로 바꿔도 암호화되지 않는다고 알린다" $?
fresh; EXTRA="ORBIT_DOMAIN=stale.example.com ORBIT_BIND=127.0.0.1"; run 192.168.0.10; EXTRA=
[ "$(cat "$FAKE/env")" = "DOMAIN= IP=192.168.0.10 BIND=" ]; check "셸에 남은 값이 고른 주소를 덮지 않는다" $?
fresh; env_file ORBIT_DOMAIN=new.example.com; server https://mem.example.com "$OPEN" caddy; echo "$OPEN" > "$FAKE/next"; run
up_with compose.yaml && says "  https://new.example.com"; check "deploy/.env를 손으로 고친 뒤 돌리면 그 주소로 켠다" $?
fresh; env_file BASE=example.com 'ORBIT_DOMAIN=mem.${BASE}'; server https://mem.example.com "$OPEN" caddy; run; show "변수 참조, 도는 서버"
[ "$RC" -eq 0 ] && untouched && says "  https://mem.example.com" && says 'ORBIT_DOMAIN=mem.${BASE}'; check "적힌 주소에 변수 참조가 있으면 도는 서버의 주소로 상태를 보인다" $?
fresh; env_file BASE=example.com 'ORBIT_DOMAIN="mem.${BASE}"'; server https://mem.example.com "$OPEN"; echo exited > "$FAKE/caddy"; run; show "변수 참조, Caddy 멈춤"
[ "$RC" -eq 1 ] && untouched && says 'ORBIT_DOMAIN=mem.${BASE}'; check "적힌 주소에 변수 참조가 있으면 다시 만들지 않고 까닭을 말한다" $?
fresh; env_file 'ORBIT_IP=${LAN}'; run
[ "$RC" -eq 1 ] && untouched && says 'ORBIT_IP=${LAN}' && env_is 'ORBIT_IP=${LAN}'; check "서버가 없어도 읽지 못한 주소로 켜지 않는다" $?
fresh; env_file 'ORBIT_DOMAIN=mem.${BASE}'; server https://mem.example.com "$OPEN" caddy; echo "$OPEN" > "$FAKE/next"; run new.example.com
[ "$RC" -eq 0 ] && up_with compose.yaml && env_is ORBIT_DOMAIN=new.example.com; check "읽지 못한 주소도 새 주소를 주면 바꾼다" $?
fresh; env_file ORBIT_IP=192.168.0.10 'ORBIT_BIND=${LAN}'; run
[ "$RC" -eq 1 ] && untouched && says 'ORBIT_BIND=${LAN}'; check "여는 IP에 변수 참조가 있어도 켜지 않는다" $?

fresh; env_file ORBIT_IP=localhost; run; show "손으로 적은 localhost"
[ "$RC" -eq 0 ] && up_env "DOMAIN= IP=localhost BIND=127.0.0.1" && env_is ORBIT_IP=localhost; check "손으로 localhost만 적었어도 이 컴퓨터에만 연다" $?
fresh; env_file ORBIT_IP=127.0.0.1; run
up_env "DOMAIN= IP=127.0.0.1 BIND=127.0.0.1" && says "이 컴퓨터에서만"; check "손으로 적은 127.0.0.1도 이 컴퓨터에만 연다" $?
fresh; server http://localhost:8377 "$OPEN"; echo exited > "$FAKE/server"; echo "$OPEN" > "$FAKE/next"; run
up_env "DOMAIN= IP=localhost BIND=127.0.0.1"; check "적어 둔 것 없이 멈춘 localhost 서버도 이 컴퓨터에만 연다" $?
fresh; server http://192.168.0.10:8377 "$OPEN"; echo exited > "$FAKE/server"; echo 127.0.0.1 > "$FAKE/open"; echo "$OPEN" > "$FAKE/next"; run
up_env "DOMAIN= IP=192.168.0.10 BIND=127.0.0.1"; check "적어 둔 것이 없으면 멈춘 서버가 열던 IP에만 연다" $?
fresh; server https://mem.example.com "$OPEN"; run mem.example.com
[ "$RC" -eq 0 ] && untouched && env_is ORBIT_DOMAIN=mem.example.com; check "웹 서버 뒤의 서버가 연 127.0.0.1은 적어 두지 않는다" $?
fresh; env_file ORBIT_IP=192.168.0.10 'export ORBIT_BIND=127.0.0.1'; run
up_env "DOMAIN= IP=192.168.0.10 BIND=127.0.0.1"; check "export를 붙여 적은 값도 읽는다" $?
fresh; env_file 'ORBIT_BIND=192.168.0.10 # 안쪽 망' ORBIT_IP=192.168.0.10; server http://192.168.0.10:8377 "$OPEN"; echo "$OPEN" > "$FAKE/next"; run 192.168.0.20; show "사람이 적은 ORBIT_BIND"
up_env "DOMAIN= IP=192.168.0.20 BIND=192.168.0.10" && env_is "ORBIT_BIND=192.168.0.10 # 안쪽 망
ORBIT_IP=192.168.0.20"; check "주소를 바꿔도 사람이 적은 ORBIT_BIND는 남긴다" $?
says "ORBIT_BIND(192.168.0.10)"; check "남긴 ORBIT_BIND를 알린다" $?
run mem.example.com
grep -q '^ORBIT_BIND=192.168.0.10 # 안쪽 망$' "$REPO/deploy/.env"; check "도메인으로 바꿔도 사람이 적은 ORBIT_BIND는 남긴다" $?
fresh; env_file ORBIT_IP=localhost ORBIT_BIND=127.0.0.1; server http://localhost:8377 "$OPEN"; echo "$OPEN" > "$FAKE/next"; run 192.168.0.10
up_env "DOMAIN= IP=192.168.0.10 BIND=" && env_is ORBIT_IP=192.168.0.10; check "localhost에서 IP로 바꾸면 127.0.0.1을 지운다" $?
fresh; env_file ORBIT_IP=192.168.0.10 ORBIT_BIND=192.168.0.10; server http://192.168.0.10:8377 "$OPEN"; echo "$OPEN" > "$FAKE/next"; run localhost; show "localhost로"
up_env "DOMAIN= IP=localhost BIND=127.0.0.1" && env_is "ORBIT_IP=localhost
ORBIT_BIND=127.0.0.1" && says "192.168.0.10에서 127.0.0.1로"; check "localhost로 바꾸면 이 컴퓨터에만 열고, 바꾼 ORBIT_BIND를 알린다" $?
fresh; chmod 500 "$REPO/deploy"; run 192.168.0.10; chmod 700 "$REPO/deploy"
[ "$(id -u)" -eq 0 ] || { [ "$RC" -eq 1 ] && untouched; }; check "주소를 적어 둘 수 없으면 켜지 않는다" $?

# 9. 이미 쓰던 설치
fresh; env_file 'ORBIT_DOMAIN="mem.example.com"   # 우리 서버' TZ=Asia/Seoul; echo exited > "$FAKE/server"
printf 'serve\n--public-url\nhttps://mem.example.com\n' > "$FAKE/cmd"; echo "$OPEN" > "$FAKE/next"
run
[ "$RC" -eq 0 ] && up_with compose.behind-proxy.yaml && says "  https://mem.example.com"; check "웹 서버 뒤에서 쓰던 서버는 포트가 비어 있어도 그대로 켠다" $?
grep -q '우리 서버' "$REPO/deploy/.env"; check "손으로 적은 deploy/.env를 고치지 않는다" $?
fresh; server https://mem.example.com "$OPEN" caddy; run
[ "$RC" -eq 0 ] && untouched && says "  https://mem.example.com"; check "적어 둔 주소가 없으면 도는 서버의 주소를 쓴다" $?
fresh; echo 'services: {}' > "$REPO/deploy/compose.local.yaml"; run 192.168.0.10
grep ' up ' "$FAKE/calls" | grep -qF "/deploy/compose.local.yaml "; check "compose.local.yaml이 있으면 함께 쓴다" $?
fresh; echo 'x: ${ORBIT_DOMAIN}' > "$REPO/deploy/compose.local.yaml"; run 192.168.0.10; show "도메인용 compose.local.yaml"
[ "$RC" -eq 1 ] && untouched && says "compose.local.yaml" && [ ! -e "$REPO/deploy/.env" ]; check "도메인용 compose.local.yaml이면 IP로 켜지 않고 까닭을 말한다" $?
fresh; printf 'services: {}\n  # command: https://${ORBIT_DOMAIN}\n' > "$REPO/deploy/compose.local.yaml"; run 192.168.0.10
[ "$RC" -eq 0 ] && up_with compose.ip.yaml; check "compose.local.yaml의 주석에만 있는 ORBIT_DOMAIN은 치지 않는다" $?

# 10. 실패
fresh; echo up > "$FAKE/broken"; run 192.168.0.10; show "켜지 못함"
[ "$RC" -eq 1 ] && says "address already in use" && says "켜지 못했습니다" && says "docker compose -p orbit-mem logs" && ! says "setup?code"; check "docker compose가 실패하면 그 까닭과 함께 끝난다" $?
rm "$FAKE/broken"; run
[ "$RC" -eq 0 ] && says "http://192.168.0.10:8377/setup?code=NEW01-AAAAA"; check "켜지 못한 뒤 까닭을 고치고 다시 돌리면 켜진다" $?
fresh; echo mute > "$FAKE/broken"; run 192.168.0.10; show "답 없음"
[ "$RC" -eq 1 ] && says "listen tcp: boom" && says "docker compose -p orbit-mem logs"; check "켰는데 답이 없으면 마지막 기록을 보이고 끝난다" $?

# 11. 언어
for l in en_US.UTF-8 C ''; do
	fresh; L=$l; run 192.168.0.10
	[ "$RC" -eq 0 ] && says "Open this link within 5 minutes" && ! LC_ALL=C grep -q "$(printf '[\353\354\355]')" "$ROOT/out"; check "LANG이 '$l'이면 영어로 말한다" $?
done
fresh; typed '\n'; show "영어"; says "Enter a domain or an IP address"; check "영어로 묻는다" $?
for t in 60:"1 minute" 1:"1 second" 120:"2 minutes" 41:"41 seconds"; do
	fresh; env_file ORBIT_IP=192.168.0.10; server http://192.168.0.10:8377 "{\"ok\":true,\"state\":\"setup\",\"left\":${t%%:*}}"; run
	says "within ${t#*:} and"; check "영어의 단수와 복수: ${t#*:}" $?
done
show "영어로 다시 돌림"
says "on the way"; check "영어의 평문 경고도 중간 경로를 말한다" $?
L=ko_KR.UTF-8

# 13. 포트를 여는 곳이 보이는 주소와 다르면 알린다
narrow() { says "8377번 포트는 $1에만 열려 있습니다"; }
silent() { ! says "에만 열려 있습니다"; }
for state in "$SETUP" "$OPEN" '{"ok":true}'; do
	fresh; env_file ORBIT_IP=192.168.0.10 ORBIT_BIND=127.0.0.1; server http://192.168.0.10:8377 "$state"; echo 127.0.0.1 > "$FAKE/open"
	run; show "좁게 연 서버"
	[ "$RC" -eq 0 ] && narrow 127.0.0.1 && says "열리지 않으면" && says "ORBIT_BIND" && says "compose.ip.yaml' up -d"; check "포트를 연 곳이 주소와 다르면 어디서 고치는지 알린다: $state" $?
done
while read -r address open want; do
	[ "$open" != - ] || open=
	fresh; env_file "ORBIT_IP=$address"; server "http://$address:8377" "$OPEN"; echo "$open" > "$FAKE/open"
	run; show "주소 $address, 여는 곳 $open"
	if [ "$want" = - ]; then [ "$RC" -eq 0 ] && silent; else [ "$RC" -eq 0 ] && narrow "$want"; fi
	check "주소 ${address}에 여는 곳 '$open'" $?
done <<'T'
192.168.0.10 192.168.0.99 192.168.0.99
192.168.0.10 2001:db8::10 [2001:db8::10]
192.168.0.10 192.168.0.10 -
192.168.0.10 - -
192.168.0.10 0.0.0.0 -
192.168.0.10 :: -
[2001:db8::10] 2001:db8::10 -
[2001:DB8::10] 2001:db8::10 -
localhost 127.0.0.1 -
localhost ::1 -
localhost 192.168.0.10 192.168.0.10
127.0.0.1 127.0.0.1 -
[::1] ::1 -
[::1] 127.0.0.1 127.0.0.1
T
fresh; env_file ORBIT_IP=192.168.0.10 ORBIT_BIND=192.168.0.10; server http://192.168.0.10:8377 "$OPEN"; echo 192.168.0.10 > "$FAKE/open"; run 192.168.0.20
[ "$RC" -eq 0 ] && narrow 192.168.0.10; check "주소를 바꿔 다시 켠 뒤에도 알린다" $?
fresh; env_file ORBIT_DOMAIN=mem.example.com; server https://mem.example.com "$OPEN"; run
[ "$RC" -eq 0 ] && silent; check "도메인이면 웹 서버가 닿는 127.0.0.1은 알리지 않는다" $?

# 14. 넓게 열리게 되면 알린다
BOM="$(printf '\357\273\277')"
fresh; env_file "${BOM}ORBIT_BIND=127.0.0.1" ORBIT_IP=192.168.0.10; run; show "BOM"
[ "$RC" -eq 0 ] && up_env "DOMAIN= IP=192.168.0.10 BIND=127.0.0.1"; check "BOM으로 시작하는 deploy/.env의 첫 줄도 읽는다" $?
fresh; env_file "${BOM}ORBIT_IP=192.168.0.10" TZ=Asia/Seoul; run 192.168.0.20
[ "$RC" -eq 0 ] && env_is "TZ=Asia/Seoul
ORBIT_IP=192.168.0.20"; check "BOM이 붙은 첫 줄의 주소를 바꾸면 그 줄이 남지 않는다" $?
fresh; env_file ORBIT_IP=localhost ORBIT_BIND=127.0.0.1; server http://localhost:8377 "$OPEN"; echo 127.0.0.1 > "$FAKE/open"; echo "$OPEN" > "$FAKE/next"; run 192.168.0.10; show "줄을 지움"
says "ORBIT_BIND=127.0.0.1 줄을 지웠습니다" && says "모든 망에서 열립니다"; check "ORBIT_BIND 줄을 지우면 알린다" $?
fresh; server http://192.168.0.10:8377 "$OPEN"; echo 127.0.0.1 > "$FAKE/open"; echo "$OPEN" > "$FAKE/next"; run 192.168.0.20; show "셸 변수로만 좁게"
[ "$RC" -eq 0 ] && up_env "DOMAIN= IP=192.168.0.20 BIND=" && says "127.0.0.1에만 열던" && says "모든 망에서 열립니다" && says "ORBIT_BIND=127.0.0.1" && ! says "줄을 지웠습니다"
check "좁게 열던 서버가 넓게 열리게 되면 알린다" $?
fresh; server http://192.168.0.10:8377 "$OPEN"; echo "$OPEN" > "$FAKE/next"; run 192.168.0.20
[ "$RC" -eq 0 ] && ! says "모든 망에서 열립니다" && ! says "줄을 지웠습니다"; check "전부터 모든 망에 열던 서버는 알리지 않는다" $?

# 15. IP로 켜던 compose.local.yaml
fresh; echo 'x: ${ORBIT_IP}' > "$REPO/deploy/compose.local.yaml"; env_file ORBIT_IP=192.168.0.10; server http://192.168.0.10:8377 "$OPEN"
run mem.example.com; show "IP용 compose.local.yaml"
[ "$RC" -eq 1 ] && untouched && says "compose.local.yaml" && says "ORBIT_IP" && env_is ORBIT_IP=192.168.0.10; check "IP용 compose.local.yaml이면 도메인으로 바꾸지 않고 까닭을 말한다" $?
fresh; printf 'services: {}\n  # http://${ORBIT_IP}\n' > "$REPO/deploy/compose.local.yaml"; run mem.example.com
[ "$RC" -eq 0 ] && up_with compose.yaml; check "compose.local.yaml의 주석에만 있는 ORBIT_IP는 치지 않는다" $?

# 16. 서버가 연 IP를 읽는다
fresh; server http://192.168.0.10:8377 "$OPEN"; echo exited > "$FAKE/server"; echo :: > "$FAKE/open"; echo "$OPEN" > "$FAKE/next"; run
[ "$RC" -eq 0 ] && up_env "DOMAIN= IP=192.168.0.10 BIND=" && env_is ORBIT_IP=192.168.0.10; check "::에 열던 서버는 모든 망에 연다" $?
fresh; server 'http://[2001:db8::10]:8377' "$OPEN"; echo exited > "$FAKE/server"; echo 2001:db8::10 > "$FAKE/open"; echo "$OPEN" > "$FAKE/next"; run
[ "$RC" -eq 0 ] && up_env "DOMAIN= IP=[2001:db8::10] BIND=[2001:db8::10]"; check "IPv6에만 열던 서버는 대괄호를 붙여 그 IP에만 연다" $?

# 17. 데이터를 지우거나 무엇을 설치하는 명령을 부르지 않는다
fresh
! grep -Eq '(^| )(down|rm|rmi|volume|prune|kill|run|pull)( |$)| -v( |$)|--volumes' "$ROOT/all-calls"; check "docker로 지우는 명령을 부르지 않는다" $?

echo "통과 $PASS, 실패 $FAIL"
[ "$FAIL" -eq 0 ]

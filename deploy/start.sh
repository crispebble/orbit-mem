#!/bin/sh
# orbit-mem 서버를 Docker로 켜고, 첫 설정 링크나 지금의 주소를 보인다. 다시 돌려도 된다. 쓰는 법: docs/server.md
#   sh deploy/start.sh                    도메인이나 IP를 묻는다. 앞서 고른 것이 있으면 묻지 않는다
#   sh deploy/start.sh mem.example.com    묻지 않는다. 앞서 고른 것이 있으면 이 주소로 바꾼다
#
# 지키는 것:
#   - 사람이 적은 설정을 말없이 바꾸거나, 포트를 적힌 것보다 넓게 열지 않는다. 할 수 없으면 까닭을 말하고 아무것도 바꾸지 않는다.
#   - 고른 주소는 deploy/.env의 ORBIT_DOMAIN이나 ORBIT_IP 하나로만 적는다. docker compose를 직접 써도 같은 값이 쓰인다.
#   - IP 주소의 링크나 주소를 보일 때, 포트를 연 곳이 그 주소와 달라 닿지 않을 수 있으면 알린다. 좁게 열던 포트가 넓게 열리게 되는
#     때도 알린다.
#   - 링크는 지금 도는 서버의 것만 보인다. 앞서 켠 때의 링크가 기록에 남아 있어도 보이지 않는다.
#   - 서버의 상태와 기록은 컨테이너 안에서, 프로젝트 이름으로만 묻는다. 밖에서 연 포트로 물으면 서버가 거절할 수 있다.
#   - 아무것도 설치하지 않고, 데이터 볼륨을 지우는 명령을 쓰지 않는다.
set -eu

case "${LANG:-}" in ko*) KO=1 ;; *) KO= ;; esac
LC_ALL=C # 글자의 범위([a-z])가 언어마다 다르다
export LC_ALL
unset COMPOSE_FILE # 있으면 프로젝트 이름으로 묻는 exec도 그 파일을 읽는다(logs와 restart는 -p가 있으면 읽지 않는다)

DEPLOY="$(cd "$(dirname "$0")" && pwd)"
ENV_FILE="$DEPLOY/.env"
case "$0" in *[!A-Za-z0-9_./-]*) SELF="sh '$0'" ;; *) SELF="sh $0" ;; esac
PROJECT=orbit-mem # 구성 파일들의 name
SERVICE=orbit-mem-server
LOGS="docker compose -p $PROJECT logs --tail 50 $SERVICE"

say() { # 한국어 영어
	if [ -n "$KO" ]; then printf '%s\n' "$1"; else printf '%s\n' "$2"; fi
}
die() { say "$@" >&2; exit 1; }

usage() {
	say "쓰는 법: $SELF [도메인이나 IP]" "Usage: $SELF [domain or IP address]"
	say "  $SELF mem.example.com    https 도메인으로 켠다" "  $SELF mem.example.com    start at an https domain"
	say "  $SELF 192.168.0.10       도메인 없이 http로 켠다" "  $SELF 192.168.0.10       start without a domain, over http"
	say "주소를 주지 않으면 앞서 고른 주소를 쓰고, 없으면 묻는다." "Without an address it uses the one chosen before, or asks."
}

# --- 주소 ---

# parse는 사람이 적은 주소를 KEY(ORBIT_DOMAIN이나 ORBIT_IP)와 VALUE로 읽는다. 받지 않는 것이면 까닭을 말하고 1을 준다.
parse() {
	a=$(printf '%s' "$1" | tr 'A-Z' 'a-z')
	KEY= VALUE= scheme=
	case "$a" in
	'' | *[!]a-z0-9.:/[-]*) bad_address "$1"; return 1 ;;
	http://*) scheme=http a=${a#http://} ;;
	https://*) scheme=https a=${a#https://} ;;
	esac
	a=${a%/}
	ip=
	case "$a" in
	\[*\]:8377) ip=${a%:8377}; ip=${ip#?}; ip=${ip%?} ;;
	\[*\]) ip=${a#?}; ip=${ip%?} ;;
	*:*:*) ip=$a ;;
	localhost | localhost:8377) ip=localhost ;;
	*) if is_ipv4 "${a%:8377}"; then ip=${a%:8377}; fi ;;
	esac
	if [ -n "$ip" ]; then
		if [ "$scheme" = https ]; then
			say "IP는 http로만 켭니다. https로 쓰려면 도메인을 적으세요." "An IP address works over http only. For https, give a domain." >&2
			return 1
		fi
		KEY=ORBIT_IP
		case "$ip" in
		localhost | 127.* | ::1) VALUE=localhost ;;
		*:*) if is_ipv6 "$ip"; then VALUE="[$ip]"; fi ;;
		*) VALUE=$ip ;;
		esac
	elif printf '%s\n' "$a" | grep -Eq '^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]([a-z0-9-]*[a-z0-9])?$'; then
		if [ "$scheme" = http ]; then
			say "도메인은 https로만 켭니다. http:// 없이 이름만 적으세요: $a" "A domain works over https only. Give the name without http://: $a" >&2
			return 1
		fi
		KEY=ORBIT_DOMAIN VALUE=$a
	fi
	[ -n "$VALUE" ] || { bad_address "$1"; return 1; }
}
bad_address() {
	say "도메인이나 IP가 아닙니다: $1 (예: mem.example.com, 192.168.0.10, 2001:db8::10)" "Not a domain or an IP address: $1 (for example mem.example.com, 192.168.0.10, 2001:db8::10)" >&2
}
is_ipv4() {
	printf '%s\n' "$1" | awk -F. '{ ok = NF == 4 && $1 != 0; for (i = 1; i <= NF; i++) if ($i !~ /^(0|[1-9][0-9]?[0-9]?)$/ || $i > 255) ok = 0; exit !ok }'
}
# is_ipv6은 줄인 꼴만 받는다: 브라우저가 줄여서 보내는 Host와 다르면 서버가 거절한다. fe80으로 시작하는 주소는 망마다 뜻이
# 달라 링크로 쓸 수 없다.
is_ipv6() {
	printf '%s\n' "$1" | awk -F: '{
		short = gsub(/::/, "::"); ok = $0 !~ /:::/ && $0 !~ /^fe[89ab]/ && $0 !~ /^::$/ && short <= 1
		ok = ok && (short ? NF <= 9 : NF == 8 && $1 != "" && $8 != "") && ($1 != "" || $0 ~ /^::/) && ($NF != "" || $0 ~ /::$/)
		if (!short && $0 ~ /(^|:)0:0(:|$)/) ok = 0
		for (i = 1; i <= NF; i++) if ($i !~ /^[0-9a-f]?[0-9a-f]?[0-9a-f]?[0-9a-f]?$/ || $i ~ /^0./) ok = 0
		exit !ok }'
}

# find_ip는 기본 경로가 쓰는 이 컴퓨터의 IP를 보인다. 없으면 아무것도 보이지 않는다. 패킷을 보내지 않는다.
find_ip() {
	if [ "$(uname -s)" = Darwin ]; then
		card=$(route -n get default 2>/dev/null | sed -n 's/^ *interface: *//p') || true
		found=$([ -z "$card" ] || ifconfig "$card" 2>/dev/null | awk '$1 == "inet" { print $2; exit }') || true
	else # 문서용 주소라 누구의 것도 아니다. 기본 경로를 타는 주소면 된다
		found=$(ip -4 route get 203.0.113.1 2>/dev/null | sed -n 's/.* src \([^ ]*\).*/\1/p') || true
		[ -n "$found" ] || found=$(ip -6 route get 2001:db8::1 2>/dev/null | sed -n 's/.* src \([^ ]*\).*/\1/p') || true
	fi
	case "$found" in 127.* | 169.254.* | ::1 | fe80:*) ;; *) printf '%s' "$found" ;; esac
}

ask() {
	found=$(find_ip)
	[ -n "$found" ] || found=localhost
	while :; do
		printf '%s' "$(say "도메인이나 IP를 적으세요. 없으면 Enter($found): " "Enter a domain or an IP address. If you have none, press Enter ($found): ")"
		read -r answer || { echo; die "주소를 고르지 않아 켜지 않았습니다." "No address was chosen, so nothing was started."; }
		if parse "${answer:-$found}"; then return; fi
	done
}

BOM=$(printf '\357\273\277')
# env_text는 deploy/.env의 글이다. 편집기가 앞에 붙인 BOM은 뺀다: 첫 줄을 읽지 못하면 ORBIT_BIND가 빠져 포트가 넓게 열린다.
env_text() { sed "1s/^$BOM//" "$ENV_FILE"; }
# saved는 deploy/.env에 적힌 값 하나를 보인다. 사람이 적은 따옴표와 뒤의 설명은 뺀다. Compose는 export를 붙인 줄과 :로 적은 줄도 읽는다.
saved() {
	[ -f "$ENV_FILE" ] || return 0
	env_text | sed -n "s/^[[:space:]]*\(export[[:space:]]\{1,\}\)\{0,1\}$1[[:space:]]*[=:][[:space:]]*//p" | tail -n 1 |
		sed -e 's/^"\([^"]*\)".*/\1/' -e "s/^'\([^']*\)'.*/\1/" -e 's/[[:space:]]#.*//' -e 's/[[:space:]]*$//'
}
# usable은 적힌 값을 그대로 넘겨도 되는지 본다. 변수 참조(${BASE})는 Compose만 풀 수 있어, 글자 그대로 넘기면 다른 주소가 된다.
usable() { case "$1" in *[!]A-Za-z0-9.:/[-]*) return 1 ;; esac; }
not_usable() {
	die "$ENV_FILE에 적힌 $1 값은 변수 참조처럼 이 스크립트가 풀지 못하는 글자가 있어, 아무것도 바꾸지 않았습니다. 값을 풀어서 적은 뒤 다시 돌리세요: $SELF" \
		"$1 in $ENV_FILE has characters this script cannot resolve, such as a variable reference, so nothing was changed. Write the plain value there and run this again: $SELF"
}

# loopback은 이 컴퓨터에서만 닿는 주소(키=값)면 포트를 열 IP를 보인다. 그 밖이면 아무것도 보이지 않는다.
loopback() {
	case "$(printf '%s' "$1" | tr 'A-Z' 'a-z')" in
	orbit_ip=localhost) echo 127.0.0.1 ;;
	orbit_ip=127.* | 'orbit_ip=[::1]') printf '%s\n' "${1#*=}" ;;
	esac
}

# choose_bind는 8377번 포트를 열 IP를 BIND에 정한다. 비면 모든 망에 연다. 적힌 ORBIT_BIND는 남기되, localhost에서 다른 주소로 바꾸면
# 이 스크립트가 적었던 127.0.0.1을 버리고, localhost로 바꾸면 이 컴퓨터에만 연다.
choose_bind() {
	WRITTEN=$(saved ORBIT_BIND)
	BIND=$WRITTEN
	here=$(loopback "$KEY=$VALUE")
	if [ "$KEY=$VALUE" != "$BEFORE" ]; then
		if [ -n "$here" ] || { [ "$WRITTEN" = 127.0.0.1 ] && [ -n "$(loopback "$BEFORE")" ]; }; then BIND=; fi
	elif [ -z "$BIND$SAVED" ] && [ "$KEY" = ORBIT_IP ]; then
		BIND=$(bound_ip) # 셸의 변수로만 정해 켠 서버다
	fi
	BIND=${BIND:-$here}
}

# remember는 고른 주소를 deploy/.env에 적고 다른 줄은 그대로 둔다. 이미 적힌 것이면 파일을 건드리지 않는다.
remember() {
	if [ "$KEY=$VALUE" = "$SAVED" ]; then return; fi
	keys='DOMAIN|IP'
	if [ "$BIND" != "$WRITTEN" ]; then keys="$keys|BIND"; fi
	rest=
	if [ -e "$ENV_FILE" ]; then
		text=$(env_text) || not_saved
		rest=$(printf '%s\n' "$text" | grep -Ev "^[[:space:]]*(export[[:space:]]+)?ORBIT_($keys)[[:space:]]*[=:]") || [ $? -eq 1 ] || not_saved
	fi
	{
		if [ -n "$rest" ]; then printf '%s\n' "$rest"; fi
		printf '%s=%s\n' "$KEY" "$VALUE"
		if [ -n "$BIND" ] && [ "$BIND" != "$WRITTEN" ]; then printf 'ORBIT_BIND=%s\n' "$BIND"; fi
	} 2>/dev/null > "$ENV_FILE" || not_saved
	SAVED="$KEY=$VALUE"
	if [ -n "$WRITTEN" ] && [ -z "$BIND" ]; then
		say "$ENV_FILE에서 ORBIT_BIND=$WRITTEN 줄을 지웠습니다." "The line ORBIT_BIND=$WRITTEN was removed from $ENV_FILE."
	fi
	if [ -z "$WRITTEN" ] || [ -z "$BIND" ] || [ "$KEY" != ORBIT_IP ]; then return; fi
	if [ "$BIND" != "$WRITTEN" ]; then
		say "이 컴퓨터에서만 열리게 $ENV_FILE의 ORBIT_BIND를 $WRITTEN에서 $BIND로 바꿨습니다." \
			"ORBIT_BIND in $ENV_FILE was changed from $WRITTEN to $BIND, so that only this computer can connect."
	elif [ -z "$(loopback "$KEY=$VALUE")" ]; then
		say "8377번 포트는 적혀 있던 ORBIT_BIND($BIND)에만 엽니다. 새 주소와 맞지 않으면 $ENV_FILE에서 고치세요." \
			"Port 8377 opens only at the ORBIT_BIND written before ($BIND). If that does not fit the new address, change it in $ENV_FILE."
	fi
}
not_saved() { die "주소를 적어 두지 못해 켜지 않았습니다: $ENV_FILE" "Could not write the address down, so nothing was started: $ENV_FILE"; }

# --- Docker ---

need_docker() {
	command -v docker >/dev/null 2>&1 || die "Docker가 없습니다. Docker를 설치한 뒤 다시 돌리세요." "Docker was not found. Install Docker and run this again."
	docker compose version >/dev/null 2>&1 || die "docker compose가 없습니다. Docker의 Compose 플러그인을 설치한 뒤 다시 돌리세요." \
		"docker compose was not found. Install the Compose plugin of Docker and run this again."
	if why=$(docker ps -q 2>&1 >/dev/null); then return; fi
	case "$why" in
	*"permission denied"*) die "Docker를 쓸 권한이 없습니다. sudo로 돌리거나, 이 사용자를 docker 그룹에 넣으세요." \
		"You are not allowed to use Docker. Run this with sudo, or add this user to the docker group." ;;
	esac
	printf '%s\n' "$why" >&2
	die "Docker가 꺼져 있거나 답하지 않습니다. Docker를 켠 뒤 다시 돌리세요." "Docker is not running or does not answer. Start Docker and run this again."
}

# container는 서비스의 컨테이너 id를 보인다. 멈춘 것도 보며, running을 더하면 도는 것만 본다.
container() {
	docker ps -a -q --filter "label=com.docker.compose.project=$PROJECT" --filter "label=com.docker.compose.service=$1" \
		--filter label=com.docker.compose.oneoff=False ${2:+--filter "status=$2"} | sed -n 1p
}
# compose는 이미 있는 프로젝트에 묻는다. 구성 파일이 없는 곳에서 불러 주소의 변수 없이도 된다.
compose() { (cd / && docker compose -p "$PROJECT" "$@" </dev/null); }

# public_url은 서버 컨테이너가 받은 공개 주소다. deploy/.env를 손으로 고쳤거나 켜다 실패했으면 적어 둔 것과 다르다.
public_url() {
	[ -z "$SERVER" ] || docker inspect -f '{{range .Config.Cmd}}{{println .}}{{end}}' "$SERVER" | sed -n -e 's/^--public-url=//p' -e '/^--public-url$/{n;p;}'
}
# bound_ip는 서버 컨테이너가 8377번 포트를 연 IP다. 모든 망에 열었으면 아무것도 보이지 않는다.
bound_ip() {
	[ -n "$SERVER" ] || return 0
	docker inspect -f '{{range index .HostConfig.PortBindings "8377/tcp"}}{{println .HostIp}}{{end}}' "$SERVER" |
		sed -n -e '1{/^0\.0\.0\.0$/d;/^::$/d;s/^[^[]*:.*$/[&]/;p;}'
}
# ip_up은 IP 구성의 서버를 다시 만드는 명령이다. 주소가 같으면 이 스크립트는 도는 서버를 다시 만들지 않아 함께 알린다.
ip_up() {
	printf "ORBIT_IP='%s' docker compose -f '%s'" "$VALUE" "$DEPLOY/compose.ip.yaml"
	[ ! -e "$LOCAL" ] || printf " -f '%s'" "$LOCAL"
	printf ' up -d'
}
# warn_widening은 지금 있는 서버가 좁게 연 8377번 포트를 모든 망에 열게 되면 알린다. ORBIT_BIND를 셸의 변수로만 주고 켠 서버가
# 그렇다.
warn_widening() {
	[ "$KEY" = ORBIT_IP ] && [ -z "$BIND" ] || return 0
	open=$(bound_ip)
	[ -n "$open" ] || return 0
	say "지금까지 ${open}에만 열던 8377번 포트가 모든 망에서 열립니다. 전처럼 좁게 열려면 $ENV_FILE에 ORBIT_BIND=$open 줄을 적고 다음을 돌리세요: $(ip_up)" \
		"Port 8377 was open at $open only and now opens on every network. To keep it narrow, add the line ORBIT_BIND=$open to $ENV_FILE and run: $(ip_up)"
}
# warn_bind는 IP 주소의 링크나 주소가, 포트를 연 곳이 달라 닿지 않을 수 있으면 알린다. 공인 IP를 적고 사설 IP에 여는 구성은 닿을 수
# 있어 열리지 않을 때의 일로 말한다.
warn_bind() {
	[ "$KEY" = ORBIT_IP ] || return 0
	SERVER=$(container "$SERVICE")
	open=$(bound_ip)
	[ -n "$open" ] || return 0
	address=$(printf '%s' "$VALUE" | tr 'A-Z' 'a-z')
	[ "$address" != "$open" ] || return 0
	case "$address $open" in 'localhost 127.'* | 'localhost [::1]') return 0 ;; esac
	say "8377번 포트는 ${open}에만 열려 있습니다. 위 주소가 열리지 않으면 $ENV_FILE의 ORBIT_BIND를 고치거나 지운 뒤 다음을 돌리세요: $(ip_up)" \
		"Port 8377 is open at $open only. If the address above does not open, change or remove ORBIT_BIND in $ENV_FILE and run: $(ip_up)"
}
started_at() {
	id=$(container "$SERVICE")
	[ -z "$id" ] || docker inspect -f '{{.Id}} {{.State.StartedAt}}' "$id"
}

# read_state는 STATE와 LEFT(남은 초)를 읽는다. 답이 없으면 STATE가 비고, 상태를 말하지 않는 옛 버전이면 old다.
read_state() {
	health=$(compose exec -T "$SERVICE" wget -qO- http://127.0.0.1:8377/healthz 2>/dev/null) || health=
	STATE=$(printf '%s' "$health" | sed -n 's/.*"state":"\([^"]*\)".*/\1/p')
	LEFT=$(printf '%s' "$health" | sed -n 's/.*"left":\([0-9]*\).*/\1/p')
	case "$STATE$health" in '{"ok":true'*) STATE=old ;; esac
}
answers() { # 1분까지 기다린다
	for _ in $(count 60); do
		read_state
		if [ -n "$STATE" ]; then return 0; fi
		sleep 1
	done
	return 1
}
wait_state() {
	if answers; then return; fi
	say "서버가 답하지 않습니다. 마지막 기록입니다." "The server does not answer. These are its last log lines." >&2
	compose logs --no-color --no-log-prefix --tail 20 "$SERVICE" >&2 || true
	die "더 보려면: $LOGS" "To see more: $LOGS"
}
count() { awk -v n="$1" 'BEGIN { for (i = 1; i <= n; i++) print i }'; }

# last_link는 기록의 마지막 링크 줄이다. 서버는 켤 때마다 빈칸 둘로 시작하는 한 줄을 쓴다(cmd/orbit-mem-server/serve.go).
last_link() {
	compose logs --no-color --no-log-prefix "$SERVICE" 2>/dev/null | sed -n 's/^  \(https\{0,1\}:[^ ]*\/setup?code=[^ ]*\)[[:space:]]*$/\1/p' | tail -n 1
}

# port_taken은 이 컴퓨터의 포트를 하나라도 누가 쓰는지 본다. 듣는 프로그램은 관리자 권한 없이도 보이는 명령으로 찾고,
# 듣는 프로그램 없이 포트를 넘기는 Docker 설정이 있어 컨테이너도 본다.
port_taken() { # 포트...
	if [ "$(uname -s)" = Darwin ]; then
		list=$(netstat -an -p tcp 2>/dev/null) || true
	elif command -v ss >/dev/null 2>&1; then
		list=$(ss -ltn 2>/dev/null) || true
	else
		list=$(netstat -ltn 2>/dev/null) || true
	fi
	for port in "$@"; do
		if printf '%s\n' "$list" | awk -v end="[.:]$port\$" '/LISTEN/ && $4 ~ end { found = 1 } END { exit !found }'; then return 0; fi
		if [ -n "$(docker ps -q --filter "publish=$port")" ]; then return 0; fi
	done
	return 1
}
# holds_8377은 우리 서버가 8377번 포트를 이미 열고 있는지 본다.
holds_8377() {
	[ -n "$(docker ps -q --filter publish=8377 --filter "label=com.docker.compose.project=$PROJECT" --filter "label=com.docker.compose.service=$SERVICE")" ]
}

# --- 켜기와 보이기 ---

# choose_file은 구성 파일을 고른다. 우리 Caddy가 도는 중이면 포트를 쓰는 것이 우리라서 보지 않는다. Caddy 없이 도메인으로 쓰던
# 서버는 포트가 비어 있어도 그대로 둔다: 앞의 웹 서버가 잠깐 멈췄을 때 그 포트를 빼앗지 않는다.
choose_file() {
	FILE=compose.yaml
	if [ "$KEY" = ORBIT_IP ]; then
		FILE=compose.ip.yaml
	elif [ -z "$(container caddy running)" ]; then
		case "$NOW" in
		https://*) if [ -z "$(container caddy)" ]; then FILE=compose.behind-proxy.yaml; return; fi ;;
		esac
		if port_taken 80 443; then
			FILE=compose.behind-proxy.yaml
			say "80번이나 443번 포트를 다른 프로그램이 쓰고 있어 Caddy 없이 켭니다." "Port 80 or 443 is in use, so the server starts without Caddy."
		fi
	fi
}

# turn_on은 고른 주소로 서버를 만들거나 바꿔 켠다. 할 수 없는 까닭은 무엇이든 바꾸기 전에 모두 본다.
turn_on() {
	[ -z "$UNUSABLE" ] || not_usable "$UNUSABLE"
	if [ "$KEY" = ORBIT_IP ] && ! usable "$BIND"; then not_usable "ORBIT_BIND=$BIND"; fi
	if [ -n "$(container "$SERVICE" running)" ] && answers && [ "$STATE" = old ]; then
		die "옛 버전의 서버가 돌고 있어 아무것도 바꾸지 않았습니다. 지금 켜면 새 버전으로 올라가고, 올린 계정은 사본 없이 되돌릴 수 없습니다. docs/server.md의 「새 버전으로 올리기」대로 먼저 올린 뒤 다시 돌리세요: $SELF" \
			"An older version of the server is running, so nothing was changed. Starting it now would upgrade it, and upgraded accounts cannot go back without a backup. Upgrade it first as docs/server.md says, then run this again: $SELF"
	fi
	choose_file
	if [ "$FILE" != compose.yaml ] && ! holds_8377 && port_taken 8377; then
		die "8377번 포트를 다른 프로그램이 쓰고 있어 아무것도 바꾸지 않았습니다. 그 프로그램을 멈춘 뒤 다시 돌리세요: $SELF" \
			"Another program uses port 8377, so nothing was changed. Stop that program and run this again: $SELF"
	fi
	warn_widening
	remember
	say "서버를 켭니다." "Starting the server."
	set -- -f "$DEPLOY/$FILE"
	if [ -e "$LOCAL" ]; then set -- "$@" -f "$LOCAL"; fi
	set -- "$@" up -d --build
	# 쓰지 않게 된 Caddy가 남아 있으면 80번과 443번을 계속 쥔다. 컨테이너만 없어지고 볼륨은 남는다
	if [ "$FILE" != compose.yaml ] && [ -n "$(container caddy)" ]; then set -- "$@" --remove-orphans; fi
	# 셸에 남아 있는 값은 deploy/.env보다 앞서므로 고른 값으로 덮는다
	ORBIT_DOMAIN= ORBIT_IP= ORBIT_BIND=$BIND
	case "$KEY" in ORBIT_IP) ORBIT_IP=$VALUE ;; *) ORBIT_DOMAIN=$VALUE ;; esac
	export ORBIT_DOMAIN ORBIT_IP ORBIT_BIND
	was=$(started_at)
	OLD_LINK=$(last_link)
	docker compose -p "$PROJECT" "$@" </dev/null || {
		say "켜지 못했습니다. 위에 나온 까닭을 고친 뒤 다시 돌리세요: $SELF" "The server did not start. Fix the cause shown above and run this again: $SELF" >&2
		die "서버의 기록을 보려면: $LOGS" "To see the log of the server: $LOGS"
	}
	if [ "$was" = "$(started_at)" ]; then OLD_LINK=; fi # 서버는 그대로 돌고 있었다
	wait_state
}

time_left() {
	m=$((LEFT / 60)) s=$((LEFT % 60))
	if [ "$LEFT" -ge 295 ]; then m=5 s=0; fi # 방금 켰다
	if [ "$m" -eq 0 ]; then
		say "$s초" "$s second$(plural "$s")"
	elif [ "$s" -eq 0 ]; then
		say "$m분" "$m minute$(plural "$m")"
	else
		say "$m분 $s초" "$m min $s s"
	fi
}
plural() { [ "$1" -eq 1 ] || echo s; }

show_setup() {
	link=
	for _ in $(count 10); do # 서버가 쓴 줄이 기록에 조금 늦게 보일 수 있다
		link=$(last_link)
		if [ -n "$link" ] && [ "$link" != "$OLD_LINK" ]; then break; fi
		link=
		sleep 1
	done
	[ -n "$link" ] || die "서버는 첫 설정을 기다리는데 기록에서 링크를 찾지 못했습니다. 기록을 보세요: $LOGS" \
		"The server waits for its first setup, but its link was not found in the log. Look at the log: $LOGS"
	left=$(time_left)
	say "$left 안에 이 링크를 열어 관리자 계정을 만드세요." "Open this link within $left and create the admin account."
	printf '  %s\n' "$link"
	case "$KEY$(loopback "$KEY=$VALUE")" in
	ORBIT_IP)
		warn_plain
		say "링크가 열리지 않으면 8377번 포트를 막는 방화벽이 있는지 보세요. 다른 IP로 바꾸려면: $SELF <IP>" \
			"If the link does not open, check for a firewall on port 8377. To use another IP address: $SELF <IP>" ;;
	ORBIT_IP?*)
		say "이 링크는 이 컴퓨터에서만 열립니다. 다른 컴퓨터에서 열려면 이 컴퓨터의 IP를 주어 돌리세요: $SELF <IP>" \
			"This link opens on this computer only. To open it from another one, run this with the IP address of this computer: $SELF <IP>" ;;
	*)
		if [ -n "$PROXIED" ]; then return; fi
		say "링크가 열리지 않으면 도메인이 이 컴퓨터를 가리키는지, 80번과 443번 포트가 밖에서 닿는지 보세요." \
			"If the link does not open, check that the domain points to this computer and that ports 80 and 443 can be reached." ;;
	esac
}

warn_plain() {
	say "이 주소는 암호화되지 않습니다. 같은 망이나 중간 경로에서 비밀번호와 기억을 볼 수 있습니다." \
		"This address is not encrypted. Others on the network or on the way can read passwords and memories."
}

show_proxy() {
	say "앞의 웹 서버가 $WANT 요청을 http://127.0.0.1:8377로 넘기게 하세요." "Have your web server pass requests for $WANT to http://127.0.0.1:8377."
	say "Host는 바꾸지 않고, X-Forwarded-For에는 방문자의 주소를 적습니다. 설정 예: docs/server.md" \
		"Keep the Host header, and set X-Forwarded-For to the address of the visitor. Examples: docs/server.md"
	say "웹 서버 대신 함께 주는 Caddy를 쓰려면 두 포트를 비우고 돌리세요: docker compose -f '$DEPLOY/compose.yaml' up -d" \
		"To use the Caddy that comes with this instead, free both ports and run: docker compose -f '$DEPLOY/compose.yaml' up -d"
}

show_halted() {
	say "계정이 없는데 데이터 볼륨(orbit-mem_data)에 기억이나 사본이 있어 첫 설정을 열지 않았습니다." \
		"There is no account, but the data volume (orbit-mem_data) has memories or backups, so the first setup was not opened."
	say "쓰던 서버라면 사본에서 server.db를 되살리고 다시 켜세요. 방법: docs/server.md의 「백업과 되살리기」" \
		"If you used this server before, restore server.db from a backup and start it again. See the backup section of docs/server.md."
	say "새로 시작하려면 있던 것을 볼륨 안의 old 폴더로 옮기고 다시 켜세요. 지워지는 것은 없습니다." \
		"To start over, move what is there to the folder old in the volume and start again. Nothing is deleted."
	# shellcheck disable=SC2016 # 컨테이너 안의 셸이 풀 글이다
	printf '  %s\n' "docker compose -p $PROJECT exec $SERVICE sh -c 'mkdir /data/old && for d in spaces backups; do if [ -e /data/\$d ]; then mv /data/\$d /data/old/; fi; done'" \
		"docker compose -p $PROJECT restart $SERVICE" "$SELF"
}

show() {
	PROXIED=
	if [ "$KEY" = ORBIT_DOMAIN ] && [ -z "$(container caddy running)" ]; then PROXIED=1; fi
	case "$STATE" in
	setup)
		if [ -n "$PROXIED" ]; then show_proxy; fi
		show_setup
		warn_bind
		say "링크를 잃었거나 시간이 지났으면 다시 돌리세요: $SELF" "If you lose the link or run out of time, run this again: $SELF" ;;
	open)
		if [ -n "$PROXIED" ] && [ -n "$CHANGED" ]; then show_proxy; fi
		say "서버가 돌고 있습니다. 첫 설정은 끝났습니다." "The server is running. Its first setup is done."
		printf '  %s\n' "$WANT"
		warn_bind
		if [ "$KEY" = ORBIT_IP ] && [ -z "$(loopback "$KEY=$VALUE")" ]; then warn_plain; fi
		if [ -n "$CHANGED" ]; then
			say "주소가 바뀌었습니다. 연결한 컴퓨터마다 돌리세요: orbit-mem login $WANT" "The address changed. Run this on every connected computer: orbit-mem login $WANT"
		fi
		say "주소를 바꾸려면: $SELF <도메인이나 IP>" "To change the address: $SELF <domain or IP address>" ;;
	old)
		say "첫 설정 링크가 없던 옛 버전의 서버가 돌고 있습니다." "An older version of the server is running, from before the setup link."
		printf '  %s\n' "$WANT"
		warn_bind
		say "올리는 법: docs/server.md의 「새 버전으로 올리기」" "How to upgrade: docs/server.md" ;;
	halted) show_halted >&2; exit 1 ;;
	closed) die "다시 켰는데도 서버가 닫혀 있습니다. 기록을 보세요: $LOGS" "The server is still closed after a restart. Look at the log: $LOGS" ;;
	unknown) die "서버는 돌지만 계정 파일을 읽지 못했습니다. 기록을 보세요: $LOGS" "The server runs but could not read its accounts. Look at the log: $LOGS" ;;
	*) die "서버가 이 스크립트가 모르는 상태($STATE)를 답했습니다. 기록을 보세요: $LOGS" "The server answered with a state this script does not know ($STATE). Look at the log: $LOGS" ;;
	esac
}

main() {
	case "${1:-}" in -h | --help) usage; exit 0 ;; esac
	[ $# -le 1 ] || { usage >&2; exit 2; }
	KEY='' VALUE='' OLD_LINK='' CHANGED='' UNUSABLE=''
	if [ $# -eq 1 ]; then parse "$1" || exit 2; fi
	need_docker

	SAVED=
	for k in ORBIT_IP ORBIT_DOMAIN; do # 둘 다 있으면 도메인이다
		v=$(saved "$k")
		if [ -n "$v" ]; then SAVED="$k=$v"; fi
	done
	SERVER=$(container "$SERVICE")
	NOW=$(public_url)
	RUNS= # 지금 있는 서버의 주소를 deploy/.env의 꼴로 적은 것
	case "$NOW" in
	https://*) RUNS=ORBIT_DOMAIN=${NOW#https://} ;;
	http://*:8377) RUNS=ORBIT_IP=${NOW#http://}; RUNS=${RUNS%:8377} ;;
	esac
	BEFORE=${SAVED:-$RUNS}
	GIVEN=$KEY
	if [ -z "$KEY" ]; then
		# 사람이 손으로 적은 것일 수 있어 주소의 꼴은 다시 따지지 않는다
		if ! usable "${SAVED#*=}"; then
			UNUSABLE=$SAVED BEFORE=$RUNS
			if [ -z "$RUNS" ] || [ -z "$(container "$SERVICE" running)" ]; then not_usable "$UNUSABLE"; fi
		fi
		KEY=${BEFORE%%=*} VALUE=${BEFORE#*=}
		if [ -z "$KEY" ]; then
			if [ ! -t 0 ]; then
				say "주소를 정하지 않아 켜지 않았습니다. 도메인이나 이 컴퓨터의 IP를 주어 다시 돌리세요." \
					"Nothing was started, because no address was chosen. Run this again with a domain or the IP address of this computer." >&2
				usage >&2
				exit 2
			fi
			ask
			GIVEN=$KEY
		fi
	fi
	choose_bind
	case "$KEY" in ORBIT_IP) WANT="http://$VALUE:8377" ;; *) WANT="https://$VALUE" ;; esac
	LOCAL="$DEPLOY/compose.local.yaml" # 사람이 명령이나 값을 더하는 파일이다(docs/server.md)
	if [ "$KEY" = ORBIT_IP ] && local_uses ORBIT_DOMAIN; then
		die "$LOCAL 파일이 도메인(ORBIT_DOMAIN)을 쓰고 있어 IP로 켜지 않았습니다. 그 파일을 IP에 맞게 고치거나 다른 이름으로 바꾼 뒤 다시 돌리세요." \
			"$LOCAL uses the domain (ORBIT_DOMAIN), so the server was not started at an IP address. Change or rename that file and run this again."
	fi
	if [ "$KEY" = ORBIT_DOMAIN ] && local_uses ORBIT_IP; then
		die "$LOCAL 파일이 IP(ORBIT_IP)를 쓰고 있어 도메인으로 켜지 않았습니다. 그 파일을 도메인에 맞게 고치거나 다른 이름으로 바꾼 뒤 다시 돌리세요." \
			"$LOCAL uses the IP address (ORBIT_IP), so the server was not started at a domain. Change or rename that file and run this again."
	fi
	if [ -n "$NOW" ] && [ "$NOW" != "$WANT" ]; then CHANGED=1; fi
	if [ -z "$(container "$SERVICE" running)" ] || [ "$NOW" != "$WANT" ] || caddy_down; then
		turn_on
	else
		if [ -n "$GIVEN" ]; then remember; fi
		wait_state
	fi
	if [ "$STATE" = closed ]; then # Caddy만 새로 켰으면 서버는 닫힌 채 그대로다. 한 번만 다시 켠다
		say "5분이 지나 서버가 닫혀 있었습니다. 다시 켭니다." "The five minutes were over and the server had closed. Starting it again."
		OLD_LINK=$(last_link)
		compose restart "$SERVICE" || die "다시 켜지 못했습니다. 기록을 보세요: $LOGS" "The server did not restart. Look at the log: $LOGS"
		wait_state
	fi
	if [ -n "$UNUSABLE" ]; then
		say "$ENV_FILE에 적힌 $UNUSABLE 값을 이 스크립트가 풀지 못해, 지금 도는 서버의 주소로 보입니다." \
			"This script cannot resolve $UNUSABLE in $ENV_FILE, so it shows the address of the running server."
	fi
	show
}
# local_uses는 사람의 compose.local.yaml이 주석 밖에서 그 변수를 쓰는지 본다. 고른 주소와 다른 쪽의 변수는 비어 서버가 되풀이해 죽는다.
local_uses() { [ -e "$LOCAL" ] && grep -v '^[[:space:]]*#' "$LOCAL" | grep -q "$1"; }
# caddy_down은 함께 켠 Caddy가 있는데 돌지 않는지 본다. 다른 웹 서버에 포트를 빼앗겼을 수 있다.
caddy_down() { [ "$KEY" = ORBIT_DOMAIN ] && [ -n "$(container caddy)" ] && [ -z "$(container caddy running)" ]; }

main "$@"

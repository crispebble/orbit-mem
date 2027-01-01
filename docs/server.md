# orbit-mem-server 설치와 운영

`orbit-mem-server`는 한 사람의 여러 컴퓨터가 기억을 함께 쓰게 하는 작은 서버다. claude.ai와 Claude 휴대폰 앱도 이 서버에 붙어 같은 기억을 쓸 수 있고, 여러 사람이 저마다 계정을 만들어 쓸 수 있다. 이 문서를 따라 하면 서버를 띄우고, 관리자 계정을 만들고, 컴퓨터와 claude.ai를 연결하고, 다른 사람을 받는다. 0.30.0 기준이다. 옛 버전의 서버를 쓰고 있으면 먼저 [새 버전으로 올리기](#새-버전으로-올리기)를 읽는다.

```mermaid
sequenceDiagram
  participant C as 컴퓨터나 claude.ai
  participant B as 브라우저
  participant S as 서버
  C->>B: 로그인 화면을 연다
  B->>S: 이름, 비밀번호, 권한
  S->>C: 토큰(연결을 증명하는 값)
  C->>S: 토큰으로 기억을 찾고 저장한다
```

- 계정마다 기억 공간이 하나씩 있다. 계정끼리는 서로의 기억을 볼 수 없다.
- 서버에 붙은 컴퓨터나 앱 하나를 「연결」이라고 부른다. 연결마다 「읽기 전용」이나 「읽기·쓰기」 권한이 있고, 나중에 바꿀 수 있다.
- 컴퓨터는 클라우드(서버)에 두기로 고른 기억만 서버로 보낸다. 서버 없이 쓰던 사람은 바뀌는 것이 없다.
- 첫 계정은 관리자다. 다른 사람이 스스로 가입할 수 있는지는 관리자가 [가입 방식](#가입-방식)으로 정한다.

## 준비할 것

- Linux 서버 한 대(amd64나 arm64). 기억은 SQLite 파일이라 데이터베이스를 따로 두지 않는다. 디스크에 빈자리가 1GB보다 적으면 [저장이 멈춘다](#디스크의-빈자리).
- 사람과 컴퓨터가 서버를 찾아올 주소. 도메인이 있으면 `https`로, 없으면 IP와 `http`로 쓴다. 차이는 [주소](#주소)에 있다. 이 문서는 `mem.example.com`, `192.168.0.10`, `203.0.113.10`을 예로 든다.
- 도메인으로 쓸 때는 다음 둘 가운데 하나.
  - 밖에서 닿는 80번과 443번 포트. 함께 띄우는 Caddy(웹 서버)가 HTTPS를 맡는다.
  - 이미 HTTPS를 맡고 있는 웹 서버.
- 도메인 없이 쓸 때는 8377번 포트.
- claude.ai와 휴대폰 앱까지 쓰려면, 도메인이 공개 IPv4 주소를 가리키고 서버가 인터넷에서 유효한 인증서로 443번 포트에 닿아야 한다. 이들은 사용자의 기기가 아니라 Anthropic의 서버에서 접속한다.
- 연결할 컴퓨터에는 [orbit-mem을 설치](https://github.com/crispebble/orbit-mem#설치)한다.

데이터 폴더는 서버의 디스크에 둔다. NFS 같은 네트워크 폴더에서는 SQLite의 잠금이 믿을 수 없다. 한 데이터 폴더에는 서버를 하나만 돌린다.

## 처음 설치

| 상황 | 방법 |
| --- | --- |
| Docker가 있다 | [Docker로 설치](#docker로-설치). 80·443번 포트를 다른 웹 서버가 쓰면 [웹 서버가 이미 있을 때](#웹-서버가-이미-있을-때)도 본다 |
| Docker를 쓰지 않는다 | [Docker 없이 설치](#docker-없이-설치) |
| `start.sh` 없이 `docker compose`나 `docker run`을 직접 쓴다 | [직접 켜기](#직접-켜기) |

어느 방법이든 계정이 없는 서버를 처음 켜면 설정 링크가 나온다. 5분 안에 그 링크를 열어 관리자 계정을 만든다.

### Docker로 설치

Docker와 Compose가 있는 서버에서 돌린다. 공개한 이미지는 없어서 서버에서 이미지를 짓는다.

```bash
git clone https://github.com/crispebble/orbit-mem.git
cd orbit-mem
sh deploy/start.sh
```

도메인이 있으면 `https://` 없이 이름을 적고, 없으면 Enter를 누른다. Enter를 누르면 이 컴퓨터의 IP를 찾아 쓴다. 안내 글은 셸의 `LANG`이 `ko`로 시작하면 한글이고 아니면 영어다.

```
$ sh deploy/start.sh
도메인이나 IP를 적으세요. 없으면 Enter(192.168.0.10):
서버를 켭니다.
5분 안에 이 링크를 열어 관리자 계정을 만드세요.
  http://192.168.0.10:8377/setup?code=K7QMX-2RTWD
```

- 클라우드 서버에서는 찾은 IP가 밖에서 닿지 않는 사설 IP일 수 있다. 그럴 때는 공인 IP를 적는다: `sh deploy/start.sh 203.0.113.10`
- 도메인을 적으면 함께 주는 Caddy가 인증서를 받고 새로 고친다. 80번이나 443번 포트를 다른 프로그램이 쓰고 있으면 Caddy 없이 켜고, 그 웹 서버가 넘겨야 할 곳을 알려 준다.
- IP를 적으면 Caddy 없이 8377번 포트를 연다. 링크가 열리지 않으면 방화벽이 이 포트를 막는지 본다.
- 고른 주소는 `deploy/.env`에 남아 다음부터 묻지 않는다. 다른 주소를 주어 돌리면 바꾼다([주소 바꾸기](#주소-바꾸기)).
- `deploy/.env`에 `TZ=Asia/Seoul`처럼 적으면 백업 파일 이름과 화면의 시각이 그 시간대다. 없으면 UTC다. 서버를 켠 뒤에 적었으면 `start.sh`를 다시 돌려도 바뀌지 않는다. [구성 파일](#docker-명령의-구성-파일)을 적고 `docker compose up -d`를 돌린다.

### 링크를 열어 관리자 만들기

링크를 열고 아이디, 비밀번호, [가입 방식](#가입-방식)을 정한 뒤 「서버 시작하기」를 누른다.

- 비밀번호는 [비밀번호 규칙](#비밀번호)을 따른다. 가입 방식은 「가입 받지 않음」이 골라져 있고 나중에 바꿀 수 있다.
- 마치면 로그인한 채로 「연결 관리」가 열리고 컴퓨터와 claude.ai를 연결하는 방법이 나온다. [컴퓨터 연결](#컴퓨터-연결)로 간다.
- 설정은 링크로만 연다. 코드를 손으로 넣는 화면은 없다. 링크를 옮기기 어려운 기기에서는 `code=` 뒤까지 링크 전체를 주소 창에 적는다.
- 설정이 끝나기 전에는 다른 화면과 기능이 모두 막혀 「아직 설정하지 않은 서버입니다」가 나온다.
- 링크를 가진 사람은 누구나 관리자가 될 수 있다. 남에게 보내지 않는다.

### 링크를 잃었거나 시간이 지났을 때

5분 안에 마치지 않으면 서버가 닫힌다. 화면은 「서버가 닫혔습니다」를 보이고 프로그램은 계속 돈다. 5분은 컴퓨터가 깨어 있는 시간이다. 잠든 동안은 세지 않는다. 다시 켜면 새 링크와 새 5분이 시작되고, 앞의 링크는 쓸 수 없다.

| 켠 방법 | 링크를 다시 보거나 새로 받기 |
| --- | --- |
| `start.sh` | `sh deploy/start.sh`를 다시 돌린다. 아직 열려 있으면 지금 링크와 남은 시간을, 닫혔으면 다시 켜서 새 링크를, 설정이 끝났으면 주소를 보인다 |
| `docker compose` | `docker compose -p orbit-mem logs orbit-mem-server`에서 본다. 닫혔으면 `logs` 자리에 `restart`를 넣어 다시 켠 뒤 본다 |
| `docker run` | [`docker run`으로 켠 서버](#docker-run으로-켠-서버) |
| systemd | `journalctl -u orbit-mem-server`에서 본다. 닫혔으면 `sudo systemctl restart orbit-mem-server` 뒤에 본다 |

`curl <서버 주소>/healthz`의 `state`가 `setup`이면 첫 설정 중(`left`는 남은 초), `closed`면 닫힘, `open`이면 사용 중, `halted`면 [계정 정보가 없는 상태](#계정-정보가-없습니다가-나올-때)다.

링크를 볼 사람이 없는 자동 설치에서는 서버를 켠 뒤 `user add <이름>`으로 첫 계정을 만들고, 그다음 `user password <이름>`이 보이는 링크로 비밀번호를 정한다. 첫 계정은 관리자이고 첫 설정 화면은 나오지 않는다.

### 웹 서버가 이미 있을 때

`sh deploy/start.sh mem.example.com`은 80번이나 443번 포트가 쓰이고 있으면 Caddy 없이 서버만 띄운다. 서버는 `127.0.0.1:8377`에서만 듣는다. 직접 켤 때는 `compose.behind-proxy.yaml`을 쓴다([직접 켜기](#직접-켜기)). `start.sh`를 돌리기 전에 앞의 웹 서버를 먼저 설정한다. 설정 링크의 5분은 서버를 켠 때부터 흐른다.

앞의 웹 서버는 다음을 해야 한다.

- `mem.example.com`의 https를 맡아 `http://127.0.0.1:8377`로 넘긴다.
- Host(브라우저가 요청한 도메인 이름)를 바꾸지 않고 넘긴다. 바꾸면 화면이 421 오류를 낸다.
- `X-Forwarded-For`에 방문자의 주소를 스스로 적는다. 방문자가 보낸 값을 그대로 넘기지 않는다. 서버는 이 주소로 로그인과 가입 시도를 제한한다. 값이 없으면 모두가 한 주소로 세어져 제한을 함께 쓴다.
- 요청 본문을 1MB까지 받는다.

8377번 포트는 앞의 웹 서버를 거치지 않고는 밖이나 사설망에서 닿지 않게 한다. Docker Engine 28.0.0보다 앞선 버전은 `127.0.0.1`에만 연 포트도 같은 네트워크 구간(같은 스위치)의 다른 기계가 닿을 수 있으니 28 이상을 쓴다.

서버가 `X-Forwarded-For`를 누구에게서 믿는지는 다음과 같다.

| 조건 | 믿는 곳 |
| --- | --- |
| `--trusted-proxy <IP나 대역>`을 주었다 | 적은 곳만. 여러 번 쓸 수 있다 |
| 공개 주소가 `https` | 사설 주소와 자기 컴퓨터 주소에서 온 요청. `--trusted-proxy`가 없어도 된다 |
| 공개 주소가 `http`이거나, 서버가 스스로 찾은 주소다 | 믿지 않는다. 앞에 웹 서버를 두었으면 `--trusted-proxy`를 꼭 준다 |

첫 설정 링크(`/setup?code=…`)와 비밀번호 링크(`/password?code=…`)는 주소에 코드가 있다. 웹 서버의 접속 기록에 남지 않게 한다. 함께 주는 Caddy 구성은 접속 기록을 남기지 않는다.

Caddy라면 `Caddyfile`에 이렇게 적는다. `log` 부분은 접속 기록을 남기면서 `code`만 지운다. 기록을 남기지 않으면 `log` 부분은 빼도 된다.

```
mem.example.com {
	log {
		format filter {
			request>uri query {
				delete code
			}
		}
	}
	reverse_proxy 127.0.0.1:8377
}
```

nginx라면 이렇게 적는다. `log_format`은 질의 문자열이 없는 `$uri`만 적게 한다. `server` 밖, `http` 안에 두어야 한다. nginx의 오류 기록에는 요청 줄이 그대로 남을 수 있다.

```
log_format orbit '$remote_addr [$time_local] "$request_method $uri" $status $body_bytes_sent';

server {
    listen 443 ssl;
    server_name mem.example.com;
    # ssl_certificate, ssl_certificate_key를 여기에 적는다
    client_max_body_size 1m;
    access_log /var/log/nginx/orbit-mem.log orbit;
    location / {
        proxy_pass http://127.0.0.1:8377;
        proxy_set_header Host $http_host;
        proxy_set_header X-Forwarded-For $remote_addr;
    }
}
```

웹 서버도 컨테이너라 `127.0.0.1`에 닿지 못하면, 그 컨테이너를 `orbit-mem_default` 네트워크에 붙이고 `orbit-mem-server:8377`로 넘긴다. 이 구성은 시험하지 않았다.

Caddy를 함께 띄운 설치에서 이 방식으로 바꿀 때는 `--remove-orphans`를 붙인다. 예전 Caddy 컨테이너를 없애 80·443번 포트를 비운다. 데이터는 남는다. 이 절의 `-f`를 적은 명령은 `COMPOSE_FILE`을 쓰지 않는다. [`compose.local.yaml`](#연결할-수-있는-앱-정하기)이 있으면 `-f deploy/compose.local.yaml`도 함께 적는다. 빼면 `--no-apps`로 닫은 `/mcp`가 다시 열린다.

```bash
docker compose -f deploy/compose.behind-proxy.yaml up -d --build --remove-orphans
```

`docker compose … down`을 했거나 서버 컨테이너가 없는 상태에서, 앞의 웹 서버까지 멈춘 사이에 `start.sh`를 돌리면 80번과 443번 포트가 비어 있다고 보고 함께 주는 Caddy가 두 포트를 가져간다. 웹 서버를 먼저 켜고 돌리거나, `docker compose -f deploy/compose.behind-proxy.yaml up -d`로 켠다.

### Docker 없이 설치

[릴리스](https://github.com/crispebble/orbit-mem/releases)에서 `orbit-mem-server-<버전>-linux-<amd64|arm64>.tar.gz`와 `SHA256SUMS`를 받는다. `SHA256SUMS`로 확인하고 푼 폴더에서 돌린다.

```bash
sudo install -m 0755 orbit-mem-server /usr/local/bin/
sudo useradd --system --no-create-home --shell /usr/sbin/nologin orbit-mem
sudo cp orbit-mem-server.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now orbit-mem-server
journalctl -u orbit-mem-server                        # 설정 링크
```

그대로 켜면 이 컴퓨터의 IP로 된 `http` 링크가 나오고, 서버는 그 IP의 8377번 포트에서 듣는다. [링크를 열어 관리자를 만든다](#링크를-열어-관리자-만들기).

도메인으로 쓰거나 찾은 IP가 맞지 않으면(클라우드 서버의 사설 IP 같은 것) 공개 주소(사람과 앱이 접속하는 주소)를 준다. `sudo systemctl edit orbit-mem-server`를 열어 이렇게 적는다.

```ini
[Service]
ExecStart=
ExecStart=/usr/local/bin/orbit-mem-server serve --public-url https://mem.example.com
```

```bash
sudo systemctl restart orbit-mem-server
journalctl -u orbit-mem-server                        # 새 설정 링크
```

IP를 적을 때는 `--public-url http://203.0.113.10:8377`처럼 쓴다. `https` 주소를 주면 서버는 `127.0.0.1:8377`에서만 듣고, 앞에 HTTPS를 맡는 웹 서버가 있어야 한다. 그 설정은 [웹 서버가 이미 있을 때](#웹-서버가-이미-있을-때)와 같다. 서버가 답하지 않으면 `journalctl -u orbit-mem-server`를 본다.

앞단 없이 `https`를 쓰려면 `serve --listen :443 --tls-cert 파일 --tls-key 파일`에 `--public-url`을 함께 준다. 함께 주는 서비스 파일의 사용자는 1024보다 낮은 포트를 열지 못한다. 같은 `sudo systemctl edit`에 권한 한 줄을 더한다.

```ini
[Service]
AmbientCapabilities=CAP_NET_BIND_SERVICE
ExecStart=
ExecStart=/usr/local/bin/orbit-mem-server serve --listen :443 --tls-cert 파일 --tls-key 파일 --public-url https://mem.example.com
```

`https` 주소로 돌 때 서버는 [사설 주소에서 온 `X-Forwarded-For`를 믿는다](#웹-서버가-이미-있을-때). 그래서 사설망에 바로 열거나 방문자의 주소를 사설 주소로 바꿔 넘기는 장치 뒤에 두면, 방문자가 이 값을 지어내 주소별 시도 제한을 피할 수 있다. `--trusted-proxy`로 믿을 곳을 좁힌다.

### 직접 켜기

`start.sh` 대신 Compose를 직접 쓸 때는 `deploy/.env`에 주소를 적고 상황에 맞는 파일을 고른다.

| 상황 | `deploy/.env` | 파일 |
| --- | --- | --- |
| 도메인, 80·443번 포트가 비어 있다 | `ORBIT_DOMAIN=mem.example.com` | `deploy/compose.yaml` |
| 도메인, 웹 서버가 이미 있다 | `ORBIT_DOMAIN=mem.example.com` | `deploy/compose.behind-proxy.yaml` |
| 도메인이 없다 | `ORBIT_IP=192.168.0.10` | `deploy/compose.ip.yaml` |

```bash
echo 'ORBIT_DOMAIN=mem.example.com' > deploy/.env     # 자기 도메인으로. https:// 없이 이름만
docker compose -f deploy/compose.yaml up -d --build    # -f에는 표에서 고른 파일
docker compose -p orbit-mem logs orbit-mem-server    # 설정 링크
```

`ORBIT_IP`에는 다른 컴퓨터가 이 서버에 닿는 IP를 적는다. 컨테이너 안에서는 알 수 없다. 클라우드 서버라면 공인 IP다.

Compose 없이 `docker run`으로 켤 때는 `--public-url`을 꼭 준다. 빼면 서버가 컨테이너 안의 IP로 링크를 만들어 밖에서 열 수 없다.

```bash
docker build -f deploy/Dockerfile -t orbit-mem-server .
docker run -d --name orbit-mem-server --restart unless-stopped --stop-timeout 40 \
  -p 8377:8377 -v orbit-mem_data:/data \
  orbit-mem-server serve --listen 0.0.0.0:8377 --public-url http://192.168.0.10:8377
docker logs orbit-mem-server                          # 설정 링크
```

### Docker 명령의 구성 파일

`exec`, `stop`, `start`, `restart`, `logs`, `ps`는 `docker compose -p orbit-mem …`으로 적는다. `COMPOSE_FILE`을 적지 않았으면 구성 파일이 필요 없어 어느 설치에서나, 어느 폴더에서나 된다. 적었으면 이 명령들도 그 파일을 읽으니 절대 경로로 적는다.

`up`, `build`, `run`은 구성 파일을 읽고, 그 파일은 설치마다 다르다. 지금 서버가 쓰는 파일은 `CONFIG FILES` 칸에 나온다.

```bash
docker compose ls -a      # orbit-mem 줄을 본다
```

그 파일을 저장소 폴더의 터미널에 절대 경로로 한 번 적어 둔다. 상대 경로로 적으면 다른 폴더에서 백업 같은 명령이 `no such file or directory`로 실패한다. 예를 들어 IP로 설치했으면 `export COMPOSE_FILE="$PWD/deploy/compose.ip.yaml"`이다. 파일이 여럿이면(쉼표로 보인다) `export COMPOSE_FILE="$PWD/deploy/compose.ip.yaml:$PWD/deploy/compose.local.yaml"`처럼 `:`로 잇는다. 이 문서의 `docker compose up`, `build`, `run`에 `-f`가 없으면 여기에 적은 파일을 쓴다.

- 새 터미널을 열면 다시 적는다. 적지 않고 저장소 폴더에서 돌리면 그 명령은 아무것도 바꾸지 않고 `no configuration file provided`로 끝난다.
- `sudo`는 이 값을 넘기지 않는다. `sudo`로 Docker를 쓰면 `sudo -s`로 연 터미널에서 적고 돌린다.
- `orbit-mem` 줄이 없으면(서버를 새로 만드는 중) [직접 켜기](#직접-켜기)의 표에서 고른다.

### `docker run`으로 켠 서버

Compose 프로젝트가 없어 이 문서의 `docker compose` 명령이 듣지 않는다. 이렇게 바꿔 돌린다. 백업, 되살리기, `server.db` 바꾸기의 명령도 같다.

| 이 문서의 명령 | `docker run`으로 켰으면 |
| --- | --- |
| `docker compose -p orbit-mem logs` · `stop` · `start` · `restart` | `docker logs` · `stop` · `start` · `restart` |
| `docker compose -p orbit-mem exec` | `docker exec`. `-T`는 뺀다 |
| `docker compose run --rm --no-deps` | `docker run --rm -i -v orbit-mem_data:/data`. `-T`는 뺀다 |
| `docker compose build` | `docker build -f deploy/Dockerfile -t orbit-mem-server .` |
| `docker compose up -d` | [처음 켤 때의 `docker run` 명령](#직접-켜기) |

`up -d --build`는 `build`와 `up -d` 두 줄을 차례로 돌린다. `up -d` 자리에서 컨테이너가 이미 있으면 켤 때 준 옵션을 아래의 `docker inspect`로 적어 두고 `docker rm orbit-mem-server`를 먼저 한다. 그러지 않으면 이름이 겹쳐 `docker run`이 실패한다. 버전을 되돌리는 중에 이 실패를 지나쳐 `docker start`를 치면 지우지 않은 새 버전이 되살아난다.

```bash
docker logs orbit-mem-server        # 마지막에 나온 설정 링크를 쓴다
docker restart orbit-mem-server     # 닫힌 서버를 다시 켠다
docker exec -e ORBIT_LANG=ko orbit-mem-server orbit-mem-server user list
```

새 버전으로 올릴 때는 컨테이너를 새로 만든다. 데이터는 볼륨에 남지만 켤 때 준 옵션은 컨테이너와 함께 없어지니 먼저 적어 둔다.

```bash
git pull
docker inspect -f '{{json .Config.Cmd}} {{json .HostConfig.PortBindings}} {{json .HostConfig.Binds}} {{json .Config.Env}} {{.HostConfig.NetworkMode}}' orbit-mem-server
docker build -f deploy/Dockerfile -t orbit-mem-server .
docker stop -t 40 orbit-mem-server && docker rm orbit-mem-server
```

그다음 [처음 켤 때의 `docker run` 명령](#직접-켜기)을 적어 둔 옵션으로 돌린다. `-v`는 처음 것 그대로 준다. 네트워크를 더 붙였으면 다시 붙인다. 주소나 `serve` 옵션을 바꿀 때도 컨테이너를 지우고 새 값으로 다시 돌린다. 시간대는 `-e TZ=Asia/Seoul`로 준다.

### 서버 명령 돌리기

이 문서에서 `orbit-mem-server …`라고 쓴 명령은 설치한 방식에 따라 이렇게 돌린다.

```bash
# Docker
docker compose -p orbit-mem exec -e ORBIT_LANG=ko orbit-mem-server orbit-mem-server user list
# Docker 없이
sudo -u orbit-mem ORBIT_LANG=ko ORBIT_SERVER_DATA=/var/lib/orbit-mem-server orbit-mem-server user list
```

서버 명령의 답은 기본이 영어다. `ORBIT_LANG=ko`를 주면 한글로 나온다. Docker 없이 설치했으면 관리 명령을 서버와 같은 사용자로 돌린다. 다른 사용자(root 포함)로 돌리면 서버가 쓸 수 없는 파일이 생길 수 있다.

## 주소

링크와 화면의 주소는 `--public-url`로 준 것이다. 주지 않으면 전에 쓴 주소를 쓰고, 그것도 없으면 서버가 이 컴퓨터의 IP를 찾아 `http`로 만든다. IP를 찾지 못하면 `http://localhost:8377`이 되어 그 컴퓨터에서만 열린다.

| 주소 | 암호화 | claude.ai와 휴대폰 앱 |
| --- | --- | --- |
| `https://mem.example.com` | 앞의 웹 서버가 맡는다 | 된다(인터넷에서 닿을 때) |
| `http://192.168.0.10:8377` | 없다 | 안 된다 |
| `http://localhost:8377` | 필요 없다(컴퓨터 밖으로 나가지 않는다) | 안 된다 |

`http` 주소로 쓰면 비밀번호, 토큰(연결을 증명하는 값), 기억이 암호화되지 않고 지나간다. 사설 IP면 같은 와이파이나 회사망의 사람이, 공인 IP면 인터넷 경로에 있는 누구나 볼 수 있다. 집의 믿는 망 안에서만 쓸 때처럼 그 망의 모두를 믿을 수 있으면 괜찮다. 다만 그 주소로 연결한 노트북을 다른 망에 가져가면 같은 IP를 쓰는 다른 기계로 토큰이 갈 수 있다. 그래서 들고 다니는 컴퓨터, 공인 IP, 공용 와이파이, 모르는 사람이 함께 쓰는 망에서는 `https`를 쓴다. 서버는 막지 않고 첫 설정과 로그인 화면에서 알린다.

인증서는 `orbit-mem-server`가 받지도 새로 고치지도 않는다. 앞의 웹 서버가 맡는다. 함께 주는 Caddy 구성이나 [자기 웹 서버](#웹-서버가-이미-있을-때)를 쓴다.

`http` 주소로 돌 때 서버는 그 주소로 온 요청만 받는다. 다른 IP나 이름으로 열면 421 오류가 난다. IP는 바뀌지 않게 고정해 둔다. Docker로 설치했으면 바뀐 IP를 주어 `start.sh`를 다시 돌린다. 서버가 스스로 찾은 IP로 돌 때는 바뀐 IP로 켜지고 기록에 알린다.

### 주소 바꾸기

도메인 없이 쓰다가 도메인을 붙일 때도 이 순서다. 계정, 기억, 연결은 서버에 그대로 있다.

1. [`compose.local.yaml`](#연결할-수-있는-앱-정하기)이 있으면 그 파일의 `--public-url`부터 새 주소에 맞게 고친다. 옛 주소의 변수(`${ORBIT_IP}`나 `${ORBIT_DOMAIN}`)가 비면 서버가 되풀이해 죽고, 주소를 글자로 적었으면 옛 주소로 켜진다. 그다음 서버의 주소를 바꾼다.
   - `start.sh`로 설치했으면 `sh deploy/start.sh mem.example.com`이다.
   - 직접 켰으면 `deploy/.env`와 [`COMPOSE_FILE`](#docker-명령의-구성-파일)을 [직접 켜기](#직접-켜기)의 표대로 바꿔 `docker compose up -d`를 돌린다. `compose.local.yaml`이 있으면 `COMPOSE_FILE`에 함께 적는다. 빼면 `--no-apps`로 닫은 `/mcp`가 다시 열린다. Caddy를 함께 띄웠다가 IP 구성이나 웹 서버 뒤 구성으로 바꾸면 `up -d --remove-orphans`로 돌린다. 붙이지 않으면 Caddy가 남아 80·443번 포트를 계속 쓴다.
   - systemd면 `ExecStart`의 `--public-url`을 바꾸고 다시 시작한다.
2. 연결한 컴퓨터마다 `orbit-mem login <새 주소>`를 돌린다. 컴퓨터는 0.29.0 이상이어야 한다.
3. claude.ai 커넥터와 `claude mcp add`로 더한 연결은 지우고 새 주소로 다시 더한다. 브라우저는 다시 로그인한다.

`orbit-mem login`은 새 주소의 서버가 이 컴퓨터의 연결을 알 때만 주소를 옮긴다. 고른 것과 받아 둔 사본은 그대로다. 모르는 서버면 아무것도 바뀌지 않는다.

새 주소가 맞는지 꼭 확인한다. 서버를 흉내 낸 주소의 화면에 비밀번호를 넣으면 막을 방법이 없다.

`http`로 쓰다가 도메인을 붙였으면 비밀번호를 새로 정하기를 권한다. 암호화되지 않고 지나간 것은 누가 보았을 수 있다. 같은 까닭으로 옛 주소에 더했던 앱 연결은 [「연결 관리」](#바꾸고-끊기)에서 해제한다.

## 가입과 관리자

관리자는 첫 계정이다. 서버에서 `user admin <이름> on`으로 더 정할 수 있다. 관리자로 로그인하면 「사용자」와 「설정」 화면이 더 보인다. 관리자가 아닌 사람에게 두 화면은 없는 화면(404)이다. 웹에서는 계정을 지우거나 관리자를 정할 수 없다. 서버의 명령으로만 한다.

### 가입 방식

| 화면의 이름 | `signup` 명령 | 되는 일 |
| --- | --- | --- |
| 가입 받지 않음(처음 값) | `closed` | 관리자가 계정을 만들고 비밀번호 링크를 전한다 |
| 가입 요청 | `request` | 로그인 화면에서 요청하고, 관리자가 승인하면 쓴다 |
| 바로 가입 | `open` | 주소를 아는 사람은 누구나 가입해 바로 쓰고, 서버의 저장 공간을 쓴다 |

「설정」 화면에서 고르고 「저장」을 누르거나 서버에서 `orbit-mem-server signup request`처럼 바꾼다. 다음 요청부터 적용된다. 「설정」 화면을 연 사이에 내가 고친 칸이 다른 곳에서도 다른 값으로 바뀌었으면, 화면은 아무것도 저장하지 않고 지금 값을 보인다. 그 값을 보고 다시 저장한다. 쓰는 관리자가 없는 서버는 방식이 무엇이든 가입을 받지 않는다.

앱이나 컴퓨터를 연결하는 화면에서 가입한 사람은 가입을 마친 뒤(요청이면 승인된 뒤) 연결을 처음부터 다시 한다.

### 가입 요청 처리하기

- 가입하는 사람은 아이디와 비밀번호를 정하고, 「관리자에게 남길 말」에 누구인지 100자까지 적을 수 있다.
- 대기 중인 요청이 있으면 관리자의 메뉴 「사용자」에 건수가 보인다. 「사용자」 화면에서 「승인」이나 「거절」을 누른다. 여러 건은 「모두 거절」로 한꺼번에 거절한다. 거절은 확인 화면에서 한 번 더 누른다.
- 승인을 알리는 메일은 가지 않는다. 화면이 알려 주는 대로 승인한 뒤 직접 알린다. 승인 전에 로그인하면, 비밀번호가 맞을 때 「승인을 기다리고 있습니다」가 나온다.
- 거절한 요청은 지워지고 같은 아이디로 다시 요청할 수 있다. 30일 동안 처리하지 않은 요청도 지워진다.

### 사용자 추가와 비밀번호 링크

「사용자」 화면에서 「사용자 추가」를 누르고 아이디를 적은 뒤 다시 「사용자 추가」를 누르면 비밀번호 링크가 나온다. 그 사람에게 직접 보낸다. 화면을 벗어나면 다시 볼 수 없다. 이미 있는 아이디면 「이미 쓰는 아이디입니다」와 함께 그 계정의 관리 화면을 여는 링크가 나온다. 계정 하나의 화면은 「사용자」 목록에서 그 계정의 「관리」를 눌러 연다. 이미 있는 계정의 링크는 그 화면의 「링크 만들기」로 만든다. 내 비밀번호를 다시 묻는다. 다른 관리자, 중지한 계정, 승인 대기 계정에는 만들 수 없다.

서버에서도 만든다.

```bash
orbit-mem-server user add 민지
orbit-mem-server user password 민지
```

- 비밀번호 링크를 가진 사람은 누구나 그 계정의 비밀번호를 정하고 기억을 볼 수 있다. 그 계정의 주인에게만 보낸다.
- `user add`는 [연결 코드](#연결-코드로-연결)도 함께 보인다. 로그인으로 연결할 것이면 쓰지 않아도 된다.
- `user password`는 비밀번호 링크와 기한을 보인다. 코드를 손으로 넣는 화면은 없다. 서버의 주소를 모르면 링크 대신 서버 주소 뒤에 붙여 열 `/password?code=…`를 보인다. 서버가 화면 없이(`--public-url none`) 돌면 비밀번호 화면이 없으니, [주소](#주소)를 주어 다시 켠 뒤에 연다.
- 링크는 한 번만 쓴다. 비밀번호를 정한 적이 없는 계정은 24시간, 있는 계정은 30분 동안이다. 새로 만들면 앞의 것은 끝난다. 열어 보기만 해서는 닳지 않는다.
- 비밀번호를 정하면 그 계정의 웹 로그인이 모두 끝나고 로그인 대기도 풀린다.
- 비밀번호를 정할 때 「모든 연결 해제」를 고르면 연결한 컴퓨터와 앱이 모두 끊긴다. 고르지 않으면 그대로 쓴다.

### 비밀번호

8자 이상 128자 이하다. 아이디와 같은 것과 `12345678`처럼 흔한 것은 받지 않는다.

- 바꾸기: 로그인해 「내 계정」에서 지금 비밀번호와 새 비밀번호를 넣고 「비밀번호 바꾸기」를 누른다. 다른 브라우저의 로그인은 끝나고 컴퓨터와 앱의 연결은 남는다.
- 잊었을 때: 관리자에게 비밀번호 링크를 받는다.
- 관리자가 잊었을 때: 서버에서 `orbit-mem-server user password <이름>`을 돌려 나온 링크를 연다. 다른 관리자도 웹에서는 만들어 줄 수 없다.

### 중지와 지우기

계정의 화면에서 「중지」를 누르고 확인 화면에서 한 번 더 누르거나, 서버에서 `user disable <이름>`을 돌린다. 다음 요청부터 웹, 컴퓨터, 앱이 모두 막힌다. 기억은 남는다. 「다시 사용」(`user enable`)을 하면 컴퓨터와 앱의 연결이 이어지고, 웹은 다시 로그인한다. 자기 자신은 웹에서 멈출 수 없다.

계정을 완전히 지우려면 중지한 뒤 서버에서 `user delete <이름>`을 돌린다. 이름을 다시 입력해야 지운다(`--yes`는 묻지 않는다). 되돌릴 수 없다. 계정과 기억이 지워지고, 계정 DB의 하루 사본에는 기본 14일까지 이름이 남는다. 올리기 전 사본(`before-accounts-*`)은 저절로 지워지지 않으니, 명령이 알려 주는 파일이 필요 없으면 직접 지운다.

마지막 관리자는 멈추거나, 관리자에서 빼거나, 지울 수 없다.

### 누가 무엇을 보나

- 「사용자」 화면은 계정마다 아이디, 상태, 연결 수, 쓴 용량을 보인다. 남의 기억을 보는 화면은 없다.
- 다만 관리자는 관리자가 아닌 계정의 비밀번호 링크를 만들 수 있고, 그 링크로 비밀번호를 새로 정하면 그 계정으로 들어가 기억을 볼 수 있다.
- 서버를 돌리는 사람은 모든 계정의 기억을 읽을 수 있다. 서버 안의 기억은 암호화되어 있지 않다. 믿는 사람의 서버만 쓴다.
- 비밀 값이 들어 있는 글은 컴퓨터가 보내기 전에 거절하고 서버도 거절한다.
- 대화의 활동 기록은 서버로 가지 않는다.
- 서버 기록에는 요청한 길, 상태, 연결 id, 걸린 시간과 서버의 오류가 남는다. 기억의 글, 비밀번호, 토큰, 코드는 남기지 않는다. 예외는 첫 설정 링크를 보이는 줄이다. 기록의 시각은 UTC다.

## 컴퓨터 연결

### 로그인으로 연결

연결할 컴퓨터에서 돌린다. 주소는 서버의 주소 그대로다. 앞을 적지 않으면 `https://`로 본다.

```bash
orbit-mem login https://mem.example.com
orbit-mem login http://192.168.0.10:8377      # 도메인이 없는 서버
```

자기 컴퓨터가 아닌 `http` 주소면 암호화되지 않는다고 알리고 계속할지 묻는다. 사람이 연 터미널이 아니면(스크립트, AI 도구) `--allow-http`를 붙여야 한다. `connect`도 같다.

1. 브라우저가 열린다. 아이디(계정 이름)와 비밀번호를 넣는다.
2. 연결 이름을 확인하고 권한을 고른다. 이 계정에 연결이 하나도 없으면 「읽기·쓰기」가, 그 밖에는 「읽기 전용」이 골라져 있다.
3. 「허용」을 누르고 터미널로 돌아간다. 컴퓨터가 서버의 기억을 받는다.
4. 터미널에서 [무엇을 서버에 둘지](#클라우드에-둘-것-고르기) 고른다.

터미널은 10분 동안 기다린다. 「허용」을 누른 뒤에는 5분 안에 마쳐야 한다. 새 연결의 이름은 `--name`으로도 정한다.

### 브라우저가 없는 컴퓨터

SSH로 접속했거나 화면이 없는 Linux에서는 브라우저를 열지 않고 주소만 보인다. 브라우저를 직접 고르고 싶으면 `--no-browser`를 붙인다.

```bash
orbit-mem login https://mem.example.com --no-browser
```

1. 보이는 주소를 다른 기기의 브라우저에서 열고, 로그인해 「허용」을 누른다.
2. 브라우저가 `http://127.0.0.1:…`로 넘어가며 「열 수 없음」 화면을 낸다. 그 주소는 연결하려는 컴퓨터 자신을 가리키기 때문이다.
3. 주소 창의 주소 전체를 복사해 터미널에 붙여 넣고 Enter를 누른다. 이 주소에는 로그인 코드가 있으니 남에게 보내지 않는다.

붙여 넣기는 사람이 직접 연 터미널에서만 된다. 스크립트나 AI 도구가 명령을 돌려 입력을 넣을 수 없는 곳에서는, 같은 컴퓨터의 브라우저로 열어야만 끝난다. 그것도 안 되면 연결 코드를 쓴다.

### 다시 로그인해 권한 바꾸기

연결한 컴퓨터에서 `orbit-mem login`을 주소 없이 다시 돌리면 같은 서버에 다시 로그인한다. 화면에서 권한을 새로 고를 수 있다. 연결, 클라우드에 두기로 고른 것, 받아 둔 사본은 그대로다. 끊긴 연결도 같은 계정으로 로그인하면 같은 연결로 되살아난다. 이때는 「읽기 전용」이 골라져 있다.

서버의 주소가 바뀌었으면 [주소 바꾸기](#주소-바꾸기)를 본다. 다른 계정이나 다른 서버에 붙으려면 먼저 `orbit-mem disconnect`를 한다.

### 연결 코드로 연결

브라우저 로그인 없이 한 번만 쓰는 코드로도 연결한다. 코드는 10분 동안 쓸 수 있다. 서버나, 읽기·쓰기로 이미 연결한 컴퓨터에서 만든다.

```bash
orbit-mem-server user code 민지                 # 서버에서. 읽기 전용은 --read-only
orbit-mem cloud code                            # 연결한 컴퓨터에서. 읽기 전용은 --read-only
orbit-mem connect https://mem.example.com       # 새 컴퓨터에서. 코드를 물으면 넣는다
```

권한은 코드를 만들 때 정한다. 아무것도 붙이지 않으면 읽기·쓰기다.

### 클라우드에 둘 것 고르기

연결만으로는 어떤 기억도 서버로 가지 않는다. 각 컴퓨터에서 그 컴퓨터가 클라우드에 저장할 것을 고른다.

`login`이나 `connect`가 끝나면, 사람이 연 터미널이고 읽기·쓰기 연결이고 아직 고른 것이 없을 때 묻는다.

```
연결했습니다. 무엇을 서버에 둘까요?
  1) 모든 기억: 지금 있는 1,731개와 앞으로 생기는 것
  2) 이 폴더의 제품만: orbit-mem 70개와 앞으로 생기는 것
  3) 나중에 고르기
고르세요 [3]:
```

1은 한 번 더 확인한다. 1과 2는 아래의 `cloud add`와 `cloud push`를 이어서 한다. Enter나 3은 아무것도 보내지 않는다. 제품을 모르는 폴더에서는 2가 저장소가 되고, 저장소도 없으면 2는 없다. 읽기 전용 연결이면 묻지 않고, 이 컴퓨터의 기억이 서버로 가지 않는다고 알린다.

나중에는 명령으로 고른다.

```bash
orbit-mem cloud add                # 이 폴더의 저장소
orbit-mem cloud add product:orbit  # 제품 하나
orbit-mem cloud add --personal     # 모든 일에 적용되는 기억
orbit-mem cloud push --dry-run     # 이미 있던 기억 가운데 옮길 것 보기
orbit-mem cloud push               # 옮기기
orbit-mem cloud status             # 연결, 권한, 고른 것, 마지막으로 받은 때
```

- 클라우드의 기억은 읽기용 사본으로 컴퓨터에 받아 둔다. 그래서 서버가 꺼져 있어도 회상(AI가 일하는 중에 기억을 떠올리는 것)은 된다.
- 서버에 닿지 않아도 클라우드에 둘 기억을 저장하고 고친다. 이 컴퓨터에 적어 두었다가 이어지면 올린다([서버에 닿지 않을 때](#서버에-닿지-않을-때)).
- 연결하기 전에 켜 둔 AI 세션은 새로 연다.
- `cloud push`는 보내기 전에 옮길 크기를 서버의 [남은 용량](#계정-수와-저장-용량)과 견준다. 넘으면 하나도 보내지 않는다.
- 비밀값이나 저장할 수 없는 글이 든 기억은 `cloud push`가 올리지 않고 이 컴퓨터에 남긴다. `cloud status`는 그 수를 옮길 수 있는 것과 따로 말하고, `cloud push --dry-run`은 어느 기억의 어느 칸인지 보인다(비밀값 자체는 가린다). 제목, 본문, 태그, 별칭에 있으면 그 글을 뺀 뒤 옮길 수 있다. 주제나 출처에 있으면 고칠 수 없어 이 컴퓨터에 남는다. `cloud status --json`의 `unpushed`는 둘을 합한 수, `unpushable`은 올리지 못하는 수, `unpushableWhy`는 그 수를 까닭별로 나눈 것이다.
- 서버에 제목이 같은 기억이나 글이 다른 같은 기억이 있거나, 서버에서 영구 삭제한 기억도 이 컴퓨터에 남는다. `cloud status`는 그 뒤로 옮길 수 있는 수에서 빼고 까닭별로 말한다. 그 기억을 고치거나 `cloud push`를 다시 돌리면 새로 정한다.
- `cloud push`는 기다리는 저장을 먼저 보낸다. 서버는 답하는데 어떤 저장이 계속 실패하면, 그 저장과 제목·주제·상시 핵심의 자리가 겹치는 기억과 거기 이어진 기억만 이 컴퓨터에 남기고 나머지를 옮긴다. 서버에 닿지 않거나, 배우는 정리의 줄이 기다려 겹치는지 알 수 없으면 하나도 옮기지 않는다.

## claude.ai와 휴대폰 앱

claude.ai는 원격 MCP(AI 앱이 바깥의 도구를 쓰는 표준 방식)로 붙는다. claude.ai에서는 이런 연결 설정을 커넥터라고 부른다. 주소는 `https://mem.example.com/mcp`다. [`http` 주소의 서버에는 붙지 않는다](#주소). 앱은 서버에 있는 기억만 본다. 컴퓨터에만 있는 기억은 `cloud add`와 `cloud push`로 먼저 올린다.

1. claude.ai의 설정의 커넥터에서 사용자 지정 커넥터 추가를 고르고 위 주소를 넣는다. 조직 요금제에서는 조직 관리자가 더해야 할 수 있다.
2. 열리는 화면에서 로그인하고, 연결 이름과 권한을 고른다.
3. 휴대폰 앱에서는 웹에서 더한 커넥터를 쓴다.

공개한 서버에 claude.ai를 붙이는 것은 아직 시험하지 않았다.

### Claude Code

orbit-mem을 설치하지 않은 컴퓨터의 Claude Code는 같은 주소로 붙일 수 있다. orbit-mem을 설치해 연결한 컴퓨터에는 필요 없다.

```bash
claude mcp add --transport http --scope user orbit-mem https://mem.example.com/mcp
```

`--scope user`는 모든 프로젝트에서 쓰게 한다. 그다음 Claude Code에서 `/mcp`를 열어 로그인한다. 공개한 서버에 붙이는 것은 아직 시험하지 않았다.

### 앱이 할 수 있는 일

| 할 일 | 읽기 전용 | 읽기·쓰기 |
| --- | --- | --- |
| 기억 찾기, 읽기 | 된다 | 된다 |
| 저장, 고침, 치우기, 되돌리기 | 안 된다 | 된다 |
| 영구 삭제, 활동 기록 보기, 연결 관리 | 안 된다 | 안 된다 |

- 앱은 그 계정의 서버에 있는 기억을 모두 본다. 제품이나 저장소별로 가려 보이게 할 수 없다.
- 상시 핵심(늘 지키는 기억)과 도구에 묶인 기억(AI가 그 도구를 쓰기 직전에 떠올리는 기억)은 바꿀 수 없다. 다른 기억과 잇거나 끊는 것만 된다. 기억을 상시 핵심으로 올리지도 못한다.
- 앱이 쓴 것은 AI가 쓴 것으로 남는다. 사용자가 한 말에서 온 기억을 앱이 고쳐도 AI가 쓴 것이 된다.
- 저장할 때는 무엇에 적용되는 기억인지 밝혀야 한다. 모든 일이거나, 계정의 기억에 이미 있는 제품·저장소 이름이어야 한다. 새 제품은 컴퓨터에서 시작한다.
- 권한을 바꾼 뒤에는 커넥터를 다시 연결해야 앱의 도구 목록이 바뀔 수 있다.

### 연결할 수 있는 앱 정하기

서버는 목록에 있는 앱만 연결해 준다. 처음부터 있는 것은 claude.ai, Claude Code, `orbit-mem login`이다. `serve`에 다음을 붙여 바꾼다.

| 옵션 | 하는 일 |
| --- | --- |
| `--app <주소>` | 앱 정보(앱이 자기를 설명하는 문서)의 https 주소로 앱을 더한다 |
| `--app-id <이름>=<돌아갈 주소>` | 앱 정보 주소가 없는 앱을 더한다. 주소는 https이거나 자기 컴퓨터의 http다 |
| `--no-apps` | 앱 연결을 닫는다. `/mcp`가 없어진다. 컴퓨터의 연결과 로그인은 그대로다 |

`--app-id`의 이름은 앱에 입력하는 클라이언트 id다. 영문자나 숫자로 시작하고 영문자, 숫자, `.` `_` `~` `-`만 쓴다. 다른 글자가 있거나 `orbit-mem-cli`(컴퓨터 로그인이 쓰는 이름)이면 서버가 시작하지 않는다.

systemd에서는 `sudo systemctl edit`의 `ExecStart` 줄에, [`docker run`](#docker-run으로-켠-서버)에서는 명령 끝에 붙인다. Compose에서는 `deploy/compose.local.yaml` 파일을 만들어 명령 전체를 다시 적는다. 아래는 앱 연결을 닫는 예다.

```yaml
services:
  orbit-mem-server:
    command: ["serve", "--listen", "0.0.0.0:8377", "--public-url", "https://${ORBIT_DOMAIN}", "--no-apps"]
```

IP로 쓰는 서버는 `"https://${ORBIT_DOMAIN}"` 자리에 `"http://${ORBIT_IP}:8377"`을 적는다. `start.sh`는 `compose.local.yaml`이 있으면 함께 붙인다. 직접 돌릴 때는 [`COMPOSE_FILE`](#docker-명령의-구성-파일)의 끝에 `:$PWD/deploy/compose.local.yaml`을 더하고 돌린다.

```bash
docker compose up -d
```

그 뒤의 `up`에도 이 파일이 들어가야 한다. 빼면 원래 명령으로 돌아간다.

## 권한 바꾸기와 연결 끊기

### 읽기 전용 연결

읽기 전용 연결은 서버의 기억과 계정을 바꾸지 못한다. 자기 연결을 끊는 것만 된다. 서버가 막는다.

읽기 전용 컴퓨터에서는 이렇게 된다.

- 찾기와 회상은 같다.
- 새 기억은 그 컴퓨터에만 저장한다. 저장의 답에 「이 연결은 읽기 전용이라 이 기기에만 저장했습니다」가 붙는다.
- 클라우드의 기억을 고치거나 지우면 「이 연결은 읽기 전용이라 바꾸지 않았습니다」는 오류가 난다. 컴퓨터에도 쓰지 않는다. `cloud add`, `cloud push`, `cloud code`도 같다. 예외는 [아직 보내지 않은 새 기억](#서버에-닿지-않을-때)의 고침과 치우기다. 보낼 목록에 받는다.
- `cloud devices`는 「읽기 전용 연결은 기기 목록을 볼 수 없습니다」로 끝난다. 갈라진 글을 쓴 다른 연결도 이름이 아니라 id로 보인다.
- 클라우드에 두기로 고른 것은 남는다. 그동안 컴퓨터에 쌓인 기억은 자동으로 올라가지 않는다. `cloud status`가 개수를 보인다. 읽기·쓰기가 된 뒤 `cloud push`로 올린다.

### 바꾸고 끊기

`https://mem.example.com`에 로그인하면 「연결 관리」가 열린다. 연결마다 이름, 종류, 권한, 최근 사용이 있다. 줄에서 「읽기 전용」이나 「읽기·쓰기」를 눌러 권한을 바꾸고, 「연결 해제」로 끊는다. 읽기·쓰기로 올릴 때는 비밀번호를 다시 묻는다. 로그인은 12시간 남고, 화면에서 로그아웃할 수 있다.

명령으로도 한다. `<연결 id>`는 `device list`에 나온다.

```bash
orbit-mem-server device list 민지
orbit-mem-server device access 민지 <연결 id> read    # 또는 write
orbit-mem-server device revoke 민지 <연결 id>
orbit-mem cloud devices                               # 읽기·쓰기인 컴퓨터에서
orbit-mem cloud devices revoke <연결 id>              # 다른 연결을 끊는다
```

바꾸거나 끊은 것은 서버에서 그 연결의 다음 요청부터 적용된다. 컴퓨터는 서버의 답을 받아야 새 권한을 안다.

읽기 전용이라고 알고 있는 컴퓨터는 저장하거나 서버의 것을 바꿀 때 서버에 권한을 다시 확인한다. 그래서 읽기·쓰기로 올리면 다음 저장부터 고른 것의 새 기억이 서버로 간다. 찾기와 회상은 묻지 않는다.

서버에 닿지 않으면 마지막으로 안 권한을 따른다. 서버에 닿지 않는 것을 이미 알면 묻지 않는다. 그렇지 않으면 저장은 답을 2초까지 기다린다. 2초 안에 답이 없었으면 1분 동안의 저장은 다시 묻지 않는다. 그래서 네트워크가 없어도 저장마다 느려지지 않는다. `cloud add`처럼 사람이 돌린 명령은 30초까지 기다린다.

끊긴 컴퓨터는 이렇게 된다.

- 훅을 실행하는 호스트(Claude Code, Codex)는 세션을 시작할 때 서버가 거절했다는 알림을 보여 준다. `orbit-mem inject session-start`를 쓰는 호스트에는 이 알림이 없다. 어느 호스트에서든 `orbit-mem cloud status`로 확인할 수 있다.
- 서버에 닿을 때 클라우드에 둘 기억을 저장하거나 클라우드의 기억을 고치면 끊겼다는 오류가 난다. 컴퓨터에도 저장하지 않는다. 읽기 전용이었던 컴퓨터도 같다.
- 끊기기 전부터 기다리던 저장은 보낼 목록에 남는다. 같은 계정으로 다시 로그인하면 보낸다.
- 받아 둔 사본은 지워지지 않는다. 그 컴퓨터는 그 기억을 계속 읽는다. 서버에서 지울 방법은 없다.

컴퓨터 쪽에서 스스로 끊으려면 `orbit-mem disconnect`를 쓴다. `--keep`은 클라우드의 기억을 컴퓨터로 가져오고, `--drop`은 받아 둔 사본을 지운다. 서버의 기억은 남는다.

서버에 없는 저장(보내지 못한 것과 받지 않은 것)이 있으면 먼저 보내 본다. 그래도 남으면 아무것도 바꾸지 않고 건수와 두 길을 알린다. `--drop`만으로는 버리지 않는다.

```
$ orbit-mem disconnect --drop
orbit-mem disconnect: 서버에 없는 것(보내지 못한 저장 3건)이 있어 아무것도 바꾸지 않았습니다. 무엇인지는 orbit-mem cloud waiting으로 봅니다. 이 기기에 남기고 끊으려면 orbit-mem disconnect --keep, 버리고 끊으려면 orbit-mem disconnect --drop --unsent
```

- `orbit-mem disconnect --keep`은 못 보낸 저장의 글까지 이 컴퓨터의 기억으로 가져온 뒤 끊는다. 바꾸기 전 사본 `before-keep-*`를 남긴다.
- 그대로 옮기지 못한 것은 `backups/unsent-<날짜>-<시각>.md`에 적고 자리를 알린다. 예를 들면 서버가 받지 않은 저장이 하려던 대체와 잇기, 남의 글이 이겨서 밀린 이 컴퓨터의 글이다. 파일을 쓰지 못하면 끊지 않는다.
- `orbit-mem disconnect --drop --unsent`는 못 보낸 것을 버리고 끊는다. `--unsent`는 `--drop`과 함께만 쓴다.
- `login`과 `connect`는 못 보낸 것이 있으면 다른 서버나 계정으로 바꾸지 않는다. 같은 계정으로 다시 로그인하거나 같은 서버의 새 주소로 옮기면 이어서 보낸다.

## 서버에 닿지 않을 때

서버에 닿지 않아도 저장, 고치기, 치우기, 되돌리기가 된다. 이 컴퓨터의 「보낼 목록」에 적고 바로 찾고 읽는다. 서버에 이어지면 쓴 차례로 보내며, 한 쓰기는 한 번만 적용된다.

```mermaid
flowchart TD
  A[AI가 저장하거나 고친다] --> C[이 컴퓨터의 보낼 목록에 적는다]
  C --> D{서버가 3초 안에 답하나}
  D -- 받았다 --> E[사본에 반영하고 목록에서 뺀다]
  D -- 거절했다 --> F[목록에서 빼고 오류로 알린다]
  D -- 닿지 않는다 --> G[아직 보내지 않음. 이 컴퓨터에서는 보인다]
  G --> H[이어지면 차례대로 보낸다]
```

닿지 않는다고 보는 때는 연결이 안 되거나, 3초 안에 답이 없거나, orbit-mem 서버의 답으로 알아볼 수 없을 때다. 앞에 둔 웹 서버의 5xx와 404, 카페나 비행기의 로그인 화면으로 넘기는 답이 여기에 든다. 주소가 틀렸다는 답(421), 요청이 너무 많다는 답도 같다. 닿지 않는 것을 안 뒤 1분 동안은 기다리지 않고 바로 적는다.

서버 안의 오류와, 저장의 본문이 끝까지 오지 않았다는 답(408), 앞의 웹 서버가 본문이 크다고 막은 답(413)은 서로 다른 저장 둘이 잇달아 겪을 때만 닿지 않는 것으로 본다. 한 저장에서만 나면 그 저장만 1분마다 다시 보내고, 다른 저장은 바로 서버로 보낸다. `cloud status`와 `cloud sync`가 남은 까닭을 말한다.

서버가 까닭을 대고 거절한 것(틀린 값, 비밀 값, 용량 부족)은 닿지 않은 것이 아니다. 오류로 알리고 남기지 않는다. 연결이 해제됐다는 답도 오류다.

### 되는 일과 안 되는 일

| 하는 일 | 닿지 않는 동안 |
| --- | --- |
| 새 기억 저장, 고치기, 치우기 | 된다 |
| 상시 핵심에 올리고 내리기, 재검토 확인, 잇고 떼기 | 된다 |
| 되돌리기, 앞 버전으로 되살리기 | 된다 |
| 찾기, 읽기, 회상 | 된다 |
| 완전히 지우기(`forget`) | 서버에 없는 것이 분명한 새 기억만 된다 |
| 이 컴퓨터의 기억을 서버로 옮기기(`cloud push`), 연결 코드, 연결 목록 | 안 된다 |
| 배우는 정리의 시작 | 서버의 기억을 고칠 수 있는 컴퓨터는 안 된다. 이어진 뒤에 읽지 않은 세션부터 한다 |

한 번도 기억을 받은 적 없는 컴퓨터는 무엇을 고치는지 알 수 없다. 이때 닿지 않으면 저장은 오류다.

AI에게 주는 저장의 답에는 `unsent` 칸이 붙는다.

```
"unsent": "아직 서버에 올리지 않았습니다. 이 컴퓨터에서는 바로 쓸 수 있고, 다른 컴퓨터에서는 아직 보이지 않습니다. 서버에 이어지면 저절로 올리니 같은 것을 다시 저장하거나 고치지 마세요."
```

`memory_find`와 `memory_get`의 기억에는 `"unsent": true`가 붙는다. `why`, `history`, `ledger`, `export --cloud`는 「아직 보내지 않음」을 붙인다. 다른 컴퓨터, claude.ai, 휴대폰 앱에는 보낸 뒤에 보인다.

### 어디에 보관하나

`ORBIT_HOME/cloud/`에 두며 본인만 읽는다.

| 파일 | 내용 |
| --- | --- |
| `waiting.db` | 보낼 목록. 서버가 받았다고 답하고 사본에 들어온 뒤에 뺀다 |
| `ahead-<번호>.db`, `ahead.json` | 사본에 기다리는 쓰기를 미리 적용한 파일과 그 가리킴. 기다리는 것이 있을 때 여기서 읽는다 |
| `memory.db` | 사본. 서버의 기억만 담는다 |

`orbit-mem backup`은 못 보낸 것이 있으면 목록도 `backups/waiting.sqlite`로 복사한다. 하나만 두고 덮어쓴다.

### 언제 보내나

- 쓰기 바로 뒤.
- 훅이 띄우는 받기(1분 간격).
- `orbit-mem cloud sync`를 돌릴 때. 보낸 뒤에 받는다.
- 목록이 비지 않았으면 떠 있는 orbit-mem 도구 서버(MCP)가 1분마다.

AI 앱이 하나도 열려 있지 않고 명령도 돌리지 않으면 보내지 않는다.

```
$ orbit-mem cloud status
http://127.0.0.1:47813에 연결됨. 이 기기: 노트북 (d-d2366c7791d7)
사본에 지금 값인 기억 3개, 마지막으로 받은 때 2027-01-01 11:01
권한: 읽기·쓰기
클라우드에 저장하는 새 기억: 모든 일에 적용되는 기억. 나머지는 이 기기에만 저장합니다
서버에 닿지 않습니다. 마지막으로 닿은 때 2027-01-01 11:01
보내지 못한 저장 3건. 보기: orbit-mem cloud waiting

$ orbit-mem cloud waiting
4  2027-01-01 11:01  보내기 전  저장 「새 결정」
5  2027-01-01 11:01  보내기 전  고침 「배포 시간」
6  2027-01-01 11:01  보내기 전  치움 「옛 포트 번호」
```

- `orbit-mem cloud waiting <번호>`는 글 전체를 보인다. 받지 않은 것은 까닭도 보인다. 번호는 다시 쓰지 않는다.
- `cloud status --json`에는 `away`, `lastReached`, `waiting`, `refused`, `split`, `noWrites`가 있다. 0이거나 거짓이면 빠진다.
- `cloud sync`는 「보낸 저장 3건」처럼 보낸 수와 남은 수를 말한다. 남은 것이 있으면 까닭도 한 줄로 말한다.
- 세션을 시작할 때는 10분 넘게 못 보낸 것이 있으면 「orbit-mem 클라우드: 서버에 보내지 못한 저장 N건(가장 오래된 것 …)」 한 줄이 나온다.
- 기다리는 것을 물리려면 `orbit-mem revert <변경 id>`로 되돌린다.
- 하루 넘게 못 보낸 것과 받지 않은 것은 `orbit-mem doctor`가 문제로 보인다.

### 서버가 받지 않았을 때

보낼 때 서버가 끝내 거절하면 그 줄은 「받지 않음」이 된다. 거절된 새 기억을 다루는 뒤의 줄도 함께 받지 않음이 된다.

- 다음 세션을 시작할 때 한 번 알린다. 3건까지 글 제목과 까닭을 말하고 나머지는 건수만 말한다.
- `orbit-mem cloud waiting <번호>`로 글과 까닭을 읽는다. 까닭을 풀었으면 `orbit-mem cloud waiting retry`로 다시 보낸다.
- 30일이 지나면 지운다.

용량이 모자라 못 받은 것은 다르다. 그 줄과 같은 기억을 다루는 뒤의 줄만 남아 기다리고, 나머지는 계속 간다. 자리가 나면 보낸다. 배우는 정리의 줄은 지금 보낼 수 있는 저장이 없을 때 간다. 기다리는 저장과 같은 기억을 다루면 그 뒤에 선다. 다른 줄은 가는데 한 줄만 하루 넘게 서버 안의 오류를 내거나, 본문이 잘리거나, 앞의 웹 서버의 본문 크기 제한에 막히면 그 줄은 받지 않음이 된다. 서버가 쓰기를 하나도 받지 못하는 동안은 세지 않는다.

### 두 컴퓨터가 같은 기억을 고쳤을 때

두 컴퓨터가 서로의 변경을 못 본 채 같은 기억을 바꾸면 서버가 값마다 정한다. 「나중」은 글을 쓴 때로 견주며, 컴퓨터의 시계가 틀려도 서버 시각으로 바꿔 견준다. 두 컴퓨터 가운데 어느 쪽이 먼저 보내든 결과는 같다.

| 한쪽과 다른 쪽이 한 일 | 결과 |
| --- | --- |
| 한쪽만 바꾼 값(글, 태그 등) | 바꾼 쪽. 한쪽은 글, 한쪽은 태그를 고쳤으면 둘 다 적용한다 |
| 둘 다 제목이나 본문을 고침 | 나중 글이 현재값. 밀린 글은 이력에 남고 「갈라짐」으로 표시한다. 띄어쓰기만 다르면 같은 글이다 |
| 둘 다 태그, 별칭, 도구를 고침 | 더한 것과 뺀 것을 모두 반영한다 |
| 둘 다 종류·적용 대상·주제 가운데 무엇이든 고침 | 나중에 바꾼 쪽. 이 셋은 한 묶음이라 한쪽은 종류만, 다른 쪽은 주제만 고쳤어도 나중 쪽의 셋을 따른다 |
| 둘 다 재검토 주기·보존·만료일 가운데 무엇이든 고침 | 나중에 바꾼 쪽. 이 셋도 한 묶음이다 |
| 상시 핵심에 올림·내림 | 바꾼 값을 적용한다. 핵심이 가득 차면 올리지 않고 알린다 |
| 재검토 확인 | 확인한 글이 남는 글일 때만 센다 |
| 잇기·떼기 | 나중 쪽 |
| 치움과 글 고침 | 나중 쪽. 치움이 나중이면 고친 글은 이력에 남고 알린다 |
| 치움과 태그만 고침, 날이 지나 치워진 기억을 고침 | 치워진 채 |
| 새 기억으로 대체와 옛 기억의 글 고침 | 새 기억이 남는다. 고친 글은 새 기억 옆에 밀린 글로 보인다 |
| 같은 주제를 둘 다 새로 저장 | 나중 것이 현재값, 다른 것은 대체됨. 갈라짐으로 표시한다 |
| 되돌리기와 다른 세션이 같은 글을 다시 저장함 | 다시 저장한 글이 남는다. 그 세션도 말한 글이라 되돌리지 않고 알린다. 되돌린 세션이 스스로 다시 저장한 것은 되돌린다 |
| 주제 없이 같은 제목으로 저장 | 글이 같으면 하나만 남고, 다르면 둘 다 남는다 |
| 완전히 지움과 고침 | 되살리지 않는다. 고친 글은 버리고 건수를 알린다 |

웹 글이나 도구 출력처럼 믿을 수 없는 출처의 글은 나중이어도 사용자나 AI의 기억을 이기지 못한다.

갈라진 기억은 이렇게 보인다.

- `memory_get`의 `split`에 지금 글과 밀린 글(3개까지), 각각의 때와 쓴 곳이 온다. 믿을 수 없는 글은 표시가 붙는다.
- 쓴 곳은 「이 컴퓨터」, 「웹」, 「다른 컴퓨터나 앱 (데스크톱)」처럼 나온다. 연결의 이름은 기억을 받을 때 함께 받고, 이름을 바꾸면 다음 받기에서 따라온다. 끊은 연결, 이름을 주지 않는 옛 서버, [읽기 전용 연결](#읽기-전용-연결)에서는 이름 대신 연결 id가 나온다.
- 찾기와 회상의 줄에는 「갈라짐: 다른 글이 있음」이 붙는다.
- 다음 세션을 시작할 때 한 번 알린다.

```
- 「배포 시간」 기억을 두 컴퓨터가 다르게 고쳤습니다. 나중 글(11:01)을 따르고, 밀린 글은 곧 합칩니다 — l-9a24fbd97ad6
```

[배우는 정리](https://github.com/crispebble/orbit-mem#배우는-정리)가 밀린 글에만 있는 새 내용을 지금 글에 더해 합친다. 사람이 할 일은 없다. 표시는 글을 고치거나, 맞다고 확인하거나, 되돌리거나, 두 글이 같아지면 닫힌다. 고침과 확인은 갈라짐을 본 컴퓨터나 앱이 한 것만 닫는다. 태그만 고친 것은 닫지 않는다.

다음은 합치지 않고 두 글을 계속 함께 보인다. 알림도 「곧 합칩니다」 대신 「두 글을 함께 보여 줍니다」라고 한다.

- 자동 정리를 껐거나(`autoLearn false`), Codex만 쓰거나, 읽기 전용인 컴퓨터.

밀린 글의 출처를 믿을 수 없거나 알 수 없는 것, 둘의 공통 글을 이력에서 찾지 못한 것, 한 컴퓨터의 정리가 세 번 다뤄도 합치지 못한 것도 함께 보인다.

### 사람이 할 일이 있는 때

| 알림이나 상태 | 할 일 |
| --- | --- |
| 서버가 받지 않은 저장 | 위 [받지 않았을 때](#서버가-받지-않았을-때) |
| 서버가 이 기기를 거절함 | `orbit-mem login`으로 다시 로그인한다 |
| 읽기 전용으로 바뀜 | 「연결 관리」에서 「읽기·쓰기」로 바꾸면 보낸다. 계속 읽기 전용이면 `disconnect --keep`으로 꺼낸다 |
| 「서버가 저장을 받지 않습니다」 | 서버를 [0.30.0으로 올린다](#029에서-030으로) |
| 주소가 바뀜 | `orbit-mem login <새 주소>` |
| 되살린 서버가 이 연결을 모름 | `disconnect --keep`, `login`, `cloud add`, `cloud push`([되살린 뒤](#옛-serverdb로-바꾼-뒤-확인할-것)) |
| AI 앱을 모두 닫아 두었고 못 보낸 것이 있음 | `orbit-mem cloud sync` |

### 받아들인 한계

- 완전히 지우기는 서버에 닿아야 한다. 보냈지만 답을 못 받은 새 기억이 있으면 거절하니 `cloud sync`를 먼저 한다.
- 디스크가 모자라거나 수백 건이 쌓이면 방금 저장한 것이 찾기에 잠깐 늦을 수 있다. 같은 기억을 잇달아 고치면 잠시 뒤에 다시 하라고 답할 수 있다. 미리 적용할 수 없을 때 되돌리기는 거절한다.
- 세션이 아주 커서 한 번에 보낼 수 없으면 그 세션 되돌리기는 거절한다. 변경을 하나씩 되돌린다.
- 자동 정리가 꺼진 컴퓨터만 쓰면 갈라진 글이 합쳐지지 않고 함께 보인다.
- 보내기 전에 컴퓨터가 고장 나면 그 글은 없어진다. 서버 백업에도 없다.

## 한계

### 계정 수와 저장 용량

| 한계 | 처음 값 | 차면 |
| --- | --- | --- |
| 가입을 받는 계정 수 | 50개. 쓰는 계정은 관리자가 만든 것까지 모두 세고, 승인 대기와 중지는 세지 않는다 | 가입을 받지 않는다. 관리자는 더 만들고 승인할 수 있다 |
| 계정마다 저장 용량 | 200MB(기억 1만 건 남짓). 관리자는 제한이 없다 | 저장과 고침을 거절한다. 찾기, 읽기, 치우기, 완전히 지우기는 된다 |

관리자는 「설정」 화면에서 「가입을 받는 계정 수」(1~10,000개)와 「계정마다 저장 용량」(10~100,000MB)을 바꾼다. [서버의 명령](#서버-명령-돌리기)으로도 바꾼다. 공개 주소 없이 도는 서버에는 화면이 없어 이 방법을 쓴다. 두 곳은 같은 값을 쓰고, 다음 요청부터 적용된다.

```bash
orbit-mem-server limit                   # 지금 값
orbit-mem-server limit accounts 100      # 가입을 받는 계정 수
orbit-mem-server limit storage 500       # 계정마다 저장 용량(MB)
```

용량은 그 계정의 기억 DB가 실제로 쓰는 크기이고 하루 사본은 들지 않는다.

컴퓨터의 [보낼 목록](#서버에-닿지-않을-때)은 1,000건이나 50MB까지다. 넘으면 새 쓰기는 오류다. 한 번의 쓰기가 서버로 보내는 요청은 1MB까지다.

치운 기억은 DB에 남으므로 치우기만 해서는 자리가 나지 않는다. 컴퓨터에서 `orbit-mem forget <id>`로 완전히 지운다. 되돌릴 수 없고 사람만 돌릴 수 있다. 여러 건을 지워야 자리가 날 수 있다. 관리자가 용량을 늘려도 된다.

### 디스크의 빈자리

데이터 폴더가 있는 디스크의 빈자리가 1GB보다 작으면 가입, 모든 계정의 저장, 하루 사본이 멈춘다. 관리자도 같다. 찾기와 읽기, 완전히 지우기는 된다. 치우기는 빈자리가 100MB 이상이면 된다. 켤 때 모자라면 서버 기록에 경고가 남고 관리자 화면에도 알린다. 하루 사본 14일치는 용량에 들지 않으니 계정이 많으면 디스크를 넉넉히 둔다.

빈자리가 아예 없어 기억 DB를 열거나 쓰지 못한 저장도 서버의 디스크가 모자란다고 답하고, 컴퓨터는 보낼 목록에 두었다가 다시 보낸다. 컴퓨터의 디스크가 찼을 때는 그 컴퓨터의 명령과 도구가 「디스크에 남은 공간이 없습니다」라고 말한다.

### 시도 제한

| 대상 | 제한 |
| --- | --- |
| 로그인, 비밀번호 링크로 비밀번호 정하기, 「내 계정」에서 바꾸기, 권한 올리기, 관리자의 링크 만들기 | 한 주소에서 1분에 합쳐 10번 |
| 한 계정의 틀린 비밀번호 | 5번 틀리면 15분 동안 새 로그인 거절. 이미 연결한 컴퓨터와 앱은 계속 쓴다 |
| 가입 시도 | 한 주소에서 1시간에 10번, 서버 전체에서 60번. 아이디와 비밀번호 규칙에 어긋난 것은 세지 않는다. 관리자의 사용자 추가는 세지 않는다 |
| 승인 대기 요청 | 서버에 100개, 한 주소에서 5개 |
| 연결 코드 입력 | 한 주소에서 1분에 10번 |
| 컴퓨터에서 연결 코드 만들기(`cloud code`) | 그 계정에 쓰지 않고 기한이 남은 코드가 10개면 거절. 코드를 쓰거나 10분이 지나면 다시 만든다. 서버의 `user code`는 막지 않는다 |
| 연결 하나의 요청 | 1분에 300번 |

- 가입을 「바로 가입」이나 「가입 요청」으로 열면, 누군가 여러 주소에서 일부러 60번을 채워 1시간 동안 새 가입을 막을 수 있다. 이미 쓰던 사람에게는 영향이 없다.
- 서버가 모든 손님을 한 주소로 보면 주소별 제한을 함께 쓰게 된다. Docker Desktop처럼 손님의 주소를 바꿔 넘기는 환경의 `http` 구성이 그럴 수 있다. 실제 환경에서 확인하지는 않았다.

### 언제까지 쓸 수 있나

| 대상 | 기간 |
| --- | --- |
| 첫 설정 링크 | 켠 뒤 5분 |
| 연결 코드 | 10분, 한 번 |
| 비밀번호 링크 | 한 번. 비밀번호가 있는 계정은 30분, 없는 계정은 24시간 |
| 승인 대기 요청 | 30일 |
| 연결 목록의 웹 로그인 | 12시간 |
| 연결을 허락하는 화면의 로그인 | 10분. 브라우저에 남지 않는다 |
| 컴퓨터 연결 | 끊을 때까지 |
| 앱 연결 | 90일 동안 쓰지 않으면 다시 로그인 |

## 서버 관리 명령

| 명령 | 하는 일 |
| --- | --- |
| `serve [--listen 주소] [--public-url 주소\|none] [--trusted-proxy 주소] [--app 주소] [--app-id 이름=주소] [--no-apps] [--tls-cert 파일 --tls-key 파일] [--backup-keep 날수]` | 서버를 돌린다. 옵션은 아래 표 |
| `user add <이름> [--read-only]` | 계정을 만들고 연결 코드를 보인다. 서버의 첫 계정은 관리자다. `--read-only`는 그 코드의 권한이다 |
| `user list` | 계정 목록 |
| `user code <이름> [--read-only]` | 컴퓨터 하나를 연결할 코드(10분, 한 번) |
| `user password <이름>` | 비밀번호를 정하는 링크(한 번. 비밀번호가 있으면 30분, 없으면 24시간) |
| `user disable <이름>` · `user enable <이름>` | 계정을 멈추고 다시 켠다. 멈추면 로그인, 연결, 코드가 모두 거절된다. 기억은 남는다 |
| `user admin <이름> on\|off` | 관리자로 정하거나 뺀다 |
| `user delete <이름> [--yes]` | 중지한 계정과 기억을 지운다. 되돌릴 수 없다 |
| `signup open\|request\|closed` | [가입 방식](#가입-방식)을 바꾼다 |
| `limit` · `limit accounts <수>` · `limit storage <MB>` | [가입을 받는 계정 수와 저장 용량](#계정-수와-저장-용량)을 보고 바꾼다 |
| `device list <이름>` | 연결한 컴퓨터와 앱, 각각의 권한 |
| `device access <이름> <연결 id> read\|write` | 권한을 바꾼다 |
| `device revoke <이름> <연결 id>` | 연결을 끊는다 |
| `backup` · `backup list <이름>` · `backup restore <이름> <사본> [--yes]` | 지금 백업, 사본 목록, 되살리기 |
| `version` | 버전 |

모든 명령은 `--data <폴더>`(없으면 환경 변수 `ORBIT_SERVER_DATA`)와 `--json`을 받는다. 관리 명령은 서버가 도는 동안에도 쓸 수 있다.

| `serve` 옵션 | 하는 일 |
| --- | --- |
| `--public-url <주소>` | [공개 주소](#주소)를 정한다. 마지막에 쓴 주소는 남아, 다음에 빼고 켜도 쓴다 |
| `--public-url none` | 남은 주소를 지우고 화면 없이 돈다. 계정이 있으면 다음에 옵션을 빼고 켜도 그대로다. 첫 설정, 로그인, 앱 연결이 없고 컴퓨터는 [연결 코드](#연결-코드로-연결)로만 붙는다 |
| `--listen <주소>` | 들을 곳. 없으면 공개 주소에 맞춘다. `https`나 `localhost`, 주소 없음은 `127.0.0.1:8377`, 그 밖의 `http`는 모든 IP의 그 포트, 서버가 찾은 IP는 그 IP의 8377 |
| `--trusted-proxy <IP나 대역>` | `X-Forwarded-For`를 [믿을 곳](#웹-서버가-이미-있을-때). 여러 번 쓴다 |

## 백업과 되살리기

서버는 하루 한 번 사본을 만들고 최근 14일 것을 남긴다. 날수는 `--backup-keep`으로 바꾸고, 0이면 만들지 않는다. 기한이 지난 기억을 치우는 하루 정리도 서버가 한다.

```
<데이터 폴더>/server.db                                   계정과 연결(토큰은 해시만)
<데이터 폴더>/backups/server-YYYYMMDD.sqlite              그 하루 사본
<데이터 폴더>/backups/before-accounts-2-<시각>.sqlite     0.27.0에서 0.28.0으로 올리기 전 사본
<데이터 폴더>/backups/before-accounts-3-<시각>.sqlite     0.29.0으로 올리기 전 사본
<데이터 폴더>/spaces/<공간>/memory.db                      한 계정의 기억
<데이터 폴더>/spaces/<공간>/backups/memory-*.sqlite.gz     그 하루 사본
```

이 사본은 같은 디스크에 있다. 디스크가 망가질 때를 대비해 다른 곳으로도 옮긴다. 도는 중인 `*.db` 파일을 그대로 복사하면 깨진 사본이 될 수 있으니 `backups` 폴더만 옮긴다. 사본의 기억은 암호화되어 있지 않고, `server.db` 사본에는 비밀번호와 토큰의 해시가 있다.

아래 명령은 지금 사본을 만들고 `orbit-mem-backup.tar.gz`로 묶는다. 파일은 만든 사람만 읽는다. 어느 단계든 실패하면 앞의 파일이 그대로 남는다. Docker 설치는 어느 폴더에서나 되고([`COMPOSE_FILE`](#docker-명령의-구성-파일)은 절대 경로여야 한다), 파일은 돌린 폴더에 생긴다.

```bash
(
  tmp=$(mktemp orbit-mem-backup.XXXXXX) &&
  docker compose -p orbit-mem exec -T orbit-mem-server orbit-mem-server backup &&
  docker compose -p orbit-mem exec -T orbit-mem-server \
    sh -c 'cd /data && tar -czf - backups $(find spaces -type d -name backups 2>/dev/null)' > "$tmp" &&
  list=$(tar -tzf "$tmp") && echo "$list" | grep -q '^backups/server-' &&
  mv "$tmp" orbit-mem-backup.tar.gz && echo '백업했습니다' ||
  { rm -f "$tmp"; echo '백업에 실패했습니다' >&2; false; }
)
```

Docker 없이 설치했으면 자기 홈 폴더에서 돌린다. 서버의 파일은 `orbit-mem` 사용자로 읽는다.

```bash
(
  tmp=$(mktemp orbit-mem-backup.XXXXXX) &&
  sudo -u orbit-mem ORBIT_SERVER_DATA=/var/lib/orbit-mem-server orbit-mem-server backup &&
  sudo -u orbit-mem sh -c 'cd /var/lib/orbit-mem-server && tar -czf - backups $(find spaces -type d -name backups 2>/dev/null)' > "$tmp" &&
  list=$(tar -tzf "$tmp") && echo "$list" | grep -q '^backups/server-' &&
  mv "$tmp" orbit-mem-backup.tar.gz && echo '백업했습니다' ||
  { rm -f "$tmp"; echo '백업에 실패했습니다' >&2; false; }
)
```

### 한 계정의 기억 되살리기

서버를 끄지 않고 되살린다. `--yes` 없이 돌리면 무엇으로 바뀌는지만 보인다. 바꾸기 전 기억도 사본으로 남는다. 연결한 컴퓨터는 다음에 받을 때 처음부터 다시 받는다.

```bash
orbit-mem-server backup list 민지
orbit-mem-server backup restore 민지 memory-20261230.sqlite.gz --yes
```

### 「계정 정보가 없습니다」가 나올 때

계정은 하나도 없는데 데이터 폴더에 기억이나 사본이 있으면, 서버는 첫 설정을 열지 않고 이 화면을 보인다. 새로 설정하면 그 기억의 주인이 없어지기 때문이다. 볼륨이나 `--data`를 잘못 가리켰거나 `server.db`를 잃은 것이다. 이때 `user add`로 계정을 만들면 서버는 열리지만 있던 기억은 그 계정에 이어지지 않는다.

이 상태에서 `backup`은 계정 사본(`server-*.sqlite`)을 만들지도 지우지도 않는다. 그래도 cron 등에 걸어 둔 백업은 멈춘다. 데이터 폴더를 잘못 가리킨 것이면 앞서 받은 `orbit-mem-backup.tar.gz`를 그 폴더의 것으로 덮을 수 있다.

1. 데이터 폴더(Docker는 `orbit-mem_data` 볼륨)가 쓰던 것인지 본다. 잘못 가리켰으면 바로잡고 다시 켠다.
2. `server.db`를 잃었으면 서버를 멈추고 사본 이름을 본다. Docker는 먼저 `COMPOSE_FILE`에 [구성 파일](#docker-명령의-구성-파일)을 적는다.

```bash
# Docker: 저장소 폴더에서
docker compose -p orbit-mem stop orbit-mem-server
docker compose run --rm --no-deps -T --entrypoint ls orbit-mem-server /data/backups
# Docker 없이
sudo systemctl stop orbit-mem-server
sudo -u orbit-mem ls /var/lib/orbit-mem-server/backups
```

3. 날짜가 가장 늦은 `server-*.sqlite`로 [server.db를 바꾸고](#serverdb를-사본으로-바꾸기) 서버를 켠다.

```bash
docker compose -p orbit-mem start orbit-mem-server      # Docker
sudo systemctl start orbit-mem-server                   # Docker 없이
```

같은 화면이 또 나오면 그 사본에도 계정이 없다. 서버를 멈추고 더 앞 날짜의 사본으로 바꾼다. 켜졌으면 [확인할 것](#옛-serverdb로-바꾼-뒤-확인할-것)을 본다. 멈춘 백업은 그 뒤에 다시 건다.

사본이 없거나 새로 시작하려면 있던 것을 다른 곳으로 옮기고 다시 켠다. 지워지는 것은 없다. Docker는 볼륨 안의 `old` 폴더로 옮긴다. 먼저 `COMPOSE_FILE`에 [구성 파일](#docker-명령의-구성-파일)을 적는다.

```bash
# Docker: 저장소 폴더에서
docker compose run --rm --no-deps -T --entrypoint sh orbit-mem-server -c \
  'mkdir /data/old && for d in spaces backups; do if [ -e /data/$d ]; then mv /data/$d /data/old/; fi; done'
docker compose -p orbit-mem restart orbit-mem-server
# Docker 없이
sudo -u orbit-mem sh -c 'cd /var/lib/orbit-mem-server && mkdir old && for d in spaces backups; do if [ -e $d ]; then mv $d old/; fi; done'
sudo systemctl restart orbit-mem-server
```

새 설정 링크는 다시 켠 뒤 Docker면 `sh deploy/start.sh`, `docker run`으로 켰으면 `docker logs orbit-mem-server`, Docker 없이는 `journalctl -u orbit-mem-server`에서 본다.

### server.db를 사본으로 바꾸기

서버를 새로 만들 때, `server.db`를 잃었을 때, 옛 버전으로 돌아갈 때 쓴다. 서버를 멈춘 상태에서만 돌린다. 먼저 서버의 셸에서 스크립트를 한 번 만든다.

```bash
cat > ~/swap-server-db.sh <<'EOF'
set -eu
cd "$1"
from=$2
test -s "$from" || { echo "사본이 없습니다: $from" >&2; exit 1; }
aside=
if [ -e server.db ]; then
  aside=$(mktemp -d aside-XXXXXX)
  for f in server.db server.db-wal server.db-shm; do
    if [ -e "$f" ]; then cp -p "$f" "$aside/"; fi
  done
fi
rm -f next.db next.db-wal
cp -p "$from" next.db
if [ -e "$from-wal" ]; then cp -p "$from-wal" next.db-wal; fi
rm -f server.db-wal server.db-shm
if [ -e next.db-wal ]; then mv next.db-wal server.db-wal; fi
mv next.db server.db
echo "바꿨습니다"
if [ -n "$aside" ]; then echo "앞의 server.db는 $aside 폴더에 있습니다"; fi
EOF
```

스크립트는 사본이 있는지 확인하고, 지금의 `server.db`를 새 `aside-…` 폴더에 남긴 뒤에 바꾼다. 다시 돌려도 앞에 남긴 폴더를 덮지 않는다. 「바꿨습니다」가 나오지 않으면 다음 단계로 가지 않는다. 원인(사본 이름, 디스크 빈자리)을 고치고 다시 돌린다. 바꾸는 중에 끊겼어도 앞의 `server.db`는 `aside-…` 폴더에 있다. 그 폴더는 이번에 스크립트를 처음 돌린 때 생긴 것이다. 앞서 바꾸고 지우지 않은 폴더가 있으면 그것을 되돌리지 않는다. 옛 계정과 비밀번호가 돌아온다. 만든 때는 데이터 폴더에서 `ls -ld aside-*`로 확인한다.

`aside-…` 폴더에도 비밀번호와 토큰의 해시가 있다. 바꾼 서버가 잘 도는 것을 확인하고 되돌릴 일이 없으면 직접 지운다.

돌리는 명령은 두 가지다. 마지막 값은 데이터 폴더 안의 사본 경로다. Docker는 먼저 `COMPOSE_FILE`에 [구성 파일](#docker-명령의-구성-파일)을 적는다.

```bash
# Docker: 저장소 폴더에서
docker compose run --rm --no-deps -T --entrypoint sh orbit-mem-server \
  -s -- /data 'backups/<사본 이름>' < ~/swap-server-db.sh
# Docker 없이
sudo -u orbit-mem sh -s -- /var/lib/orbit-mem-server 'backups/<사본 이름>' < ~/swap-server-db.sh
```

### 옛 server.db로 바꾼 뒤 확인할 것

`server.db`에는 계정, 비밀번호, 연결, 권한, 토큰이 있다. 모두 사본을 만든 때로 돌아간다. 서버를 켠 뒤 계정마다 확인한다.

| 일어나는 일 | 확인 | 바로잡기 |
| --- | --- | --- |
| 끊은 연결이 다시 살아난다 | `device list` | `device revoke` |
| 읽기 전용으로 낮춘 연결이 다시 쓴다 | `device list` | `device access … read` |
| 멈춘 계정이 다시 돈다 | `user list` | `user disable` |
| 바꾸기 전 비밀번호(새어 나간 것 포함)가 다시 통한다 | 사본 뒤에 바꾼 계정 | `user password` |
| 관리자에서 뺀 계정이 다시 관리자다 | `user list` | `user admin … off` |
| 가입 방식, 계정 수, 용량 설정이 돌아간다 | 「설정」 화면. 계정 수와 용량은 `limit`으로도 본다 | 다시 정한다. 명령은 `signup`과 `limit`이다 |
| 지운 계정이 기억 없이 다시 생긴다 | `user list` | `user disable` 뒤 `user delete` |

사본 뒤에 다시 로그인하거나 새로 연결한 컴퓨터는 토큰이 달라 거절된다.

- 사본 전부터 있던 연결이면 그 컴퓨터에서 `orbit-mem login`을 돌린다. 기다리던 저장도 이어서 보낸다.
- 로그인이 거절되면 사본 뒤에 만든 연결이다. 서버에 없는 저장이 없으면 `orbit-mem disconnect --drop` 뒤에 다시 `login`하고 `cloud add`를 다시 고른다.
- 서버에 없는 저장이 있으면 `--drop`은 멈춘다. `orbit-mem disconnect --keep`, `login`, `cloud add`, `cloud push` 차례로 돌린다. `--keep`이 기억을 컴퓨터로 가져오고, `push`가 고른 범위의 기억 가운데 서버에 없는 것을 올린다. 서버에 이미 있는 기억을 고친 글은 올라가지 않고 이 컴퓨터에 남으며, 치운 것은 서버에 적용되지 않는다. 그 둘은 이어진 뒤에 다시 고치고 치운다.
- 앱은 커넥터를 다시 연결한다.

### 서버를 새로 만들 때

기억을 모두 되살린 뒤에 서버를 켠다. 먼저 켜면 컴퓨터가 빈 기억을 받고, 그사이 저장한 것은 `before-restore` 사본에만 남는다. 데이터가 빈 채로 켜면 첫 설정이 열리니 `start.sh`도 아직 돌리지 않는다.

새 서버에 `orbit-mem-backup.tar.gz`를 옮긴다. `server.db`로 쓸 사본은 묶음 안의 `server-*.sqlite` 가운데 날짜가 가장 늦은 것이다.

```bash
tar -tzf orbit-mem-backup.tar.gz | grep '^backups/server-'
```

Docker 설치는 저장소를 받고 `deploy/.env`를 만든 뒤 저장소 폴더에서 돌린다. `up`은 아직 돌리지 않는다. [스크립트](#serverdb를-사본으로-바꾸기)는 먼저 만들어 두고, [`COMPOSE_FILE`](#docker-명령의-구성-파일)은 [직접 켜기](#직접-켜기)의 표에서 고른 파일을 적는다. 아래 명령의 날짜는 위에서 본 값으로 바꾼다.

```bash
docker compose build
docker compose run --rm --no-deps -T --entrypoint sh orbit-mem-server \
  -c 'cd /data && tar -xzf -' < orbit-mem-backup.tar.gz
docker compose run --rm --no-deps -T --entrypoint sh orbit-mem-server \
  -s -- /data 'backups/server-20261230.sqlite' < ~/swap-server-db.sh
```

「바꿨습니다」가 나온 것을 확인한다. 그다음 계정마다 사본 목록을 보고, `memory-`로 시작하는 것 가운데 가장 새것(위에 있는 것)으로 되살린다.

```bash
docker compose run --rm --no-deps -e ORBIT_LANG=ko orbit-mem-server user list
docker compose run --rm --no-deps -e ORBIT_LANG=ko orbit-mem-server backup list 민지
docker compose run --rm --no-deps -e ORBIT_LANG=ko orbit-mem-server \
  backup restore 민지 memory-20261230.sqlite.gz --yes
```

모든 계정을 마친 뒤에 켠다. [`compose.local.yaml`](#연결할-수-있는-앱-정하기)을 쓰던 서버는 새 서버에도 그 파일을 만들고 `COMPOSE_FILE`에 더한다.

```bash
docker compose up -d
```

Docker 없이 설치할 때는 [설치](#docker-없이-설치)의 `sudo systemctl enable --now orbit-mem-server`를 `sudo systemctl enable orbit-mem-server`로 바꿔 서버를 켜지 않는다. 그 아래의 `journalctl`은 건너뛴다. 공개 주소는 `systemctl edit`로 적어만 두고 `restart`는 하지 않는다. 아래는 묶음이 있는 폴더에서 돌리고, 날짜는 위에서 본 값으로 바꾼다.

```bash
sudo install -d -o orbit-mem -g orbit-mem -m 0700 /var/lib/orbit-mem-server
sudo -u orbit-mem sh -c 'umask 077 && cd /var/lib/orbit-mem-server && tar -xzf -' < orbit-mem-backup.tar.gz
sudo -u orbit-mem sh -s -- /var/lib/orbit-mem-server 'backups/server-20261230.sqlite' < ~/swap-server-db.sh
```

「바꿨습니다」가 나온 것을 확인한 뒤에 계정마다 되살리고 서버를 켠다.

```bash
sudo -u orbit-mem ORBIT_LANG=ko ORBIT_SERVER_DATA=/var/lib/orbit-mem-server orbit-mem-server user list
sudo -u orbit-mem ORBIT_LANG=ko ORBIT_SERVER_DATA=/var/lib/orbit-mem-server orbit-mem-server backup list 민지
sudo -u orbit-mem ORBIT_LANG=ko ORBIT_SERVER_DATA=/var/lib/orbit-mem-server orbit-mem-server backup restore 민지 memory-20261230.sqlite.gz --yes
sudo systemctl start orbit-mem-server
```

서버를 켠 뒤에는 [옛 server.db로 바꾼 뒤 확인할 것](#옛-serverdb로-바꾼-뒤-확인할-것)을 본다.

`orbit-mem forget`으로 완전히 지운 기억의 글은 서버의 기억 DB 파일과 그것을 받은 컴퓨터의 사본 파일에서도 없어진다. 지울 때 누가 그 DB를 읽는 중이거나 빈 디스크가 모자랐으면 서버는 한 시간마다, 컴퓨터는 다음에 받을 때 다시 비운다. 컴퓨터에서 진행 중인 세션이 시작할 때 받은 묶음에 든 글은 그 세션이 이어지는 동안 그 컴퓨터의 파일에 남고, 묶음이 새로 만들어지거나 30일이 지나 지워진 뒤 다음에 받을 때 비운다. 그러나 이미 만든 하루 사본에는 남는다. 보관 날수가 지나야 사라진다. 올리기나 되살리기 전에 남긴 `before-*.sqlite`는 서버가 지우지 않으니, 필요 없으면 직접 지운다.

## 새 버전으로 올리기

서버를 먼저 올리고 컴퓨터를 올린다. 컴퓨터는 `orbit-mem update`로 올린다. 0.28.0에서 올릴 때는 [아래](#0280에서-0290으로)를 먼저 읽는다.

Docker로 설치했으면 먼저 [`COMPOSE_FILE`](#docker-명령의-구성-파일)에 설치할 때 쓴 파일을 적는다. [`compose.local.yaml`](#연결할-수-있는-앱-정하기)을 만들었으면 그 파일도 더한다. 빼면 `--no-apps`로 닫은 `/mcp`가 다시 열린다.

```bash
git pull
docker compose up -d --build
```

`--build`를 빼면 예전 이미지로 뜬다. `docker run`으로 켰으면 [그 방법](#docker-run으로-켠-서버)으로 올린다. Docker 없이 설치했으면 새 릴리스의 `orbit-mem-server`와 `orbit-mem-server.service`를 설치할 때처럼 덮어 놓고 `sudo systemctl daemon-reload`, `sudo systemctl restart orbit-mem-server`를 돌린다. `systemctl edit`로 적은 것은 남는다. 서비스 파일을 직접 고쳤으면 [아래](#0280에서-0290으로)처럼 다시 켜기 전에 옵션을 되살린다.

기억의 저장 형식이 바뀌는 버전이면 서버는 기억 공간을 처음 여는 때에 사본(`before-schema-*.sqlite`)을 남기고 올린다. 한 번 올린 기억은 옛 버전이 열지 못한다.

### 0.29에서 0.30으로

서버를 먼저 올리고 컴퓨터를 올린다. 기억의 저장 형식은 바뀌지 않는다.

1. 서버를 [위 방법](#새-버전으로-올리기)으로 올린다.
2. 컴퓨터마다 `orbit-mem update`를 돌린다.
3. 열려 있던 AI 세션을 새로 연다. 올리기 전부터 열려 있던 세션은 저장이 오류로 끝난다.

| 그사이의 상황 | 결과 |
| --- | --- |
| 0.29 이하 컴퓨터, 0.30 서버 | 찾기와 읽기는 된다. 저장과 고침은 「이 컴퓨터의 orbit-mem을 0.30.0 이상으로 올리세요」 오류다 |
| 0.30 컴퓨터, 0.29 이하 서버 | 저장이 보낼 목록에 쌓인다. `cloud status`가 「서버가 저장을 받지 않습니다. 서버를 올렸는지 확인해 주세요」라고 한다. 서버를 올리면 보낸다 |

claude.ai와 휴대폰 앱은 서버만 올리면 된다. 0.30.0에서 옛 버전으로 내리는 방법은 없다.

### 0.28.0에서 0.29.0으로

디스크에 빈자리가 1GB 이상 있는지 먼저 본다. 그보다 적으면 올리자마자 모든 계정의 저장이 멈춘다. 0.28.0은 빈자리를 보지 않았다.

```bash
docker compose -p orbit-mem exec orbit-mem-server df -h /data           # Docker
df -h /var/lib/orbit-mem-server                                            # Docker 없이
```

올리기 전에 알아 둘 것은 다음과 같다.

- 계정 DB(`server.db`)의 형식이 바뀐다. 서버가 올리기 전에 `backups/before-accounts-3-<시각>.sqlite`를 남기고, 만들지 못하면 올리지 않는다. 0.28.0은 올린 `server.db`를 열지 못한다. [0.28.0으로 돌아가려면](#옛-버전으로-돌아가기) 이 사본이 필요하고, 올린 뒤에 만든 계정과 연결은 사라진다.
- 계정, 비밀번호, 연결, 권한, 기억은 남는다. 첫 설정 화면은 나오지 않는다.
- 멈추지 않은 계정이 하나면 그 계정이 관리자가 된다. 둘 이상이면 아무도 되지 않는다. 올린 뒤 `user admin <이름> on`으로 정한다. 정하기 전에도 서버는 전처럼 돌지만 「사용자」와 「설정」 화면을 쓸 사람이 없다.
- 가입 방식은 「가입 받지 않음」이다.
- 관리자가 아닌 계정에 [저장 용량 200MB](#계정-수와-저장-용량)가 생긴다. 이미 넘은 계정이 있으면 가장 큰 계정의 두 배로 잡는다.
- 새로 정하는 비밀번호는 8자부터 받는다(0.28.0은 15자). 쓰던 비밀번호는 그대로다.
- 계정이 있고 공개 주소 없이 돌던 서버는 전처럼 화면 없이 돈다.
- 계정이 하나도 없는 서버는 첫 설정으로 들어가고 5분이 지나면 닫힌다. 0.28.0은 계정 없이도 계속 돌았다.

옛 서버를 먼저 멈추고 올린다. Docker 설치는 저장소 폴더에서 [`COMPOSE_FILE`](#docker-명령의-구성-파일)을 적고 돌린다. Caddy를 함께 띄운 적이 있고 지금은 웹 서버가 따로 있으면 `up`에 `--remove-orphans`를 붙인다.

```bash
git pull
docker compose build &&
docker compose -p orbit-mem stop orbit-mem-server &&
docker compose up -d
```

올리는 데 `start.sh`를 쓰지 않는다. `start.sh`는 0.28.0 서버가 돌고 있으면 알리기만 하고 아무것도 바꾸지 않는다. 멈춰 있는 옛 서버는 가려내지 못해 그대로 올린다. 올린 뒤에는 써도 된다.

Docker 없이 설치했으면 새 릴리스를 받아 확인하고 푼 폴더에서 돌린다. 서비스 파일은 덮이고 `systemctl edit`로 적은 것은 남는다. 설치한 서비스 파일을 직접 고쳤다면 덮기 전에 고친 줄을 적어 둔다.

```bash
sudo systemctl stop orbit-mem-server
sudo install -m 0755 orbit-mem-server /usr/local/bin/
sudo cp orbit-mem-server.service /etc/systemd/system/
```

파일을 직접 고쳤던 사람은 여기서 `sudo systemctl edit orbit-mem-server`를 열어 적어 둔 것을 되살린다. 옵션은 `ExecStart=` 빈 줄 다음의 `ExecStart=` 줄에 적는다([Docker 없이 설치](#docker-없이-설치)의 예). `--public-url`이 빠진 채 켜지면 로그인 화면이 없다.

```bash
sudo systemctl daemon-reload
sudo systemctl start orbit-mem-server
curl http://127.0.0.1:8377/healthz      # --listen을 바꿨으면 <서버 주소>/healthz
```

올린 뒤 `user list`로 관리자가 있는지 본다. 없으면 정하고, 서버 기록에 디스크 경고가 있는지도 본다.

컴퓨터와 서버의 버전이 다를 때는 이렇게 된다.

| 상황 | 결과 |
| --- | --- |
| 0.28.0 컴퓨터, 새 서버 | 그대로 쓴다. `http` 주소, 주소 옮기기, 연결 뒤의 물음은 0.29.0 컴퓨터부터 된다 |
| 0.27.0 컴퓨터, 새 서버 | 그대로 쓴다. `login`은 없다. 읽기 전용으로 바꾸면 저장이 오류로 끝나고 컴퓨터에도 저장하지 않는다 |
| 새 컴퓨터, 0.28.0 서버 | 전처럼 `https`로 쓴다. `cloud push`는 용량을 견주지 않는다 |

### 0.27.0에서 올리기

0.29.0으로 바로 올릴 수 있다. 위의 순서를 따르고 다음을 더 본다.

- 공개 주소를 준 서버는 로그인 화면만이 아니라 `/mcp`와 OAuth(앱이 로그인해 토큰을 받는 방식) 경로도 인터넷에 연다. 로그인을 마치면 서버는 claude.ai와 Claude Code를 앱으로 받아 준다. Docker 설정은 공개 주소를 처음부터 준다. 앱 연결을 닫으려면 올리기 전에 [`--no-apps`](#연결할-수-있는-앱-정하기)를 준비해 첫 `up`이나 재시작부터 붙인다.
- Docker 설치는 `deploy/.env`의 `ORBIT_DOMAIN`이 `https://` 없이 이름만 적혀 있어야 한다.
- 따로 있는 웹 서버는 [웹 서버가 이미 있을 때](#웹-서버가-이미-있을-때)에 맞춘다. 특히 Host를 그대로 넘겨야 한다. nginx는 적지 않으면 `127.0.0.1:8377`을 보내서 화면이 421 오류를 낸다. Docker라면 `compose.behind-proxy.yaml`로 올린다.
- Docker 없이 설치했으면 `ExecStart`에 `--public-url`을 함께 적는다. 적지 않으면 화면이 없다.
- 예전 연결은 읽기·쓰기다. 계정에는 아직 비밀번호가 없으니 `user password`로 정한다.
- 계정 이름은 글자를 적는 방식(유니코드의 조합)과 대소문자가 달라도 같은 이름으로 본다. 이 기준으로 두 계정의 이름이 겹치면, 나중에 만든 계정의 이름 뒤에 ` 2` 같은 번호가 붙는다. 올릴 때 서버 기록에 그런 계정이 몇 개인지 남는다. 이름은 남기지 않으니 `user list`로 확인한다.

### 옛 버전으로 돌아가기

돌아갈 버전을 쓰던 때의 사본이 있어야 한다. 사본 뒤에 만든 계정과 연결은 사라진다. 기억 파일은 그대로 쓴다. 0.29.0이 만든 하루 사본(`server-*.sqlite`)은 옛 버전이 열지 못하니 쓰지 않는다.

| 돌아갈 버전 | 쓸 사본 |
| --- | --- |
| 0.28.0 | 0.28.0에서 올릴 때 생긴 `before-accounts-3-<시각>.sqlite` |
| 0.27.0, 0.29.0으로 바로 올렸다 | `before-accounts-3-<시각>.sqlite` |
| 0.27.0, 0.28.0을 거쳐 올렸다 | `before-accounts-2-<시각>.sqlite` |

여럿이면 그 버전을 마지막으로 쓰던 때에 만든 것, 보통 이름의 날짜와 시각이 가장 늦은 것을 고른다. 아래는 0.28.0으로 돌아가는 예다.

1. [server.db를 바꾸는 스크립트](#serverdb를-사본으로-바꾸기)를 만든다.
2. 서버를 멈추고 사본 이름을 본다. Docker는 먼저 `COMPOSE_FILE`에 [구성 파일](#docker-명령의-구성-파일)을 적는다.

```bash
# Docker: 저장소 폴더에서
docker compose -p orbit-mem stop orbit-mem-server
docker compose run --rm --no-deps -T --entrypoint ls orbit-mem-server /data/backups
# Docker 없이
sudo systemctl stop orbit-mem-server
sudo -u orbit-mem ls /var/lib/orbit-mem-server/backups
```

3. 위 표에서 고른 사본으로 바꾼다.

```bash
# Docker
docker compose run --rm --no-deps -T --entrypoint sh orbit-mem-server \
  -s -- /data 'backups/before-accounts-3-<시각>.sqlite' < ~/swap-server-db.sh
# Docker 없이
sudo -u orbit-mem sh -s -- /var/lib/orbit-mem-server 'backups/before-accounts-3-<시각>.sqlite' < ~/swap-server-db.sh
```

「바꿨습니다」가 나오지 않으면 여기서 멈춘다. 나온 `aside-…` 폴더 이름은 적어 둔다.

4. 옛 버전을 띄운다. Docker는 그 버전의 태그로 옮겨 짓는다. [`COMPOSE_FILE`](#docker-명령의-구성-파일)에는 그때 쓰던 파일을 적는다. `compose.local.yaml`에 `--trusted-proxy`처럼 그 버전이 모르는 옵션이 있으면 먼저 뺀다.

```bash
git checkout v0.28.0
docker compose up -d --build
```

Docker 없이는 그 버전의 릴리스에서 실행 파일과 서비스 파일을 설치한다. `sudo systemctl edit orbit-mem-server`의 `ExecStart`에서 `--trusted-proxy`, `--public-url none`, `http` 주소처럼 그 버전이 모르는 것을 빼고 띄운다. 뺀 옵션은 적어 둔다.

```bash
sudo install -m 0755 orbit-mem-server /usr/local/bin/
sudo cp orbit-mem-server.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl start orbit-mem-server
```

5. [옛 server.db로 바꾼 뒤 확인할 것](#옛-serverdb로-바꾼-뒤-확인할-것)을 본다. 거절되는 컴퓨터는 거기의 방법으로 다시 연결한다.

0.27.0으로 돌아갈 때는 다음이 다르다.

- 0.27.0에는 `compose.behind-proxy.yaml`이 없다. 따로 있는 웹 서버를 쓰던 Docker 설치는 8377번 포트를 여는 파일을 만들고 서버만 띄운다. 이 파일은 `git checkout` 뒤에도 남는다. 0.27.0에서는 `COMPOSE_FILE`에 `compose.yaml`과 이 파일을 함께 적는다.

```bash
cat > deploy/compose.proxy-0.27.yaml <<'EOF'
services:
  orbit-mem-server:
    ports:
      - "127.0.0.1:8377:8377"
EOF
git checkout v0.27.0
export COMPOSE_FILE="$PWD/deploy/compose.yaml:$PWD/deploy/compose.proxy-0.27.yaml"
docker compose up -d --build orbit-mem-server
```

- 0.27.0에는 `compose.local.yaml`을 붙이지 않는다. 0.27.0은 그 안의 `--public-url`, `--no-apps`를 몰라 시작하지 못한다. Docker 없이도 `ExecStart`에서 `--public-url`, `--app`, `--app-id`, `--no-apps`를 뺀다.
- 0.27.0에는 비밀번호, 로그인, 읽기 전용이 없다. 남은 연결은 모두 읽기·쓰기이니 쓰면 안 되는 것은 `device revoke`로 끊는다. 거절되는 컴퓨터는 `orbit-mem disconnect --drop` 뒤에 `user code`의 코드로 `connect`하고 `cloud add`를 다시 고른다.

바꾼 `server.db`를 되돌리려면 서버를 멈추고, 3번의 명령 마지막 값에 `'aside-…/server.db'`(처음 바꿨을 때 나온 폴더)를 넣는다. 그다음 새 버전을 띄운다. Docker는 `COMPOSE_FILE`에 새 버전에서 쓰던 파일을 모두 적고 이렇게 한다.

```bash
git checkout main
docker compose up -d --build
```

Docker 없이는 새 버전의 실행 파일을 설치하고 적어 둔 `ExecStart` 줄을 그대로 다시 적는다. 적어 둔 옵션을 빼면 `--no-apps`로 닫은 `/mcp`가 다시 열린다. 그사이 옛 버전에서 바꾼 계정과 연결은 새 `aside-…` 폴더에만 남는다.

되돌리지 않고 새로 올릴 때는 `git checkout main` 뒤에 [올리기](#0280에서-0290으로)를 다시 따른다. 이때도 적어 둔 옵션을 다시 붙인다.

## 아직 없는 것

- 이메일 확인과 메일 알림
- 웹에서 계정 지우기와 관리자 지정
- 사용자끼리의 기억 공유, 사용자마다 다른 용량

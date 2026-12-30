# orbit-mem-server 설치와 운영

`orbit-mem-server`는 한 사람의 여러 컴퓨터가 기억을 함께 쓰게 하는 작은 서버다. claude.ai와 Claude 휴대폰 앱도 이 서버에 붙어 같은 기억을 쓸 수 있다. 이 문서를 따라 하면 서버를 띄우고, 비밀번호를 정해 로그인하고, 컴퓨터와 claude.ai를 연결한다. 0.28.0 기준이다.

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
- 서버에 붙은 컴퓨터나 앱 하나를 「연결」이라고 부른다. 연결마다 「읽기 전용」이나 「읽기와 쓰기」 권한이 있고, 나중에 바꿀 수 있다.
- 컴퓨터는 클라우드(서버)에 두기로 고른 기억만 서버로 보낸다. 서버 없이 쓰던 사람은 바뀌는 것이 없다.
- 가입 화면은 없다. 서버를 돌리는 사람이 명령으로 계정을 만든다.

## 준비할 것

- Linux 서버 한 대(amd64나 arm64). 기억은 SQLite 파일이라 데이터베이스를 따로 두지 않는다.
- 그 서버를 가리키는 도메인 이름. 이 문서는 `mem.example.com`을 쓴다. 컴퓨터는 `https://` 주소로만 연결한다. 예외는 자기 컴퓨터(`http://localhost`)뿐이다.
- 다음 둘 가운데 하나.
  - 밖에서 닿는 80번과 443번 포트. 함께 띄우는 Caddy(웹 서버)가 HTTPS를 맡는다.
  - 이미 HTTPS를 맡고 있는 웹 서버.
- claude.ai와 휴대폰 앱까지 쓰려면, 서버가 인터넷에서 443번 포트로 닿아야 한다. 이들은 사용자의 기기가 아니라 Anthropic의 서버에서 접속한다.
- 연결할 컴퓨터에는 [orbit-mem을 설치](https://github.com/crispebble/orbit-mem#설치)한다.

데이터 폴더는 서버의 디스크에 둔다. NFS 같은 네트워크 폴더에서는 SQLite의 잠금이 믿을 수 없다. 한 데이터 폴더에는 서버를 하나만 돌린다.

## 서버 설치

셋 가운데 하나를 고른다.

| 상황 | 방법 |
| --- | --- |
| Docker가 있고 80·443번 포트가 비어 있다 | [Docker와 Caddy](#docker와-caddy로-설치) |
| Docker가 있고 웹 서버가 이미 돈다 | [웹 서버가 이미 있을 때](#웹-서버가-이미-있을-때) |
| Docker를 쓰지 않는다 | [Docker 없이](#docker-없이-설치) |

### Docker와 Caddy로 설치

Docker와 Compose가 있는 서버에서 돌린다. 공개한 이미지는 없어서 서버에서 이미지를 짓는다.

```bash
git clone https://github.com/crispebble/orbit-mem.git
cd orbit-mem
echo 'ORBIT_DOMAIN=mem.example.com' > deploy/.env     # 자기 도메인으로. https:// 없이 이름만
echo 'TZ=Asia/Seoul' >> deploy/.env                   # 없으면 UTC
docker compose -f deploy/compose.yaml up -d --build
curl https://mem.example.com/healthz                  # {"ok":true}
```

`TZ`는 백업 파일 이름과 화면에 보이는 시각의 시간대다. Caddy가 인증서를 받고 새로 고친다. 서버의 8377번 포트는 밖으로 열리지 않는다. `healthz`가 답하지 않으면 `docker compose -f deploy/compose.yaml logs`를 본다.

이 문서에서 `orbit-mem-server …`라고 쓴 명령은 저장소 폴더에서 이렇게 돌린다.

```bash
docker compose -f deploy/compose.yaml exec -e ORBIT_LANG=ko orbit-mem-server orbit-mem-server user list
```

서버 명령의 답은 기본이 영어다. `ORBIT_LANG=ko`를 주면 한글로 나온다.

### 웹 서버가 이미 있을 때

Caddy 없이 서버만 띄운다. 서버는 `127.0.0.1:8377`에서만 듣는다. `deploy/.env`와 데이터 볼륨은 위와 같다.

```bash
git clone https://github.com/crispebble/orbit-mem.git
cd orbit-mem
echo 'ORBIT_DOMAIN=mem.example.com' > deploy/.env
echo 'TZ=Asia/Seoul' >> deploy/.env
docker compose -f deploy/compose.behind-proxy.yaml up -d --build
curl http://127.0.0.1:8377/healthz                    # {"ok":true}
```

이 방식에서는 이 문서의 `compose.yaml` 자리에 `compose.behind-proxy.yaml`을 넣는다.

앞의 웹 서버는 다음을 해야 한다.

- `mem.example.com`의 https를 맡아 `http://127.0.0.1:8377`로 넘긴다.
- Host(브라우저가 요청한 도메인 이름)를 바꾸지 않고 넘긴다. 바꾸면 로그인 화면이 421 오류를 낸다.
- `X-Forwarded-For`에 방문자의 주소를 스스로 적는다. 방문자가 보낸 값을 그대로 넘기지 않는다. 서버는 이 주소로 로그인 시도를 제한한다. 값이 없으면 모두가 한 주소로 세어져 제한을 함께 쓴다.
- 요청 본문을 1MB까지 받는다.

8377번 포트는 앞의 웹 서버를 거치지 않고는 밖이나 사설망에서 닿지 않게 한다. 서버는 사설 주소에서 온 요청의 `X-Forwarded-For`를 믿는다.

Caddy라면 `Caddyfile`에 이렇게 적는다.

```
mem.example.com {
	reverse_proxy 127.0.0.1:8377
}
```

nginx라면 이렇게 적는다.

```
server {
    listen 443 ssl;
    server_name mem.example.com;
    # ssl_certificate, ssl_certificate_key를 여기에 적는다
    client_max_body_size 1m;
    location / {
        proxy_pass http://127.0.0.1:8377;
        proxy_set_header Host $http_host;
        proxy_set_header X-Forwarded-For $remote_addr;
    }
}
```

웹 서버도 컨테이너라 `127.0.0.1`에 닿지 못하면, 그 컨테이너를 `orbit-mem_default` 네트워크에 붙이고 `orbit-mem-server:8377`로 넘긴다. 이 구성은 시험하지 않았다.

Caddy를 함께 띄운 설치에서 이 방식으로 바꿀 때는 `--remove-orphans`를 붙인다. 예전 Caddy 컨테이너를 없애 80·443번 포트를 비운다. 데이터는 남는다.

```bash
docker compose -f deploy/compose.behind-proxy.yaml up -d --build --remove-orphans
```

### Docker 없이 설치

[릴리스](https://github.com/crispebble/orbit-mem/releases)에서 `orbit-mem-server-<버전>-linux-<amd64|arm64>.tar.gz`와 `SHA256SUMS`를 받는다. `SHA256SUMS`로 확인하고 푼 폴더에서 돌린다.

```bash
sudo install -m 0755 orbit-mem-server /usr/local/bin/
sudo useradd --system --no-create-home --shell /usr/sbin/nologin orbit-mem
sudo cp orbit-mem-server.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now orbit-mem-server
```

로그인 화면을 열려면 공개 주소(사람과 앱이 접속하는 주소)를 준다. `sudo systemctl edit orbit-mem-server`를 열어 이렇게 적는다.

```ini
[Service]
ExecStart=
ExecStart=/usr/local/bin/orbit-mem-server serve --public-url https://mem.example.com
```

```bash
sudo systemctl restart orbit-mem-server
```

공개 주소를 주지 않으면 로그인 화면과 앱 연결이 없다. 컴퓨터는 [연결 코드](#연결-코드로-연결)로만 붙는다.

`curl http://127.0.0.1:8377/healthz`가 `{"ok":true}`면 서버가 돈다. 아니면 `journalctl -u orbit-mem-server`를 본다.

서버는 `127.0.0.1:8377`에서만 듣는다. 앞에 HTTPS를 두는 웹 서버의 설정과 지켜야 할 것은 [웹 서버가 이미 있을 때](#웹-서버가-이미-있을-때)와 같다. 앞단 없이 쓰려면 `serve --listen :443 --tls-cert 파일 --tls-key 파일`에 `--public-url`을 함께 준다. 함께 주는 서비스 파일의 사용자는 1024보다 낮은 포트를 열지 못한다. 같은 `sudo systemctl edit`에 권한 한 줄을 더한다.

```ini
[Service]
AmbientCapabilities=CAP_NET_BIND_SERVICE
ExecStart=
ExecStart=/usr/local/bin/orbit-mem-server serve --listen :443 --tls-cert 파일 --tls-key 파일 --public-url https://mem.example.com
```

관리 명령은 서버와 같은 사용자로 돌린다. 다른 사용자(root 포함)로 돌리면 서버가 쓸 수 없는 파일이 생길 수 있다.

```bash
sudo -u orbit-mem ORBIT_LANG=ko ORBIT_SERVER_DATA=/var/lib/orbit-mem-server orbit-mem-server user list
```

## 계정과 비밀번호

서버에서 계정을 만들고, 비밀번호를 정하는 코드를 만든다.

```bash
orbit-mem-server user add 민지
orbit-mem-server user password 민지
```

`user add`는 연결 코드도 함께 보인다. 로그인으로 연결할 것이면 쓰지 않아도 된다. 10분 뒤에 끝난다.

계정의 주인은 브라우저에서 `https://mem.example.com/password`를 연다. 코드를 넣고 비밀번호를 두 번 적는다.

- 코드는 30분 동안 한 번만 쓸 수 있다. 새 코드를 만들면 앞의 코드는 끝난다.
- 비밀번호는 15자 이상 128자 이하다.
- 비밀번호를 정하면 그 계정의 웹 로그인이 모두 끝나고, 로그인 대기도 풀린다.
- 「모든 연결 끊기」를 고르면 연결한 컴퓨터와 앱이 모두 끊긴다. 고르지 않으면 그대로 쓴다.

비밀번호를 잊었을 때도 `user password`로 새 코드를 만들어 같은 화면에서 정한다.

## 컴퓨터 연결

### 로그인으로 연결

연결할 컴퓨터에서 돌린다.

```bash
orbit-mem login https://mem.example.com
```

1. 브라우저가 열린다. 이름과 비밀번호를 넣는다.
2. 연결 이름을 확인하고 권한을 고른다. 처음에는 「읽기 전용」이 골라져 있다.
3. 「연결」을 누르고 터미널로 돌아간다. 컴퓨터가 서버의 기억을 받는다.

터미널은 10분 동안 기다린다. 「연결」을 누른 뒤에는 5분 안에 마쳐야 한다. 새 연결의 이름은 `--name`으로도 정한다.

### 브라우저가 없는 컴퓨터

SSH로 접속했거나 화면이 없는 Linux에서는 브라우저를 열지 않고 주소만 보인다. 브라우저를 직접 고르고 싶으면 `--no-browser`를 붙인다.

```bash
orbit-mem login https://mem.example.com --no-browser
```

1. 보이는 주소를 다른 기기의 브라우저에서 열고, 로그인해 「연결」을 누른다.
2. 브라우저가 `http://127.0.0.1:…`로 넘어가며 「열 수 없음」 화면을 낸다. 그 주소는 연결하려는 컴퓨터 자신을 가리키기 때문이다.
3. 주소 창의 주소 전체를 복사해 터미널에 붙여 넣고 Enter를 누른다. 이 주소에는 로그인 코드가 있으니 남에게 보내지 않는다.

붙여 넣기는 사람이 직접 연 터미널에서만 된다. 스크립트나 AI 도구가 명령을 돌려 입력을 넣을 수 없는 곳에서는, 같은 컴퓨터의 브라우저로 열어야만 끝난다. 그것도 안 되면 연결 코드를 쓴다.

### 다시 로그인해 권한 바꾸기

연결한 컴퓨터에서 `orbit-mem login`을 주소 없이 다시 돌리면 같은 서버에 다시 로그인한다. 화면에서 권한을 새로 고를 수 있다. 연결, 클라우드에 두기로 고른 것, 받아 둔 사본은 그대로다. 끊긴 연결도 같은 계정으로 로그인하면 같은 연결로 되살아난다. 이때는 「읽기 전용」이 골라져 있다.

다른 계정이나 다른 서버에 붙으려면 먼저 `orbit-mem disconnect`를 한다.

### 연결 코드로 연결

브라우저 로그인 없이 한 번만 쓰는 코드로도 연결한다. 코드는 10분 동안 쓸 수 있다. 서버나, 읽기와 쓰기로 이미 연결한 컴퓨터에서 만든다.

```bash
orbit-mem-server user code 민지                 # 서버에서. 읽기 전용은 --read-only
orbit-mem cloud code                            # 연결한 컴퓨터에서. 읽기 전용은 --read-only
orbit-mem connect https://mem.example.com       # 새 컴퓨터에서. 코드를 물으면 넣는다
```

권한은 코드를 만들 때 정한다. 아무것도 붙이지 않으면 읽기와 쓰기다.

### 클라우드에 둘 것 고르기

연결만으로는 어떤 기억도 서버로 가지 않는다. 각 컴퓨터에서 그 컴퓨터가 클라우드에 저장할 것을 고른다.

```bash
orbit-mem cloud add                # 이 폴더의 저장소
orbit-mem cloud add product:orbit  # 제품 하나
orbit-mem cloud add --personal     # 모든 일에 적용되는 기억
orbit-mem cloud push --dry-run     # 이미 있던 기억 가운데 옮길 것 보기
orbit-mem cloud push               # 옮기기
orbit-mem cloud status             # 연결, 권한, 고른 것, 마지막으로 받은 때
```

- 클라우드의 기억은 읽기용 사본으로 컴퓨터에 받아 둔다. 그래서 서버가 꺼져 있어도 회상(AI가 일하는 중에 기억을 떠올리는 것)은 된다.
- 클라우드에 둘 기억의 저장과 고침은 서버가 받아야 끝난다. 서버에 닿지 않으면 오류이고, 컴퓨터에 대신 저장하지 않는다.
- 연결하기 전에 켜 둔 AI 세션은 새로 연다.

## claude.ai와 휴대폰 앱

claude.ai는 원격 MCP(AI 앱이 바깥의 도구를 쓰는 표준 방식)로 붙는다. claude.ai에서는 이런 연결 설정을 커넥터라고 부른다. 주소는 `https://mem.example.com/mcp`다. 앱은 서버에 있는 기억만 본다. 컴퓨터에만 있는 기억은 `cloud add`와 `cloud push`로 먼저 올린다.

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

| 할 일 | 읽기 전용 | 읽기와 쓰기 |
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

systemd에서는 `sudo systemctl edit`의 `ExecStart` 줄에 붙인다. Docker에서는 `deploy/compose.local.yaml` 파일을 만들어 명령 전체를 다시 적는다. 아래는 앱 연결을 닫는 예다.

```yaml
services:
  orbit-mem-server:
    command: ["serve", "--listen", "0.0.0.0:8377", "--public-url", "https://${ORBIT_DOMAIN}", "--no-apps"]
```

```bash
docker compose -f deploy/compose.yaml -f deploy/compose.local.yaml up -d
```

그 뒤의 `up` 명령에도 `-f deploy/compose.local.yaml`을 붙인다. 빼면 원래 명령으로 돌아간다.

## 권한 바꾸기와 연결 끊기

### 읽기 전용 연결

읽기 전용 연결은 서버의 기억과 계정을 바꾸지 못한다. 자기 연결을 끊는 것만 된다. 서버가 막는다.

읽기 전용 컴퓨터에서는 이렇게 된다.

- 찾기와 회상은 같다.
- 새 기억은 그 컴퓨터에만 저장한다. 저장의 답에 「이 연결은 읽기 전용이라 이 기기에만 저장했습니다」가 붙는다.
- 클라우드의 기억을 고치거나 지우면 「이 연결은 읽기 전용이라 바꾸지 않았습니다」는 오류가 난다. 컴퓨터에도 쓰지 않는다. `cloud add`, `cloud push`, `cloud code`도 같다.
- `cloud devices`는 「읽기 전용 연결은 기기 목록을 볼 수 없습니다」로 끝난다.
- 클라우드에 두기로 고른 것은 남는다. 그동안 컴퓨터에 쌓인 기억은 자동으로 올라가지 않는다. `cloud status`가 개수를 보인다. 읽기와 쓰기가 된 뒤 `cloud push`로 올린다.

### 바꾸고 끊기

`https://mem.example.com`에 로그인하면 연결 목록이 보인다. 연결마다 이름, 종류, 권한, 마지막 사용이 있다. 권한을 바꾸거나 끊는다. 읽기와 쓰기로 올릴 때는 비밀번호를 다시 묻는다. 로그인은 12시간 남고, 화면에서 로그아웃할 수 있다.

명령으로도 한다. `<연결 id>`는 `device list`에 나온다.

```bash
orbit-mem-server device list 민지
orbit-mem-server device access 민지 <연결 id> read    # 또는 write
orbit-mem-server device revoke 민지 <연결 id>
orbit-mem cloud devices                               # 읽기와 쓰기인 컴퓨터에서
orbit-mem cloud devices revoke <연결 id>              # 다른 연결을 끊는다
```

바꾸거나 끊은 것은 서버에서 그 연결의 다음 요청부터 적용된다. 컴퓨터는 서버의 답을 받아야 새 권한을 안다.

읽기 전용이라고 알고 있는 컴퓨터는 저장하거나 서버의 것을 바꿀 때 서버에 권한을 다시 확인한다. 그래서 읽기와 쓰기로 올리면 다음 저장부터 고른 것의 새 기억이 서버로 간다. 찾기와 회상은 묻지 않는다.

서버에 닿지 않으면 마지막으로 안 권한을 따른다. 저장은 답을 2초까지 기다린다. 2초 안에 답이 없었으면 1분 동안의 저장은 다시 묻지 않는다. 그래서 네트워크가 없어도 저장마다 느려지지 않는다. `cloud add`처럼 사람이 돌린 명령은 30초까지 기다린다.

끊긴 컴퓨터는 이렇게 된다.

- 세션을 시작할 때 서버가 거절했다는 알림이 나온다.
- 클라우드에 둘 기억을 저장하거나 클라우드의 기억을 고치면 끊겼다는 오류가 난다. 컴퓨터에도 저장하지 않는다. 읽기 전용이었던 컴퓨터도 같다.
- 받아 둔 사본은 지워지지 않는다. 그 컴퓨터는 그 기억을 계속 읽는다. 서버에서 지울 방법은 없다.

컴퓨터 쪽에서 스스로 끊으려면 `orbit-mem disconnect`를 쓴다. `--keep`은 클라우드의 기억을 컴퓨터로 가져오고, `--drop`은 받아 둔 사본만 지운다. 서버의 기억은 남는다.

## 서버 관리 명령

| 명령 | 하는 일 |
| --- | --- |
| `serve [--listen 주소] [--public-url 주소] [--app 주소] [--app-id 이름=주소] [--no-apps] [--tls-cert 파일 --tls-key 파일] [--backup-keep 날수]` | 서버를 돌린다 |
| `user add <이름> [--read-only]` | 계정을 만들고 연결 코드를 보인다. `--read-only`는 그 코드의 권한이다 |
| `user list` | 계정 목록 |
| `user code <이름> [--read-only]` | 컴퓨터 하나를 연결할 코드(10분, 한 번) |
| `user password <이름>` | 비밀번호를 정하는 코드(30분, 한 번) |
| `user disable <이름>` · `user enable <이름>` | 계정을 멈추고 다시 켠다. 멈추면 로그인, 연결, 코드가 모두 거절된다. 기억은 남는다 |
| `device list <이름>` | 연결한 컴퓨터와 앱, 각각의 권한 |
| `device access <이름> <연결 id> read\|write` | 권한을 바꾼다 |
| `device revoke <이름> <연결 id>` | 연결을 끊는다 |
| `backup` · `backup list <이름>` · `backup restore <이름> <사본> [--yes]` | 지금 백업, 사본 목록, 되살리기 |
| `version` | 버전 |

모든 명령은 `--data <폴더>`(없으면 환경 변수 `ORBIT_SERVER_DATA`)와 `--json`을 받는다. 관리 명령은 서버가 도는 동안에도 쓸 수 있다.

## 백업과 되살리기

서버는 하루 한 번 사본을 만들고 최근 14일 것을 남긴다. 날수는 `--backup-keep`으로 바꾸고, 0이면 만들지 않는다. 기한이 지난 기억을 치우는 하루 정리도 서버가 한다.

```
<데이터 폴더>/server.db                                   계정과 연결(토큰은 해시만)
<데이터 폴더>/backups/server-YYYYMMDD.sqlite              그 하루 사본
<데이터 폴더>/backups/before-accounts-2-<시각>.sqlite     0.27.0에서 올리기 전 사본
<데이터 폴더>/spaces/<공간>/memory.db                      한 계정의 기억
<데이터 폴더>/spaces/<공간>/backups/memory-*.sqlite.gz     그 하루 사본
```

이 사본은 같은 디스크에 있다. 디스크가 망가질 때를 대비해 다른 곳으로도 옮긴다. 도는 중인 `*.db` 파일을 그대로 복사하면 깨진 사본이 될 수 있으니 `backups` 폴더만 옮긴다. 사본의 기억은 암호화되어 있지 않다.

```bash
docker compose -f deploy/compose.yaml exec orbit-mem-server orbit-mem-server backup
docker compose -f deploy/compose.yaml exec -T orbit-mem-server \
  sh -c 'cd /data && tar -czf - backups spaces/*/backups' > orbit-mem-backup.tar.gz
```

### 한 계정의 기억 되살리기

서버를 끄지 않고 되살린다. `--yes` 없이 돌리면 무엇으로 바뀌는지만 보인다. 바꾸기 전 기억도 사본으로 남는다. 연결한 컴퓨터는 다음에 받을 때 처음부터 다시 받는다.

```bash
orbit-mem-server backup list 민지
orbit-mem-server backup restore 민지 memory-20261230.sqlite.gz --yes
```

### 서버를 새로 만들 때

묶음을 빈 데이터 폴더에 풀고, `server-*.sqlite` 하나를 `server.db`로 복사한다. 새 서버에 저장소를 받고 `deploy/.env`를 만든 뒤, 서버를 켜기 전에 돌린다. `server-20261230.sqlite`는 묶음에 있는 파일 이름으로 바꾼다.

```bash
docker compose -f deploy/compose.yaml build
docker compose -f deploy/compose.yaml run --rm --no-deps -T --entrypoint sh orbit-mem-server \
  -c 'cd /data && tar -xzf - && cp backups/server-20261230.sqlite server.db' < orbit-mem-backup.tar.gz
docker compose -f deploy/compose.yaml up -d
```

그다음 계정마다 `backup list`와 `backup restore`를 돌린다.

옛 `server.db` 사본으로 돌아가면 그 뒤에 끊은 연결이 다시 살아난다. `device list`로 확인한다.

`orbit-mem forget`으로 완전히 지운 기억도 이미 만든 사본에는 남는다. 하루 사본에서는 보관 날수가 지나야 사라진다. 올리기나 되살리기 전에 남긴 `before-*.sqlite`는 서버가 지우지 않으니, 필요 없으면 직접 지운다.

## 새 버전으로 올리기

서버를 먼저 올리고 컴퓨터를 올린다. 컴퓨터는 `orbit-mem update`로 올린다.

```bash
git pull
docker compose -f deploy/compose.yaml up -d --build
```

`--build`를 빼면 예전 이미지로 뜬다. Docker 없이 설치했으면 새 릴리스의 `orbit-mem-server`와 `orbit-mem-server.service`를 설치할 때처럼 덮어 놓고 `sudo systemctl daemon-reload`, `sudo systemctl restart orbit-mem-server`를 돌린다. `systemctl edit`로 적은 것은 남는다.

기억의 저장 형식이 바뀌는 버전이면 서버는 기억 공간을 처음 여는 때에 사본(`before-schema-*.sqlite`)을 남기고 올린다. 한 번 올린 기억은 옛 버전이 열지 못한다.

### 0.27.0에서 0.28.0으로

올리기 전에 `deploy/.env`를 확인한다.

- `ORBIT_DOMAIN`은 `https://` 없이 이름만 적혀 있어야 한다.
- `TZ`를 넣지 않으면 시각이 UTC다.

올리면 이렇게 된다.

- 서버가 `server.db`를 올리기 전에 `backups/before-accounts-2-<시각>.sqlite`를 남긴다. 사본을 만들지 못하면 올리지 않는다.
- 계정, 연결, 기억은 남는다. 예전 연결은 읽기와 쓰기다.
- 계정 이름은 글자를 적는 방식(유니코드의 조합)과 대소문자가 달라도 같은 이름으로 본다. 이 기준으로 두 계정의 이름이 겹치면, 나중에 만든 계정의 이름 뒤에 ` 2` 같은 번호가 붙는다. 올릴 때 서버 기록에 그런 계정이 몇 개인지 남는다. 이름은 남기지 않으니 `user list`로 확인한다.
- 도메인에서 로그인 화면이 열린다. 계정에는 아직 비밀번호가 없으니 `user password`로 정한다.
- 0.27.0 서버는 새 `server.db`를 열지 못한다.

컴퓨터와 서버의 버전이 다를 때는 이렇게 된다.

| 상황 | 결과 |
| --- | --- |
| 0.27.0 컴퓨터, 새 서버 | 그대로 쓴다. `login`은 없다. 읽기 전용으로 바꾸면 저장이 오류로 끝나고 컴퓨터에도 저장하지 않는다 |
| 새 컴퓨터, 0.27.0 서버 | `connect`는 된다. `login`은 「이 서버에는 로그인이 없습니다」로 끝난다. `cloud code --read-only`는 오류가 난다 |

### 0.27.0으로 돌아가기

올리기 전 사본이 있어야 한다. 사본 뒤에 만든 계정과 연결은 사라진다. 그 뒤에 끊은 연결은 다시 살아난다. 기억 파일은 그대로 쓴다. 0.28.0이 만든 `server-*.sqlite`는 0.27.0이 열지 못하니 쓰지 않는다.

저장소 폴더에서 돌린다. 먼저 서버를 멈추고 사본 이름을 확인한다.

```bash
docker compose -f deploy/compose.yaml stop orbit-mem-server
docker compose -f deploy/compose.yaml run --rm --no-deps --entrypoint sh orbit-mem-server -c 'ls /data/backups'
```

지금의 `server.db`와 `-wal`, `-shm` 파일을 `aside` 폴더로 치우고, 사본을 `server.db`로 놓는다. `<시각>`은 위에서 본 값이다.

```bash
docker compose -f deploy/compose.yaml run --rm --no-deps --entrypoint sh orbit-mem-server \
  -c 'cd /data && mkdir aside && mv server.db* aside/ && cp backups/before-accounts-2-<시각>.sqlite server.db'
git checkout v0.27.0
docker compose -f deploy/compose.yaml up -d --build
docker compose -f deploy/compose.yaml exec orbit-mem-server orbit-mem-server device list 민지
```

마지막 명령으로 연결을 확인하고, 다시 살아난 것은 `device revoke`로 끊는다. 0.27.0에는 `compose.behind-proxy.yaml`이 없다. 다시 올릴 때는 `git checkout main` 뒤에 `up -d --build`를 돌린다.

Docker 없이 설치했으면 서버를 멈추고, `orbit-mem` 사용자로 같은 파일 옮기기를 한 뒤 0.27.0 실행 파일을 설치한다. `sudo systemctl edit`로 적은 `ExecStart`는 지운다. 0.27.0은 `--public-url`을 모른다.

## 알아 둘 것

### 누가 무엇을 보나

- 서버를 돌리는 사람은 모든 계정의 기억을 읽을 수 있다. 서버 안의 기억은 암호화되어 있지 않다. 믿는 사람의 서버만 쓴다.
- 비밀 값이 들어 있는 글은 컴퓨터가 보내기 전에 거절하고 서버도 거절한다.
- 대화의 활동 기록은 서버로 가지 않는다.
- 서버 기록에는 요청한 길, 상태, 연결 id, 걸린 시간과 서버의 오류가 남는다. 기억의 글, 비밀번호, 토큰, 코드는 남기지 않는다. 기록의 시각은 UTC다.

### 시도 제한

| 대상 | 제한 |
| --- | --- |
| 로그인, 비밀번호 정하기, 권한 올리기 | 한 주소에서 1분에 합쳐 10번 |
| 한 계정의 틀린 비밀번호 | 5번 틀리면 15분 동안 새 로그인 거절. 이미 연결한 컴퓨터와 앱은 계속 쓴다 |
| 연결 코드 입력 | 한 주소에서 1분에 10번 |
| 연결 하나의 요청 | 1분에 300번 |

### 언제까지 쓸 수 있나

| 대상 | 기간 |
| --- | --- |
| 연결 코드 | 10분, 한 번 |
| 비밀번호 코드 | 30분, 한 번 |
| 연결 목록의 웹 로그인 | 12시간 |
| 연결을 허락하는 화면의 로그인 | 10분. 브라우저에 남지 않는다 |
| 컴퓨터 연결 | 끊을 때까지 |
| 앱 연결 | 90일 동안 쓰지 않으면 다시 로그인 |

### 아직 없는 것

- 서버에 닿지 않는 동안의 클라우드 저장
- 스스로 가입하기
- 사용자끼리의 기억 공유

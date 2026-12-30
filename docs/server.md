# orbit-mem-server 설치와 운영

`orbit-mem-server`는 여러 기기가 함께 쓰는 기억을 맡는 서버다. 계정마다 기억 공간이 하나씩 따로 있고, 계정끼리는 서로의 기억을 볼 수 없다. 기기의 `orbit-mem`은 그대로 쓰고, 클라우드에 두기로 고른 기억만 서버로 간다. 서버 없이 쓰던 사람은 바뀌는 것이 없다.

가입 화면과 비밀번호는 없다. 서버를 돌리는 사람이 명령으로 계정을 만들고, 한 번만 쓰는 연결 코드를 기기에 넣는다.

## 준비할 것

- 늘 켜 둘 컴퓨터 한 대. Linux 서버(amd64나 arm64)나 맥이면 된다. 도메인 없이 집의 맥에 두려면 아래 「맥에 설치」만 보면 된다. 기억은 SQLite 파일이라 따로 데이터베이스를 두지 않는다.
- 그 서버를 가리키는 도메인 이름. 기기는 `https://` 주소로만 연결한다. 예외는 자기 컴퓨터(`http://localhost`)뿐이다.
- 밖에서 닿는 80번과 443번 포트. 80번은 Caddy가 인증서를 받을 때 쓴다.

데이터 폴더는 서버의 디스크에 둔다. NFS 같은 네트워크 폴더에서는 SQLite의 잠금이 믿을 수 없다. 한 데이터 폴더에는 서버를 하나만 돌린다.

## Docker로 설치

Docker와 Compose가 있는 서버에서 돌린다. 공개한 이미지는 아직 없어서 서버에서 이미지를 짓는다.

```bash
git clone https://github.com/crispebble/orbit-mem.git
cd orbit-mem
echo 'ORBIT_DOMAIN=mem.example.com' > deploy/.env     # 자기 도메인으로
docker compose -f deploy/compose.yaml up -d --build
curl https://mem.example.com/healthz                  # {"ok":true}
```

Caddy가 인증서를 받고 새로 고친다. 서버의 8377번 포트는 밖으로 열리지 않는다.

아래에서 `orbit-mem-server …`라고 쓴 명령은 이렇게 돌린다.

```bash
docker compose -f deploy/compose.yaml exec orbit-mem-server orbit-mem-server user list
```

## Docker 없이 설치

릴리스의 `orbit-mem-server-<판>-linux-<amd64|arm64>.tar.gz`를 `SHA256SUMS`로 확인하고 푼 폴더에서 돌린다.

```bash
sudo install -m 0755 orbit-mem-server /usr/local/bin/
sudo useradd --system --no-create-home --shell /usr/sbin/nologin orbit-mem
sudo cp orbit-mem-server.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now orbit-mem-server
```

서버는 `127.0.0.1:8377`에서만 듣는다. 앞에 HTTPS를 두는 가장 짧은 길은 Caddy다. `/etc/caddy/Caddyfile`에 이렇게 적는다.

```
mem.example.com {
	reverse_proxy 127.0.0.1:8377
}
```

다른 앞단(nginx 등)은 `X-Forwarded-For`의 끝에 손님의 주소를 붙여야 하고, 요청 본문을 1MB까지 받아야 한다. 앞단 없이 쓰려면 `serve --listen :443 --tls-cert 파일 --tls-key 파일`로 돌린다.

관리 명령은 서버와 같은 사용자로 돌린다. 다른 사용자(root 포함)로 돌리면 서버가 쓸 수 없는 파일이 생길 수 있다.

```bash
sudo -u orbit-mem ORBIT_SERVER_DATA=/var/lib/orbit-mem-server orbit-mem-server user list
```

## 맥에 설치

집에 켜 둔 맥(맥미니 등)을 서버로 쓰는 법이다. 도메인을 사거나 공유기의 포트를 열지 않는다. HTTPS 주소는 [Tailscale](https://tailscale.com/)이 만들고, 자기 Tailscale 네트워크에 들어온 기기만 닿는다.

1. 맥과 연결할 기기 모두에 Tailscale을 설치하고 같은 계정으로 로그인한다. 관리 화면의 DNS에서 MagicDNS와 HTTPS Certificates를 켠다. 인증서를 만들면 그 맥의 이름과 네트워크 이름이 공개 인증서 기록에 남는다.
2. 서버 실행 파일을 둔다. 릴리스에 `orbit-mem-server-<판>-darwin-<arm64|amd64>.tar.gz`가 있으면 받아서 `~/.local/bin`에 넣는다. 0.27.0에는 맥용 묶음이 없으니 Go로 짓는다.

   ```bash
   mkdir -p ~/.local/bin
   GOBIN=~/.local/bin go install github.com/crispebble/orbit-mem/cmd/orbit-mem-server@v0.27.0
   ```

3. 로그인하면 저절로 켜지게 한다. 맥용 묶음에 든 `com.orbit-mem.server.plist`를 쓰거나 첫 줄로 받는다.

   ```bash
   curl -fsSLO https://raw.githubusercontent.com/crispebble/orbit-mem/main/deploy/com.orbit-mem.server.plist
   mkdir -p ~/Library/LaunchAgents ~/Library/Logs
   mkdir -p -m 700 ~/.orbit-mem-server
   sed "s|__HOME__|$HOME|g" com.orbit-mem.server.plist > ~/Library/LaunchAgents/com.orbit-mem.server.plist
   launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.orbit-mem.server.plist
   curl http://127.0.0.1:8377/healthz                  # {"ok":true}
   ```

4. Tailscale 안에서만 닿는 HTTPS 주소를 연다. 다시 켜도 이어진다.

   ```bash
   tailscale serve --bg --https=443 http://127.0.0.1:8377
   tailscale serve status                              # https://<맥 이름>.<네트워크>.ts.net
   ```

5. 아래 「계정을 만들고 기기를 연결」을 따른다. 서버 주소는 위의 `https://….ts.net`이고, 관리 명령에는 `--data ~/.orbit-mem-server`를 붙인다. 서버인 맥 자신은 `orbit-mem connect http://localhost:8377`로 연결해도 된다.

- `tailscale serve`를 쓴다. `tailscale funnel`은 인터넷 전체에 여는 명령이다.
- 맥이 잠들면 서버도 멈춘다. 시스템 설정의 「에너지」에서 자동으로 잠자지 않게 한다.
- 맥을 다시 켠 뒤에는 한 번 로그인해야 서버와 Tailscale 앱이 켜진다.
- 기록은 `~/Library/Logs/orbit-mem-server.log`에 남는다. 멈추려면 `launchctl bootout gui/$(id -u)/com.orbit-mem.server`를 돌린다.
- 새 판은 실행 파일을 바꾼 뒤 `launchctl kickstart -k gui/$(id -u)/com.orbit-mem.server`로 다시 켠다.

## 계정을 만들고 기기를 연결

서버에서 계정을 만든다. 연결 코드가 함께 나온다. 코드는 10분 동안 한 번만 쓸 수 있다.

```bash
orbit-mem-server user add 민지
```

첫 기기에서 연결하고 코드를 넣는다.

```bash
orbit-mem connect https://mem.example.com
```

연결만으로는 아무 기억도 서버로 가지 않는다. 클라우드에 둘 것을 고른다.

```bash
orbit-mem cloud add                # 이 폴더의 저장소
orbit-mem cloud add product:orbit  # 제품 하나
orbit-mem cloud add --personal     # 모든 일에 적용되는 기억
orbit-mem cloud push --dry-run     # 이미 있던 기억 가운데 옮길 것 보기
orbit-mem cloud push               # 옮기기
```

둘째 기기의 코드는 이미 연결한 기기에서도 만든다. 둘째 기기에서도 `cloud add`로 그 기기가 클라우드에 저장할 것을 고른다.

```bash
orbit-mem cloud code                          # 첫 기기에서
orbit-mem connect https://mem.example.com     # 둘째 기기에서
```

`orbit-mem cloud status`는 연결과 마지막으로 받은 때를 보인다. 회상은 받아 둔 사본을 읽으므로 서버가 꺼져 있어도 된다. 클라우드에 저장하기는 서버가 꺼져 있으면 오류로 끝나고, 조용히 이 기기에 저장하지 않는다. 연결 앞에 켜 둔 AI 세션은 새로 연다.

연결을 끊을 때는 `orbit-mem disconnect --keep`(클라우드의 기억을 이 기기로 가져온다)이나 `--drop`(받아 둔 사본만 지운다)을 쓴다. 서버의 기억은 그대로 남는다.

## 계정과 기기 관리

| 명령 | 하는 일 |
| --- | --- |
| `orbit-mem-server user add <이름>` · `user list` | 계정 만들기, 목록 |
| `orbit-mem-server user code <이름>` | 기기 하나를 연결할 새 코드 |
| `orbit-mem-server user disable <이름>` · `user enable <이름>` | 계정 멈추기, 다시 켜기. 기억은 지우지 않는다 |
| `orbit-mem-server device list <이름>` · `device revoke <이름> <기기 id>` | 기기 목록, 잃어버린 기기 끊기. 끊은 기기의 토큰은 바로 쓸 수 없지만, 그 기기에 이미 있는 사본은 지울 수 없다 |
| `orbit-mem-server backup` · `backup list <이름>` · `backup restore <이름> <사본> [--yes]` | 지금 백업, 사본 목록, 되살리기 |
| `orbit-mem-server serve [--listen 주소] [--tls-cert 파일 --tls-key 파일] [--backup-keep 날수]` | 서버 |

모든 명령은 `--data <폴더>`(없으면 환경 변수 `ORBIT_SERVER_DATA`)와 `--json`을 받는다. 명령은 서버가 도는 동안에도 쓸 수 있다.

## 백업과 되살리기

서버는 공간마다 하루 한 번 사본을 만들고 최근 14일 것을 남긴다. 날수는 `--backup-keep`으로 바꾸고, 0이면 만들지 않는다. 기한이 지난 기억 치우기 같은 하루 정리도 서버가 한다.

```
<데이터 폴더>/server.db                                   계정과 기기(토큰은 해시만)
<데이터 폴더>/backups/server-YYYYMMDD.sqlite              그 하루 사본
<데이터 폴더>/spaces/<공간>/memory.db                      한 계정의 기억
<데이터 폴더>/spaces/<공간>/backups/memory-*.sqlite.gz     그 하루 사본
```

**이 사본은 같은 디스크에 있다.** 디스크가 망가질 때를 대비해 다른 곳으로도 옮긴다. 도는 중인 `*.db` 파일을 그대로 복사하면 깨진 사본이 될 수 있으니 `backups` 폴더만 옮긴다. 사본의 기억은 암호화되어 있지 않다.

```bash
docker compose -f deploy/compose.yaml exec orbit-mem-server orbit-mem-server backup
docker compose -f deploy/compose.yaml exec orbit-mem-server \
  sh -c 'cd /data && tar -czf - backups spaces/*/backups' > orbit-mem-backup.tar.gz
```

한 계정의 기억은 서버를 끄지 않고 되살린다. 먼저 무엇으로 바뀌는지 보이고, `--yes`를 붙여야 바꾼다. 바꾸기 전 기억도 사본으로 남는다. 연결된 기기는 다음에 받을 때 처음부터 다시 받는다.

```bash
orbit-mem-server backup list 민지
orbit-mem-server backup restore 민지 memory-20261230.sqlite.gz --yes
```

서버를 통째로 새로 만들 때는 서버를 멈춘 채 빈 데이터 폴더에 묶음을 풀고, `backups`의 `server-*.sqlite`를 `server.db`로 복사하고, 서버를 켠 뒤 계정마다 `backup restore`를 돌린다. `server.db`를 옛 사본으로 돌리면 그 뒤에 끊은 기기가 다시 살아나니 `device list`로 확인한다.

`orbit-mem forget`으로 완전히 지운 기억도 이미 만든 사본에는 남고, 보관 날수가 지나야 하루 사본에서 사라진다. 되살리기나 판 올리기 전에 남긴 `before-*.sqlite`는 서버가 지우지 않으니 필요 없으면 직접 지운다.

## 새 판으로 올리기

서버를 먼저 올리고 기기를 올린다(`orbit-mem update`). 스키마가 오르는 판이면 서버는 공간을 처음 여는 때에 사본(`before-schema-*.sqlite`)을 남기고 올린다. 한 번 올린 기억은 옛 판이 열지 못한다.

```bash
git pull
docker compose -f deploy/compose.yaml up -d --build
```

## 알아 둘 것

- 서버를 돌리는 사람은 모든 계정의 기억을 읽을 수 있다. 서버 안의 기억은 암호화되어 있지 않다. 믿는 사람의 서버만 쓴다.
- 비밀 값이 들어 있는 글은 기기가 보내기 전에 거절하고 서버도 거절한다.
- 서버의 기록에는 길, 상태, 기기 id, 걸린 시간만 남는다. 기억의 글, 토큰, 연결 코드는 남지 않는다.
- 대화의 활동 기록은 서버로 가지 않는다.
- 네트워크가 끊긴 동안의 저장, 웹 화면, 가입, 사용자끼리의 기억 공유는 아직 없다.

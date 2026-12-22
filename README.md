# orbit-mem

저장소 `crispebble/orbit-mem`이다(2026-11-08 `onidot-labs`에서 옮겨 왔다). 이 컴퓨터의 AI 호스트(Claude Code·Codex, 그리고 훅·MCP 없이 `orbit-mem inject`·`orbit-mem tool`로 붙는 호스트)가 함께 쓰는 공유 기억 시스템 `orbit-mem`(Go 실행 파일 하나)을 담는다. 기억과 그 출처, 호스트 세션의 활동 기록, 그리고 이것들을 호스트에 붙이는 MCP 서버와 훅이다. 서버와 상주 프로세스는 없다.

`orbit-mem`은 모델이나 헤드리스 호스트를 부르지 않는다(`TestNoHostCalls`가 지킨다). 다른 제품(하네스·Atlas 등)의 이름도 판정에 쓰지 않는다. 판단이 필요한 저장은 일하는 중인 호스트 AI가 `memory_save`로 한다. 모델 없이 되는 정리(증거 확정, 기한 지난 기억 낡음, 효과 판정과 해로운 자동 변경 되돌리기 등)는 세션 시작 훅이 하루 한 번 뒤에서 돌린다(아래 「하루 정리」). 세션의 대화를 읽어야 하는 정리(교정·따름 판정, 중복 합침, 낡은 기억)는 호스트 세션이 정리 에이전트를 띄워 맡긴다(아래 「배우는 정리」): orbit-mem은 그 에이전트에게 줄 재료와 결과 검증·적용만 하고 모델은 부르지 않는다. 모델 회고(하루·주간·세션 끝 회고, 회고 저장 API `retro-store`)는 2026-11-08 사용자 결정으로 걷어냈다(보관 태그 `archive/retro-2026-11-08`). 개인 내용 없이 공개할 수 있게 만든다. 버전은 0.x를 쓴다.

`orbit-mem`은 자기 Claude Code·Codex 플러그인 `orbit-mem`(기억 MCP 서버, 훅[Claude Code는 일곱, Codex는 다섯: 아래 `hook` 행], 스킬 `memory`·`proposals`, Claude Code에는 정리 에이전트 `cleanup`도)을 Go로 직접 빌드하고 호스트에 등록한다. 다른 플러그인 없이 혼자 설치된다. 이 저장소 자체가 Claude Code 플러그인 마켓이다(아래 「설치」).

## AI 에이전트가 설치할 때

사용자가 AI 에이전트(Claude Code·Codex 등)에게 「orbit-mem 깔아 줘」라고 하면 에이전트는 이 순서를 따른다. **무엇을 끌지는 사용자가 정한다.** 에이전트는 묻기만 하고, 동의한 것만 명령으로 적용한다. 설정 파일을 손으로 고치지 않는다.

1. 실행 파일을 받는다(아래 「릴리스」).
2. `./orbit-mem install --json`을 실행한다. stdout은 성공이든 실패든 JSON 하나다(진행 줄은 stderr): `{ok, error?, dryRun, binary, home, steps, askUser, warnings}`. 종료 코드는 0(설치함·`--dry-run`이면 보이기만 함, `askUser`가 있어도 0), 1(설치 실패, `error`에 이유), 2(인자가 틀림)다. `warnings`는 겹침 판정에서 읽지 못한 파일과 그 이유이고, 판정은 나머지 파일로 이어 간다.
3. `askUser`의 항목마다 `question`(필요하면 `reason`)을 사용자에게 그대로 묻는다. 항목은 orbit-mem과 겹치는 기억 시스템이다(아래 「겹치는 기억」). 둘이 함께 돌면 같은 것을 따로 저장·회상해 규칙이 두 번 들어가거나 바꾼 결정의 옛 판이 다시 나온다.
4. 사용자가 동의한 항목만 그 `apply` 명령을 실행한다(대개 `orbit-mem host-memory off --only <id>`, Claude Code MCP 서버는 `claude mcp remove …`). `blockedBy`가 있는 항목은 프로젝트·관리 설정이 켠 것이라 `apply`가 비어 있다: 그 파일의 주인이 정한다고 사용자에게 알린다. 모두 유지하겠다고 하면 `keep` 명령(`orbit-mem config set hostMemory keep`)을 실행해 다시 묻지 않게 한다. orbit-mem이 끈 것은 `orbit-mem host-memory on`이 되돌리고, 기억 파일은 어느 쪽에서도 지우지 않는다.
5. `orbit-mem doctor`로 확인한다.

`install --json`에 `askUser`가 비어 있으면 물을 것이 없다. 설치 뒤에도 겹치는 기억이 켜져 있으면(사용자가 아직 정하지 않음) 사람이 있는 세션의 시작 문맥 끝에 같은 질문을 하라는 한 줄이 붙는다. 명세: Atlas 설계 · orbit-mem 2판 17절.

### 겹치는 기억

`orbit-mem host-memory status`·`doctor`·`install`·세션 시작 훅은 같은 판정을 쓴다.

| id | 무엇 | 켜짐 판정 | `off` |
| --- | --- | --- | --- |
| `claude-auto-memory` | Claude Code 자체 기억 | `autoMemoryEnabled`를 Claude Code 설정 우선순위대로 읽는다: 관리(`managed-settings.json` 뒤 `managed-settings.d/*.json` 알파벳 순) > 프로젝트 로컬(git 루트의 `.claude/settings.local.json`) > 공유 프로젝트(지금 폴더의 `.claude/settings.json`) > 사용자(`~/.claude/settings.json`). 아무도 정하지 않으면 켜짐, `CLAUDE_CODE_DISABLE_AUTO_MEMORY=1`(환경 또는 설정의 `env` 블록)이면 꺼짐 | 사용자 설정에 `autoMemoryEnabled`·`autoDreamEnabled` false |
| `claude-plugin:<id>` | Claude Code의 기억 플러그인 | `enabledPlugins.<id>`를 같은 우선순위로 | 사용자 설정에 `enabledPlugins.<id>` false |
| `claude-mcp:<이름>` | Claude Code의 기억 MCP 서버 | `~/.claude.json`의 `mcpServers`(user)·`projects[<폴더>].mcpServers`(local), 프로젝트 `.mcp.json`(project). user·local 서버는 이 프로젝트의 `disabledMcpServers`에 있으면 꺼짐, `.mcp.json` 서버는 승인(`enabledMcpjsonServers`·`enableAllProjectMcpServers`)된 것만 켜짐이고 `disabledMcpjsonServers`면 꺼짐 | orbit-mem은 끄지 않는다(Claude Code가 그 파일을 스스로 다시 쓴다). `apply`는 `claude mcp remove <이름> --scope <범위>` |
| `codex-memories` | Codex 자체 기억 | `config.toml`의 `features.memories`·`memories.generate_memories`·`memories.use_memories` 중 하나가 true | 세 값 false |
| `codex-plugin:<id>`, `codex-mcp:<이름>` | Codex의 기억 플러그인·MCP 서버 | `config.toml`의 `[plugins."<id>"]`, `[mcp_servers.<이름>]`. `enabled = false`가 아니면 켜짐 | 그 표에 `enabled = false` |

- 관리·프로젝트 설정이 켜 둔 것은 `lockedBy`에 그 파일이 나오고, `off`는 사용자 설정을 고쳐 봐야 소용없으므로 아무것도 바꾸지 않고 알린다. 명령줄 `--settings`와 MDM·서버 관리 설정(plist·레지스트리·claude.ai 콘솔)은 파일로 볼 수 없어 판정에 넣지 않는다.
- 아는 기억 시스템은 코드 상수 `knownMemories` 한 곳에 있다(`cmd/orbit-mem/hostmem_detect.go`, 확인한 출처를 주석으로): claude-mem(플러그인 `claude-mem`·`claude-mem-cowork`), supermemory(플러그인 `supermemory`·`claude-supermemory`, MCP `mcp.supermemory.ai`), mem0(플러그인 `mem0`, MCP `mem0-mcp-server`), basic-memory(MCP `basic-memory`), MCP 참조 서버 `@modelcontextprotocol/server-memory`. 플러그인은 이름(@ 앞)으로 찾는다. MCP 서버는 항목 이름이 아니라 실행하는 것으로 찾는다: `command`·`args`의 패키지·명령 이름(뒤에 판이 붙어도 되고, 경로 인자는 보지 않는다)이나 `url`의 호스트다. orbit-mem 자신은 빠진다.

## 다른 도구와의 관계

`orbit-mem`은 다른 도구를 모른다. 하네스 플러그인 `orbit-code`(`crispebble/orbit-code`, 역할·스킬)와는 서로를 부르지 않고, 함께 깔면 각자 따로 돈다. 기억 주입은 `orbit-mem` 자기 플러그인의 훅이 한다. 훅이 없는 호스트는 `orbit-mem inject`(세션 시작·요청 회상)와 `orbit-mem tool`(기억 도구)을 부르고 `--host`로 자기 이름을 준다.

보관·폐기한 제품용 부분(Orbit Studio 플러그인 `studio-plugin/`, 결정 카드 계약, 기억 그래프 읽기 서버 `mcp --reader`, 하네스 실험실 저장 API, 옛 작업 기록 `work.db` 지표·읽기·복사, orbit-pi 전용 훅 인자)은 2026-11-08 걷어냈다(같은 보관 태그). 기억 DB의 표는 바꾸지 않았다.

## 설치

한 줄 설치(macOS·Linux, 공개 저장소라 로그인이 필요 없다). 스크립트는 OS·CPU에 맞는 릴리스를 받아 `SHA256SUMS`로 검증한 뒤 `orbit-mem install`을 실행한다. 스크립트 자신은 홈 디렉터리에 아무것도 쓰지 않는다.

```bash
curl -fsSL https://raw.githubusercontent.com/crispebble/orbit-mem/main/scripts/install.sh | sh
```

`curl | sh`는 내용을 보기 전에 실행되므로 먼저 읽고 싶으면 내려받아 확인한 뒤 실행한다. 특정 판은 `ORBIT_MEM_VERSION=0.13.0` 환경 변수나 `--version 0.13.0`, `install`에 넘길 인자는 `sh -s -- --no-hosts`처럼 뒤에 붙인다.

```bash
curl -fsSLO https://raw.githubusercontent.com/crispebble/orbit-mem/main/scripts/install.sh
less install.sh && sh install.sh
```

업데이트는 한 줄이다. 최신 릴리스를 받아 검증하고 실행 파일을 바꾼 뒤 Claude Code·Codex 플러그인을 같은 버전으로 맞춘다. 기억 DB·활동 기록의 내용은 건드리지 않는다(DB 스키마가 오르는 때는 아래). 설정도 건드리지 않지만 한 가지 예외가 있다: `update`가 부르는 `install`이 끝에서 설정의 `"autoMode": false`를 한 번만 `true`로 바꾼다(아래 설정 표의 `autoMode`, `config.json.bak-<날짜>`에 사본이 남는다). 세션 시작 훅은 하루에 한 번 이하로 새 버전을 확인해 있으면 한 줄로 알린다(끄려면 `orbit-mem config set updateCheck false`).

```bash
orbit-mem update            # --check: 새 판이 있는지만, --dry-run: 하려는 일만, --json
```

0.20.0은 기억 DB 스키마를 5에서 6으로 올린다. 새 버전으로 DB를 처음 쓰기로 여는 명령이 모두(`install`·`migrate`·MCP 서버를 비롯해) 올리고, 올리기 전에 `backups/before-schema-*.sqlite` 사본을 남긴다(사본을 못 만들면 올리지 않는다). 훅 같은 읽기 열기는 올리지 않고 빈 결과를 내므로, 실행 파일을 바꾼 뒤에는 `orbit-mem install`을 돌린다. 한 번 올린 DB는 옛 실행 파일이 열지 못하니 옛 버전으로 돌아가려면 그 사본을 쓰고, 사본으로 돌아가면 올린 뒤에 남긴 기억은 사라진다. 올릴 때 두 가지가 바뀐다. 올리기 전의 「다시 나옴」 기록은 모두 한 세션의 것으로 세어, 그 기록만으로는 후보가 확정되지 않는다. 재검토일이 없던 기억은 마지막으로 만들거나 고치거나 다시 나온 때 + 90일로 채워, 그보다 오래된 기억은 올리자마자 「재검토 후보」가 된다.

기억 DB 스키마 7(사용자 발언 기록의 세션·전체 글 해시, 대화 기록 읽은 위치, 대화 확인 대기, 배우는 정리 표)을 담은 버전부터는 같은 규칙으로 7로 올린다. 새 버전으로 DB를 처음 쓰기로 여는 명령이 올리고, 올리기 전에 `backups/before-schema-*.sqlite` 사본을 남긴다(사본을 못 만들면 올리지 않는다). 올린 DB는 옛 실행 파일이 열지 못하니, 옛 버전으로 돌아가려면 그 사본을 쓰고, 사본으로 돌아가면 올린 뒤에 남긴 기억은 사라진다.

수동 설치: 릴리스에서 실행 파일을 받아(아래 「릴리스」) 한 번 실행한다.

```bash
./orbit-mem install            # ~/.local/bin/orbit-mem, 설정·기억 DB, 호스트 플러그인 등록(예약은 하지 않음)
orbit-mem doctor               # 상태와 문제마다 고칠 명령 한 줄
```

`install`이 호스트에 하는 일(호스트가 PATH에 있을 때만):

1. Codex가 있거나 `--local-plugin`이면 내장 원본을 `$ORBIT_HOME/plugins/orbit-mem`(로컬 마켓 폴더: Claude·Codex 꼴과 두 마켓 파일)에 빌드한다.
2. Claude Code: 플러그인을 받는 마켓은 설정 `claudeMarketplace`다(기본 orbit-mem 자기 마켓 `crispebble/orbit-mem`, 아래 「다른 마켓에서 받기」). `claude plugin marketplace list --json`에서 그 출처로 등록된 마켓을 찾아(같은 저장소·폴더의 다른 표기도 같은 출처다) 있으면 `claude plugin marketplace update <마켓>`만 하고, 없으면 `claude plugin marketplace add <출처>`(`--local-plugin`이면 로컬 폴더)다. orbit-mem 자기 마켓(이름 `orbit-mem`)은 같은 이름의 마켓이 다른 출처로 있으면 `remove` 뒤 `add`하고, 다른 마켓은 `remove`하지 않는다. 이어서 `claude plugin list --json`에 `orbit-mem@<마켓>`이 없으면 `claude plugin install orbit-mem@<마켓> --scope user`, 있으면 `claude plugin update orbit-mem@<마켓>`. 다른 마켓에서 깐 orbit-mem은 뺀다(한 벌만 둔다).
3. Codex: 언제나 로컬 폴더 마켓이다. `codex plugin marketplace add $ORBIT_HOME/plugins/orbit-mem` → `codex plugin add orbit-mem@orbit-mem`(다시 해도 된다). Codex는 신뢰한 훅만 돌리므로 Codex에서 `/hooks`를 열어 `orbit-mem` 훅을 신뢰한다(훅이 바뀌면 다시).

`install`은 아무것도 예약하지 않는다. 0.6.0 전 `orbit-mem install`이 등록한 회고 예약(launchd `dev.onidot.orbit.retro`, Windows 작업 `Orbit Retro`)을 지우던 일도 0.17.0에서 걷어냈다: 그런 예약이 남아 있으면 손으로 지운다(`launchctl bootout gui/$(id -u)/dev.onidot.orbit.retro`). `--no-hosts`는 호스트를 건드리지 않고, `--dry-run`은 무엇을 할지만 보인다(Claude Code 단계는 목록만 읽어 실제로 부를 명령을 보인다). `orbit-mem uninstall`은 Claude Code에서 user 범위의 orbit-mem 플러그인(어느 마켓이든)과 orbit-mem 자기 마켓 `orbit-mem`(거기서 깐 다른 플러그인이 없을 때)을, Codex에서 `orbit-mem@orbit-mem`·마켓 `orbit-mem`을 뺀다(있는 것만). 카탈로그 마켓은 지우지 않는다. 기억 DB·활동 기록·백업·로컬 플러그인 폴더는 남긴다.

Claude Code의 `/plugin`에서 GitHub 마켓 `crispebble/orbit-mem`을 더해 플러그인만 깔 수도 있다. 이때 실행 파일이 PATH와 `~/.local/bin` 어디에도 없으면 세션 시작 훅이 설치 안내(「orbit-mem 실행 파일이 PATH와 ~/.local/bin 어디에도 없습니다. … `orbit-mem install`을 실행하세요.」)를 문맥으로 내고, 요청·세션 끝 훅은 조용히 넘어간다. 실행 파일과 플러그인의 판이 다르면 세션 시작 문맥 끝에 `orbit-mem install`로 맞추라는 한 줄이 붙는다(훅이 `--plugin-version`을 넘긴다).

훅과 MCP 서버는 절대경로를 박지 않고 PATH의 `orbit-mem`을 먼저 찾고, 없으면 기본 설치 폴더(`$HOME/.local/bin`)에서 찾는다. 훅 명령은 sh 꼴이다(`p=$(command -v orbit-mem 2>/dev/null) || p="$HOME/.local/bin/orbit-mem"; if [ -x "$p" ]; then "$p" hook … --host … --plugin-version …; else …; fi`). MCP 서버는 `/bin/sh -c`로 같은 탐색을 하고 `exec`로 `orbit-mem mcp`를 띄우며, 못 찾으면 종료 코드 127과 안내를 낸다. 맥·리눅스에서 시험했고 Windows는 확인하지 않았다. 호스트를 Dock·Finder·launchd로 띄우면 셸의 PATH 없이(`/usr/bin:/bin` 정도) 뜰 수 있는데, 기본 설치 폴더 폴백 덕에 `orbit-mem install`이 둔 실행 파일은 그래도 찾는다. `orbit-mem doctor`의 `launcherBinary`(훅·MCP가 찾을 실행 파일)로 확인한다.

이력: 2026-11-01까지 이 저장소의 실행 파일은 지금 orbit-code의 명령인 `orb`(4차 동안 별칭 `oni`)였고, 작업 기록(`work.db`, 훅 번역·결정 카드), orbit-pi 런타임·데몬·TUI 실행, orbit-code TS CLI 다리를 함께 담았다. N4-2 차례 5(ONID-121)에서 그것들을 걷어 내고 `orbit-mem` 0.4.0이 됐다. 옛 `work.db`는 0.17.0부터 읽지도 복사하지도 않는다(파일은 지우지 않는다).

### 다른 마켓에서 받기

여러 플러그인을 모은 카탈로그 마켓에서 orbit-mem 플러그인을 받으려면 `--marketplace <출처>`를 준다. 출처는 `claude plugin marketplace add`가 받는 꼴이다: GitHub `owner/repo`(`github:owner/repo`도 받아 `owner/repo`로 남긴다), git 주소, 로컬 폴더(절대경로로 남기고, `./`·`../`는 지금 폴더에서 푼다). 출처는 설정 `claudeMarketplace`에 남아 다음 `install`·`update`·`uninstall`·`doctor`가 따른다. 기본값으로 돌아가려면 `--marketplace crispebble/orbit-mem`이다. `--local-plugin`(이번 실행만 로컬 폴더)과는 함께 줄 수 없다.

```bash
curl -fsSL https://raw.githubusercontent.com/crispebble/orbit-mem/main/scripts/install.sh | sh -s -- --marketplace owner/catalog
ORBIT_MEM_VERSION=0.18.0 sh install.sh --marketplace /path/to/catalog
```

- 마켓 이름은 박지 않는다. 등록 뒤 `claude plugin marketplace list --json`에서 그 출처의 마켓 이름을 읽어 `orbit-mem@<마켓 이름>`을 깐다. 플러그인 이름은 언제나 `orbit-mem`이다(카탈로그의 항목이 이 저장소의 `plugin/` 폴더를 가리킨다).
- 같은 출처: 같은 GitHub 저장소는 표기가 달라도 같다(`owner/repo`, `github:owner/repo`, `https://github.com/owner/repo`와 `.git`·끝 `/`, `git@github.com:owner/repo.git`, `ssh://git@github.com/owner/repo.git`, 대소문자 무시). 다른 git 주소는 호스트 대소문자·끝 `/`·`.git`만 빼고 비교하고, 폴더는 심볼릭 링크를 풀어 비교한다. 같은 출처로 이미 등록된 마켓(설치 도구가 먼저 등록해 둔 카탈로그 등)은 `update`만 한다. 마켓을 `remove`하면 Claude Code가 그 마켓에서 깐 다른 플러그인과 그 데이터까지 지우므로, 다른 출처로 보고 `remove` 뒤 `add`하는 일은 orbit-mem 자기 마켓에만 한다.
- 한 벌만 둔다: 끝나면 Claude Code에는 orbit-mem 플러그인이 하나만 깔려 있다. 순서는 새 마켓의 `orbit-mem@<마켓>`을 깔거나 올리고(이미 깔린 것이 꺼져 있고 옛 것을 빼야 하면 `claude plugin enable`), 다른 마켓에서 깐 orbit-mem을 `claude plugin uninstall <id> --scope user`로 빼고, 마지막으로 orbit-mem 자기 마켓을 거기서 깐 다른 플러그인이 없으면 `claude plugin marketplace remove orbit-mem`으로 뺀다. 새 것을 깔지 못하면 옛 것은 그대로 둔다(기억이 끊기는 때가 없다). 카탈로그에서 자기 마켓으로 돌아올 때는 카탈로그의 orbit-mem 플러그인만 빼고 카탈로그 마켓은 둔다. 프로젝트·로컬 범위로 깐 것은 그 프로젝트의 설정이라 건드리지 않고 `doctor`가 알린다.
- 데이터: Claude Code는 플러그인을 빼거나 마켓을 지울 때 그 플러그인의 데이터 폴더(`~/.claude/plugins/data/<id>`)와 플러그인 옵션을 지운다. orbit-mem 플러그인은 거기에 아무것도 두지 않는다. 기억·설정·활동 기록은 모두 `ORBIT_HOME`에 있어 옛 플러그인을 빼도 잃는 것이 없다. MCP 서버 이름(`plugin:orbit-mem:orbit-mem`, 도구 `mcp__plugin_orbit-mem_orbit-mem__…`)에는 마켓 이름이 들어가지 않아, 마켓을 바꿔도 권한 설정과 기억의 도구 트리거가 그대로 맞는다.
- 할 일은 `--dry-run`과 `--json`의 `steps`에 명령 그대로 보인다(Claude Code의 목록만 읽고 바꾸지 않는다. 아직 등록하지 않은 카탈로그의 이름은 `<마켓 이름>`으로 보인다). `orbit-mem update --dry-run`도 새 판의 `install`이 Claude Code에 부를 명령을 보인다. 실제로 무언가를 뺀 단계는 실행 중에 한 줄씩 찍는다.

## 명령

| 명령 | 하는 일 |
| --- | --- |
| `orbit-mem install [--bin-dir D] [--marketplace 출처 \| --local-plugin] [--no-hosts] [--dry-run] [--json]` | `orbit-mem`을 `~/.local/bin`(Windows는 `%LOCALAPPDATA%\Programs\orbit`)에 두고, 설정과 기억 DB를 만든 뒤 플러그인을 호스트에 등록한다(위 「설치」). `--marketplace`는 Claude Code 플러그인을 받을 마켓 출처를 정해 설정 `claudeMarketplace`에 남긴다(위 「다른 마켓에서 받기」, 틀린 꼴이면 종료 코드 2). 예약은 하지 않는다. 끝에 「사용자에게 확인할 것」(겹치는 기억마다 질문과 끄는 명령)을 보이고, 끄지는 않는다. `--json`은 성공이든 실패든 `{ok, error?, dryRun, binary, home, steps, askUser:[{id, question, reason, apply, blockedBy?, keep}], warnings:[{path, reason}]}` 하나를 stdout에 낸다. 종료 코드는 0 성공, 1 실패, 2 인자 오류(위 「AI 에이전트가 설치할 때」) |
| `orbit-mem host-memory [status\|off\|on] [--host claude\|codex\|all] [--only ID,…] [--json]` | orbit-mem과 겹치는 기억 시스템(위 「겹치는 기억」). `status`(기본, 읽기만)는 켜짐, 적용되는 값과 그 출처 파일, `lockedBy`, 끄는 명령, 기억 저장소의 위치·파일 수·크기, 읽지 못한 파일(`warnings`)과 `hostMemory` 설정을 보인다. `off`는 켜진 것 중 orbit-mem이 끌 수 있는 것만 끈다. 바꾸기 전에 `<파일>.bak-orbit-mem-<날짜>`로 백업하고, 다른 키·줄과 키 순서·들여쓰기는 그대로 두며(JSON 값은 다시 들여 쓴다), 임시 파일에 쓴 뒤 바꿔 넣고, 바꾼 값과 그 전 값을 `$ORBIT_HOME/host-memory.json`에 남긴다. 안전하게 바꿀 수 없는 TOML(인라인 표 `features = { … }`)은 거절하고 건드리지 않는다. `on`은 그 기록에 있는 값, 곧 orbit-mem이 끈 값만 되돌린다(그 뒤 사람이 바꾼 값은 둔다). 기억 파일은 지우지 않는다. 사용자가 동의한 뒤에만 쓴다 |
| `orbit-mem update [--check] [--dry-run] [--version X] [--force] [--json]` | 최신 릴리스(공개 GitHub Releases)를 받아 `SHA256SUMS`로 검증하고, 실행 파일을 원자적으로 바꾼 뒤 새 판의 `install`을 다시 실행해 호스트 플러그인을 같은 판으로 맞춘다(Claude Code는 설정 `claudeMarketplace`의 마켓에서, 위 「다른 마켓에서 받기」). 같거나 낮은 판이면 아무것도 바꾸지 않는다(`--version`으로 현재보다 낮은 판을 지정하면 거절하고, 낮추려면 `--force`를 준다). `--check`는 새 판이 있는지만 알리고(종료 코드 0), `--dry-run`은 할 일만 보이고(새 판의 `install`이 Claude Code에 부를 명령 포함), `--json`은 `{ok, error?, current, latest, updated, binary, steps}` 하나를 stdout에 낸다. 기억 DB·설정·활동 기록은 건드리지 않는다. 설정 `updateCheck`(기본 true)가 켜져 있으면 세션 시작 훅은 캐시(`update-check.json`)만 읽어 새 판이 있으면 문맥 끝에 한 줄로 알리고, 네트워크는 기다리지 않는다. 캐시가 없거나 24시간이 지났으면 `backup auto`처럼 떼어 낸 프로세스(숨은 `update --refresh-cache`)가 하루 한 번 이하로 갱신한다(실패는 조용히 넘기고 24시간 안에는 다시 하지 않는다). 그래서 새 판 안내는 갱신 뒤 다음 세션부터 나온다. `ORBIT_MEM_BASE_URL`로 조회·내려받기 주소를 바꿀 수 있다(시험용; `install.sh`는 뜻이 달라 `ORBIT_MEM_RELEASES_URL`·`ORBIT_MEM_LATEST_URL`을 쓴다) |
| `orbit-mem uninstall` | 호스트에서 orbit-mem 플러그인을 뺀다: Claude Code는 user 범위의 orbit-mem 플러그인(어느 마켓이든)과 orbit-mem 자기 마켓(거기서 깐 다른 플러그인이 없을 때)이고, 카탈로그 마켓은 두며, 뺀 명령을 한 줄씩 보인다. Codex는 `orbit-mem@orbit-mem`과 그 마켓이다. 기억 DB·활동 기록·백업·로컬 플러그인 폴더는 남긴다 |
| `orbit-mem doctor [--json]` | 실행 파일 경로·판, PATH의 `orbit-mem`, 데이터 경로·기억 수·남은 옛 대기 제안·하루 정리(켜짐·마지막 날)·활동 기록 수, Claude Code에서 설정 `claudeMarketplace`가 가리키는 `orbit-mem@<마켓>`의 설치·판·마켓과 다른 마켓에서도 깔린 orbit-mem(겹침), Codex 등록·훅 신뢰, 문제마다 고칠 명령 한 줄. `--json` 키는 아래 「doctor --json」 |
| `orbit-mem search <질의> [--kind K]… [--all] [--stale] [-n N]` | 기억 찾기(`memory_find`와 같은 함수). 한 건마다 id·종류·상태·적용 대상·제목 한 줄(100자까지)을 보인다. `-n` 기본 20, 최대 30(넘으면 30). `--json`은 `{"items":[{id, kind, state, appliesTo, title}]}`(제목 100자, 적용 대상 60자에서 자름) |
| `orbit-mem show <id> [--history]` | 기억 하나 읽기(`memory_get`을 `full: true`로 불러 늘 본문·출처·연결 전문을 보인다). `--json`은 그 보기 그대로다: `scope`·`project`·`createdAt`·`days`·`legacyId`는 없고, `links`는 「제목 — id · note」 문자열 줄이며, 출처는 전부 온다. 기억을 빠짐없이 옮기려면 `export`를 쓴다 |
| `orbit-mem list [--kind K]… [--state S]… [--tag T]… [--all] [-n N]` | 최근 기억 목록(질의 없는 `memory_find`, 기본은 후보·확정, 한 건마다 색인 한 줄, `-n` 기본 20·최대 30, 제목 100자. `--json`은 `search`와 같은 꼴) |
| `orbit-mem edit <id> [--title] [--body \| --body-file F] [--tag T]… [--link ID]… [--unlink ID]… [--note]` | 기억 고치기(`memory_update`, 판이 오르고 이력이 남는다) |
| `orbit-mem stale <id> [--note]` | 낡음으로 표시(`memory_update` action=stale, 지우지 않는다) |
| `orbit-mem forget <id>… [--reason 글] [--quote 글] [--yes] [--json]` | 기억을 DB에서 완전히 지운다(`memory_forget`과 같은 지우기, 되돌릴 수 없다). 지울 기억의 id와 제목을 먼저 보이고, `--yes`가 없으면 터미널에서는 묻고 터미널이 아니면 지우지 않고 종료 1이다. `ORBIT_ACTOR=ai`면 `--quote`로 사용자 말이 있어야 하고(사용자 말 규칙·결정이면 세션이 없어 늘 확인 요청으로 막히니 사람이 직접 지운다), `automation`은 늘 거절한다. `ORBIT_ACTOR`를 붙이지 않은 셸 호출은 사람으로 쓰인다. 하나라도 없는 id가 있으면 아무것도 지우지 않는다. 백업 사본에는 남는다(아래 「백업」·「지운 기억」) |
| `orbit-mem export [--format jsonl\|md] [--out 경로] [--all]` | 사람이 읽고 옮길 수 있게 내보낸다. jsonl은 한 줄에 기억 하나(출처·나온 날·연결 포함), `--out`이 없으면 stdout. md는 폴더에 `<id>.md`와 `index.md`. 기본은 숨김 빼고 전부, `--all`은 숨김(거절한 후보)까지 |
| `orbit-mem import <jsonl> [--dry-run]` | export한 jsonl을 들여온다. 아래 「들여오기 규칙」 |
| `orbit-mem activity [질의] [--host H] [--project all\|DIR] [--since 날짜] [-n N]` | 활동 기록 찾기(`activity_find`) |
| `orbit-mem proposals [drain [--dry-run]]` | 사람 승인 대기열은 0.13.0에서 없앴다. `proposals`는 대기열을 없애기 전에 남은 옛 제안을 보이고, `drain`은 그것을 모두 닫는다: 자동 규칙에 맞으면 적용(`settled`, 새 자동 변경을 가리킴), 아니면 까닭을 메모로 남기고 닫음(`dropped`). 행은 지우지 않는다. `--dry-run`은 DB 사본에서 돌려 결과만 보인다. 실제로 돌리기 전에 `orbit-mem backup`. 옛 제안 하나씩 결정(`review`·`approve`·`reject`)도 남아 있다 |
| `orbit-mem audit [--days N] [--json]`, `audit revert <원장·제안 id> [--note]`, `audit dismiss <f-…\|correction:…>` | 감사 목록(아래 「확정 규칙과 감사 목록」): 최근 자동 확정·자동 정리·자동 대체, 어긋남, 재검토 후보(마지막 확인 뒤 90일이 지난 기억, 재검토일 순으로 30개까지와 전체 수), 기준을 넘은 반복 교정(스킬·역할 교정과 서로 다른 작업 여럿에서 나온 절차 교훈은 「하네스 개선 후보」로 표시). 틀린 것만 되돌리거나 닫는다. 어긋남을 닫으면 옛 값을 유지하고, 반복 교정을 닫으면 확인함이다 |
| `orbit-mem mcp [--actor ai\|user\|automation]` | 호스트가 띄우는 MCP 서버(stdio). 아래 「MCP 도구」. `--actor`는 이 서버로 쓰는 쪽(기본 ai) |
| `orbit-mem hook session-start\|prompt\|pre-tool\|subagent-start\|session-end\|stop\|agent-gate --host claude\|codex [--plugin-version V]` | 호스트 훅(stdin JSON). `stop`·`agent-gate`는 Claude Code 플러그인에만 실리고(Codex 꼴에는 없다) 아래 「사용자 발언 기록」(`stop`)과 「배우는 정리」(`agent-gate`)에 적는다. 세션 시작에 고정 묶음(상시 핵심·고정 한 줄 「[orbit-mem 기억 · 먼저 찾는 곳] 규칙·결정이 일에 닿으면 memory_find로 먼저 찾는다.」·최근 결정 제목 줄 「[orbit-mem 기억 · 최근 결정] 본문은 memory_get — 제목(id) · …」(이 폴더에서 보이는 핵심 밖 확정 결정을 최근에 고친 것부터 설정 `recentDecisions`개(기본 5, 0이면 없음), 제목은 60자까지, 줄 하나 500자 이하, 본문 없음. 이 줄의 결정은 묶음에 든 것이라 요청 회상에서 다시 주지 않는다)·꼬리 줄·해로운 자동 변경 되돌림 한 줄. 열린 어긋남이 있는 핵심 기억은 줄 밑에 「※ 어긋나는 새 사실: 「제목」(id)」가 붙고, 최근 결정 줄에서는 그 결정의 id 뒤에 `[…]`로 붙는다. 알림 줄은 해당이 있을 때만 있고 0건이면 없다: 자동 대체를 알리는 줄(「사용자 말 사실 N건을 검증된 사실로 바꿨다」로 시작, 범위마다 한 번), 자동 모드를 켜서 묻지 않고 넘어간 어긋남 개수 줄, 재검토 후보 개수 줄. 그 뒤에 버전 안내·새 버전 안내·겹치는 호스트 기억 안내 줄이 온다. 알림·안내 줄은 묶음을 만들 때 한 번 넣어 묶음과 함께 저장하고, 안내 줄을 포함해 합계 6,000자 이하. 핵심 밖 확정 규칙은 넣지 않고 요청 회상 후보로 남는다. 설정 `recall`이 `on_demand`면 남는 자리를 확정 규칙 전문으로 채운다. resume에서는 저장한 묶음을 그대로 주고, 묶음에 든 기억이 그 사이 낡음·거절·만료·옛 버전이 됐거나 지워졌으면 묶음을 새로 만들어 그 기억을 뺀다(프롬프트 캐시가 한 번 깨진다. 빠진 기억 가운데 낡음·거절·만료·지움은 다음 요청 훅이 「정정」·「무효」 줄로 알린다). 입력 `source`가 `compact`·`clear`면 묶음을 새로 만든다. 새 버전 확인(캐시 갱신 띄우기)은 모든 세션 시작 훅에서 한다), 요청마다 사람이 쓴 요청에만 관련 기억을 준다: 뜻 있는 낱말(앞뒤 구두점·괄호와 조사·어미를 뗀 것, 「제대로」 같은 굳은 부사는 그대로)이 둘 이상이고, 찾기 점수·맞은 낱말 비율(한 글자 한글 낱말은 기억의 낱말과 통째로 같을 때만 맞은 것으로 센다)·1위 대비 상대 점수의 세 문턱을 모두 넘은 기억만(키와 기본값은 아래 「회상 문턱」), 머리말 「[orbit-mem 관련 기억] 본문은 memory_get」 아래 `- 제목(80자까지) — id · 종류 확정|후보` 확실한 줄 3개까지(그 아래 제목과 id만 보이는 후보 줄은 「회상 문턱」의 「후보 줄」, 두 단 합쳐 `recallMaxLines`줄까지)(마지막 확인 뒤 90일이 지난 기억은 상태 뒤에 `· 재검토 후보`가 붙고, 열린 어긋남이 있으면 줄 밑에 「※ 어긋나는 새 사실」 줄이 붙는다)와 가장 앞 기억의 요약 한 줄(160자까지)로, 합계 500자(`recallChars`가 더 작으면 그것) 안에서 준다. 분야 기억은 「- 분야 「X」 신호 N개 · 가장 맞은 것 「제목」 id — memory_find tags=분야:X」 한 줄이다(본문은 넣지 않는다). 세션 묶음에 든 기억과 이 세션에 이미 요청 회상·정정·새 기억 줄로 준 기억은 다시 주지 않고(도구 직전에 준 기억은 요청이 물으면 준다), `compact`·`clear` 뒤에는 다시 준다(요청 훅 전체 2,500자 이하). 서브에이전트 보고·작업 알림·다른 세션 메시지·시스템 알림만 있는 요청은 0자이고 활동 기록에도 세지 않는다(그런 글을 붙여 넣고 질문하면 회상한다). 인사·「ㅇㅇ」 같은 짧은 답·숫자 3자 이하·인자 없는 슬래시 명령은 관련 기억을 건너뛰고 정정·새 기억 줄만 준다. 인자 있는 슬래시 명령은 인자를 요청으로 본다. 판정 상수는 `internal/inject/human.go` 한 곳에 있다. 요청 훅은 이 세션이 받은 기억이 그 뒤 바뀐 것을 머리말 「[orbit-mem 기억 · 이 세션 중 바뀐 것]」 아래 줄로 기억마다 세션에 한 번 알린다: 대체된 기억은 「정정」 줄, 대체한 기억 없이 낡음·거절·만료되거나 지워진 기억은 `- 무효(<까닭>): 「제목」(id)` 줄(까닭은 낡음·숨김·만료·지움이고, 지운 기억은 제목 없이 id만), 세션 시작 뒤 다른 세션에서 확정된 기억은 「새 기억」 줄(제목만)이다(줄 3개까지, 머리말 포함 300자, 넘친 것은 다음 요청에). 요청 훅은 사람이 쓴 요청의 낱말 조각 해시도 30일 보관해 `memory_save`의 사용자 말 대조에 쓴다(원문은 남기지 않고, `recall`이 `off`여도 남긴다). Claude Code는 훅 입력의 대화 기록 경로(`transcript_path`)도 함께 넘기고, 요청 훅은 기록에서 아직 읽지 않은 줄의 사람 말(작업 도중 보낸 글·질문 카드 답 포함)도 같은 방식으로 남긴다(아래 「사용자 발언 기록」). `pre-tool`(PreToolUse)은 부르려는 도구(`tool_name`)에 도구 트리거(`tools`)가 걸린 현재값을 호출마다 기억 2개·기억 줄 합 800자 안에서 넣고(트리거에 입력 조건이 있으면 호스트가 준 도구 입력에 그 낱말이 있을 때만 걸리고, 입력을 주지 않는 호출은 이름만으로 판정한다. 조건 문법은 「보존 등급·재검토일·주제·저장 거부」의 도구 트리거, 설정은 「도구 입력 문과 순위」), 같은 세션이 받은 도구 직전 글 전체(머리말·기억 줄·가리키기 줄)의 합계 2,000자에서 멈춘다(줄이 들지 않으면 더 짧은 기억을 건너뛰어 넣지 않고, 가리키기 줄은 남은 자리만큼만 쓴다). 머리말은 「[orbit-mem 기억 · 도구 이름(60자까지) 호출 직전] 걸린 기억을 확인하고 따른다. 본문은 memory_get」이다. 기억 줄은 제목 위주로 짧다(제목·id·종류·상태 줄과 짧게 자른 본문, 기억마다 160자 이하). 마지막 확인 뒤 90일이 지난 기억은 요청 회상과 같이 상태 뒤에 `· 재검토 후보`가 붙는다. 넣지 못한 것은 「- 이 도구에 걸린 기억 더 — 제목(id) · 제목(id) … 외 N개 — memory_find」 한 줄에 제목(40자까지)·id로 5개까지 가리키고(줄 400자 이하, 넘친 것은 「외 N개」로 센다) 이름으로 가리킨 기억은 세션에 한 번만 가리킨다. 수로만 센 기억은 다음 호출이 가리킬 수 있고, 가리킨 기억은 다음 호출에 자리가 나면 줄로 들어올 수 있다. 넣을 것도 새로 가리킬 것도 없거나 세션 합계가 찼으면 아무것도 내지 않는다. 훅 글 전체는 2,500자 이하다. 세션 시작 6,000자·요청 2,500자·도구 2,500자·서브에이전트 시작 3,000자(맞는 기억이 없으면 600자) 상한은 두 호스트 모두 시험(`TestL4_훅_글은_두_호스트_모두_상한_안이다`)이 지킨다. 순서는 도구 이름 정확 일치 → 확정된 규칙 → 순위 규칙(점수·확정·재검토 후보, 아래 「도구 입력 문과 순위」) → 이 제품 → 최신 → id다. `recall`이 `off`면 넣지 않는다. 위임 도구(Claude Code `Agent`·옛 이름 `Task`, Codex `spawn_agent`) 직전의 `pre-tool`은 그 도구의 기억을 그대로 내면서 위임 글(Claude Code `description`+`prompt`, Codex `message` 또는 `task_name` — Codex 칸은 소스 기준이고 실제 훅 입력은 확인하지 못했다)의 앞 2,000자와 서브에이전트 종류를 세션 상태에 적는다(도구 입력은 바꾸지 않는다. 종류가 비면 위임 도구 훅과 서브에이전트 시작 훅이 같은 규칙으로 Claude Code는 `general-purpose`, Codex는 기본 역할 이름 `default`로 맞춘다 — Codex 쪽 빈 종류 처리는 openai/codex 소스 기준이고 실제 훅 입력은 확인하지 못했다). `subagent-start`(SubagentStart, 플러그인이 Claude Code와 Codex 두 꼴 모두에 싣는다. Codex의 서브에이전트 훅은 부모 `session_id`를 쓴다)는 같은 세션·같은 종류에서 먼저 온, 아직 아무도 가져가지 않은 위임 글과 짝을 맞춰 그 글로 위임 회상을 돌린다(5분 넘게 기다린 위임 글은 시작되지 않은 위임(권한 거부·도구 실패)으로 보고 짝을 맞추지 않고 지운다): 위임 글의 낱말에서 명령형 어미(「-하라」「-어라」「마라」 등)로 끝나는 낱말·위임 머리 낱말(계획·항목·요청·검토·조사)·항목 번호(「m2:」「1.」, 「항목」 뒤 번호)를 뺀 내용 낱말로 찾고, 맞은 비율은 쓰지 않으며, 위임 문턱(`taskRecall*`: 맞은 내용 낱말 수·찾기 점수·1위 대비 상대 점수·제목 몫, 아래 「회상 문턱」)을 넘은 기억만 넣는다: 「[orbit-mem 기억 · 맡은 일 관련]」 아래 기억 5개까지(제목·id·고른 까닭(맞은 낱말·주제)·요약 500자까지, 맞은 낡은·대체된 옛 버전은 「옛 버전 N개 뺌」 한 줄로만, 2,400자 이하), 그 뒤 「[orbit-mem 기억 · 상시 핵심]」 아래 user 상시 핵심의 제목 줄(id와 함께, 본문은 memory_get, 600자 이하)이다. 합계 3,000자 이하이고, 짝이 없거나 맞는 기억이 없으면 제목 줄만(600자 이하)이다. 읽기 범위는 부모 세션의 폴더를 따른다. 위임 글은 지표·회고·감사·활동 기록에 남지 않고, 가져간 것까지 compact·clear·세션 끝·30일 지난 세션 상태 정리와 함께 지워진다. 서브에이전트 안에서 부른 훅(`agent_id`가 있음)은 「세션 id/agent_id」를 세션으로 따로 셈하고, compact·clear 뒤에는 도구 기억을 다시 받을 수 있다. 시작·요청·끝 훅은 활동 기록을 남기고, 세션 끝 훅은 활동 기록의 끝 시각만 남긴다. 세션 시작 훅은 마지막 기억 사본이 24시간보다 오래됐으면 `orbit-mem backup auto`를, 그날 정리가 아직이면 `orbit-mem tidy auto`를 따로 띄우고 기다리지 않는다(아래 「백업」·「하루 정리」). 어떤 경우에도 호스트를 실패시키지 않는다(종료 0). `--plugin-version`이 자기 버전과 다르면 세션 시작 문맥 끝에 맞추라는 한 줄을 더한다(안내 줄은 시작 훅만 쓰고, 모든 훅이 이 값으로 정리 지시를 붙일 수 있는지를 정한다). 옛 인자(`hook work`, `--runtime`·`--launcher`·`--record-only`)는 0.17.0에서 걷어냈고, 불러도 인자 오류로 아무것도 하지 않는다(종료 0) |
| `orbit-mem inject session-start\|prompt --host H [--cwd D] [--session S] [--rules brief\|full] [--source compact\|clear]` | 훅이 없는 호스트에 훅과 같은 기억 문맥을 JSON(`text`·`memoryIds`)으로 준다. 길이 한도·정정·새 기억 줄·사람이 쓴 요청만 회상하는 규칙도 훅과 같다. 요청 글은 stdin. `--host`는 꼭 준다(사용 사건과 「왜 안 나왔나」 진단이 호스트로 나뉜다). `--rules`는 받기만 하고 효과가 없다(아래 「뜻이 없어진 값」). `inject delivered --host H --session S --ids A,B`는 호스트가 회상을 모델 요청에 실었다는 사건(`inject.delivered`)을 남긴다. Claude Code·Codex(`claude`·`codex`) 말고는 이 사건이 있어야 「전달됨」으로 본다 |
| `orbit-mem tool memory_find\|memory_get\|memory_save\|memory_update --host H [--cwd D] [--session S] [--actor ai]` | MCP 클라이언트가 없는 호스트의 기억 도구. `--host`는 꼭 준다. 입력은 MCP 도구와 같은 JSON(stdin), 결과도 같은 값의 JSON(stdout, 들여쓰기와 `<>&` 이스케이프만 다르다), 도구 오류는 `{"error": …}`와 종료 1. 쓰는 쪽은 기본 AI이고, 호출은 그 호스트·세션의 `tool.<이름>` 사건으로 남는다 |
| `orbit-mem host version\|context\|recall\|tool-context\|call\|delivered\|reset\|session-end\|trail\|gate [--actor ai]` | 호스트 계약 v1: 요청 JSON 하나를 stdin으로 받아 결과 JSON 하나를 stdout으로 낸다(종료 0 성공, 1 작업 오류, 2 사용법 오류). 어댑터가 부르는 입구다. `trail`은 대화 기록 경로를 받아 사람 말을 발언 기록에 남기고(턴 끝 훅), `gate`는 에이전트를 띄우기 직전에 정리 에이전트 허용 여부를 답한다(아래 「배우는 정리」). `call`은 orbit-mem의 도구 이름(`memory_find` 등)만 받고, 모르는 이름은 `unknown-tool`이다. 짝 파일은 `contract/host/v1/`와 그 README |
| `orbit-mem bench recall --cases <파일> [--db D] [--recall current,legacy] [--split all\|train\|test] [--set 키=값]… [--steps sessions.json] [--report 파일] [--json]` | 회상 평가 묶음을 돌려 적중·틀린 회상·넣지 않음·놓침 복구·글자 수를 잰다. 요청 훅의 「이 세션 중 바뀐 것」 줄은 회상이 아니라 따로(세션 소식) 센다. 모델을 부르지 않고 주어진 DB는 쓰지 않는다(원본은 열지 않고 임시 사본으로 돈다). `--db`가 옛 판 DB여도 받는다: 임시 사본만 지금 판으로 올려 쓰고(사본이라 백업은 만들지 않는다) 원본은 판과 바이트가 그대로다. 실행 파일보다 새 판인 DB는 거절한다. `bench extract`는 Claude Code 대화 기록에서 로컬 재생 사례를 뽑고 사례마다 단계 시각(`at`)을 남긴다. 사례에 시각이 있으면 사본을 사례마다 그 시각의 상태(그 뒤에 만든 기억은 없고 그 뒤의 고침·낡음은 그 전 판)로 맞추고 시계도 그 시각으로 옮겨 잰다. 정답 기억이 사례 뒤에 만들어졌으면 「그 시각엔 없던 정답」으로 따로 센다. 시각 없이 뽑은 옛 재생 사례는 `--steps`에 같은 추출의 `sessions.json`을 주면 단계가 같은 사례에만 시각을 붙이고 나머지는 「시각 모름」으로 뺀다. 꼴과 규칙은 `internal/bench/README.md` |
| `orbit-mem why <기억 id> [요청 글…] [--cwd D] [--host H] [--session S] [--rules brief\|full] [--json]` | 「왜 안 나왔나」 진단. 저장됨·적격·선택됨·주입됨·전달됨·사용됨을 각자의 증거(그 세션의 `inject.*`·`inject.delivered`·`tool.memory_get`·`memory.used` 사건, 세션이 없으면 지금 요청으로 묶음을 다시 만들어 봄)로 따로 판정하고 멈춘 단계를 보인다. 읽기만 한다 |
| `orbit-mem place [--cwd D] [--json]` | 제품 지도(`config.json`의 `products`, 아래 「적용 대상·제품 지도·상시 핵심」)가 폴더를 어느 제품으로 보는지: 범위 키, 제품(여럿이면 여러 제품 폴더), 여기서 `appliesTo` 없이 저장한 기억의 적용 대상. 읽기만 한다 |
| `orbit-mem place --suggest [--root D] [--json]` | 이 컴퓨터의 저장소 원격과 작업 폴더(기본 `~/_workspace`)로 제품 지도 첫 표를 제안한다. 설정은 쓰지 않는다: `products`에 넣고 틀린 줄만 고친다 |
| `orbit-mem core --suggest [--scope S] [--json]` · `core --pin <id,…> [--quote Q]` | 상시 핵심 처음 뽑기 제안(읽기만)과 고른 기억 승격(아래 「적용 대상·제품 지도·상시 핵심」) |
| `orbit-mem product rename <옛> <새> [--dry-run] [--json]` | 제품 지도(`config.json`의 `products`)의 제품 이름을 바꾸고 그 제품에 묶인 기억(`product:<옛>`, 상태·상시 핵심과 관계없이 모두)을 `product:<새>`로 함께 옮긴다. 옛 이름이 지도에 없거나, 새 이름이 이미 있거나, `product:<새>`에 기억이 있으면 거절한다. 시작 전에 `backups/`에 기억 DB 사본(`memory-before-product-rename-…sqlite`)과 설정 사본(`config-before-product-rename-….json`)을 남기고, 기억 옮기기와 설정 쓰기를 한 트랜잭션 안에서 한다: 설정은 처음 읽은 내용 그대로일 때만 쓰고, 쓴 뒤 실패하면 원래 내용으로 되돌린다. 내용·주제·승격은 바꾸지 않고 기억마다 판을 올려 이력(`rename`)에 남긴다(자동 변경 원장에는 남기지 않는다). `--dry-run`은 무엇을 옮길지만 보이고 사본도 만들지 않는다 |
| `orbit-mem place --move [--json]` | 제품 지도에 맞는 `product:?` 기억을 그 제품으로 옮긴다(범위만, 자동 변경으로 원장에 남고 `orbit-mem audit revert`로 되돌린다). 하루 정리도 같은 일을 한다 |
| `orbit-mem plugin build [--out D \| --repo R]` | 내장 원본으로 플러그인을 만든다. `--out`(기본 `$ORBIT_HOME/plugins/orbit-mem`)에는 Claude·Codex 꼴과 두 로컬 마켓을, `--repo`에는 GitHub 마켓(`.claude-plugin/marketplace.json`과 `plugin/`, Claude 꼴만)을 쓴다. `plugin/` 안의 남은 파일은 지운다 |
| `orbit-mem migrate [--json]` | 기억 DB의 스키마를 이 실행 파일의 판으로 올리고(바꾸기 전 사본을 남긴다), 옛 실행 파일이 쓴 늦은 검색 색인 줄을 다 채운다. 채운 수를 알린다 |
| `orbit-mem migrate --reindex [--json]` | 검색 색인(`memory_index`·`memory_fts`)을 비우고 모든 기억에서 다시 만든다(멱등). 다시 만든 줄 수를 알린다. 색인이 깨졌다고 의심될 때 쓴다 |
| `orbit-mem migrate --from <사본>` | 옛 Knowledge 백업 사본을 한 번 옮긴다 |
| `orbit-mem stats [--days N \| --week 월요일]` | 지표: 반복 교정, 요청 적중, 사용 판정, 빈 검색, 저장, 쓰기 판정, 제안 결정, 근거 파일 판정, 효과 원장, 기억 그래프(태그 묶음), 옛 기억 정리. 교정·사용 판정·쓰기 판정·근거 파일 판정은 걷어낸 회고가 남긴 옛 사건을 센다 |
| `orbit-mem ledger [--all]` | 승인한 변경과 자동 변경(기억·하네스·지침)의 효과 판정 |
| `orbit-mem backup [list\|status\|restore <사본> [--yes]]` | 지금 사본 만들기(하루 규칙과 관계없이), 사본 목록, 상태, 복구. 아래 「백업」 |
| `orbit-mem tidy [--json]` | 하루 정리를 지금 돌리고 한 일을 센다(날과 관계없이, 그날 표시도 남긴다). 아래 「하루 정리」 |
| `orbit-mem config`, `orbit-mem version` | 설정 보기·바꾸기, 판. 회상 설정 `recall`은 아래 「회상 설정」 |

## 회상 설정

설정 키 `recall`이 세션 시작·요청·도구 직전에 무엇을 넣을지 정한다.

| `recall` | 세션 시작 | 요청 회상(정정·새 기억 줄 포함) | 도구 직전 |
| --- | --- | --- | --- |
| `auto`(기본) | 상시 핵심 묶음 | 있음 | 있음 |
| `on_demand` | 묶음의 남는 자리를 확정 규칙 전문으로 채움(옛 `rules`와 같음) | 없음 | 있음 |
| `off` | 기억 없음(판·새 판 안내 줄만) | 없음 | 없음 |

- 옛 키 `inject`는 그대로 읽는다: `full`→`auto`, `rules`→`on_demand`, `off`→`off`. 둘이 다르면 더 제한적인 값을 따른다.
- `orbit-mem config set recall X`와 `config set inject X`는 두 키를 함께 맞춰 쓴다(옛 실행 파일이 `inject`를 읽기 때문이다). `doctor`가 `recall` 값을 보인다.
- 같은 시각의 기억은 id 순으로 놓아 회상 결과가 실행마다 같다.

### 회상 문턱

요청 회상(B1)은 두 단이다. **확실한 줄**은 기억 하나가 아래 문을 차례로 모두 넘어야 들고, **후보 줄**은 거기에 들지 않은 관련 있을 수도 있는 기억을 제목과 id만 더 보여 대화 중인 AI가 고르게 한다(아래 「후보 줄」). 확실한 줄의 문은 다음과 같다. 값은 `orbit-mem config set <키> <값>`으로 바꾼다. 기본값은 공개 평가 묶음(`internal/bench/testdata/public_set.json`)의 학습 부분으로 골랐고, 잴 때는 `orbit-mem bench recall --set 키=값`을 쓴다(`internal/bench/README.md`).

1. 요청에 뜻 있는 낱말이 2개 이상이어야 한다(앞뒤 구두점·괄호와 조사·어미를 뗀 것, 「제대로」 같은 굳은 부사는 그대로). 두 글자 「X의」는 낱말만으로는 한 글자 명사+조사(「법의」)인지 한 낱말(「회의」)인지 가를 수 없어, 살아 있는 기억에 X가 통째 낱말로 있고 「X의」는 없을 때만 X로 뗀다(위임 회상과 `why`도 같은 낱말을 쓴다). 2개 미만이면 B1 자체를 내지 않는다.
2. 찾기 점수(0~1)가 `recallMinScore` 이상이다. 회상의 점수는 어느 기억에도 없는 낱말을 빼고 잰다. 이 빼기는 회상에만 있고 `memory_find`에는 없다(찾기 점수는 순위용, 회상 점수는 문을 여닫는 값이기 때문이다).
3. 맞은 뜻 있는 낱말의 비율이 문턱 이상이다. 맞은 낱말이 하나뿐이면 `recallMinCoverageOneWord`, 둘 이상이면 `recallMinCoverage`.
4. 찾기 점수가 3까지 넘은 기억 가운데 1위 점수의 `recallMinRelative`배 이상이다. 이미 이 세션에 준 기억도 1위 계산에는 든다.

| 키 | 기본 | 범위 | 뜻 |
| --- | --- | --- | --- |
| `recallMinScore` | 0.3 | 0 초과 1 이하 | 요청 회상의 찾기 점수 문턱 |
| `recallMinCoverage` | 0.25 | 0 초과 1 이하 | 맞은 낱말이 둘 이상일 때 맞은 비율 문턱 |
| `recallMinCoverageOneWord` | 0.3 | 0 초과 1 이하 | 맞은 낱말이 하나뿐일 때 맞은 비율 문턱 |
| `recallMinRelative` | 0.9 | 0 초과 1 이하 | 1위 점수의 몇 배 이상만 남길지 |
| `recallCandidateMinScore` | 0.2 | 0 초과 1 이하 | 후보 줄의 찾기 점수 문턱 |
| `recallCandidateMinRelative` | 0.6 | 0 초과 1 이하 | 후보 줄: 지금 자리에서 보이는 기억 전체 1위 점수의 몇 배 이상 |
| `recallMaxLines` | 5 | 3~10 | 확실한 줄과 후보 줄을 합친 줄 수 상한. 3이면 후보 줄이 없다(확실한 줄의 상한은 늘 3이다) |
| `recallChars` | 500 | 100~9000 | 요청 회상 글자 상한. 실제로는 500을 넘지 않는다(더 작은 값만 효과가 있다). 옛 기본값 1000을 적은 파일도 그대로 읽고 500으로 동작한다. `doctor`는 실제로 쓰는 값을 보인다 |
| `taskRecallMinWords` | 3 | 2~40 | 위임 회상: 기억이 맞혀야 하는 위임 글 내용 낱말 수 |
| `taskRecallMinScore` | 0.1 | 0 초과 1 이하 | 위임 회상의 찾기 점수 문턱 |
| `taskRecallMinRelative` | 0.3 | 0 초과 1 이하 | 위임 회상: 1위 점수의 몇 배 이상만 남길지 |
| `taskRecallMinTitleShare` | 0.05 | 0 초과 1 이하 | 위임 회상: 기억의 제목·주제에 나온 위임 글 내용 낱말의 드문 낱말 몫을 내용 낱말 수로 나눈 값이 이 이상일 때만 넣는다 |

**후보 줄**: 확실한 줄에 들지 않은 기억 가운데 찾기 점수가 `recallCandidateMinScore` 이상이고, 1위 점수(이 세션에 이미 준 기억과 세션 묶음의 기억도 넣어 잰다)의 `recallCandidateMinRelative`배 이상이며, 맞은 낱말이 둘 이상이거나 맞은 비율이 0.3 이상인 것을 점수 높은 순으로 덧붙인다. 머리말 아래 확실한 줄 다음에 「아래는 관련 있을 수도 있는 기억이다. 제목이 맞아 보이면 memory_get으로 읽는다」 한 줄과 `- 제목(60자까지) — id · 사용자 말|AI 추론` 줄이 온다(재검토·믿음 표시는 확실한 줄과 같고, 종류·본문·어긋남 줄은 없다). 확실한 줄이 없어도 후보 줄만 나올 수 있고, 분야 기억은 분야마다 후보 줄 하나까지다(확실한 줄이 이미 그 분야를 들었으면 없다). 두 단은 `recallChars`를 함께 지킨다: 확실한 줄이 먼저 쓰고, 후보가 들어갈 자리가 모자라면 첫 기억의 요약을 20자까지 줄이며, 그래도 안 들어가는 후보는 뺀다. 후보로 보인 기억은 같은 세션에서 다시 후보로 내지 않지만, 뒤 요청에서 확실한 줄에 들면 한 번 더 내고, 도구 직전 회상도 본문을 줄 수 있다. 위임 회상과 도구 직전 회상에는 후보 줄이 없다.

위임 회상은 요청 회상과 문턱을 따로 둔다. 위임 글은 길고 여러 주제를 담으며 「조사하라」 같은 시키는 말이 많아, 맞은 비율로 재면 맞아야 할 기억도 걸러진다. 그래서 시키는 말(명령형 어미 낱말·위임 머리 낱말·항목 번호)을 뺀 내용 낱말이 몇 개 맞았는지로 문을 연다. 여기에 제목 몫을 더한다: 긴 위임 글은 낱말이 많아 본문 어딘가에 맞기만 하는 기억이 문을 넘으므로, 내용 낱말 가운데 그 기억의 제목·주제에 나온 낱말의 드묾(저장소 안에서 드문 낱말일수록 큰 몫)을 내용 낱말 수로 나눈 값이 `taskRecallMinTitleShare` 미만이면 뺀다. 요청 회상(B1)은 이 문을 쓰지 않는다. 저장 때 중복 판정 문턱 `saveSimilarMin`(기본 0.69)은 이 문턱과 별개이고 위 「보존 등급·재검토일·주제·저장 거부」의 「저장 때 정리」가 설명한다.

### 도구 입력 문과 순위

아래 키는 기억을 얼마나 정확히 고르는지와 어떤 순서로 내는지를 정한다. `orbit-mem config set <키> <값>`이 받는 키(모르는 키를 주면 오류 메시지가 목록을 보인다)는 그 명령으로 바꾸고, 받지 않는 키는 `orbit-mem config`가 보이는 경로의 `config.json`을 고치며, 범위를 벗어난 값은 설정을 읽을 때 오류다.

설정 파일에 키가 적혀 있으면 그 값이 쓰이고, 기본값은 키가 없을 때만 적용된다. `orbit-mem install`과 `orbit-mem config set`은 설정을 저장할 때 모든 키를 파일에 적으므로, 한 번 저장한 파일은 그때의 값을 이어 쓴다. 기본값이 바뀐 키를 새 기본값으로 쓰려면 `config.json`에서 그 키의 줄을 지우거나 값을 고친다(`config set`이 받는 키는 위와 같다).

| 키 | 기본 | 범위 | 뜻 |
| --- | --- | --- | --- |
| `autoMode` | 켬 | true·false | 켜면 근거가 적힌 검증 사실(서버가 근거를 다시 확인한 것 포함)이 같은 범위·주제의 사용자 말 사실을 스스로 대체한다(원장에 남아 감사 목록에서 되돌린다). 끄면 어긋남으로 남기고, 기대는 일이면 세션에 한 번 사용자에게 확인하라는 지시가 붙는다. 켜든 끄든 AI 추정은 사용자 말을 대체하지 못하고, 사용자 말 규칙·결정을 다른 말로 바꾸는 일과 사용자 말끼리의 어긋남은 사용자에게 묻는다. `orbit-mem config set autoMode true\|false`로 바꾸고, MCP 서버는 저장마다 설정을 다시 읽으므로 다음 저장부터 적용된다. 아래 「확정 규칙과 감사 목록」 |
| `autoLearn` | 켬 | true·false | 켜면 정리할 때가 되었을 때(마지막 정리가 끝난 뒤 24시간이 지났고, 그 뒤 사람 요청이 있는 세션이 5개 이상) 세션의 첫 사람 요청에 정리 에이전트(`orbit-mem:cleanup`)를 뒤에서 띄우라는 한 줄이 붙고, 정리가 끝난 뒤 처음 시작하는 세션에 지난 정리 결과 한 줄이 나온다. Claude Code의 플러그인 0.21.0 이상일 때만 붙고 Codex에는 붙지 않는다. `orbit-mem config set autoLearn false`로 끈다. 끄면 지시도 잠금도 없고, 아직 보이지 않은 지난 결과 줄만 한 번 나온다. 아래 「배우는 정리」 |
| `toolInputGate` | 켬 | true·false | 켜면 도구 직전 회상에서, 호스트가 도구 입력을 준 호출은 확정된 규칙이 아닌 기억(교훈·사실·결정, 그리고 모든 후보)을 그 입력과 관련이 있을 때만 붙인다. 끄면 그 기억도 도구 이름만으로 판정한다 |
| `toolInputMinScore` | 0.5 | 0 초과 1 이하 | `toolInputGate`의 문턱: 도구 입력의 뜻 있는 낱말로 매긴 그 기억의 점수가 이 이상이어야 한다. 점수는 요청 회상과 같은 함수로 매기되, 낱말의 드묾은 도구 조건이 달린 기억 안에서 세므로 요청 회상 점수와 값이 다를 수 있다. 한 글자 영문·숫자 낱말(`-m`, `=1`)은 입력에서 뺀다 |
| `rankByScore` | 켬 | true·false | 켜면 점수 차가 `rankScoreMargin`보다 큰 기억이 확정 여부와 관계없이 앞서고, 점수 차가 문턱 안이면 확정이 앞선다. 끄면 늘 확정이 먼저이고 그다음이 점수다 |
| `rankScoreMargin` | 0.1 | 0 초과 1 이하 | `rankByScore`가 켜졌을 때 점수 차의 문턱 |
| `findStripParticles` | 꺼짐 | true·false | 켜면 `memory_find` 질의의 낱말마다 조사·어미를 뗀 낱말을 원래 낱말 뒤에 더해 찾는다(「배포를」은 「배포를 배포」). 명사의 끝 글자를 조사로 잘못 떼면 엉뚱한 낱말이 더해져 순위가 나빠질 수 있다 |

`autoMode`의 기본이 켬으로 바뀌어도 이미 설치된 설정 파일은 그 전에 `install`이 적어 둔 `"autoMode": false`를 그대로 들고 있어 저절로 켜지지 않는다. 그래서 새 실행 파일의 첫 `install`이나 MCP 서버 시작이 그 `false`를 한 번만 `true`로 옮긴다. 옮기기 전 설정 파일은 같은 폴더의 `config.json.bak-<YYYYMMDD>`(이름이 있으면 `-2`, `-3`)에 사본으로 남고, 옮겼다는 표시(기억 DB `meta`의 `automode.migrated`)를 먼저 잡으므로 다시 옮기지 않는다. 그 뒤 사용자가 `config set autoMode false`로 끈 값은 그대로다. 되돌리려면 사본을 복원하거나 `config set autoMode false`를 한다. 설정 파일을 읽거나 쓰지 못하면 파일은 그대로 두고 표시를 풀어 다음 시작에 다시 시도하며, 까닭을 stderr(`install`은 stdout)에 낸다. 한계: 옮기는 동안 `config set`이 끼어들면 그 값이 덮어써지고, 옮긴 직후 프로세스가 죽으면 표시만 남고 파일은 `false`일 수 있다(둘 다 시작 때 몇 번의 파일 작업 사이다). 새 실행 파일이 한 번도 뜨기 전에 `config set autoMode false`를 하면 그 `false`가 한 번 `true`로 옮겨질 수 있다(`update`가 곧바로 `install`을 부르므로 드물다).

`config set`이 받는 불리언 키(`autoMode`·`autoLearn`을 포함)는 `true`·`false`(`strconv.ParseBool`이 읽는 `1`·`0`·`t`·`f`도 받는다)를 받고 그 밖의 값은 오류다.

순위 규칙은 요청 회상·위임 회상·도구 직전 회상이 모두 쓴다. 차례는 이렇다. (1) `rankByScore`가 켜져 있고 점수 차가 `rankScoreMargin`보다 크면 점수가 높은 쪽이 앞선다. (2) 확정이 후보보다 앞선다. (3) 점수가 같으면 재검토 후보가 뒤로 간다(설정과 관계없이 늘 적용된다). 도구 직전 회상에서는 그 앞에서 확정된 규칙이 다른 기억보다 먼저라 점수에 밀리지 않고, 도구 입력이 없는 호출은 점수가 없어 확정이 먼저인 순서가 된다. 입력 조건이 달린 트리거(`Bash(git commit)`)는 이 스위치와 관계없이 늘 입력 조건을 지킨다.

### 뜻이 없어진 값

받기만 하고 효과가 없다. 오류는 아니다(단, `--rules`의 잘못된 값은 사용법 오류다).

- `--rules brief\|full`(`inject`·`why`): 확정 규칙의 짧은 꼴이 없어졌다.

## 얇은 CLI의 출력

`search`·`show`·`list`·`edit`·`stale`·`activity`·`import`는 MCP 도구와 같은 함수를 부른다(`forget`은 기억 저장소의 지우기를 직접 부르고, 지운 기억 id를 `--json`이면 `{forgotten, touched}`로 낸다). stdout이 터미널이면 사람이 읽는 표·글을, 파이프나 파일이면 JSON(도구 응답과 같은 구조)을 낸다. `--json`이면 언제나 JSON이다. 이 명령은 AI 도구 사용 사건(`tool.*`)으로 세지 않는다.

들여오기 규칙(`import`): 줄마다 기억 하나를 읽어 같은 id·종류·범위·상태·제목·본문·태그·시각·출처·나온 날로 넣고, 판 이력에 `import`(사유 `import: <파일 이름>`) 한 줄을 남긴다. 이미 있는 id(옛 Knowledge id가 같은 것 포함)는 그대로 두고 `exists`로, 지운 기억(`forgotten`에 있는 id나 옛 Knowledge id)은 되살리지 않고 `forgotten`으로, 같은 종류·범위·제목의 숨기지 않은 기억이 있으면 `duplicate`로, 깨진 줄이나 틀린 값은 `invalid`로 건너뛰고 줄 번호와 함께 알린다. 양쪽 기억이 다 있게 된 연결은 다시 잇는다. 쓰기 전에 `backups/before-import-*.sqlite` 사본을 만든다. `--dry-run`은 쓰지 않고 결과만 보인다.

## 활동 기록

순수 Claude Code·Codex 세션은 작업 현황 없이 활동 기록만 남긴다: 언제·어느 호스트·어느 프로젝트에서 무엇을 요청했는지다. `memory.db`의 `activity` 표(스키마 버전 `user_version` 3부터, 지금 7)에 세션 하나가 한 줄이다.

| 칸 | 뜻 |
| --- | --- |
| `host`, `session` | 기본키. 호스트(`claude`·`codex`)와 세션 id |
| `project_scope`, `project_label`, `cwd` | 프로젝트 범위(`project:<키>`)·이름·작업 디렉터리 |
| `launcher` | `human`(훅), `host`(호스트 계약을 거친 `orbit-mem host`·`inject`·`tool`: 누가 띄웠는지는 모른다). 끝난 배우는 정리가 남기는 줄(세션 `learn-<정리 id>`)은 `learn`이다(아래 「배우는 정리」). 0.17.0 전 orbit-pi가 띄운 세션의 옛 줄에는 `orbit-pi`·`studio`·`telegram`·`workflow`가 있다 |
| `parent` | 세션을 띄운 쪽이 준 `ORBIT_PARENT` |
| `started_at`, `last_at`, `ended_at` | 시작·마지막 활동·끝 시각(Unix ms). 다시 시작(resume·clear·compact)하면 끝 시각이 지워진다 |
| `prompts`, `first_prompt`, `last_prompt` | 요청 수, 첫·마지막 요청 글(비밀값을 가리고 공백을 접어 300자까지) |

- `session-start`가 줄을 만들고(있으면 다시 연다), `prompt`가 요청 수·시각·글을, `session-end`가 끝 시각을 남긴다. 시작 훅을 놓쳐도 첫 요청이나 끝이 줄을 만든다.
- 기억 DB가 없으면(설치 전) 훅은 아무것도 만들지 않는다.

찾기(`activity_find`·`orbit-mem activity`)는 이 표를 출처(`source`: `activity`)를 붙여 마지막 활동 최신순으로 준다. 옛 작업 기록 `work.db`는 0.17.0부터 읽지 않는다.

## MCP 도구

`orbit-mem mcp`(서버 이름 `orbit-mem`, 응답 글은 AI가 읽으므로 한국어). 도구는 11개다: 기억 도구 7개(`memory_find`·`memory_get`·`memory_save`·`memory_update`·`memory_forget`·`proposals`·`proposal_decide`), 활동 기록 `activity_find`, 정리 에이전트 전용 학습 도구 3개(`memory_learn_material`·`memory_learn_report`·`memory_learn_done`). `tools/list` 전체 글자 수에는 상한이 없고, 서버 안내(`instructions`)만 1,200자(룬) 이하다.

- 기억 7개: `memory_find`, `memory_get`, `memory_save`, `memory_update`, `memory_forget`, `proposals`, `proposal_decide`. `memory_save`·`memory_update`는 관련 기억 연결 `links`·`link`·`unlink`를 받고 `memory_get`은 `links`를 준다. `memory_find`는 기본으로 색인 꼴(`detail: "index"`: 건마다 `id`·`kind`·`state`·`appliesTo`·`title`)로 `limit` 기본 8건(최대 30)을 주고, `detail: "summary"`면 본문 앞 200자(`summary`)·`tags`·`pinned`가 더해진다. `states`는 기본이 후보·확정의 현재 값만이고, `stale`을 주면 만료·옛 버전인 후보·확정도, `hidden`을 주면 거절한 후보도 나오며 줄마다 `note`(「폐기됨」·「만료됨」·「옛 버전」)가 붙는다. 현재 값이 재검토 후보면 `note`가 「재검토 후보」이고, 열린 어긋남이 있으면 `conflict`에 「어긋나는 새 사실: 「제목」(id)」(여럿이면 「외 N건」)가 온다. `memory_get`은 본문을 기본 2,000자까지(자르면 끝에 「… (전문은 full: true)」), 출처는 최근 2개, `links`는 「제목 — id」 줄 최대 5개(더 있으면 「외 N개」)로 줄여 주고, `full: true`면 본문 전문과 출처·`links` 전부와 `aliases`를 준다. 현재 값이 아닌 기억에는 맨 앞에 `notice`(상태·사유·후계와 「지금 값으로 쓰지 마세요」), 재검토 후보에는 `review`, 어긋남이 있으면 `conflict`가 붙는다. `memory_save`는 `conflictsWith`(어긋나는 사용자 규칙 id)·출처 `verification`·`aliases`와, 사용자 말 출처를 여럿 줄 `source.excerpts`(발췌 목록, 20개 이하), 대화 확인의 답을 줄 `confirmQuote`를, `memory_update`는 `userQuote`(사용자 인용 기억을 바꾸라는 사용자 말, 규칙·결정이면 확인 요청 뒤의 답)·`directive`·`resolve: skip`·`aliases`·`tools`를 받는다. `memory_save`가 사용자 말 규칙·결정을 바꾸려 하면 아무것도 쓰지 않고 `saved: false`와 함께 `confirm`(바뀔 기억의 id·제목·요약·사용자에게 물을 말)과 `choices`(`supersede:<id>`·`skip`)를 돌려준다(아래 「확정 규칙과 감사 목록」의 대화 확인). AI가 부르는 `reviewed`(재검토함)는 사용자 말(`userQuote`)이 있어야 한다. `memory_forget`은 `ids`(1~20개)·`userQuote`(지우라고 한 사용자 말, AI는 꼭 준다. 사용자 말 규칙·결정이면 먼저 확인 요청이 오고, 그 답을 `userQuote`로 다시 준다)·`resolve: skip`(확인 요청을 닫음)·`directive`(사용자가 방금 직접 지시)·`reason`을 받아 기억을 DB에서 완전히 지운다(되돌릴 수 없다). 틀리거나 낡은 기억은 먼저 `memory_update`의 stale·supersede로 고친다. `proposals`는 감사·교정용이다: 기본(`status=audit`)은 감사 목록(`audit`)이고, `status=pending`은 남은 옛 대기 제안이다. `proposal_decide`는 `revert`(자동 변경 되돌리기)·`dismiss`(어긋남은 옛 값 유지로, 반복 교정은 확인함으로 닫기)와, 남은 옛 대기 제안에 쓰는 `approve`·`reject`를 받는다.
- 쓰는 쪽(actor)은 도구 인자가 아니라 서버가 정한다: `--actor`, 없으면 환경 `ORBIT_ACTOR`, 기본 `ai`.
- 활동 기록: `activity_find` — 입력 `query`·`host`·`project`(비우면 이 프로젝트, `all`이면 전부, 아니면 프로젝트 디렉터리 절대경로)·`since`(`YYYY-MM-DD`, RFC 3339, `7d`·`12h`)·`limit`(기본 20, 최대 100). 출력 `{"items":[{source, host, session, project, projectScope, cwd, launcher, parent, startedAt, lastAt, endedAt, prompts, firstPrompt, lastPrompt, summary?}]}`.
- 학습 도구 3개는 정리 에이전트 전용이다(아래 「배우는 정리」). 셋 다 잠금 표(`ticket`)가 있어야 하고, 표가 없거나 만료됐으면 오류다. 이미 끝낸 표는 `memory_learn_material`·`memory_learn_report`에서 오류이고, `memory_learn_done`은 `already: true`로 답한다(재료를 받은 적 없는 표만 오류). 입력은 `memory_learn_material`·`memory_learn_done`이 `{ticket}`, `memory_learn_report`가 `{ticket, items}`다. `orbit-mem tool`·`host call`이 받는 도구(`memory_find`·`memory_get`·`memory_save`·`memory_update`·`activity_find`)에는 들지 않는다.

## 적용 대상·제품 지도·상시 핵심

설계 · orbit-mem 2판 4.1·4.4, S3 명세(Atlas 명세 · orbit-mem 2판 S3).

- 적용 대상(`appliesTo`): `user`(모든 일), `product:<이름>`(한 제품), `product:?`(폴더에 묶음: 그 폴더와 그 아래에서 회상), `repo:<키>`(한 저장소). DB의 `scope` 열은 그대로 `global`(= user)·`project:<키>`(= repo)이고 `product:<이름>`·`product:?`가 더해졌다(`product:?`의 폴더는 `project` 열). 도구의 기억 JSON에는 `appliesTo`가 붙는다.
- 기준 폴더는 세션을 시작한 폴더다(훅 입력 `cwd`, MCP 서버 폴더). 범위 키는 원격이 있으면 원격 키, 원격이 없는 저장소는 주 저장소 경로(worktree가 함께 쓴다), git 밖이면 그 폴더다. 폴더와 그 위에 `.git`도 `HEAD`도 없고 `GIT_DIR`·`GIT_CONFIG_*` 같은 git 위치·설정 환경 변수도 없으면 git을 부르지 않고 그 폴더를 키로 쓴다. 한 세션의 요청·도구·서브에이전트 훅과 `host call`은 같은 폴더면 그 세션의 활동 줄에 마지막으로 기록된 판정(세션 시작, 또는 그 뒤 다시 판정한 요청 훅)의 키를 git 없이 다시 쓴다(세션 중 `git init`·원격 추가는 다음 세션 시작부터 반영된다). 다만 키가 폴더 자체인 저장소(원격 없는 저장소의 최상위 등)에서는 활동 줄만으로 git 안인지 알 수 없어 `host call`이 git에 다시 묻는다. git이 답하지 못한 판정(git을 띄우지 못함·시간 초과·신호나 뜻밖의 종료 코드로 끝남, 저장소인데 원격 설정을 읽지 못함)은 활동 줄에 남기지 않아 다음 훅이 git에 다시 묻는다. 활동 줄에 프로젝트가 없는 채로 끝나는 세션은 끝이 판정해 채운다.
- 규칙(`kind=rule`)은 `appliesTo`가 있어야 저장한다(사람의 일하는 방식은 대개 `user`). 그 밖에는 `appliesTo`를 비우면 그 폴더의 제품 → 여러 제품 폴더면 제목·본문에 이름이 하나 나온 제품 → 그 저장소 → git 밖이면 그 폴더(`product:?`, `warnings`에 「폴더에 묶음」) 순이다. 임시 폴더(`/tmp`·`$TMPDIR` 아래)는 `product:?`와 「임시 폴더」 경고다. `user`면 「모든 일에 적용」 경고와 지금 user 핵심 길이를, 제품 지도에 없는 제품이면 그 경고를 싣는다. 옛 입력 `scope`(`global`·`project`)는 0.14.x 동안 별칭으로 받고 경고한다(`appliesTo`와 다르면 거절).
- 제품 지도: `config.json`의 `products`(손으로 고친다).

  ```json
  "products": {
    "orbit-code-desktop": {
      "match": ["github.com/onidot-labs/orbit-studio", "~/_workspace/onidot/prototypes/orbit-desktop-*", "~/_workspace/onidot"],
      "names": ["Orbit 데스크탑"]
    }
  }
  ```

  `match` 한 줄은 git 원격 키(정규화한 `host/owner/repo`)이거나 `/`·`~`로 시작하는 폴더(글롭 `*`·`?`·`[…]` 가능, 그 폴더와 그 아래)다. git 원격이 있는 저장소는 원격 키로 찾는다. 맞은 줄 중 가장 구체적인 것(원격 키, 그다음 경로 마디가 많은 폴더)이 이기고, 같은 구체성에 제품이 둘 이상이면 그 폴더는 여러 제품 폴더다(상위 폴더 `~/_workspace/onidot`을 여러 제품에 적는 식). `names`는 요청 글에서 그 제품을 가리키는 말이다. `orbit-mem place`로 확인한다.
- 보이는 곳: `user`는 어디서나, `product:<이름>`은 그 제품의 폴더와 그 제품을 포함한 여러 제품 폴더, `repo:<키>`와 `product:?`는 그 저장소·폴더와 그 아래 모든 폴더·저장소(폴더 계층 상속: 세션 폴더에서 홈 바로 아래까지 올라가며 상위 폴더의 기억을 모두 가져온다). 세션 시작·요청 회상·도구 직전·`memory_find`(`here`)가 같은 판정을 쓴다. 요청 회상은 이 폴더의 제품(여러 제품 폴더면 요청 글에 이름이 나온 제품)의 기억을 사용자 공통보다 앞에 둔다.
- 상시 핵심(`pinned` 열): 확정된 `user`·`product:<이름>` 기억만 승격된다(`memory_save` `pin`, `memory_update` action `pin`·`unpin`, 판 이력 `pin`·`unpin`). 한도는 세션 시작에 들어가는 꼴(`- 제목 (id)` 줄과 본문)로 user 3,000자, 제품마다 2,000자다. 넘으면 자르지 않고 거절하며 그 층의 지금 핵심(id·제목·글자 수)과 합계를 돌려준다. `memory_save pin`이 넘치면 아무것도 저장하지 않는다. 승격된 기억을 대체한 새 판은 한도 안이면 승격을 이어받고, 넘치면 `warnings`에 「상시 핵심에서 빠짐」을 싣는다.
- 세션 시작 순서: user 핵심 → 이 폴더가 한 제품이면 그 제품 핵심(여러 제품 폴더는 넣지 않는다) → 고정 한 줄 「먼저 찾는 곳」(일이 닿으면 `memory_find`를 가장 먼저) → 꼬리 줄·해로운 자동 변경 되돌림 줄. 안내 줄을 포함해 합계 6,000자 이하. 핵심 밖 기억(상위 폴더에서 물려받은 것 포함)은 요청 회상·도구 직전·`memory_find`로만 들어온다.
- 처음 핵심 뽑기: `orbit-mem core --suggest [--scope user|product:<이름>] [--json]`이 층마다 한도 안에서 늘 지킬 확정 기억을 고른다(교정×3 + 어김×3 + 따름 + 사용자 말 2 순, 분야·도구 트리거·한도의 3분의 1을 넘는 것 제외). 아무것도 바꾸지 않는다. 사람이 틀린 것을 빼고 `orbit-mem core --pin <id,…>`로 승격한다(한도 거절·판 이력 `pin`). 사람이 직접 실행하면 그 실행이 근거다. AI가 대신 부르면(`ORBIT_ACTOR=ai`) 사용자 말 기억은 `--quote "사용자 말"`이 있어야 승격되고 그 말이 출처로 남는다. 내리기는 `memory_update action=unpin`.

## 보존 등급·재검토일·주제·저장 거부

기획 · Orbit Code K15.

- 보존 등급(`retention`): `volatile`(1~7일, 기본 7일 뒤 회상에서 빠지고 하루 정리가 낡음으로 바꾼다, 사용자 말을 담은 것은 그대로 둔다), 보통(기본), `durable`. 재검토일(마지막 확인 + 주기)은 휘발이 아니면 어느 등급에나 있고, 주기는 기본 90일이며 `reviewAfterDays`(최대 3,650일)로 바꾼다. 휘발은 `reviewAfterDays`를 줄 때만 재검토일이 있다. 사용자 말 출처도 사람의 저장도 아닌 저장이 365일을 넘는 주기를 주면 365일로 줄이고 `warnings`로 알린다.
- 재검토 후보: 재검토일이 지난 기억, 곧 마지막 확인 뒤 90일(주기를 바꿨으면 그 일수)이 지난 보통 기억도 「재검토 후보」로 표시된다. 회상 줄(`· 재검토 후보`)·세션 시작의 개수 줄·`memory_find`의 `note`·`memory_get`의 `review`·`orbit-mem audit`이 보인다. 기억을 빼지 않고 상태도 그대로이며, 순위는 점수와 확정이 같을 때만 뒤로 간다. 확인으로 세는 것: 만들기, 사용자 말로 다시 저장, AI가 이 기억이 나온 적 없는 다른 세션에서 다시 저장, 사용자 말이나 사람이 붙은 수정(내용·태그·도구 트리거·별칭·적용 대상을 바꾸거나 출처를 더하는 것), 감사 목록에서 어긋남을 닫아 옛 기억을 유지하기로 정한 것, `memory_update` action `reviewed`(맞다고 다시 봄). 확인이 아닌 것: 같은 세션의 재등장, 조회, 회상에 넣음, AI의 사용자 말 없는 수정. AI가 부르는 `reviewed`는 사용자 말(`userQuote`)이 있어야 한다.
- 후보 기한(0.13.0): `candidateExpiryDays`(기본 28, 0이면 끔)일 동안 만들지도 고치지도, 세션·요청에 넣지도, `memory_find`·`memory_get`으로 찾거나 읽지도, 사용 판정을 받지도 않은 후보는 하루 정리가 자동 낡음으로 돌리고 원장에 남긴다. 회상을 넣지 않는 설정(`recall` `on_demand`·`off`)에서는 후보가 쓰일 기회가 없으니 하지 않는다. 사용자 말 출처 기억은 대상이 아니고, 사건 기록이 기한보다 짧으면(새 설치) 하지 않는다. 되돌리면 후보로 돌아오고 다시 낡음으로 하지 않는다.
- 주제(`topic`): 같은 범위·주제의 기억은 하나만 회상한다(세션 시작 규칙 포함): 확정된 것 중 가장 최근 것, 확정이 없으면 후보·낡음 중 가장 최근 것. 후보는 확정(사용자 말)을 가리지 못하고, 최신 판이 낡아도 옛 판은 돌아오지 않는다. 날이 지난 휘발 기억은 현재값이 아니다.
- 저장 때 대체(설계 · orbit-mem 2판 4.2·4.3, 0.11.0): `memory_save`의 규칙·결정은 `topic`이 필수다(없으면 거절하고 이 범위의 주제 목록과 비슷한 현재값 3개를 보인다). 같은 범위·주제로 저장하면 옛 현재값을 낡음 + `superseded_by`로 돌리고, `supersedes: [id…]`는 범위·주제가 다른 옛 판도 같은 트랜잭션에서 대체한다. 사용자 말(출처 quote)은 옛 사용자 말을 `userQuote` 없이 대체한다. 사용자 말이 아닌 저장이 무엇을 대체하는지는 아래 「확정 규칙과 감사 목록」의 대체 정책이 정한다. `volatile`(임시라고 밝힌 말)은 같은 주제를 대체하지 않는다. 응답의 `superseded`·`conflicts`가 한 일을 알린다.
- 검색: `memory_find`·`orbit-mem search`의 질의는 SQLite FTS5 색인(`memory_index`·`memory_fts`, 스키마 판 5부터)로 후보를 찾고, 점수(0~1)는 Go가 매긴다: 질의 낱말 중 기억이 덮는 낱말의 IDF 가중 비율이고 제목 > 주제·태그 > 본문 순으로 무겁다(FTS5 `bm25()`는 기억이 한두 건일 때 점수가 무너져 쓰지 않는다). 한·중·일 글은 두 글자 바이그램으로 쪼개 색인한다. 색인은 기억을 쓰는 같은 트랜잭션에서 맞추고, 기억을 지울 때도 같은 트랜잭션에서 색인·FTS 줄을 지운다. 옛 실행 파일이 판 5 DB에 쓴 기억은 색인에 없는 「늦은 줄」이다: `memories`의 트리거 두 개(`memory_index_late_insert`·`memory_index_late_update`)가 넣거나 고친 기억 id를 늦은 표시 표 `memory_index_late`에 남기고, 검색은 표시된 기억만 지금 글로 훑어 함께 찾는다. 쓰기 호출이 한 번에 최대 200개씩, `orbit-mem migrate`·`install`·`backup restore`가 전부 채운다. 판 4 → 5 이전은 표를 만들고 전부 채우고, 표시 표가 없던 판 5 DB는 쓰기 열기가 전체 검사로 표시를 채운다. 그래서 늦은 줄이 없으면 쓰기·검색 비용이 기억 수와 거의 무관하다. 표시 없이 색인이 깨진 기억(색인 줄이나 FTS 줄이 지워짐)은 검색이 같은 읽기 트랜잭션에서 기억·색인·FTS 줄 수를 견주어(개수 비교 보호 장치) 어긋나면 그 검색만 전체를 훑어 맞춘다. 수가 그대로인 깨짐(표시 없이 색인 시각만 어긋남, 빠진 줄과 남는 줄이 같은 수)은 검색이 놓칠 수 있다. 깨진 색인은 `doctor`가 `index-broken`으로 알리고 `orbit-mem migrate --reindex`가 고친다. 기억 없는 색인 줄이나 색인 줄 없는 FTS 줄(고아 줄)은 `orbit-mem migrate`로는 지워지지 않는다(채우기는 늦은 줄만 채운다). 색인을 모두 다시 만드는 `--reindex`만 고치므로 `index-broken`의 고칠 명령이 `--reindex`다. 훅·읽기 op·`doctor`는 채우지 않는다(`doctor`는 늦은 줄을 `index-stale`로 알릴 뿐이다).
- 저장 때 정리(`memory_save`): 같은 범위에 비슷한 기억(두 기억 사이 비슷함 점수 `saveSimilarMin` 이상, 기본 0.69, `orbit-mem config set saveSimilarMin 0.75`)이 있으면 저장하지 않고 `saved: false`와 `similar`(최대 3개: id·제목·요약·주제, 믿을 수 없는 기억이면 `trust`)를 돌려준다. 비슷함은 두 기억의 낱말(제목·주제·태그·본문, 조사·어미를 뗀 것)이 서로를 덮는 비율의 기하 평균이라, 같은 기억이 몇 건 더 있든 그 짝만 본다. 같은 낱말의 다른 꼴(조사·어미·받침으로 붙는 어미, 영어 복수·활용)은 반만 맞는 것으로 센다. 짧은 기억이 긴 글에 다 들어 있거나 머리 낱말 하나만 같으면 1/3 이하라 잡지 않는다. 막는 판정은 엄격하게 둔다: 같은 틀에 값·시점·대상만 다른 새 사실(낱말 여섯 가운데 넷이 같은 짝, 0.67 안팎)은 막지 않고, 낱말을 바꿔 쓴 같은 주장도 거의 같지 않으면 막지 않고 아래 가까운 기억으로 보인다. 기본값은 평가 묶음(`internal/bench/testdata`)의 중복 사례에서 잘못 막음이 0이 되고 계속 막아야 할 시험(L-16 변형)을 지키는 범위의 가운데 쪽으로 정했다. 호출한 AI가 `resolve`로 다시 부른다: `add`(그래도 새로 저장)·`update:<id>`(그 기억의 제목·본문을 새 값으로 바꿈 — 합치려면 본문에 옛 내용도 넣는다)·`supersede:<id>`(그 기억을 대체)·`skip`(저장하지 않음). 같은 제목이면 출처를 그 기억에 더하고, 같은 범위·주제의 현재값은 대체한다(위). `idempotencyKey`를 주면 같은 키로 다시 불러도 한 번만 적용한다(재시도 안전).
- 가까운 기억(`memory_save`): 막지 않고 저장했는데 같은 범위에 조금 비슷한 기억(같은 비슷함 점수 `saveNearMin` 이상, 기본 0.22, `orbit-mem config set saveNearMin 0.3`)이 있으면 `saved: true`와 함께 `near` 한 줄에 그 id·제목을 점수 순으로 최대 3개 붙인다(제목은 30자에서 자르고 줄은 230자 이하, 저장 한 건에 200자 안팎). 바꿔 쓴 같은 주장이면 호출한 AI가 `memory_update`(stale·supersede)로 하나만 남긴다. 막을 때(`saved: false`)·같은 제목·같은 주제·`resolve`로 고른 저장에는 붙이지 않는다. 기본값은 평가 묶음의 중복 사례에서 (막음 ∪ 가까운) 상위 3의 적중이 묶음마다 옛 판 이상인 가장 높은 하한이다. `saveSimilarMin` 이상으로 두면 붙는 것이 없다.
- 출처 등급(`sources[].trust`): `owner`(사용자 본인 말)·`agent`(호스트 AI가 배운 것)·`untrusted`(웹·도구 출력·남의 글·로그)·`system`(자동화). 통로가 상한을 정한다: MCP·호스트(`orbit-mem tool`)로 저장한 출처는 `agent`까지이고, `sources[].trust`로 낮출 수만 있다(올리지 못한다). 기억의 등급은 출처 가운데 가장 높은 것이다. 출처가 `untrusted`·`system`뿐인 기억은 확정·상시 핵심 승격이 안 되고 `owner`·`agent` 기억을 대체하거나 `update:<id>`로 고쳐 쓰지 못하며(사용자 말이 있으면 된다), 회상에 「믿을 수 없음」 표시가 붙는다.
- 주장 하나: `memory_save`·`memory_update`에서 규칙·결정 본문이 1,000자를 넘으면 나눠 저장하라고 거절한다.
- 별칭(`aliases`): `memory_save`·`memory_update`가 받는 찾기용 다른 말·표기. 10개 이하, 각 50자 이하이고 넘으면 자르지 않고 거절한다(비밀값이 든 것도 거절). 태그와 같은 무게로 색인돼 `memory_find`와 요청 회상이 찾는 데만 쓰이고, 본문 글자 한도에 세지 않으며 회상 줄에는 실리지 않는다. `memory_update`는 목록을 통째로 바꾸고(빈 목록이면 비운다), 지금 값은 `memory_get`의 `full: true`가 `aliases`로 보인다.
- 같은 제목 다시 저장: 새 기억을 만들지 않고 출처와 다시 나온 날만 더한다. 본문이 다르면 응답 `warnings`가 「본문은 바뀌지 않았습니다」로, 태그·주제·도구 트리거·별칭·보존 등급·`ttlDays`·`reviewAfterDays`가 저장된 값과 다르면 「바뀌지 않은 칸」으로 알리니(고치려면 `memory_update`) 성공으로 읽지 않는다.
- 도구 트리거(`tools`): 도구 이름(`mcp__atlas__write_page`)이나 `*`로 끝나는 접두(`mcp__atlas__*`), 10개까지. `memory_save`·`memory_update`가 받는다. 이름 뒤 괄호에 입력 조건을 달 수 있다: `Bash(git commit)`·`Edit(package.json)`은 도구 입력(Bash는 명령, Edit·Read·Write는 `file_path`, 그 밖의 도구는 입력의 문자열 값)에 그 낱말이 있을 때만 걸린다. 입력을 `;`·`&`·`|`·줄바꿈으로 나눈 명령 조각 하나 안에서, 조건의 낱말이 같은 차례로 나오면 맞고 사이에 다른 낱말이 있어도 된다(`git commit`은 `git -C /w commit -m x`에 걸리고 `git commit-tree`·`git status; ls commit`에는 걸리지 않는다). 대소문자는 가리지 않는다. 접두(`*`) 이름에는 조건을 달 수 없고, 낱말이 없는 조건·`*`나 `;&|`가 든 조건·보이지 않는 글자가 든 조건은 저장할 때 거절된다. 같은 도구를 조건 없는 이름과 조건 달린 이름으로 함께 달면 조건 없는 쪽이 이겨 늘 걸린다. 입력을 넘기지 않는 호스트에서는 이름만으로 판정한다. 낱말을 나누는 규칙은 `contract/host/v1/README.md`의 「도구 입력」에 있다.
- 나이 감쇠: 요청 회상에서 관련도가 같으면 마지막으로 바뀌거나 다시 나온 지 30일 안 → 180일 안 → 그 뒤 순으로 앞에 둔다. 관련도가 먼저다.
- 회상 품질 고정 시험: `internal/inject/testdata/recall_fixtures.json`(모델 호출 없음). 회상 규칙을 바꾸면 이 묶음이 같은 답을 내는지 먼저 본다.
- 저장 거부(`memory_save`·`orbit-mem tool memory_save`): 비밀값, 원본 로그·스택 추적(세 줄 이상), 대화 전사(역할 표시 두 줄 이상), 모델을 향한 지시문(이전 지시 무시·시스템 프롬프트), 지금 일의 진행 상태(사용자 말 인용이 아닐 때)는 저장하지 않고 까닭을 돌려준다. 「3주 뒤」·「내일」·「in 3 weeks」 같은 상대 시간은 제목·본문에서 날짜로 바꾸고 `rewrites`로 알린다. 「배포 3일 전」처럼 사건에서 센 말일 수 있는 것은 바꾸지 않고 `rewrites`에 「바꾸지 않음(사건 기준)」으로 알린다. 규칙(일하는 방식)은 아예 바꾸지 않는다(제목이 날마다 바뀌면 다시 저장한 같은 규칙이 한 제목으로 모이지 않는다). 출처 발췌와 그 발췌를 그대로 품은 부분은 그대로 둔다. 들여오기의 저장에는 적용하지 않는다.
- 스키마: `memories`에 `retention`·`review_days`·`review_at`·`expires_at`·`topic`·`tools`·`pinned`(0.15.0) 열과 색인 `memories_topic`, `activity`에 `summary`(0.16.0, 활동 기록으로 옮긴 일지의 본문) 열, 표 `session_marks`(세션에 한 번만 알린 정정·새 기억·도구 회상)가 더해진다(판을 올리지 않고 판 4에 더했다. 판 5는 검색 색인이다). 새 판이 처음 열 때 `before-schema-*.sqlite` 사본을 남기고 열을 더한다. 표 `forgotten`(지운 기억의 id, 위 「지운 기억」)도 판을 올리지 않고 더했다: 판을 올리면 옛 실행 파일이 DB를 열지 못한다. 이 표가 없는 기존 DB를 쓰기로 처음 열면 `before-schema-*.sqlite` 사본이 하나 생긴다. 스키마 버전을 올리지 않은 위 변경은 옛 판 실행 파일이 열 이름을 대어 읽고 쓰므로 같은 DB를 함께 써도 깨지지 않고, 옛 판이 넣은 줄은 기본값(보통·날짜 없음·주제 없음)이 된다. 스키마 6은 스키마 버전을 올린다: 표 `sighting_sessions`(다시 나온 기록을 기억·세션·날로)·`utterances`·`utterance_shingles`(사용자 발언의 조각 해시)·`supersede_reverts`(되돌린 자동 대체 쌍)와 열 `memories.aliases`·`sources.rechecked`(서버가 근거를 다시 확인함)를 더하고, 스키마 6 DB는 옛 실행 파일이 열지 못한다(위 「설치」).

## 확정 규칙과 감사 목록

2026-11-01 사용자 결정 A2(Atlas 설계 · orbit-code 자율 완수와 학습 「확정 규칙」, 계획 · AU-6). 규칙은 저장 계층(`internal/memory`, MCP, CLI)에 있어, 하루 정리든 다른 자동화든 이 API를 거치면 같은 규칙을 지킨다. 옛 「승인 없는 자동 쓰기 금지」·「확정은 인용이나 승인으로만」을 대신한다.

- 사용자 인용 보호: 출처에 사용자 말(`quote`)이 있는 기억은 사람(`user`)이 아니면 고치기·확정·낡음·대체·합치기·(자동화의) 연결·태그를 하지 못한다(`ErrProtected`). 사용자 말(`userQuote`)을 주면 되고, 그 말이 새 출처로 남는다.
- 증거 확정: 후보는 회상에 쓰되 확정 뒤에 두고 「후보」로 표시한다. 증거가 하나라도 있으면 스스로 확정하고 원장에 남긴다. ① 세션도 날도 서로 다른 두 번 나옴(`confirmSeenDays`, 기본 2: 처음 저장과, 다른 세션에서 다른 날 같은 제목으로 다시 저장). 같은 세션에서 날만 넘겨 다시 저장한 것은 세지 않고, 하위 에이전트는 부모 세션으로 센다. 세션은 호스트의 세션 id이고, MCP 서버는 Claude Code가 준 세션 id(`CLAUDE_CODE_SESSION_ID`, 공개 문서에 없는 값이라 실행 중인 서버에서만 확인했다)를 쓰되 없으면 서버 실행 한 번을 한 세션으로 본다(같은 대화에서 서버가 다시 뜨면 다른 세션으로 세어질 수 있다). 세션을 모르는 저장은 한 세션으로 센다. 다시 나온 사이에 같은 범위·주제에 어긋남 표시가 열렸거나 같은 범위·주제의 기억이 거절됐으면 ①은 쓰지 않는다. ② 회상돼 따랐고 그 일이 검증을 통과했으며 그 세션에 교정·어김이 없는 세션 수(`confirmFollowedVerified`, 기본 2) ③ 검증 출처(`verification`)의 프로젝트 사실(종류 `fact`, 적용 대상 user가 아닌 것: 저장소·제품·제품 미정) 가운데 서버가 근거 파일을 직접 다시 읽어 확인한 것. 근거만 적힌 것(명령 출력 같은)은 후보로 남는다. ②의 사용 판정은 걷어낸 세션 끝 회고만 남겼으므로 0.17.0부터 새로 쌓이지 않는다(옛 판정은 계속 센다). 열린 어긋남 표시가 있거나 사람이 자동 확정을 되돌린 기억은 어느 증거로도 다시 자동 확정하지 않는다. 같은 범위·주제에 사용자 말로 확정된 현재 값이 있는 후보도, 어긋남 표시가 열려 있든 닫혔든 없든, 어느 증거로도 스스로 확정하지 않는다(사용자 말로 고를 때만 확정된다). 범위는 대체 정책 표와 같다: 규칙·결정·교훈과 종류가 서로 다른 쌍은 `autoMode`와 무관하게 막고, 사실끼리는 `autoMode`가 꺼져 있을 때만 막는다. 사람이 아닌 쪽이 사용자 말 없이 남은 옛 확정 제안을 승인해도 이 후보는 확정되지 않는다.
- 근거 다시 읽기: 검증 출처가 서버가 확인한 근거가 되려면 `ref`에 근거 파일의 절대경로를, `excerpt`에 그 파일 안의 글 그대로(공백을 접은 뒤 10자 이상)를 준다. 서버는 세션 폴더가 속한 git 작업 트리 최상위 아래의 일반 파일만 읽는다. 숨김 이름(`.`으로 시작) 폴더·파일 아래, 링크로 밖을 가리키는 경로, 1MiB를 넘는 파일, 최상위가 홈 폴더이거나 그 위인 작업 트리, git 밖은 읽지 않는다. 읽은 내용은 비교만 하고 남기지 않으며, 다시 확인하지 못한 까닭은 응답에 내지 않는다. 명령 출력 같은 근거는 다시 확인할 수 없다.
- 사용자 말 대조: 훅이 사람이 쓴 말의 낱말 두 개짜리 조각을 해시로만 30일 보관한다(원문은 남기지 않는다. 무엇을 어떻게 기록하는지는 아래 「사용자 발언 기록」). `memory_save`의 출처 `quote`는 그 `excerpt`(여러 말이면 `excerpts`의 모든 발췌)를 이 기록과 맞춰 본다. 모두 맞으면 사용자 말이고, 하나라도 기록에 없으면 출처를 `session`으로 낮춰 AI 출처 후보로 저장하며 `warnings`로 알린다(발췌가 여럿이면 못 찾은 것을 앞 60자씩 보인다). 기록에 없을 때 이 연결이 자기 대화를 알면(Claude Code의 세션 id가 있을 때) 그 대화의 기록에서 아직 읽지 않은 줄을 한 번 읽어 발언으로 남기고 다시 맞춘다. 발언 기록이 하나도 없으면(훅이 없는 호스트) 지금까지처럼 사용자 말로 받고 「사용자 말 대조 못 함」으로 알린다. 터미널의 사람이 쓰는 명령은 대조하지 않는다. `memory_update`·`proposal_decide`·`memory_forget`의 `userQuote`는 같은 규칙으로 대조하고, 기록에 없는 말은 빈 말로 취급해 사용자 말이 필요한 변경이면 거절된다. 발췌는 사용자가 한 말 그대로 주고, 줄일 때는 「…」로 표시한다: 처음과 끝 조각이 발언에 있고, 표시 없이 빠진 조각이 없고, 맞은 조각이 80% 이상이어야 한다. 세 낱말보다 짧은 발췌는 그 말 전체인 발언과만 맞는다. 거절한 기억의 제목을 다시 저장하면, 대조를 통과한 세 낱말 이상의 사용자 말이고 그 말이 거절 뒤의 것일 때만 되살려 확정하고, 아니면 저장하지 않고(`saved: false`) 까닭을 답한다. 한계: 대조는 지어낸 말을 막을 뿐 발췌가 발언의 문맥을 그대로 옮겼는지는 보증하지 않는다(같은 낱말이 두 번 나오는 발언에서 두 곳을 이어 붙인 발췌, 표시한 생략이 뜻을 뒤집는 것, 말의 앞뒤를 잘라 낸 것은 통과한다).
- 대체 정책: 저장이 같은 범위·주제의 현재값이나 `supersedes`로 지목한 옛 기억을 만나면 새 근거와 옛 근거로 대체할지를 정한다. 사용자 말 저장은 대체한다. 다만 옛 기억이 사용자 말 규칙·결정이고 새 저장이 다른 본문의 사용자 말이면 바로 대체하지 않고 아래 「대화 확인」을 거친다. 사용자 말이 아닌 저장(AI가 배운 것·검증 출처·자동화)은 사용자 말 규칙·결정과 user 범위(사람의 방식·사정) 사실을 대체하지 못하고 어긋남으로 남긴다. 같은 범위·주제의 사용자 말 사실은 설정 `autoMode`가 켜져 있으면(기본) 근거가 적힌 검증 사실(다시 확인한 것 포함)이 스스로 대체하고, 꺼져 있으면 검증 사실이 와도 대체하지 않고 어긋남으로 남긴다(서버가 근거 파일을 다시 읽어 확인한 검증 사실도 같다). 대체하지 못한 새 사실은 후보로 남아 주제의 현재 값을 빼앗지 않고, 저장 응답의 `conflicts`와 회상 줄이 알리며, 사용자가 옛 말을 유지할지 새 사실로 바꿀지 고른다(옛 사실에 사용자 말을 다시 붙이면 옛 값이 남고, 새 사실에 붙이면 새 사실이 확정되고 옛 사실이 대체된다). 대화에서 배운 사실은 `autoMode`와 무관하게 대체하지 않는다. 다른 범위·주제를 `supersedes`로 가리킨 사용자 말 사실도 어긋남이다. 스스로 대체한 것은 자동 변경으로 원장에 남아 감사 목록에서 되돌린다. 되돌리면 옛 기억은 확정으로 돌아오고 새 기억은 후보가 되며, 그 쌍은 다시 스스로 대체되지 않는다. 한 번 되돌린 옛 기억(감사 목록에서 어긋남을 닫아 유지하기로 한 것 포함)은 사용자 말이 아니면 어떤 새 기억으로도 다시 스스로 대체되지 않는다. 세션 시작이 새로 생긴 자동 대체를 알리는 줄은 위 `hook` 행에 있다. `autoMode`를 끄면 앞으로의 저장만 어긋남으로 남고 이미 대체된 것은 그대로다. 서버가 근거를 다시 확인했는지는 대체를 가르지 않고, 어긋남이 없을 때의 즉시 확정만 가른다.
- 대화 확인(사용자 말 규칙·결정): 출처에 사용자 말(`quote`)이 있는 규칙·결정(후보·확정)을 AI가 바꾸려 하면 사용자에게 대화에서 한 번 먼저 묻는다. 자동 모드를 켜든 끄든 같다. 묻는 변경은 일곱이다: ① 본문 고침, ② 제목 고침, ③ 대체(`memory_save`가 같은 범위·주제의 현재값이나 `supersedes`·`resolve`로 지목한 기억을 다른 본문으로 바꾸는 것, `memory_update`의 `action=supersede`), ④ 어긋남 쌍 정리(한쪽에 사용자 말을 붙이는 저장·고치기가 다른 쪽을 낡게 할 때), ⑤ `action=stale`, ⑥ 적용 대상(`appliesTo`) 옮김, ⑦ `memory_forget`. `proposal_decide`로 남은 옛 대기 제안 하나를 승인하는 것도 같다(제안 내용의 해시로 묻고, 거절은 변경이 아니라 묻지 않는다). 되돌리기 제안은 확인 밖이다: 사람의 `orbit-mem audit revert`가 쓰는 길이다. 이 변경은 아무것도 쓰지 않고 거절된다. `memory_save`는 `saved: false`와 `confirm`(바뀔 기억의 id·제목·요약·사용자에게 물을 말)·`choices`(`supersede:<id>`·`skip`)를 돌려주고, `memory_update`·`memory_forget`·`proposal_decide`는 같은 뜻의 오류 글을 돌려준다(`ids` 묶음 승인은 물을 수 없어 하나씩 `id`로 다시 부르라는 한 줄이 붙는다). AI는 보이는 기억의 요지와 함께 사용자에게 한 번 묻는다(「제가 기억하는 것(요지)과 다릅니다. 바꿀까요?」). 사용자가 답하면 AI는 그 답이 yes인지 스스로 판단하고, yes일 때만 답을 그대로 넘겨 다시 부른다: `memory_save`는 `resolve: "supersede:<옛 id>"`와 `confirmQuote`로, `memory_update`·`memory_forget`·`proposal_decide`(하나씩 `id`로)는 `userQuote`로 부른다. 아니라고 하면 `resolve: "skip"`(`memory_save`·`memory_update`·`memory_forget`)으로 요청을 닫는다. 서버는 뜻을 판단하지 않고, 넘긴 답이 이 대화에서 물은 뒤에 실제로 나온 사용자 발언인지만 본다. 통과하는 조건은 셋이다. (1) 호스트가 준 실제 세션이다. (2) 그 세션·그 기억에 만료 전의 열린 대기가 있고 새 주장(본문·제목·대상 등)의 해시가 같다(다른 말로 다시 부르면 다시 묻는다). (3) 확인한 말이 이 대화의 발언 기록에 있고 그 발언 시각이 물은 때보다 늦다(이 대화는 세션과 그 뒤 `/clear`·압축으로 이어진 지금 세션이다. 이어받은 대화에 복사된 옛 「맞아」는 시각이 앞서 막힌다). 대기(`confirm_waits`)에는 세션·기억 id·새 주장의 해시·물은 때·만료만 남고(원문 없음), 한 번 쓰면 지워지며 24시간이 지나면 만료된다. 하나라도 빠지면 바꾸지 않고 까닭(대기 없음·만료·다른 주장·발언 기록에 없음·물은 앞의 말)을 답한다. 맞는 발언이 없거나 물은 때보다 앞서면 대화 기록을 한 번 따라잡고 다시 맞춘다. 세션을 모르는 연결(호스트 세션 없이 도는 연결)은 확인을 받을 수 없다. 묻기만 하고 대기를 남기지 않으며 까닭을 알리고, 사람이 `orbit-mem edit`·`stale`·`forget <id>` 또는 `orbit-mem proposals approve <id>`를 직접 실행한다. `memory_save`가 세션을 모르는 채 확인을 실어 오면 옛 기억은 바꾸지 않고 새 말을 후보로 저장해 옛 말과 어긋남으로 남긴다(사람이 감사 목록에서 고른다). 묻지 않는 경우: ① 사람의 터미널 명령(`orbit-mem edit`처럼 사람의 통로)과 정규화한 본문(공백과 문장 끝 부호를 뺀 글)이 같은 재저장, ② 사용자가 `/orbit-mem:memory <인자>`를 직접 친 차례(그다음 사람 메시지가 올 때까지, 최대 1시간. 대화 기록을 끊김 없이 읽었을 때만이고, 그 차례에 시작한 하위 에이전트도 포함한다), ③ `directive: true`로 사용자가 방금 직접 시킨 변경(지시 문장은 `confirmQuote`·`userQuote`이고 그 문장이 이 대화에서 사용자의 마지막 메시지와 맞을 때만 통과하며, `memory_save`는 `resolve: "supersede:<id>"`로 대체할 하나를 지목해야 하고, `memory_update`·`proposal_decide`는 그 대상 기억에만 닿아 쌍 풀기로 닿는 다른 사용자 규칙은 따로 묻는다. `memory_forget`은 `ids`로 준 기억 모두에 닿는다). 대화 기록을 끝까지 읽지 못했으면 이 면제는 없고 묻는다. 사용자 말 사실·교훈은 확인 밖이어서 맞는 `userQuote`만 있으면 바뀐다. 규칙·결정의 종류(`kind`) 바꾸기는 AI가 못 하고 사람만 한다(사실로 낮추면 그 뒤의 고침이 확인을 거치지 않기 때문이다). `memory_update`의 그 밖의 변경(태그·도구 트리거·별칭·후보 확정·재검토함·핵심 올리기)은 사용자 말(`userQuote`)만 있으면 된다.
- AI 추정과 사용자 말: 사용자 말이 아닌 새 기억이 사용자 말 기억과 어긋나면 사용자 말이 현재 값으로 남고 AI 추정은 후보로 어긋남 표시가 붙는다. 사용자 말 규칙·결정을 AI가 고쳐도 고치기 전의 상태로 판단하므로, 고침이 붙이는 출처 때문에 AI 추정이 사용자 말처럼 읽히지 않는다. 사용자 말끼리의 어긋남(두 쪽 모두 사용자 말 규칙·결정)은 자동 모드와 무관하게 세션마다 쌍마다 한 번 사용자에게 묻는 지시가 회상 줄에 붙고, 사용자가 말로 고를 때까지 어느 쪽도 스스로 바뀌지 않는다.
- 확인된 제안 승인은 별도의 「사용자 확인 대체」 줄을 만들지 않고 승인한 제안의 원장 줄만 남긴다(일반 제안 승인과 같다). `ids`로 묶은 승인은 세션 확인을 싣지 못해 사용자 말 규칙·결정을 바꾸는 제안이 실패로 돌아온다.
- 확인·명시 지시 변경 되돌리기: 대화 확인을 거쳤거나 사용자의 직접 지시(`directive`, 스킬 인자)로 사용자 말 규칙·결정을 바꾸면 원장에 승인된 변경(상태 `approved`)으로 한 줄 남는다(제목은 「사용자 확인 대체·낡음·고침」 또는 「명시 지시 대체·낡음·고침」이라 `orbit-mem ledger`의 첫 줄만 봐도 가르고, 본문 둘째 줄에 「사용자가 대화에서 확인함」·「명시 지시: 스킬/말」). 자동 변경이 아니라서 감사 목록(`orbit-mem audit`, `proposals`의 `audit`)의 변경 칸에는 나오지 않고 `orbit-mem ledger`에서 원장 id를 찾는다. 되돌리기는 사람이 `orbit-mem audit revert <원장 id>`로 한다: 대체였으면 옛 기억은 확정으로 돌아오고 새 기억은 후보가 된다. AI가 `proposal_decide`의 `revert`로 하면 거절된다(사람이 한 변경과 승인된 변경은 사람만 되돌린다). 쓰인 대기는 지워졌으므로 되돌린 뒤 같은 확인을 다시 실어도 다시 묻는다. `memory_forget`은 되돌릴 수 없어 원장 줄을 남기지 않는다. 명시 지시 변경이 실제로 일어나면 그 기억의 열린 대기도 같이 닫힌다(바뀌지 않았으면 그대로 둔다).
- 대화 확인의 한계: 확인 대조는 그 말이 물은 뒤의 사용자 발언 기록에 있는지만 본다. 그 말이 실제로 「맞다」는 뜻인지는 서버가 판단하지 않고 부르는 AI가 판단한다(물은 뒤에 사용자가 한 다른 말을 확인으로 내밀어도 통과한다). 지어낸 말과 물은 앞의 말은 막는다. `directive`의 마지막 메시지 대조는 orbit-mem이 기록한 발언만 보고 뜻은 판단하지 않는다. 본문·제목 고침의 확인은 원장 줄(위)과 버전 이력(`memory_get`의 `history: true`, `orbit-mem show <id> --history`)이 남는다. 대화 기록 따라잡기는 실제 호스트와 이어서 시험하지 않았고 단위 시험으로만 확인했다.
- 어긋남 표시: 대체하지 못한 저장은 옛 기억을 그대로 두고 새 쪽을 후보로 저장하며 쌍에 어긋남 표시를 남긴다. 표시가 열린 동안 옛 기억에는 세션 시작의 핵심·요청 회상·도구 직전 회상 줄 밑에 「※ 어긋나는 새 사실: 「제목」(id)」가 붙고(최근 결정 줄은 id 뒤 `[…]`), `memory_find`·`memory_get`에는 `conflict` 칸이 붙는다. 자동 모드가 꺼져 있으면, 그리고 쌍의 양쪽이 모두 사용자 말 규칙·결정이면 자동 모드와 무관하게, 세션마다 쌍마다 한 번 「이 기억에 기대는 일이면 사용자에게 한 번 확인한다」가 그 줄에 더해진다(세션을 모르는 호출과 위임 글에는 없다). 줄은 지금 자리에서 보이는 현재값의 새 사실만 싣고, 다른 프로젝트·낡은 기억의 제목은 싣지 않는다. 표시를 푸는 것은 사용자 말이다. `memory_update`의 `action=reviewed`는 사용자 말을 줘도 재검토일만 미루고 열린 어긋남은 풀지 않는다. 새 쪽에 사용자 말이 붙으면 같은 범위·주제의 옛 쪽을 대체하고(`memory_update`의 `action=confirm`과 `userQuote`도 같다: 옛 쪽은 대체되고 핵심 자리가 넘어간다. 옛 쪽이 사용자 말 규칙·결정이면 먼저 확인 요청이 돌아오고 위 「대화 확인」을 따른다), 옛 쪽에 사용자 말이 붙으면 옛 값을 유지하고 새 후보는 스스로 확정되지 않는다(범위·주제가 다르면 표시만 닫는다). 감사 목록에서 어긋남을 닫는 것(`dismiss`)도 옛 값 유지이고, 그 뒤 새 쪽에 사용자 말이 붙으면 마음을 바꾼 것으로 보아 새 쪽이 옛 쪽을 대체한다. 사용자 말은 `memory_save`의 `quote` 출처나 `memory_update`의 `userQuote`다.
- 자동 변경: 자동화의 확정·합치기·낡음·대체(`supersede`)·연결·태그·고치기(`edit`)·재분류(`reclassify`)와 자동 변경의 되돌리기는 승인 없이 적용되고, 제안 표에 상태 `auto`로, 효과 원장에 한 줄로 남는다(`SubmitChange`·`AutoApply`). 사람 승인 대기열은 없다(0.13.0, Atlas 설계 · orbit-mem 2판 18절). 적용하지 않는 것은 결과에 까닭(`reason`)을 돌려준다: 증거 없는 확정(후보로 남음), 사용자 인용 기억·사람이 한 변경·지침 파일·플러그인 원본(하네스) 파일에 닿는 변경(`askUser`: 일하는 중에 사용자에게 묻고 `userQuote`로 다시), 방향(`direction`). 사람이 거절한 제안과 되돌린 자동 변경은 자동화가 다시 하지 않는다. 효과 판정은 교정·어김 → 상관없음 차례로 견준다. 효과 판정이 「해로움」인 자동 변경은 하루 정리가 되돌리고(`RevertHarmfulAuto`) 사건 `audit.auto_reverted`와 세션 시작 한 줄로 알린다.
- 반복 교정: 교정 사건에 대상(`memory`·`skill`·`role`)을 둔다. 대상마다 교정이 나온 세션 수가 `correctionRepeatSessions`(기본 3) 이상이면 감사 목록에 보이고, 스킬·역할이면 하네스 개선 후보다. 확인함을 누르면 그 뒤 교정만 다시 센다. 교정 사건은 사용자가 인용한 말(원문도 해시도)을 보관하지 않아, 감사 목록의 반복 교정에는 횟수와 기준만 보이고 「최근 사용자 말」(`quotes`)은 없다. 이미 만든 백업 파일은 바뀌지 않는다.
- 작업 회고(AU-5)는 0.17.0에서 걷어냈다. 그 회고가 남긴 기억(출처 `work`, ref = 작업 id)은 그대로다. 태그 `procedure`(「절차」)인 교훈이 서로 다른 작업 `correctionRepeatSessions`개 이상에서 나오면(출처 `work`의 ref 수, 확인함 뒤만) 하네스 개선 후보(`correction:procedure:<기억 id>`)로 감사 목록에 보인다.
- 기준 횟수 `confirmFollowedVerified`·`correctionRepeatSessions`는 E2로 실사용 기억 DB 사본을 재서 정한 추천값이며 사용자 결정 대기다(근거는 계획 · AU-6). `orbit-mem config set <키> <1-30>`으로 바꾼다.
- 사람의 결정: 사람이 아닌 쪽(AI)이 사용자 인용 기억에 닿는 남은 옛 대기 제안을 승인·거절하거나 어긋남 표시를 닫으려면 `userQuote`가 있어야 한다. 자동 변경을 되돌릴 때도 그 변경이 바꾼 기억 가운데 사용자 말을 담은 것(자동 대체의 옛 기억)이 있으면, 사용자가 그렇게 하라고 한 말을 `userQuote`로 줘야 한다. 사람이 확정 기억을 후보로 내리면 보류(`hold`)로 남아 자동화가 다시 확정하지 않는다(사람이 확정하면 풀린다).
- 표: `audit_flags`(어긋남 `conflict`·보류 `hold`), `audit_acks`(반복 교정 확인함), 색인 `events_kind`. 스키마 판 4부터.
- 한계: actor는 서버·명령을 띄운 쪽이 정한다. 호스트 AI가 셸로 `orbit-mem edit`를 직접 부르면 사람(user)으로 쓰인다. 대화 중 AI가 새 기억을 저장하며 사용자 인용 기억에 잇는 연결은 기억 내용을 바꾸지 않아 막지 않는다. 출처 `quote`·`verification`은 쓰는 쪽이 붙이는 표시이므로, 스킬·MCP 안내가 「사용자 말 그대로」「실제로 돌린 검증」에만 쓰라고 한다. `quote`는 위 사용자 말 대조가 지어낸 말을 걸러 내고, `verification`은 `ref`·`excerpt`가 있어야 증거이며 즉시 확정에는 서버가 근거 파일을 다시 확인해야 한다.

## 사용자 발언 기록

사용자 말 대조(위 「확정 규칙과 감사 목록」)가 맞춰 보는 기록이다. 요청 글만이 아니라 Claude Code의 대화 기록(JSONL, 세션마다 한 파일)에서 사람이 한 말을 읽어 남긴다.

| 읽는 때 | 하는 일 |
| --- | --- |
| 요청 훅(`prompt`) | 요청 글과, 훅 입력의 대화 기록 경로(`transcript_path`)에서 아직 읽지 않은 줄의 사람 말을 남긴다 |
| 턴 끝 훅(`stop`, Claude Code만) | 호스트 계약 `trail`: 기록에서 아직 읽지 않은 줄의 사람 말을 남긴다. 아무것도 출력하지 않는다. 작업 도중 보낸 글은 요청 훅 때는 기록에 아직 없어 이 훅이 따라잡는다 |
| 저장 순간 | `memory_save`의 `quote` 출처·`confirmQuote`, `memory_update`·`proposal_decide`·`memory_forget`의 `userQuote`가 기록에 없으면 MCP 서버가 자기 대화의 기록을 읽어 따라잡고 한 번 더 맞춘다. 연결이 자기 대화를 알 때만이다(Claude Code의 세션 id가 있을 때) |

- 사람 말로 보는 줄은 셋이다. 사람이 친 요청, 작업 도중 보낸 글(`queued_command`·`humanTurn`), 질문 카드(`AskUserQuestion`)의 답이다. 카드 답은 그 카드의 선택지 이름이면 고른 선택지(「(추천)」 표시는 뗀다, 여러 개를 고르면 이름마다)로, 아니면 직접 쓴 글로 남긴다. 모두 요청 훅과 같은 사람 글 판정(`inject.PersonWords`)을 한 번 더 거친다.
- 그 밖의 줄은 남기지 않는다: 도구 결과, 훅 문맥, 작업 알림, 다른 세션·에이전트의 글, 시스템 알림, 압축 요약, `origin`이 없는 평문 줄(줄 모양만으로는 사람 글인지 확정할 수 없다). 놓치는 쪽이 안전하다. 그 말을 인용한 저장이 후보로 내려갈 뿐이다.
- DB에는 원문이 남지 않는다. 발언은 낱말 두 개짜리 조각의 해시와 발언 전체 글의 해시(`utterances.full_hash`)(둘 다 HMAC-SHA256 앞 16바이트, DB마다 다른 솔트)와 호스트·세션·시각으로만 30일 남고 하루 정리가 지운다. 어디까지 읽었는지는 읽은 위치 표(`transcript_cursors`)에 세션마다 파일 경로·바이트 위치·그 앞 줄의 표지(줄 길이와 해시)·이어받은 앞 세션으로 둔다. 다음 읽기는 그 자리에 같은 줄이 있을 때만 이어 읽고, 없으면(파일이 새로 쓰였거나 줄었다) 끝에서부터 다시 읽는다. 쓰는 중인 마지막 줄은 읽지 않고 다음에 넘긴다.
- 한 번의 읽기는 발언 32개·낱말 8,000개까지 남기고, 상한에 걸리면 남긴 마지막 발언의 줄까지만 위치를 옮겨 나머지를 다음 읽기에 넘긴다. 처음 읽기는 파일 끝에서 4MiB, 이어 읽기는 새 줄이 16MiB를 넘으면 끝에서 16MiB만 읽는다. 건너뛴 앞부분의 말은 기록되지 않는다. `trail`과 요청 훅의 기록 단계는 op의 시간 한도(기본 1초) 안에서 돈다. 없거나 비었거나 일반 파일이 아닌 기록은 오류 없이 건너뛴다.
- 출처 `quote`에는 `excerpt` 하나 대신 `excerpts`로 사용자 말을 여럿(20개 이하) 줄 수 있다. 모두 기록과 맞아야 사용자 말이다.
- `/clear`·압축 뒤: 이어진 세션의 기록 파일 머리에는 앞 세션을 가리키는 줄(`derived-from`: `clear`·`compact`·`fork`·`resume`)이 있다. 읽을 때 이를 읽은 위치 표에 적는다. MCP 서버는 뜰 때 받은 세션 id를 그대로 들고 있어, 앞 세션에서 시작해 `clear`·`compact`로 이어진 세션을 따라가 지금 세션을 정한다(`confirmQuote`는 이 연결의 세션과 이어진 지금 세션의 발언만 본다). `fork`·`resume`은 다른 프로세스가 새 id로 이어받으므로 따르지 않는다. 이어진 세션이 둘 이상이거나 고리가 있거나 16단을 넘으면 어느 기록도 읽지 않고 멈춘다. 추측으로 다른 대화의 기록을 읽지 않기 위해서다.
- Codex는 대화 기록을 읽지 않는다. 요청 훅이 남기는 요청 글만 기록된다.
- 제한: 기록 줄 모양은 Claude Code 2.1.322~2.1.340에서 `claude -p`로 잰 것에 맞췄다. 다른 버전과, 대화형 앱에서의 `/clear`·압축 뒤 세션 이음은 재지 못했다. 카드 답은 그 카드를 부른 줄과 답 줄이 다른 읽기 구간에 걸리면 놓친다. 같은 구간을 두 프로세스가 함께 읽으면 먼저 쓴 쪽만 반영된다.

## 배우는 정리

세션이 끝난 뒤의 대화를 읽어야 알 수 있는 일(사용자가 AI를 고친 말, 넣어 준 기억을 따랐는지, 중복·낡은 기억·주제 없는 기억)을 호스트가 띄운 정리 에이전트가 맡는다. orbit-mem은 모델을 부르지 않는다. 때를 판정해 세션에 한 줄을 붙이고, 에이전트에게 재료를 주고, 에이전트가 낸 결과를 검증해 적용한다.

```mermaid
flowchart TD
    A[세션의 첫 사람 요청] --> B{정리할 때인가}
    B -- 아니오 --> Z[지시 없음]
    B -- 예 --> C[잠금 표를 잡고 지시 한 줄을 붙임]
    C --> D[세션이 orbit-mem:cleanup을 백그라운드로 띄움]
    D --> E[agent-gate 훅: 살아 있는 표면 허용]
    E --> F[memory_learn_material → memory_learn_report → memory_learn_done]
    F --> G[다음 세션 시작에 지난 정리 한 줄]
```

- 정리할 때: 마지막 정리가 끝난 때가 없거나 24시간보다 오래됐고, 마지막으로 끝낸 정리가 맡은 세션의 끝(그 정리가 표를 잡은 때의 10분 전) 뒤, 지금의 10분 전까지 시작한 사람 세션(요청이 하나 이상 있는 Claude Code 세션)이 5개 이상이며, 살아 있는 표가 없을 때다. 마지막 정리가 끝난 때는 끝낸 정리(`memory_learn_done`)의 끝낸 시각과, 재료를 받고 끝내지 않은 채 만료된 정리의 만료 시각(표를 잡은 때부터 2시간) 가운데 늦은 것이다. 그래서 에이전트가 `memory_learn_done`을 부르지 않아도 다음 정리는 24시간 뒤에야 잡힌다. 재료를 받지 않고 만료된 표(미실행)는 이 시각을 바꾸지 않는다. 정리가 한 번도 끝나지 않았으면 7일 안의 세션을 센다. 표를 잡은 때의 10분 전을 경계로 세션을 나눠, 끝낸 정리끼리 맡는 세션이 겹치지도 비지도 않는다. 끝내지 않은 정리가 맡았던 세션은 다음 정리가 다시 읽는다(구간을 건너뛰지 않는다). 그 정리가 이미 센 교정·판정은 다시 세지 않고, 이미 바꾼 기억은 대상 검사(살아 있지 않음·이미 주제 있음·이미 이어짐)에 걸려 다시 바뀌지 않는다.
- 지시를 붙이는 요청: 설정 `autoLearn`이 켜져 있고, 호스트가 Claude Code이며, 훅을 부른 플러그인이 0.21.0 이상(`--plugin-version`, 정리 에이전트가 든 첫 버전)이고, 서브에이전트가 아닌 세션의 첫 사람 요청(활동 기록의 요청 수가 0)일 때만이다. 세션 시작을 놓쳐 활동 줄이 없는 세션, 압축·재개로 이미 요청이 있는 세션에는 붙이지 않는다. 회상 설정(`recall`)과는 무관하다. 지시는 `[orbit-mem 정리] 하던 일은 그대로 이어 가고, 뒤에서 orbit-mem:cleanup 에이전트를 백그라운드로 띄워라. 잠금 표: <43자>` 한 줄이고, AI가 읽는 글이라 사람의 언어 설정과 관계없이 한국어다. 그 줄만큼 요청 회상 몫을 줄여 요청 훅의 글자 상한을 넘지 않는다.
- 잠금 표: 표는 DB 전체에 살아 있는 것이 하나뿐이다(훅 둘이 동시에 잡으려 하면 하나만 이긴다). 표 원문(무작위 32바이트, 43자)은 그 지시 줄에만 있고 DB에는 SHA-256만 남는다. 만료는 표를 잡은 때부터 센다: 재료를 받지 않으면 1시간, 끝내지 않으면 2시간이 지나 만료된다(에이전트가 재료를 받기 전에 사라지면 같은 일이 다음 때에 다시 잡히고, 재료를 받은 뒤 사라지면 24시간 뒤에 잡힌다).
- 허용 훅(`agent-gate`, Claude Code `PreToolUse`의 `Agent|Task`): 호스트의 자동 권한 판정은 훅이 시킨 백그라운드 에이전트 실행을 막는다. 그래서 에이전트를 띄우기 직전에 이 훅이 `gate` op로 묻고, 에이전트 종류가 정확히 `orbit-mem:cleanup`이고 위임 글에서 뽑은 43자 후보(앞 4개까지) 가운데 하나가 살아 있는 표일 때만 허용(`allow`)을 낸다. 판정은 0.5초 안에 끝나야 한다. 도구 입력의 키는 `description`·`prompt`·`subagent_type`·`run_in_background`·`name`뿐이어야 하고, 키 이름은 대소문자까지 정확해야 하며 중복되면 안 된다. 그 밖의 모든 경우(다른 에이전트, 표 없음·만료, 다른 키, DB 없음·옛·새 버전, 시간 초과)는 아무것도 출력하지 않아 호스트의 평소 권한 판정으로 간다. 거절을 내지는 않는다.
- 정리 에이전트(`agents/cleanup.md`, 정본은 `internal/memplugin/source/agents/cleanup.md`): 도구 허용 목록은 다섯 개뿐이다. `memory_learn_material`·`memory_learn_report`·`memory_learn_done`·`memory_find`·`memory_get`(플러그인 이름을 붙인 `mcp__plugin_orbit-mem_orbit-mem__…`). 플러그인 빌드가 이 목록 밖의 도구가 든 에이전트 정의와, `name`·`description`·`tools` 세 줄 말고 다른 머리말(모델 지정·금지 도구 등)이 든 정의를 거절한다. 허용 훅이 안전한 것은 이 목록이 에이전트가 할 수 있는 일을 묶기 때문이다. 에이전트에게는 사용자에게 묻는 길이 없고(허용 목록이 막는다면), 판단이 서지 않으면 바꾸지 않고 남긴다. 에이전트가 시작·도구 호출할 때는 기억을 넣지 않는다(읽는 재료에 자기 주입이 섞이지 않게).
- 재료(`memory_learn_material`): 정리 대상 세션마다 그 세션에 넣은 기억(`injected`)·그 세션이 저장한 기억(`saved`)·그 세션의 사용자 발화 발췌와 답과 도구 호출 요지(`digest`)와, 합칠 만한 중복 후보(`duplicates`, 50쌍까지), 주제 없는 기억(`topicless`, 100개까지)이다. 응답으로만 나가고 DB에는 쓰지 않는다. 재료의 글자 수가 40,000자를 넘으면 오래된 세션부터 뺀다. 응답이 호스트의 도구 출력 한도(약 5만 자)를 넘으면 에이전트가 읽을 수 없어 재료 상한은 그보다 낮게 두고, 재료를 감싼 JSON까지 합친 응답이 45,000자를 넘으면 한 번 더 줄인다.
- 결과(`memory_learn_report`): 항목 종류는 여섯이다. `correction`(사용자가 AI를 고친 말, 그 세션 발언 기록에 있는 인용만), `judgment`(넣은 기억을 따랐는지: `followed`·`violated`·`irrelevant`), `merge`(같은 내용 기억 합치기, 하나가 나머지 1~10개를 대신한다), `stale`(낡은 기억), `topic`(주제 없는 기억에 주제 달기), `link`(두 기억 잇기). 표 하나에 모든 호출을 합쳐 50개까지 받고 넘치는 항목은 거절한다. 표 하나가 바꾸는 기억(합침이 흡수하는 기억, 낡음·주제 달기 대상)도 모든 호출(동시에 온 것 포함)을 합쳐 50개까지다. 적용하면 50개를 넘는 항목은 통째로 거절하고(`over_change_limit`), 그 앞에 적용한 항목은 그대로 둔다. 잇기는 기억의 버전을 바꾸지 않아 세지 않는다. 적용 전에 거절된 항목과 합침이 흡수 도중 멈춰 바꾸지 못한 몫은 세지 않는다. 항목마다 따로 검증해 적용하거나 까닭과 함께 거절하며, 에이전트가 사용자에게 무엇을 묻는 길은 없다.
- 사용자 말 기억에 대한 한계: 사용자 말을 담은 기억(규칙·결정 포함)은 `judgment`와 `correction`의 대상이 될 수 있다. 이 둘은 기억을 바꾸지 않는 기록(사건)이라서 사용자 규칙을 따랐는지·어겼는지가 바로 그 판정이기 때문이다. `merge`·`stale`·`topic`·`link`는 기억을 바꾸므로 사용자 말 기억에는 거절된다. 그 밖에도 인용이 기록에 없거나 기록이 없어 맞춰 볼 수 없는 교정, 그 세션에 넣지 않은 기억의 판정, 상시 핵심에 대한 「무관」 판정, 이미 센 교정·판정, 살아 있지 않은 기억이 대상인 항목은 거절한다. 같은 세션·같은 기억의 판정은 한 번만 센다. 교정은 인용을 300자(비밀값은 가린다)까지 사건으로 남기므로, 이 인용은 위 발언 기록의 30일 해시와 달리 사건 기록이 지워질 때까지 남는다.
- 지난 정리 줄: 정리가 끝난 뒤 처음 시작하는 세션의 시작 묶음 끝에 「지난 정리: 교정 N · 따름 N · 어김 N · 합침 N · 낡음 N — 되돌리려면 감사 목록(proposals status=audit)」가 한 번 나온다. 다섯 수의 합이 0이면 줄이 없다(주제 달기·잇기는 줄에 세지 않는다). 따름·어김은 정리가 열려 있던 동안 기록된 사용 판정의 수다. 에이전트가 재료를 받고 `memory_learn_done` 없이 표가 만료된 정리도 끝난 정리로 보고 한 번 알린다. 다섯 수 가운데 0이 아닌 것이 있으면 「지난 정리(끝내지 않고 멈춤): 교정 N · 따름 N · 어김 N · 합침 N · 낡음 N — 되돌리려면 감사 목록(proposals status=audit)」, 모두 0이면 「지난 정리는 재료를 받고 끝내지 않은 채 멈췄다 — 바뀐 것이 있으면 감사 목록(proposals status=audit)에서 확인」이 나온다. 끝내지 않은 정리는 활동 기록 줄을 남기지 않는다. 정리가 끝나면 활동 기록에 `launcher`가 `learn`인 줄(세션 `learn-<정리 id>`, 요약에 항목 종류별 수)도 하나 남고, 이 줄은 위의 사람 세션 수에 들지 않는다. 보였다는 표시는 줄이 실제로 묶음에 실린 뒤에만 남기므로, 표시를 쓰지 못하면 다음 세션이 같은 줄을 한 번 더 낸다. 줄은 호스트를 가리지 않고 먼저 시작한 세션이 받는다. 두 세션이 동시에 시작하면 같은 줄이 두 번 나올 수 있다.
- 미실행 알림: 정리를 시켰는데 에이전트가 재료를 받지 않고 표가 만료되는 일이 3번 이상 연속이면 「정리 에이전트가 N번 연속 시작되지 않았다 — 플러그인이 최신인지 확인하거나 orbit-mem config set autoLearn false로 끈다」가 그 연속에 대해 한 번 나온다. 에이전트가 재료를 받거나 정리를 끝내면 다시 센다. 재료를 받고 끝내지 않은 정리는 미실행이 아니고 위의 지난 정리 줄로 알린다. `autoLearn`이 꺼져 있으면 알림은 없다.
- 켜고 끄기: 기본은 켬이다. `orbit-mem config set autoLearn false`로 끄면 지시도 잠금도 없다(아직 보이지 않은 지난 결과 줄만 한 번 나온다). 플러그인이 0.21.0보다 낮거나 호스트가 Codex이면 설정과 관계없이 지시가 없다.
- 되돌리기: 합침·낡음·주제 달기·잇기는 자동 변경으로 원장에 남고 감사 목록의 변경 칸에 「배우는 정리 …」 제목으로 보인다(`supersede`·`stale`·`edit`·`link`). 틀린 것은 `orbit-mem audit revert <원장 id>`(또는 `proposal_decide`의 `revert`)로 이전 버전으로 되돌린다. 되돌린 변경은 정리가 다시 하지 않는다. 교정·판정은 기억을 바꾸지 않는 사건이라 되돌릴 항목이 아니다. 반복되면 「반복 교정」으로 감사 목록에 보이고 확인함으로 닫는다.
- 제한: 재료는 40,000자까지만 싣고, 넘치는 오래된 세션은 그 정리에서 다루지 못한다(응답이 호스트의 도구 출력 한도(약 5만 자)를 넘으면 에이전트가 읽을 수 없어 상한을 그보다 낮게 둔다). 정리를 읽는 쪽(훅)과 에이전트를 띄우는 쪽(세션)은 호스트가 붙인다. 호스트가 지시를 따르지 않으면 표는 만료되고 미실행 알림이 센다. 에이전트가 잘못 판단하거나 재료·기억 본문에 든 글에 홀려 틀린 변경을 보고하면, 그 정리가 바꾼 기억(50개까지)은 사람이 감사 목록에서 되돌리기 전까지 남는다. 끝내지 않고 멈춘 정리는 24시간마다 한 번만 잡히고 그때마다 지난 정리 줄로 한 번 알릴 뿐, 같은 일이 되풀이되는 것을 스스로 끊지는 않는다. 허용 훅은 Claude Code의 자동 권한 판정을 `claude -p`에서 4번 모두 건너뛰는 것으로만 확인했다. 에이전트 도구 허용 목록이 목록 밖 도구를 실제로 막는지는 Claude Code 문서의 서술과 에이전트 자신의 보고 한 번에 기대며, 대화 기록으로 직접 확인하지 못했다. 모델이 43자 무작위 표를 정확히 옮겨 에이전트를 띄우는지는 12자리 표로만 잰 것이고 실제 길이로는 재지 못했다. 정리 중 센 「따름·어김」 수는 정리가 열려 있던 동안의 사용 판정 사건으로 세는 추정이다.

## 언어

`orbit-mem`이 사람에게 보이는 출력·오류·도움말은 영어가 기본이고 한국어로 바꿀 수 있다(`en`·`ko`). `orbit-mem config set language ko`로 바꾸고, `ORBIT_LANG=en|ko`가 있으면 설정보다 먼저 따른다. JSON 출력과 MCP 응답 구조, AI가 읽는 글(MCP 도구 설명, 세션 주입), 기억·제안 본문은 언어 설정과 무관하다. 문구는 `internal/i18n/locales/<언어>/*.json`에 키로 두고, 언어마다 같은 키와 같은 서식 자리를 갖는다(시험으로 확인).

Codex는 플러그인 훅을 사용자가 `/hooks`에서 신뢰해야 돌리고, 훅이 바뀌면 신뢰가 풀린다. 새 플러그인을 깐 뒤나 판을 올린 뒤에는 Codex에서 `/hooks`를 열어 다시 신뢰한다(이 판처럼 훅 정의가 바뀌면 반드시. Codex 훅 정의에 서브에이전트 시작 훅과 `additionalContextLimit`이 더해졌다).

## 데이터

- 위치: `ORBIT_HOME`, 없으면 Mac `~/Library/Application Support/orbit`, Windows `%AppData%\orbit`.
- `memory.db`(SQLite: 기억·제안(자동 변경 포함)·지표용 사건·효과 원장·활동 기록·감사 표시·사용자 발언 조각 해시·`meta`. 걷어낸 회고·실험실의 표 `retros`·`session_ends`·`retro_coverage`·`judgments`·`lab_experiments`·`lab_runs`는 형식을 바꾸지 않으려고 그대로 둔다), `config.json`, `backups/`(아래 「백업」), `logs/`(`backup.log`·`tidy.log`).
- 옛 `retro/`·`lab/` 폴더와 `work.db`는 0.17.0부터 쓰지도 읽지도 않는다. 지우지 않는다.
- `config.json`에서 이 판이 모르는 키(걷어낸 회고 설정 `retroHost`·`retroModel`·`retroHour`·`sessionRetro*`·`graphTidy*`·`legacy*`·`claudePath`·`codexPath`·`applyTargets`·`pluginSource`·`retiredNames`, 옛 작업 기록 설정 `work`·`workStaleAfter`·`workTestCommands` 등)는 읽을 때 무시하고, 다시 저장할 때 파일에 있던 그대로 남긴다.
- PC끼리 공유하지 않는다.

## 지운 기억

`stale`(낡음)은 회상에서 빼기만 하고 기억을 남긴다. `memory_forget`·`orbit-mem forget`은 기억을 DB에서 완전히 지운다. 사용자가 지우라고 할 때만 쓰고, 틀리거나 낡은 기억은 먼저 `memory_update`의 stale·supersede로 고친다.

- 지우는 것: 기억 행과 판 이력·출처·본 기록(세션과 날별 다시 나온 기록 포함)·연결(뗀 줄 포함)·검색 색인·판정·감사 표시, 일지에서 옮긴 활동 줄, 그 기억을 가리키는 교정·사용 사건. 한 번에 1~20개이고 한 트랜잭션이라 하나라도 없는 id가 있으면 아무것도 지우지 않는다.
- 쓰는 쪽: 사람은 말 없이 지운다. AI는 지우라고 한 사용자 말(`userQuote`, `--quote`)이 있어야 하고, 자동화(하루 정리·자동 변경)는 늘 거절된다. 명령줄은 `ORBIT_ACTOR`로 쓰는 쪽을 정하므로 `ORBIT_ACTOR`를 붙이지 않은 셸 호출은 사람으로 쓰이고 `--yes`만으로 지운다(한계). 말과 이유는 500자까지이고 비밀값이 들어 있으면 거절된다.
- 남기는 것: `forgotten` 표에 지운 id·옛 Knowledge id·시각·쓴 쪽·이유·사용자 말만 남긴다(제목·본문은 남기지 않는다). `import`·`migrate`·같은 키의 `memory_save` 재시도가 이 id를 보고 되살리지 않는다. 같은 내용을 새 요청 키로 저장하는 것은 막지 않는다. 그 밖에 id만 남는 줄이 셋 있다. 세션 표시(지운 기억을 받은 세션에 「무효(지움)」 줄을 한 번 내려고, 세션을 초기화하면 지워진다), 되돌린 자동 대체 쌍(어느 쪽을 지워도, 되돌린 판단이 이어지게), 같은 키의 저장 재시도를 「지웠다」로 거절하는 근거(30일 정리에 맡긴다)다. 세 줄에는 제목·본문이 없다. 세션 묶음은 기억 id 목록과 묶음 글이 남고, 그 세션이 재개할 때 지운 기억을 뺀 묶음으로 다시 만들어진다.
- 다른 기억: 지운 기억이 대체한 옛 판은 낡음 그대로 두고 대체 표시만 비운다. 효과 원장·제안은 줄을 남기고 그 기억의 글만 「지운 기억 <id>에 대한 …」으로 바꾼다. 그 기억의 스냅숏이 있던 원장 줄은 되돌릴 수 없다고 표시된다.
- 되돌리기: 되돌릴 수 없다. 잘못 지웠으면 지우기 전 사본으로 `orbit-mem backup restore`한다(아래 「백업」).

지우지 않는 것:

- 백업 사본(하루 사본 14개, 이름 붙은 `before-*` 사본). 지운 기억은 거기 남고, `backup restore`하면 돌아온다. 복구 미리 보기가 사본에 있는 지운 기억의 수를 알린다.
- 비밀값의 완전한 소거. SQLite의 빈 쪽·WAL·FTS 조각, 사용자가 내보낸 파일, 이미 모델 문맥에 들어간 글은 다루지 않는다.
- 지운 기억에서 나눠 만들었거나 다른 기억에 복사된 글, 다른 기억의 판 이력에 남은 지운 기억의 제목.
- 이미 연 세션에 들어간 글. 그 기억을 받은 세션에는 다음 요청에 id만 담은 「무효(지움)」 줄로 한 번 알리지만, 이미 들어간 글은 거두지 못한다.
- `forgotten`을 모르는 옛 판 실행 파일의 `import`·`migrate`(지운 기억이 돌아올 수 있다)와 `audit revert`(남은 스냅숏만 되돌린다).
- 호스트 계약(`orbit-mem tool`, `host call`)에는 `memory_forget`이 없다.

## 백업

`backups/`에 기억 DB 사본을 둔다. 사본은 SQLite `VACUUM INTO`로 만든다: 읽기 트랜잭션 하나의 일관된 모습을 임시 이름(`*.tmp`)에 쓰고 다 쓴 뒤에 이름을 바꾸므로, 쓰는 쪽(훅·MCP)을 막지 않고 덜 쓴 사본이 이름을 얻지 않는다.

| 사본 | 언제 | 정리 |
| --- | --- | --- |
| `memory-YYYYMMDD.sqlite`(하루 사본) | 세션 시작 훅이 마지막 하루 기억 사본이 24시간보다 오래됐을 때(사본이 없을 때 포함) 뒤에서, 사람이 `orbit-mem backup`을 실행할 때(규칙과 관계없이). 옛 `work-YYYYMMDD.sqlite`는 0.17.0부터 만들지 않는다 | 이름 꼴마다 `backupKeep`(기본 14)개를 넘는 가장 오래된 것부터 지운다. 정확히 이 이름 꼴인 파일만 지운다 |
| `before-schema-*`·`before-restore-*`·`before-import-*`·`before-migrate-*.sqlite` | 스키마 이전(새 판이 기억 DB의 표·열·`user_version`을 바꿀 때)·복구·들여오기·옮기기 바로 전, 하루 규칙과 관계없이 | 지우지 않는다 |

- 세션 시작 훅은 폴더를 한 번 읽어 24시간 규칙만 보고, 사본이 필요하면 `orbit-mem backup auto`를 따로(새 세션, 입출력 없이) 띄운 뒤 기다리지 않는다. `backup auto`는 `backups/.backup.lock`(OS 파일 잠금)을 잡은 뒤 규칙을 다시 보고, 다른 프로세스가 잠금을 쥐고 있으면 건너뛴다. 실패는 `logs/backup.log`에 남기고 훅은 언제나 종료 0이다. `orbit-mem config set autoBackup false`로 끈다(기본 켜짐).
- 스키마 이전 전 사본을 만들지 못하면 스키마를 바꾸지 않고 기억 DB 열기가 실패한다.
- 지운 기억(위 「지운 기억」)은 사본에서 지우지 않는다. 지우기 전에 만든 하루 사본과 이름 붙은 사본에 남고 `backup restore`하면 돌아온다. 이것이 잘못 지웠을 때의 복구 수단이라 사본에서는 지우지 않는다.
- `orbit-mem backup list`: 사본(이름·종류·시각·크기)을 최신순으로. `orbit-mem backup status`: 폴더, 자동 켜짐, 보관 개수, 마지막 하루 사본 시각·개수, 다음 자동 사본 시각. 둘 다 파이프면 JSON이다.
- `orbit-mem backup restore <사본 이름 또는 경로> [--yes]`: 먼저 무엇을 무엇으로 바꾸는지(기억 수와 함께) 출력한다. `--yes`가 없으면 터미널에서는 묻고, 터미널이 아니면 바꾸지 않고 종료 1이다. 사본의 무결성(`PRAGMA integrity_check`)과 기억 표를 확인한 뒤, 지금 DB를 `before-restore-*.sqlite`로 남기고, SQLite 온라인 백업 API로 사본을 한 트랜잭션에 들여온다. 파일을 갈아 끼우지 않으므로 열려 있는 MCP 서버도 바뀐 내용을 본다. 들여온 뒤 다시 검사해 실패하면 남긴 사본으로 되돌린다.

## 하루 정리

기획 · orbit-mem 4.3(H1~H4). 모델이 필요 없는 정리를 하루 한 번 돌린다. 예전에는 회고 마무리가 돌렸다.

- 세션 시작 훅은 기억 DB `meta`의 `tidy.day`가 오늘이 아니면 `orbit-mem tidy auto`를 따로(새 세션, 입출력 없이) 띄운 뒤 기다리지 않는다. `tidy auto`는 `meta`에 오늘을 먼저 쓴 프로세스만 정리한다(한 문장의 조건부 쓰기): 두 세션이 함께 열려도 하루 한 번만 돈다. 실패는 `logs/tidy.log`에 남기고 다음 날 다시 한다. 훅은 언제나 종료 0이다.
- 차례: 관찰 기간이 끝난 변경의 효과 판정(`JudgeLedger`) → 해롭다고 판정된 자동 변경 되돌리기(`RevertHarmfulAuto`) → 증거가 생긴 후보 확정 → 끝난 제안 닫기 → 기한 지난 휘발 기억 낡음 → `candidateExpiryDays`일 쓰지 않은 후보 낡음(`recall`이 `auto`일 때만) → 제품 지도에 맞는 `product:?` 기억 옮기기 → 30일 지난 세션 묶음 지우기. 바꾼 것은 모두 자동 변경으로 원장에 남고 감사 목록에서 되돌린다.
- `orbit-mem config set autoTidy false`로 끈다(기본 켜짐). 사람은 `orbit-mem tidy`로 지금 돌린다. `doctor`가 켜짐과 마지막 날을 보인다.

## 개발

```bash
make test-light                            # 가벼운 층 전체: 형식·vet·go test -short
make test-affected PKG=./internal/memory   # 바뀐 패키지와 그것을 쓰는 패키지(SHORT=1이면 가벼운 시험만)
make release-check                         # 릴리스 전: 무거운 층 전체·스크립트 시험·판 일치
go build -o dist/orbit-mem ./cmd/orbit-mem
GOOS=windows GOARCH=amd64 go build -o dist/orbit-mem.exe ./cmd/orbit-mem
```

시험 층과 도는 때는 `AGENTS.md`의 「시험」에 있다. DB·하위 프로세스·localhost 서버를 쓰는 시험은 `testtier.Heavy`로 표지를 붙여 `-short`에서 건너뛴다. 성능 시험(`Benchmark*`)은 어느 `make` 목표에도 없다.

| 패키지 | 내용 |
| --- | --- |
| `cmd/orbit-mem` | 명령 |
| `internal/memory` | 기억 저장소(SQLite), 찾기·연결·태그·제안·지표 사건·원장·활동 기록·내보내기·들여오기·사본(하루 사본·스키마 이전 전 사본)·복구 |
| `internal/activity` | 활동 기록 찾기 |
| `internal/mcpserver` | MCP 서버(기억·활동 기록·정리 에이전트용 학습 도구)와 얇은 CLI가 부르는 `Tools` |
| `internal/inject` | 세션 시작 묶음·요청 회상·서브에이전트 시작 묶음 |
| `internal/host` | 호스트 계약 v1(orbit-mem 쪽 포트): 호스트 이름과 입력 모양을 모르는 입구 |
| `internal/hook`, `internal/hook/claudecode`, `internal/hook/codex` | 훅 실행기와 호스트별 어댑터(훅 입력을 계약 요청으로, 결과를 호스트 출력으로) |
| `internal/bench` | 회상 평가 묶음(`internal/bench/README.md`) |
| `internal/place` | 폴더의 제품·저장소 범위(제품 지도) |
| `internal/transcript` | 호스트 데이터 폴더와 호스트 자체 기억 파일 찾기(겹치는 기억 판정), Claude Code 대화 기록 읽기(사람 말 기록·`Digest`·세션 이음) |
| `internal/memplugin` | 플러그인 원본(`source/`, go:embed)과 Claude·Codex 꼴·마켓 빌드 |
| `internal/install` | 실행 파일 복사, 호스트 플러그인 등록·해제·상태(`hosts.go`) |
| `internal/config`, `internal/i18n`, `internal/sqlitedb`, `internal/project` | 설정, 문구, SQLite 열기, 프로젝트 범위 |
| `internal/backup` | 백업 폴더의 사본 이름·목록·보관 정리·24시간 규칙·잠금 |

## 플러그인 고치기·다시 만들기

플러그인의 정본은 `internal/memplugin/source/`다: `plugin.json`(이름·설명·스킬 목록·`agents` 목록·MCP 서버·훅; 버전은 `internal/version`), `skills/memory`·`skills/proposals`, `agents/cleanup.md`. Go가 두 꼴을 만든다(Node 불필요).

| 꼴 | 파일 |
| --- | --- |
| Claude Code | `agents/cleanup.md`, `.claude-plugin/plugin.json`, `.mcp.json`(서버 `orbit-mem`: `orbit-mem mcp`), `hooks/hooks.json`(Claude가 스스로 읽으므로 `plugin.json`에 다시 적지 않는다), `skills/` |
| Codex | `.codex-plugin/plugin.json`(`skills`·`hooks`·`mcpServers`·`interface`), `codex/mcp.json`(`env_vars: ["ORBIT_HOME"]`), `hooks/codex.json`(글을 받는 훅 넷에 `additionalContextLimit`: 세션 시작 12,000·요청 5,000·도구 5,000·서브에이전트 시작 6,000토큰), `skills/` |
| 마켓 | Claude `.claude-plugin/marketplace.json`(source `./plugin`), Codex `.agents/plugins/marketplace.json`(source local `./plugin`) |

검사: 이름·버전 꼴, 에이전트 정의는 `name`·`description`·`tools` 세 줄이고 도구는 허용 목록 다섯 개뿐이다(Codex 꼴에는 에이전트가 없다), 스킬 머리말의 `name:`, 아는 훅 사건, Codex가 SessionEnd 훅을 3초로 자르므로 3초 넘는 SessionEnd는 빌드가 멈춘다. 원본의 `codexContextLimit`(훅마다, 양의 정수, 글을 받는 사건에만)은 Codex 꼴의 `additionalContextLimit`으로만 나가고 Claude Code 꼴에는 나가지 않는다. 값은 각 훅의 글자 상한의 2배 토큰이다(한글은 글자당 토큰이 1을 넘을 수 있어, 상한을 지킨 글이 Codex의 기본 약 2,500토큰 임계값에서 디스크로 넘어가 미리보기로 잘리지 않게 하는 보호다). 원본을 고치거나 버전을 올리면 저장소의 GitHub 마켓을 다시 만든다.

```bash
go run ./cmd/orbit-mem plugin build --repo .
```

커밋한 `.claude-plugin/marketplace.json`·`plugin/`이 원본과 어긋나면 `go test ./internal/memplugin`(`TestRepo_커밋한_생성물이_원본과_같다`)이 실패한다. Codex 꼴은 저장소에 두지 않는다: Codex는 언제나 `install`이 이 컴퓨터에 만든 로컬 폴더를 마켓으로 쓰므로 실행 파일과 같은 판이 붙는다.

## doctor --json

기계가 읽는 꼴이다. 키는 함부로 바꾸지 않는다(0.17.0에서 회고 키 `sessionQueue`·`lastRetros`를 빼고 `tidy`를 더했다. 0.18.0에서 `claude.id`·`claude.duplicates`를 더했다).

| 키 | 뜻 |
| --- | --- |
| `version`, `binary` | 이 `orbit-mem`의 판과 경로 |
| `pathBinary` | 훅·MCP가 부를 PATH의 `orbit-mem`(없으면 빈 문자열) |
| `home`, `db`, `config` | 데이터 경로, `memory.db`가 있는지, 설정 |
| `memories`, `pendingProposals`, `activity` | 상태별 기억 수, 남은 옛 대기 제안(0.13.0부터 새로 생기지 않는다), 활동 기록 세션 수(`sessions`) |
| `tidy` | 하루 정리: `auto`(설정 `autoTidy`), `lastDay`(마지막으로 정리한 날) |
| `lastBackup` | 마지막 기억 하루 사본 경로 |
| `backups` | `dir`, `auto`, `keep`, `count`(기억 하루 사본 수), `last`·`lastPath`·`lastAt`, `due`, `nextAfter`, `workCopies`, `snapshots` |
| `update` | `current`, `latest`(하루 한 번 세션 시작 훅이 남긴 캐시 `update-check.json`의 최신 판, 없으면 빈 문자열), `checkedAt`, `available`(새 판이 있는가), `enabled`(설정 `updateCheck`). doctor는 네트워크를 하지 않고 캐시만 읽는다 |
| `claude` | `path`, `id`(설정 `claudeMarketplace`가 가리키는 플러그인 `orbit-mem@<마켓>`, 그 마켓이 등록돼 있지 않으면 `orbit-mem`), `plugin`(`installed`·`missing`·`unknown`·`no-host`), `version`, `enabled`, `marketplace`(`github:<owner/repo>`·`git:<주소>`·`directory:<경로>`), `duplicates`(다른 마켓에서도 깔린 orbit-mem 플러그인 id, 0.18.0에 더함) |
| `codex` | `path`, `config`(읽은 `config.toml`), `marketplace`, `plugin`(`installed`·`missing`), `enabled`, `hooksTrusted` |
| `problems` | `[{id, message, fix}]`. `id`: `not-on-path`, `db-missing`, `claude-plugin-missing`(`fix`는 `orbit-mem install`: 깔면서 다른 마켓의 orbit-mem을 뺀다), `claude-plugin-disabled`(`claude plugin enable orbit-mem@<마켓>`), `claude-plugin-version`, `claude-plugin-duplicate`(orbit-mem 플러그인이 두 마켓 이상에서 깔려 훅·MCP가 두 벌로 돈다: `fix`는 다른 마켓의 것을 빼는 `claude plugin uninstall <id> --scope <범위>`, 그중 orbit-mem 자기 마켓의 것이 있으면 `&& claude plugin marketplace remove orbit-mem`까지. 설정의 마켓에 깔려 있지 않으면 `orbit-mem install`), `claude-marketplace-invalid`(설정 `claudeMarketplace`를 마켓 출처로 쓸 수 없음), `codex-plugin-missing`, `codex-plugin-disabled`, `codex-hooks-untrusted`, `claude-auto-memory`(Claude Code 자체 기억이 켜짐: `autoMemoryEnabled`가 false가 아니고 `CLAUDE_CODE_DISABLE_AUTO_MEMORY`도 없음), `codex-memories`(Codex `features.memories`·`memories.generate_memories`·`memories.use_memories` 중 하나가 true), `claude-memory-plugin`·`claude-memory-mcp`·`codex-memory-plugin`·`codex-memory-mcp`(알려진 기억 플러그인·MCP 서버가 켜짐), `host-settings-unreadable`(겹침 판정에서 읽지 못한 설정 파일), `old-proposals`(0.13.0에서 없앤 승인 대기열에 남은 옛 제안: `orbit-mem backup && orbit-mem proposals drain`), `binary-older-than-db`(`orbit-mem update`)·`migration-needed`(`orbit-mem migrate`), `index-stale`(옛 orbit-mem이 쓴 기억이 검색 색인에 아직 없음, 메시지에 건수: 검색은 맞고 `orbit-mem migrate`가 채운다. 판이 맞는 DB에서만 낸다), `index-broken`(표시 없이 깨진 검색 색인, 메시지에 깨진 곳 수: 검색이 전체를 훑어 느려지거나 놓칠 수 있다. `fix`는 `orbit-mem migrate --reindex`. 판이 맞는 DB에서만 낸다). 겹치는 기억의 `fix`는 `orbit-mem host-memory off --only <id>`(Claude MCP는 `claude mcp remove …`, 관리·프로젝트 설정이 켠 것은 그 파일)이고, 사용자가 유지하기로 했으면(`hostMemory` `keep`) 문제로 세지 않는다 |

## 릴리스

`scripts/release.sh`가 `dist/<버전>/`에 darwin·linux arm64·amd64, windows amd64(빌드만) 자산(`orbit-mem-<버전>-<os>-<arch>`)과 `SHA256SUMS`를 만든다. `--publish`는 깨끗한 `origin/main` 끝에서 태그 `v<버전>`으로 GitHub Release를 올린다(노트는 `RELEASE_NOTES` 파일). 서명이 없으므로 내려받은 바이너리는 `xattr -d com.apple.quarantine orbit-mem`으로 격리 속성을 풀고 `orbit-mem install`을 실행한다.

발행 전에 `make release-check`를 돈다(형식·vet·`go test -count=1 ./...`·`scripts/affected_test.sh`·`scripts/install_test.sh`·판 일치). 릴리스 전에 `internal/version`의 `Version`, `plugin/.claude-plugin/plugin.json`, `.claude-plugin/marketplace.json`의 판이 모두 같아야 한다(`scripts/release.sh`와 `go test`가 어긋남을 잡는다). Claude Code는 플러그인의 `version`을 업데이트 판단의 기준으로 쓰므로 판을 올리지 않으면 플러그인이 갱신되지 않는다. `curl`로 받은 파일에는 macOS 격리 속성이 붙지 않지만 브라우저로 받은 파일에는 붙으니 그때는 `xattr -d com.apple.quarantine orbit-mem`을 쓴다.

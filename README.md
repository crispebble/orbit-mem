# orbit-mem

저장소 `crispebble/orbit-mem`이다. 이 컴퓨터의 AI 호스트(Claude Code·Codex, 그리고 훅·MCP 없이 `orbit-mem inject`·`orbit-mem tool`로 붙는 호스트)가 함께 쓰는 공유 기억 시스템 `orbit-mem`(Go 실행 파일 하나)을 담는다. 기억과 그 출처, 호스트 세션의 활동 기록, 그리고 이것들을 호스트에 붙이는 MCP 서버와 훅이다. 이 컴퓨터에서 쓰는 데는 서버도 상주 프로세스도 필요 없다. 여러 기기에서 같은 기억을 쓰고 싶으면 서버 제품 `orbit-mem-server`를 직접 띄워 연결한다(아래 「여러 기기에서 쓰기」).

`orbit-mem` 실행 파일은 모델을 실행하지 않는다. 글을 쓰는 모델, 헤드리스 호스트(화면 없이 띄우는 AI 도구), 바깥의 모델 서버를 부르지 않는다(프로그램을 띄우는 코드는 `TestNoHostCalls`가 허용 목록으로 묶는다). 예외는 원하는 사람만 설치하는 「검색 모델 확장팩」이다. 설치한 컴퓨터에서는 기억이 저장되거나 바뀐 뒤에, 따로 도는 실행기 `orbit-mem-encoder`가 작은 검색 모델을 이 컴퓨터 안에서 돌린다. 검색할 때는 모델을 돌리지 않고, 모델에서 뽑아 둔 단어별 점수표(단어표)로 계산한다(아래 「검색 모델 확장팩」). 다른 제품의 이름도 판정에 쓰지 않는다. 판단이 필요한 저장은 일하는 중인 호스트 AI가 `memory_save`로 한다. 모델 없이 되는 정리(기한 지난 휘발 기억 치우기 등)는 세션 시작 훅이 하루 한 번 뒤에서 돌린다(아래 「하루 정리」). 세션의 대화를 읽어야 하는 정리(교정, 중복 합침, 낡은 기억)는 호스트 세션이 정리 에이전트를 띄워 맡긴다(아래 「배우는 정리」): orbit-mem은 그 에이전트에게 줄 재료와 결과 검증·적용만 하고 글을 쓰는 모델은 부르지 않는다. 모델 회고(하루·주간·세션 끝 회고, 회고 저장 API `retro-store`)는 0.17.0에서 걷어냈다. 버전은 0.x를 쓴다.

기억은 사용자 확인 없이 바로 남고 바로 고쳐진다. 같은 주제의 새 기억이 옛 기억을 대체한다. 모든 변경은 판과 원장 한 줄에 남아 `memory_revert`·`orbit-mem revert`로 되돌린다(아래 「쓰기 규칙과 되돌리기」). 기억의 상태는 현재(`current`)·대체됨(`superseded`)·치움(`removed`) 셋이다.

`orbit-mem`은 자기 Claude Code·Codex 플러그인 `orbit-mem`(기억 MCP 서버, 훅[Claude Code는 여섯, Codex는 다섯: 아래 `hook` 행], 스킬 `memory`, Claude Code에는 정리 에이전트 `cleanup`도)을 Go로 직접 빌드하고 호스트에 등록한다. 다른 플러그인 없이 혼자 설치된다. 이 저장소 자체가 Claude Code 플러그인 마켓이다(아래 「설치」).

## AI 에이전트가 설치할 때

사용자가 AI 에이전트(Claude Code·Codex 등)에게 「orbit-mem 깔아 줘」라고 하면 에이전트는 이 순서를 따른다. **무엇을 끌지는 사용자가 정한다.** 에이전트는 묻기만 하고, 동의한 것만 명령으로 적용한다. 설정 파일을 손으로 고치지 않는다.

1. 실행 파일을 받는다(아래 「릴리스」).
2. `./orbit-mem install --json`을 실행한다. stdout은 성공이든 실패든 JSON 하나다(진행 줄은 stderr): `{ok, error?, dryRun, binary, home, steps, askUser, warnings}`. 종료 코드는 0(설치함·`--dry-run`이면 보이기만 함, `askUser`가 있어도 0), 1(설치 실패, `error`에 이유), 2(인자가 틀림)다. `warnings`는 겹침 판정에서 읽지 못한 파일과 그 이유이고, 판정은 나머지 파일로 이어 간다.
3. `orbit-mem doctor`로 확인한다.

`askUser`는 늘 빈 목록이다. 설치 계약을 깨지 않으려고 칸만 남겼다. orbit-mem은 다른 기억을 끄라고 묻지 않는다(아래 「다른 기억과 함께 쓰기」).

### 다른 기억과 함께 쓰기

Claude Code auto memory, Codex memories, 기억 플러그인·MCP 서버는 켜 둔 채 함께 쓴다. 다른 호스트·저장소에서도 알아야 할 것(사람의 방식, 결정, 제품 사실, 문서 위치)은 orbit-mem에 남기고, 이 저장소에서만 쓰는 작업 메모는 호스트 자체 메모에 남긴다(서버 안내와 스킬이 이렇게 알려 준다). `memory_find`는 최근 30일에 바뀐 Claude auto memory 파일(`CLAUDE_CONFIG_DIR`, 없으면 `~/.claude`의 `projects/*/memory/*.md`)도 함께 보인다(아래 「MCP 도구」의 읽기 다리).

`orbit-mem host-memory status`·`doctor`는 같은 판정으로 켜진 것을 보인다. 끄고 싶으면 사용자가 `host-memory off`를 직접 부른다.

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

다른 도구 전용이던 부분(플러그인, 결정 카드 계약, 기억 그래프 읽기 서버 `mcp --reader`, 실험실 저장 API, 옛 작업 기록 `work.db` 지표·읽기·복사, 전용 훅 인자)은 0.17.0에서 걷어냈다. 기억 DB의 표는 바꾸지 않았다.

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

업데이트는 한 줄이다. 최신 릴리스를 받아 검증하고 실행 파일을 바꾼 뒤 Claude Code·Codex 플러그인을 같은 버전으로 맞춘다. 기억 DB·활동 기록의 내용은 건드리지 않는다(DB 스키마가 오르는 때는 아래). 설정도 건드리지 않는다. 세션 시작 훅은 하루에 한 번 이하로 새 버전을 확인해 있으면 한 줄로 알린다(끄려면 `orbit-mem config set updateCheck false`).

```bash
orbit-mem update            # --check: 새 판이 있는지만, --dry-run: 하려는 일만, --json
```

0.20.0은 기억 DB 스키마를 5에서 6으로 올린다. 새 버전으로 DB를 처음 쓰기로 여는 명령이 모두(`install`·`migrate`·MCP 서버를 비롯해) 올리고, 올리기 전에 `backups/before-schema-*.sqlite` 사본을 남긴다(사본을 못 만들면 올리지 않는다). 훅 같은 읽기 열기는 올리지 않고 빈 결과를 내므로, 실행 파일을 바꾼 뒤에는 `orbit-mem install`을 돌린다. 한 번 올린 DB는 옛 실행 파일이 열지 못하니 옛 버전으로 돌아가려면 그 사본을 쓰고, 사본으로 돌아가면 올린 뒤에 남긴 기억은 사라진다. 올릴 때 재검토일이 없던 기억은 마지막으로 만들거나 고치거나 다시 나온 때 + 90일로 채워, 그보다 오래된 기억은 올리자마자 「재검토 후보」가 된다.

기억 DB 스키마 7(대화 기록 읽은 위치, 배우는 정리 표)을 담은 버전부터는 같은 규칙으로 7로 올린다. 새 버전으로 DB를 처음 쓰기로 여는 명령이 올리고, 올리기 전에 `backups/before-schema-*.sqlite` 사본을 남긴다(사본을 못 만들면 올리지 않는다). 올린 DB는 옛 실행 파일이 열지 못하니, 옛 버전으로 돌아가려면 그 사본을 쓰고, 사본으로 돌아가면 올린 뒤에 남긴 기억은 사라진다.

기억 DB 스키마 8(상태 셋)부터도 같은 규칙으로 올리고(훅은 읽기만 하므로 올리지 않는다. 설치·업데이트 명령이나 MCP 서버가 올리기 전에는 훅이 기억을 넣지 않는다) `backups/before-schema-*.sqlite` 사본을 남긴다. 옛 상태는 확정·후보가 현재가 되고(후보에는 「AI 추론」 태그가 붙는다), 후계가 있는 낡음은 대체됨, 그 밖의 낡음과 숨김은 치움이 된다. 같은 범위·종류 무리·주제에 현재값이 둘 이상이거나 열린 어긋남 쌍이 있으면 가장 최근에 바뀐 쪽만 현재로 남는다. 이 조정은 건마다 원장 한 줄이라 `orbit-mem revert`로 되돌리고, 이전 뒤 첫 사람 세션 시작의 「바뀐 것」에 보인다. 열려 있던 세션은 다시 시작한다.

기억 DB 스키마 9(변경 순번)도 같은 규칙으로 올리고 `backups/before-schema-v8-*.sqlite` 사본을 남긴다. 기억과 원장 줄이 바뀔 때마다 순번을 적는 표가 생기고, 있던 기억의 내용과 상태는 바뀌지 않는다. `product:?`(이 폴더에서만) 기억은 폴더마다 주제 자리를 따로 갖는다. 전에는 다른 폴더에서 같은 주제로 저장하면 앞의 기억이 대체됐다. 그렇게 이미 대체된 기억은 그대로 두니, 필요하면 `orbit-mem revert`나 옛 판 복원으로 되돌린다.

스키마 8과 9 DB는 옛 실행 파일이 열지 못하고, 이 판의 `backup restore`로도 되돌아가지 않는다(되살린 사본을 곧바로 다시 지금 스키마로 올린다). 스키마 9에서 0.26으로 돌아가는 법도 아래와 같고, 사본은 `before-schema-v8-*.sqlite`를 쓴다. 옛 판으로 돌아가려면 호스트 세션을 모두 닫고, `memory.db`·`memory.db-wal`·`memory.db-shm`을 다른 곳으로 옮기고, `before-schema-v7-*.sqlite`를 `memory.db`라는 이름으로 복사한 뒤 옛 판을 설치한다. 0.22.0이면 `sh install.sh --version 0.22.0 --local-plugin`이다. GitHub 마켓의 플러그인은 새 판이라 실행 파일에 든 플러그인을 쓴다. 사본 뒤에 남긴 기억은 옮겨 둔 파일에만 있다. 위 복사 뒤에는 새 판 `orbit-mem`을 부르지 않는다. 부르면 다시 올린다.

수동 설치: 릴리스에서 실행 파일을 받아(아래 「릴리스」) 한 번 실행한다.

```bash
./orbit-mem install            # ~/.local/bin/orbit-mem, 설정·기억 DB, 호스트 플러그인 등록(예약은 하지 않음)
orbit-mem doctor               # 상태와 문제마다 고칠 명령 한 줄
```

`install`이 호스트에 하는 일(호스트가 PATH에 있을 때만):

1. Codex가 있거나 `--local-plugin`이면 내장 원본을 `$ORBIT_HOME/plugins/orbit-mem`(로컬 마켓 폴더: Claude·Codex 꼴과 두 마켓 파일)에 빌드한다.
2. Claude Code: 플러그인을 받는 마켓은 설정 `claudeMarketplace`다(기본 orbit-mem 자기 마켓 `crispebble/orbit-mem`, 아래 「다른 마켓에서 받기」). `claude plugin marketplace list --json`에서 그 출처로 등록된 마켓을 찾아(같은 저장소·폴더의 다른 표기도 같은 출처다) 있으면 `claude plugin marketplace update <마켓>`만 하고, 없으면 `claude plugin marketplace add <출처>`(`--local-plugin`이면 로컬 폴더)다. orbit-mem 자기 마켓(이름 `orbit-mem`)은 같은 이름의 마켓이 다른 출처로 있으면 `remove` 뒤 `add`하고, 다른 마켓은 `remove`하지 않는다. 이어서 `claude plugin list --json`에 `orbit-mem@<마켓>`이 없으면 `claude plugin install orbit-mem@<마켓> --scope user`, 있으면 `claude plugin update orbit-mem@<마켓>`. 다른 마켓에서 깐 orbit-mem은 뺀다(한 벌만 둔다).
3. Codex: 언제나 로컬 폴더 마켓이다. `codex plugin marketplace add $ORBIT_HOME/plugins/orbit-mem` → `codex plugin add orbit-mem@orbit-mem`(다시 해도 된다). Codex는 신뢰한 훅만 돌리므로 Codex에서 `/hooks`를 열어 `orbit-mem` 훅을 신뢰한다(훅이 바뀌면 다시).

`install`은 아무것도 예약하지 않는다. `--no-hosts`는 호스트를 건드리지 않고, `--dry-run`은 무엇을 할지만 보인다(Claude Code 단계는 목록만 읽어 실제로 부를 명령을 보인다). `orbit-mem uninstall`은 Claude Code에서 user 범위의 orbit-mem 플러그인(어느 마켓이든)과 orbit-mem 자기 마켓 `orbit-mem`(거기서 깐 다른 플러그인이 없을 때)을, Codex에서 `orbit-mem@orbit-mem`·마켓 `orbit-mem`을 뺀다(있는 것만). 카탈로그 마켓은 지우지 않는다. 기억 DB·활동 기록·백업·로컬 플러그인 폴더는 남긴다.

Claude Code의 `/plugin`에서 GitHub 마켓 `crispebble/orbit-mem`을 더해 플러그인만 깔 수도 있다. 이때 실행 파일이 PATH와 `~/.local/bin` 어디에도 없으면 세션 시작 훅이 설치 안내(「orbit-mem 실행 파일이 PATH와 ~/.local/bin 어디에도 없습니다. … `orbit-mem install`을 실행하세요.」)를 문맥으로 내고, 요청·세션 끝 훅은 조용히 넘어간다. 실행 파일과 플러그인의 판이 다르면 세션 시작 문맥 끝에 `orbit-mem install`로 맞추라는 한 줄이 붙는다(훅이 `--plugin-version`을 넘긴다).

훅과 MCP 서버는 절대경로를 박지 않고 PATH의 `orbit-mem`을 먼저 찾고, 없으면 기본 설치 폴더(`$HOME/.local/bin`)에서 찾는다. 훅 명령은 sh 꼴이다(`p=$(command -v orbit-mem 2>/dev/null) || p="$HOME/.local/bin/orbit-mem"; if [ -x "$p" ]; then "$p" hook … --host … --plugin-version …; else …; fi`). MCP 서버는 `/bin/sh -c`로 같은 탐색을 하고 `exec`로 `orbit-mem mcp`를 띄우며, 못 찾으면 종료 코드 127과 안내를 낸다. 맥·리눅스에서 시험했고 Windows는 확인하지 않았다. 호스트를 Dock·Finder·launchd로 띄우면 셸의 PATH 없이(`/usr/bin:/bin` 정도) 뜰 수 있는데, 기본 설치 폴더 폴백 덕에 `orbit-mem install`이 둔 실행 파일은 그래도 찾는다. `orbit-mem doctor`의 `launcherBinary`(훅·MCP가 찾을 실행 파일)로 확인한다.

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

## 검색 모델 확장팩

원하는 사람만 설치하는 묶음이다. 확장팩이 없으면 검색은 낱말로 기억을 찾는다. 확장팩을 설치하면 말을 바꿔 물어 낱말이 겹치지 않아도 뜻이 가까운 기억을 찾을 수 있다. 요청 회상(요청에 맞춰 기억을 자동으로 보이는 일)과 `memory_find`·`orbit-mem search`가 이 점수를 함께 쓴다.

기억 약 1,600건 규모에서, 만드는 데 쓰지 않은 질문으로 쟀다.

| 재는 것 | 확장팩 없이 | 함께 |
| --- | --- | --- |
| `memory_find`: 기억에 적힌 말을 피해 쓴 질문 80개에서, 찾는 기억이 상위 8개에 든 수 | 22 (28%) | 51 (64%) |
| 요청 회상: 요청 400건 가운데 필요한 기억이 있는 234건에서, 그 기억이 한 줄이라도 보인 수 | 85 (36%) | 132 (56%) |
| 요청 회상: 요청마다 보인 무관한 줄 | 1.02 | 1.00 |
| `memory_find`: 영어 메모 120건에 질문 60개, 찾는 기억이 상위 3개에 든 수 | 19 (32%) | 25 (42%) |

- 모든 요청이 좋아지지는 않는다. 위의 234건에서 61건은 새로 보였고 14건은 보이지 않게 됐다.
- 영어에서는 요청 회상이 거의 그대로다(질문 60개에서 16 → 17).
- 검색은 조금 느려진다. 중앙값으로 `memory_find`가 25~35ms, 요청 훅이 10ms쯤 늘었다. 저장 시간은 같다.

### 누구에게 맞는가

- 기억에 적힌 말과 묻는 말이 자주 달라지는 사람에게 맞는다. 모델은 한국어와 영어용이다.
- 설치하지 않아도 모든 기능이 지금처럼 동작한다.
- 지원 환경과 아래 크기·메모리를 감당할 수 있어야 한다.

### 어떻게 동작하는가

- 확장팩은 기억마다 벡터를 만든다. 벡터는 그 글에 어떤 단어의 뜻이 얼마나 담겼는지를 적은 숫자 목록이다.
- 벡터는 실행기 `orbit-mem-encoder`가 모델을 돌려 만든다. 실행기는 낮은 우선순위로 돌고, 할 일이 끝나면 꺼진다.
- 기억이 저장되거나 바뀌면 뒤에서 `orbit-mem pack work`가 떠서 벡터를 만든다. 저장은 이것을 기다리지 않는다. 빠진 것은 세션 시작 때 다시 채운다. 벡터가 없는 기억의 벡터를 만드는 이 일을 아래에서 채우기라 부른다. 벡터 파일이 있으면 확장팩이 꺼져 있어도 세션 시작 때 영구 삭제한 기억의 벡터를 치운다.
- 검색할 때는 모델을 돌리지 않는다. 묻는 글을 단어표로 나눠 저장해 둔 벡터와 계산한다.
- 벡터가 없는 기억(아직 만들지 않았거나, 글이 바뀌었거나, 만들지 못한 것)은 확장팩이 없을 때와 같은 점수와 문턱을 쓴다.
- 벡터는 현재 기억에만 만든다. 대체됨·치움까지 찾는 검색, 세션 시작 묶음, 위임 회상, 도구 직전 회상, 저장 때의 비슷한 기억 찾기는 이 점수를 쓰지 않는다. 읽기 다리의 호스트 기억 파일도 키워드로만 찾는다.
- `recall`이 `auto`가 아니면 요청 회상이 없으므로 요청 글을 계산하지 않는다.
- 합친 점수와 문턱은 아래 「회상 문턱」에 있다.

모델은 [`nlpai-lab/KURE-Sparse-nano-inference-free`](https://huggingface.co/nlpai-lab/KURE-Sparse-nano-inference-free)(Apache-2.0)를 변환하고 줄인 것이다. 실행 엔진은 ONNX Runtime 1.32.0(MIT)이다. 고지는 묶음의 `NOTICE`와 `LICENSES/`에 있다.

### 설치

```bash
orbit-mem pack install          # 하는 일과 크기를 보이고 한 번 묻는다
orbit-mem pack install --yes    # 묻지 않는다. 터미널이 아니면 이것이 있어야 설치한다
```

설치는 이 차례로 한다.

1. 플랫폼, 메모리, 빈 디스크 공간을 본다. 할 수 없으면 까닭을 말하고 아무것도 바꾸지 않는다.
2. GitHub Releases에서 묶음을 내려받는다. 크기와 SHA-256이 실행 파일에 든 목록과 같아야 푼다.
3. 파일을 확인하고, 실행기가 예시 글의 점수를 맞게 계산하는지 본다.
4. 지금 있는 기억의 벡터를 만들고 진행을 보인다.
5. 지난 검색을 확장팩 없이, 또 함께 다시 돌려 견준다. 대상은 `memory_find` 뒤 10분 안에 같은 세션에서 `memory_get`으로 읽은 기억이 지금도 현재값인 검색이다(최근 300건까지). 기록에 세션이 없으면 같은 폴더에서 읽은 것으로 잇는다. 같은 말을 되풀이한 검색은 한 건으로 세고, 마지막 검색 뒤에 읽은 것만 본다. 태그·종류·상태로 거른 검색은 뺀다. 30건보다 적으면 견주지 않는다.
6. 확장팩을 켠다. 읽었던 기억이 상위 8개에 나오는 검색의 비율이 10%포인트 넘게 떨어지면 켜지 않는다. 그래도 쓰려면 `orbit-mem pack on --force`를 쓴다. 이미 켜 둔 버전이 있으면 그 버전을 계속 쓴다. 새 버전을 켜면 옛 버전의 확장팩 폴더와 벡터를 지운다.

켜기 전에 멈추거나 실패하면 설정은 그대로다. 벡터를 만들기 전에 멈추면 받은 파일을 지우므로 다시 실행할 때 처음부터 받는다. 벡터를 만들기 시작한 뒤에 멈추면 받아 둔 확장팩과 만든 벡터부터 잇는다. `orbit-mem update`와 `install`은 확장팩을 설치한 컴퓨터에 새 확장팩이 있으면 한 줄로 알리기만 한다. 확장팩은 `pack install`로 올린다.

### 크기, 시간, 메모리

| 항목 | 값 |
| --- | --- |
| 내려받기 | 175~181MB(플랫폼마다 다르다) |
| 푼 크기 | 216~243MB(플랫폼마다 다르다) |
| 설치하는 동안 빈 공간 | 1GB 이상 |
| 실행기 메모리 | 최대 700MB쯤(벡터를 만드는 동안만) |
| 처음 채우기 | 기억 약 1,600건에 Apple M5 Pro에서 5~6분 |

느린 컴퓨터에서는 더 오래 걸린다. M1과 메모리 8GB 컴퓨터에서의 시간과 메모리는 확인하지 못했다.

### 지원 환경

- macOS(애플 실리콘), Linux(arm64, x64), Windows(x64). Intel 맥용은 없다.
- 메모리 8GB 이상이어야 설치한다.
- Windows는 빌드만 확인했고 돌려 보지 않았다.
- Alpine처럼 musl을 쓰는 Linux는 확인하지 못했다.

### 상태 보기, 끄기, 켜기, 지우기

```bash
orbit-mem pack status    # --json: 기계가 읽는 꼴
orbit-mem pack check     # 지난 검색을 다시 견준다(아무것도 바꾸지 않는다)
orbit-mem pack off       # 끈다. 파일과 벡터는 남는다
orbit-mem pack on        # 다시 켠다
orbit-mem pack remove    # 확장팩과 벡터를 지운다. --yes: 묻지 않는다
```

- `status`는 상태(없음·사용 중·꺼짐·문제 있음), 버전, 모델, 벡터가 있는 기억 수, 건너뛴 기억 수, 마지막 오류, 디스크 크기를 보인다.
- `off`와 `on`은 이미 열려 있는 세션의 MCP 서버에도 다음 검색부터 적용된다. 돌고 있는 채우기는 `off` 뒤 다음 기억에서 멈춘다. 꺼진 확장팩을 다른 터미널에서 설치하거나 켜는 중이면 `off`는 그렇다고 말하고 종료 코드 1로 끝난다. 멈추려면 그 터미널에서 `Ctrl+C`를 누른다.
- `on`은 실행기를 점검하고, 밀린 기억과 전에 실패한 기억의 벡터를 만든 뒤, 지난 검색을 다시 견준다. 뚜렷이 나빠지면 `--force`가 있어야 켠다. 다른 설치나 켜기가 돌고 있으면 기다리지 않고 끝난다.
- `remove`는 설정과 모든 버전의 확장팩 폴더, 벡터를 지운다. 기억은 남는다. `packs/`에 따로 만든 폴더와 파일은 두고, 두었다고 알린다. 다만 확장팩 버전 폴더(`packs/<이름>/<버전>/`)는 안에 넣은 파일까지 통째로 지운다. `packs/`가 다른 곳을 가리키는 링크이면 그 너머는 건드리지 않는다. 잠금 파일(`search-vectors.lock`, `search-pack-install.lock`)은 남는다.
- 처음 설치하면서 벡터를 만드는 동안 다른 터미널에서 `orbit-mem pack remove`를 실행하면, 설치가 끝나기를 기다린 뒤 지운다. 설치를 먼저 멈추려면 설치한 터미널에서 `Ctrl+C`를 누른다.
- `orbit-mem uninstall`은 확장팩을 지우지 않고 남은 크기를 알린다. 실행 파일을 지우기 전에 `pack remove`를 실행한다.

### 인터넷이 막힌 곳에서 설치

인터넷이 되는 곳에서 [확장팩 릴리스](https://github.com/crispebble/orbit-mem/releases/tag/pack-kure-sparse-nano-1)의 플랫폼에 맞는 파일(`orbit-mem-pack-kure-sparse-nano-1-<os>-<arch>.tar.gz`)을 받아 옮긴다. `<os>-<arch>`는 애플 실리콘 맥이 `darwin-arm64`, Linux가 `linux-arm64`나 `linux-amd64`(x64), Windows가 `windows-amd64`(x64)다.

```bash
orbit-mem pack install --from <받은 파일>
```

- 내려받지 않고 그 파일을 쓴다. 이 `orbit-mem`의 목록과 크기·SHA-256이 다르면 열지 않는다.
- 프록시를 쓰는 곳에서는 `HTTPS_PROXY`를 정하고 그냥 `pack install`을 해도 된다. 내려받기에 실패하면 주소, SHA-256, `--from` 명령을 보인다.
- macOS가 실행기를 막아 뜨지 않으면 화면에 나온 `xattr -dr com.apple.quarantine …` 명령을 실행하고 다시 설치한다.

### 저장되는 것과 밖으로 나가지 않는 것

모두 `ORBIT_HOME`(아래 「데이터」) 안에 있다.

| 경로 | 내용 |
| --- | --- |
| `packs/<이름>/<버전>/` | 실행기, 모델, 단어표, 실행 엔진, 라이선스 고지 |
| `search-vectors.db` | 벡터, 건너뛴 기억, 마지막 오류(`-wal`·`-shm` 파일이 함께 생긴다) |
| `config.json`의 `searchPack` | 쓰는 확장팩의 이름·버전, 켜짐 |
| `logs/pack.log` | 뒤에서 벡터를 만들다 난 오류 |

- 벡터로 만드는 글은 현재 기억의 제목, 주제, 태그, 별칭, 본문이다.
- 벡터에서 기억의 글을 짐작할 수 있다. 그래서 `search-vectors.db`는 macOS·Linux에서 주인만 읽게 만든다.
- 기억과 요청 글은 확장팩 때문에 이 컴퓨터 밖으로 나가지 않는다. 확장팩의 네트워크 사용은 설치할 때의 내려받기뿐이다. 실행기에는 Go의 네트워크 패키지가 없고(시험이 확인한다), ONNX Runtime의 원격 측정은 끈다.

### 안 될 때

확장팩에 문제가 있어도 저장, 검색, 요청은 실패하지 않는다. 벡터를 쓸 수 없는 기억은 키워드로만 찾는다.

1. `orbit-mem doctor`: 켜 둔 확장팩의 문제와 고치는 명령 한 줄을 보인다. 파일이 없거나 망가졌거나 이 버전이 쓸 수 없으면 `orbit-mem pack install`이다. 파일은 온전한데 실행기가 실패했으면 `orbit-mem pack on`이다. 파일은 온전한데 모델의 계산이 맞지 않으면 그 컴퓨터에서는 쓸 수 없다. `orbit-mem pack off`로 끄고, 새 버전이 나오면 `orbit-mem update`로 올린다.
2. `orbit-mem pack status`: 벡터가 있는 기억 수와 마지막 오류를 본다. 세 번 실패한 기억은 건너뛴다. 글을 고치거나 `pack on`을 하면 다시 해 본다.
3. `ORBIT_HOME/logs/pack.log`: 뒤에서 벡터를 만들다 난 오류를 본다.

새 오류가 생기면 세션 시작 알림 줄이 한 번 알린다. `search-vectors.db`가 없거나 깨지면 키워드로 찾고, 다음 채우기가 새로 만든다.

## 여러 기기에서 쓰기

같은 저장소에 서버 제품 `orbit-mem-server`가 있다. 자기 서버에 띄우면 계정마다 기억 공간이 하나씩 생기고, 그 계정의 컴퓨터들이 그 기억을 함께 쓴다. claude.ai와 Claude 휴대폰 앱도 커넥터로 붙는다(공개한 서버에 붙이는 것은 아직 시험하지 않았다). 브라우저로 로그인하면 AI가 바꾼 기억을 보고 되돌리고, 모든 기억을 찾아 읽고, 기억의 이어짐을 그래프로 본다([웹에서 기억 보기](docs/server.md#웹에서-기억-보기)). Docker가 있으면 `sh deploy/start.sh` 하나로 켜고, 나온 링크를 5분 안에 열어 관리자 계정을 만든다. 설치, 가입, 연결, 권한은 [docs/server.md](docs/server.md)에 있다.

```bash
orbit-mem login https://mem.example.com     # 브라우저에서 로그인하고 권한을 고른다. 이어서 무엇을 서버에 둘지 묻는다
orbit-mem cloud add                         # 나중에 더 고를 때: 이 폴더의 저장소를 클라우드에 저장
```

- 연결한 뒤에는 「무엇을 서버에 둘까요?」를 묻는다(모든 기억, 이 폴더의 제품이나 저장소, 나중에). 사람이 연 터미널의 읽기·쓰기 연결에서 아직 고른 것이 없을 때만 묻는다.
- 도메인이 없는 서버는 `http://192.168.0.10:8377` 같은 주소로 연결한다. 암호화되지 않는다고 알리고 계속할지 묻는다. 사람이 연 터미널이 아니면 `--allow-http`를 붙여야 한다.
- 서버의 주소가 바뀌면 `orbit-mem login <새 주소>`로 옮긴다. 고른 것과 사본은 그대로다([주소 바꾸기](docs/server.md#주소-바꾸기)).
- `cloud push`는 보내기 전에 서버의 남은 용량과 견줘, 넘으면 하나도 보내지 않는다.
- 연결해도 고르지 않은 기억은 이 기기에만 남는다. 기억 하나는 이 기기와 클라우드 가운데 한 곳에만 있다.
- 클라우드의 기억은 읽기용 사본으로 이 기기에 받아 두고, 회상과 훅은 네트워크를 기다리지 않는다.
- 서버에 닿지 않아도 저장, 고치기, 치우기, 되돌리기가 된다. 이 컴퓨터에 적어 두고 바로 찾고 읽으며, 이어지면 쓴 차례대로 한 번씩 올린다.
- 두 컴퓨터가 서로 모르는 채 같은 기억을 고치면 나중 글을 따르고 밀린 글도 함께 보인다. 배우는 정리가 빠진 내용을 더해 합친다.
- 완전히 지우기는 서버에 닿아야 한다. 되는 일, 갈라졌을 때의 규칙, 사람이 할 일은 [서버에 닿지 않을 때](docs/server.md#서버에-닿지-않을-때)에 있다.
- 연결은 읽기 전용이나 읽기·쓰기다. 읽기 전용 연결에서 새 기억은 이 기기에만 저장하고, 클라우드의 기억은 고치지 못한다.
- 활동 기록은 서버로 가지 않는다.

## 명령

| 명령 | 하는 일 |
| --- | --- |
| `orbit-mem install [--bin-dir D] [--marketplace 출처 \| --local-plugin] [--no-hosts] [--dry-run] [--json]` | `orbit-mem`을 `~/.local/bin`(Windows는 `%LOCALAPPDATA%\Programs\orbit`)에 두고, 설정과 기억 DB를 만든 뒤 플러그인을 호스트에 등록한다(위 「설치」). `--marketplace`는 Claude Code 플러그인을 받을 마켓 출처를 정해 설정 `claudeMarketplace`에 남긴다(위 「다른 마켓에서 받기」, 틀린 꼴이면 종료 코드 2). 예약은 하지 않는다. `--json`은 성공이든 실패든 `{ok, error?, dryRun, binary, home, steps, askUser, warnings:[{path, reason}]}` 하나를 stdout에 낸다(`askUser`는 빈 목록). 종료 코드는 0 성공, 1 실패, 2 인자 오류(위 「AI 에이전트가 설치할 때」) |
| `orbit-mem pack install [--yes] [--from 파일] \| status [--json] \| check \| on [--force] \| off \| remove [--yes]` | 원하면 설치하는 검색 모델 확장팩(위 「검색 모델 확장팩」) |
| `orbit-mem host-memory [status\|off\|on] [--host claude\|codex\|all] [--only ID,…] [--json]` | 함께 켜진 다른 기억(위 「다른 기억과 함께 쓰기」). `status`(기본, 읽기만)는 켜짐, 적용되는 값과 그 출처 파일, `lockedBy`, 끄는 명령, 기억 저장소의 위치·파일 수·크기, 읽지 못한 파일(`warnings`)을 보인다. `off`는 켜진 것 중 orbit-mem이 끌 수 있는 것만 끈다. 바꾸기 전에 `<파일>.bak-orbit-mem-<날짜>`로 백업하고, 다른 키·줄과 키 순서·들여쓰기는 그대로 두며(JSON 값은 다시 들여 쓴다), 임시 파일에 쓴 뒤 바꿔 넣고, 바꾼 값과 그 전 값을 `$ORBIT_HOME/host-memory.json`에 남긴다. 안전하게 바꿀 수 없는 TOML(인라인 표 `features = { … }`)은 거절하고 건드리지 않는다. `on`은 그 기록에 있는 값, 곧 orbit-mem이 끈 값만 되돌린다(그 뒤 사람이 바꾼 값은 둔다). 기억 파일은 지우지 않는다 |
| `orbit-mem update [--check] [--dry-run] [--version X] [--force] [--json]` | 최신 릴리스(공개 GitHub Releases)를 받아 `SHA256SUMS`로 검증하고, 실행 파일을 원자적으로 바꾼 뒤 새 판의 `install`을 다시 실행해 호스트 플러그인을 같은 판으로 맞춘다(Claude Code는 설정 `claudeMarketplace`의 마켓에서, 위 「다른 마켓에서 받기」). 같거나 낮은 판이면 아무것도 바꾸지 않는다(`--version`으로 현재보다 낮은 판을 지정하면 거절하고, 낮추려면 `--force`를 준다). `--check`는 새 판이 있는지만 알리고(종료 코드 0), `--dry-run`은 할 일만 보이고(새 판의 `install`이 Claude Code에 부를 명령 포함), `--json`은 `{ok, error?, current, latest, updated, binary, steps}` 하나를 stdout에 낸다. 기억 DB·설정·활동 기록은 건드리지 않는다. 검색 모델 확장팩을 설치한 컴퓨터에서 새 확장팩이 있으면 한 줄로 알리기만 한다. 올린 뒤에는 열려 있는 AI 세션을 새로 열라고 말한다. 서버를 쓰면 서버를 먼저 올린다([docs/server.md](docs/server.md#029에서-030으로)). 설정 `updateCheck`(기본 true)가 켜져 있으면 세션 시작 훅은 캐시(`update-check.json`)만 읽어 새 판이 있으면 문맥 끝에 한 줄로 알리고, 네트워크는 기다리지 않는다. 캐시가 없거나 24시간이 지났으면 `backup auto`처럼 떼어 낸 프로세스(숨은 `update --refresh-cache`)가 하루 한 번 이하로 갱신한다(실패는 조용히 넘기고 24시간 안에는 다시 하지 않는다). 그래서 새 판 안내는 갱신 뒤 다음 세션부터 나온다. `ORBIT_MEM_BASE_URL`로 조회·내려받기 주소를 바꿀 수 있다(시험용; `install.sh`는 뜻이 달라 `ORBIT_MEM_RELEASES_URL`·`ORBIT_MEM_LATEST_URL`을 쓴다) |
| `orbit-mem uninstall` | 호스트에서 orbit-mem 플러그인을 뺀다: Claude Code는 user 범위의 orbit-mem 플러그인(어느 마켓이든)과 orbit-mem 자기 마켓(거기서 깐 다른 플러그인이 없을 때)이고, 카탈로그 마켓은 두며, 뺀 명령을 한 줄씩 보인다. Codex는 `orbit-mem@orbit-mem`과 그 마켓이다. 기억 DB·활동 기록·백업·로컬 플러그인 폴더는 남긴다. 검색 모델 확장팩도 남기고, 그 크기와 `pack remove`를 알린다. 서버에 보내지 못한 저장이 있으면 건수를 말하고 묻는다. 터미널이 아니면 `--yes`가 있어야 뺀다 |
| `orbit-mem doctor [--json]` | 실행 파일 경로·판, PATH의 `orbit-mem`, 데이터 경로·기억 수(서버에 이어져 있으면 이 컴퓨터의 것과 클라우드에 둔 것을 나눠)·남은 옛 대기 제안·하루 정리(켜짐·마지막 날)·활동 기록 수, Claude Code에서 설정 `claudeMarketplace`가 가리키는 `orbit-mem@<마켓>`의 설치·판·마켓과 다른 마켓에서도 깔린 orbit-mem(겹침), Codex 등록·훅 신뢰, 함께 켜진 다른 기억과 읽기 다리 색인(정보만), 켜 둔 검색 모델 확장팩의 문제, 서버가 받지 않은 저장과 하루 넘게 못 보낸 저장, 문제마다 고칠 명령 한 줄. `--json` 키는 아래 「doctor --json」 |
| `orbit-mem search <질의> [--kind K]… [--all] [--stale] [-n N]` | 기억 찾기(`memory_find`와 같은 함수). `--stale`은 대체됨·치움까지, `--all`은 모든 프로젝트를 찾는다. 한 건마다 id·종류·상태·적용 대상·제목 한 줄(100자까지)을 보인다. `-n` 기본 20, 최대 30(넘으면 30). `--json`은 `{"items":[{id, kind, state, appliesTo, title}]}`(제목 100자, 적용 대상 60자에서 자름) |
| `orbit-mem show <id> [--history]` | 기억 하나 읽기(`memory_get`을 `full: true`로 불러 늘 본문·출처·연결 전문을 보인다). `--json`은 그 보기 그대로다: `scope`·`project`·`createdAt`·`days`·`legacyId`는 없고, `links`는 「제목 — id · note」 문자열 줄이며, 출처는 전부 온다. 기억을 빠짐없이 옮기려면 `export`를 쓴다 |
| `orbit-mem list [--kind K]… [--state S]… [--tag T]… [--all] [-n N]` | 최근 기억 목록(질의 없는 `memory_find`, 기본은 현재, 한 건마다 색인 한 줄, `-n` 기본 20·최대 30, 제목 100자. `--json`은 `search`와 같은 꼴) |
| `orbit-mem edit <id> [--title] [--body \| --body-file F] [--tag T]… [--link ID]… [--unlink ID]… [--note]` | 기억 고치기(`memory_update`, 판이 오르고 이력이 남는다) |
| `orbit-mem remove <id> [--note]` | 치움(`memory_update` action=remove). 어디서도 안 보이지만 지우지 않고 `restore`로 되살린다. `stale`은 옛 이름이다 |
| `orbit-mem revert <변경 id> [--note]` · `revert --session <세션 id>` | 변경 하나, 또는 한 세션의 변경 모두를 바꾸기 전으로 되돌린다(아래 「쓰기 규칙과 되돌리기」). 서버에 아직 보내지 않은 것은 「아직 보내지 않음」이 붙는다. `why`, `history`, `ledger`, `export --cloud`도 같다 |
| `orbit-mem restore <기억 id> <판>` | 그 판의 내용을 지금 판 위에 새 판으로 쌓는다. 치운 기억도 되살아난다 |
| `orbit-mem history <기억 id>` · `history --session <세션 id>` | 한 기억의 판과 변경, 또는 한 세션의 변경(변경 id, 시각, 누가, 되돌린 줄) |
| `orbit-mem forget <id>… [--reason 글] [--quote 글] [--yes] [--json]` | 기억을 DB에서 완전히 지운다(되돌릴 수 없다). 사람만 한다: `ORBIT_ACTOR`가 `user`가 아니거나 AI 에이전트의 셸(`CLAUDECODE=1`, `AI_AGENT`, `CODEX_THREAD_ID`)이면 거절한다. 지울 기억의 id와 제목을 먼저 보이고, `--yes`가 없으면 터미널에서는 묻고 터미널이 아니면 지우지 않고 종료 1이다. 하나라도 없는 id가 있으면 아무것도 지우지 않는다. 검색 모델 확장팩의 벡터도 지운다. 지운 기억은 백업 사본에는 남는다(아래 「백업」·「지운 기억」). 클라우드의 기억은 서버에 닿아야 지운다 |
| `orbit-mem export [--format jsonl\|md] [--out 경로] [--all] [--cloud]` | 사람이 읽고 옮길 수 있게 내보낸다. jsonl은 한 줄에 기억 하나(출처·나온 날·연결 포함), `--out`이 없으면 stdout. md는 폴더에 `<id>.md`와 `index.md`. 현재·대체됨·치움을 모두 낸다(`--all`을 주어도 같다). `--cloud`는 이 기기 대신 받아 둔 클라우드의 기억을 낸다 |
| `orbit-mem import <jsonl> [--dry-run]` | export한 jsonl을 들여온다. 아래 「들여오기 규칙」 |
| `orbit-mem activity [질의] [--host H] [--project all\|DIR] [--since 날짜] [-n N]` | 활동 기록 찾기(`activity_find`) |
| `orbit-mem proposals [drain [--dry-run]]` | 사람 승인 대기열은 0.13.0에서 없앴다. `proposals`는 대기열을 없애기 전에 남은 옛 제안을 보이고, `drain`은 그것을 모두 닫는다: 자동 규칙에 맞으면 적용(`settled`, 새 자동 변경을 가리킴), 아니면 까닭을 메모로 남기고 닫음(`dropped`). 행은 지우지 않는다. `--dry-run`은 DB 사본에서 돌려 결과만 보인다. 실제로 돌리기 전에 `orbit-mem backup`. 옛 제안 하나씩 결정(`review`·`approve`·`reject`)도 남아 있다 |
| `orbit-mem audit [--days N] [--json]`, `audit revert <변경 id> [--note]`, `audit dismiss <f-…\|correction:…>` | 감사 목록(아래 「바뀐 것과 감사 목록」): AI·정리 에이전트의 변경, 어긋남, 반복 교정, 재검토 후보. `audit revert`는 `revert`와 같다. 반복 교정을 닫으면 확인함이다 |
| `orbit-mem login [<서버 주소>] [--name 이름] [--no-browser] [--allow-http]` | 브라우저에서 로그인해 이 기기를 `orbit-mem-server`에 연결하고 기억을 받는다. 주소를 비우면 연결된 서버에 다시 로그인한다(권한 바꾸기). 다른 주소를 주면 같은 서버일 때만 연결을 그 주소로 옮긴다. 암호화되지 않는 `http` 주소는 계속할지 묻고, `--allow-http`면 묻지 않는다. 브라우저를 못 여는 곳은 [docs/server.md](docs/server.md#브라우저가-없는-컴퓨터) |
| `orbit-mem connect <서버 주소> [--code 코드] [--name 이름] [--allow-http]` · `disconnect [--keep\|--drop [--unsent]]` | 로그인 대신 연결 코드로 연결하고 기억을 받는다. 권한은 코드를 만들 때 정해진다. 끊을 때 `--keep`은 클라우드의 기억을 못 보낸 것까지 이 기기로 가져오고 `--drop`은 받아 둔 사본을 지운다. 서버에 없는 저장이 있으면 `--drop`만으로는 끊지 않고, 버리려면 `--drop --unsent`를 준다([docs/server.md](docs/server.md#바꾸고-끊기)) |
| `orbit-mem cloud [status\|sync]` · `cloud waiting [번호\|retry] [--json]` · `cloud add\|remove [repo\|repo:<키>\|product:<이름>] [--personal] [--all]` · `cloud push [--yes] [--dry-run]` · `cloud code [--read-only]` · `cloud devices [revoke <기기 id>]` | 연결 상태와 지금 받기, 클라우드에 저장할 것 고르기, 이미 있는 기억을 클라우드로 옮기기(옮기기 전 사본 `before-push-*`를 남긴다), 다음 기기의 연결 코드, 기기 목록과 끊기. `sync`는 먼저 보내고 받는다. `status`는 닿지 않는 것, 못 보낸 것과 받지 않은 것의 수, 두 글이 남은 기억의 수도 말한다. `waiting`은 서버에 없는 저장을 보이고, 번호를 주면 글 전체를, `retry`면 받지 않은 것을 다시 보낸다. `push`는 못 보낸 것을 먼저 보내고, 남으면 옮기지 않는다. 읽기 전용 연결에서는 `add`, `push`, `code`, `devices`가 거절된다([docs/server.md](docs/server.md#서버에-닿지-않을-때)) |
| `orbit-mem mcp [--actor ai\|user\|automation]` | 호스트가 띄우는 MCP 서버(stdio). 아래 「MCP 도구」. `--actor`는 이 서버로 쓰는 쪽(기본 ai) |
| `orbit-mem hook session-start\|prompt\|pre-tool\|subagent-start\|session-end\|stop\|agent-gate --host claude\|codex [--plugin-version V]` | 호스트 훅(stdin JSON). `agent-gate`는 Claude Code 플러그인에만 실린다(아래 「배우는 정리」). `stop`은 옛 `hooks.json`이 부를 때를 위해 받기만 하고 아무것도 하지 않는다. 훅마다 하는 일은 아래 「훅이 넣는 것」. 어떤 경우에도 호스트를 실패시키지 않는다(종료 0). `--plugin-version`이 자기 버전과 다르면 세션 시작 문맥 끝에 맞추라는 한 줄을 더한다. 옛 인자(`hook work`, `--runtime`·`--launcher`·`--record-only`)는 0.17.0에서 걷어냈고, 불러도 인자 오류로 아무것도 하지 않는다(종료 0) |
| `orbit-mem inject session-start\|prompt --host H [--cwd D] [--session S] [--rules brief\|full] [--source compact\|clear]` | 훅이 없는 호스트에 훅과 같은 기억 문맥을 JSON(`text`·`memoryIds`)으로 준다. 길이 한도·정정·새 기억 줄·사람이 쓴 요청만 회상하는 규칙도 훅과 같다. 요청 글은 stdin. `--host`는 꼭 준다(사용 사건과 「왜 안 나왔나」 진단이 호스트로 나뉜다). `--rules`는 받기만 하고 효과가 없다(아래 「뜻이 없어진 값」). `inject delivered --host H --session S --ids A,B`는 호스트가 회상을 모델 요청에 실었다는 사건(`inject.delivered`)을 남긴다. Claude Code·Codex(`claude`·`codex`) 말고는 이 사건이 있어야 「전달됨」으로 본다 |
| `orbit-mem tool memory_find\|memory_get\|memory_save\|memory_update\|memory_revert\|activity_find --host H [--cwd D] [--session S] [--actor ai]` | MCP 클라이언트가 없는 호스트의 기억 도구. `--host`는 꼭 준다. 입력은 MCP 도구와 같은 JSON(stdin), 결과도 같은 값의 JSON(stdout, 들여쓰기와 `<>&` 이스케이프만 다르다), 도구 오류는 `{"error": …}`와 종료 1. 쓰는 쪽은 기본 AI이고, 호출은 그 호스트·세션의 `tool.<이름>` 사건으로 남는다 |
| `orbit-mem host version\|context\|recall\|tool-context\|call\|delivered\|reset\|session-end\|gate [--actor ai]` | 호스트 계약 v3: 요청 JSON 하나를 stdin으로 받아 결과 JSON 하나를 stdout으로 낸다(종료 0 성공, 1 작업 오류, 2 사용법 오류). 어댑터가 부르는 입구다. `gate`는 에이전트를 띄우기 직전에 정리 에이전트 허용 여부를 답한다(아래 「배우는 정리」). `call`은 orbit-mem의 도구 이름(`memory_find`·`memory_get`·`memory_save`·`memory_update`·`memory_revert`·`activity_find`)만 받고, 모르는 이름은 `unknown-tool`이다. 계약 v1(`contract`가 1이거나 없음)도 한 판 동안 받는다: 확인 필드(`confirmQuote`·`userQuote`·`directive`)와 옛 `resolve` 일부는 무시하고 경고하며, 옛 `trail` op는 대화 기록 경로만 남긴다. 계약 v2도 그대로 받는다. v3은 다른 컴퓨터의 기억 서버에 보낼 때 쓰는 선택 칸 `where`·`evidence`를 더한 것이다. 짝 파일은 `contract/host/v3/`·`contract/host/v2/`·`contract/host/v1/`와 그 README |
| `orbit-mem bench recall --cases <파일> [--db D] [--recall current,legacy] [--split all\|train\|test] [--set 키=값]… [--steps sessions.json] [--report 파일] [--json]` | 회상 평가 묶음을 돌려 적중·틀린 회상·넣지 않음·놓침 복구·글자 수를 잰다. 요청 훅의 「이 세션 중 바뀐 것」 줄은 회상이 아니라 따로(세션 소식) 센다. 모델을 부르지 않고 주어진 DB는 쓰지 않는다(원본은 열지 않고 임시 사본으로 돈다). `--db`가 옛 판 DB여도 받는다: 임시 사본만 지금 판으로 올려 쓰고(사본이라 백업은 만들지 않는다) 원본은 판과 바이트가 그대로다. 실행 파일보다 새 판인 DB는 거절한다. `bench extract`는 Claude Code 대화 기록에서 로컬 재생 사례를 뽑고 사례마다 단계 시각(`at`)을 남긴다. 사례에 시각이 있으면 사본을 사례마다 그 시각의 상태(그 뒤에 만든 기억은 없고 그 뒤의 고침·낡음은 그 전 판)로 맞추고 시계도 그 시각으로 옮겨 잰다. 정답 기억이 사례 뒤에 만들어졌으면 「그 시각엔 없던 정답」으로 따로 센다. 시각 없이 뽑은 옛 재생 사례는 `--steps`에 같은 추출의 `sessions.json`을 주면 단계가 같은 사례에만 시각을 붙이고 나머지는 「시각 모름」으로 뺀다. 꼴과 규칙은 `internal/bench/README.md` |
| `orbit-mem why <기억 id> [요청 글…] [--cwd D] [--host H] [--session S] [--rules brief\|full] [--json]` | 「왜 안 나왔나」 진단. 저장됨·적격·선택됨·주입됨·전달됨·사용됨을 각자의 증거(그 세션의 `inject.*`·`inject.delivered`·`tool.memory_get`·`memory.used` 사건, 세션이 없으면 지금 요청으로 묶음을 다시 만들어 봄)로 따로 판정하고 멈춘 단계를 보인다. 벡터가 있는 기억은 합친 점수와 그것을 이루는 값(벡터·바탕·키워드·종류), 기준값 셋(확실·후보·바닥)을 보인다. 읽기만 한다 |
| `orbit-mem place [--cwd D] [--json]` | 제품 지도(`config.json`의 `products`, 아래 「적용 대상·제품 지도·상시 핵심」)가 폴더를 어느 제품으로 보는지: 범위 키, 제품(여럿이면 여러 제품 폴더), 여기서 `appliesTo` 없이 저장한 기억의 적용 대상. 읽기만 한다 |
| `orbit-mem place --suggest [--root D \| --cwd D] [--json]` | `--root` 폴더(없으면 `--cwd`의 폴더, 그것도 없으면 지금 폴더) 아래 저장소 원격과 작업 폴더로 제품 지도 첫 표를 제안한다. `--root` 없이 저장소 안이나 홈 폴더에서 부르면 제안하지 않는다. `--root` 없이 제안할 것이 없으면 까닭과 함께 `--root <폴더>`를 주라고 알린다. 설정은 쓰지 않는다: `products`에 넣고 틀린 줄만 고친다 |
| `orbit-mem core --suggest [--scope S] [--json]` · `core --pin <id,…> [--quote Q]` | 상시 핵심 처음 뽑기 제안(읽기만)과 고른 기억 승격(아래 「적용 대상·제품 지도·상시 핵심」) |
| `orbit-mem product rename <옛> <새> [--dry-run] [--json]` | 제품 지도(`config.json`의 `products`)의 제품 이름을 바꾸고 그 제품에 묶인 기억(`product:<옛>`, 상태·상시 핵심과 관계없이 모두)을 `product:<새>`로 함께 옮긴다. 옛 이름이 지도에 없거나, 새 이름이 이미 있거나, `product:<새>`에 기억이 있으면 거절한다. 시작 전에 `backups/`에 기억 DB 사본(`memory-before-product-rename-…sqlite`)과 설정 사본(`config-before-product-rename-….json`)을 남기고, 기억 옮기기와 설정 쓰기를 한 트랜잭션 안에서 한다: 설정은 처음 읽은 내용 그대로일 때만 쓰고, 쓴 뒤 실패하면 원래 내용으로 되돌린다. 내용·주제·승격은 바꾸지 않고 기억마다 판을 올려 이력(`rename`)에 남기고, 원장 한 줄이 되어 `orbit-mem revert`로 통째로만 되돌린다. `--dry-run`은 무엇을 옮길지만 보이고 사본도 만들지 않는다 |
| `orbit-mem place --move [--json]` | 제품 지도에 맞는 `product:?` 기억을 그 제품으로 옮긴다(범위만, 원장에 남고 `orbit-mem revert`로 되돌린다). 하루 정리도 같은 일을 한다 |
| `orbit-mem plugin build [--out D \| --repo R]` | 내장 원본으로 플러그인을 만든다. `--out`(기본 `$ORBIT_HOME/plugins/orbit-mem`)에는 Claude·Codex 꼴과 두 로컬 마켓을, `--repo`에는 GitHub 마켓(`.claude-plugin/marketplace.json`과 `plugin/`, Claude 꼴만)을 쓴다. `plugin/` 안의 남은 파일은 지운다 |
| `orbit-mem migrate [--json]` | 기억 DB의 스키마를 이 실행 파일의 판으로 올리고(바꾸기 전 사본을 남긴다), 옛 실행 파일이 쓴 늦은 검색 색인 줄을 다 채운다. 채운 수를 알린다 |
| `orbit-mem migrate --reindex [--json]` | 검색 색인(`memory_index`·`memory_fts`)을 비우고 모든 기억에서 다시 만든다(멱등). 다시 만든 줄 수를 알린다. 색인이 깨졌다고 의심될 때 쓴다 |
| `orbit-mem stats [--days N \| --week 월요일] [--json]` | 지표: 반복 교정, 요청 적중, 사용 판정, 빈 검색, 검색 가운데 다른 표현(`queries`)을 함께 준 비율, 저장, 기간에 만든 기억 가운데 별칭이 있는 비율(정리 에이전트가 만든 것과 지금은 대체·치움인 것도 센다. 들여온 기억은 원래 만든 시각으로 센다), 제안 결정, 근거 파일 판정, 원장, 기억 그래프(태그 묶음), 옛 기억 정리. 사용 판정·근거 파일 판정은 옛 사건을 센다. `metrics`를 켜면 실사용 지표(`--json`의 `tracking`)도 보인다(아래 「지표 수집」) |
| `orbit-mem ledger [--all]` | 원장(모든 기억 변경)과 옛 효과 판정 |
| `orbit-mem backup [list\|status\|restore <사본> [--yes]]` | 지금 사본 만들기(하루 규칙과 관계없이), 사본 목록, 상태, 복구. 서버에 보낼 목록이 있으면 함께 복사한다. 아래 「백업」 |
| `orbit-mem tidy [--json]` | 하루 정리를 지금 돌리고 한 일을 센다(날과 관계없이, 그날 표시도 남긴다). `--json`은 `{judged, reverted, closed, reviewed, moved, deadLinks, totaled, marks, snapshots, snapshotBytes, errors}`이고 `judged`·`reverted`는 늘 0이다. `totaled`(하루 합계로 바꾼 주입 기록)·`marks`(지운 세션 표시)·`snapshots`(지운 바꾸기 전 사본)는 알림을 마친 종류만 센다. 아래 「하루 정리」와 「오래된 기록의 보관」 |
| `orbit-mem config`, `orbit-mem version` | 설정 보기·바꾸기, 판. 회상 설정 `recall`은 아래 「회상 설정」. 검색 모델 확장팩이 켜져 있으면 `config`가 벡터 있는 기억의 판정에 쓰이지 않는 설정을 `notUsedWithSearchPack`에 보인다 |

## 훅이 넣는 것

- 세션 시작: 상시 핵심(user, 이 폴더가 한 제품이면 그 제품), 「먼저 찾는 곳」 줄, 알림 줄이다. 알림 줄은 「바뀐 것」 덩이(아래 「바뀐 것과 감사 목록」), 재검토 후보 개수(확인 전까지 넣지 않는 것이 있으면 그 수와 id도 함께), 지울 차례인 오래된 기록(아래 「오래된 기록의 보관」), 지난 정리 결과(아래 「배우는 정리」), 판 안내, 검색 모델 확장팩에 새로 생긴 문제다. 합계 6,000자 이하다. 묶음은 세션 동안 고정하고, 재개 때 저장한 묶음을 다시 준다. 묶음에 든 기억이 더는 현재값이 아니면 묶음을 새로 만든다. 입력 `source`가 `compact`·`clear`면 새로 만든다.
- 요청: 사람이 쓴 요청에만 관련 기억을 준다(문턱은 아래 「회상 문턱」). 머리말 「[orbit-mem 관련 기억] 본문은 memory_get」 아래 확실한 줄 `- 제목(80자까지) — id · 종류 사용자 말|AI 추론` 3개까지와 후보 줄이 오고, 가장 앞 기억에는 요약 한 줄(160자까지)이 붙는다. 합계 500자(`recallChars`가 더 작으면 그것) 안이다. 마지막 확인 뒤 90일이 지난 기억에는 `· 재검토 후보`가 붙는다(주기를 90일보다 짧게 정한 기억은 재검토일부터 확인 전까지 넣지 않는다. 아래 「보존 등급·재검토일·주제·저장 거부」). 분야 기억은 「- 분야 「X」 신호 N개 · …」 한 줄이다. 세션 묶음에 든 기억과 이 세션에 요청 회상·정정·새 기억 줄·도구 직전으로 이미 준 기억은 다시 주지 않는다(`compact`·`clear` 뒤에는 다시 준다).
- 요청의 「이 세션 중 바뀐 것」: 대체된 기억은 「정정」, 대체한 것 없이 치워지거나 만료·지워진 기억은 「무효」, 다른 세션이 바꾼 상시 핵심은 「상시 핵심 바뀜」, 다른 세션이 저장한 사용자 말 출처 기억은 「새 기억」 줄이다. 줄 3개, 300자까지이고 기억마다 세션에 한 번이다.
- 갈무리 줄: 한 세션의 사람 요청 10번째, 20번째…에 「지난 대화에 다시 쓸 사실·결정·교정이 있으면 memory_save로 남기고, 상시 핵심이 낡았으면 memory_update로 고친다」는 한 줄이 붙는다(서브에이전트 제외). 간격은 `orbit-mem config set nudgeInterval N`(기본 10, 0이면 끔)이고 기억 DB에 저장한다. 요청 훅 전체는 2,500자 이하다.
- 서브에이전트 보고·작업 알림·다른 세션 메시지·시스템 알림만 있는 요청은 아무것도 내지 않고 활동 기록에도 세지 않는다. 인사·짧은 답·숫자 3자 이하·인자 없는 슬래시 명령은 관련 기억을 건너뛴다. 판정 상수는 `internal/inject/human.go`에 있다. Claude Code는 훅 입력의 대화 기록 경로(`transcript_path`)를 함께 넘기고, orbit-mem은 그 경로만 기억 DB에 남겨 배우는 정리 재료를 읽는다.
- 도구 직전(`pre-tool`): 부르려는 도구에 도구 트리거(`tools`)가 걸린 현재 기억을 호출마다 2개, 기억 줄 합 800자 안에서 넣는다. 같은 세션의 도구 직전 글은 합계 2,000자에서 멈춘다. 넣지 못한 것은 「- 이 도구에 걸린 기억 더 — 제목(id) …」 한 줄로 5개까지 가리킨다. 순서는 도구 이름 정확 일치 → 규칙 → 순위 규칙(아래 「도구 입력 문과 순위」) → 이 제품 → 최신 → id다. 위임 도구(Claude Code `Agent`·`Task`, Codex `spawn_agent`) 직전에는 위임 글(앞 2,000자)과 서브에이전트 종류를 세션 상태에 적는다. Codex 칸은 소스 기준이고 실제 훅 입력은 확인하지 못했다.
- 서브에이전트 시작: 같은 세션·같은 종류의 위임 글로 위임 회상을 돌린다(5분 넘게 기다린 위임 글은 지운다). 「[orbit-mem 기억 · 맡은 일 관련]」 아래 기억 5개까지(2,400자)와 user 상시 핵심의 제목 줄(600자)이고 합계 3,000자 이하다.
- 끝: 활동 기록의 끝 시각을 남긴다. 세션 시작 훅은 사본이 24시간보다 오래됐으면 `orbit-mem backup auto`를, 그날 정리가 아직이면 `orbit-mem tidy auto`를 따로 띄우고 기다리지 않는다. 읽기 다리도 뒤에서 다시 훑는다.

세션 시작 6,000자, 요청·도구 2,500자, 서브에이전트 시작 3,000자(맞는 기억이 없으면 600자) 상한은 두 호스트 모두 시험(`TestL4_훅_글은_두_호스트_모두_상한_안이다`)이 지킨다.

## 회상 설정

설정 키 `recall`이 세션 시작·요청·도구 직전에 무엇을 넣을지 정한다.

| `recall` | 세션 시작 | 요청 회상(정정·새 기억 줄 포함) | 도구 직전 |
| --- | --- | --- | --- |
| `auto`(기본) | 상시 핵심 묶음 | 있음 | 있음 |
| `on_demand` | 상시 핵심과 알림 줄만(옛 `rules`에 해당) | 없음 | 있음 |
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

검색 모델 확장팩이 켜져 있으면 쓸 벡터가 있는 기억은 다르게 판정한다.

- 합친 점수는 「벡터 점수 - 바탕 점수 + 4 × 키워드 점수 - 종류 값」이다.
  - 바탕 점수는 그 요청에서 관련 없는 기억이 받는 벡터 점수다. 벡터 점수는 요청이 길수록 어느 기억에서나 커지므로, 그 몫을 빼야 짧은 요청과 긴 요청을 같은 기준으로 볼 수 있다. 벡터가 있는 모든 기억의 점수의 중앙값과, 요청의 단어 무게로 어림한 값을 섞어 구한다. 기억이 적을수록 어림한 값에 기댄다.
  - 종류 값은 규칙과 결정을 교훈과 사실보다 1점 앞세운다. 어느 쪽 기억이 많을수록 그쪽의 값이 0에 가깝고, 한쪽 기억만 있으면 0이라 아무 영향이 없다.
- 7.5 이상이면 확실한 줄, 6.0 이상이면 후보 줄에 들 수 있다.
- 후보 줄이 켜져 있으면, 6.0에 못 미쳐도 바닥 4.0 이상인 기억을 점수 순으로 더 보여 「키워드만으로 판정했다면 보였을 줄 수」까지 채운다. 확장팩을 켰다고 보이는 줄이 줄지 않게 하려는 것이다. 이렇게 채운 줄은 후보 줄 뒤에 붙고, 글자 수가 모자라면 먼저 빠진다. 그 줄 수는 이 세션에 아무것도 준 적이 없다고 보고 센다.
- 벡터가 없는 기억은 위 문과 아래 「후보 줄」의 문턱을 그대로 쓰고, 줄을 채우는 데는 쓰이지 않는다. 기준을 넘은 기억끼리는 합친 점수를 키워드 점수의 눈금(후보 0.2, 확실 0.3)으로 환산해 함께 줄 세운다.
- `recallMinScore`, `recallMinCoverage`, `recallMinCoverageOneWord`, `recallMinRelative`, `recallCandidateMinScore`, `recallCandidateMinRelative`는 이 기억의 점수를 판정하는 데 쓰이지 않고, 채울 줄 수를 셀 때만 쓰인다(`orbit-mem config`의 `notUsedWithSearchPack`).
- 위 1번(뜻 있는 낱말 2개 이상), 줄 수와 글자 상한, 분야당 한 줄, 이미 준 기억을 빼는 규칙은 그대로다.

이 규칙은 요청 회상에만 있다. `memory_find`와 `orbit-mem search`는 「벡터 점수 + 4 × 키워드 점수」로 순서를 정하고, 낱말이 하나도 맞지 않은 기억은 이 점수가 8.14 이상일 때만 찾는다.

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
| `taskRecallMinScore` | 0.07 | 0 초과 1 이하 | 위임 회상의 찾기 점수 문턱 |
| `taskRecallMinRelative` | 0.3 | 0 초과 1 이하 | 위임 회상: 1위 점수의 몇 배 이상만 남길지 |
| `taskRecallMinTitleShare` | 0.05 | 0 초과 1 이하 | 위임 회상: 기억의 제목·주제에 나온 위임 글 내용 낱말의 드문 낱말 몫을 내용 낱말 수로 나눈 값이 이 이상일 때만 넣는다 |

**후보 줄**: 확실한 줄에 들지 않은 기억 가운데 찾기 점수가 `recallCandidateMinScore` 이상이고, 1위 점수(이 세션에 이미 준 기억과 세션 묶음의 기억도 넣어 잰다)의 `recallCandidateMinRelative`배 이상이며, 맞은 낱말이 둘 이상이거나 맞은 비율이 0.3 이상인 것을 점수 높은 순으로 덧붙인다. 머리말 아래 확실한 줄 다음에 「아래는 관련 있을 수도 있는 기억이다. 제목이 맞아 보이면 memory_get으로 읽는다」 한 줄과 `- 제목(60자까지) — id · 사용자 말|AI 추론` 줄이 온다(재검토·믿음 표시는 확실한 줄과 같고, 종류·본문·어긋남 줄은 없다). 확실한 줄이 없어도 후보 줄만 나올 수 있고, 분야 기억은 분야마다 후보 줄 하나까지다(확실한 줄이 이미 그 분야를 들었으면 없다). 두 단은 `recallChars`를 함께 지킨다: 확실한 줄이 먼저 쓰고, 후보가 들어갈 자리가 모자라면 첫 기억의 요약을 20자까지 줄이며, 그래도 안 들어가는 후보는 뺀다. 후보 자리는 이 세션에 아무것도 안 보였다면 나왔을 줄로 정한다. 그 가운데 이미 보인 것은 내지 않고, 그 자리를 다음 순위로 채우지 않는다. 그래서 같은 요청을 되풀이하면 후보가 0줄일 수 있고, 약한 후보가 뒤늦게 올라오지 않는다. 후보로 보인 기억은 뒤 요청에서 확실한 줄에 들면 한 번 더 내고, 도구 직전 회상도 본문을 줄 수 있다. 위임 회상과 도구 직전 회상에는 후보 줄이 없다.

위임 회상은 요청 회상과 문턱을 따로 둔다. 위임 글은 길고 여러 주제를 담으며 「조사하라」 같은 시키는 말이 많아, 맞은 비율로 재면 맞아야 할 기억도 걸러진다. 그래서 시키는 말(명령형 어미 낱말·위임 머리 낱말·항목 번호)을 뺀 내용 낱말이 몇 개 맞았는지로 문을 연다. 여기에 제목 몫을 더한다: 긴 위임 글은 낱말이 많아 본문 어딘가에 맞기만 하는 기억이 문을 넘으므로, 내용 낱말 가운데 그 기억의 제목·주제에 나온 낱말의 드묾(저장소 안에서 드문 낱말일수록 큰 몫)을 내용 낱말 수로 나눈 값이 `taskRecallMinTitleShare` 미만이면 뺀다. 요청 회상(B1)은 이 문을 쓰지 않는다.

### 도구 입력 문과 순위

아래 키는 기억을 얼마나 정확히 고르는지와 어떤 순서로 내는지를 정한다. `orbit-mem config set <키> <값>`이 받는 키(모르는 키를 주면 오류 메시지가 목록을 보인다)는 그 명령으로 바꾸고, 받지 않는 키는 `orbit-mem config`가 보이는 경로의 `config.json`을 고치며, 범위를 벗어난 값은 설정을 읽을 때 오류다.

설정 파일에 키가 적혀 있으면 그 값이 쓰이고, 기본값은 키가 없을 때만 적용된다. `orbit-mem install`과 `orbit-mem config set`은 설정을 저장할 때 모든 키를 파일에 적으므로, 한 번 저장한 파일은 그때의 값을 이어 쓴다. 기본값이 바뀐 키를 새 기본값으로 쓰려면 `config.json`에서 그 키의 줄을 지우거나 값을 고친다(`config set`이 받는 키는 위와 같다).

| 키 | 기본 | 범위 | 뜻 |
| --- | --- | --- | --- |
| `autoLearn` | 켬 | true·false | 켜면 정리할 때가 되었을 때(마지막 정리가 끝난 뒤 24시간이 지났고, 정리가 읽은 뒤에 사람 요청이 더 있었던 세션이 5개 이상) 세션의 첫 사람 요청에 정리 에이전트(`orbit-mem:cleanup`)를 뒤에서 띄우라는 한 줄이 붙고, 정리가 끝난 뒤 처음 시작하는 세션에 지난 정리 결과 한 줄이 나온다. Claude Code의 플러그인 0.21.0 이상일 때만 붙고 Codex에는 붙지 않는다. `orbit-mem config set autoLearn false`로 끈다. 끄면 지시도 잠금도 없고, 아직 보이지 않은 지난 결과 줄만 한 번 나온다. 아래 「배우는 정리」 |
| `autoLearnPages` | 3 | 1~5 | 정리 한 번이 받는 재료의 쪽 수. 한 쪽은 40,000자까지이고 정리는 24시간에 한 번이라, 이 값이 정리가 하루에 읽는 양의 상한이다. 넘친 세션은 다음 정리가 먼저 읽는다 |
| `toolInputGate` | 켬 | true·false | 켜면 도구 직전 회상에서, 호스트가 도구 입력을 준 호출은 사용자 말 규칙이 아닌 기억(교훈·사실·결정, AI가 추론한 규칙)을 그 입력과 관련이 있을 때만 붙인다. 관련 있는지는 입력의 낱말이 그 기억에 얼마나 있는지(아래 `toolInputMinScore`)로 본다. 끄면 그 기억도 도구 이름만으로 판정한다 |
| `toolInputMinScore` | 0.5 | 0 초과 1 이하 | `toolInputGate`의 문턱: 도구 입력의 뜻 있는 낱말 가운데 그 기억에 있는 것의 비율이 이 이상이어야 한다. 드문 낱말일수록 무겁게 세고, 더 긴 낱말의 앞부분으로만 있으면 절반이다. 어느 칸에 있는지, 글이 얼마나 긴지, 몇 번 나오는지는 보지 않는다. 낱말의 드묾은 도구 조건이 달린 기억 안에서 세고, 그 안의 어느 기억에도 없는 낱말은 뺀다. 한 글자 영문·숫자 낱말(`-m`, `=1`)은 입력에서 뺀다 |
| `rankByScore` | 켬 | true·false | 켜면 점수를 0.05 칸으로 묶어 높은 칸의 기억이 앞선다. 사용자 말 출처는 점수에 `rankScoreMargin`을 더해 칸을 정한다. 끄면 늘 사용자 말 출처가 먼저이고 그다음이 점수다 |
| `rankScoreMargin` | 0.1 | 0 초과 1 이하 | `rankByScore`가 켜졌을 때 사용자 말 출처의 점수에 더하는 값. 재검토 지남과 장소가 같으면, 점수 차가 이 값 안인 AI 추론 기억은 사용자 말 기억 뒤에 온다 |
| `findStripParticles` | 꺼짐 | true·false | 켜면 `memory_find`의 `query`와 `queries` 표현마다, 낱말마다 조사·어미를 뗀 낱말을 원래 낱말 뒤에 더해 찾는다(「배포를」은 「배포를 배포」). 명사의 끝 글자를 조사로 잘못 떼면 엉뚱한 낱말이 더해져 순위가 나빠질 수 있다 |

`config set`이 받는 불리언 키(`autoLearn`·`metrics` 등)는 `true`·`false`(`strconv.ParseBool`이 읽는 `1`·`0`·`t`·`f`도 받는다)를 받고 그 밖의 값은 오류다.

순위 규칙은 요청 회상·위임 회상·도구 직전 회상이 모두 쓴다. `rankByScore`가 켜져 있으면 차례는 이렇다. (1) 점수를 0.05 칸으로 묶어 높은 칸이 앞선다. 사용자 말 출처의 기억은 점수에 `rankScoreMargin`을 더해 칸을 정한다. (2) 같은 칸에서는 재검토 후보가 뒤로 간다. (3) 그다음은 이 장소의 기억이 전역 기억보다 앞선다. (4) 그다음은 사용자 말 출처가 AI 추론보다 앞선다. (5) 그다음은 점수가 높은 쪽이다. 그래서 재검토 지남과 장소가 같으면, 점수 차가 `rankScoreMargin` 안일 때는 사용자 말 기억이 앞서고 `rankScoreMargin`에 0.05를 더한 값 이상일 때는 점수가 높은 쪽이 앞선다. 그 사이는 점수가 걸리는 칸에 따라 다르다. `rankByScore`를 끄면 사용자 말 출처가 먼저이고 그다음이 점수이며, 둘 다 같으면 재검토 후보가 뒤로 간다. 도구 직전 회상에서는 그 앞에서 사용자 말 규칙이 다른 기억보다 먼저라 점수에 밀리지 않는다. 도구 입력이 없는 호출은 점수가 없어, 기본값에서는 사용자 말 출처가 먼저인 순서가 된다. 입력 조건이 달린 트리거(`Bash(git commit)`)는 이 스위치와 관계없이 늘 입력 조건을 지킨다.

### 뜻이 없어진 값

받기만 하고 효과가 없다. 오류는 아니다(단, `--rules`의 잘못된 값은 사용법 오류다).

- `--rules brief\|full`(`inject`·`why`): 규칙의 짧은 꼴이 없어졌다.

## 얇은 CLI의 출력

`search`·`show`·`list`·`edit`·`stale`·`activity`·`import`는 MCP 도구와 같은 함수를 부른다(`forget`은 기억 저장소의 지우기를 직접 부르고, 지운 기억 id를 `--json`이면 `{forgotten, touched}`로 낸다). stdout이 터미널이면 사람이 읽는 표·글을, 파이프나 파일이면 JSON(도구 응답과 같은 구조)을 낸다. `--json`이면 언제나 JSON이다. 이 명령은 AI 도구 사용 사건(`tool.*`)으로 세지 않는다.

들여오기 규칙(`import`): 줄마다 기억 하나를 읽어 같은 id·종류·범위·상태·제목·본문·태그·시각·출처·나온 날로 넣고(0.22까지의 옛 상태는 스키마 8과 같은 표로 읽는다), 판 이력에 `import`(사유 `import: <파일 이름>`) 한 줄을 남긴다. 이미 있는 id(옛 지식 저장소의 id가 같은 것 포함)는 그대로 두고 `exists`로, 지운 기억(`forgotten`에 있는 id나 옛 지식 저장소의 id)은 되살리지 않고 `forgotten`으로, 같은 종류·범위·제목의 치우지 않은 기억이 있으면 `duplicate`로, 깨진 줄이나 틀린 값은 `invalid`로 건너뛰고 줄 번호와 함께 알린다. 같은 주제 자리에 현재값이 둘이 되면 나중에 바뀐 쪽이 남고 다른 쪽은 대체되며, 원장 한 줄이 남는다. 대체된 쪽이 상시 핵심이었으면 남은 쪽이 그 자리를 잇고, 한도나 출처 때문에 잇지 못하면 결과가 그 기억과 까닭을 알린다(`--json`은 `pinDropped`). 양쪽 기억이 다 있게 된 연결은 다시 잇는다. 쓰기 전에 `backups/before-import-*.sqlite` 사본을 만든다. `--dry-run`은 쓰지 않고 결과만 보인다.

## 활동 기록

순수 Claude Code·Codex 세션은 작업 현황 없이 활동 기록만 남긴다: 언제·어느 호스트·어느 프로젝트에서 무엇을 요청했는지다. `memory.db`의 `activity` 표(스키마 버전 `user_version` 3부터, 지금 8)에 세션 하나가 한 줄이다.

| 칸 | 뜻 |
| --- | --- |
| `host`, `session` | 기본키. 호스트(`claude`·`codex`)와 세션 id |
| `project_scope`, `project_label`, `cwd` | 프로젝트 범위(`project:<키>`)·이름·작업 디렉터리 |
| `launcher` | `human`(훅), `host`(호스트 계약을 거친 `orbit-mem host`·`inject`·`tool`: 누가 띄웠는지는 모른다). 끝난 배우는 정리가 남기는 줄(세션 `learn-<정리 id>`)은 `learn`이다(아래 「배우는 정리」). 0.17.0 전에 남은 줄에는 다른 값이 있을 수 있다 |
| `parent` | 세션을 띄운 쪽이 준 `ORBIT_PARENT` |
| `started_at`, `last_at`, `ended_at` | 시작·마지막 활동·끝 시각(Unix ms). 다시 시작(resume·clear·compact)하면 끝 시각이 지워진다 |
| `prompts`, `first_prompt`, `last_prompt` | 요청 수, 첫·마지막 요청 글(비밀값을 가리고 공백을 접어 300자까지) |

- `session-start`가 줄을 만들고(있으면 다시 연다), `prompt`가 요청 수·시각·글을, `session-end`가 끝 시각을 남긴다. 시작 훅을 놓쳐도 첫 요청이나 끝이 줄을 만든다.
- 기억 DB가 없으면(설치 전) 훅은 아무것도 만들지 않는다.

찾기(`activity_find`·`orbit-mem activity`)는 이 표를 출처(`source`: `activity`)를 붙여 마지막 활동 최신순으로 준다. 옛 작업 기록 `work.db`는 0.17.0부터 읽지 않는다.

## MCP 도구

`orbit-mem mcp`(서버 이름 `orbit-mem`, 응답 글은 AI가 읽으므로 한국어). 도구는 9개다: 기억 도구 5개(`memory_find`·`memory_get`·`memory_save`·`memory_update`·`memory_revert`), 활동 기록 `activity_find`, 정리 에이전트 전용 학습 도구 3개(`memory_learn_material`·`memory_learn_report`·`memory_learn_done`). 영구 삭제 도구는 없다. 서버 안내(`instructions`)는 1,200자(룬) 이하다.

- `memory_find`: 찾는 말은 `query`이고, 같은 것을 찾는 다른 표현은 `queries`로 함께 준다(빈 것을 빼고 8개 이하, 각 200자 이하, 넘으면 도구 오류). `query` 없이 `queries`만 줘도 되고, 둘 다 비우면 최근 것부터 보인다. 점수는 아래 「찾기 점수」를 따른다. 결과는 기본이 색인 꼴(`detail: "index"`: 건마다 `id`·`kind`·`state`·`appliesTo`·`title`)이고 `limit`은 기본 8건(최대 30)이다. `detail: "summary"`면 본문 앞 200자(`summary`)·`tags`·`pinned`가 더해진다. `states`는 기본이 `current`이고 `superseded`·`removed`를 주면 지난 값도 나온다(옛 이름 `candidate`·`confirmed`·`stale`·`hidden`도 읽는다). 지난 값의 줄에는 `note`(「폐기됨」·「만료됨」·「옛 버전」)가 붙고, 재검토 후보는 `note`가 「재검토 후보」다. 열린 어긋남이 있으면 `conflict`가 온다. 서버에 아직 보내지 않은 기억에는 `unsent: true`가, 갈라진 기억에는 `split`(「갈라짐: 다른 글이 있음」)이 붙는다.
- `memory_get`: `ids`(1~20개), 본문은 기본 2,000자까지(자르면 끝에 「… (전문은 full: true)」), 출처는 최근 2개, `links`는 「제목 — id」 줄 최대 5개다. `full: true`면 본문 전문과 출처·`links` 전부, `aliases`를 준다. `history: true`면 판 목록(판 번호·변경 id)을 준다. 현재 값이 아닌 기억에는 `notice`가 붙는다. 서버에 아직 보내지 않았으면 `unsent: true`다. 갈라진 기억에는 `split`이 온다: `current`는 지금 글의 때(`at`)와 쓴 곳(`from`)이고, `others`는 밀린 글(3개까지)이다. 믿을 수 없거나 누가 썼는지 알 수 없는 글에는 `trust`와 `note`가 붙는다.
- `memory_save`: `kind`·`title`·`body`·`source`와 `topic`·`appliesTo`·`supersedes`·`links`·`tags`·`tools`·`aliases`·`retention`·`ttlDays`·`reviewAfterDays`·`idempotencyKey`·`pin`을 받는다. 새 기억이면 `aliases`에 제목·본문에 없는 다른 말 4~6개를 적으라고 도구 설명과 서버 안내가 알린다(없어도 저장한다). 확인 요청 없이 바로 적용하고 `changeId`, `superseded`(대체한 id), `warnings`(서버가 정한 주제·적용 대상), `near`(비슷한 현재 기억)를 답한다. 사용자 말 여럿은 `source.excerpts`(20개 이하)다.
- `memory_update`: `id`, `expectedVersion`(주면 다를 때 거절), `action`(`edit` 기본·`remove`·`restore`(`version` 필요)·`reviewed`·`pin`·`unpin`), 고칠 칸(`kind`·`title`·`body`·`tags`·`appliesTo`·`tools`·`aliases`), `link`·`unlink`(`edit`·`remove`와만), `reason`. 응답에 `changeId`가 있다.
- `memory_revert`: `change`(저장·고침의 `changeId`) 또는 `session`.
- 서버에 닿지 않아 이 컴퓨터에 적어 둔 저장·고침·되돌리기의 답에는 `unsent`(아직 서버에 없다는 글)가 붙는다. 같은 것을 다시 저장하거나 고치지 말라고 알린다([서버에 닿지 않을 때](docs/server.md#서버에-닿지-않을-때)).
- 쓰는 쪽(actor)은 도구 인자가 아니라 서버가 정한다: `--actor`, 없으면 환경 `ORBIT_ACTOR`, 기본 `ai`.
- 활동 기록: `activity_find` — 입력 `query`·`host`·`project`(비우면 이 프로젝트, `all`이면 전부, 아니면 프로젝트 디렉터리 절대경로)·`since`(`YYYY-MM-DD`, RFC 3339, `7d`·`12h`)·`limit`(기본 20, 최대 100). 출력 `{"items":[{source, host, session, project, projectScope, cwd, launcher, parent, startedAt, lastAt, endedAt, prompts, firstPrompt, lastPrompt, summary?}]}`.
- 학습 도구 3개는 정리 에이전트 전용이다(아래 「배우는 정리」). 셋 다 잠금 표(`ticket`)가 있어야 하고, 표가 없거나 만료됐으면 오류다. 이미 끝낸 표는 `memory_learn_material`·`memory_learn_report`에서 오류이고, `memory_learn_done`은 `already: true`로 답한다(재료를 받은 적 없는 표만 오류). 입력은 `memory_learn_material`이 `{ticket, page?}`(쪽은 1부터), `memory_learn_done`이 `{ticket}`, `memory_learn_report`가 `{ticket, items}`다. `orbit-mem tool`·`host call`에는 들지 않는다.
- 읽기 다리: `memory_find`는 최근 30일에 바뀐 Claude auto memory 파일을 `h-` id, 출처 `host_memory`로 함께 보이고 `memory_get`이 그 파일의 지금 본문을 준다. `queries`를 주면 파일은 표현마다 찾아 앞 표현의 것부터 겹치지 않게 합친다. `query`든 `queries`든 글자·숫자가 없는 말로는 파일을 찾지 않는다. 파일은 색인 표에만 두고 기억 행·내보내기·주입에 섞지 않으며 고치거나 지우지 않는다. 비밀값·위협 문구·보이지 않는 글자가 든 파일과 256KiB를 넘는 파일은 색인하지 않고 `doctor`가 알린다. 폴더를 못 맞춘 파일은 `scope: all`로만 나온다. 색인은 최근 500개까지이고 세션 시작 때(마지막 훑기가 6시간 넘었을 때)와 하루 정리가 다시 훑는다.

## 적용 대상·제품 지도·상시 핵심

- 적용 대상(`appliesTo`): `user`(모든 일), `product:<이름>`(한 제품), `product:?`(폴더에 묶음: 그 폴더와 그 아래에서 회상), `repo:<키>`(한 저장소). DB의 `scope` 열은 그대로 `global`(= user)·`project:<키>`(= repo)이고 `product:<이름>`·`product:?`가 더해졌다(`product:?`의 폴더는 `project` 열). 도구의 기억 JSON에는 `appliesTo`가 붙는다.
- 기준 폴더는 세션을 시작한 폴더다(훅 입력 `cwd`, MCP 서버 폴더). 범위 키는 원격이 있으면 원격 키, 원격이 없는 저장소는 주 저장소 경로(worktree가 함께 쓴다), git 밖이면 그 폴더다. 폴더와 그 위에 `.git`도 `HEAD`도 없고 `GIT_DIR`·`GIT_CONFIG_*` 같은 git 위치·설정 환경 변수도 없으면 git을 부르지 않고 그 폴더를 키로 쓴다. 한 세션의 요청·도구·서브에이전트 훅과 `host call`은 같은 폴더면 그 세션의 활동 줄에 마지막으로 기록된 판정(세션 시작, 또는 그 뒤 다시 판정한 요청 훅)의 키를 git 없이 다시 쓴다(세션 중 `git init`·원격 추가는 다음 세션 시작부터 반영된다). 다만 키가 폴더 자체인 저장소(원격 없는 저장소의 최상위 등)에서는 활동 줄만으로 git 안인지 알 수 없어 `host call`이 git에 다시 묻는다. git이 답하지 못한 판정(git을 띄우지 못함·시간 초과·신호나 뜻밖의 종료 코드로 끝남, 저장소인데 원격 설정을 읽지 못함)은 활동 줄에 남기지 않아 다음 훅이 git에 다시 묻는다. 활동 줄에 프로젝트가 없는 채로 끝나는 세션은 끝이 판정해 채운다.
- 규칙(`kind=rule`)은 `appliesTo`를 주는 것이 좋다(사람의 일하는 방식은 대개 `user`). 비워도 저장하며 `warnings`로 알린다. `appliesTo`를 비우면 그 폴더의 제품 → 여러 제품 폴더면 제목·본문에 이름이 하나 나온 제품 → 그 저장소 → git 밖이면 그 폴더(`product:?`, `warnings`에 「폴더에 묶음」) 순이다. 임시 폴더(`/tmp`·`$TMPDIR` 아래)는 `product:?`와 「임시 폴더」 경고다. `user`면 「모든 일에 적용」 경고와 지금 user 핵심 길이를, 제품 지도에 없는 제품이면 그 경고를 싣는다. 옛 입력 `scope`(`global`·`project`)는 0.14.x 동안 별칭으로 받고 경고한다(`appliesTo`와 다르면 거절).
- 제품 지도: `config.json`의 `products`(손으로 고친다).

  ```json
  "products": {
    "acme-app": {
      "match": ["github.com/acme/app", "~/work/acme/prototypes/app-*", "~/work/acme"],
      "names": ["Acme 앱"]
    }
  }
  ```

  `match` 한 줄은 git 원격 키(정규화한 `host/owner/repo`)이거나 `/`·`~`로 시작하는 폴더(글롭 `*`·`?`·`[…]` 가능, 그 폴더와 그 아래)다. git 원격이 있는 저장소는 원격 키로 찾는다. 맞은 줄 중 가장 구체적인 것(원격 키, 그다음 경로 마디가 많은 폴더)이 이기고, 같은 구체성에 제품이 둘 이상이면 그 폴더는 여러 제품 폴더다(상위 폴더 `~/work/acme`을 여러 제품에 적는 식). `names`는 요청 글에서 그 제품을 가리키는 말이다. `orbit-mem place`로 확인한다.
- 보이는 곳: `user`는 어디서나, `product:<이름>`은 그 제품의 폴더와 그 제품을 포함한 여러 제품 폴더, `repo:<키>`와 `product:?`는 그 저장소·폴더와 그 아래 모든 폴더·저장소(폴더 계층 상속: 세션 폴더에서 홈 바로 아래까지 올라가며 상위 폴더의 기억을 모두 가져온다). 세션 시작·요청 회상·도구 직전·`memory_find`(`here`)가 같은 판정을 쓴다. 요청 회상은 이 폴더의 제품(여러 제품 폴더면 요청 글에 이름이 나온 제품)의 기억을 사용자 공통보다 앞에 둔다.
- 상시 핵심(`pinned` 열): 현재 `user`·`product:<이름>` 기억만 오른다(`memory_save` `pin`, `memory_update` action `pin`·`unpin`, 판 이력 `pin`·`unpin`). 믿을 수 없는 출처의 기억은 올릴 수 없다. 한도는 세션 시작에 들어가는 꼴(`- 제목 (id)` 줄과 본문)로 user 3,000자, 제품마다 2,000자다. 넘으면 자르지 않고 거절하며 그 층의 지금 핵심(id·제목·글자 수)과 합계를 돌려준다. `memory_save pin`이 넘치면 아무것도 저장하지 않는다. 핵심 기억을 대체한 새 판은 한도 안이면 핵심을 이어받고, 넘치면 `warnings`에 「상시 핵심에서 빠짐」을 싣는다.
- 세션 시작 순서: user 핵심 → 이 폴더가 한 제품이면 그 제품 핵심(여러 제품 폴더는 넣지 않는다) → 「먼저 찾는 곳」 줄과 꼬리 줄 → 알림 줄. 합계 6,000자 이하. 핵심 밖 기억(상위 폴더에서 물려받은 것 포함)은 요청 회상·도구 직전·`memory_find`로만 들어온다.
- 처음 핵심 뽑기: `orbit-mem core --suggest [--scope user|product:<이름>] [--json]`이 층마다 한도 안에서 늘 지킬 현재 기억을 고른다(교정×3 + 어김×3 + 따름 + 사용자 말 2 순, 분야·도구 트리거·한도의 3분의 1을 넘는 것 제외). 아무것도 바꾸지 않는다. 틀린 것을 빼고 `orbit-mem core --pin <id,…>`로 올린다. 사용자 말 인용(`--quote`)은 필요 없고, 주면 그 말이 출처로 남는다. 내리기는 `memory_update action=unpin`.

## 보존 등급·재검토일·주제·저장 거부

- 보존 등급(`retention`): `volatile`(1~7일, 기본 7일. 기한이 지나면 회상에서 빠지고 하루 정리가 치운다), 보통(기본), `durable`. 재검토일(마지막 확인 + 주기)은 휘발이 아니면 어느 등급에나 있고, 주기는 기본 90일이며 `reviewAfterDays`(최대 3,650일)로 바꾼다. 휘발은 `reviewAfterDays`를 줄 때만 재검토일이 있다. 사용자 말 출처도 사람의 저장도 아닌 저장이 365일을 넘는 주기를 주면 365일로 줄이고 `warnings`로 알린다. `volatile`은 같은 주제를 대체하지 않고 기한 동안 함께 회상된다.
- 재검토 후보: 재검토일이 지난 기억, 곧 마지막 확인 뒤 90일(주기를 바꿨으면 그 일수)이 지난 보통 기억도 「재검토 후보」로 표시된다. 회상 줄(`· 재검토 후보`)·세션 시작의 개수 줄·`memory_find`의 `note`·`memory_get`의 `review`·`orbit-mem audit`이 보인다. 상태는 그대로이며 지우지 않는다. 주기를 정하지 않았거나 90일 이상인 기억은 빼지 않고 회상 순위에서만 뒤로 간다(위 「도구 입력 문과 순위」). `memory_find`의 차례는 바꾸지 않는다. 확인으로 세는 것은 만들기, 고침, 다시 저장, `memory_update` action `reviewed`(누구나)다. 조회·회상과, 정리 에이전트가 주제나 태그만 바꾸는 것(`topic`, 주제와 태그만 바꾸는 `edit`)은 확인이 아니다.
- 확인 전까지 넣지 않는 기억: 저장할 때 `reviewAfterDays`를 90일보다 짧게 정한 기억은 「곧 틀려질 수 있다」는 뜻이라, 재검토일부터 확인할 때까지 자동으로 문맥에 넣지 않는다. 상시 핵심에 고정한 것도 같다. 휘발 기억은 주기를 정했어도 해당하지 않는다: 자기 만료(7일 이내)가 끝낸다. 세션 시작 묶음(상시 핵심·「바뀐 것」·어긋남 줄 포함), 요청 회상(확실한 줄·후보 줄·분야 줄의 개수), 세션 중 바뀐 것 줄, 도구 직전, 서브에이전트 시작, 훅이 없는 호스트의 `orbit-mem inject`와 호스트 계약이 모두 그렇고, 빠진 자리는 다음 기억이 채운다. `memory_find`·`memory_get`·`orbit-mem search`·감사 목록·내보내기에는 그대로 나온다. 세션 시작의 개수 줄은 이런 기억도 세고 몇 건을 넣지 않는지 말하며, `orbit-mem why`는 이 까닭을 알린다. 이미 고정된 세션 묶음은 이것만으로 다시 만들지 않고 다음 묶음부터 뺀다. 확인하면 재검토일이 밀려 바로 다시 넣는다. 확인은 `reviewed`, 제목이나 본문의 고침, 다시 저장, 판 되살리기뿐이다: 별칭·태그·주제·도구·연결·고정·적용 대상만 바꾸는 것은 누가 하든(하루 정리와 배우는 정리 포함) 재검토일을 두어 계속 넣지 않는다. 「바뀐 것」 덩이는 이런 기억의 변경을 글 없이 건수와 변경 id(3개까지)로 알린다. `memory_update`의 `edit`·`reviewed`는 `reviewAfterDays`(1~3,650, 사용자 말이 아닌 고침은 365를 넘으면 365)로 그때부터의 주기를 바꾸고, 되돌리기는 앞 주기를 되살린다. 다시 저장(본문이 같아 판이 늘지 않는 것 포함)이나 배우는 정리를 되돌리면 그 전에 빠져 있던 기억은 다시 빠진다. 그 뒤에 따로 확인한 것은 남는다. 빠진 기억의 주기만 바꾸는 `edit`는 재검토일을 두며, 90일 이상으로 바꾸려면 `reviewed`로 확인한다. 90일보다 짧은 주기로 저장하거나 `memory_update`로 정하면 응답의 `warnings`가 며칠 뒤부터 넣지 않는지 알리고, 고친 뒤에도 빠진 채면 아직 넣지 않으며 `action=reviewed`로 확인한다고 알린다. 세션 시작의 개수 줄은 넣지 않는 기억의 id를 3개까지 말한다. 합치기 제안으로 만들거나 덮어쓴 기억은 합친 기억들 가운데 가장 짧은 주기를 잇는다.
- 주제(`topic`): 같은 적용 대상·같은 종류 무리(규칙·결정은 한 무리, 사실과 교훈은 각각)·같은 주제의 현재 기억은 하나다. 믿을 수 없는 출처의 기억은 이 자리를 차지하지 않고 함께 남는다. 날이 지난 휘발 기억은 현재값이 아니다.
- 저장 때 대체: 같은 자리에 새 기억을 저장하면 옛 현재값이 `superseded`가 되고 새 기억을 가리킨다. 출처 종류는 대체를 막지 않는다. `supersedes: [id…]`는 범위·주제가 다른 옛 판도 같은 트랜잭션에서 대체한다. `topic`을 비우면 서버가 제목에서 새 주제를 만들어 저장하고 아무것도 대체하지 않으며 `warnings`로 알린다. 규칙에 `appliesTo`가 비면 폴더 기준 범위로 저장하고 알린다. 믿을 수 없는 출처의 기억은 믿을 수 있는 기억을 대체하지 못하고 「외부 출처」 표시로 함께 찾힌다. `volatile`은 같은 주제를 대체하지 않는다. 응답의 `superseded`·`conflicts`가 한 일을 알린다.
- 찾기 점수: `memory_find`·`orbit-mem search`의 질의는 SQLite FTS5 색인(`memory_index`·`memory_fts`, 스키마 판 5부터)로 후보를 찾고, 점수는 Go가 매긴다. 바탕은 키워드 점수(0~1)다: 질의 낱말마다 기억이 그 낱말을 얼마나 담았는지(0~1)를 구해, 드문 낱말일수록 무겁게 평균한다. 낱말 하나의 값은 제목 > 주제·태그 > 본문 순으로 무겁고, 여러 번 나올수록 오르되 점점 덜 오르며, 글이 긴 칸에서는 낮아진다(BM25F 꼴. 별칭은 따로 센다: 아래 「별칭」). 영문·숫자 낱말과 한 글자 낱말은 더 긴 낱말의 앞부분에도 맞지만 절반 이하로 친다. `memory_find`와 `orbit-mem search`는 표현(`query`와 `queries`의 말 하나하나. 빈 것과 정규화해 같은 것은 뺀다)마다 키워드 점수에 단어 유사도의 0.5배와 용어 사전으로 넓힌 단어의 키워드 점수의 0.25배를 더하고, 표현이 여럿이면 그 평균을 낸다(어느 표현에 맞지 않은 기억은 그 표현의 몫이 0이다). 단어 유사도는 조사·어미를 뗀 단어로 표현과 기억(제목·주제·태그·별칭·본문)을 견준 TF-IDF 코사인(0~1)이다. 순서만 바꾸고 새 후보를 만들지 않으므로, 후보는 어느 표현의 키워드나 사전으로 맞은 기억이다. 단어를 나눈 결과는 프로세스 안에만 담고 DB와 파일에 남기지 않는다. 용어 사전은 `internal/memory/synonyms-ko-en.txt`(한국어·영어 용어, 실행 파일에 담긴다)이고, 표현의 단어가 든 묶음의 다른 말(표현마다 최대 60개)로 별도 질의를 만든다. 더한 점수는 1을 넘을 수 있고 한 번의 찾기 안에서 순서를 정하는 데만 쓴다. 요청 회상·위임 회상·도구 직전 회상과 저장 때 비슷한 기억의 후보 찾기, 이 넷에는 단어 유사도와 용어 사전을 더하지 않는다(「회상 문턱」의 「찾기 점수」는 키워드 점수이고, 도구 직전의 `toolInputGate`는 점수가 아니라 맞은 비율을 본다). `memory_find`의 차례는 점수를 0.05 칸으로 묶어 높은 칸이 먼저이고, 같은 칸에서는 지금 값, 이 장소의 기억, 점수 순이다(FTS5 `bm25()`는 기억이 한두 건일 때 점수가 무너져 쓰지 않는다). 한·중·일 글은 두 글자 바이그램으로 쪼개 색인한다. 색인은 기억을 쓰는 같은 트랜잭션에서 맞추고, 기억을 지울 때도 같은 트랜잭션에서 색인·FTS 줄을 지운다. 옛 실행 파일이 판 5 DB에 쓴 기억은 색인에 없는 「늦은 줄」이다: `memories`의 트리거 두 개(`memory_index_late_insert`·`memory_index_late_update`)가 넣거나 고친 기억 id를 늦은 표시 표 `memory_index_late`에 남기고, 검색은 표시된 기억만 지금 글로 훑어 함께 찾는다. 쓰기 호출이 한 번에 최대 200개씩, `orbit-mem migrate`·`install`·`backup restore`가 전부 채운다. 판 4 → 5 이전은 표를 만들고 전부 채우고, 표시 표가 없던 판 5 DB는 쓰기 열기가 전체 검사로 표시를 채운다. 그래서 늦은 줄이 없으면 쓰기·검색 비용이 기억 수와 거의 무관하다. 표시 없이 색인이 깨진 기억(색인 줄이나 FTS 줄이 지워짐)은 검색이 같은 읽기 트랜잭션에서 기억·색인·FTS 줄 수를 견주어(개수 비교 보호 장치) 어긋나면 그 검색만 전체를 훑어 맞춘다. 수가 그대로인 깨짐(표시 없이 색인 시각만 어긋남, 빠진 줄과 남는 줄이 같은 수)은 검색이 놓칠 수 있다. 깨진 색인은 `doctor`가 `index-broken`으로 알리고 `orbit-mem migrate --reindex`가 고친다. 기억 없는 색인 줄이나 색인 줄 없는 FTS 줄(고아 줄)은 `orbit-mem migrate`로는 지워지지 않는다(채우기는 늦은 줄만 채운다). 색인을 모두 다시 만드는 `--reindex`만 고치므로 `index-broken`의 고칠 명령이 `--reindex`다. 훅·읽기 op·`doctor`는 채우지 않는다(`doctor`는 늦은 줄을 `index-stale`로 알릴 뿐이다).
- 검색 모델 확장팩이 켜져 있으면 `memory_find`(현재 값만 찾을 때)와 요청 회상은 여기에 벡터 점수를 합친다(위 「검색 모델 확장팩」). 이때는 키워드나 사전으로 맞지 않은 기억도 벡터 점수가 후보 기준 이상이면 후보가 된다.
- 저장 때 비슷한 기억(`near`): 저장은 막지 않는다. 같은 범위에 비슷함 점수 `saveNearMin`(기본 0.22, `orbit-mem config set saveNearMin 0.3`) 이상인 기억이 있으면 `near` 한 줄에 id·제목·주제를 점수 순으로 3개까지 붙인다. 비슷함은 두 기억의 낱말(제목·주제·태그·본문, 조사·어미를 뗀 것)이 서로를 덮는 비율의 기하 평균이다. 같은 주장이면 호출한 AI가 `memory_update`로 하나만 남기거나 그 `topic`·`supersedes`로 다시 저장한다. `idempotencyKey`를 주면 같은 키로 다시 불러도 한 번만 적용한다.
- 출처 등급(`sources[].trust`): `owner`(사용자 본인 말)·`agent`(호스트 AI가 배운 것)·`untrusted`(웹·도구 출력·남의 글·로그)·`system`(자동화). 통로가 상한을 정한다: MCP·호스트(`orbit-mem tool`)로 저장한 출처는 `agent`까지이고, `sources[].trust`로 낮출 수만 있다(올리지 못한다). `quote` 출처는 `owner`다. 기억의 등급은 출처 가운데 가장 높은 것이다. 출처가 `untrusted`·`system`뿐인 기억은 상시 핵심에 오르지 못하고 `owner`·`agent` 기억을 대체하거나 고쳐 쓰지 못하며 「외부 출처」 표시가 붙는다. 회상 줄의 「사용자 말」·「AI 추론」은 이 등급으로 가른다.
- 주장 하나: `memory_save`·`memory_update`에서 규칙·결정 본문이 1,000자를 넘으면 나눠 저장하라고 거절한다. 본문은 어느 종류든 32KB까지이고, 저장과 본문을 바꾸는 고침이 같은 한도를 지킨다.
- 별칭(`aliases`): `memory_save`·`memory_update`가 받는 찾기용 다른 말·표기. 10개 이하, 각 50자 이하이고 넘으면 자르지 않고 거절한다(비밀값이 든 것도 거절). 새 기억의 별칭은 저장하는 AI(`memory_save`)와 정리 에이전트(`add`·`supersede`)가 적는다. 주제·태그와 같은 색인 칸에 들어가지만 키워드 점수에서는 따로 센다: 비중이 0.5(제목 3, 주제·태그 2, 본문 0.75)이고, 같은 낱말이 여러 별칭에 있어도 한 번이며, 길이에 넣지 않는다. `memory_find`의 단어 유사도는 별칭도 기억 글로 본다. 별칭은 찾는 데만 쓰이고, 본문 글자 한도에 세지 않으며 회상 줄에는 실리지 않는다. `memory_update`는 목록을 통째로 바꾸고(빈 목록이면 비운다), 지금 값은 `memory_get`의 `full: true`가 `aliases`로 보인다. 기억이 다른 기억으로 대체되면 새 기억이 옛 기억의 별칭으로도 찾힌다. 별칭을 써 넣는 것이 아니라 찾을 때 읽으므로, 대체를 되돌리거나 옛 기억을 영구 삭제하면 함께 사라지고 `memory_get`·내보내기의 별칭 목록에는 나오지 않는다. 대체가 이어지면 끝의 현재 기억이 모두 받는다. 이어받는 것은 질의(도구 직전 회상은 그 도구 입력)의 낱말에 맞는 별칭뿐이고 개수 한도는 없으며, 같은 낱말은 한 번만 센다. 믿을 수 없는 출처가 하나라도 있는 옛 기억의 별칭은 믿을 만한 새 기억에 잇지 않으며, 치운 기억의 별칭과 입구 검사에 걸리는 별칭도 잇지 않는다. 비중은 자신의 별칭과 같고, 단어 유사도는 이어받은 별칭을 보지 않는다.
- 같은 제목 다시 저장: 같은 종류·범위·제목의 현재 기억이 있으면 새 기억을 만들지 않고 출처를 더한다. 본문이 다르면 그 기억의 새 판이 되고, 정규화한 본문이 같으면 판을 올리지 않는다. 믿을 수 없는 출처뿐이던 기억에 믿을 수 있는 출처가 붙으면 본문이 같아도 새 버전이 되고, 새로 저장한 기억처럼 주제의 자리를 얻어 그 자리의 옛 기억을 대체한다. 저장이 그 주제를 말하지 않았으면 `warnings`가 그 주제와 대체한 기억을 알린다. 태그·주제·도구 트리거·별칭·보존 등급·`ttlDays`·`reviewAfterDays`는 바뀌지 않으며 다르면 `warnings`가 「바뀌지 않은 칸」으로 알린다.
- 도구 트리거(`tools`): 도구 이름(`mcp__docs__write_page`)이나 `*`로 끝나는 접두(`mcp__docs__*`), 10개까지. `memory_save`·`memory_update`가 받는다. 이름 뒤 괄호에 입력 조건을 달 수 있다: `Bash(git commit)`·`Edit(package.json)`은 도구 입력(Bash는 명령, Edit·Read·Write는 `file_path`, 그 밖의 도구는 입력의 문자열 값)에 그 낱말이 있을 때만 걸린다. 입력을 `;`·`&`·`|`·줄바꿈으로 나눈 명령 조각 하나 안에서, 조건의 낱말이 같은 차례로 나오면 맞고 사이에 다른 낱말이 있어도 된다(`git commit`은 `git -C /w commit -m x`에 걸리고 `git commit-tree`·`git status; ls commit`에는 걸리지 않는다). 대소문자는 가리지 않는다. 접두(`*`) 이름에는 조건을 달 수 없고, 낱말이 없는 조건·`*`나 `;&|`가 든 조건·보이지 않는 글자가 든 조건은 저장할 때 거절된다. 같은 도구를 조건 없는 이름과 조건 달린 이름으로 함께 달면 조건 없는 쪽이 이겨 늘 걸린다. 입력을 넘기지 않는 호스트에서는 이름만으로 판정한다. 낱말을 나누는 규칙은 `contract/host/v1/README.md`의 「도구 입력」에 있다.
- 나이 감쇠: 요청 회상에서 관련도가 같으면 마지막으로 바뀌거나 다시 나온 지 30일 안 → 180일 안 → 그 뒤 순으로 앞에 둔다. 관련도가 먼저다.
- 회상 품질 고정 시험: `internal/inject/testdata/recall_fixtures.json`(모델 호출 없음). 회상 규칙을 바꾸면 이 묶음이 같은 답을 내는지 먼저 본다.
- 저장 거부(`memory_save`·`orbit-mem tool memory_save`): 비밀값, 원본 로그·스택 추적(세 줄 이상), 대화 전사(역할 표시 두 줄 이상), 모델을 향한 지시문(이전 지시 무시·시스템 프롬프트), 지금 일의 진행 상태(사용자 말 인용이 아닐 때)와 보이지 않는 글자·위협 문구가 든 글은 저장하지 않고 까닭을 돌려준다. 고침·복원·되돌리기·정리 보고도 같은 검사를 거친다. 저장과 고침은 적용 대상(저장소·제품 이름·폴더 경로)에 든 비밀값도 거절한다. `sk-`로 시작하지만 낱말로 된 폴더·저장소 이름은 거절하지 않는다. 「3주 뒤」·「내일」·「in 3 weeks」 같은 상대 시간은 제목·본문에서 날짜로 바꾸고 `rewrites`로 알린다. 「배포 3일 전」처럼 사건에서 센 말일 수 있는 것은 바꾸지 않고 `rewrites`에 「바꾸지 않음(사건 기준)」으로 알린다. 규칙(일하는 방식)은 아예 바꾸지 않는다(제목이 날마다 바뀌면 다시 저장한 같은 규칙이 한 제목으로 모이지 않는다). 붙여 쓴 「지난주」·「다음달」은 뒤에 말이 이어져도 바꾼다. 띄어 쓴 「지난 주」·「다음 달」은 뒤에 붙은 말이 정해 둔 조사·어미 목록에 없으면 더 긴 낱말일 수 있어(「지난 주입」·「다음 주소」) 바꾸지 않고 `rewrites`에 「바꾸지 않음」으로 알린다. 목록이 모든 어미를 담지는 않는다. 「3주 뒤」 같은 기간 표현은 「3개월 전체」·「2년 전통」처럼 정해 둔 긴 낱말 앞에서만 그대로 둔다. 「어제」·「내일」 같은 날 낱말과 「작년」·「내년」 같은 해 낱말은 뒤에 말을 붙여 써도 바꾸고, 「오늘날」·「그제야」처럼 정해 둔 낱말만 그대로 둔다. 날짜 낱말 바로 앞에 날짜 낱말이 아닌 한글이 붙어 있으면 바꾸지 않는다(「안내일정」·「제작년도」·「그다음 주」). 출처 발췌와 그 발췌를 그대로 품은 부분은 그대로 둔다. 들여오기의 저장에는 적용하지 않는다.
- 스키마: `memories`에 `retention`·`review_days`·`review_at`·`expires_at`·`topic`·`tools`·`pinned` 열, `activity`에 `summary` 열, 표 `session_marks`(세션에 한 번만 알린 것)가 있다. 검색 색인은 판 5, 별칭과 근거 확인 칸은 판 6, 대화 기록 읽은 위치와 배우는 정리 표는 판 7, 상태 셋과 모든 변경을 담는 원장은 판 8이다. 배우는 정리가 세션마다 읽은 자리(`learn_reads`)와 보인 것의 기록(`learn_shown`)은 스키마 버전을 올리지 않고 더한 표라, 옛 실행 파일도 그 DB를 그대로 연다. 판이 오를 때는 `before-schema-*.sqlite` 사본을 먼저 남긴다(위 「설치」).

## 쓰기 규칙과 되돌리기

| 누가 | 추가·고침·대체·치움 | 영구 삭제 | 되돌리기 |
| --- | --- | --- | --- |
| 대화 중 AI(서브에이전트 포함) | 바로 | 못 함 | 바로 |
| 정리 에이전트 | 보고 항목으로 바로(아래 「배우는 정리」) | 못 함 | 못 함 |
| 하루 정리 | 휘발 만료, `product:?` 옮기기 | 못 함 | — |
| 사람(터미널) | 바로 | `orbit-mem forget` | 바로 |
| 믿을 수 없는 출처 | 표시를 달아 저장. 다른 기억 대체·상시 핵심 불가 | — | — |

- 모든 변경(저장·고침·대체·치움·복원·되돌리기·핵심 올림·내림·정리 보고·범위 옮김·제품 이름 바꾸기)은 원장 한 줄과 변경 id를 남긴다. 누가, 언제, 어느 세션·호스트인지와 바꾸기 전 판이 든다.
- `memory_revert(change)`(`orbit-mem revert <변경 id>`)는 그 변경이 바꾼 기억 모두를 바꾸기 전으로 돌린다. 대체는 옛 기억이 현재가 되고 새 기억은 대체됨이 되며 핵심 자리도 돌아온다. 그 뒤에 대상이 다시 바뀌었으면 아무것도 바꾸지 않고 거절하며 지금 판과 뒤의 변경 id를 보인다. 그 뒤에 다른 세션이 같은 글을 다시 저장한 기억도 그 세션이 함께 말한 것이라 거절하고 까닭을 보인다. 같은 세션이 다시 저장한 것은 되돌린다. 원하는 판은 `memory_update action=restore version`(`orbit-mem restore`)으로 되살린다.
- `memory_revert(session)`(`revert --session`)은 그 세션의 변경을 최신부터 모두 돌린다. 하나라도 못 하면 아무것도 하지 않는다. 다른 세션이 함께 말한 기억 때문이면 먼저 되돌릴 뒤의 변경과, 그 기억을 두고 차례로 하나씩 되돌릴 수 있는 다른 변경의 id를 보인다. 어느 세션에서든 이미 되돌린 변경은 그대로 두고, 그 세션이 되돌렸다가 다시 살린 변경은 함께 돌린다. 다른 세션이 다시 살린 변경이 있으면 뒤에 바뀐 것으로 보고 거절한다.
- 기억끼리의 연결은 되돌리지 않은 변경만 차례대로 적용한 상태가 된다. 어떤 차례로 되돌려도 결과가 같고, 그 뒤에 다른 세션이 잇거나 뗀 것은 그대로다.
- 되돌리기와 복원도 변경이라 다시 되돌릴 수 있다. 영구 삭제한 기억이 든 변경은 되돌릴 수 없다. 핵심 한도를 넘는 복원은 핵심 없이 복원하고 알린다.
- 어긋남 표시: 믿을 수 없는 출처의 저장이 믿을 수 있는 현재값과 같은 자리를 만나거나 그것을 `supersedes`로 지목하면 대체하지 않고 두 기억에 어긋남 표시를 남긴다. 표시가 열린 동안 옛 기억의 회상 줄 밑에 「※ 어긋나는 새 사실: 「제목」(id)」가 붙고 `memory_find`·`memory_get`에 `conflict` 칸이 붙는다. 사용자 말을 한쪽에 붙이거나 `audit dismiss`로 닫는다.
- 반복 교정: 교정 사건에 대상(`memory`·`skill`·`role`)을 둔다. 대상마다 교정이 나온 세션 수가 `correctionRepeatSessions`(기본 3, `config set`으로 1~30) 이상이면 감사 목록에 보이고, 스킬·역할이면 하네스 개선 후보다. 확인함을 누르면 그 뒤 교정만 다시 센다.
- 한계: actor는 서버·명령을 띄운 쪽이 정한다. 호스트 AI가 셸로 `orbit-mem edit`를 직접 부르면 사람으로 쓰인다(`forget`은 AI 에이전트의 셸에서 거절한다).

## 바뀐 것과 감사 목록

- 세션 시작의 「바뀐 것」: 이 호스트의 지난 사람 세션 시작 뒤 다른 세션·정리 에이전트가 바꾼 것 가운데, 사용자 말 출처 기억·상시 핵심의 변경과 정리 에이전트의 추가·대체를 「대체·고침·치움 + 제목(40자까지) — 변경 id」로 최대 5줄 보인다. 나머지는 「외 N건」이다. 사람의 터미널 명령과 하루 정리의 변경은 싣지 않는다. 끝에 「되돌리려면 말씀하세요」가 붙는다. 호스트마다 한 번씩만 보인다.
- 감사 목록(`orbit-mem audit`, `--days` 기본 14): AI·정리 에이전트의 변경 가운데 사용자 말 출처 기억과 상시 핵심에 닿은 것 위주이고, 그 밖의 변경도 원장(`orbit-mem ledger`)에는 남아 되돌릴 수 있다. 어긋남, 반복 교정, 재검토 후보(마지막 확인 뒤 90일이 지난 기억, 30개까지와 전체 수)도 보인다. `--json`의 `policy`는 `correctionRepeatSessions` 하나다.

## 배우는 정리

세션이 끝난 뒤의 대화를 읽어야 알 수 있는 일(사용자가 AI를 고친 말, 남길 사실, 중복·낡은 기억·주제 없는 기억)을 호스트가 띄운 정리 에이전트가 맡는다. orbit-mem은 이 정리에 모델을 부르지 않는다. 때를 판정해 세션에 한 줄을 붙이고, 에이전트에게 재료를 주고, 에이전트가 낸 결과를 검증해 적용한다.

서버에 연결한 컴퓨터에서는 다음이 더해진다.

- 기억을 모두 서버에 두어도 정리가 돈다. 서버에 두는 폴더의 세션도 읽는다. 읽기·쓰기 연결에서 서버에 두기로 고른 것이나 서버의 기억이 있으면, 마지막으로 받은 때가 10분 안이고 그 뒤로 끊김이 없어야 시작한다.
- 바꾸는 항목은 기억이 있는 곳(서버나 이 컴퓨터)에 적용한다. 새 기억은 고른 곳으로 간다. 서버로 가는 것은 더하거나 고친 글과 300자까지의 인용·메모다. 대화 기록은 보내지 않는다.
- 서버의 기억을 바꾼 것은 한 변경으로 남아 `memory_revert` 한 번으로 되돌린다. 이 컴퓨터의 기억도 바꿨으면 변경이 둘이다. 한도(기억 50개, 핵심에서 내리기 5개)는 두 곳을 합쳐 센다.
- 서버에 닿지 않으면 보낼 목록에 남았다가 나간다. `orbit-mem cloud waiting`에 「배우기 정리」로 보인다.
- 재료를 받은 뒤 다른 곳에서 바뀌거나 들여온 기억, 근거가 된 대화보다 나중에 쓴 글은 그 항목만 거절한다.
- 두 컴퓨터가 다르게 고친 글(갈라짐)은 첫 쪽에 3개까지 온다. 이 컴퓨터가 보낸 쓰기가 갈라졌으면 24시간과 세션 5개를 기다리지 않고 한 번 앞당겨 돈다. 밀린 글의 새 내용만 지금 글에 더하며, 지금 글의 값(수, 날짜, 주소, 경로 등)이 빠지거나 다른 값이 들어오면 거절한다. 새 기억에 밀린 글이 더 나중에 쓴 것이면 어긋나는 곳은 그 글이 새로 쓴 값을 따른다. 그때는 그 새 값이 빠지거나, 지금 글이 바꿔 없앤 옛 값이 돌아오거나, 두 글에 없는 값이 들어오면 거절한다. 같은 갈라짐은 세 번까지 다룬다. 믿을 수 없는 글과 공통 글을 찾지 못한 것은 합치지 않고 함께 보인다.
- 읽기 전용 연결의 정리는 서버의 기억을 고치지 않는다. 새 기억은 이 컴퓨터에 둔다.
- 자동 정리는 전처럼 Claude Code에서만 돈다. `autoLearn`을 끄면 합치기도 돌지 않는다.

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

- 정리할 때: 마지막 정리가 끝난 때가 없거나 24시간보다 오래됐고, 정리가 읽은 뒤에 요청이 더 있었던 사람 세션(지금의 10분 전까지 시작한 Claude Code 세션)이 5개 이상이며, 살아 있는 표가 없을 때다(서버에 연결한 컴퓨터의 갈라짐은 위처럼 앞당긴다). 새로 시작한 세션과 읽힌 뒤에 이어진 세션을 함께 센다. 훅은 대화 기록을 열 시간이 없어 활동 기록의 요청 수로 센다. 마지막 정리가 끝난 때는 끝낸 정리(`memory_learn_done`)의 끝낸 시각과, 재료를 받고 끝내지 않은 채 만료된 정리의 만료 시각(표를 잡은 때부터 2시간) 가운데 늦은 것이다. 그래서 에이전트가 `memory_learn_done`을 부르지 않아도 다음 정리는 24시간 뒤에야 잡힌다. 재료를 받지 않고 만료된 표(미실행)는 이 시각을 바꾸지 않는다. 그 정리가 이미 센 교정은 다시 세지 않고, 이미 바꾼 기억은 대상 검사(살아 있지 않음·이미 주제 있음·이미 이어짐)에 걸려 다시 바뀌지 않는다.
- 어디까지 읽었나: 세션마다 읽은 자리(그 시각까지 한 말은 읽었다)를 표 `learn_reads`에 적는다. 정리의 대상은 읽은 자리 뒤에 한 말이 있는 세션이고, 읽지 않은 말이 오래된 세션부터 준다. 재료를 주면 실은 데까지를 그 정리의 것으로 적어 두고, `memory_learn_done`이 읽은 자리로 확정한다. 끝내지 않은 정리가 받은 말은 다음 정리가 다시 읽는다. 정리 한 번은 표를 잡기 10분 전까지 한 말만 다루고, 그 뒤의 말은 다음 정리가 읽는다.
- 밀린 세션: 자리가 없어 못 읽은 세션은 다음 정리로 넘어간다. 그 세션을 읽을 수 있었던 정리가 14번 끝나도록 자리가 나지 않으면 더 기다리지 않는다. 날마다 돌면 14일이다. 날이 아니라 끝낸 정리의 수로 세므로, 몇 주 동안 정리가 없었어도 그 기간은 기다린 것으로 치지 않는다. 어디서부터 읽을지는 첫 재료를 준 때에 정해지고, 그 정리가 끝나지 않아도 바뀌지 않는다. 그때의 최근 7일이고, 읽은 자리를 적지 않던 버전에서 끝낸 정리가 있으면 최근 7일과 그 정리 뒤 가운데 더 앞선 때부터다.
- 정리가 읽은 양: 준 쪽 수(`pages`), 실은 세션 수(`sessions`), 읽지 않고 남은 세션 수(`left`), 14번의 정리를 기다리고 빠진 세션 수(`aged`)는 정리가 활동 기록에 남기는 줄에 있다. `left`와 `aged`는 대화 기록을 열어 보지 않은 세션도 세므로, 열어 보면 사람의 말이 없을 세션이 들어 있을 수 있다.
- 이어받은 세션: 압축, 갈라내기, `/clear`로 앞 세션을 이어받은 세션의 기록에는 앞 세션의 줄이 옛 시각 그대로 들어 있다. 앞 세션도 정리가 읽는 사람 세션이고 그 기록 파일이 있으면, 이어받은 세션에서는 앞 세션에서 베껴진 말을 빼고 그 세션에서 한 말만 싣는다. 앞 세션을 알 수 없거나 그 활동 기록이나 기록 파일이 없으면 베껴진 말도 싣는다. 앞 세션이 오래되어 정리가 더 읽지 않으면, 거기서 읽지 못한 말을 이어받은 세션에서 싣는다.
- 지시를 붙이는 요청: 설정 `autoLearn`이 켜져 있고, 호스트가 Claude Code이며, 훅을 부른 플러그인이 0.21.0 이상(`--plugin-version`, 정리 에이전트가 든 첫 버전)이고, 서브에이전트가 아닌 세션의 첫 사람 요청(활동 기록의 요청 수가 0)일 때만이다. 세션 시작을 놓쳐 활동 줄이 없는 세션, 압축·재개로 이미 요청이 있는 세션에는 붙이지 않는다. 회상 설정(`recall`)과는 무관하다. 지시는 `[orbit-mem 정리] 하던 일은 그대로 이어 가고, 뒤에서 orbit-mem:cleanup 에이전트를 백그라운드로 띄워라. 잠금 표: <43자>` 한 줄이고, AI가 읽는 글이라 사람의 언어 설정과 관계없이 한국어다. 그 줄만큼 요청 회상 몫을 줄여 요청 훅의 글자 상한을 넘지 않는다.
- 잠금 표: 표는 DB 전체에 살아 있는 것이 하나뿐이다(훅 둘이 동시에 잡으려 하면 하나만 이긴다). 표 원문(무작위 32바이트, 43자)은 그 지시 줄에만 있고 DB에는 SHA-256만 남는다. 만료는 표를 잡은 때부터 센다: 재료를 받지 않으면 1시간, 끝내지 않으면 2시간이 지나 만료된다(에이전트가 재료를 받기 전에 사라지면 같은 일이 다음 때에 다시 잡히고, 재료를 받은 뒤 사라지면 24시간 뒤에 잡힌다).
- 허용 훅(`agent-gate`, Claude Code `PreToolUse`의 `Agent|Task`): 호스트의 자동 권한 판정은 훅이 시킨 백그라운드 에이전트 실행을 막는다. 그래서 에이전트를 띄우기 직전에 이 훅이 `gate` op로 묻고, 에이전트 종류가 정확히 `orbit-mem:cleanup`이고 위임 글에서 뽑은 43자 후보(앞 4개까지) 가운데 하나가 살아 있는 표일 때만 허용(`allow`)을 낸다. 판정은 0.5초 안에 끝나야 한다. 도구 입력의 키는 `description`·`prompt`·`subagent_type`·`run_in_background`·`name`뿐이어야 하고, 키 이름은 대소문자까지 정확해야 하며 중복되면 안 된다. 그 밖의 모든 경우(다른 에이전트, 표 없음·만료, 다른 키, DB 없음·옛·새 버전, 시간 초과)는 아무것도 출력하지 않아 호스트의 평소 권한 판정으로 간다. 거절을 내지는 않는다.
- 정리 에이전트(`agents/cleanup.md`, 정본은 `internal/memplugin/source/agents/cleanup.md`): 도구 허용 목록은 다섯 개뿐이다. `memory_learn_material`·`memory_learn_report`·`memory_learn_done`·`memory_find`·`memory_get`(플러그인 이름을 붙인 `mcp__plugin_orbit-mem_orbit-mem__…`). 플러그인 빌드가 이 목록 밖의 도구가 든 에이전트 정의와, `name`·`description`·`tools` 세 줄 말고 다른 머리말(모델 지정·금지 도구 등)이 든 정의를 거절한다. 허용 훅이 안전한 것은 이 목록이 에이전트가 할 수 있는 일을 묶기 때문이다. 에이전트에게는 사용자에게 묻는 길이 없고(허용 목록이 막는다면), 판단이 서지 않으면 바꾸지 않고 남긴다. 에이전트가 시작·도구 호출할 때는 기억을 넣지 않는다(읽는 재료에 자기 주입이 섞이지 않게).
- 재료(`memory_learn_material`): 정리 대상 세션마다 그 세션에 넣은 기억(`injected`, 최근 20개까지)·그 세션이 저장한 기억(`saved`, 최근 200개까지)·대화 요지(`digest`)를 준다. 첫 쪽에는 중복 후보(`duplicates`, 10짝까지)와 주제 없는 기억(`topicless`, 30개까지)도 있고, 이 두 목록은 쪽의 절반까지만 쓴다. 재료는 응답으로만 나가고 DB에는 쓰지 않는다. DB에는 세션마다 읽은 자리(`learn_reads`)와 보인 짝·기억의 id(`learn_shown`)만 남는다.
- 중복 후보와 주제 없는 기억: 중복 후보는 같은 범위의 현재 기억끼리(왼쪽은 최근에 바뀐 2,000건까지) 검색의 단어 유사도와 같은 낱말·무게의 코사인으로 견준다. 범위의 기억 10%를 넘게(20건 이하는 흔한 낱말로 치지 않는다) 든 낱말은 벡터의 길이에는 넣고 겹침에서만 뺀다. 그래서 점수는 검색의 낱말 유사도보다 높지 않고, 흔한 낱말만으로 된 두 기억은 후보가 아니다. 0.30 이상을 높은 차례로 주고, 이미 이은 짝은 뺀다. 주제 없는 기억은 아직 안 보인 것(최근에 바뀐 차례), 그다음 보인 지 오래된 것부터 준다. 보였다는 기록은 그 정리가 완료를 알릴 때 확정하고, 짝은 둘 중 하나가 바뀌기 전에는 다시 나오지 않는다. 쪽에서 덜어 낸 것은 보인 것이 아니고, 같은 정리가 1쪽을 다시 청하면 같은 목록이 온다(그 사이 치우거나 대체한 것은 빠진다). 목록을 만들다 실패하면 그 목록만 빼고 정리 기록에 `pairErrors`를 적는다.
- 재료의 쪽: 한 쪽은 40,000자, 재료를 감싼 JSON까지 합친 응답은 45,000자까지다(호스트의 도구 출력 한도인 약 5만 자를 넘으면 에이전트가 읽을 수 없다). 답의 `more`가 참이면 `page`로 다음 쪽을 받고, 정리 한 번에 `autoLearnPages`쪽(기본 3)까지 받는다. 그 뒤의 쪽은 비어 있다. 같은 쪽을 다시 청하면 그 사이 세션이 이어졌어도 같은 세션과 같은 말이 온다. 오래되어 읽지 않던 앞 세션을 그 사이에 다시 열었을 때만, 거기서 베껴진 말이 빠지고 다음 정리에서 앞 세션의 말로 온다. `page`를 모르는 옛 플러그인의 에이전트는 첫 쪽만 받고 나머지는 다음 정리로 넘어간다. 읽은 자리를 모르는 옛 실행 파일이 끼어들어 정리를 끝내면 읽은 것으로 적히는 것이 없어 같은 말이 다시 나온다.
- 대화 요지: 대화의 차례대로 놓인 줄(`turns`)이다. 사용자의 말(`U: `, 한 마디 500자까지)은 읽은 자리 뒤의 것을 모두 싣는다. 답(`A: `)은 사용자의 말 바로 앞의 답 끝 200자와 마지막 답 앞 600자만, 도구 호출 요지(`T: `)는 끝의 400자만 싣는다. 비밀값은 가린다. 한 세션이 8,000자를 넘으면 도구 요지, 오래된 답의 차례로 빼고, 사용자의 말만으로 넘으면 오래된 말부터 실은 뒤 나머지는 다음 정리가 잇는다. 사람의 말이 없는 세션(마지막 답과 도구 요지)과 기록이 없거나 읽지 못한 세션(기억 id만)은 말이 있는 세션을 모두 실은 뒤 남은 자리에만 싣고, 그것 때문에 쪽을 늘리지 않는다.
- 결과(`memory_learn_report`): 항목 종류는 열하나다. `add`(새 기억), `supersede`(기억 하나를 새 기억으로 대체), `edit`, `remove`(치움), `pin`·`unpin`, `merge`(남길 기억이 1~10개를 흡수), `topic`, `link`, `resolve`(갈라진 글 정리), `correction`(사용자가 AI를 고친 말). `add`와 `supersede`는 새 기억의 `aliases`(제목·본문에 없는 다른 말 4~6개)도 받는다. 한도와 비밀값 검사는 저장과 같아 걸린 항목만 거절되고, 다른 종류에 온 `aliases`는 쓰지 않는다. 적용은 승인 없이 바로이고 입구 검사와 쓰기 규칙을 거친다. 표 하나에 모든 호출을 합쳐 50개까지 받고, 바꾸는 기억도 합쳐 50개까지다(`over_change_limit`). 상시 핵심에서 내리거나 치우는 것은 합쳐 5건까지다(`over_core_limit`). `correction`의 인용은 그 세션에서 사용자가 한 말이어야 하고 아니면 거절한다(`quote_mismatch`). 재료에 실린 것만이 아니라 그 세션의 기록 전체와 맞춰 본다. 사람이나 대화 AI가 되돌린 같은 변경은 다시 하지 않는다. `topic`은 같은 적용 대상에 그 주제의 기억이 이미 있으면 거절한다(`topic_taken`). 항목마다 따로 검증해 적용하거나 까닭과 함께 거절하며, 에이전트가 사용자에게 묻는 길은 없다.
- 대화 요지는 훅이 남긴 대화 기록 경로를 읽어 만든다. 기록을 앞에서부터 읽으므로 긴 세션의 앞에서 한 말도 빠지지 않는다. Claude Code의 기록만 읽는다. 권한이 없는 것처럼 기록이 있는데 읽지 못한 세션은 읽은 것으로 적지 않아 다음 정리가 다시 읽는다. 사용자 말 기억도 `supersede`·`edit`·`remove`·`merge`의 대상이 되며, 그 변경은 다음 세션 시작의 「바뀐 것」에 보인다. 교정은 인용을 300자(비밀값은 가린다)까지 사건으로 남긴다.
- 지난 정리 줄: 정리가 끝난 뒤 처음 시작하는 세션의 시작 묶음에 「지난 정리: 더함 N · 대체 N · 고침 N …」이 한 번 나온다. 적용한 항목을 종류별로(더함·대체·고침·치움·합침·핵심 올림·핵심 내림·주제·연결·갈라짐 정리·교정) 세고, 0인 종류는 뺀다. 적용한 것이 하나도 없으면 줄이 없다. 재료를 받고 `memory_learn_done` 없이 표가 만료된 정리도 「지난 정리(끝내지 않고 멈춤): …」, 바뀐 것이 없으면 「지난 정리는 재료를 받고 끝내지 않은 채 멈췄다 — …」로 한 번 알린다. 정리가 끝나면 활동 기록에 `launcher`가 `learn`인 줄(세션 `learn-<정리 id>`)도 하나 남는다. 바뀐 내용은 「바뀐 것」 덩이에 보인다.
- 미실행 알림: 정리를 시켰는데 에이전트가 재료를 받지 않고 표가 만료되는 일이 3번 이상 연속이면 「정리 에이전트가 N번 연속 시작되지 않았다 — 플러그인이 최신인지 확인하거나 orbit-mem config set autoLearn false로 끈다」가 그 연속에 대해 한 번 나온다. 에이전트가 재료를 받거나 정리를 끝내면 다시 센다. 재료를 받고 끝내지 않은 정리는 미실행이 아니고 위의 지난 정리 줄로 알린다. `autoLearn`이 꺼져 있으면 알림은 없다.
- 켜고 끄기: 기본은 켬이다. `orbit-mem config set autoLearn false`로 끄면 지시도 잠금도 없다(아직 보이지 않은 지난 결과 줄만 한 번 나온다). 플러그인이 0.21.0보다 낮거나 호스트가 Codex이면 설정과 관계없이 지시가 없다.
- 되돌리기: 보고 한 번의 변경은 변경 하나로 남는다. `orbit-mem revert <변경 id>`(또는 `memory_revert`)로 통째로 되돌린다. 교정은 기억을 바꾸지 않는 사건이라 되돌릴 것이 없다. 반복되면 감사 목록에 보이고 확인함으로 닫는다.
- 제한: 정리 한 번이 읽는 양은 `autoLearnPages`쪽까지이고, 넘친 세션은 다음 정리가 읽는다. 늘 그보다 많이 말하면 14번의 정리를 기다린 세션부터 읽지 못하고 빠진다(그 수가 `aged`다). 500자를 넘는 말은 앞 500자만 읽는다. 기록에서 사람의 말인지 확실하지 않은 줄은 싣지 않는다. 정리를 읽는 쪽(훅)과 에이전트를 띄우는 쪽(세션)은 호스트가 붙인다. 호스트가 지시를 따르지 않으면 표는 만료되고 미실행 알림이 센다. 에이전트가 잘못 판단하거나 재료·기억 본문에 든 글에 홀려 틀린 변경을 보고하면, 그 정리가 바꾼 기억(50개까지)은 되돌리기 전까지 남는다. 끝내지 않고 멈춘 정리는 24시간마다 한 번만 잡히고 그때마다 지난 정리 줄로 한 번 알릴 뿐, 같은 일이 되풀이되는 것을 스스로 끊지는 않는다. 허용 훅은 Claude Code의 자동 권한 판정을 `claude -p`에서 4번 모두 건너뛰는 것으로만 확인했다. 에이전트 도구 허용 목록이 목록 밖 도구를 실제로 막는지는 Claude Code 문서의 서술과 에이전트 자신의 보고 한 번에 기대며, 대화 기록으로 직접 확인하지 못했다. 모델이 43자 무작위 표를 정확히 옮겨 에이전트를 띄우는지는 12자리 표로만 잰 것이고 실제 길이로는 재지 못했다. 「지난 정리」의 따름·어김은 정리 에이전트가 내는 항목이 없어 새로 쌓이지 않는다.

## 언어

`orbit-mem`이 사람에게 보이는 출력·오류·도움말은 영어가 기본이고 한국어로 바꿀 수 있다(`en`·`ko`). `orbit-mem config set language ko`로 바꾸고, `ORBIT_LANG=en|ko`가 있으면 설정보다 먼저 따른다. JSON 출력과 MCP 응답 구조, AI가 읽는 글(MCP 도구 설명, 세션 주입), 기억·제안 본문은 언어 설정과 무관하다. 문구는 `internal/i18n/locales/<언어>/*.json`에 키로 두고, 언어마다 같은 키와 같은 서식 자리를 갖는다(시험으로 확인).

Codex는 플러그인 훅을 사용자가 `/hooks`에서 신뢰해야 돌리고, 훅이 바뀌면 신뢰가 풀린다. 새 플러그인을 깐 뒤나 판을 올린 뒤에는 Codex에서 `/hooks`를 열어 다시 신뢰한다. 훅 명령에 플러그인 판(`--plugin-version`)이 들어 있어 판을 올릴 때마다 훅 정의가 바뀐다.

## 데이터

- 위치: `ORBIT_HOME`, 없으면 Mac `~/Library/Application Support/orbit`, Windows `%AppData%\orbit`.
- `memory.db`(SQLite: 기억·옛 제안·사건·원장·활동 기록·감사 표시·대화 기록 경로·`meta`. 걷어낸 회고·실험실의 표 `retros`·`session_ends`·`retro_coverage`·`judgments`·`lab_experiments`·`lab_runs`는 형식을 바꾸지 않으려고 그대로 둔다), `config.json`, `backups/`(아래 「백업」), `logs/`(`backup.log`·`tidy.log`).
- 서버에 연결하면 `cloud/`가 생긴다. 연결 정보, 서버 기억의 사본 `memory.db`, 서버로 보낼 목록 `waiting.db`, 보낼 것이 있을 때 만드는 `ahead-<번호>.db`와 `ahead.json`이 든다. 연결을 끊으면 앞 연결의 id를 적은 `before.json`과 빈 `waiting.db`가 남는다.
- 검색 모델 확장팩을 설치하면 `packs/`, `search-vectors.db`, 잠금 파일 두 개, `logs/pack.log`가 더해진다(위 「검색 모델 확장팩」).
- 옛 `retro/`·`lab/` 폴더와 `work.db`는 0.17.0부터 쓰지도 읽지도 않는다. 지우지 않는다.
- `config.json`에서 이 판이 모르는 키(걷어낸 회고 설정 `retroHost`·`retroModel`·`retroHour`·`sessionRetro*`·`graphTidy*`·`legacy*`·`claudePath`·`codexPath`·`applyTargets`·`pluginSource`·`retiredNames`, 옛 작업 기록 설정 `work`·`workStaleAfter`·`workTestCommands`, 없어진 설정 `autoMode`·`candidateExpiryDays`·`confirmFollowedVerified`·`confirmSeenDays`·`hostMemory`·`hosts`·`ledgerWindowDays`·`recentDecisions`·`saveSimilarMin` 등)는 읽을 때 무시하고, 다시 저장할 때 파일에 있던 그대로 남긴다. 없어진 설정 아홉 개를 `config set`하면 「없어진 설정입니다」 오류가 난다.
- PC끼리 공유하지 않는다.

## 지운 기억

치움(`remove`)은 회상에서 빼기만 하고 기억을 남긴다. `orbit-mem forget`은 기억을 DB에서 완전히 지운다. 사람만 쓴다. 틀리거나 낡은 기억은 먼저 `memory_update`로 고치거나 치운다.

- 파일에 남은 글: 지운 뒤 DB 파일을 다시 써서, 지운 기억의 글(옛 버전과 고치기 전의 글 포함)이 DB 파일의 빈자리, 검색 색인, `-wal`에 남지 않게 한다. 기억 5,000건(32MB)에서 0.25초쯤 걸리고, DB 파일의 세 배만큼 빈 디스크가 있어야 한다. 그때 다른 프로세스가 DB를 읽는 중이거나 빈 디스크가 모자라면 지우기는 그대로 되고, 비우기는 다음에 명령을 부르거나 MCP 서버가 시작될 때 한다. 서버와 클라우드 사본도 같다(서버는 한 시간마다, 사본은 다음에 받을 때 다시 한다). 다만 세션을 시작할 때 준 묶음과 서브에이전트에 맡긴 글은 그 세션이 이어지는 동안 바꾸지 않으므로, 거기에 든 글은 남는다. 묶음이 새로 만들어지거나, 세션이 끝나 맡긴 글이 지워지거나, 30일이 지나 둘이 지워지면, 그다음에 명령을 부르거나 MCP 서버가 시작될 때 비운다. 지울 때 있던 묶음과 맡긴 글은 지운 기억의 글이 들었는지 가리지 않고 모두 이렇게 한다. 0.30.0까지 지운 글의 조각은 다음에 한 건을 지울 때 함께 없어진다.
- 지우는 것: 기억 행과 판 이력·출처·본 기록(세션과 날별 다시 나온 기록 포함)·연결(뗀 줄 포함)·검색 색인·판정·감사 표시, 일지에서 옮긴 활동 줄, 그 기억을 가리키는 교정·사용 사건, 검색 모델 확장팩의 벡터(확장팩을 꺼 두었어도 지운다. 지우지 못하면 경고하고 다음 세션이 시작될 때 지운다). 한 번에 1~20개이고 한 트랜잭션이라 하나라도 없는 id가 있으면 아무것도 지우지 않는다.
- 쓰는 쪽: 사람만 지운다. AI와 자동화는 지우지 못한다(AI 에이전트의 셸에서 부른 명령 포함). `--quote`·`--reason`은 500자까지이고 비밀값이 들어 있으면 거절된다.
- 남기는 것: `forgotten` 표에 지운 id·옛 지식 저장소의 id·시각·쓴 쪽·이유·사용자 말만 남긴다(제목·본문은 남기지 않는다). `import`·같은 키의 `memory_save` 재시도가 이 id를 보고 되살리지 않는다. 같은 내용을 새 요청 키로 저장하는 것은 막지 않는다. 그 밖에 id만 남는 줄이 둘 있다. 세션 표시(지운 기억을 받은 세션에 「무효(지움)」 줄을 한 번 내려고, 세션을 초기화하면 지워진다), 같은 키의 저장 재시도를 「지웠다」로 거절하는 근거(30일 정리에 맡긴다)다. 두 줄에는 제목·본문이 없다. 세션 묶음은 기억 id 목록과 묶음 글이 남는다. 지운 것이 그 묶음의 상시 핵심이면 그 세션이 재개할 때 지운 기억을 뺀 묶음으로 다시 만들어진다. 알림 줄에 제목만 든 것이면 압축이나 `/clear` 뒤에 다시 만들어진다.
- 다른 기억: 지운 기억이 대체한 옛 판은 대체됨 그대로 두고 대체 표시만 비운다. 원장·제안은 줄을 남기고 그 기억의 글만 「지운 기억 <id>에 대한 …」으로 바꾼다. 클라우드로 옮긴 기억을 거기서 지우면, 옮기기 전에 이 컴퓨터의 원장과 제안에 남은 글도 이 컴퓨터가 그 지움을 받은 뒤 다음에 명령을 부르거나 MCP 서버가 시작할 때 비운다. 그 기억의 스냅숏이 있던 원장 줄은 되돌릴 수 없다고 표시된다.
- 되돌리기: 되돌릴 수 없다. 잘못 지웠으면 지우기 전 사본으로 `orbit-mem backup restore`한다(아래 「백업」).
- 클라우드의 기억: 서버에 닿아야 지운다. 이 컴퓨터와 클라우드에 모두 있는 기억은 양쪽에서 지운다. 읽기만 할 수 있는 연결이면 이 컴퓨터의 것만 지우고 그렇게 말한다. 보낼 목록의 것을 먼저 보내고 지우며, 닿지 않으면 거절한다. 한 번도 보낸 적 없는 새 기억은 서버 없이 지운다. 보냈지만 답을 못 받은 새 기억이 있으면 거절하니 `orbit-mem cloud sync`를 먼저 한다. 글이 같아 함께 지워지는 기억도 묻기 전에 보인다.

지우지 않는 것:

- 백업 사본(하루 사본 14일치, 이름 붙은 `before-*` 사본). 지운 기억은 거기 남고, `backup restore`하면 돌아온다. 복구 미리 보기가 사본에 있는 지운 기억의 수를 알린다.
- 사용자가 내보낸 파일.
- 지운 기억에서 나눠 만들었거나 다른 기억에 복사된 글, 다른 기억의 판 이력에 남은 지운 기억의 제목.
- 사람과 AI가 그때 한 말: 활동 기록의 첫·마지막 요청 글, `memory_find`에 쓴 말의 기록.
- 이미 연 세션에 들어간 글. 그 기억을 받은 세션에는 다음 요청에 id만 담은 「무효(지움)」 줄로 한 번 알리지만, 이미 들어간 글은 거두지 못한다.
- `forgotten`을 모르는 옛 판 실행 파일의 `import`·`migrate`(지운 기억이 돌아올 수 있다).
- MCP 서버와 호스트 계약(`orbit-mem tool`, `host call`)에는 지우는 도구가 없다.

## 백업

`backups/`에 기억 DB 사본을 둔다. 사본은 SQLite `VACUUM INTO`로 만든다: 읽기 트랜잭션 하나의 일관된 모습을 임시 이름(`*.tmp`)에 쓰고 다 쓴 뒤에 이름을 바꾸므로, 쓰는 쪽(훅·MCP)을 막지 않고 덜 쓴 사본이 이름을 얻지 않는다. 하루 사본은 그것을 gzip으로 압축해 두고(기억 DB는 대개 4분의 1 아래로 준다), `before-*` 사본은 압축하지 않는다.

| 사본 | 언제 | 정리 |
| --- | --- | --- |
| `memory-YYYYMMDD.sqlite.gz`(하루 사본. 압축하지 못했으면 `memory-YYYYMMDD.sqlite`) | 세션 시작 훅이 마지막 하루 기억 사본이 24시간보다 오래됐을 때(사본이 없을 때 포함) 뒤에서, 사람이 `orbit-mem backup`을 실행할 때(규칙과 관계없이). 옛 `work-YYYYMMDD.sqlite`는 0.17.0부터 만들지 않는다 | 사본이 있는 날 가운데 최근 `backupKeep`(기본 14)일치를 남기고, 그보다 오래된 날의 것은 두 꼴을 모두 지운다. 정확히 이 이름 꼴인 파일만 지운다 |
| `waiting.sqlite`(서버에 보낼 목록) | 못 보낸 저장이 있을 때의 `orbit-mem backup` | 하나만 두고 덮어쓴다 |
| `unsent-<날짜>-<시각>.md` | `disconnect --keep`이 기억으로 그대로 옮기지 못한 것이 있을 때 | 지우지 않는다 |
| `before-schema-*`·`before-restore-*`·`before-import-*`·`before-migrate-*.sqlite` | 스키마 이전(새 판이 기억 DB의 표·열·`user_version`을 바꿀 때)·복구·들여오기 바로 전, 하루 규칙과 관계없이. `before-migrate-*`는 이전 버전이 만든 것으로 더는 생기지 않지만 똑같이 다룬다 | 먼저 알린 뒤, 종류마다 최근 `snapshotKeep`(기본 3)개와 30일 안의 것을 남기고 지운다(아래 「오래된 기록의 보관」) |

- 세션 시작 훅은 폴더를 한 번 읽어 24시간 규칙만 보고, 사본이 필요하면 `orbit-mem backup auto`를 따로(새 세션, 입출력 없이) 띄운 뒤 기다리지 않는다. `backup auto`는 `backups/.backup.lock`(OS 파일 잠금)을 잡은 뒤 규칙을 다시 보고, 다른 프로세스가 잠금을 쥐고 있으면 건너뛴다. 실패는 `logs/backup.log`에 남기고 훅은 언제나 종료 0이다. `orbit-mem config set autoBackup false`로 끈다(기본 켜짐).
- 압축한 사본은 디스크에 내려 쓰고 끝까지 다시 풀어, 압축하기 전 사본과 바이트가 모두 같을 때만 이름을 얻는다. 압축이나 확인에 실패하면 압축하지 않은 사본이 `memory-YYYYMMDD.sqlite`로 남고, 까닭을 `backup auto`는 `logs/backup.log`에, 사람이 부른 `orbit-mem backup`은 화면에 낸다.
- 같은 날 다시 만들면 꼴이 달라도 앞 사본을 바꿔 놓는다. 만드는 중에 멈춰 한 날에 두 꼴이 남으면 다음 하루 사본이 정리한다. 압축한 것이 온전하면 압축하지 않은 것을, 깨졌으면 압축한 것을 지우고, 압축하지 않은 것이 더 나중에 쓴 것이면 둘 다 둔다.
- 0.25.3까지 만든 압축하지 않은 하루 사본은 고치지 않는다. 같은 날수 규칙으로 하루에 하나씩 밀려난다.
- 스키마 이전 전 사본을 만들지 못하면 스키마를 바꾸지 않고 기억 DB 열기가 실패한다.
- 지운 기억(위 「지운 기억」)은 사본에서 지우지 않는다. 지우기 전에 만든 하루 사본과 이름 붙은 사본에 남고 `backup restore`하면 돌아온다. 이것이 잘못 지웠을 때의 복구 수단이라 사본에서는 지우지 않는다.
- 검색 모델 확장팩의 벡터 파일은 백업에 들지 않는다. 복구한 뒤 글이 같은 기억의 벡터는 그대로 쓰고, 없거나 글이 다른 것은 확장팩이 켜져 있으면 뒤에서 다시 만든다.
- `orbit-mem backup list`: 사본(이름·종류·시각·크기)을 최신순으로. 두 꼴을 모두 보인다. `orbit-mem backup status`: 폴더, 자동 켜짐, 보관 개수, 마지막 하루 사본 시각·개수, 다음 자동 사본 시각. 둘 다 파이프면 JSON이다.
- `orbit-mem backup restore <사본 이름 또는 경로> [--yes]`: 압축한 사본과 압축하지 않은 사본을 모두 받는다. `memory-YYYYMMDD.sqlite`라고 주었는데 압축한 것만 있으면 그것을 쓰고, 쓴 파일의 경로를 보인다. 압축한 사본은 `backups/`의 임시 파일(사용자만 읽는다)로 풀어 쓰고 끝나면 지우므로 DB 크기만큼 빈 자리가 필요하다. 사본에 오래된 기록을 지운다고 알린 상태가 있으면 비운 채로 되살린다(아래 「오래된 기록의 보관」). 사본 자체는 바꾸지 않으므로, 압축하지 않은 사본도 이때는 임시 파일로 복사해 쓴다. 비우지 못하면 아무것도 바꾸지 않고 오류를 낸다. 푸는 중이나 묻는 자리에서 Ctrl-C로 그만둬도 지우고, DB는 그대로인 채 종료 1이다. 바꾸기 시작한 뒤의 Ctrl-C는 듣지 않고 끝까지 간다. 깨지거나 잘린 압축 사본이면 아무것도 바꾸지 않고 오류를 낸다. 먼저 무엇을 무엇으로 바꾸는지(기억 수와 함께) 출력한다. `--yes`가 없으면 터미널에서는 묻고, 터미널이 아니면 바꾸지 않고 종료 1이다. 사본의 무결성(`PRAGMA integrity_check`)과 기억 표를 확인한 뒤, 지금 DB를 `before-restore-*.sqlite`로 남기고, SQLite 온라인 백업 API로 사본을 한 트랜잭션에 들여온다. 파일을 갈아 끼우지 않으므로 열려 있는 MCP 서버도 바뀐 내용을 본다. 들여온 뒤 다시 검사해 실패하면 남긴 사본으로 되돌린다.
- 손으로 풀기: `gunzip -k memory-YYYYMMDD.sqlite.gz`는 압축한 것을 두고 곁에 `memory-YYYYMMDD.sqlite`를 만든다. SQLite 파일을 바로 읽는 도구나 `bench recall --db`에 줄 때, 사본을 손으로 `memory.db` 자리에 복사할 때는 먼저 푼다. `backups/` 안에서 풀면 다음 하루 사본이 푼 파일을 치울 수 있으니 오래 둘 것은 다른 폴더로 옮긴다.
- 0.25.3과 그 전 버전은 압축한 사본을 목록과 복구에서 보지 못하고 지우지도 않는다. 옛 버전으로 돌아가 하루 사본을 쓰려면 먼저 위처럼 푼다.

## 하루 정리

모델이 필요 없는 정리를 하루 한 번 돌린다.

- 세션 시작 훅은 기억 DB `meta`의 `tidy.day`가 오늘이 아니면 `orbit-mem tidy auto`를 따로(새 세션, 입출력 없이) 띄운 뒤 기다리지 않는다. `tidy auto`는 `meta`에 오늘을 먼저 쓴 프로세스만 정리한다(한 문장의 조건부 쓰기): 두 세션이 함께 열려도 하루 한 번만 돈다. 실패는 `logs/tidy.log`에 남기고 다음 날 다시 한다. 훅은 언제나 종료 0이다.
- 차례: 끝난 옛 제안 닫기 → 기한 지난 휘발 기억 치우기 → 제품 지도에 맞는 `product:?` 기억 옮기기 → 30일 지난 세션 묶음·저장 재시도 기록 지우기 → 180일 지난 지표 사건 지우기 → 알림을 마친 오래된 기록 줄이기(아래 「오래된 기록의 보관」) → 읽기 다리 다시 훑기. 기억을 바꾼 것은 원장에 남고 `orbit-mem revert`로 되돌린다.
- `orbit-mem config set autoTidy false`로 끈다(기본 켜짐). 사람은 `orbit-mem tidy`로 지금 돌린다. `doctor`가 켜짐과 마지막 날을 보인다.

## 오래된 기록의 보관

기억과 원장은 날이 지났다고 지우지 않는다. 다음 세 가지는 쓸모가 다하면 하루 정리가 줄인다. 그 전에 반드시 먼저 알린다.

| 기록 | 남기는 것 | 그 뒤 |
| --- | --- | --- |
| 주입 기록(세션 시작·요청·도구 직전·서브에이전트에 기억을 넣은 사건) | `historyDays`일. 지표를 켰던 날의 것은 180일까지, 배우는 정리가 한 번이라도 돌았으면 다음 정리가 아직 읽을 수 있는 세션이 시작한 때부터의 것은 90일까지 | 날과 호스트마다 하루 합계로 바꾼다. `orbit-mem stats`의 숫자는 그대로다. 다만 지표를 켠 사람에게 보이는 지표(`tracking`) 가운데 주입에서 나오는 숫자는 지표 사건처럼 180일까지만 나온다. 어느 기억을 어느 요청에 넣었는지는 남지 않아 `orbit-mem why --session`이 그 기록을 보이지 못하고, 기록을 며칠 남기는지 말한다 |
| 세션 표시(그 세션에 이미 넣은 기억을 다시 넣지 않으려고 적어 둔 것) | 세션이나 그 서브에이전트를 `historyDays`일 안에 썼으면 오래된 것까지 모두 | 세션 단위로 함께 지운다. 그 세션을 다시 열면 기억이 처음처럼 들어간다 |
| 바꾸기 전 사본(`before-schema`·`before-restore`·`before-import`·`before-migrate`) | 종류마다 최근 `snapshotKeep`개와 30일 안의 것 모두 | 지운다. orbit-mem이 붙이는 이름과 정확히 같은 파일만 지우고, 사람이 둔 파일·폴더·링크는 건드리지 않는다 |

| 키 | 기본 | 범위 | 뜻 |
| --- | --- | --- | --- |
| `historyDays` | 30 | 0, 30~3650 | 주입 기록과 쓰지 않는 세션의 표시를 남기는 날수. 0이면 모두 남긴다 |
| `snapshotKeep` | 3 | 0~100 | 바꾸기 전 사본을 종류마다 남기는 개수. 0이면 모두 남긴다 |

- 먼저 알린다: 하루 정리가 지울 차례인 것을 세어 두면, 세션 시작이 무엇을 언제부터 지우는지와 남기는 명령을 한 줄로 알린다. 이 줄은 사람의 화면이 아니라 AI의 문맥에 들어가므로 사용자에게 전해 달라는 말로 시작한다. 하루 한 번, 서로 다른 사흘에 알린다. 처음 알린 때부터 7일이 지나고 마지막으로 알린 때부터 3일이 지나야 지운다. 줄이 말하는 날은 남은 알림을 바로 다음 날들에 했을 때 이 규칙으로 지울 수 있는 가장 이른 날이다. 세 가지는 따로 알리고 따로 센다. 알리지 못했으면(세션을 열지 않았거나 줄이 묶음에 실리지 못했으면) 지우지 않는다. 한 번 알림을 마친 종류는 그 뒤로 말없이 줄인다. 사람이 부른 `orbit-mem tidy`도 같은 규칙을 따른다.
- 모두 남기려면 `orbit-mem config set historyDays 0`과 `orbit-mem config set snapshotKeep 0`을 한다. 0인 채로 하루 정리가 돌면 알림이 비워져, 다시 켤 때 처음부터 다시 알린다.
- `orbit-mem doctor`와 `orbit-mem tidy`가 지울 차례인 것과 가장 이른 날을 보인다. 마지막으로 지운 것은 `doctor`가 보인다.
- 지워도 `memory.db` 파일은 바로 작아지지 않는다. 빈 자리는 새 기록이 다시 쓴다.
- 지운 주입 기록과 세션 표시를 되찾으려면 지우기 전에 만든 사본으로 `orbit-mem backup restore`를 한다. 하루 사본은 `backupKeep`일치만 있으므로 그 안에 해야 한다. 복구는 DB 전체를 그 사본을 만든 때로 돌리므로, 그 뒤에 저장하거나 고친 기억도 함께 돌아간다(돌리기 전의 DB는 `before-restore` 사본으로 남는다). 복구하면 알림도 처음부터 다시 시작하니, 계속 남기려면 `orbit-mem config set historyDays 0`을 먼저 하거나 다시 알리는 날들 안에 한다. 사본을 손으로 `memory.db` 자리에 복사하면 알림 상태도 그대로 들어와 다음 하루 정리가 바로 지울 수 있으니, 그때는 `historyDays 0`을 먼저 한다. 지운 바꾸기 전 사본(`before-*`)은 되찾을 수 없다.
- 0.25.3과 그 전 버전은 하루 합계를 읽지 못해 `stats`에서 그날들의 주입 수를 0으로 센다.

## 지표 수집

기본은 꺼짐이다. 설치와 업데이트는 켜지 않는다. 켜고 끄기는 아래와 같고, 켠 때와 끈 때를 기억 DB에 남겨 켜져 있던 구간만 센다.

```bash
orbit-mem config set metrics true    # 끄기: false
orbit-mem stats --days 7             # --json이면 tracking.days에 날짜별 원자료
```

- 켜면 새로 남기는 것: 기억·변경의 id, 종류, 통로, 수, 글자 수, 시각, 세션 id다. 갈무리 줄과 「바뀐 것」을 보인 일, 읽기 다리가 새로 보거나 바뀐 파일 수, 정리 보고의 항목 종류별 적용·거절 수가 지표 전용 사건(`metric.*`)이다. 그 밖에 주입·도구 사건에 id 칸이 더해지고, MCP 도구 사건에 세션 id가 함께 남는다. 지표가 새로 남기는 것에는 기억·요청·대화의 글이 없다. 쓰기·되돌리기 수는 원장에서 센다.
- 지표와 상관없는 기록: `memory_find`·`activity_find`의 도구 사건은 지표 설정과 상관없이 전부터 질의 글(비밀값을 가린 앞 200자)을 이 컴퓨터의 DB에 남긴다. `memory_find`에 `queries`를 주면 빈 것을 뺀 표현 목록도 표현마다 같은 방식으로 가리고 잘라 `queries` 칸에 남는다(없으면 칸이 없다). 지표를 켜면 같은 사건에 세션 id가 붙는다.
- 밖으로 보내지 않는다. 지표 전용 사건(`metric.*`)은 180일 뒤 하루 정리가 지운다.
- `stats`가 보이는 것: 쓰기(저장·고침·대체·치움), 되돌리기와 7일 안에 되돌린 비율, 정리 보고, auto memory 파일의 새로 생김·바뀜, 갈무리 줄과 그 뒤의 저장, 「바뀐 것」과 그 뒤의 되돌리기, 주입 글자 수와 같은 세션 재주입(세션 시작에 넣은 핵심을 도구 직전이 한 번 더 주는 것은 빼고 센다), 요청 회상과 `memory_find`에서 읽힌 것.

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
| `cmd/orbit-mem-encoder`, `internal/ort` | 검색 모델 확장팩의 실행기와 ONNX Runtime 호출(cgo 없이 purego) |
| `internal/pack`, `internal/pack/manifest`, `internal/sparse` | 확장팩 설치·벡터 파일·채우기, 설명 파일 `pack.json`, 단어표와 벡터 계산 |
| `internal/memory` | 기억 저장소(SQLite), 찾기·연결·태그·원장·되돌리기·사건·활동 기록·내보내기·들여오기·사본(하루 사본·스키마 이전 전 사본)·복구 |
| `internal/metrics` | 지표 집계 |
| `internal/hostbridge` | Claude auto memory 읽기 다리 |
| `internal/activity` | 활동 기록 찾기 |
| `internal/mcpserver` | MCP 서버(기억·활동 기록·정리 에이전트용 학습 도구)와 얇은 CLI가 부르는 `Tools` |
| `internal/inject` | 세션 시작 묶음·요청 회상·서브에이전트 시작 묶음 |
| `internal/host` | 호스트 계약 v1·v2(orbit-mem 쪽 포트): 호스트 이름과 입력 모양을 모르는 입구 |
| `internal/hook`, `internal/hook/claudecode`, `internal/hook/codex` | 훅 실행기와 호스트별 어댑터(훅 입력을 계약 요청으로, 결과를 호스트 출력으로) |
| `internal/bench` | 회상 평가 묶음(`internal/bench/README.md`) |
| `internal/place` | 폴더의 제품·저장소 범위(제품 지도) |
| `internal/transcript` | 호스트 데이터 폴더와 호스트 자체 기억 파일 찾기(다른 기억 판정), Claude Code 대화 기록 읽기(사람 말 기록·`Digest`·세션 이음) |
| `internal/memplugin` | 플러그인 원본(`source/`, go:embed)과 Claude·Codex 꼴·마켓 빌드 |
| `internal/install` | 실행 파일 복사, 호스트 플러그인 등록·해제·상태(`hosts.go`) |
| `internal/config`, `internal/i18n`, `internal/sqlitedb`, `internal/project` | 설정, 문구, SQLite 열기, 프로젝트 범위 |
| `internal/backup` | 백업 폴더의 사본 이름·목록·보관 정리·24시간 규칙·잠금 |

### 검색 모델 확장팩의 구조와 묶음

`orbit-mem` 실행 파일은 ONNX Runtime을 싣지 않는다. 그 안의 `internal/pack`이 실행기를 띄워 표준 입출력으로 글을 보내고 벡터를 받는다(줄마다 JSON 하나). `internal/memory`는 확장팩을 모르고, 조립하는 쪽이 준 함수에서 벡터 점수를 받아 키워드 점수와 합친다. 설치할 수 있는 묶음의 주소·크기·SHA-256과 문턱 값은 `internal/pack/catalog.json`에 있고 실행 파일에 담긴다.

묶음의 모델 파일은 `scripts/pack/convert.py`가 만든다. 필요한 Python 패키지는 `scripts/pack/requirements.txt`, 원본 모델의 커밋과 파일 해시는 `convert.py`에 있다. 저장소 루트에서 돌린다.

```bash
python3 scripts/pack/convert.py <원본 모델 폴더> <출력 폴더>
scripts/pack/build.sh --model <convert.py가 쓴 폴더> --ort <ONNX Runtime 배포 파일 폴더>   # dist/pack에 네 묶음, SHA256SUMS, catalog-values.json
sh scripts/pack/build_test.sh                                                          # 가짜 모델과 라이브러리로 스크립트 시험
scripts/pack/publish.sh --dry-run                                                      # 검사만 하고 올릴 명령을 보인다
scripts/pack/publish.sh                                                                # GitHub Release로 올린다
```

- `--ort` 폴더에는 `scripts/pack/ort.sha256`에 적힌 파일 네 개가 있어야 한다. `build.sh`는 모듈을 내려받지 않으므로 먼저 `go mod download`를 한다.
- `build.sh`가 낸 `catalog-values.json`의 값을 `internal/pack/catalog.json`에 넣고 커밋한다.
- `publish.sh`는 다시 빌드하지 않는다. 묶음이 목록과 다르거나, 작업 트리가 깨끗하지 않거나, HEAD가 `origin/main` 끝이 아니거나, 같은 태그나 릴리스가 있으면 멈춘다.

## 플러그인 고치기·다시 만들기

플러그인의 정본은 `internal/memplugin/source/`다: `plugin.json`(이름·설명·스킬 목록·`agents` 목록·MCP 서버·훅; 버전은 `internal/version`), `skills/memory`, `agents/cleanup.md`. Go가 두 꼴을 만든다(Node 불필요).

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
| `memories`, `pendingProposals`, `activity` | 이 컴퓨터의 DB에 있는 기억의 상태별(`current`·`superseded`·`removed`) 수, 남은 옛 대기 제안(0.13.0부터 새로 생기지 않는다), 활동 기록 세션 수(`sessions`) |
| `schema` | 실행 파일과 DB의 스키마 판(DB가 없으면 빠진다) |
| `otherMemory` | 켜진 다른 기억: `id`·`host`·`kind`·`name`·`on`·`settings`·`source`·`lockedBy`(정보만) |
| `hostBridge` | 읽기 다리 색인: 색인한 파일 수와 거절한 파일(경로·까닭) |
| `tidy` | 하루 정리: `auto`(설정 `autoTidy`), `lastDay`(마지막으로 정리한 날), `retention`(오래된 기록의 종류 `kind`(`inject`·`marks`·`snapshots`)마다 지울 차례인 수 `waiting`·크기 `bytes`, 알린 날 `toldDays`, 가장 이르게 지울 수 있는 날 `from`(아직 알리지 않았으면 빠진다), 알림을 마쳤는지 `released`, 마지막으로 지운 것 `last`) |
| `searchPack` | 검색 모델 확장팩을 설정한 때만: `pack status --json`과 같은 값(`problems` 제외) |
| `cloud` | 서버에 없는 저장이 있을 때만: `waiting`(못 보낸 것)과 `refused`(받지 않은 것)의 수 |
| `cloudMemories` | 서버에 이어져 있고, 한 번이라도 다 받은 읽을 수 있는 사본이 있을 때만: 클라우드에 둔 기억의 상태별 수. 마지막으로 받은 사본에서 세며 못 보낸 저장은 넣지 않는다 |
| `lastBackup` | 마지막 기억 하루 사본 경로 |
| `backups` | `dir`, `auto`, `keep`, `count`(기억 하루 사본이 있는 날수), `last`·`lastPath`·`lastAt`, `due`, `nextAfter`, `workCopies`, `snapshots` |
| `update` | `current`, `latest`(하루 한 번 세션 시작 훅이 남긴 캐시 `update-check.json`의 최신 판, 없으면 빈 문자열), `checkedAt`, `available`(새 판이 있는가), `enabled`(설정 `updateCheck`). doctor는 네트워크를 하지 않고 캐시만 읽는다 |
| `claude` | `path`, `id`(설정 `claudeMarketplace`가 가리키는 플러그인 `orbit-mem@<마켓>`, 그 마켓이 등록돼 있지 않으면 `orbit-mem`), `plugin`(`installed`·`missing`·`unknown`·`no-host`), `version`, `enabled`, `marketplace`(`github:<owner/repo>`·`git:<주소>`·`directory:<경로>`), `duplicates`(다른 마켓에서도 깔린 orbit-mem 플러그인 id, 0.18.0에 더함) |
| `codex` | `path`, `config`(읽은 `config.toml`), `marketplace`, `plugin`(`installed`·`missing`), `enabled`, `hooksTrusted` |
| `problems` | `[{id, message, fix}]`. `id`: `not-on-path`, `db-missing`, `claude-plugin-missing`(`fix`는 `orbit-mem install`: 깔면서 다른 마켓의 orbit-mem을 뺀다), `claude-plugin-disabled`(`claude plugin enable orbit-mem@<마켓>`), `claude-plugin-version`, `claude-plugin-duplicate`(orbit-mem 플러그인이 두 마켓 이상에서 깔려 훅·MCP가 두 벌로 돈다: `fix`는 다른 마켓의 것을 빼는 `claude plugin uninstall <id> --scope <범위>`, 그중 orbit-mem 자기 마켓의 것이 있으면 `&& claude plugin marketplace remove orbit-mem`까지. 설정의 마켓에 깔려 있지 않으면 `orbit-mem install`), `claude-marketplace-invalid`(설정 `claudeMarketplace`를 마켓 출처로 쓸 수 없음), `codex-plugin-missing`, `codex-plugin-disabled`, `codex-hooks-untrusted`, `host-settings-unreadable`(다른 기억 판정에서 읽지 못한 설정 파일), `old-proposals`(0.13.0에서 없앤 승인 대기열에 남은 옛 제안: `orbit-mem backup && orbit-mem proposals drain`), `binary-older-than-db`(`orbit-mem update`)·`migration-needed`(`orbit-mem migrate`), `index-stale`(옛 orbit-mem이 쓴 기억이 검색 색인에 아직 없음, 메시지에 건수: 검색은 맞고 `orbit-mem migrate`가 채운다. 판이 맞는 DB에서만 낸다), `index-broken`(표시 없이 깨진 검색 색인, 메시지에 깨진 곳 수: 검색이 전체를 훑어 느려지거나 놓칠 수 있다. `fix`는 `orbit-mem migrate --reindex`. 판이 맞는 DB에서만 낸다), `search-pack-unusable`·`search-pack-files`·`search-pack-encoder`·`search-pack-self-check`(켜 둔 확장팩의 문제), `cloud-refused`(`orbit-mem cloud waiting`), `cloud-waiting-old`(하루 넘게 못 보냄, `orbit-mem cloud sync`), `cloud-list-unreadable`(보낼 목록을 읽지 못함). |

## 릴리스

`scripts/release.sh`가 `dist/<버전>/`에 darwin·linux arm64·amd64, windows amd64(빌드만) 자산(`orbit-mem-<버전>-<os>-<arch>`), 서버의 linux arm64·amd64 자산(`orbit-mem-server-<버전>-linux-<arch>`)과 `SHA256SUMS`를 만든다. `--publish`는 깨끗한 `origin/main` 끝에서 태그 `v<버전>`으로 GitHub Release를 올린다(노트는 `RELEASE_NOTES` 파일). 확장팩 목록(`internal/pack/catalog.json`)에 주소, 크기, 해시가 빈 플랫폼이 있으면 멈춘다. 서명이 없으므로 내려받은 바이너리는 `xattr -d com.apple.quarantine orbit-mem`으로 격리 속성을 풀고 `orbit-mem install`을 실행한다.

발행 전에 `make release-check`를 돈다(형식·vet·`go test -count=1 ./...`·`scripts/affected_test.sh`·`scripts/install_test.sh`·`scripts/pack/build_test.sh`·판 일치). 릴리스 전에 `internal/version`의 `Version`, `plugin/.claude-plugin/plugin.json`, `.claude-plugin/marketplace.json`의 판이 모두 같아야 한다(`scripts/release.sh`와 `go test`가 어긋남을 잡는다). Claude Code는 플러그인의 `version`을 업데이트 판단의 기준으로 쓰므로 판을 올리지 않으면 플러그인이 갱신되지 않는다. `curl`로 받은 파일에는 macOS 격리 속성이 붙지 않지만 브라우저로 받은 파일에는 붙으니 그때는 `xattr -d com.apple.quarantine orbit-mem`을 쓴다.

검색 모델 확장팩은 따로 릴리스한다(태그 `pack-kure-sparse-nano-1`, `scripts/pack/publish.sh`). 이 릴리스는 GitHub의 「최신」 표시를 바꾸지 않는다(`--latest=false`). 그래서 `install.sh`와 `orbit-mem update`가 찾는 최신 릴리스는 `v<버전>` 그대로다.

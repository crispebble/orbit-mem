# host 계약 v1 짝 파일

계약 2가 나온 뒤에도 한 판 동안 받는다(`contract`가 1이거나 없음). 계약 1의 호출은 확인 필드(`confirmQuote`·`userQuote`·`directive`)와 `resolve`를 무시하고 `result.warnings`에 경고를 싣고(`call-memory_save-confirm-fields-ignored`), 판 번호 없는 옛 `restore`는 아무것도 하지 않고 경고하며, `trail` op는 대화 기록 경로만 남긴다. 새 호스트는 `contract/host/v2/`를 쓴다.

이 폴더의 `*.json` 하나는 host 계약 op 하나의 입력 하나와 그 입력이 내야 할 출력·종료 코드를 고정한다(설계 · 지연 회상·호스트 계약 10.2). Go 시험(`cmd/orbit-mem/host_contract_test.go`)과 TypeScript 어댑터 시험이 같은 파일을 읽는다. 아래 규칙만으로 Go 없이 짝을 재현할 수 있어야 한다. 규칙을 바꾸면 이 문서와 `contract/embed.go`를 함께 고친다.

## 짝 꼴

```json
{"name": "...", "op": "...", "setup": {...}, "input": {...}, "exit": 0, "output": {...}}
```

| 칸 | 뜻 |
| --- | --- |
| `name` | 짝 이름. 파일 이름은 `<name>.json`이고 겹치지 않는다. |
| `op` | 돌릴 op. `orbit-mem host <op>`로 부른다. 모르는 op(사용법 오류 짝)일 수도 있다. |
| `setup` | 돌리기 전에 만들 상태: `db`, `calls`, `meta`, `config`(아래). 없으면 `{}`. |
| `input` | op의 stdin. JSON 값이면 그 JSON 글을, JSON 문자열이면 그 문자열 자체(JSON이 아닌 입력)를 준다. 없으면 빈 stdin. |
| `exit` | `orbit-mem host <op>`의 종료 코드. |
| `output` | stdout에 나와야 할 JSON 값 하나. 자리표를 빼면 정확히 대조한다. |

## 돌리는 차례

1. 새 빈 폴더를 `ORBIT_HOME`으로 준다. 짝마다 따로 만든다. 그 밖의 홈 파일은 없다.
2. `setup.config`가 있으면 그 객체를 JSON으로 `$ORBIT_HOME/config.json`에 쓴다(예 `{"hostTimeouts": {"context": "1ns"}}`).
3. `setup.db`대로 기억 DB(`$ORBIT_HOME/memory.db`)를 준비한다.
   - `"none"` 또는 없음: 아무것도 하지 않는다. DB 파일이 없다.
   - `"empty"`: 인자 없는 `orbit-mem migrate`를 한 번 돌린다(종료 `0`). 지금 판 스키마의 빈 DB가 생긴다. host op로는 빈 DB를 만들 수 없다(읽기 op는 파일을 만들지 않는다).
   - `"memories"`: `"empty"`와 같이 만든 뒤 `setup.calls`로 기억을 넣는다.
4. `setup.calls`를 차례로 돌린다. 각 `{op, input}`을 `orbit-mem host <op>`에 위 `input` 규칙으로 주고, 종료 `0`이어야 한다. 각 stdout의 JSON을 차례대로 모아 둔다(`$calls[N]`이 가리킨다). `memory_save`는 DB가 없으면 만든다.
5. `setup.meta`가 있으면 calls 뒤에 DB의 `meta(key, value)` 표에 직접 쓴다. 키가 있으면 값을 바꾼다. 예 `{"schema.version": "99"}`는 이 실행 파일보다 새 판의 DB가 된다.

   ```sql
   INSERT INTO meta(key, value) VALUES('schema.version', '99')
     ON CONFLICT(key) DO UPDATE SET value = excluded.value;
   ```
6. `input`을 `orbit-mem host <op>`의 stdin으로 주고 끝날 때까지 기다린다.
7. 종료 코드가 `exit`와 같고, stdout이 JSON 값 하나이며 `output`과 맞아야 한다.

`cwd`의 폴더(`/tmp/orbit-contract`)는 없어도 된다. 오류의 `error` 글은 언어 설정을 따르므로 짝은 늘 `"$string"`으로 둔다.

## 앞선 호출 가리키기

`input`이나 뒤 `setup.calls`의 입력 안에서 문자열 값 `"$calls[N].경로"`는 `setup.calls[N]` 출력 JSON의 그 경로 값으로 바꾼다(예 `"$calls[0].result.memory.id"`). 경로는 `.키`와 `[번호]`만 쓴다. 가리킨 곳이 없으면 짝이 실패한다. 그 입력보다 앞선 호출만 가리킬 수 있다.

## 대조와 자리표

객체는 키가 정확히 같아야 한다(빠진 키도 더 있는 키도 다르다). 배열은 길이와 차례가 같아야 한다. 그 밖의 값은 JSON 값으로 같아야 한다. `output` 안의 문자열 중 아래 자리표만 값 하나를 대신한다.

| 자리표 | 맞는 값 |
| --- | --- |
| `"$string"` | 아무 문자열(빈 문자열 포함) |
| `"$nonEmptyString"` | 공백만이 아닌 문자열 |
| `"$number"` | 아무 숫자 |
| `"$array"` | 아무 배열(빈 배열 포함) |
| `"$nonEmptyArray"` | 원소가 하나 이상인 배열 |
| `"$any"` | 아무 값. 그 키는 있어야 한다 |

그 밖의 `$`로 시작하는 문자열은 자리표가 아니라 그 글자 그대로 대조한다.

기억이 있는 짝(`setup.db`가 `"memories"`)의 `context`·`recall` 성공 결과는 건너뛴 까닭(`skipped`)이 없으면 `text`를 `"$nonEmptyString"`, `memoryIds`를 `"$nonEmptyArray"`로 둔다. 빈 결과로 통과하지 않게 하려는 것이다. `call` 짝은 결과의 봉투(성공·오류·도구 이름)만 대조하고 도구 결과는 `"$any"`로 둔다.

공통 칸 `idempotencyKey`는 `call`의 `memory_save`에서 `args`에 `idempotencyKey`가 없을 때만 `args`에 합친다(`args`가 이긴다). 같은 키·같은 인자로 다시 부르면 한 번만 적용하고 그 기억을 지금 상태로 다시 돌려준다(`call-memory_save-idempotent`). 같은 키에 다른 인자는 도구 오류(`tool`)다. 저장할 기억과 비슷한 기억이 있으면 `memory_save`는 저장하지 않고 성공(종료 `0`)으로 고르기를 돌려주고(`call-memory_save-similar`) (`call memory_save`는 종료 `0`이어도 `result.saved`가 `false`면 저장되지 않았으므로, 호출자는 `saved`를 확인하고 `false`면 `similar`·`choices`를 보고 `resolve`를 넣어 다시 부른다), `args.resolve`로 고른 것을 적용한다(`call-memory_save-resolve`). 막지 않고 저장했는데 같은 범위에 가까운 기억(비슷함 점수가 설정 `saveNearMin` 이상)이 있으면 `result.near`에 그 id·제목을 최대 3개 한 줄로 붙인다(`call-memory_save-near`). 없으면 그 키가 없다. 사용자 말 규칙·결정을 다른 사용자 말로 바꾸려는 저장도 아무것도 쓰지 않고 성공으로 돌려준다: `result.saved`가 `false`이고 `result.confirm`에 옛 기억의 id·제목·요지와 사용자에게 물을 말(`ask`)이 실린다(`call-memory_save-confirm`). 사용자가 맞다고 하면 `args.resolve` `supersede:<id>`와 사용자 답 그대로인 `args.confirmQuote`로 다시 부른다. 그 답이 요청의 `session`에서 물은 뒤의 사용자 발언 기록에 있을 때만 대체하고, 아니면 `result.warnings`에 사유를 싣고 다시 묻는다. `confirmQuote`를 `supersede:<id>` 없이 주면 도구 오류다. 결과 꼴은 MCP `memory_save`와 같고 짝은 봉투만 대조한다.

공통 칸 `trust`는 글 하나(`owner`·`agent`·`untrusted`·`system`)다. `call`의 저장이 남기는 출처 등급을 이번 호출만 그 값까지 낮춘다(`call-memory_save-trust-lowered`). 통로의 상한(host call은 `agent`)보다 올리지는 못한다. 다른 꼴(객체·숫자·배열)이나 모르는 값은 어느 op에서든 사용법 오류(종료 `2`)다(`usage-bad-trust`).

`version`의 결과에는 `contract`(이 호출이 말한 판)와 `contracts`(이 실행 파일이 받는 판의 목록)가 있다.

## 종료 코드와 오류 꼴

| 종료 코드 | 뜻 |
| --- | --- |
| `0` | 성공. 회상 op의 빈 결과(`skipped`: `no-db`·`schema-newer`·`schema-older`·`origin`·`not-person`·`cleanup-agent`)도 성공이다. |
| `1` | 사용법이 아닌 오류: `contract`, `timeout`, `no-db`, `schema-newer`, `schema-older`, `unknown-tool`, `tool`, `internal`. |
| `2` | 사용법 오류(`usage`): JSON 객체가 아닌 입력, 모르는 op, 모르는 값, 빠진 칸. |

오류는 `{"error": 글, "code": 코드}`이고 다음 칸이 더 붙을 수 있다.

- `name`: `call`의 도구 오류(`tool`)·`unknown-tool`·DB 상태 오류(`no-db`·`schema-newer`·`schema-older`)에서 그 도구 이름.
- `mayHaveApplied`: 쓰기 도구(`memory_save`·`memory_update`)의 `timeout`에만 `true`로 붙는다. 한도를 넘긴 계산도 끝까지 돌아 쓰기가 커밋될 수 있다는 뜻이다. 호출자는 다시 쓰기 전에 `memory_find`·`memory_get`으로 반영됐는지 본다. 읽기 도구와 다른 op의 `timeout`에는 이 칸이 없다. 한도를 넘긴 뒤 나온 결과는 늘 `timeout`이다(결정적).

## 위임 글

서브에이전트에게 일을 맡기는 도구 직전의 `tool-context`에 `task`(위임 글)와 `agentKind`(서브에이전트 종류)를 실으면, 결과는 `task`가 없을 때와 같고(그 도구에 걸린 기억) 위임 글의 앞 2,000자를 세션 상태에 적는다(`tool-context-delegation`). 서브에이전트가 시작할 때의 `context`(`audience` `subagent`)는 `task`가 없으면 같은 `session`·같은 `agentKind`에서 먼저 적힌, 아직 다른 `agent`가 가져가지 않은 위임 글을 가져가 그 글로 묶음을 만든다(`context-subagent-delegated`). 같은 `agent`가 다시 부르면 가져간 글을 다시 쓴다. `task`가 있으면 그 글을 쓰고 적힌 위임 글은 건드리지 않는다(`context-subagent-task`). 짝이 없으면 상시 핵심 제목 줄만이다(`context-subagent`). `reset`·`session-end`는 그 세션의 위임 글을 지운다. 묶음은 위임 회상(2,400자 이하) 뒤 상시 핵심 제목 줄(600자 이하)이고 `budget.limit`은 3,000이다.

선택 칸 `agentType`은 서브에이전트 안에서 도는 호스트 훅(도구 직전)의 에이전트 종류다(`agent`와 함께 온다). 일을 맡길 대상을 가리키는 `agentKind`와 다른 칸이고, 메인 세션의 요청에는 없다. `agentType`이 정리 에이전트(`orbit-mem:cleanup`, 앞뒤 공백·대소문자 무시)이면 `tool-context`는 `skipped: "cleanup-agent"`로 빈 문맥을 낸다. `context`(`audience` `subagent`)도 `agentKind`가 정리 에이전트이면 같다. 그 밖의 서브에이전트에서 낸 주입 사건에는 에이전트 종류가 `agentType`으로 남는다.

## 도구 입력

`tool-context`의 `toolInput`은 계약 1의 선택 칸이다(계약 버전은 그대로 1이다). 부르려는 도구 입력의 글 하나로, Bash면 명령, Edit·Read·Write면 `file_path`, 그 밖의 도구면 입력 객체의 문자열 값을 적힌 차례로 빈칸 하나로 이어 붙인 것이고, 앞뒤 빈칸을 떼고 2,000자에서 자른다. 줄 수 없으면 칸을 빼거나 빈 문자열로 둔다. 그러면 결과는 이 칸이 없던 때와 같다(도구 이름만으로 판정).

기억의 도구 트리거(`memory_save`의 `tools`)는 도구 이름 뒤 괄호에 입력 조건을 달 수 있다: `Bash(git commit)`, `Edit(package.json)`. 조건이 달린 트리거는 `toolInput`에 조건 낱말이 있을 때만 걸린다. `toolInput`은 `;`·`&`·`|`·줄바꿈에서 명령 조각으로 자르고, 조건은 한 조각 안에서만 맞춘다. 조각과 조건은 빈칸·따옴표·셸 기호(`< > ( ) = ,`)·경로 구분자(`/ \`)에서 낱말로 나누고(하이픈·점·밑줄은 낱말 안의 글자다), 대소문자를 가리지 않는다. 조건을 빈칸으로 나눈 덩이들이 한 조각 안에 같은 차례로 나오면 맞고, 사이에 다른 낱말이 있어도 된다. 한 덩이 안의 경로 조각(`src/app`)은 입력에서도 바로 이어져야 한다. 그래서 `Bash(git commit)`은 `git commit -m x`·`git -C /w commit`에는 걸리고 `ls`·`git commit-tree`·`git status; ls commit`에는 걸리지 않으며(`tool-context-input`), `Edit(src/app)`은 `/w/src/app/x.ts`에는 걸리고 `/w/src/lib/../app/x.ts`에는 걸리지 않는다. 낱말이 없는 조건, `*`나 `; & |`가 든 조건, 제로폭 문자 같은 보이지 않는 글자가 든 조건은 저장할 때 거절된다. `toolInput`이 없으면 조건이 달린 트리거도 도구 이름만으로 걸린다. 설정 `toolInputGate`가 켜져 있으면(기본값이 켬이다) 확정된 규칙이 아닌 기억은 `toolInput`과의 회상 점수가 `toolInputMinScore` 이상일 때만 든다. 도구 입력의 글은 결과·표시·사건 어디에도 남지 않는다.

## 세션과 사용자 말

`call`의 `memory_save`는 요청의 `session`을 저장의 세션으로 쓴다. AI가 배운 기억은 세션도 날도 서로 다른 두 번 나와야 스스로 확정되므로(하위 에이전트는 부모 세션으로 센다), 세션을 모르는 호출은 모두 한 세션으로 센다. 출처 `quote`의 `excerpt`는 사용자 발언 기록과 대조한다: 맞으면 사용자 말, 기록에 없으면 출처를 `session`으로 낮춰 후보로 저장하며 `result.warnings`로 알리고, 기록이 하나도 없으면 사용자 말로 받고 「사용자 말 대조 못 함」으로 알린다. 그 기록은 `recall` op가 남긴다: 사람이 쓴 요청(`origin`이 비었거나 `user`이고 호스트의 틀이 아닌 글)의 낱말 조각 해시만 30일 보관하고 원문은 남기지 않으며, 설정 `recall`이 `off`여도 남는다. 그 밖의 `origin`이나 사람 글이 아닌 요청(`skipped`)은 남기지 않는다.

## 대화 기록

`recall`의 `trail`은 계약 1의 선택 칸이다(계약 버전은 그대로 1이다). 호스트가 남기는 그 세션의 대화 기록 파일의 절대 경로 하나다. 사람이 쓴 요청이고 `session`이 있으면, 결과를 낸 뒤 기록 단계에서 그 파일의 아직 읽지 않은 줄을 읽어 요청 글로 오지 않는 사람의 말(작업 도중 보낸 글, 질문 카드에서 고른 선택지 이름과 직접 쓴 글)을 같은 `session`의 사용자 발언 기록에 남긴다. 도구 결과, 훅이 넣은 문맥, 작업 알림, 다른 세션·에이전트의 글, 시스템 알림은 남기지 않는다. 요청 글과 같은 글을 기록에서 다시 읽어도 한 번만 남는다. 세션마다 어디까지 읽었는지(파일 경로, 바이트 위치, 마지막 줄의 해시)를 DB에 두고 다음 `recall`은 그 뒤만 읽는다. 처음 읽을 때는 파일 끝에서 4 MiB만 거슬러 읽는다. 한 번에 기록하는 양은 발언 32개·낱말 8,000개까지이고, 넘으면 기록한 줄까지만 읽은 것으로 두어 다음 `recall`이 이어 읽는다. 지금 읽을 줄 꼴을 아는 것은 Claude Code의 대화 기록(JSONL)뿐이다. 경로가 없거나, 파일이 아직 없거나, 읽지 못하면 건너뛰고 결과는 이 칸이 없을 때와 같다(`recall-trail`).

`trail` op는 `recall`과 같은 읽기만 한다(회상·주입·활동 기록 없음). 입력은 `host`·`session`·`trail`이고 결과는 `{"ok": true}`다. 호스트가 턴이 끝날 때 불러, 작업 도중 보낸 글처럼 요청 훅 때는 아직 기록에 없던 사람의 말을 다음 요청 전에 남긴다. 요청 훅이 이미 남긴 같은 글은 다시 남지 않는다. 한 번 부를 때 한 번 읽고, 양의 상한에 걸려 남긴 줄은 다음 읽기가 이어 읽는다. `session`이나 `trail`이 없거나 파일이 없거나 읽지 못하면 건너뛰고 `{"ok": true}`다(`trail-ok`). DB가 없으면 `no-db` 오류다.

## 정리 에이전트 허용

`gate` op는 호스트가 에이전트를 띄우기 직전에 그 호출을 묻지 않고 띄워도 되는지 답한다. 입력은 `agentKind`(호스트가 부르는 에이전트 종류 그대로)와 `task`(에이전트에게 주는 글)이고 결과는 `{"allow": true|false}`다. `allow`는 `agentKind`가 정확히 `orbit-mem:cleanup`이고 `task` 안의 정리 잠금 표가 살아 있을 때(발급됨·끝나지 않음·만료 안 됨)만 `true`다. 표 후보는 `task`에서 base64url 글자(`A-Z a-z 0-9 - _`)가 이어진 덩이 가운데 정확히 43자이고 32바이트로 풀리는 것이며, 앞에서부터 4개까지만 본다. 다른 종류(`gate-other-agent`, 이때는 DB를 열지 않는다)나 표가 없거나 DB에 없는 표(`gate-no-ticket`)는 `false`, DB가 없거나 읽지 못하는 버전이면 오류다. 호스트는 `false`와 오류를 「결정 없음」으로 다루고 거부로 다루지 않는다. 표 원문은 결과·사건·오류 어디에도 남지 않는다.

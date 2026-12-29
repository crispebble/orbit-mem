# host 계약 v3 짝 파일

계약 3은 계약 2에 선택 칸 두 개(`where`, `evidence`)를 더한 것이다. 이 폴더에는 더한 것의 짝만 있다. 계약 2의 짝(`contract/host/v2/`)은 `contract`만 3으로 바꾸면 계약 3에서도 그대로 맞는다. 짝의 꼴, 돌리는 차례, 자리표, 종료 코드는 [v2 README](../v2/README.md)와 같다.

기억 DB와 같은 컴퓨터에서 부르는 어댑터는 두 칸이 필요 없다. 계약 2로 부르면 된다. 계약 1과 2의 요청에 이 칸들이 있으면 없는 것으로 읽는다.

## where

세션 폴더를 부른 쪽의 컴퓨터가 판정한 결과다. 있으면 그대로 쓰고, 폴더를 열거나 git을 부르지 않는다. `cwd`는 활동 기록에만 남는다.

| 칸 | 뜻 |
| --- | --- |
| `key` | 꼭 있어야 한다. `kind`가 `remote`면 git 원격 키(`host/owner/repo`), `folder`면 폴더의 실제 절대 경로 |
| `kind` | 꼭 있어야 한다. `remote` 또는 `folder`. 원격이 폴더 경로인 저장소는 `folder`다 |
| `dir` | 세션 폴더의 실제 절대 경로. `folder`에서 비우면 `key`의 폴더 |
| `home` | 그 컴퓨터의 홈 |
| `foldCase` | 그 컴퓨터가 폴더 이름의 대소문자를 가리지 않으면 `true` |
| `git` | 폴더가 git 저장소 안이면 `true` |
| `temp` | 임시 폴더 아래면 `true` |
| `products` | 그 컴퓨터의 제품 지도가 폴더에 정한 제품 `{name, names}`의 목록. 있으면 받는 쪽의 제품 지도를 보지 않는다. 빈 배열은 제품이 없다는 뜻이고, 칸이 없으면 받는 쪽의 지도로 정한다 |

- 경로는 `/`로 시작하거나 드라이브 글자로 시작한다(`C:\src\app`). 역슬래시는 `/`로 읽는다.
- git이 답하지 않아 판정이 추측이면 보내지 않는다. 기억이 틀린 저장소에 묶이는 것을 막는다.
- 도구 인자의 폴더 경로(`memory_save`의 `project`, `activity_find`의 `project`)는 부르는 쪽이 키로 바꾼다. `memory_save`는 `appliesTo: "repo:<키>"`, `activity_find`는 `project: "project:<키>"`다.
- 다른 컴퓨터의 요청을 받는 서버에서는 `cwd`가 있고 `where`가 없는 `context`, `recall`, `tool-context`, `call`, `session-end`가 사용법 오류(빠진 칸 `where`)다. `cwd`도 `where`도 없으면 폴더가 없는 세션이다. `orbit-mem host`는 자기 컴퓨터에서 도는 명령이라 `cwd`를 직접 판정한다.

## evidence

`call`의 `memory_save`에서, 출처가 가리키는 파일을 부른 쪽의 프로그램이 읽어 본 결과다. 도구 인자가 아니므로 AI가 스스로 넣을 수 없다. 어댑터도 AI가 준 값을 여기에 옮기면 안 된다.

| 칸 | 뜻 |
| --- | --- |
| `rechecked` | 검증 출처(`verification`)의 발췌가 그 파일에 있는 것을 확인했으면 `true` |
| `hash` | 파일 출처(`file`)의 SHA-256, 소문자 16진수 64자 |

파일을 직접 읽을 수 있는 `orbit-mem host`는 스스로 읽고 이 칸을 쓰지 않는다. `idempotencyKey`의 비교에는 들지 않는다. 같은 저장을 다시 보낼 때 파일이 바뀌었어도 같은 저장이다.

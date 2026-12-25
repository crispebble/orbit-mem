# orbit-mem 0.25.0 — 기본 검색 모델 확장팩: 작업 계획

설계: Atlas 「설계 · orbit-mem — 검색 모델 확장팩」, 승인 2026-12-25 — https://atlas.onidot.dev/w/0s471qc3pfgg2/pages/0smvp7betez8v (이 계획은 2단계: 수용 기준 1~22와 29~32)
상태: 승인 (2026-12-25, 질문 카드 「승인, 끝까지 진행」). 저장 위치: 이 저장소 `docs/plans/2026-12-25-search-pack-plan.md`, 작업 브랜치 `feat/search-pack`.
기준 코드: main `aad5525`(0.24.0에 결함 수정을 더한 것). 경로는 저장소 기준이다. 「기준 n」은 설계의 수용 기준 번호이고, 한 줄로 줄인 글이 끝의 「기준과 작업」 표에 있다.

## 목표

원하는 사람이 명령 하나로 검색 모델 확장팩을 설치해, 말을 바꿔 물어도 필요한 기억이 자동으로 뜨게 하고 0.25.0으로 낸다. 설치하지 않은 사람에게는 아무것도 바뀌지 않는다.

## 먼저 확인한 것

| 설계가 기댄 것 | 결과 |
| --- | --- |
| Go에서 cgo 없이 ONNX Runtime 1.32.0을 부를 수 있다 | 된다(purego 0.11.3, 애플 실리콘 맥). 네 플랫폼으로 빌드도 된다. Windows는 라이브러리를 여는 함수만 다르다. 시험판은 Linux arm64와 x64 컨테이너에서도 돌았다 |
| 모델을 다시 변환하면 같은 결과가 나온다 | (질문 무게로 나누기 전 값) 원본 정밀도에서 모델 설명서의 점수 61.85, 24.94, 10.83과 같다. 무게를 줄이면 애플 실리콘과 Linux arm64에서 62.65, 24.06, 10.84, Linux x64에서 63.00, 24.76, 10.82다. 원본과의 코사인은 중앙 0.9934다 |
| 한 모델로 모든 플랫폼에서 맞는다 | 8비트 무게로는 아니었다. VNNI가 없는 x64에서 곱셈이 넘쳐 점수가 0, 20.11, 1.21로 틀렸다. 무게를 7비트 범위로 줄이면(`reduce_range`) 맞고, 품질과 기준값은 8비트와 같다 |
| 계산 결과가 늘 같다 | 아니었다. SME가 있는 칩에서 ONNX Runtime의 KleidiAI 코드가 도는 중에 신호가 오면 결과가 오류 없이 틀린다. 1,503건에 1건꼴이었고, 신호를 2ms마다 보내면 C로 만든 것도 120건 모두 틀렸다. `mlas.disable_kleidiai=1`이면 0건이다. 4스레드에서 시간은 1.4~1.8배로 늘고 메모리는 100MB 준다 |
| 0.24.0의 키워드 점수에서도 비율 4가 맞다 | 맞다. 비율 2~8은 결과가 거의 같다 |
| 기준값을 이 PC의 지난 요청으로 맞춘다 | 맞지 않다. 활동 기록에는 세션의 첫 요청과 마지막 요청만 있어 긴 글이 많고, 긴 요청은 점수가 높다. 이렇게 맞추면 자동 표시 적중이 33건에서 20건으로 떨어진다. 설계가 정한 한도(줄 수 차이 20%)도 넘는다(38%) |
| 벡터를 일부만 채운 동안에도 지금보다 나쁘지 않다 | 나쁘지 않다. 개발용 자료에서 벡터를 0, 25, 50, 75, 100% 채우면 자동 표시 적중이 19, 23, 26, 29, 33건이고 요청당 무관한 줄은 0.77, 0.77, 0.74, 0.68, 0.60줄이다 |
| 요청 훅이 30ms 넘게 늦어지지 않는다 | 벡터 파일을 열고 모두 읽어 계산하는 데 1,580건에서 7ms, 5,000건에서 20ms다 |

개발용 자료에서 잰 효과다. 출시 판정은 새 자료로 따로 한다(T10).

| 재는 것 | 0.24.0 | 확장팩 |
| --- | --- | --- |
| 실제 요청 68건 가운데 필요한 기억이 자동으로 뜬 것(줄 수는 요청당 1.62줄로 같음) | 19 | 33 |
| 요청당 무관한 줄 | 0.77 | 0.60 |
| 기억이 필요 없는 요청 52건 가운데 아무것도 안 띄운 것 | 28 | 37 |
| 바꿔 말한 질문 80개의 상위 8개 적중(질문 그대로) | 33 | 62 |
| 같은 질문을 AI가 검색할 때의 1위 적중 | 49 | 62 |
| 지난 검색 343건의 상위 8개 적중 | 315 | 309 |

## 설계에서 바꾸는 것

1. 자동 표시의 기준값은 이 PC의 지난 요청으로 맞추지 않고, 확인한 값(확실 10.17, 후보 8.14)을 본체에 넣어 쓴다. 기억을 100, 200, 400, 800, 1,580건으로 줄여 봐도 줄 수가 지금 규칙과 비슷하고(0.48~1.62줄, 지금 0.38~1.62줄) 적중은 늘 더 많았다. PC마다 맞추는 일은 점수 크기를 모르는 모델을 연결하는 3단계로 옮긴다.
2. 기준값과 비율은 확장팩이 아니라 본체의 목록 파일에 둔다. 본체의 점수 방식에 번호를 두고 목록의 줄마다 그 번호를 적어, 번호가 다르면 그 기준값을 쓰지 않는다(기준 19).
3. 벡터만으로 나오는 기억의 하한을 후보 기준값의 절반(4.07)에서 후보 기준값(8.14)으로 올린다. 맞는 기억이 없는 짧은 검색어 40개에서 결과 줄이 절반이면 평균 3.88줄, 후보 기준값이면 키워드만 쓸 때와 같은 2.90줄이었다. 짧은 표현 320개의 정답은 어느 쪽이든 하나도 다르지 않았다.
4. 판정에 쓰는 실제 요청은 「설계 뒤의 요청」 대신 「개발에 쓰지 않은 요청」으로 한다. 설계가 오늘이라 새 요청이 모자란다. 요청 시각에 있던 기억만 보이게 해 잰다.
5. 서버의 모델 내용이 몰래 바뀌었는지 하루 한 번 보는 일과, Intel 맥에 보일 「주소 연결」 안내는 주소 연결이 생기는 3단계로 옮긴다. 2단계의 Intel 맥에서는 쓸 수 없는 까닭만 보인다(기준 4의 일부).
6. 함께 도는 옛 버전은 0.23.0과 0.24.0을 모두 본다(기준 21).

## 구조

```mermaid
flowchart LR
  subgraph 본체 orbit-mem
    CMD[cmd/orbit-mem<br/>조립, pack 명령] --> PACK[internal/pack<br/>설치, 벡터 파일, 채우기]
    CMD --> INJ[internal/inject<br/>자동 표시]
    INJ --> MEM[internal/memory<br/>점수 합치기]
    PACK --> MEM
  end
  subgraph 확장팩
    ENC[cmd/orbit-mem-encoder] --> ORT[internal/ort<br/>purego + ONNX Runtime]
  end
  PACK --> SP[internal/sparse<br/>단어표, 벡터 꼴, 점수]
  PACK --> MAN[internal/pack/manifest<br/>pack.json]
  ENC --> SP
  ENC --> MAN
  PACK -. 표준 입출력 .-> ENC
```

실행기는 `internal/pack`을 import하지 않는다. 설치 코드의 네트워크 패키지가 딸려 오기 때문이다. 함께 쓰는 `internal/sparse`와 `internal/pack/manifest`는 표준 라이브러리만 쓴다.

| 바뀔 것 | 고른 구조 | 고르지 않은 것과 까닭 |
| --- | --- | --- |
| 모델과 그 버전 | `pack.json`(확장팩 안)과 목록 파일(본체 안). 코드에는 모델 이름이 없다 | 모델마다 코드 분기: 바꿀 때마다 본체 코드를 고친다 |
| 글을 벡터로 바꾸는 방법(3단계에 주소 연결이 붙는다) | `internal/pack`의 `Encoder` 포트 하나. 지금 구현은 실행기 하나 | 실행기를 직접 부르기: 3단계에서 채우기 코드를 다시 쓴다 |
| 뜻 점수를 주는 쪽 | `internal/memory`의 함수 타입 `MeaningFunc`. 조립 지점이 넣는다 | `memory`가 `pack`을 import: 기억 저장소가 확장팩을 알게 된다 |
| 벡터의 종류(3단계에 밀집 벡터가 붙는다) | 지금은 희소 하나라 인터페이스를 만들지 않는다. `pack.json`의 `kind`만 적는다 | 미리 만든 점수 인터페이스: 두 번째 종류의 계산을 아직 모른다 |

늘 지켜져야 할 것과 지키는 곳:

| 문장 | 지키는 곳 |
| --- | --- |
| 벡터를 만든 글과 지금 기억의 글이 다르면 그 벡터는 점수에 들어가지 않는다 | `memory`가 점수를 합칠 때 글 해시를 견준다. 채우기가 늦어도 성립한다 |
| 쓸 벡터가 없는 기억은 확장팩이 없을 때와 같은 점수와 문턱으로 판정한다 | `memory`가 기억마다 합친 점수인지(`Combined`)를 표시하고, 자동 표시는 그 표시로 문턱을 고른다 |
| 지문이 다른 벡터끼리는 비교하지 않는다 | 벡터 파일의 모든 읽기가 지문을 조건으로 받는 함수 하나를 지난다 |
| 확장팩의 어떤 문제도 저장, 검색, 요청을 실패시키지 않는다 | `MeaningFunc`는 오류를 돌려주지 않는다. 문제가 있으면 `nil`이고 그 검색은 키워드로 끝난다 |
| 영구 삭제한 기억의 벡터는 남지 않는다 | `forget`이 지우고, 채우기는 쓴 뒤에 기억이 아직 있는지 다시 본다. 깨진 벡터 파일은 치워 두지 않고 지운다 |
| 확장팩이 없으면 새 파일이 생기지 않고 결과가 같다 | 조립 지점은 늘 `MeaningFunc`를 넣고, 그 함수가 부를 때마다 설정을 읽는다. `searchPack`이 없으면 아무 파일도 열지 않고 `nil`을 준다 |

## 파일

| 파일 | 맡는 것 | 작업 |
| --- | --- | --- |
| 새 `internal/sparse/`, 새 `internal/pack/manifest/`, 새 `scripts/pack/vocab.py` | 단어표, 벡터 꼴, 점수, 설명 파일 | T1 |
| 새 `internal/memory/meaning.go`, `store.go`·`recallmatch.go`의 부르는 자리 | 뜻 점수와 키워드 점수 합치기, 벡터로 만들 글과 해시 | T2 |
| 새 `internal/ort/`, 새 `cmd/orbit-mem-encoder/`, `go.mod`·`go.sum` | ONNX Runtime 부르기, 실행기 | T3 |
| 새 `internal/pack/`(`vectors.go`, `encoder.go`, `runner.go`, `fill.go`, `searcher.go`, `catalog.go`·`catalog.json`), `internal/config/config.go`, `cmd/orbit-mem/nohost_test.go` | 벡터 파일, 채우기, 검색 때 점수, 설정 칸 | T4 |
| `internal/mcpserver/server.go`, `internal/inject/`(`inject.go`, `candidate.go`, `diagnose.go`), `internal/host/ops.go`·`service.go`, 새 `cmd/orbit-mem/pack_wiring.go`, `memory_cmds.go`·`host_cmd.go`·`thin_cmds.go`·`why_cmd.go`·`backup_cmd.go`의 조립 자리, `internal/i18n/locales/`(`why`와 `forget`의 글) | 본체에 잇기 | T5 |
| 새 `internal/pack/check.go` | 지난 검색으로 전후 비교 | T7 |
| 새 `scripts/pack/`의 나머지 | 모델 변환과 묶음 만들기 | T8 |
| 새 `cmd/orbit-mem/pack_cmd.go`, 새 `internal/pack/`(`download.go`, `install.go`, `health.go`), `ops_cmds.go`, `update_cmd.go`, `main.go`, `memory_cmds.go`의 `config show`와 세션 알림, `internal/i18n/locales/` | 명령, 내려받기, 상태 알림 | T6 |
| `README.md`, 메모리 스킬 정본 | 설명 | T9 |
| `internal/pack/catalog.json`의 실제 값, 버전 파일 | 묶음 확정, 릴리스 | 묶음 확정, T11 |

## 순서와 병렬 묶음

- 묶음 A = {T1, T2}, 묶음 B = {T3, T4}, 묶음 C = {T5, T7, T8}, 그다음 T6 → T9 → 통합 리뷰 → 묶음 확정 → T10 → T11.
- 합치는 차례: T1, T2 / T3, T4 / T5, T7, T8.
- T3은 T1을, T4는 T1과 T2를, T5·T7은 T4를, T8은 T3을, T6은 T4·T5·T7을 쓴다.
- T3의 끝 조건에 쓸 시험용 확장팩 폴더는 진행자가 이미 변환해 둔 모델과 T1의 `vocab.py`로 만들어 준다. T8이 정식 스크립트로 다시 만들어 결과가 같은지 본다.

## 고정한 규약

확장팩 폴더 `ORBIT_HOME/packs/<이름>/<버전>/`:

| 파일 | 쓰임 |
| --- | --- |
| `pack.json` | 설명 파일 |
| `orbit-mem-encoder`(Windows는 `.exe`) | 실행기 |
| `body.onnx`, `head.onnx` | 무게를 7비트 범위의 정수로 줄인 몸통 모델과 머리 모델 |
| `vocab.bin` | 단어표. 본체는 질문에, 실행기는 기억 글에 쓴다 |
| `lib/libonnxruntime.dylib`, `lib/libonnxruntime.so`, `lib/onnxruntime.dll` 가운데 그 플랫폼의 것 | 실행 엔진 |
| `NOTICE`, `LICENSES/` | 라이선스 고지 |

`pack.json`: `protocol`(1), `name`, `version`, `kind`(`sparse`), `model`(이름, 주소, 커밋), `license`, `languages`, `maxTokens`(512), `scale`(3.52), `minMemoryMB`(8192), `files`(경로, 크기, SHA-256), `selfCheck`(질문 하나, 글 셋, 점수 셋. 점수는 `sparse.Query.Score`가 주는 값이고 이 모델은 8.973, 3.446, 1.553이다). 읽고 검사하는 코드는 `internal/pack/manifest` 하나다.

지문: `kind`, `name`, `version`, `maxTokens`, `scale`, 글 규칙 번호, `body.onnx`·`head.onnx`·`vocab.bin`의 SHA-256을 이은 글의 SHA-256 앞 16자.

실행기 규약 1판. 줄마다 JSON 하나다.

| 방향 | 꼴 |
| --- | --- |
| 띄우기 | `orbit-mem-encoder --pack <확장팩 폴더>` |
| 실행기 → 본체, 준비되면 한 번 | `{"protocol":1,"ready":true}` |
| 본체 → 실행기 | `{"id":1,"text":"…"}` |
| 실행기 → 본체 | `{"id":1,"vector":"<base64>"}` 또는 `{"id":1,"error":"…"}` |
| 끝내기 | 표준 입력이 닫히면 종료 코드 0. 준비에 실패하면 까닭을 표준 오류에 쓰고 1 |

벡터 꼴: (단어 번호 u16 작은 끝 먼저, 세기 u8)을 단어 번호 차례로 최대 512개, 1,536바이트까지. 세기 = 반올림(값 ÷ `scale` × 255), 0이면 뺀다.

벡터로 만들 글: 제목, 주제, 태그(`wordTags`를 거친 것), 별칭, 본문을 빈 것을 빼고 줄바꿈으로 잇는다. 글 해시는 글 규칙 번호와 이 글의 SHA-256 앞 16바이트다. 이어받은 별칭은 넣지 않는다.

점수:

- 표현 하나의 벡터 점수 = Σ(질문 단어의 무게 × 기억의 값) ÷ √(질문 단어 무게의 합, 1보다 작으면 1). 표현이 여러 개면 평균이다.
- 합친 점수 = 벡터 점수 + 4 × 지금의 키워드 점수. 쓸 벡터가 있는 기억에만 쓴다.
- 눈금 맞추기: 후보 기준(8.14)이 0.2, 확실 기준(10.17)이 0.3이 되는 꺾인 직선이고 0.3 위는 같은 기울기로 잇는다. 이 눈금의 점수를 지금의 순서 규칙(점수 칸 0.05, 이 장소 먼저, 사용자 말 먼저)에 그대로 넣는다.
- 쓸 벡터가 없는 기억(아직 안 채움, 글이 바뀜, 건너뜀, 현재값이 아님)의 점수는 지금의 키워드 점수 그대로다. 이 점수는 이미 0.3과 0.2의 눈금이다.

벡터 파일 `ORBIT_HOME/search-vectors.db`(`user_version` 1):

```sql
CREATE TABLE models(fingerprint TEXT PRIMARY KEY, name TEXT NOT NULL, version TEXT NOT NULL,
  error TEXT NOT NULL DEFAULT '', error_at INTEGER NOT NULL DEFAULT 0, told_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE vectors(fingerprint TEXT NOT NULL, memory_id TEXT NOT NULL, text_key BLOB NOT NULL, v BLOB NOT NULL,
  PRIMARY KEY(fingerprint, memory_id)) WITHOUT ROWID;
CREATE TABLE skips(fingerprint TEXT NOT NULL, memory_id TEXT NOT NULL, text_key BLOB NOT NULL, tries INTEGER NOT NULL,
  error TEXT NOT NULL, PRIMARY KEY(fingerprint, memory_id)) WITHOUT ROWID;
```

설정: `config.json`에 `"searchPack": {"name": "…", "version": "…", "on": true}`. 없으면 확장팩이 없는 것이다. 어느 모델을 쓰는지는 이 값 하나가 정한다.

잠금: OS 파일 잠금 `ORBIT_HOME/search-vectors.lock`. 지우는 폴더 밖에 두고 `remove`도 이 파일은 남긴다. 벡터 파일에 쓰는 것과 확장팩 폴더를 옮기거나 지우는 것은 모두 이 잠금을 쥐고 한다. `forget`의 한 줄 지우기만 예외다(기다리지 않는다).

## 모든 작업의 끝 조건에 들어가는 것

- `make test-light` 통과. 작업마다 적은 무거운 시험 통과. 무거운 층 전체(`make release-check`)는 T11에서 한 번 돈다.
- DB, 하위 프로세스, localhost 서버를 쓰는 시험은 `testtier.Heavy`를 부른다. `go test ./internal/testtier` 통과.
- 시험은 실제 모델을 쓰지 않는다. 작은 단어표와, 시험 실행 파일이 스스로 실행기 노릇을 하는 가짜 실행기를 쓴다.
- 실제 기억, 요청 글, 기억 DB를 저장소에 넣지 않는다. 시험은 임시 `ORBIT_HOME`만 쓴다.

## 작업

### T1 희소 벡터 계산과 설명 파일

- 역할: orbit-code:worker
- 검토: orbit-code:reviewer
- 끝 조건: `go test ./internal/sparse ./internal/pack/manifest`가 통과하고, 진행자가 `vocab.py`로 만든 실제 단어표로 글 2,000개 이상을 나눈 결과가 원본 도구(Hugging Face tokenizers)와 모두 같다.
- 결정:
  - 두 패키지 모두 표준 라이브러리만 쓴다. `sparse`는 파일도 열지 않는다.
  - `OpenVocab(b []byte) (*Vocab, error)`. 파일 꼴(정수는 모두 작은 끝 먼저): 머리글 8바이트 `OMVOCAB1`, 단어 수 u32, 특수 토큰 번호 `cls`·`sep`·`doc`·`unk` u16 넷, 단어마다 (글의 끝 오프셋 u32, 원래 번호 u16, 합친 번호 u16, 질문 무게 f32)를 단어 글의 바이트 차례로, 끝에 단어 글을 이은 것. 길이, 정렬, 오프셋이 어긋나면 오류다.
  - `(*Vocab) Document(text string, max int) []int64`: `[cls] [doc] 단어… [sep]`를 `max`개에서 자른다. 자를 때 `sep`도 잘린다(잰 방식과 같다).
  - `(*Vocab) Query(phrases []string) Query`, `(Query) Score(v []byte, scale float64) float64`: 위 「점수」의 식이다. 한 글에 같은 단어가 여러 번 나와도 한 번이다. 특수 토큰의 무게는 0이다. 글은 앞 4,000자만 본다.
  - `(*Vocab) Merge(raw []float32) []float32`: 원래 번호의 값들을 합친 번호의 최댓값으로 모은다. `Pack(weights []float32, scale float64) []byte`: 위 「벡터 꼴」이다. 512개를 넘으면 센 것부터 남기고, 같은 세기는 단어 번호가 작은 것을 남긴다.
  - 단어 나누기는 BertNormalizer(`clean_text`, 한자 띄우기, 소문자로 바꾸지 않음), BertPreTokenizer, WordPiece(접두 `##`, 한 단어 100자까지, 나눌 수 없는 단어는 `unk`)와 같다. 시험판 `go/sparseq/main.go`가 출발점이다.
  - `manifest`: `Read(dir string) (Manifest, error)`는 `pack.json`을 읽고 규약 번호, 필수 칸, 폴더 밖으로 나가는 경로를 검사한다. `(Manifest) Verify(dir string) error`는 파일마다 크기와 해시를, `(Manifest) Sizes(dir string) error`는 크기만 본다. `(Manifest) Fingerprint(textRule int) string`. 파일 이름은 위 표의 상수다.
  - `scripts/pack/vocab.py`: 원본의 `tokenizer.json`, 질문 쪽 `config.json`과 `model.safetensors`에서 `vocab.bin`을 만든다. 파이썬 표준 라이브러리만 쓴다.
- 시험: 작은 단어표로 한글, 영어, 한자, 기호, 제어 문자, 100자가 넘는 단어, 빈 글, 모르는 단어. 512개 자르기와 같은 세기의 차례. 깨진 단어표. 점수를 손계산과 비교. 설명 파일의 빠진 칸, 다른 규약 번호, 나쁜 경로, 틀린 해시. 지문에 드는 값과 파일이 하나라도 바뀌면 지문이 달라진다.
- 덮는 기준: 12, 13의 바탕

### T2 점수 합치기(`internal/memory`)

- 역할: orbit-code:worker
- 검토: orbit-code:reviewer
- 끝 조건: 아래 시험과 `go test ./internal/memory`가 통과하고, `Meaning`을 주지 않은 찾기와 회상의 점수와 순서가 지금과 같다.
- 결정:
  - `type Meaning struct { Scores map[string]MeaningScore; Keyword, Sure, Candidate float64 }`, `type MeaningScore struct { Value float64; TextKey string }`, `type MeaningFunc func(phrases []string) *Meaning`. `nil` 함수와 `nil` 결과는 키워드만이라는 뜻이다.
  - `FindInput.Meaning MeaningFunc`. `FindScored`가 읽기 트랜잭션을 열기 전에 자기 표현 목록(`phrases()`)으로 부른다. 빈 질의에서는 부르지 않는다.
  - 후보: 키워드로 맞은 기억과, 벡터 점수가 `Candidate` 이상인 기억. 읽어 온 기억의 `MeaningTextKey`가 `TextKey`와 다르면 그 기억에는 쓸 벡터가 없는 것이다. 벡터로만 들어온 기억이 이렇게 되면 뺀다. 판정은 단어 유사도를 더하기 전의 키워드 점수로 한다.
  - 쓸 벡터가 있는 기억은 단어 유사도까지 더한 키워드 점수로 합치고 눈금을 맞춰 `Hit.Score`에 넣고 `Hit.Combined = true`로 둔다. 나머지는 지금 점수 그대로다. 범위, 상태, 태그 거르기와 순서 규칙은 지금 것을 지난다.
  - `RecallHitsMeaning(prompt string, mean MeaningFunc) ([]RecallHit, error)`: 요청 회상 전용이다. 키워드 쪽 질의는 지금처럼 뜻 있는 낱말이고, `mean`에는 요청 글 그대로 하나를 넘긴다(찾기에 넘길 때 함수를 감싼다). `Hit`와 `RecallHit`에 `Combined bool`과 `Keyword float64`(합치기 전의 키워드 점수)를 둔다. 뜻 있는 낱말이 없으면 지금처럼 빈 결과다. 위임 회상, 저장 확인, 도구 직전 회상은 지금 함수를 그대로 쓴다.
  - `MeaningText(m Memory) string`, `MeaningTextKey(m Memory) string`, 상수 `MeaningTextRule = 1`, `ScoreRule = 1`을 공개한다. `ScoreRule`은 키워드 점수나 합치는 식이 바뀔 때 올린다. 키워드 점수의 상수(`rank.go`, `wordsim.go`, `synonyms.go`) 곁의 주석이 이것을 가리킨다.
- 시험(`meaning_test.go`): 키워드가 0인 기억이 벡터만으로 나온다. 하한 아래면 안 나온다. 글이 바뀐 기억과 벡터가 없는 기억은 점수와 `Combined`가 확장팩 없을 때와 같다. 일부만 벡터가 있는 상태의 순서. 다른 폴더와 대체된 기억은 벡터로 나오지 않는다. 눈금의 꺾이는 점 둘. 핵심에 올리거나 제품 이름만 바꾸면 해시가 같고, 제목·주제·태그·별칭·본문을 고치면 달라진다. `Meaning`이 `nil`일 때의 점수가 그대로다.
- 덮는 기준: 10, 14, 20의 바탕

### T3 실행기

- 역할: orbit-code:worker-deep (메모리와 외부 라이브러리를 직접 다룬다)
- 검토: orbit-code:reviewer
- 끝 조건: `go test ./internal/ort ./cmd/orbit-mem-encoder`가 통과하고, `CGO_ENABLED=0`으로 네 플랫폼이 빌드되며, 진행자가 시험용 확장팩 폴더로 돌려 자가 점검 점수와 5% 안쪽으로 맞고, 신호를 2ms마다 보내며 120건을 두 번 돌린 결과가 글자까지 같다.
- 결정:
  - `purego` v0.11.3을 `go.mod`에 더한다. 의존성 시험 둘: `go list -deps ./cmd/orbit-mem-encoder`에 `net`으로 시작하는 표준 패키지가 없고, `go list -deps ./cmd/orbit-mem`에 `purego`가 없다.
  - ONNX Runtime은 API 32판의 함수 표를 번호로 부른다. 세션 설정: 스레드 `min(4, CPU 수)`, CPU 메모리 아레나 끔, `session.intra_op.allow_spinning=0`, `mlas.disable_kleidiai=1`. 원격 측정을 끈다(`DisableTelemetryEvents`). 마지막 설정은 위 「먼저 확인한 것」의 결함 때문이고, 까닭을 주석에 적는다.
  - C에 넘기는 모든 메모리는 힙에 두고 `runtime.Pinner`로 묶는다. 스택 변수의 주소를 넘기지 않는다.
  - 몸통 모델을 한 번 돌리고, `cls`와 `sep`는 남기되 문서 표시 토큰(`doc`)의 자리는 빼고, 머리 모델을 32자리씩 돌려 최댓값을 모은다. NaN은 무시한다. `Vocab.Merge`와 `sparse.Pack`을 지난다.
  - 시작할 때 스스로 우선순위를 낮춘다(Unix `setpriority` 10). 실패해도 계속한다.
- 시험: 가짜 함수 표로 이름, 번호, 오류 문구 전달. 규약의 정상·오류·입력 끝·깨진 줄. 모델 파일이 없을 때의 종료 코드와 까닭. 의존성 시험 둘.
- 덮는 기준: 31

### T4 벡터 파일과 채우기(`internal/pack`)

- 역할: orbit-code:worker-deep (여러 프로세스가 함께 쓴다)
- 검토: orbit-code:reviewer
- 끝 조건: 아래 시험과 `go test ./internal/pack ./internal/config`, `go test -race ./internal/pack`이 통과한다.
- 결정:
  - `config.Config`에 `SearchPack *SearchPack`(`json:"searchPack,omitempty"`, 칸 `name`·`version`·`on`)을 더한다. T6은 쓰기와 표시만 맡는다.
  - `type Encoder interface { Encode(ctx context.Context, text string) ([]byte, error); Close() error }`. 구현 `runner`는 실행기를 띄운다. 준비되는 데 60초, 글 하나에 60초를 넘기면 실행기를 끝내고 오류를 준다.
  - 벡터 파일은 채우기가 처음 만들고, 검색과 `forget`은 있는 파일만 연다(`sqlitedb.OpenWith`의 `Existing`, 기다림 100ms). `mode=ro`는 쓰지 않는다: WAL 파일은 다른 연결이 없으면 읽기 전용으로 열리지 않는다. 깨진 파일은 잠금을 쥔 채 `-wal`, `-shm`과 함께 지우고 새로 만든다. 다시 만들 수 있는 자료라 치워 두지 않는다. 검색은 그동안 키워드로 답한다.
  - 채우기는 둘로 나눈다. `Fill(ctx, FillInput) (FillResult, error)`는 잠금을 이미 쥔 쪽이 부른다. `FillInput`은 확장팩 폴더, 설명 파일, 기억 저장소, `Encoder`를 만드는 함수, 아직 할 일인지 묻는 `Valid func() bool`, 진행 알림이다. `Work(ctx, home)`는 `pack work`의 몸통으로 잠금을 잡고(다른 프로세스가 쥐었으면 바로 끝난다) 설정이 가리키는 확장팩으로 `Fill`을 부른 뒤, 잠금을 풀고 새로 생긴 것이 있으면 다시 한다.
  - `Fill`은 상태가 `current`인 기억 가운데 벡터가 없거나 해시가 다른 것을 새것부터 채운다. 하나를 만들 때마다 `Valid`와, 기억이 있고 해시가 같은지를 보고 쓴다. 쓴 뒤에 기억이 아직 있는지 다시 봐서 없으면 지운다. 자기 지문에서 상태가 `current`가 아닌 기억의 벡터와 `skips`는 지우고, 다른 지문은 건드리지 않는다. 채울 것이 없으면 실행기를 띄우지 않는다.
  - `Work`의 `Valid`는 설정이 그 확장팩을 가리키고 켜져 있는지다. 설정을 읽지 못하면 한 번 더 읽고, 그래도 안 되면 그대로라고 본다. `install`과 `on`은 설정과 상관없이 자기가 고른 확장팩을 채운다.
  - 실패: 한 번의 실행에서 같은 기억은 한 번만 시도한다. 기억 하나가 실패하면 실행기를 새로 띄워 설명 파일의 자가 점검 문장 하나를 돌려 본다. 그것도 실패하거나 실행기가 준비되지 않으면 실행기의 고장으로 보고 `models.error`에 까닭을 적고 끝내며 `tries`는 올리지 않는다. 자가 점검이 되면 그 기억의 실패로 보고 다음 기억으로 간다. 기억의 실패는 `skips.tries`를 올리고, 3이 되면 건너뛴다. 글이 바뀌면 다시 해 본다. `install`과 `on`은 그 지문의 `skips`와 오류를 비운다. 채우기가 하나라도 성공하면 `models.error`를 비운다.
  - `Searcher(home string, load func() (config.Config, error)) memory.MeaningFunc`: 부를 때마다 설정을 읽는다. `searchPack`이 없거나 꺼져 있으면 아무 파일도 열지 않고 `nil`이다. 오류는 삼키고 `nil`이다.
  - `Forget(home string, ids []string) error`: 벡터 파일이 있으면 확장팩이 꺼져 있어도 모든 지문의 `vectors`와 `skips`에서 지운다. 파일이 없으면 아무것도 하지 않는다.
  - `catalog.json`: 확장팩마다 이름, 버전, `scoreRule`, `keyword`(4), `sure`(10.17), `candidate`(8.14), 플랫폼별 주소·크기·SHA-256. `scoreRule`이 `memory.ScoreRule`과 다르거나 목록에 없는 버전의 확장팩은 쓰지 않는다. 주소와 해시는 「묶음 확정」에서 채우고 그때까지 비워 둔다. 빈 줄로 `install`하면 까닭을 말하고 멈춘다. 목록에 지금 `ScoreRule`의 줄이 없으면 실패하는 시험을 둔다.
  - `os/exec`를 쓰는 `runner.go`를 `TestNoHostCalls`의 허용 목록에 까닭과 함께 더한다.
- 시험(가짜 실행기): 프로세스 셋이 함께 채워도 실행기가 하나이고 모두 찬다. 채우는 중 저장한 기억도 찬다. 채우는 중 영구 삭제한 기억의 벡터가 없다. 설정이 없거나, 옛 버전이거나, 꺼진 채로 `Fill`이 채운다. 끄면 `Work`가 멈춘다. 준비되지 않는 실행기와 모든 글에서 멈추는 실행기는 `tries`를 올리지 않고 끝난다. 강제 종료 뒤 이어서 채운다. 가장 새 기억 둘이 늘 실패해도 나머지가 찬다. 그 둘은 세 번 뒤에 건너뛴다. 몇 건 성공한 뒤 멈추는 실행기는 곧 고장으로 끝난다. 글을 고치면 다시 한다. 지문이 다른 벡터를 읽지 않는다. 목록에 없는 버전과 다른 `scoreRule`은 `nil`이다. 벡터 파일을 지우거나 깨뜨려도 검색이 `nil`로 끝나고 다시 채우며 옛 파일이 남지 않는다. `Searcher`가 새 파일을 만들지 않는다. 꺼진 상태의 `Forget`.
- 덮는 기준: 9, 10, 16, 17, 18의 바탕, 19, 21, 22, 29

### T5 본체에 잇기

- 역할: orbit-code:worker-deep, effort medium (여러 모듈에 걸친다)
- 검토: orbit-code:reviewer
- 끝 조건: 아래 시험과 `go test ./internal/inject ./internal/mcpserver ./internal/host/... ./contract/... ./internal/i18n`, `go test ./cmd/orbit-mem -run 'Golden|Contract|Search|Why|Recall|Pack|Forget'`이 통과하고, 확장팩이 없을 때의 기준 출력(golden)이 바뀌지 않는다.
- 결정:
  - `mcpserver.Options.Meaning`, `inject.Options.Meaning`, `host.Setup.Meaning`에 `memory.MeaningFunc`를 넣는다. 조립 지점은 확장팩이 있든 없든 늘 `pack.Searcher`를 넣어, 이미 열려 있는 MCP 서버도 켜기와 끄기를 따른다. `memory_find`(MCP, `orbit-mem search`, 호스트의 `call`)와 요청 자동 표시만 쓴다. 대체되거나 치운 기억까지 찾는 `memory_find`(`states`)에는 넘기지 않아 지금 순서를 지킨다. `recall`이 `off`이면 부르지 않는다.
  - 자동 표시: `RecallHit.Combined`이면 확실은 0.3 이상, 후보는 0.2 이상만 본다. 단어 비율, 맞은 단어 수, 1등 점수와의 비율은 보지 않는다. `Combined`가 아니면 지금 문턱 그대로이고, 1등 점수도 확장팩이 없을 때처럼 모든 기억의 키워드 점수(`RecallHit.Keyword`)로 구한다. 합친 점수가 높은 기억이 함께 있어도 벡터 없는 기억의 문턱이 오르지 않는다. 뜻 있는 단어 2개 이상, 분야당 한 줄, 두 단의 줄 수, 이미 보인 기억 건너뛰기는 그대로다.
  - 띄우기: `Options.Changed func()`를 쓰기 도구(`memory_save`, `memory_update`, `memory_revert`, `memory_learn_report`, `memory_learn_done`)가 성공한 뒤 부른다. 명령줄에서는 기억을 바꾸는 명령이 끝날 때, 세션 시작에서는 `Upkeep`에서 부른다. 실제 일은 `orbit-mem pack work`를 떼어 띄우는 것이고, 설정이 켜져 있을 때만 띄운다. 오래 사는 MCP 서버에서는 고루틴에서 띄우고 `Wait`로 거둔다. 빠진 길이 있어도 다음 세션 시작이 채운다.
  - `forget`은 기억을 지운 뒤 `pack.Forget`을 부른다. 실패하면 경고하고, 다음 채우기가 지운다고 알린다. 명령은 성공이다.
  - `why`: 쓸 벡터가 있는 기억이면 벡터 점수, 키워드 점수, 합친 점수, 두 기준값을 보인다. `diagnose.go`가 회상이 잰 `RecallHit`을 그대로 써서 `Combined`를 잃지 않게 한다.
- 시험: 가짜 `MeaningFunc`로 자동 표시의 두 단, 단어가 하나도 안 맞은 기억이 뜨는 것, 단어 1개 요청에는 안 뜨는 것, 벡터가 없는 기억이 합친 점수가 높은 기억과 함께 있어도 지금 문턱으로 뜨는 것, `recall off`에서 부르지 않는 것, 위임·도구·저장 확인이 부르지 않는 것. 쓰기 도구마다 `Changed`가 한 번. `memory_save` 응답이 띄우기를 기다리지 않는 것. 서버가 도는 중 설정을 켜면 다음 찾기부터 쓰는 것. `why`의 숫자. 확장팩 없이 저장, 검색, 훅, 세션 시작을 돌린 뒤 `ORBIT_HOME`의 파일 목록이 앞 버전과 같은 것.
- 덮는 기준: 6, 8, 11, 20, 29, 30, 32

### T7 전후 비교

- 역할: orbit-code:worker
- 검토: orbit-code:reviewer
- 끝 조건: 아래 시험과 `go test ./internal/pack ./internal/metrics`가 통과한다.
- 결정: `Check(s *memory.Store, mean memory.MeaningFunc) (CheckResult, error)`. 사건 표의 `tool.memory_find`와, 같은 세션에서 10분 안에 `tool.memory_get`으로 읽은 id를 잇는다. 최근 300건에서 상위 8개 적중을 확장팩 없이와 함께로 잰다. 30건보다 적으면 `Skipped`다. 10%포인트 넘게 나빠지면 `Worse`다. 요청 글과 기억 글은 결과에 넣지 않는다.
- 시험: 이어지는 읽기만 세기, 30건 미만, 나빠짐의 경계, `queries`가 있는 기록.
- 덮는 기준: 1의 일부(켜기 전 비교)

### T8 묶음 만들기(`scripts/pack/`)

- 역할: orbit-code:worker
- 검토: orbit-code:reviewer
- 끝 조건: `scripts/pack/build.sh`가 네 플랫폼의 묶음과 `SHA256SUMS`, `catalog.json`에 넣을 줄을 만든다. 진행자가 애플 실리콘 맥과 Linux 컨테이너(arm64, amd64)에서 묶음의 실행기를 돌려 자가 점검 점수와 5% 안쪽으로 맞는다.
- 결정:
  - `convert.py`: 원본(커밋 `e7fe091c3fa68101805959a2d4c59ef0e116f58f`, SHA-256 확인)에서 몸통과 머리를 나눠 내보내고 무게를 7비트 범위의 정수로 줄인다(`reduce_range=True`, 채널마다). 도구의 버전을 `requirements.txt`에 적는다. 단어표는 T1의 `vocab.py`를 쓴다.
  - `build.sh`: 실행기를 네 플랫폼으로 빌드하고 ONNX Runtime 1.32.0의 라이브러리(SHA-256 고정)와 모델, 단어표, `pack.json`, 고지를 묶는다. 이름은 `orbit-mem-pack-kure-sparse-nano-1-<os>-<arch>.tar.gz`다. 플랫폼당 받는 크기는 약 200MB, 푼 크기는 약 240MB다.
  - 고지: 모델 Apache-2.0(바꾼 내용 포함), ONNX Runtime MIT와 그 제3자 고지, purego Apache-2.0, Go 표준 라이브러리 BSD.
  - `publish.sh`: 다시 빌드하지 않는다. 만들어 둔 묶음의 해시를 `catalog.json`과 견준 뒤, 같을 때만 태그 `pack-kure-sparse-nano-1`로 올리고 `--latest=false`를 준다. 같은 태그가 있거나, 작업 트리가 깨끗하지 않거나, HEAD가 origin/main 끝이 아니면 멈춘다.
  - Windows는 빌드만 한다. 돌려 보지 않은 것을 README에 적는다.
- 시험: `sh scripts/pack/build_test.sh`(가짜 모델과 라이브러리로 묶음의 목록, 해시, `pack.json`, 고지, 해시가 다를 때 올리지 않는 것, 발행 인자).
- 덮는 기준: 7, 설계의 「지원하는 환경」

### T6 명령과 설치

- 역할: orbit-code:worker-deep, effort medium
- 검토: orbit-code:reviewer
- 끝 조건: 아래 시험과 `go test ./internal/pack ./internal/config ./internal/i18n ./internal/update`, `go test ./cmd/orbit-mem -run 'Pack|Doctor|Config|Update|Uninstall|NoHost|Help'`이 통과한다.
- 결정:
  - `orbit-mem pack install [--yes] [--from <파일>]`, `status [--json]`, `check`, `on [--force]`, `off`, `remove [--yes]`, `work`(안에서만 쓰고 도움말에 없음).
  - 설치 차례: 플랫폼과 메모리 확인 → 크기와 하는 일을 보이고 한 번 묻기(터미널이 아니면 `--yes`가 있어야 하고, 없으면 아무것도 바꾸지 않고 종료 코드 1) → 임시 폴더(`ORBIT_HOME/packs/` 아래. 옮기기가 이름 바꾸기로 끝나게 같은 파일 시스템에 둔다)에 내려받기 → 해시 → 풀기 → `Verify` → 자가 점검(30초) → 잠금 잡기 → 제자리로 옮기기 → `Fill`(진행을 보임) → 전후 비교 → 설정에 켜짐을 씀 → `Fill`을 한 번 더 → 옛 버전의 폴더와 벡터 지우기 → 잠금 풀기 → `Work` 한 번.
  - 전후 비교가 `Worse`이면 설정에 `on: false`로 쓰고 수치와 `pack on --force`를 보인다. 켜져 있던 옛 버전이 있으면 설정을 그대로 두고 옛 버전을 계속 쓴다.
  - 설정은 쓰기 직전에 다시 읽어 `searchPack`만 바꾼다. 어디서 멈춰도 그때까지의 설정은 그대로이고 임시 폴더는 지운다. 다시 부르면 이미 만든 벡터부터 잇는다.
  - 내려받기: 디스크로 바로 쓴다. 빈 공간이 1GB보다 적으면 시작하지 않는다. 30초 동안 받은 것이 없으면 끊는다. 실패하면 주소, SHA-256, `--from` 명령, `HTTPS_PROXY`를 안내한다. 묶음 밖으로 나가는 이름과 링크는 거절한다.
  - macOS에서 실행기가 막히면(자가 점검에서 띄우지 못함) 까닭과 푸는 명령(`xattr -dr com.apple.quarantine <폴더>`)을 보인다. 우리가 푼 파일에는 표시가 옮지 않지만, 사람이 직접 푼 폴더를 쓸 때가 있다.
  - `off`는 설정을 바꾸고 끝난다. 도는 채우기는 다음 기억에서 멈춘다. `on`은 잠금을 잡고 밀린 기억을 채운 뒤 전후 비교를 다시 하고 켠다. `Worse`이면 `--force`가 있어야 켠다. `remove`는 설정에서 `searchPack`을 먼저 빼고, 잠금을 얻은 뒤 설정을 다시 봐서 그사이 `install`이 쓴 것이 있으면 한 번 더 빼고, 폴더와 벡터 파일(`-wal`, `-shm` 포함)을 지운다.
  - `status`: 상태(없음, 사용 중, 꺼짐, 문제 있음), 모델, 벡터가 있는 기억 수와 전체, 건너뛴 수, 마지막 오류, 디스크 크기.
  - `doctor`는 파일 없음, 크기 다름, 마지막 오류, 쓸 수 없는 버전을 푸는 명령과 함께 보인다. 세션 시작 알림은 오류가 새로 생긴 뒤 한 번이다(`models.told_at`). 벡터 파일이 없어 적을 곳이 없으면 `doctor`에만 보인다.
  - `config show`는 확장팩이 켜져 있을 때 쓸 벡터가 있는 기억에는 쓰이지 않는 설정에 표시를 단다. `update`는 새 확장팩이 있으면 한 줄로 알리기만 한다. `uninstall`은 남은 크기와 `pack remove`를 알린다.
  - 글은 한국어와 영어로 넣는다.
- 시험(가짜 묶음, localhost 서버): 기준 1, 2, 3, 4, 5, 15의 문장마다 하나 이상. 켜 둔 채 새 버전을 설치하는 동안 옛 버전으로 찾는 것(기준 18). `off`와 `on`(기준 20). 설치 막바지에 저장한 기억도 벡터가 생기는 것. 설치하는 동안 바꾼 다른 설정이 남는 것. 채우는 중의 `off`와 `remove`가 기억 하나의 시간 안에 끝나는 것. `doctor`와 알림 한 번(기준 15). 설치하다 끊고 다시 설치하기.
- 덮는 기준: 1~5, 7, 15, 18, 20

### T9 설명

- 역할: orbit-code:writer
- 검토: orbit-code:reviewer
- 끝 조건: `README.md`에 확장팩 절(무엇이 좋아지는지, 설치, 크기와 메모리, 지원 환경, 끄기와 지우기, 폐쇄망 설치, 저장되는 것과 밖으로 나가지 않는 것)이 있고 코드와 맞는다. 「orbit-mem은 모델을 실행하지 않는다」는 설명이 새 원칙으로 바뀌어 있다. 메모리 스킬 정본은 바뀔 것이 있을 때만 고친다.
- 시험: 없음. 문장마다 코드 위치와 대조한다.

### 통합 리뷰

- 역할: orbit-code:reviewer. 범위는 `aad5525..HEAD`. 위 「늘 지켜져야 할 것」 여섯 문장과 기준 1~22, 29~32를 모두 본다.

### 묶음 확정

- 역할: 진행자가 직접 한다. 통합 리뷰의 고침까지 끝난 커밋에서 한다.
- 끝 조건: `build.sh`로 만든 네 묶음의 주소, 크기, SHA-256이 `catalog.json`에 커밋돼 있고, 애플 실리콘 맥과 Linux 두 플랫폼에서 자가 점검이 맞는다.
- 이 뒤로 실행기, `internal/sparse`, `internal/ort`, 모델, `pack.json`이 바뀌면 다시 묶고 T10의 닿는 줄을 다시 잰다.

### T10 재기와 판정

- 역할: 진행자가 직접 한다. 질문과 채점은 구현을 모르는 별도 에이전트가 한다.
- 끝 조건: 표의 모든 줄에 수치가 있고, 넘지 못한 줄이 있으면 멈추고 사용자에게 보였다.
- 확정한 묶음을 `--from`으로 설치해 잰다. 모두 임시 `ORBIT_HOME`과 기억 DB의 사본에서만 한다. 실제 DB는 사본을 뜰 때만 읽는다.
- 자료(저장소 밖 `$ORBIT_HOME/bench/`에만 둔다. 어느 방법의 결과인지 모르게 채점하고 한 번만 쓴다):
  - 가: 실제 요청 120건 이상(개발에 쓰지 않은 것)
  - 나: 바꿔 말한 질문 60개 이상(앞 자료에 쓰지 않은 기억)
  - 다: 기억에 없는 주제의 검색어 40개(별도 에이전트가 씀)
  - 라: 지어낸 영어 기억 120건과 바꿔 말한 영어 질문 60개(별도 에이전트가 씀)

| 재는 것 | 자료 | 통과 | 기준 |
| --- | --- | --- | --- |
| 필요한 기억이 자동으로 뜬 비율 | 가 | 확장팩을 끈 것보다 +10%포인트 | 12 |
| 요청당 무관한 줄 | 가 | 늘지 않음 | 12 |
| 상위 8개 적중 | 나 | +15%포인트 | 13 |
| 결과 줄 수의 합 | 다 | 늘지 않음 | 14 |
| 상위 3개 적중 | 라 | 낮아지지 않음 | 설계의 판정 절 |
| 벡터를 절반만 채운 상태의 자동 표시 | 가 | 적중이 확장팩을 끈 것보다 낮지 않음 | 설계의 목표 2 |
| `memory_save` 응답 중앙값 | DB 사본 | +10ms 이내 | 8 |
| 요청 훅의 90% 지점 | DB 사본 | +30ms 이내 | 11 |
| 동시 저장 30건, `import` 100건 | DB 사본 | 실행기 하나, 모두 벡터 | 9 |
| 0.23.0과 0.24.0이 저장하고 영구 삭제한 기억 | DB 사본 | 다음 세션 시작 뒤 벡터가 생기고, 지운 기억의 벡터가 없음 | 21 |
| 백업 복구 | DB 사본 | 바로 검색되고 맞지 않는 벡터만 다시 만듦 | 22 |

### T12 자동 표시의 점수

첫 판정에서 「필요한 기억이 자동으로 뜬 비율」이 +3%포인트로 기준(+10%포인트)에 못 미쳤다. 나머지 줄은 모두 넘었다. 까닭은 요청의 길이다. 관련 없는 기억의 벡터 점수(중앙값)가 짧은 요청에서는 1.4, 긴 요청에서는 6.0이라, 길이와 상관없는 기준값이 짧은 요청에는 너무 높고 긴 요청에는 너무 낮았다. 사용자는 자동 표시까지 고친 뒤 공개하기로 정했다.

- 역할: orbit-code:worker-deep, effort medium
- 검토: orbit-code:reviewer
- 끝 조건: 아래 시험과 `go test ./internal/memory -run 'Meaning|Recall'`, `go test ./internal/inject ./internal/pack ./internal/sparse ./internal/host/... ./contract/... ./internal/i18n ./internal/testtier`, `go test ./cmd/orbit-mem -run 'Golden|Contract|Why|Recall|Pack|Config'`가 통과한다.
- 바뀌는 것은 요청 회상(자동 표시)에서 쓸 벡터가 있는 기억의 판정뿐이다. `memory_find`, 전후 비교, 확장팩이 없을 때, 벡터가 없는 기억은 그대로다.
- 점수: `x = 벡터 점수 - 바탕 점수 + 4 × 키워드 점수 - 종류 값`
  - 바탕 점수는 그 요청에서 관련 없는 기억이 받는 점수다. `(n × 중앙값 + 100 × (0.27 × √W - 0.21)) / (n + 100)`. n은 지금 지문의 벡터가 있는 기억 수, 중앙값은 그 기억들의 벡터 점수의 중앙값, W는 요청 단어 무게의 합이다. 기억이 적으면 중앙값이 관련 있는 기억의 점수가 되므로 W만으로 어림한 값에 기댄다.
  - 종류 값은 `d - 평균`이다. d는 교훈과 사실이 1, 규칙과 결정이 0이고, 평균은 지금 회상할 수 있고(만료, 가려짐, 일지 제외) 지금 지문의 벡터가 있는 기억 전체의 d의 평균이다. 요청마다 드는 시간을 줄이려고 글이 그사이 바뀌었는지는 평균에서 보지 않는다. 규칙과 결정이 필요한 때가 교훈과 사실보다 세 배 많았다. 한 종류만 있는 저장소에서는 영향이 없다.
- 판정: 확실 7.5 이상, 후보 6.0 이상. 그리고 후보 단이 켜져 있으면, 6.0에 못 미쳐도 4.0 이상인 기억을 점수 순으로 더 보여 「키워드만으로 판정했다면 보였을 줄 수」까지 채운다. 채운 줄은 후보 줄 뒤에 붙이고 글자 자리도 후보가 먼저 쓴다. 확장팩을 켰다고 줄이 줄어 필요한 기억이 빠지지 않게 하려는 것이다. 그 줄 수는 같은 요청에서 이 세션에 아무것도 준 적이 없다고 보고, 줄 수와 분야당 한 줄의 제한까지 적용해 센다.
- 값(0.27, -0.21, 100, 1, 7.5, 6.0, 4.0)은 확장팩 목록의 칸으로 둔다. 확장팩마다 다르게 재야 하는 값이다. 키워드 배수 4는 `memory_find`와 같은 칸이다.
- `why`는 합친 점수를 이루는 값(벡터, 바탕, 배수, 키워드, 종류)과 기준값을 보이고, 바닥 위에서 줄 수를 채우려고 보인 것과 채우지 못해 빠진 것을 구별해 말한다.
- 시험: 바탕 점수의 셈(기억 0개, 1개, 많을 때, 벡터가 절반일 때), 요청이 길어져 모든 점수가 함께 올라도 판정이 같은 것, 한 종류만 있을 때 종류의 영향이 없는 것, 바닥으로 채우는 줄 수의 경계(키워드 줄 수 0, 1, 5, 분야당 한 줄, 이미 준 기억), 확장팩이 없을 때와 벡터가 없는 기억이 글자까지 같은 것, `memory_find`의 순서와 결과가 바뀌지 않는 것, `why`의 숫자가 실제 판정과 같은 것.
- 값을 정한 자료: 채점된 실제 요청 270건(개발 자료 120건과 첫 판정 자료 150건). 뜬 요청 61 → 87(157건 가운데), 무관한 줄 14% 감소. 영어 메모 120건의 질문 60개에서 17 → 18.
- 덮는 기준: 12

### T13 다시 판정

- 역할: 진행자가 직접 한다. 채점은 구현을 모르는 별도 에이전트가 한다.
- 자료: 첫 판정과 개발에 쓰지 않은 실제 요청에서 새로 400건. 방법과 기준은 T10의 「가」와 같다. 영어 메모의 자동 표시도 함께 재서 끈 것보다 낮지 않은지 본다. 앞에서 통과한 줄 가운데 이 변경이 닿는 것(요청 훅의 시간, 벡터를 절반만 채운 상태)을 다시 잰다.
- 넘지 못하면 공개하지 않고 사용자에게 보인다.

### T11 릴리스

- 역할: 진행자가 직접 한다.
- 끝 조건: `pack-kure-sparse-nano-1`과 `v0.25.0`이 공개돼 있고, 깃허브의 최신이 `v0.25.0`이며, 설치본이 0.25.0이고, 공개된 주소에서 `pack install`이 끝까지 된다.
- 할 일: 버전 올리기와 `plugin build` → `make release-check` → main에 합치기와 푸시 → `publish.sh`로 확장팩 올리기(태그는 그 main 커밋을 가리킨다) → 공개된 파일을 받아 해시를 `catalog.json`과 견주고 최신 릴리스가 0.24.0 그대로인지 보기 → `scripts/release.sh --publish` → 설치본 업데이트와 확장팩 설치 → 임시 폴더 정리.

## 위험 단계

| 단계 | 허용 | 근거 | 적용 |
| --- | --- | --- | --- |
| 작업 브랜치에 커밋(경로를 적어서), 일꾼용 worktree 만들기와 합친 뒤 지우기 | 허용 | 이 계획의 승인, 기본값 표 | T1~T9, 묶음 확정 |
| 새 Go 의존성 `purego` v0.11.3(Apache-2.0)을 `go.mod`에 더하기 | 허용. 실행기만 쓴다 | 이 계획의 승인 | T3 |
| 깃허브 microsoft/onnxruntime v1.32.0에서 Linux arm64(11.2MB), Linux x64(13.4MB), Windows x64(96.9MB) 파일 받기 | 허용. 임시 폴더에만 둔다 | 이 계획의 승인 | T8 |
| Docker 이미지 `debian:bookworm-slim` 두 플랫폼(각 30MB쯤) 받아 돌리고 지우기 | 허용 | 이 계획의 승인 | T8, 묶음 확정 |
| 모델 변환 | 이미 있는 파이썬 환경과 앞서 받아 둔 원본, 변환 도구를 쓴다. 새로 받지 않는다 | 앞서 허락받음 | T8 |
| 개발에 쓰지 않은 실제 요청을 대화 기록에서 뽑아 에이전트가 채점하기 | 허용. 저장소 밖에만 둔다 | 이 계획의 승인 | T10 |
| 속도 재기 | 허용. T10에서 한 번 | 이 계획의 승인. 성능 시험은 시킬 때만 돈다 | T10 |
| 깃허브에 확장팩 릴리스 공개(파일 네 개, 약 800MB) | T10을 통과한 뒤 한 번 | 사용자 결정 「orbit-mem 깃허브 릴리스」 | T11 |
| main에 합치기와 푸시, 0.25.0 공개, 설치본 업데이트 | 위와 같음 | 사용자 결정 「확장팩과 함께 0.25.0으로」 | T11 |
| 설치본에 확장팩 설치하고 켜기(디스크 약 250MB) | 0.25.0 공개 뒤 허용 | 이 계획의 승인 | T11 |
| 이 작업이 임시 폴더에 만들거나 받은 것(모델 원본, 변환 도구, 엔진, DB 사본) 지우기 | 허용 | 앞서 허락받음 | T11 |
| 실제 기억 DB 고치기, 그 밖의 설치와 데이터 삭제 | 금지 | 기본값 표 | 전체 |

## 기준과 작업

| 기준 | 줄인 글 | 작업 |
| --- | --- | --- |
| 1 | `pack install`에 동의하면 켜기까지 한 번에 끝나고 `status`가 사용 중과 벡터 수를 보인다. `remove` 뒤 파일과 벡터가 없다 | T6, T7 |
| 2 | 해시가 다르거나 끊기거나 디스크가 부족하면 켜지지 않고 반쯤 받은 파일이 없으며 저장과 검색은 된다. `--from`도 같다 | T6 |
| 3 | 터미널 밖에서 `--yes` 없이 부르면 아무것도 바꾸지 않고 종료 코드 1 | T6 |
| 4 | Intel 맥에서는 내려받기 전에 까닭을 보인다 | T6 |
| 5 | 브라우저로 받은 파일을 `--from`으로 주면 설치되거나 푸는 명령을 보인다 | T6 |
| 6 | 붙이지 않으면 검색과 훅 출력이 같고 DB 구조가 같으며 새 파일이 없다 | T2, T5 |
| 7 | 확장팩을 릴리스해도 최신 버전이 그대로다 | T8, T11 |
| 8 | `memory_save` 중앙값 +10ms 이내 | T5, T10 |
| 9 | 동시 저장과 `import`에도 실행기는 하나이고 모두 벡터가 생긴다 | T4, T10 |
| 10 | 본문을 고치면 다시 만들고, 핵심에 올리거나 제품 이름만 바꾸면 만들지 않는다 | T2, T4 |
| 11 | 요청 훅 90% 지점 +30ms 이내 | T5, T10 |
| 12 | 자동 표시 비율 +10%포인트, 무관한 줄은 늘지 않는다 | T10 |
| 13 | 바꿔 말한 질문의 상위 8개 +15%포인트 | T10 |
| 14 | 맞는 기억이 없는 검색어의 결과가 늘지 않는다 | T2, T10 |
| 15 | 모델 파일이 망가져도 모두 성공하고 `doctor`와 다음 세션 시작이 알린다 | T5, T6 |
| 16 | 멈추거나 강제로 끝나도 이어서 채우고, 세 번 실패하면 건너뛴다 | T4 |
| 17 | 벡터 파일이 없거나 깨져도 검색되고 다시 만든다 | T4 |
| 18 | 모델을 바꾸는 동안 옛 모델로 찾고, 지문이 다른 벡터를 비교하지 않는다 | T4, T6 |
| 19 | 점수 방식이 바뀌면 옛 기준값을 쓰지 않는다 | T4 |
| 20 | 열린 세션도 `pack off` 뒤 키워드 결과이고, `on`은 밀린 기억까지 채운 뒤 쓴다 | T5, T6 |
| 21 | 옛 버전이 저장한 기억도 다음 세션 시작 뒤 벡터가 생기고, 지운 기억의 벡터는 쓰이지 않고 지워진다 | T4, T10 |
| 22 | 백업을 복구하면 바로 검색되고 맞지 않는 벡터만 다시 만든다 | T4, T10 |
| 29 | 영구 삭제한 기억의 벡터가 없다. 계산하는 중에 지워도 같다 | T4, T5 |
| 30 | `recall`이 `off`면 요청 글을 모델 쪽 계산에 쓰지 않는다 | T5 |
| 31 | 실행기에 네트워크 패키지가 있으면 시험이 실패한다 | T3 |
| 32 | `why`가 합친 점수와 기준값을 보인다 | T5 |

## 기본으로 정한 것

- `orbit-mem search`는 `memory_find`와 같은 처리기라 확장팩 점수를 함께 쓴다.
- 도움말에는 `pack` 한 줄이 늘어난다. 확장팩을 붙이지 않은 사람에게 바뀌는 것은 이것뿐이다.
- 호스트 기억 파일(읽기 다리) 줄은 지금처럼 키워드로만 찾아 뒤에 붙인다.
- 실행기는 4스레드에 낮은 우선순위로 돈다. 기억 1,580건을 처음 채우는 데 다른 일로 붐비는 M5 Pro에서 6분이 걸렸다.
- 메모리는 실행기가 도는 동안 최대 650MB쯤이다. 8GB보다 작은 컴퓨터에서는 설치하지 않는다.
- 묶음은 플랫폼마다 파일 하나로 한다. 모델을 네 번 올리게 되지만 `--from` 설치가 파일 하나로 끝난다.
- 자가 점검은 점수 셋이 5% 안쪽이고 차례가 맞으면 통과다. 칩마다 정수 계산이 조금씩 달라서다(맥과 x64 사이 코사인 0.987 이상).
- 판정에서 기준에 못 미치면 기준이나 자료를 바꾸지 않고 멈춰서 보인다.

## 확인하지 못한 것

- M1과 8GB 컴퓨터에서의 시간과 메모리: 잴 기기가 없다. M1에는 SME가 없어 위 결함도 없다.
- Windows에서 도는지: 빌드만 한다(설계와 같다).

## 이 계획의 검토

구조 검토(orbit-code:architect)와 준비 상태 검토(orbit-code:plan-reviewer)를 두 번씩 거쳤다. 첫 번째의 막는 지적은 각각 7건이었다. 두 번째에서 준비 상태 검토는 통과했고, 구조 검토는 2건을 더 냈다. 모두 이 글에 넣었고 다투는 것은 없다. 큰 것은 다섯이다.

- 벡터가 없는 기억은 합친 점수의 기준을 넘을 수 없어 자동 표시에 절대 뜨지 못했다 → 지금 점수와 문턱을 그대로 쓴다.
- 실행기 전체의 고장을 기억마다의 실패로 세어 모두 건너뛰게 됐다 → 고장과 실패를 나눈다.
- 설치와 켜기가 설정을 쓰기 전에 채우는데 채우기는 설정을 보고 썼다 → 채울 대상과 유효 판정을 인자로 준다.
- 깨진 벡터 파일을 치워 두면 영구 삭제한 기억이 남았다 → 지운다.
- 묶음의 해시를 넣는 단계가 없었다 → 「묶음 확정」을 두고, 잰 파일을 그대로 올린다.

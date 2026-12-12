package memory

import "time"

// 스키마 7(계획 · 묻지 않고 알아서 하는 기억 관리 D1). 열과 표를 더하기만 하고 채우기는 없다: 옛 발언 기록은 세션과
// 전체 글 해시가 빈 채 남고(원문이 없으니 해시를 다시 만들 수 없다), 30일 정리(PruneUtterances)로 사라진다. 스키마 6
// 실행 파일은 버전이 높은 DB를 거절하므로(ErrSchemaNewer) 되돌릴 때는 이행 전에 남긴 사본(Open의 before-schema)으로
// 돌아간다.
//
//   - utterances.session·utterances.full_hash는 addColumns가 더하고, 해시가 빈 값이 아닌 줄만 드는 부분 유일 색인
//     utterances_full(host, session, full_hash)도 열이 생긴 뒤 addColumns가 만든다. 옛 줄은 해시가 빈 값이라 색인에
//     들지 않으므로 이행이 겹침으로 실패하지 않는다.
//   - transcript_cursors: 호스트 대화 기록을 어디까지 읽었는지(세션마다 한 줄). anchor·offset은 읽은 위치이고 원문이
//     아니다. parent_session·parent_via는 이 세션이 이어받은 앞 세션과 그 근거(예: /clear 뒤 대화 기록의 derived-from
//     줄)를 담는다.
//   - confirm_waits: 세션에서 옛 기억(old_id)을 새 글(new_hash)로 바꿀지 사람의 확인을 기다리는 줄. expires_at은
//     보통 asked_at + ConfirmWaitTTL이다.
//   - learn_runs: 배우는 정리 한 번(표 ticket_hash로 가리킨다)의 상태와 시각, 센 수(counts, JSON).
//   - learn_applied: 정리가 이미 반영한 항목. item_key는 세션·종류·대상·인용 해시로 만들어 표와 무관하게 유일하다:
//     만료된 표 뒤의 다음 표가 같은 교정·판정을 다시 세지 않는다.
//   - 배우는 정리의 잠금 표와 항목 상한을 위해 이어 붙인 칸(T6): addColumns가 learn_runs에 host·since_at·expires_at·
//     items·cutoff_at을, learn_applied에 applied_at을
//     뒤에 붙이고, learnSchemaTx(learn.go)가 learn_runs_ticket(ticket_hash 유일)과 learn_runs_live(살아 있는 줄 하나뿐인
//     부분 유일 색인)를 만든다. 이미 7인 DB도 다음 열기에 같은 모양이 된다. 버전 번호는 그대로 7이다.
//
// 이 버전의 모양은 schema7_test.go의 TestSchema7_표와_칸의_모양이_D1과_같다가 굳힌다.
const schema7 = `
CREATE TABLE IF NOT EXISTS transcript_cursors (
  host TEXT NOT NULL, session TEXT NOT NULL, path TEXT NOT NULL DEFAULT '', anchor TEXT NOT NULL DEFAULT '',
  offset INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL,
  parent_session TEXT NOT NULL DEFAULT '', parent_via TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(host, session)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS confirm_waits (
  session TEXT NOT NULL, old_id TEXT NOT NULL, new_hash TEXT NOT NULL, asked_at INTEGER NOT NULL, expires_at INTEGER NOT NULL,
  PRIMARY KEY(session, old_id)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS learn_runs (
  id TEXT PRIMARY KEY, ticket_hash TEXT NOT NULL, state TEXT NOT NULL, created_at INTEGER NOT NULL,
  material_at INTEGER NOT NULL DEFAULT 0, done_at INTEGER NOT NULL DEFAULT 0, counts TEXT NOT NULL DEFAULT '{}',
  shown_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS learn_applied (item_key TEXT PRIMARY KEY, run_id TEXT NOT NULL) WITHOUT ROWID;
PRAGMA user_version=7;
`

// ConfirmWaitTTL is how long a confirm_waits row waits for the person by default: its expires_at is
// asked_at plus this (계획 D1).
const ConfirmWaitTTL = 24 * time.Hour

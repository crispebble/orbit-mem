package memory

// 스키마 7(계획 · 묻지 않고 알아서 하는 기억 관리 D1). 열과 표를 더하기만 하고 채우기는 없다: 옛 발언 기록은 세션과
// 전체 글 해시가 빈 채 남는다(원문이 없으니 해시를 다시 만들 수 없다). 이 판은 발언을 더 기록하지 않는다. 스키마 6
// 실행 파일은 버전이 높은 DB를 거절하므로(ErrSchemaNewer) 되돌릴 때는 이행 전에 남긴 사본(Open의 before-schema)으로
// 돌아간다.
//
//   - utterances.session·utterances.full_hash 칸과 utterances_full 색인, confirm_waits(사람의 확인을 기다리는 줄)도 이 판이
//     더했으나 스키마 8이 표째 지운다(schema8.go). 이 문장은 더는 그것을 만들지 않는다.
//   - transcript_cursors: 호스트 대화 기록을 어디까지 읽었는지(세션마다 한 줄). anchor·offset은 읽은 위치이고 원문이
//     아니다. 스키마 8부터는 세션 → 대화 기록 경로(path)와 기기(device, addColumns)만 쓴다. parent_session·parent_via는 이 세션이 이어받은 앞 세션과 그 근거(예: /clear 뒤 대화 기록의 derived-from
//     줄)를 담는다.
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
CREATE TABLE IF NOT EXISTS learn_runs (
  id TEXT PRIMARY KEY, ticket_hash TEXT NOT NULL, state TEXT NOT NULL, created_at INTEGER NOT NULL,
  material_at INTEGER NOT NULL DEFAULT 0, done_at INTEGER NOT NULL DEFAULT 0, counts TEXT NOT NULL DEFAULT '{}',
  shown_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS learn_applied (item_key TEXT PRIMARY KEY, run_id TEXT NOT NULL) WITHOUT ROWID;
PRAGMA user_version=7;
`

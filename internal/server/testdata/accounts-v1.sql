-- 0.27.0이 만든 server.db와 같은 꼴(user_version 1)과, 그때 있던 줄. 시험이 이것으로 옛 파일을 만든다: 스키마가 바뀌어도 고치지 않는다.
-- 토큰과 코드의 원문은 accounts_upgrade_test.go에 있다. 실제로 내준 적이 없는 값이다.
CREATE TABLE IF NOT EXISTS users (id TEXT PRIMARY KEY, name TEXT NOT NULL, name_key TEXT NOT NULL UNIQUE,
  created_at INTEGER NOT NULL, disabled_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS spaces (id TEXT PRIMARY KEY, owner TEXT NOT NULL REFERENCES users(id), kind TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS spaces_personal ON spaces(owner) WHERE kind='personal';
CREATE TABLE IF NOT EXISTS devices (id TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id), name TEXT NOT NULL,
  token_hash TEXT NOT NULL UNIQUE, created_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0, revoked_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS devices_user ON devices(user_id);
CREATE TABLE IF NOT EXISTS connect_codes (code_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id),
  expires_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS audit (id INTEGER PRIMARY KEY, at INTEGER NOT NULL, user_id TEXT NOT NULL, device_id TEXT NOT NULL DEFAULT '', what TEXT NOT NULL);
INSERT INTO users(id, name, name_key, created_at, disabled_at) VALUES
  ('u-0000000000a1', '하영', '하영', 1767000000000, 0), ('u-0000000000a2', 'Min', 'min', 1767000001000, 1767000002000);
INSERT INTO spaces(id, owner, kind, created_at) VALUES
  ('s-0000000000b1', 'u-0000000000a1', 'personal', 1767000000000), ('s-0000000000b2', 'u-0000000000a2', 'personal', 1767000001000);
INSERT INTO devices(id, user_id, name, token_hash, created_at, used_at, revoked_at) VALUES
  ('d-0000000000c1', 'u-0000000000a1', '노트북', '7c267128d1d6b3955a7de71be565c16e604531bcb3871682c01f4fadcdbe3616', 1767000003000, 1767000004000, 0),
  ('d-0000000000c2', 'u-0000000000a1', '옛 기기', '0c073cbfbc3526ee9880364b75c8d4d7a0227f191be6cbd33681aff907f6c498', 1767000003000, 1767000004000, 1767000005000);
INSERT INTO connect_codes(code_hash, user_id, expires_at, used_at) VALUES ('729e7a258bcf993717962aa2ff327a22ad8fab9d721e1c18b490d86c4331b7ea', 'u-0000000000a1', 4102444800000, 0);
INSERT INTO audit(at, user_id, device_id, what) VALUES (1767000000000, 'u-0000000000a1', '', 'user.added'), (1767000003000, 'u-0000000000a1', 'd-0000000000c1', 'device.added');
PRAGMA user_version=1;

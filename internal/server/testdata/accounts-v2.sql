-- 0.28.0이 만든 server.db와 같은 꼴(user_version 2)과, 그때 있던 줄. 시험이 이것으로 옛 파일을 만든다: 스키마가 바뀌어도 고치지 않는다.
-- 비밀번호, 토큰, 코드의 원문은 accounts_upgrade_test.go에 있다. 실제로 내준 적이 없는 값이다. 계정과 노트북은 accounts-v1.sql과 같다.
CREATE TABLE IF NOT EXISTS users (id TEXT PRIMARY KEY, name TEXT NOT NULL, name_key TEXT NOT NULL UNIQUE,
  created_at INTEGER NOT NULL, disabled_at INTEGER NOT NULL DEFAULT 0, password_hash TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS spaces (id TEXT PRIMARY KEY, owner TEXT NOT NULL REFERENCES users(id), kind TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS spaces_personal ON spaces(owner) WHERE kind='personal';
CREATE TABLE IF NOT EXISTS devices (id TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id), name TEXT NOT NULL,
  token_hash TEXT NOT NULL UNIQUE, created_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0, revoked_at INTEGER NOT NULL DEFAULT 0,
  kind TEXT NOT NULL DEFAULT 'device', access TEXT NOT NULL DEFAULT 'write', client TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS devices_user ON devices(user_id);
CREATE TABLE IF NOT EXISTS connect_codes (code_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id),
  expires_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0, access TEXT NOT NULL DEFAULT 'write', made_by TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS audit (id INTEGER PRIMARY KEY, at INTEGER NOT NULL, user_id TEXT NOT NULL, device_id TEXT NOT NULL DEFAULT '', what TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS password_codes (code_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id),
  expires_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS web_sessions (token_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id), purpose TEXT NOT NULL,
  request_hash TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS web_sessions_user ON web_sessions(user_id);
CREATE TABLE IF NOT EXISTS login_failures (name_key TEXT PRIMARY KEY, count INTEGER NOT NULL, last_at INTEGER NOT NULL, until INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS auth_codes (code_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id), client TEXT NOT NULL,
  redirect_uri TEXT NOT NULL, challenge TEXT NOT NULL, resource TEXT NOT NULL DEFAULT '', access TEXT NOT NULL, name TEXT NOT NULL,
  device_id TEXT NOT NULL DEFAULT '', expires_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS app_tokens (token_hash TEXT PRIMARY KEY, device_id TEXT NOT NULL REFERENCES devices(id), kind TEXT NOT NULL,
  expires_at INTEGER NOT NULL, replaced_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS app_tokens_device ON app_tokens(device_id);
INSERT INTO users(id, name, name_key, created_at, disabled_at, password_hash) VALUES
  ('u-0000000000a1', '하영', '하영', 1767000000000, 0, '$argon2id$v=19$m=19456,t=2,p=1$dGVzdGRhdGEtc2FsdC0wMA$TCz/TErW1UtQnGIe5Owm3iUTorGB0MGihrcZLHNzgJs'),
  ('u-0000000000a2', 'Min', 'min', 1767000001000, 1767000002000, '$argon2id$v=19$m=19456,t=2,p=1$dGVzdGRhdGEtc2FsdC0wMQ$0PN4HtB5gGc1l7eqBrlsxfNtanBGk9P11bCBfuWxwxs');
INSERT INTO spaces(id, owner, kind, created_at) VALUES
  ('s-0000000000b1', 'u-0000000000a1', 'personal', 1767000000000), ('s-0000000000b2', 'u-0000000000a2', 'personal', 1767000001000);
INSERT INTO devices(id, user_id, name, token_hash, created_at, used_at, revoked_at, kind, access, client) VALUES
  ('d-0000000000c1', 'u-0000000000a1', '노트북', '7c267128d1d6b3955a7de71be565c16e604531bcb3871682c01f4fadcdbe3616', 1767000003000, 1767000004000, 0, 'device', 'write', ''),
  ('d-0000000000c2', 'u-0000000000a1', '옛 기기', '0c073cbfbc3526ee9880364b75c8d4d7a0227f191be6cbd33681aff907f6c498', 1767000003000, 1767000004000, 1767000005000, 'device', 'write', ''),
  ('d-0000000000c3', 'u-0000000000a1', '대화 앱', 'nobody-has-the-token-of-this-column', 1767000003000, 1767000004000, 0, 'app', 'read', 'test-app'),
  ('d-0000000000c4', 'u-0000000000a2', '멈춘 노트북', '1f3cec98a0ecdfb2c803654889152384583f74540c6f4ab4cf798b169eb25f52', 1767000001000, 1767000001000, 0, 'device', 'write', 'orbit-mem-cli');
INSERT INTO app_tokens(token_hash, device_id, kind, expires_at, replaced_at) VALUES
  ('9c714dfe377a0dde893d4ed796a93c5b6e10b1b796b5c4502656b769a5212070', 'd-0000000000c3', 'access', 4102444800000, 0),
  ('bb33b55e863c2f200ee83214b1fd4a8cb6b597c00f0f1b4105e6d778d146d7f2', 'd-0000000000c3', 'refresh', 4102444800000, 0);
INSERT INTO web_sessions(token_hash, user_id, purpose, request_hash, created_at, expires_at) VALUES
  ('30b80f2a6a89a0e9762490d04a8da922c25cbfe218ff74af4c4132b133eac5c3', 'u-0000000000a1', 'list', '', 1767000003000, 4102444800000),
  ('5f3dc37173291f392dbce22aa92460fbf75b332bce4615651db01609697b02d4', 'u-0000000000a2', 'list', '', 1767000001000, 4102444800000);
INSERT INTO connect_codes(code_hash, user_id, expires_at, used_at, access, made_by) VALUES
  ('729e7a258bcf993717962aa2ff327a22ad8fab9d721e1c18b490d86c4331b7ea', 'u-0000000000a1', 4102444800000, 0, 'write', ''),
  ('8b1237a3dde1233887b2827a344cbd439b53928417ce03681873677c0dcddfbf', 'u-0000000000a2', 4102444800000, 0, 'write', '');
INSERT INTO password_codes(code_hash, user_id, expires_at, used_at) VALUES ('76b9d20ea236a57ac7c2715173f80ca32e32a704f83fa0e1efeb8f4939110993', 'u-0000000000a2', 4102444800000, 0);
INSERT INTO auth_codes(code_hash, user_id, client, redirect_uri, challenge, resource, access, name, device_id, expires_at, used_at) VALUES
  ('92afb6597e9d78b47269d05b7e0d9c478f3a32e421a25ed2d3356091b06b3348', 'u-0000000000a2', 'test-app', 'https://app.example.com/callback', '', '', 'read', '앱', '', 4102444800000, 0);
INSERT INTO audit(at, user_id, device_id, what) VALUES (1767000000000, 'u-0000000000a1', '', 'user.added'), (1767000002000, 'u-0000000000a2', '', 'user.disabled');
PRAGMA user_version=2;

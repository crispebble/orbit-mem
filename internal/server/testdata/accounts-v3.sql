-- 0.29.0부터 0.30.1까지의 server.db(user_version 3)와, 그때 있던 줄. 시험이 이것으로 옛 파일을 만든다: 스키마가 바뀌어도 고치지 않는다.
-- 버전 3의 코드로 계정과 연결을 만들어 떴다. id, 해시와 끝나는 때만 시험의 값으로 바꾸었다. 원문은 accounts_upgrade_test.go에 있고, 실제로
-- 내준 적이 없는 값이다. 하영은 일반 계정, Min은 멈춘 계정, Sol은 관리자, Ari는 승인을 기다리는 계정이다.
CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT NOT NULL, name_key TEXT NOT NULL UNIQUE,
  created_at INTEGER NOT NULL, password_hash TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT 'active' CHECK(state IN ('active','waiting','stopped')), state_at INTEGER NOT NULL DEFAULT 0,
  admin INTEGER NOT NULL DEFAULT 0, note TEXT NOT NULL DEFAULT '', signup_from TEXT NOT NULL DEFAULT '');
CREATE TABLE spaces (id TEXT PRIMARY KEY, owner TEXT NOT NULL REFERENCES users(id), kind TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE TABLE devices (id TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id), name TEXT NOT NULL,
  token_hash TEXT NOT NULL UNIQUE, created_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0, revoked_at INTEGER NOT NULL DEFAULT 0,
  kind TEXT NOT NULL DEFAULT 'device', access TEXT NOT NULL DEFAULT 'write', client TEXT NOT NULL DEFAULT '');
CREATE TABLE connect_codes (code_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id),
  expires_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0, access TEXT NOT NULL DEFAULT 'write', made_by TEXT NOT NULL DEFAULT '');
CREATE TABLE audit (id INTEGER PRIMARY KEY, at INTEGER NOT NULL, user_id TEXT NOT NULL, device_id TEXT NOT NULL DEFAULT '', what TEXT NOT NULL);
CREATE TABLE password_codes (code_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id),
  expires_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE web_sessions (token_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id), purpose TEXT NOT NULL,
  request_hash TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL);
CREATE TABLE login_failures (name_key TEXT PRIMARY KEY, count INTEGER NOT NULL, last_at INTEGER NOT NULL, until INTEGER NOT NULL DEFAULT 0);
CREATE TABLE auth_codes (code_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id), client TEXT NOT NULL,
  redirect_uri TEXT NOT NULL, challenge TEXT NOT NULL, resource TEXT NOT NULL DEFAULT '', access TEXT NOT NULL, name TEXT NOT NULL,
  device_id TEXT NOT NULL DEFAULT '', expires_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE app_tokens (token_hash TEXT PRIMARY KEY, device_id TEXT NOT NULL REFERENCES devices(id), kind TEXT NOT NULL,
  expires_at INTEGER NOT NULL, replaced_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE UNIQUE INDEX spaces_personal ON spaces(owner) WHERE kind='personal';
CREATE INDEX devices_user ON devices(user_id);
CREATE INDEX web_sessions_user ON web_sessions(user_id);
CREATE INDEX app_tokens_device ON app_tokens(device_id);
INSERT INTO users(id, name, name_key, created_at, password_hash, state, state_at, admin, note, signup_from) VALUES
  ('u-0000000000a3', 'Sol', 'sol', 1767000000000, '$argon2id$v=19$m=19456,t=2,p=1$dGVzdGRhdGEtc2FsdC0wMA$TCz/TErW1UtQnGIe5Owm3iUTorGB0MGihrcZLHNzgJs', 'active', 1767000000000, 1, '', ''),
  ('u-0000000000a1', '하영', '하영', 1767000001000, '$argon2id$v=19$m=19456,t=2,p=1$dGVzdGRhdGEtc2FsdC0wMA$TCz/TErW1UtQnGIe5Owm3iUTorGB0MGihrcZLHNzgJs', 'active', 1767000001000, 0, '', ''),
  ('u-0000000000a2', 'Min', 'min', 1767000001000, '$argon2id$v=19$m=19456,t=2,p=1$dGVzdGRhdGEtc2FsdC0wMQ$0PN4HtB5gGc1l7eqBrlsxfNtanBGk9P11bCBfuWxwxs', 'stopped', 1767000005000, 0, '', ''),
  ('u-0000000000a4', 'Ari', 'ari', 1767000005000, '$argon2id$v=19$m=19456,t=2,p=1$dGVzdGRhdGEtc2FsdC0wMA$TCz/TErW1UtQnGIe5Owm3iUTorGB0MGihrcZLHNzgJs', 'waiting', 1767000005000, 0, '옆자리입니다', '8819ee3094b439d1f2f5f683178a6c84dae52234ee11c58e04acb59e8235505c');
INSERT INTO spaces(id, owner, kind, created_at) VALUES
  ('s-0000000000b3', 'u-0000000000a3', 'personal', 1767000000000),
  ('s-0000000000b1', 'u-0000000000a1', 'personal', 1767000001000),
  ('s-0000000000b2', 'u-0000000000a2', 'personal', 1767000001000),
  ('s-0000000000b4', 'u-0000000000a4', 'personal', 1767000005000);
INSERT INTO devices(id, user_id, name, token_hash, created_at, used_at, revoked_at, kind, access, client) VALUES
  ('d-0000000000c5', 'u-0000000000a3', '서재', 'f4f4ec5e34a3ed2d0e68401a6b18fbc9125730c69b86b1c3676d6ef3d8929799', 1767000000000, 1767000000000, 0, 'device', 'write', ''),
  ('d-0000000000c1', 'u-0000000000a1', '노트북', '7c267128d1d6b3955a7de71be565c16e604531bcb3871682c01f4fadcdbe3616', 1767000003000, 1767000003000, 0, 'device', 'write', ''),
  ('d-0000000000c2', 'u-0000000000a1', '옛 기기', '0c073cbfbc3526ee9880364b75c8d4d7a0227f191be6cbd33681aff907f6c498', 1767000003000, 1767000003000, 1767000005000, 'device', 'write', ''),
  ('d-0000000000c6', 'u-0000000000a1', '거실', '70ded72581c460dc2b9ab6c709849a4d908cb424bd96d1c774870dc5dd7211dd', 1767000003000, 1767000003000, 0, 'device', 'read', ''),
  ('d-0000000000c3', 'u-0000000000a1', '대화 앱', '53433e144701e22c9dccc5f3010229b9e4c214d1e01bc79944ff9e51ff6ab07f', 1767000003000, 1767000003000, 0, 'app', 'read', 'test-app'),
  ('d-0000000000c4', 'u-0000000000a2', '멈춘 노트북', '1f3cec98a0ecdfb2c803654889152384583f74540c6f4ab4cf798b169eb25f52', 1767000003000, 1767000003000, 0, 'device', 'write', '');
INSERT INTO connect_codes(code_hash, user_id, expires_at, used_at, access, made_by) VALUES
  ('729e7a258bcf993717962aa2ff327a22ad8fab9d721e1c18b490d86c4331b7ea', 'u-0000000000a1', 4102444800000, 0, 'write', '');
INSERT INTO audit(id, at, user_id, device_id, what) VALUES
  (1, 1767000000000, 'u-0000000000a3', '', 'user.added'),
  (2, 1767000000000, 'u-0000000000a3', '', 'code.made'),
  (3, 1767000000000, 'u-0000000000a3', 'd-0000000000c5', 'device.added'),
  (4, 1767000001000, 'u-0000000000a1', '', 'user.added'),
  (5, 1767000001000, 'u-0000000000a1', '', 'password.code'),
  (6, 1767000001000, 'u-0000000000a1', '', 'password.set'),
  (7, 1767000001000, 'u-0000000000a2', '', 'user.added'),
  (8, 1767000001000, 'u-0000000000a2', '', 'password.code'),
  (9, 1767000001000, 'u-0000000000a2', '', 'password.set'),
  (10, 1767000003000, 'u-0000000000a1', '', 'code.made'),
  (11, 1767000003000, 'u-0000000000a1', 'd-0000000000c1', 'device.added'),
  (12, 1767000003000, 'u-0000000000a1', '', 'code.made'),
  (13, 1767000003000, 'u-0000000000a1', 'd-0000000000c2', 'device.added'),
  (14, 1767000003000, 'u-0000000000a1', '', 'code.made'),
  (15, 1767000003000, 'u-0000000000a1', 'd-0000000000c6', 'device.added'),
  (16, 1767000003000, 'u-0000000000a1', 'd-0000000000c6', 'device.access'),
  (17, 1767000003000, 'u-0000000000a1', 'd-0000000000c3', 'device.added'),
  (18, 1767000003000, 'u-0000000000a2', '', 'code.made'),
  (19, 1767000003000, 'u-0000000000a2', 'd-0000000000c4', 'device.added'),
  (20, 1767000005000, 'u-0000000000a1', 'd-0000000000c2', 'device.revoked'),
  (21, 1767000005000, 'u-0000000000a2', '', 'user.disabled'),
  (22, 1767000005000, 'u-0000000000a4', '', 'user.added'),
  (23, 1767000005000, 'u-0000000000a1', '', 'code.made');
INSERT INTO web_sessions(token_hash, user_id, purpose, request_hash, created_at, expires_at) VALUES
  ('b2a6c66fef021193f4ca48eee581775118764666667df75e18ecde305f482a85', 'u-0000000000a3', 'list', '', 1767000000000, 4102444800000),
  ('30b80f2a6a89a0e9762490d04a8da922c25cbfe218ff74af4c4132b133eac5c3', 'u-0000000000a1', 'list', '', 1767000003000, 4102444800000);
INSERT INTO login_failures(name_key, count, last_at, until) VALUES
  ('d2efaa6dd6ae6136c19944fae329efd3fb2babe1e6eec26982a422aa60d222b8', 1, 1767000005000, 0);
INSERT INTO auth_codes(code_hash, user_id, client, redirect_uri, challenge, resource, access, name, device_id, expires_at, used_at) VALUES
  ('8090a59d1a8e0ed85741239253a5bc4644ac571901b8fd6b2df22be578858171', 'u-0000000000a1', 'test-app', 'https://app.example.com/callback', 'yWq8ube4Br5KavsOtJV9T1uAfNK-_RjBNUZfXSBFXNA', 'https://mem.example.com/mcp', 'read', '대화 앱', 'd-0000000000c3', 1767000063000, 1767000003000);
INSERT INTO app_tokens(token_hash, device_id, kind, expires_at, replaced_at) VALUES
  ('9c714dfe377a0dde893d4ed796a93c5b6e10b1b796b5c4502656b769a5212070', 'd-0000000000c3', 'access', 4102444800000, 0),
  ('bb33b55e863c2f200ee83214b1fd4a8cb6b597c00f0f1b4105e6d778d146d7f2', 'd-0000000000c3', 'refresh', 4102444800000, 0);
INSERT INTO settings(key, value) VALUES
  ('signup', 'request'),
  ('max_accounts', '7'),
  ('max_bytes', '31457280'),
  ('address', 'https://mem.example.com'),
  ('address_from', 'given');
PRAGMA user_version=3;

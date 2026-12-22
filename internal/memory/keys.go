package memory

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
)

// 여러 파일이 함께 쓰는 도우미: 현재 값 판정, 출처에 남기는 발췌, 이 DB의 솔트 해시.

// live says whether a memory in state is recalled (current).
func live(state string) bool { return state == StateCurrent }

// metaUtteranceSalt is the meta key holding this DB's HMAC key (hex). It is made by the first use and never
// changed: a new key would leave every kept hash unmatchable. The key name stays as the utterance record named
// it, so a DB that already has one keeps it.
const metaUtteranceSalt = "utterance.salt"

// maxExcerptBytes is how much of an excerpt a source keeps (addSourceTx).
const maxExcerptBytes = 8 << 10

// storedExcerpt is the excerpt as a source keeps it: secrets masked, cut at maxExcerptBytes on a rune
// boundary. cut says it was cut (its last word may be a part of a word).
func storedExcerpt(s string) (string, bool) {
	s = MaskSecrets(s)
	if len(s) <= maxExcerptBytes {
		return s, false
	}
	return truncateBytes(s, maxExcerptBytes), true
}

// pieceHash is the salted hash of key kept in place of the text: HMAC-SHA256 with the DB's salt, its first 16
// bytes in hex. The salt keeps one DB's hashes from being matched with a table computed for another; it does not
// stop someone holding the same DB file from trying short texts.
func pieceHash(salt []byte, key string) string {
	h := hmac.New(sha256.New, salt)
	h.Write([]byte(key))
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// utteranceSaltTx returns this DB's salt, making it when create is true and there is none yet (nil without
// error when there is none and create is false). Of two processes making it together the first insert wins and
// both read that one back.
func utteranceSaltTx(tx *sql.Tx, create bool) ([]byte, error) {
	if create {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO meta(key,value) VALUES(?,?)`, metaUtteranceSalt, hex.EncodeToString(b)); err != nil {
			return nil, err
		}
	}
	var v string
	err := tx.QueryRow(`SELECT value FROM meta WHERE key=?`, metaUtteranceSalt).Scan(&v)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return hex.DecodeString(v)
}

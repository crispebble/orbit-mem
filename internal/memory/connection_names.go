package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// ConnectionNames are the names of the connections of one account, by connection id (ConnectionDevice), as its server gives
// them. Tag stands for the whole of them: a replica shows the Tag it has, and the same Tag is the same names. "" is no names.
type ConnectionNames struct {
	Tag   string            `json:"tag"`
	Names map[string]string `json:"names"`
}

// NewConnectionNames is names with their Tag.
func NewConnectionNames(names map[string]string) ConnectionNames {
	if len(names) == 0 {
		return ConnectionNames{}
	}
	b, _ := json.Marshal(names) // 키 순서대로 적혀 같은 이름이면 늘 같은 글이다
	sum := sha256.Sum256(b)
	return ConnectionNames{Tag: hex.EncodeToString(sum[:8]), Names: names}
}

// metaConnectionNames holds the ConnectionNames a replica was last given.
const metaConnectionNames = "connection.names"

// ConnectionNames are the names last kept with SetConnectionNames, none when there are none or they cannot be read.
func (s *Store) ConnectionNames() (out ConnectionNames) {
	if json.Unmarshal([]byte(s.StateMeta(metaConnectionNames)), &out) != nil {
		return ConnectionNames{}
	}
	return out
}

// SetConnectionNames keeps names in place of those before.
func (s *Store) SetConnectionNames(names ConnectionNames) error {
	b, err := json.Marshal(names)
	if err != nil {
		return err
	}
	return s.SetStateMeta(metaConnectionNames, string(b))
}

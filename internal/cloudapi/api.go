// Package cloudapi is what a device and orbit-mem-server say to each other: the paths, the bodies and the error codes.
// Both sides are built from it.
package cloudapi

import (
	"encoding/json"

	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// Paths. All but PathConnect and PathHealth need the device's token (Authorization: Bearer).
const (
	PathHealth  = "/healthz"
	PathConnect = "/v1/connect"
	PathCall    = "/v1/call"
	PathChanges = "/v1/changes"
	PathForget  = "/v1/forget"
	PathImport  = "/v1/import"
	PathDevices = "/v1/devices" // 하나를 끊을 때는 뒤에 /<기기 id>
	PathCodes   = "/v1/codes"
	PathRoom    = "/v1/room" // 0.29.0부터 있다: 앞의 서버는 404로 답한다
)

// The login of a computer (OAuth 2.1 with PKCE). PathServerInfo is the document of the authorization server (RFC 8414): a
// server of before 0.28, or one without a public address, answers it with 404. LoginClient is the client_id.
const (
	PathServerInfo = "/.well-known/oauth-authorization-server"
	LoginClient    = "orbit-mem-cli"
)

// LoginOut is the answer of the token endpoint to the login of a computer. Token is given here only and has no end.
type LoginOut struct {
	Token     string `json:"access_token"`
	TokenType string `json:"token_type"` // Bearer
	Scope     string `json:"scope"`
	Device    string `json:"device"`
	Name      string `json:"name"`    // 연결의 이름. 사람이 화면에서 고친 것일 수 있고, 다시 로그인하면 앞의 이름이 남는다
	Access    string `json:"access"`  // AccessRead나 AccessWrite
	Account   string `json:"account"` // 계정 id. 다시 로그인할 때 같은 계정인지 본다
	Server    string `json:"server"`  // 아래 셋은 ConnectOut과 같다
	Schema    int    `json:"schema"`
	Contract  int    `json:"contract"`
}

// Query parameters of PathChanges.
const (
	QueryEpoch = "epoch"
	QueryAfter = "after"
)

// MaxBody is the size of the largest request body the server reads.
const MaxBody = 1 << 20

// HeaderAccess is on every answer to a connection the server knows, a refusal too: what it may do now, AccessRead or
// AccessWrite. A server of before 0.28 does not send it, and all its connections may write.
const HeaderAccess = "Orbit-Access"

// What a connection may do.
const (
	AccessRead  = "read"  // 찾고 읽고 받기만 한다
	AccessWrite = "write" // 기억과 연결을 바꿀 수도 있다
)

// Codes of an Error.
const (
	CodeBadRequest   = "bad-request"
	CodeUnauthorized = "unauthorized"
	CodeBadCode      = "bad-code"
	CodeNotFound     = "not-found"
	CodeTooLarge     = "too-large"
	CodeTooMany      = "too-many"
	CodeReadOnly     = "read-only" // 이 연결은 읽기 전용이다: 아무것도 바뀌지 않았다
	CodeRefused      = "refused"   // 규칙에 어긋난 일: 까닭은 Message
	CodeFull         = "full"      // 계정의 용량이나 서버의 디스크가 모자란다: 까닭은 Message. 앞의 일부는 들어갔을 수 있다(ImportIn)
	CodeInternal     = "internal"
	// CodeNotReady comes with 503 from a server that nobody has set up, that closed before anybody did, or that cannot tell. It
	// says nothing of the token: do not connect again because of it.
	CodeNotReady = "not-ready"
)

// Error is the body of every answer that is not 2xx.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

func (e *Error) Error() string {
	if e.Message == "" {
		return e.Code
	}
	return e.Message
}

// ConnectIn trades a connect code for a device.
type ConnectIn struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// ConnectOut is the new device. Token is given here only.
type ConnectOut struct {
	Token    string `json:"token"`
	Device   string `json:"device"`
	Server   string `json:"server"`   // orbit-mem-server의 판
	Schema   int    `json:"schema"`   // 기억 DB 스키마
	Contract int    `json:"contract"` // host 계약
}

// CallIn runs one memory tool: a request of host contract 3 for its operation call. At is where the device's replica is.
type CallIn struct {
	Request json.RawMessage `json:"request"`
	// Person says that the person ran a command, and not the AI. The device says so: whoever holds its token could.
	Person bool            `json:"person,omitempty"`
	At     memory.Position `json:"at"`
}

// CallOut is what the tool gave, or the contract's error, and the changes after At: the call's own are among them, on a
// later page when there are many.
type CallOut struct {
	Result  json.RawMessage `json:"result,omitempty"` // host.CallOut
	Error   *host.Error     `json:"error,omitempty"`
	Changes *memory.Changes `json:"changes,omitempty"`
}

// ForgetIn deletes memories for good. Only a person asks for it.
type ForgetIn struct {
	IDs    []string        `json:"ids"`
	Reason string          `json:"reason,omitempty"`
	Quote  string          `json:"quote,omitempty"`
	At     memory.Position `json:"at"`
}

// ForgetOut is what was deleted, and the changes after ForgetIn.At.
type ForgetOut struct {
	Forgotten []string        `json:"forgotten"`
	Touched   []string        `json:"touched"`
	Changes   *memory.Changes `json:"changes,omitempty"`
}

// ImportIn puts memories of the device into the space as they are, and links between memories that are there. A memory
// that is there already is left alone, so the same body can be sent again.
type ImportIn struct {
	Memories []memory.Memory `json:"memories,omitempty"`
	Links    []ImportLink    `json:"links,omitempty"`
}

// ImportLink is a link between two memories.
type ImportLink struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Kind   string `json:"kind,omitempty"`
	Note   string `json:"note,omitempty"`
	Origin string `json:"origin"`
}

// MaxImport is how many memories and how many links one ImportIn may have.
const MaxImport = 200

// ImportRefused is the status of a memory the entry check refused, beside those of memory.ImportResult.
const ImportRefused = "refused"

// ImportOut says what became of each memory (memory.ImportDone and the others, ImportRefused), by id.
type ImportOut struct {
	Status map[string]string `json:"status"`
	// Unpinned are the core memories that found no room in the space's core.
	Unpinned []string `json:"unpinned,omitempty"`
	Linked   int      `json:"linked,omitempty"`
}

// RoomOut is how much of its storage the account of the connection uses, in bytes. Limit is 0 for an account without a
// limit, and Left is 0 then too: look at Limit first. The disk of the server may have less room than Left.
type RoomOut struct {
	Used  int64 `json:"used"`
	Limit int64 `json:"limit"`
	Left  int64 `json:"left"`
}

// CodeIn asks for a connect code. No body, or no Access, is a code that connects with AccessWrite, as before 0.28.
type CodeIn struct {
	Access string `json:"access,omitempty"`
}

// CodeOut is a new connect code. Access is what the device that uses it may do. It is empty from a server of before
// 0.28, which does not read CodeIn: that code always connects with AccessWrite.
type CodeOut struct {
	Code      string `json:"code"`
	ExpiresAt int64  `json:"expiresAt"`
	Access    string `json:"access,omitempty"`
}

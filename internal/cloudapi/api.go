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
	PathCall    = "/v1/call" // 0.30.0 전의 쓰기. 컴퓨터를 올리라는 거절만 답한다
	PathWrite   = "/v1/write"
	PathLearn   = "/v1/learn"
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
	QueryNames = "names" // 받아 둔 연결 이름의 Tag, 없으면 빈 값. 칸이 없으면 서버가 이름을 주지 않는다
)

// ChangesOut is the answer of PathChanges. Connections are the names of the connections of the account, all of them, when the
// request has QueryNames and they are not those it names. A connection that may only read gets none, as it may not list the
// connections either (PathDevices). A server of before this field ignores the query, and a computer of before it the field.
//
// Products is the ProductsTag of the pairs the server has of this connection, that of no pairs when it has none. nil is a
// connection that may only read, a server of before this field, or one that could not read them: send no pairs then.
type ChangesOut struct {
	memory.Changes
	Connections *memory.ConnectionNames `json:"connections,omitempty"`
	Products    *string                 `json:"products,omitempty"`
}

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
	// CodeNotReady comes with 503 from a server that nobody has set up, that closed before anybody did, or that cannot tell, and
	// with 408 from one that the request did not reach whole. It says nothing of the token or the request: do not connect again
	// because of it, and send the request again later.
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
	// Was is the device this computer was before it disconnected: it goes on with it when it may. 0.30.0
	// does not read it.
	Was string `json:"was,omitempty"`
}

// ConnectOut is the new device. Token is given here only.
type ConnectOut struct {
	Token    string `json:"token"`
	Device   string `json:"device"`
	Server   string `json:"server"`   // orbit-mem-server의 판
	Schema   int    `json:"schema"`   // 기억 DB 스키마
	Contract int    `json:"contract"` // host 계약
}

// CallOut is what the tool gave, or the contract's error, and the changes after WriteIn.At: the call's own are among them, on
// a later page when there are many.
type CallOut struct {
	Result  json.RawMessage `json:"result,omitempty"` // host.CallOut
	Error   *host.Error     `json:"error,omitempty"`
	Changes *memory.Changes `json:"changes,omitempty"`
}

// WriteIn runs one memory tool that writes (memory_save, memory_update, memory_revert), perhaps long after it was called,
// and perhaps sent before: the server applies it once, however often it comes. A device sends its writes to one memory in
// the order it made them, each once the one before has ended (WriteOut).
//
// A body over MaxBody is answered with status 413, always: that is a refusal, and sending the write again does not help. A
// device measures the body before it sends it.
type WriteIn struct {
	// Request is a request of host contract 3 for its operation call.
	Request json.RawMessage `json:"request"`
	// Person says that the person ran a command, and not the AI. The device says so: whoever holds its token could.
	Person bool `json:"person,omitempty"`
	// At is where the device's replica is now, and not where it was when the write was made.
	At memory.Position `json:"at"`
	// Op names the write: "l-" and 12 hex digits, made by the device. It is the id of the write's first ledger line. What
	// comes with an Op the server has applied is the same write, whatever else it says.
	Op string `json:"op"`
	// Memory is the id the memory gets when the write makes one: "m-" and 12 hex digits. Empty is an id the server makes.
	Memory string `json:"memory,omitempty"`
	// MadeAt is when the write was made and SentAt when this request was sent, both on the clock of the device (Unix ms),
	// which may be wrong: the server counts the time between them back from its own now. A write is always later than the
	// one the device sent before it to the same memory, even when the server's clock went back in between.
	MadeAt int64 `json:"madeAt"`
	SentAt int64 `json:"sentAt"`
	// Seen is each memory of the write, by id, as the device had it when the write was made. It stays the same however often
	// the write is sent. Basis.At is on the clock of the server, as it gave it; 0 is a memory it has not given a time to.
	Seen map[string]memory.Basis `json:"seen,omitempty"`
	// Mine is each memory of the write as the write left it on the device. Without it a write whose memories have changed on
	// the server is not applied (memory.LateUnseen); with it the two are merged.
	Mine map[string]memory.Content `json:"mine,omitempty"`
	// Splits are the open marks of split texts the device had when the write was made: an edit settles those of its memory.
	Splits []string `json:"splits,omitempty"`
	// Undoes are the ids of the ledger lines a memory_revert undid on the device. The revert of a session undoes these and
	// no others, as the session may have written on at the server since: those that are not there are left out, and with
	// none there the write is refused. When it has none and the server cannot undo the session as Seen has it, the answer
	// is memory.LateUnseen, even with Mine.
	Undoes []string `json:"undoes,omitempty"`
}

// WriteOut is what became of a write. It comes with status 200; an Error with another status says that the request was not
// taken, and nothing of the write itself. Exactly one of these holds:
//
//   - Outcome is not empty and not memory.LateUnseen: the write has ended. The device takes it off its list.
//   - Outcome is memory.LateUnseen: nothing was written, and the same request gets the same answer. The device works out Mine,
//     and Undoes for a revert, and sends the write again with them, with the same Op, MadeAt and Seen.
//   - Outcome is empty and Retry is true: the device keeps the write and sends it again later, with nothing changed but SentAt
//     and At.
//   - Outcome is empty and Retry is false: the write is refused and always will be. Why says it to the user.
type WriteOut struct {
	// CallOut has the tool's answer, or its error when Outcome is empty. Result may be missing from a write that has ended:
	// its memory was deleted for good since. Changes come with every answer the server could read them for.
	CallOut
	// Outcome is how the write ended:
	//
	//	memory.LateApplied  written now; a value that someone else set later stands
	//	memory.LateAlready  written before, when it came with the same Op; Notes are those of that time
	//	memory.LateSplit    written, and a text that lost to a later one is kept in the history with a mark on the memory
	//	memory.LateDropped  nothing of it was left to write
	//	memory.LateUnseen   not written: a memory of it is not as Seen has it, and there is no Mine, or no Undoes for a session
	Outcome string `json:"outcome,omitempty"`
	// Retry says that the server could not write now and may later: the account or the disk is full, it took too long, the
	// database was locked, or the server has a trouble of its own. It may have been written after all, which the Op settles.
	Retry bool `json:"retry,omitempty"`
	// Why is why the write is refused or has to wait, for the user to read. It is empty when that is the server's own
	// trouble or a time limit: Error.Code tells those apart.
	Why string `json:"why,omitempty"`
	// Notes are what a write that has ended could not do as asked.
	Notes []memory.LateNote `json:"notes,omitempty"`
	// Through is at or after the last change of a write that has ended: a replica that has come so far has it. The zero
	// Position is not known. Changes may end before it, when there are more pages.
	Through memory.Position `json:"through,omitzero"`
}

// LearnName is what a cleanup report is called where a write is named by its tool (host.CallOut.Name, host.Error.Name).
const LearnName = "memory_learn_report"

// LearnIn gives the server the items of a learning cleanup that change its memories, perhaps long after they were worked out,
// and perhaps sent before: as with WriteIn the server applies them once, however often they come, also when it could apply
// none. Op, MadeAt, SentAt and At are those of WriteIn. The answer is a WriteOut that is never memory.LateUnseen; its CallOut
// has a LearnOut, and one that is memory.LateAlready no items.
//
// Since is where the device's replica was before the cleanup read its material: an item is not applied to a memory that
// something else than Run changed after it, nor, without an epoch, to any memory there was. LearnSendItem.EvidenceAt is on the
// device's clock, as MadeAt is. A folder in LearnItem.AppliesTo is one of the device that sends it. Changes and CoreDown are
// what the run may still change. The server holds them, and the number of items, to the limits of one cleanup.
//
// It has no LearnCorrection, which is an event of the device, and nothing of a conversation but the quotes of the items.
type LearnIn struct {
	memory.LearnSending
	At     memory.Position `json:"at"`
	Op     string          `json:"op"`
	MadeAt int64           `json:"madeAt"`
	SentAt int64           `json:"sentAt"`
}

// LearnOut is what became of each item of a LearnIn, in order, and how much of the limits they took.
type LearnOut struct {
	memory.LearnReportResult
	Used memory.LearnUsed `json:"used"`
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

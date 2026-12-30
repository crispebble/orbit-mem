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
	PathDevices = "/v1/devices" // 하나를 끊을 때는 뒤에 /<기기 id>
	PathCodes   = "/v1/codes"
)

// Query parameters of PathChanges.
const (
	QueryEpoch = "epoch"
	QueryAfter = "after"
)

// MaxBody is the size of the largest request body the server reads.
const MaxBody = 1 << 20

// Codes of an Error.
const (
	CodeBadRequest   = "bad-request"
	CodeUnauthorized = "unauthorized"
	CodeBadCode      = "bad-code"
	CodeNotFound     = "not-found"
	CodeTooLarge     = "too-large"
	CodeTooMany      = "too-many"
	CodeRefused      = "refused" // 규칙에 어긋난 일: 까닭은 Message
	CodeInternal     = "internal"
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

// CodeOut is a new connect code.
type CodeOut struct {
	Code      string `json:"code"`
	ExpiresAt int64  `json:"expiresAt"`
}

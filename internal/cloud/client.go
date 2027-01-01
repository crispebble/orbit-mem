package cloud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// Errors of a Client.
var (
	ErrAddress      = i18n.Err("cloud.err.address")
	ErrUnreachable  = i18n.Err("cloud.err.unreachable")
	ErrUnauthorized = i18n.Err("cloud.err.unauthorized")
	ErrBadCode      = i18n.Err("cloud.err.bad_code")
	ErrNotServer    = i18n.Err("cloud.err.not_server")
	ErrTooMany      = i18n.Err("cloud.err.too_many")
	ErrServer       = i18n.Err("cloud.err.server")
	// ErrCutShort is a 408, of the server or of something in front of it: the request did not reach it whole. Another one may.
	ErrCutShort = i18n.Err("cloud.err.cut_short")
	// ErrFrontLimit is a write that something in front of the server takes to be too large. A smaller one may go.
	ErrFrontLimit = i18n.Err("cloud.err.front_limit")
	// ErrMisdirected is the server's 421: it does not answer at the address it was asked at, usually because its public
	// address changed. The connection stays good for the new one (Dir.Move). Its text does not say what to do: the error
	// of a request wraps it with the address and that.
	ErrMisdirected = i18n.Err("cloud.err.misdirected")
	// ErrNotSent is a write the server never got, ErrUnsure one it may have done: no answer came back.
	ErrNotSent = i18n.Err("cloud.err.not_sent")
	ErrUnsure  = i18n.Err("cloud.err.unsure")
	// ErrOldServer is a server of before 0.28 asked for a read-only connect code: the code it made can write.
	ErrOldServer = i18n.Err("cloud.err.old_server")
)

// maxAnswer is the size of the largest answer a device reads: a page of changes is about 4 MiB and the last memory of it
// may be large.
const maxAnswer = 64 << 20

// Client talks to one orbit-mem-server.
type Client struct {
	URL   string // CleanURL이 준 것
	Token string
	HTTP  *http.Client // 없으면 기본
	// Answered, when set, is called with what the connection may do (cloudapi.AccessRead or AccessWrite) for every answer
	// that says it, a refusal too. A server of before 0.28 never does.
	Answered func(access string)
	// Refused, when set, is called when the server refuses Token: the connection was ended or its account stopped.
	Refused func()
}

// envProxy is the proxy the environment names (tests replace it).
var envProxy = http.ProxyFromEnvironment

// proxyFor names no proxy for an unencrypted request: its token and memories could be read there too.
func proxyFor(r *http.Request) (*url.URL, error) {
	if r.URL.Scheme == "http" {
		return nil, nil
	}
	return envProxy(r)
}

var defaultHTTP = &http.Client{
	// 앞단이 다른 주소로 넘기면 토큰이 거기로 갈 수 있다: 따라가지 않는다.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport: &http.Transport{Proxy: proxyFor, TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second,
		DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext, ForceAttemptHTTP2: true},
}

// CleanURL is a server's address as a person typed it: with https:// when it has no scheme. An http:// address of another
// computer is taken as it is (cloudapi.Origin.Exposed): the command that connects to it tells the person and asks. An
// IPv6 address is given in the form of cloudapi.Origin, which the server has in what it says about itself.
func CleanURL(address string) (string, error) {
	address = strings.TrimSpace(address)
	if address != "" && !strings.Contains(address, "://") {
		address = "https://" + address
	}
	u, err := url.Parse(strings.TrimRight(address, "/"))
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", ErrAddress
	}
	switch u.Scheme {
	case "https", "http":
		if strings.HasPrefix(u.Host, "[") { // 이름은 적은 꼴 그대로 둔다
			u.Host = cloudapi.NewOrigin(u.Scheme, u.Host).Host
		}
		return u.String(), nil
	}
	return "", ErrAddress
}

// do sends one request and reads a 2xx answer into out.
func (c Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	h := c.HTTP
	if h == nil {
		h = defaultHTTP
	}
	res, err := h.Do(req)
	if err != nil {
		return i18n.Errorf("cloud.err.unreachable_why", ErrUnreachable, plain(err))
	}
	defer res.Body.Close()
	if access := res.Header.Get(cloudapi.HeaderAccess); c.Answered != nil && (access == cloudapi.AccessRead || access == cloudapi.AccessWrite) {
		c.Answered(access)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	if err != nil {
		return i18n.Errorf("cloud.err.unreachable_why", ErrUnreachable, plain(err))
	}
	if res.StatusCode/100 == 2 {
		if out != nil && json.Unmarshal(b, out) != nil {
			return ErrNotServer
		}
		return nil
	}
	if res.StatusCode == http.StatusMisdirectedRequest { // 상태로 가른다: 앞의 서버도 code는 bad-request다
		return i18n.Errorf("cloud.err.misdirected_how", ErrMisdirected, c.URL)
	}
	var e cloudapi.Error
	if json.Unmarshal(b, &e) != nil || e.Code == "" { // 서버 앞의 다른 것(앞단, 엉뚱한 주소)이 답했다
		if res.StatusCode >= 500 {
			return i18n.Errorf("cloud.err.unreachable_why", ErrUnreachable, frontStatus(res.Status))
		}
		return frontAnswer{res.StatusCode, ErrNotServer}
	}
	switch e.Code {
	case cloudapi.CodeUnauthorized:
		if c.Refused != nil {
			c.Refused()
		}
		return ErrUnauthorized
	case cloudapi.CodeReadOnly:
		return mcpserver.ErrReadOnly
	case cloudapi.CodeBadCode:
		return ErrBadCode
	case cloudapi.CodeTooMany:
		if e.Message == "" { // 분당 한도다. 까닭을 적은 거절은 그 글을 보인다: 연결 코드의 한도는 1분 뒤에도 그대로다
			return ErrTooMany
		}
	case cloudapi.CodeInternal:
		return ErrServer
	case cloudapi.CodeNotReady:
		if res.StatusCode == http.StatusRequestTimeout { // code는 503과 같다. 503은 서버의 일이고 이것은 이 요청의 일이다
			return cutShort{&e}
		}
	}
	if res.StatusCode == http.StatusRequestTimeout || res.StatusCode == http.StatusRequestEntityTooLarge && e.Code != cloudapi.CodeTooLarge {
		return frontAnswer{res.StatusCode, &e} // 서버는 두 상태를 이 code로 답하지 않는다
	}
	return &e
}

// cutShort is the server's answer that is ErrCutShort.
type cutShort struct{ answer *cloudapi.Error }

func (c cutShort) Error() string   { return ErrCutShort.Error() }
func (c cutShort) Unwrap() []error { return []error{ErrCutShort, c.answer} }

// frontAnswer is the error of an answer that something in front of the server gave, with its status.
type frontAnswer struct {
	status int
	error
}

func (f frontAnswer) Unwrap() error { return f.error }

// ofRequest is the error of a write for err: a 408 and a 413 of something in front of the server are about the time and the size of
// that one request. They say nothing of whether the server takes writes, nor whether it got this one.
func ofRequest(err error) error {
	front, _ := errors.AsType[frontAnswer](err)
	switch front.status {
	case http.StatusRequestTimeout:
		return ErrCutShort
	case http.StatusRequestEntityTooLarge:
		return ErrFrontLimit
	}
	return err
}

// frontStatus is the status of a failure that something in front of the server answered with.
type frontStatus string

func (s frontStatus) Error() string { return string(s) }

// Connect trades a connect code for this device's token. was is the device it was before (Dir.Before).
func (c Client) Connect(ctx context.Context, code, name, was string) (cloudapi.ConnectOut, error) {
	var out cloudapi.ConnectOut
	err := c.do(ctx, http.MethodPost, cloudapi.PathConnect, cloudapi.ConnectIn{Code: code, Name: name, Was: was}, &out)
	if err == nil && (out.Token == "" || out.Device == "") {
		err = ErrNotServer
	}
	return out, err
}

// Changes asks for the page after at.
func (c Client) Changes(ctx context.Context, at memory.Position) (memory.Changes, error) {
	q := url.Values{cloudapi.QueryEpoch: {at.Epoch}, cloudapi.QueryAfter: {strconv.FormatInt(at.Seq, 10)}}
	var out memory.Changes
	err := c.do(ctx, http.MethodGet, cloudapi.PathChanges+"?"+q.Encode(), nil, &out)
	return out, err
}

// room is how much storage the account has left. A server of before 0.29 has no such path: ErrNotServer.
func (c Client) room(ctx context.Context) (out cloudapi.RoomOut, err error) {
	ctx, cancel := context.WithTimeout(ctx, pushWait)
	defer cancel()
	return out, c.do(ctx, http.MethodGet, cloudapi.PathRoom, nil, &out)
}

// Device is a device of the account.
type Device struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Kind ("device" or "app") and Access (cloudapi.AccessRead or AccessWrite) are empty from a server of before 0.28.
	Kind      string `json:"kind,omitempty"`
	Access    string `json:"access,omitempty"`
	CreatedAt int64  `json:"createdAt"`
	UsedAt    int64  `json:"usedAt"`
	RevokedAt int64  `json:"revokedAt,omitempty"`
}

// Devices are the devices of the account.
func (c Client) Devices(ctx context.Context) (out []Device, err error) {
	return out, c.do(ctx, http.MethodGet, cloudapi.PathDevices, nil, &out)
}

// Revoke ends a device of the account.
func (c Client) Revoke(ctx context.Context, device string) error {
	return c.do(ctx, http.MethodDelete, cloudapi.PathDevices+"/"+url.PathEscape(device), nil, nil)
}

// NewCode makes a connect code for the account's next device, which may write.
func (c Client) NewCode(ctx context.Context) (cloudapi.CodeOut, error) {
	return c.NewAccessCode(ctx, "")
}

// NewAccessCode is NewCode of a device that gets access (cloudapi.AccessRead or AccessWrite; "" is AccessWrite). A code
// asked to be read only that the server does not answer as one is ErrOldServer and is not given.
func (c Client) NewAccessCode(ctx context.Context, access string) (cloudapi.CodeOut, error) {
	var in any // 본문이 없으면 0.28 전과 같은 요청이다
	if access != "" {
		in = cloudapi.CodeIn{Access: access}
	}
	var out cloudapi.CodeOut
	err := c.do(ctx, http.MethodPost, cloudapi.PathCodes, in, &out)
	if err == nil && access == cloudapi.AccessRead && out.Access != cloudapi.AccessRead {
		return cloudapi.CodeOut{}, ErrOldServer
	}
	return out, err
}

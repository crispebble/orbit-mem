package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// Before is the connection this device had at a server before it disconnected. Connected there again, it goes on with the same
// device id where the server lets it: the memories of its folders go by that id. Token is there only until the server was told of
// the end (EndBefore).
type Before struct {
	URL    string `json:"url"`
	Device string `json:"device"`
	Name   string `json:"name"`
	Token  string `json:"token,omitempty"`
}

func (d Dir) beforePath() string { return filepath.Join(string(d), "before.json") }

// allBefore is what is written down, one of each server: none when it cannot be read, and the next connection is then a new device.
func (d Dir) allBefore() (all []Before) {
	if b, err := os.ReadFile(d.beforePath()); err != nil || json.Unmarshal(b, &all) != nil {
		return nil
	}
	return all
}

// Before is the last connection to the server at url, empty when there was none.
func (d Dir) Before(url string) Before {
	for _, b := range d.allBefore() {
		if SameServer(b.URL, url) {
			return b
		}
	}
	return Before{}
}

// KeepBefore writes b down, in place of what there is of its server.
func (d Dir) KeepBefore(b Before) error {
	return d.writeJSON(d.beforePath(), append(d.othersBefore(b.URL), b))
}

// forgetBefore forgets the one of the server at url, with which this device is connected now.
func (d Dir) forgetBefore(url string) {
	if others := d.othersBefore(url); len(others) > 0 {
		_ = d.writeJSON(d.beforePath(), others)
	} else {
		_ = os.Remove(d.beforePath())
	}
}

func (d Dir) othersBefore(url string) []Before {
	return slices.DeleteFunc(d.allBefore(), func(b Before) bool { return SameServer(b.URL, url) })
}

// EndBefore is Before for a new connection to the server at url, which is told first of the end it was not told of: a connection
// that has not ended is not gone on with. Without that this device would be a new one, and the token of the old one lost.
func (d Dir) EndBefore(ctx context.Context, url string) (Before, error) {
	b := d.Before(url)
	if b.Token == "" {
		return b, nil
	}
	if err := (Client{URL: b.URL, Token: b.Token}).Revoke(ctx, b.Device); err != nil && !errors.Is(err, ErrUnauthorized) { // 그사이 끊겼으면 된 것이다
		return Before{}, i18n.Errorf("cloud.err.before_open", b.Device, err)
	}
	b.Token = ""
	return b, d.KeepBefore(b)
}

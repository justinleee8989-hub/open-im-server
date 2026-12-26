package msg

import (
	"context"
	"errors"
	"testing"

	"github.com/openimsdk/open-im-server/v3/pkg/common/servererrs"
	"github.com/openimsdk/tools/errs"
)

func TestPeerRelationRefusesBlockedThenNonFriends(t *testing.T) {
	ctx := context.Background()
	relation := func(blocked, friends bool) (func(context.Context, string, string) (bool, error), func(context.Context, string, string) (bool, error)) {
		return func(context.Context, string, string) (bool, error) { return blocked, nil },
			func(context.Context, string, string) (bool, error) { return friends, nil }
	}
	code := func(err error) int {
		var coded errs.CodeError
		if errors.As(err, &coded) {
			return coded.Code()
		}
		return 0
	}
	cases := []struct {
		name                    string
		blocked, friend, verify bool
		want                    int
	}{
		{"blocked by the peer", true, true, true, servererrs.BlockedByPeer},
		{"blocked wins over not being a friend", true, false, true, servererrs.BlockedByPeer},
		{"not the peer's friend", false, false, true, servererrs.NotPeersFriend},
		{"friends", false, true, true, 0},
		{"strangers without friendVerify", false, false, false, 0},
	}
	for _, c := range cases {
		black, friend := relation(c.blocked, c.friend)
		if got := code(peerRelation(ctx, "a", "b", c.verify, black, friend)); got != c.want {
			t.Errorf("%s: code %d, want %d", c.name, got, c.want)
		}
	}
	failing := func(context.Context, string, string) (bool, error) { return false, errors.New("cache down") }
	if err := peerRelation(ctx, "a", "b", true, failing, failing); err == nil {
		t.Fatal("a failed lookup let the message through")
	}
}

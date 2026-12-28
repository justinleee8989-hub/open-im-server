// Copyright © 2023 OpenIM. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package msg

import (
	"context"
	"errors"
	"testing"

	"github.com/openimsdk/open-im-server/v3/pkg/common/servererrs"
	"github.com/openimsdk/tools/errs"
)

// fakeRelations answers the friend cache's two lookups from fixed values.
type fakeRelations struct {
	blocked, friends bool
	err              error
}

func (f fakeRelations) IsBlack(context.Context, string, string) (bool, error) {
	return f.blocked, f.err
}

func (f fakeRelations) IsFriend(context.Context, string, string) (bool, error) {
	return f.friends, f.err
}

func TestCheckPeerRelationRefusesBlockedThenNonFriends(t *testing.T) {
	cases := []struct {
		name                    string
		blocked, friend, verify bool
		want                    errs.CodeError
	}{
		{"blocked by the peer", true, true, true, servererrs.ErrBlockedByPeer},
		{"blocked wins over not being a friend", true, false, true, servererrs.ErrBlockedByPeer},
		{"not the peer's friend", false, false, true, servererrs.ErrNotPeersFriend},
		{"friends", false, true, true, nil},
		{"strangers without friendVerify", false, false, false, nil},
	}
	for _, c := range cases {
		m := &msgServer{relations: fakeRelations{blocked: c.blocked, friends: c.friend}, config: &Config{}}
		m.config.RpcConfig.FriendVerify = c.verify
		err := m.checkPeerRelation(context.Background(), "a", "b")
		if c.want == nil && err != nil || c.want != nil && !c.want.Is(err) {
			t.Errorf("%s: err %v, want %v", c.name, err, c.want)
		}
	}
	m := &msgServer{relations: fakeRelations{err: errors.New("cache down")}, config: &Config{}}
	m.config.RpcConfig.FriendVerify = true
	if err := m.checkPeerRelation(context.Background(), "a", "b"); err == nil {
		t.Fatal("a failed lookup let the message through")
	}
}

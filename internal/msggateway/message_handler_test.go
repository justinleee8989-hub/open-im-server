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

package msggateway

import (
	"context"
	"testing"

	"github.com/go-playground/validator/v10"
	"github.com/openimsdk/protocol/constant"
	"github.com/openimsdk/protocol/sdkws"
	"github.com/openimsdk/tools/errs"
	"google.golang.org/protobuf/proto"
)

// A notification from a client connection is refused before it reaches the message RPC (which is
// nil here: reaching it would panic).
func TestSendMessageRefusesClientNotifications(t *testing.T) {
	handler := &GrpcHandler{validate: validator.New()}
	for _, contentType := range []int32{constant.NotificationBegin, constant.GroupDismissedNotification, constant.NotificationEnd} {
		data, err := proto.Marshal(&sdkws.MsgData{
			SendID: "u1", GroupID: "g1", ClientMsgID: "c1", SenderPlatformID: constant.IOSPlatformID,
			SessionType: constant.ReadGroupChatType, MsgFrom: constant.UserMsgType,
			ContentType: contentType, Content: []byte("{}"),
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = handler.SendMessage(context.Background(), &Req{Data: data})
		if !errs.ErrNoPermission.Is(err) {
			t.Fatalf("SendMessage(%d) = %v, want ErrNoPermission", contentType, err)
		}
	}
}

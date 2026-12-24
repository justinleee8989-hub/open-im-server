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

func TestIsNotificationContentType(t *testing.T) {
	cases := map[int32]bool{
		constant.Text:                          false,
		constant.Custom:                        false,
		constant.NotificationBegin - 1:         false,
		constant.NotificationBegin:             true,
		constant.GroupDismissedNotification:    true,
		constant.MemberKickedNotification:      true,
		constant.FriendApplicationNotification: true,
		constant.NotificationEnd:               true,
		constant.NotificationEnd + 1:           false,
	}
	for contentType, want := range cases {
		if got := isNotificationContentType(contentType); got != want {
			t.Errorf("isNotificationContentType(%d) = %v, want %v", contentType, got, want)
		}
	}
}

// A notification from a client connection is refused before it reaches the message RPC (which is
// nil here: reaching it would panic).
func TestSendMessageRefusesClientNotifications(t *testing.T) {
	handler := &GrpcHandler{validate: validator.New()}
	data, err := proto.Marshal(&sdkws.MsgData{
		SendID: "u1", GroupID: "g1", ClientMsgID: "c1", SenderPlatformID: constant.IOSPlatformID,
		SessionType: constant.ReadGroupChatType, MsgFrom: constant.UserMsgType,
		ContentType: constant.GroupDismissedNotification, Content: []byte("{}"),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = handler.SendMessage(context.Background(), &Req{Data: data})
	if !errs.ErrNoPermission.Is(err) {
		t.Fatalf("SendMessage = %v, want ErrNoPermission", err)
	}
}

// Package voiptoken keeps an iPhone's PushKit (VoIP) token where the APNs channel reads it
// (cachekey.VoIPPlatformID).
//
// Not `/third/fcm_update_token` and the third RPC behind it: the protocol's FcmUpdateTokenReq.Check,
// run by the gateway and again by the RPC server's interceptor, takes only OpenIM's own platforms
// (1–12) and no empty token, and no RPC removes another platform's token (push's
// DelUserPushTokenReq takes 1–9). A new RPC would mean regenerating the protocol module, so the
// gateway writes through the third cache itself.
package voiptoken

import (
	"context"
	"errors"
	"regexp"

	"github.com/gin-gonic/gin"
	"github.com/openimsdk/open-im-server/v3/pkg/authverify"
	"github.com/openimsdk/open-im-server/v3/pkg/common/storage/cache/cachekey"
	"github.com/openimsdk/tools/a2r"
	"github.com/openimsdk/tools/apiresp"
	"github.com/openimsdk/tools/checker"
)

// A PushKit token, hex as the app gives it (32 bytes today; Apple may lengthen it).
var tokenPattern = regexp.MustCompile(`^[0-9a-f]{64,200}$`)

// Store is the part of the third cache (cache.ThirdCache) the route uses.
type Store interface {
	SetFcmToken(ctx context.Context, account string, platformID int, fcmToken string, expireTime int64) error
	DelFcmToken(ctx context.Context, account string, platformID int) error
}

type Api struct {
	store Store
}

func New(store Store) *Api {
	return &Api{store: store}
}

// SetReq keeps Token for UserID, or, empty, removes it: an iPhone that signs out, or cannot use
// the call banner (before iOS 17.4), gets its calls as notifications again.
type SetReq struct {
	UserID string `json:"userID"`
	Token  string `json:"token"`
	// Seconds the token is kept, chosen by the caller as with fcm_update_token's expireTime: it
	// knows how often the device gives the token again.
	ExpireTime int64 `json:"expireTime"`
}

func (r *SetReq) Check() error {
	if r.UserID == "" {
		return errors.New("userID is empty")
	}
	if r.Token == "" {
		return nil
	}
	if !tokenPattern.MatchString(r.Token) {
		return errors.New("invalid voip token")
	}
	if r.ExpireTime <= 0 {
		return errors.New("expireTime must be positive")
	}
	return nil
}

// Set is admin only: the chat service calls it for its signed-in user (chat
// internal/api/chat/rtc_voip.go), which the IM server cannot tell from an IM token.
func (o *Api) Set(c *gin.Context) {
	if err := authverify.CheckAdmin(c); err != nil {
		apiresp.GinError(c, err)
		return
	}
	// Not a2r.ParseRequest: it validates a **SetReq, which never reaches SetReq.Check.
	req, err := a2r.ParseRequestNotCheck[SetReq](c)
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	if err := checker.Validate(req); err != nil {
		apiresp.GinError(c, err)
		return
	}
	if req.Token == "" {
		err = o.store.DelFcmToken(c, req.UserID, cachekey.VoIPPlatformID)
	} else {
		err = o.store.SetFcmToken(c, req.UserID, cachekey.VoIPPlatformID, req.Token, req.ExpireTime)
	}
	if err != nil {
		apiresp.GinError(c, err)
		return
	}
	apiresp.GinSuccess(c, nil)
}

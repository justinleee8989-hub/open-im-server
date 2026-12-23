// Package apns pushes offline notifications to iOS devices directly through Apple's push service
// (APNs), with no third-party push provider in between.
//
// XIM's messages are end-to-end encrypted: the server never has their text. A notification says
// only that something arrived, in the device's own language (Localizable.strings keys in the app),
// never who sent it or what it says. Whether it is a message or a call, and which conversation to
// open, comes from the sender's offlinePushInfo.ex (see Ex).
package apns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"

	"github.com/openimsdk/open-im-server/v3/internal/push/offlinepush/options"
	"github.com/openimsdk/open-im-server/v3/pkg/common/config"
	"github.com/openimsdk/open-im-server/v3/pkg/common/storage/cache"
	"github.com/openimsdk/protocol/constant"
	"github.com/openimsdk/tools/errs"
	"github.com/openimsdk/tools/log"
	"github.com/redis/go-redis/v9"
	"github.com/sideshow/apns2"
	"github.com/sideshow/apns2/payload"
	"github.com/sideshow/apns2/token"
	"golang.org/x/sync/errgroup"
)

// Keys of the app's Localizable.strings: the device shows them in its own language.
const (
	TitleKey   = "XIM_PUSH_TITLE"
	MessageKey = "XIM_PUSH_NEW_MESSAGE"
	CallKey    = "XIM_PUSH_INCOMING_CALL"
)

// KindCall marks a call's notification in Ex.
const KindCall = "call"

// Ex is what a sender puts in offlinePushInfo.ex. It reaches the app as is, under "ex".
type Ex struct {
	ConversationID string `json:"conversationID,omitempty"`
	Kind           string `json:"kind,omitempty"`
}

// sender is one APNs environment's client (apns2.Client), replaceable in tests.
type sender interface {
	PushWithContext(ctx apns2.Context, n *apns2.Notification) (*apns2.Response, error)
}

// concurrency bounds the requests in flight for one push (a group message goes to many users).
const concurrency = 16

type APNs struct {
	cache cache.ThirdCache
	topic string
	sound string
	// The environment tried first (iosPush.production) and the other one. A development build's
	// token is refused by the production service (BadDeviceToken) and the other way round: such a
	// token is sent to the other environment, and remembered there.
	first, second sender
	// token -> the sender it was accepted by, when that is not `first`.
	elsewhere sync.Map
}

// NewClient reads the .p8 key (keyFile, relative to the configuration directory).
func NewClient(pushConf *config.Push, cache cache.ThirdCache, configPath string) (*APNs, error) {
	conf := pushConf.APNs
	if conf.KeyFile == "" || conf.KeyID == "" || conf.TeamID == "" || conf.Topic == "" {
		return nil, errs.New("apns: keyFile, keyID, teamID and topic are all required").Wrap()
	}
	key, err := token.AuthKeyFromFile(filepath.Join(configPath, conf.KeyFile))
	if err != nil {
		return nil, errs.WrapMsg(err, "apns: cannot read the .p8 key", "keyFile", conf.KeyFile)
	}
	auth := &token.Token{AuthKey: key, KeyID: conf.KeyID, TeamID: conf.TeamID}
	production := apns2.NewTokenClient(auth).Production()
	development := apns2.NewTokenClient(auth).Development()
	first, second := sender(development), sender(production)
	if pushConf.IOSPush.Production {
		first, second = production, development
	}
	return newAPNs(cache, conf.Topic, pushConf.IOSPush.PushSound, first, second), nil
}

func newAPNs(cache cache.ThirdCache, topic, sound string, first, second sender) *APNs {
	if sound == "" {
		sound = "default"
	}
	return &APNs{cache: cache, topic: topic, sound: sound, first: first, second: second}
}

func (a *APNs) Push(ctx context.Context, userIDs []string, _, _ string, opts *options.Opts) error {
	var ex Ex
	if opts.Ex != "" {
		// Not ours (an older client or another sender): still a notification, without the extras.
		if err := json.Unmarshal([]byte(opts.Ex), &ex); err != nil {
			ex = Ex{}
		}
	}
	var group errgroup.Group
	group.SetLimit(concurrency)
	var mu sync.Mutex
	var failed []error
	for _, userID := range userIDs {
		group.Go(func() error {
			if err := a.pushUser(ctx, userID, ex, opts); err != nil {
				mu.Lock()
				failed = append(failed, err)
				mu.Unlock()
			}
			return nil
		})
	}
	_ = group.Wait()
	if len(failed) > 0 {
		return errs.WrapMsg(errors.Join(failed...), fmt.Sprintf("apns: %d of %d users not notified", len(failed), len(userIDs)))
	}
	return nil
}

func (a *APNs) pushUser(ctx context.Context, userID string, ex Ex, opts *options.Opts) error {
	deviceToken, err := a.cache.GetFcmToken(ctx, userID, constant.IOSPlatformID)
	if errors.Is(err, redis.Nil) || (err == nil && deviceToken == "") {
		return nil // no iPhone registered for notifications
	}
	if err != nil {
		return err
	}
	body := payload.NewPayload().AlertTitleLocKey(TitleKey).AlertLocKey(MessageKey).Sound(a.soundFor(opts))
	if ex.Kind == KindCall {
		body = body.AlertLocKey(CallKey)
	}
	if opts.Ex != "" {
		body = body.Custom("ex", opts.Ex)
	}
	if opts.IOSBadgeCount {
		count, err := a.cache.IncrUserBadgeUnreadCountSum(ctx, userID)
		if err != nil {
			return err
		}
		body = body.Badge(count)
	}
	notification := &apns2.Notification{
		DeviceToken: deviceToken,
		Topic:       a.topic,
		Payload:     body,
		PushType:    apns2.PushTypeAlert,
		Priority:    apns2.PriorityHigh,
	}
	if opts.Signal != nil && opts.Signal.ClientMsgID != "" {
		// The same message pushed twice (a retry) shows once.
		notification.CollapseID = collapseID(opts.Signal.ClientMsgID)
	}
	return a.send(ctx, userID, notification)
}

func (a *APNs) soundFor(opts *options.Opts) string {
	if opts.IOSPushSound != "" {
		return opts.IOSPushSound
	}
	return a.sound
}

func (a *APNs) send(ctx context.Context, userID string, n *apns2.Notification) error {
	first, second := a.first, a.second
	if other, ok := a.elsewhere.Load(n.DeviceToken); ok {
		first, second = other.(sender), a.first
	}
	resp, err := first.PushWithContext(ctx, n)
	if err == nil && resp.Reason == apns2.ReasonBadDeviceToken {
		resp, err = second.PushWithContext(ctx, n)
		if err == nil && resp.Sent() {
			a.remember(n.DeviceToken, second)
		}
	}
	if err != nil {
		return errs.WrapMsg(err, "apns: request failed", "userID", userID)
	}
	if resp.Sent() {
		return nil
	}
	switch resp.Reason {
	case apns2.ReasonUnregistered, apns2.ReasonBadDeviceToken, apns2.ReasonDeviceTokenNotForTopic:
		// The app is gone from the device, or the token is of no use here: stop sending to it.
		a.elsewhere.Delete(n.DeviceToken)
		if err := a.cache.DelFcmToken(ctx, userID, constant.IOSPlatformID); err != nil {
			log.ZWarn(ctx, "apns: stale token not removed", err, "userID", userID)
		}
		return nil
	}
	return errs.New(fmt.Sprintf("apns: %d %s", resp.StatusCode, resp.Reason), "userID", userID).Wrap()
}

func (a *APNs) remember(deviceToken string, s sender) {
	if s == a.first {
		a.elsewhere.Delete(deviceToken)
		return
	}
	a.elsewhere.Store(deviceToken, s)
}

// collapseID fits a client message ID into APNs' 64-byte collapse identifier.
func collapseID(clientMsgID string) string {
	if len(clientMsgID) > 64 {
		return clientMsgID[:64]
	}
	return clientMsgID
}

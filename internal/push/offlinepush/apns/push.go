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
	"time"

	"github.com/openimsdk/open-im-server/v3/internal/push/offlinepush/options"
	"github.com/openimsdk/open-im-server/v3/pkg/common/config"
	"github.com/openimsdk/open-im-server/v3/pkg/common/storage/cache"
	"github.com/openimsdk/open-im-server/v3/pkg/common/storage/cache/cachekey"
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

// How a call that rang ended, as a callEnded notification says it (Ex.Outcome), and the key it shows.
var outcomeKeys = map[string]string{
	"missed":   "XIM_PUSH_MISSED_CALL",
	"answered": "XIM_PUSH_CALL_ANSWERED",
	"declined": "XIM_PUSH_CALL_DECLINED",
}

const (
	// KindCall marks a call ringing: its own sound, through a Focus (time-sensitive), with the
	// app's 接听 / 拒接 actions (CallCategory, registered by the app).
	KindCall = "call"
	// KindCallEnded replaces the ringing notification of the same room once the call stopped ringing:
	// silent, so the ringing stops.
	KindCallEnded = "callEnded"
	CallCategory  = "XIM_CALL"
)

// deliverOnce is a VoIP push's expiration: a call is no use later, so APNs does not store it while
// the device is unreachable. Any time in the past means that; apns2 leaves out a zero time (APNs'
// default, which stores it).
var deliverOnce = time.Unix(1, 0)

// Ex is what a sender puts in offlinePushInfo.ex: the fields this channel reads. It reaches the
// app as is, under "ex", with any other field (a call's "caller", the user ID the system's call
// screen names) untouched. Senders: the chat service's callPushEx (chat
// internal/api/chat/rtc_notice.go) for calls, the app for messages.
type Ex struct {
	ConversationID string `json:"conversationID,omitempty"`
	Kind           string `json:"kind,omitempty"`
	// A call's room: a call's notifications replace one another (one collapse ID), and the app
	// answers or declines that call.
	Room    string `json:"room,omitempty"`
	Outcome string `json:"outcome,omitempty"`
}

// isCall tells a call's push (ringing or ended) from a message's.
func (e Ex) isCall() bool {
	return e.Room != "" && (e.Kind == KindCall || e.Kind == KindCallEnded)
}

// errStaleToken is a token APNs will not take: it was dropped, and nothing was sent.
var errStaleToken = errors.New("apns: stale token dropped")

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
	if ex.isCall() {
		sent, err := a.pushVoIP(ctx, userID, ex, opts)
		if sent {
			return nil
		}
		if err != nil {
			// Rung as a notification instead: a call must not go unannounced for a failed send.
			log.ZWarn(ctx, "apns: VoIP push failed, sending a notification", err, "userID", userID)
		}
	}
	deviceToken, err := a.token(ctx, userID, constant.IOSPlatformID)
	if deviceToken == "" {
		return err // no iPhone registered for notifications, or the cache failed
	}
	body := payload.NewPayload().AlertTitleLocKey(TitleKey).AlertLocKey(MessageKey)
	switch ex.Kind {
	case KindCall:
		body = body.AlertLocKey(CallKey).Sound(a.soundFor(opts)).Category(CallCategory).
			InterruptionLevel(payload.InterruptionLevelTimeSensitive)
	case KindCallEnded:
		key, ok := outcomeKeys[ex.Outcome]
		if !ok {
			key = outcomeKeys["missed"]
		}
		body = body.AlertLocKey(key).InterruptionLevel(payload.InterruptionLevelPassive)
	default:
		body = body.Sound(a.soundFor(opts))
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
	if ex.isCall() {
		// A call's notifications are one: the ending replaces the ringing.
		notification.CollapseID = callCollapseID(ex.Room)
	} else if opts.Signal != nil && opts.Signal.ClientMsgID != "" {
		// The same message pushed twice (a retry) shows once.
		notification.CollapseID = collapseID(opts.Signal.ClientMsgID)
	}
	err = a.send(ctx, userID, constant.IOSPlatformID, notification)
	if errors.Is(err, errStaleToken) {
		return nil
	}
	return err
}

// token is userID's token for platformID; empty with no error when there is none.
func (a *APNs) token(ctx context.Context, userID string, platformID int) (string, error) {
	token, err := a.cache.GetFcmToken(ctx, userID, platformID)
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return token, err
}

// pushVoIP sends a call's push to the user's VoIP token, if there is one: the app reports it to
// CallKit at once (iOS ends an app that does not). Not sent, the caller pushes a notification as
// before: no token, or one that turned out stale.
//
// A callEnded push goes there too: PushKit wants every VoIP push reported as a call, so the app
// reports one and ends it at once (or ends the call it is ringing).
func (a *APNs) pushVoIP(ctx context.Context, userID string, ex Ex, opts *options.Opts) (bool, error) {
	deviceToken, err := a.token(ctx, userID, cachekey.VoIPPlatformID)
	if deviceToken == "" {
		return false, err
	}
	notification := &apns2.Notification{
		DeviceToken: deviceToken,
		Topic:       a.topic + ".voip",
		Payload:     payload.NewPayload().Custom("ex", opts.Ex),
		PushType:    apns2.PushTypeVOIP,
		Priority:    apns2.PriorityHigh,
		Expiration:  deliverOnce,
		CollapseID:  callCollapseID(ex.Room),
	}
	err = a.send(ctx, userID, cachekey.VoIPPlatformID, notification)
	if errors.Is(err, errStaleToken) {
		return false, nil
	}
	return err == nil, err
}

func (a *APNs) soundFor(opts *options.Opts) string {
	if opts.IOSPushSound != "" {
		return opts.IOSPushSound
	}
	return a.sound
}

// send sends n to the token of userID's platformID; one APNs will not take is dropped
// (errStaleToken).
func (a *APNs) send(ctx context.Context, userID string, platformID int, n *apns2.Notification) error {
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
		if err := a.cache.DelFcmToken(ctx, userID, platformID); err != nil {
			log.ZWarn(ctx, "apns: stale token not removed", err, "userID", userID)
		}
		return errStaleToken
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

// callCollapseID makes a call's pushes one: its ending replaces its ringing.
func callCollapseID(room string) string { return collapseID("call:" + room) }

// collapseID fits an ID into APNs' 64-byte collapse identifier.
func collapseID(id string) string {
	if len(id) > 64 {
		return id[:64]
	}
	return id
}

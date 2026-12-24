package apns

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/openimsdk/open-im-server/v3/internal/push/offlinepush/options"
	"github.com/openimsdk/open-im-server/v3/pkg/common/storage/cache/cachekey"
	"github.com/openimsdk/protocol/constant"
	"github.com/redis/go-redis/v9"
	"github.com/sideshow/apns2"
)

type fakeCache struct {
	mu      sync.Mutex
	tokens  map[string]string // userID -> iOS token
	voip    map[string]string // userID -> VoIP token
	badges  map[string]int
	deleted []string
}

func (c *fakeCache) GetFcmToken(_ context.Context, account string, platformID int) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	tokens := c.tokens
	if platformID == cachekey.VoIPPlatformID {
		tokens = c.voip
	} else if platformID != constant.IOSPlatformID {
		return "", redis.Nil
	}
	t, ok := tokens[account]
	if !ok {
		return "", redis.Nil
	}
	return t, nil
}

func (c *fakeCache) DelFcmToken(_ context.Context, account string, platformID int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if platformID == cachekey.VoIPPlatformID {
		delete(c.voip, account)
		return nil
	}
	delete(c.tokens, account)
	c.deleted = append(c.deleted, account)
	return nil
}

func (c *fakeCache) IncrUserBadgeUnreadCountSum(_ context.Context, userID string) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.badges[userID]++
	return c.badges[userID], nil
}

func (c *fakeCache) SetFcmToken(context.Context, string, int, string, int64) error { return nil }
func (c *fakeCache) SetUserBadgeUnreadCountSum(context.Context, string, int) error { return nil }
func (c *fakeCache) GetUserBadgeUnreadCountSum(context.Context, string) (int, error) {
	return 0, nil
}
func (c *fakeCache) SetGetuiToken(context.Context, string, int64) error  { return nil }
func (c *fakeCache) GetGetuiToken(context.Context) (string, error)       { return "", nil }
func (c *fakeCache) SetGetuiTaskID(context.Context, string, int64) error { return nil }
func (c *fakeCache) GetGetuiTaskID(context.Context) (string, error)      { return "", nil }

// fakeSender accepts the tokens it knows and answers the rest with `reason`.
type fakeSender struct {
	mu     sync.Mutex
	known  map[string]bool
	reason string
	sent   []*apns2.Notification
	tried  int
}

func (s *fakeSender) PushWithContext(_ apns2.Context, n *apns2.Notification) (*apns2.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tried++
	if s.known[n.DeviceToken] {
		s.sent = append(s.sent, n)
		return &apns2.Response{StatusCode: http.StatusOK}, nil
	}
	return &apns2.Response{StatusCode: http.StatusBadRequest, Reason: s.reason}, nil
}

func newCache(tokens map[string]string) *fakeCache {
	return &fakeCache{tokens: tokens, badges: map[string]int{}}
}

func aps(t *testing.T, n *apns2.Notification) map[string]any {
	t.Helper()
	raw, err := json.Marshal(n.Payload)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestMessageSaysOnlyThatSomethingArrived(t *testing.T) {
	cache := newCache(map[string]string{"bob": "tok-bob"})
	prod := &fakeSender{known: map[string]bool{"tok-bob": true}, reason: apns2.ReasonBadDeviceToken}
	a := newAPNs(cache, "com.example.app", "", prod, &fakeSender{})
	ex := `{"conversationID":"si_alice_bob"}`
	err := a.Push(context.Background(), []string{"bob", "carol"}, "Alice: secret", "secret text",
		&options.Opts{Ex: ex, IOSBadgeCount: true, Signal: &options.Signal{ClientMsgID: "m1"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(prod.sent) != 1 {
		t.Fatalf("sent %d, want 1 (carol has no iPhone)", len(prod.sent))
	}
	n := prod.sent[0]
	if n.Topic != "com.example.app" || n.PushType != apns2.PushTypeAlert || n.CollapseID != "m1" {
		t.Fatalf("notification %+v", n)
	}
	body := aps(t, n)
	raw, _ := json.Marshal(body)
	for _, leaked := range []string{"Alice", "secret"} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("payload carries the sender's text %q: %s", leaked, raw)
		}
	}
	alert := body["aps"].(map[string]any)["alert"].(map[string]any)
	if alert["title-loc-key"] != TitleKey || alert["loc-key"] != MessageKey {
		t.Fatalf("alert %v", alert)
	}
	if body["aps"].(map[string]any)["badge"].(float64) != 1 || body["aps"].(map[string]any)["sound"] != "default" {
		t.Fatalf("aps %v", body["aps"])
	}
	if body["ex"] != ex {
		t.Fatalf("ex %v", body["ex"])
	}
}

func TestCallUsesTheCallText(t *testing.T) {
	cache := newCache(map[string]string{"bob": "tok-bob"})
	prod := &fakeSender{known: map[string]bool{"tok-bob": true}}
	a := newAPNs(cache, "t", "", prod, &fakeSender{})
	if err := a.Push(context.Background(), []string{"bob"}, "", "", &options.Opts{Ex: `{"kind":"call"}`}); err != nil {
		t.Fatal(err)
	}
	body := aps(t, prod.sent[0])
	alert := body["aps"].(map[string]any)["alert"].(map[string]any)
	if alert["loc-key"] != CallKey {
		t.Fatalf("alert %v", alert)
	}
	if _, ok := body["aps"].(map[string]any)["badge"]; ok {
		t.Fatal("a call without iOSBadgeCount set a badge")
	}
}

func TestCallRingsThroughAFocusWithItsActions(t *testing.T) {
	cache := newCache(map[string]string{"bob": "tok-bob"})
	prod := &fakeSender{known: map[string]bool{"tok-bob": true}}
	a := newAPNs(cache, "t", "", prod, &fakeSender{})
	opts := &options.Opts{Ex: `{"kind":"call","room":"r1"}`, IOSPushSound: "xim_ring.caf", Signal: &options.Signal{ClientMsgID: "m1"}}
	if err := a.Push(context.Background(), []string{"bob"}, "", "", opts); err != nil {
		t.Fatal(err)
	}
	n := prod.sent[0]
	if n.CollapseID != "call:r1" {
		t.Fatalf("collapse id %q", n.CollapseID)
	}
	body := aps(t, n)["aps"].(map[string]any)
	if body["sound"] != "xim_ring.caf" || body["category"] != CallCategory || body["interruption-level"] != "time-sensitive" {
		t.Fatalf("aps %v", body)
	}
}

func TestCallEndedReplacesTheRingingSilently(t *testing.T) {
	for outcome, key := range map[string]string{"missed": "XIM_PUSH_MISSED_CALL", "answered": "XIM_PUSH_CALL_ANSWERED",
		"declined": "XIM_PUSH_CALL_DECLINED", "": "XIM_PUSH_MISSED_CALL"} {
		cache := newCache(map[string]string{"bob": "tok-bob"})
		prod := &fakeSender{known: map[string]bool{"tok-bob": true}}
		a := newAPNs(cache, "t", "", prod, &fakeSender{})
		ex := `{"kind":"callEnded","room":"r1","outcome":"` + outcome + `"}`
		if err := a.Push(context.Background(), []string{"bob"}, "", "", &options.Opts{Ex: ex, IOSPushSound: "default"}); err != nil {
			t.Fatal(err)
		}
		n := prod.sent[0]
		body := aps(t, n)["aps"].(map[string]any)
		if n.CollapseID != "call:r1" || body["alert"].(map[string]any)["loc-key"] != key || body["interruption-level"] != "passive" {
			t.Fatalf("%q: %s %v", outcome, n.CollapseID, body)
		}
		for _, unwanted := range []string{"sound", "badge", "category"} {
			if _, ok := body[unwanted]; ok {
				t.Fatalf("%q: ending carries %s: %v", outcome, unwanted, body)
			}
		}
	}
}

func TestCallGoesToTheVoIPTokenWhenThereIsOne(t *testing.T) {
	cache := newCache(map[string]string{"bob": "tok-bob"})
	cache.voip = map[string]string{"bob": "voip-bob"}
	prod := &fakeSender{known: map[string]bool{"tok-bob": true, "voip-bob": true}}
	a := newAPNs(cache, "com.example.app", "", prod, &fakeSender{})
	for _, ex := range []string{`{"kind":"call","room":"r1","caller":"alice"}`, `{"kind":"callEnded","room":"r1","outcome":"missed"}`} {
		if err := a.Push(context.Background(), []string{"bob"}, "", "", &options.Opts{Ex: ex, IOSPushSound: "xim_ring.caf"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(prod.sent) != 2 {
		t.Fatalf("sent %d, want 2", len(prod.sent))
	}
	for _, n := range prod.sent {
		if n.DeviceToken != "voip-bob" || n.PushType != apns2.PushTypeVOIP || n.Topic != "com.example.app.voip" || n.CollapseID != "call:r1" || n.Expiration.IsZero() {
			t.Fatalf("notification %+v", n)
		}
		body := aps(t, n)
		if _, ok := body["aps"].(map[string]any)["alert"]; ok {
			t.Fatalf("a VoIP push with an alert: %v", body)
		}
	}
	// A message still goes to the notification token.
	if err := a.Push(context.Background(), []string{"bob"}, "", "", &options.Opts{Ex: `{"conversationID":"si_a_b"}`}); err != nil {
		t.Fatal(err)
	}
	if n := prod.sent[2]; n.DeviceToken != "tok-bob" || n.PushType != apns2.PushTypeAlert {
		t.Fatalf("message %+v", n)
	}
}

func TestStaleVoIPTokenIsDroppedAndTheCallNotifiedInstead(t *testing.T) {
	cache := newCache(map[string]string{"bob": "tok-bob"})
	cache.voip = map[string]string{"bob": "voip-old"}
	prod := &fakeSender{known: map[string]bool{"tok-bob": true}, reason: apns2.ReasonUnregistered}
	a := newAPNs(cache, "t", "", prod, &fakeSender{})
	if err := a.Push(context.Background(), []string{"bob"}, "", "", &options.Opts{Ex: `{"kind":"call","room":"r1"}`}); err != nil {
		t.Fatal(err)
	}
	if len(prod.sent) != 1 || prod.sent[0].DeviceToken != "tok-bob" || prod.sent[0].PushType != apns2.PushTypeAlert {
		t.Fatalf("sent %+v", prod.sent)
	}
	if _, ok := cache.voip["bob"]; ok || cache.tokens["bob"] != "tok-bob" {
		t.Fatalf("tokens %v %v", cache.voip, cache.tokens)
	}
}

func TestDevelopmentTokenGoesToTheOtherEnvironmentAndIsRemembered(t *testing.T) {
	cache := newCache(map[string]string{"bob": "tok-dev"})
	prod := &fakeSender{known: map[string]bool{}, reason: apns2.ReasonBadDeviceToken}
	dev := &fakeSender{known: map[string]bool{"tok-dev": true}}
	a := newAPNs(cache, "t", "", prod, dev)
	for range 2 {
		if err := a.Push(context.Background(), []string{"bob"}, "", "", &options.Opts{}); err != nil {
			t.Fatal(err)
		}
	}
	if len(dev.sent) != 2 || prod.tried != 1 {
		t.Fatalf("dev sent %d, prod tried %d; want 2 and 1", len(dev.sent), prod.tried)
	}
	if len(cache.deleted) != 0 {
		t.Fatalf("deleted %v", cache.deleted)
	}
}

func TestUninstalledAppLosesItsToken(t *testing.T) {
	cache := newCache(map[string]string{"bob": "tok-gone"})
	prod := &fakeSender{known: map[string]bool{}, reason: apns2.ReasonUnregistered}
	a := newAPNs(cache, "t", "", prod, &fakeSender{})
	if err := a.Push(context.Background(), []string{"bob"}, "", "", &options.Opts{}); err != nil {
		t.Fatal(err)
	}
	if len(cache.deleted) != 1 || cache.deleted[0] != "bob" {
		t.Fatalf("deleted %v", cache.deleted)
	}
}

func TestTokenNeitherEnvironmentKnowsIsDropped(t *testing.T) {
	cache := newCache(map[string]string{"bob": "tok-bad"})
	prod := &fakeSender{known: map[string]bool{}, reason: apns2.ReasonBadDeviceToken}
	dev := &fakeSender{known: map[string]bool{}, reason: apns2.ReasonBadDeviceToken}
	a := newAPNs(cache, "t", "", prod, dev)
	if err := a.Push(context.Background(), []string{"bob"}, "", "", &options.Opts{}); err != nil {
		t.Fatal(err)
	}
	if prod.tried != 1 || dev.tried != 1 || len(cache.deleted) != 1 {
		t.Fatalf("prod %d dev %d deleted %v", prod.tried, dev.tried, cache.deleted)
	}
}

func TestOtherFailuresAreReported(t *testing.T) {
	cache := newCache(map[string]string{"bob": "tok"})
	prod := &fakeSender{known: map[string]bool{}, reason: apns2.ReasonTooManyRequests}
	a := newAPNs(cache, "t", "", prod, &fakeSender{})
	if err := a.Push(context.Background(), []string{"bob"}, "", "", &options.Opts{}); err == nil {
		t.Fatal("want an error")
	}
	if len(cache.deleted) != 0 {
		t.Fatalf("deleted %v", cache.deleted)
	}
}

func TestFailedVoIPPushStillNotifiesTheCall(t *testing.T) {
	cache := newCache(map[string]string{"bob": "tok-bob"})
	cache.voip = map[string]string{"bob": "voip-bob"}
	prod := &fakeSender{known: map[string]bool{"tok-bob": true}, reason: apns2.ReasonTooManyRequests}
	a := newAPNs(cache, "t", "", prod, &fakeSender{})
	if err := a.Push(context.Background(), []string{"bob"}, "", "", &options.Opts{Ex: `{"kind":"call","room":"r1"}`}); err != nil {
		t.Fatal(err)
	}
	if len(prod.sent) != 1 || prod.sent[0].DeviceToken != "tok-bob" || prod.sent[0].PushType != apns2.PushTypeAlert {
		t.Fatalf("sent %+v", prod.sent)
	}
	// Not a stale token: kept.
	if cache.voip["bob"] != "voip-bob" {
		t.Fatalf("voip %v", cache.voip)
	}
}

package voiptoken

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/openimsdk/open-im-server/v3/pkg/authverify"
	"github.com/openimsdk/open-im-server/v3/pkg/common/storage/cache/cachekey"
	"github.com/openimsdk/protocol/constant"
)

type setCall struct {
	account    string
	platformID int
	token      string
	expireTime int64
}

type fakeStore struct {
	set     []setCall
	removed []setCall
}

func (f *fakeStore) SetFcmToken(_ context.Context, account string, platformID int, token string, expireTime int64) error {
	f.set = append(f.set, setCall{account, platformID, token, expireTime})
	return nil
}

func (f *fakeStore) DelFcmToken(_ context.Context, account string, platformID int) error {
	f.removed = append(f.removed, setCall{account: account, platformID: platformID})
	return nil
}

// post calls Set as opUserID, "admin" being the IM admin; it returns the response's errCode.
func post(t *testing.T, store *fakeStore, opUserID, body string) int {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/third/voip_token", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(constant.OpUserID, opUserID)
	c.Set(authverify.CtxAdminUserIDsKey, []string{"admin"})
	New(store).Set(c)
	var resp struct {
		ErrCode int `json:"errCode"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("response %q: %v", w.Body.String(), err)
	}
	return resp.ErrCode
}

func TestVoIPTokenIsKeptOnItsOwnPlatformAndRemovedWhenEmpty(t *testing.T) {
	store := &fakeStore{}
	token := strings.Repeat("ab", 32)
	if code := post(t, store, "admin", `{"userID":"alice","token":"`+token+`","expireTime":60}`); code != 0 {
		t.Fatalf("set: errCode %d", code)
	}
	if want := (setCall{"alice", cachekey.VoIPPlatformID, token, 60}); len(store.set) != 1 || store.set[0] != want {
		t.Fatalf("set %+v", store.set)
	}
	if code := post(t, store, "admin", `{"userID":"alice","token":""}`); code != 0 {
		t.Fatalf("remove: errCode %d", code)
	}
	if want := (setCall{account: "alice", platformID: cachekey.VoIPPlatformID}); len(store.removed) != 1 || store.removed[0] != want {
		t.Fatalf("removed %+v", store.removed)
	}
}

func TestVoIPTokenIsAdminOnlyAndRejectsWhatIsNotOne(t *testing.T) {
	token := strings.Repeat("ab", 32)
	for name, c := range map[string]struct{ op, body string }{
		"not admin":   {"alice", `{"userID":"alice","token":"` + token + `","expireTime":60}`},
		"not json":    {"admin", `{"userID":`},
		"no user":     {"admin", `{"token":"` + token + `","expireTime":60}`},
		"short":       {"admin", `{"userID":"alice","token":"abcd","expireTime":60}`},
		"upper case":  {"admin", `{"userID":"alice","token":"` + strings.ToUpper(token) + `","expireTime":60}`},
		"no lifetime": {"admin", `{"userID":"alice","token":"` + token + `"}`},
	} {
		store := &fakeStore{}
		if code := post(t, store, c.op, c.body); code == 0 {
			t.Fatalf("%s: accepted", name)
		}
		if len(store.set) != 0 || len(store.removed) != 0 {
			t.Fatalf("%s: stored %+v %+v", name, store.set, store.removed)
		}
	}
}

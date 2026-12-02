package controller

import (
	"context"
	"errors"
	"testing"

	"github.com/openimsdk/open-im-server/v3/pkg/common/storage/cache"
	"github.com/openimsdk/open-im-server/v3/pkg/common/storage/database"
	relationtb "github.com/openimsdk/open-im-server/v3/pkg/common/storage/model"
	"github.com/openimsdk/tools/errs"
	"go.mongodb.org/mongo-driver/mongo"
)

// fakeConversations keeps one group's rows by owner. raceOnCreate, while above zero, has another
// writer insert those users first, so the Create fails on the unique index as Mongo's does.
type fakeConversations struct {
	database.Conversation
	rows         map[string]bool
	raceOnCreate int
	raceUsers    []string
	createErr    error
	creates      [][]string
}

func (f *fakeConversations) FindUserID(_ context.Context, userIDs []string, _ []string) ([]string, error) {
	var found []string
	for _, id := range userIDs {
		if f.rows[id] {
			found = append(found, id)
		}
	}
	return found, nil
}

func (f *fakeConversations) Create(_ context.Context, conversations []*relationtb.Conversation) error {
	var ids []string
	for _, c := range conversations {
		ids = append(ids, c.OwnerUserID)
	}
	f.creates = append(f.creates, ids)
	if f.createErr != nil {
		return f.createErr
	}
	if f.raceOnCreate > 0 {
		f.raceOnCreate--
		for _, id := range f.raceUsers {
			f.rows[id] = true
		}
		return errs.WrapMsg(mongo.BulkWriteException{WriteErrors: []mongo.BulkWriteError{{WriteError: mongo.WriteError{Code: 11000, Message: "E11000 duplicate key error"}}}}, "insert")
	}
	for _, id := range ids {
		f.rows[id] = true
	}
	return nil
}

func (f *fakeConversations) UpdateByMap(context.Context, []string, string, map[string]any) (int64, error) {
	return 0, nil
}

type fakeConversationCache struct{ cache.ConversationCache }

func (c fakeConversationCache) CloneConversationCache() cache.ConversationCache { return c }
func (c fakeConversationCache) DelConversations(string, ...string) cache.ConversationCache {
	return c
}
func (c fakeConversationCache) DelConversationNotReceiveMessageUserIDs(...string) cache.ConversationCache {
	return c
}
func (c fakeConversationCache) DelConversationIDs(...string) cache.ConversationCache { return c }
func (c fakeConversationCache) DelUserConversationIDsHash(...string) cache.ConversationCache {
	return c
}
func (c fakeConversationCache) DelConversationVersionUserIDs(...string) cache.ConversationCache {
	return c
}
func (c fakeConversationCache) ChainExecDel(context.Context) error { return nil }

type directTx struct{}

func (directTx) Transaction(ctx context.Context, fn func(context.Context) error) error {
	return fn(ctx)
}

func newGroupConversationDB(f *fakeConversations) *conversationDatabase {
	return &conversationDatabase{conversationDB: f, cache: fakeConversationCache{}, tx: directTx{}}
}

func groupConversation() *relationtb.Conversation {
	return &relationtb.Conversation{ConversationID: "sg_g1", GroupID: "g1"}
}

// The whole group's first message and an invite create the conversation at once: the invited
// people's rows land first, and the group's first members must still get theirs.
func TestCreateGroupChatConversationRetriesAfterConcurrentInsert(t *testing.T) {
	f := &fakeConversations{rows: map[string]bool{}, raceOnCreate: 1, raceUsers: []string{"invited1", "invited2"}}
	members := []string{"owner", "first1", "first2", "invited1", "invited2"}
	if err := newGroupConversationDB(f).CreateGroupChatConversation(context.Background(), "g1", members, groupConversation(), nil); err != nil {
		t.Fatalf("CreateGroupChatConversation: %v", err)
	}
	for _, id := range members {
		if !f.rows[id] {
			t.Errorf("%s has no conversation", id)
		}
	}
	if len(f.creates) != 2 {
		t.Fatalf("creates = %v, want a failed insert and one retry", f.creates)
	}
	if got := f.creates[1]; len(got) != 3 || got[0] != "owner" || got[1] != "first1" || got[2] != "first2" {
		t.Errorf("retry created %v, want only the people still missing", got)
	}
}

func TestCreateGroupChatConversationStopsRetrying(t *testing.T) {
	f := &fakeConversations{rows: map[string]bool{}, raceOnCreate: 10}
	err := newGroupConversationDB(f).CreateGroupChatConversation(context.Background(), "g1", []string{"a"}, groupConversation(), nil)
	if !isDuplicateKey(err) {
		t.Fatalf("err = %v, want the duplicate key error", err)
	}
	if len(f.creates) != groupConversationAttempts {
		t.Errorf("tried %d times, want %d", len(f.creates), groupConversationAttempts)
	}
}

func TestCreateGroupChatConversationOtherErrorsAreNotRetried(t *testing.T) {
	boom := errors.New("boom")
	f := &fakeConversations{rows: map[string]bool{}, createErr: boom}
	err := newGroupConversationDB(f).CreateGroupChatConversation(context.Background(), "g1", []string{"a"}, groupConversation(), nil)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if len(f.creates) != 1 {
		t.Errorf("tried %d times, want 1", len(f.creates))
	}
}

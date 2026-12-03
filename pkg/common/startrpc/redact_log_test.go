package startrpc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openimsdk/protocol/auth"
	"github.com/openimsdk/protocol/msggateway"
	"github.com/openimsdk/tools/log"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

const testCredential = "test-credential-0123456789"

func TestRedactPayloadClearsCredentialFieldsOnACopy(t *testing.T) {
	tests := []struct {
		name  string
		input proto.Message
		check func(t *testing.T, got proto.Message)
	}{
		{
			name:  "gateway login check token",
			input: &msggateway.MultiTerminalLoginCheckReq{UserID: "u1", PlatformID: 2, Token: testCredential},
			check: func(t *testing.T, got proto.Message) {
				req := got.(*msggateway.MultiTerminalLoginCheckReq)
				if req.Token != "" || req.UserID != "u1" || req.PlatformID != 2 {
					t.Fatalf("got %+v", req)
				}
			},
		},
		{
			name:  "admin secret",
			input: &auth.GetAdminTokenReq{Secret: testCredential, UserID: "admin"},
			check: func(t *testing.T, got proto.Message) {
				req := got.(*auth.GetAdminTokenReq)
				if req.Secret != "" || req.UserID != "admin" {
					t.Fatalf("got %+v", req)
				}
			},
		},
		{
			name:  "map keyed by token",
			input: &auth.GetExistingTokenResp{TokenStates: map[string]int32{testCredential: 1}},
			check: func(t *testing.T, got proto.Message) {
				if len(got.(*auth.GetExistingTokenResp).TokenStates) != 0 {
					t.Fatalf("token map kept: %+v", got)
				}
			},
		},
		{
			name: "nested repeated token keeps its siblings",
			input: &msggateway.SingleDetail{UserID: "u1", SinglePlatformToken: []*msggateway.SinglePlatformToken{
				{PlatformID: 1, Total: 2, Token: []string{testCredential, testCredential}},
			}},
			check: func(t *testing.T, got proto.Message) {
				detail := got.(*msggateway.SingleDetail)
				if len(detail.SinglePlatformToken) != 1 {
					t.Fatalf("nested message dropped: %+v", detail)
				}
				item := detail.SinglePlatformToken[0]
				if len(item.Token) != 0 || item.PlatformID != 1 || item.Total != 2 {
					t.Fatalf("got %+v", item)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := proto.Clone(tt.input)
			got, ok := redactPayload(tt.input).(proto.Message)
			if !ok {
				t.Fatalf("redacted payload is not a message")
			}
			tt.check(t, got)
			if !proto.Equal(tt.input, before) {
				t.Fatalf("the request sent over the wire was changed")
			}
			if strings.Contains(logPayload(tt.input).String(), testCredential) {
				t.Fatalf("String leaked the credential")
			}
		})
	}
}

func TestRedactPayloadLeavesOtherValuesAlone(t *testing.T) {
	if got := redactPayload("plain"); got != "plain" {
		t.Fatalf("got %v", got)
	}
	var typedNil *msggateway.MultiTerminalLoginCheckReq
	if got := redactPayload(typedNil); got != typedNil {
		t.Fatalf("typed nil changed to %v", got)
	}
	if got := redactPayload(nil); got != nil {
		t.Fatalf("nil changed to %v", got)
	}
}

func TestRPCLogsDoNotContainCredentials(t *testing.T) {
	for _, simplify := range []bool{false, true} {
		dir := t.TempDir()
		if err := log.InitLoggerFromConfig("test", "startrpc", "", "", 6, false, true, dir, 1, 24, "test", simplify); err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		req := &msggateway.MultiTerminalLoginCheckReq{UserID: "u1", PlatformID: 2, Token: testCredential}
		err := clientLoggerInterceptor(ctx, "/openim.msggateway.msgGateway/MultiTerminalLoginCheck", req, &msggateway.MultiTerminalLoginCheckResp{}, nil,
			func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
				return errors.New("node unreachable")
			})
		if err == nil {
			t.Fatal("the invoker error was swallowed")
		}
		_, _ = serverLoggerInterceptor(ctx, req, &grpc.UnaryServerInfo{FullMethod: "/openim.msggateway.msgGateway/MultiTerminalLoginCheck"},
			func(context.Context, any) (any, error) {
				return &auth.GetExistingTokenResp{TokenStates: map[string]int32{testCredential: 1}}, nil
			})
		log.Flush()
		written := readLogs(t, dir)
		if !strings.Contains(written, "rpc client response error") || !strings.Contains(written, "rpc server response success") {
			t.Fatalf("simplify=%v: expected log lines missing: %s", simplify, written)
		}
		if strings.Contains(written, testCredential) {
			t.Fatalf("simplify=%v: credential written to logs", simplify)
		}
		if !strings.Contains(written, "u1") {
			t.Fatalf("simplify=%v: non-secret request fields were lost", simplify)
		}
	}
}

func readLogs(t *testing.T, dir string) string {
	t.Helper()
	var all strings.Builder
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		all.Write(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return all.String()
}

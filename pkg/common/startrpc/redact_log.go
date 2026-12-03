package startrpc

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/openimsdk/tools/log"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// The shared tools loggers write whole RPC requests and responses. Several
// carry credentials, e.g. the gateway's cross-node MultiTerminalLoginCheck,
// whose error path is logged at production levels. These loggers keep the
// same messages and levels but log a copy with credential fields cleared;
// what goes over the wire is unchanged.

var credentialFieldWords = []string{"token", "password", "secret"}

// Bounds the walk of nested messages; a payload this deep is logged by type only.
const maxRedactedMessages = 10000

type redactedPayload struct{ Type string }

// loggedPayload defers the clone until a log line is actually written: zap
// calls String, and the simplified log mode calls Format.
type loggedPayload struct{ value any }

func logPayload(v any) loggedPayload { return loggedPayload{value: v} }

func (p loggedPayload) String() string {
	redacted := redactPayload(p.value)
	if s, ok := redacted.(fmt.Stringer); ok {
		return s.String()
	}
	return fmt.Sprintf("%+v", redacted)
}

func (p loggedPayload) Format() any {
	redacted := redactPayload(p.value)
	if f, ok := redacted.(log.LogFormatter); ok {
		return f.Format()
	}
	return redacted
}

func isCredentialField(fd protoreflect.FieldDescriptor) bool {
	name := strings.ToLower(string(fd.Name()))
	matched := false
	for _, word := range credentialFieldWords {
		if strings.Contains(name, word) {
			matched = true
			break
		}
	}
	if !matched {
		return false
	}
	if fd.IsMap() {
		return true
	}
	// Message fields such as SinglePlatformToken are walked instead, so their
	// non-secret fields stay visible.
	return fd.Kind() == protoreflect.StringKind || fd.Kind() == protoreflect.BytesKind
}

// redactPayload returns v unchanged unless it is a protobuf message; messages
// are cloned and every credential field in the clone is cleared.
func redactPayload(v any) any {
	msg, ok := v.(proto.Message)
	if !ok || msg == nil || !msg.ProtoReflect().IsValid() {
		return v
	}
	clone := proto.Clone(msg)
	stack := []protoreflect.Message{clone.ProtoReflect()}
	for visited := 0; len(stack) > 0; visited++ {
		if visited >= maxRedactedMessages {
			return redactedPayload{Type: string(msg.ProtoReflect().Descriptor().FullName())}
		}
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		var clear []protoreflect.FieldDescriptor
		current.Range(func(fd protoreflect.FieldDescriptor, value protoreflect.Value) bool {
			switch {
			case isCredentialField(fd):
				clear = append(clear, fd)
			case fd.IsMap():
				if fd.MapValue().Message() != nil {
					value.Map().Range(func(_ protoreflect.MapKey, item protoreflect.Value) bool {
						stack = append(stack, item.Message())
						return true
					})
				}
			case fd.IsList():
				if fd.Message() != nil {
					list := value.List()
					for i := 0; i < list.Len(); i++ {
						stack = append(stack, list.Get(i).Message())
					}
				}
			case fd.Message() != nil:
				stack = append(stack, value.Message())
			}
			return true
		})
		for _, fd := range clear {
			current.Clear(fd)
		}
	}
	return clone
}

func redactedClientLogger() grpc.DialOption {
	return grpc.WithChainUnaryInterceptor(clientLoggerInterceptor)
}

func redactedServerLogger() grpc.ServerOption {
	return grpc.ChainUnaryInterceptor(serverLoggerInterceptor)
}

func clientLoggerInterceptor(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	log.ZInfo(ctx, "rpc client request", "method", method, "req", logPayload(req))
	start := time.Now()
	err := invoker(ctx, method, req, reply, cc, opts...)
	if err == nil {
		log.ZInfo(ctx, "rpc client response success", "method", method, "cost", time.Since(start), "req", logPayload(req), "resp", logPayload(reply))
	} else {
		log.ZError(ctx, "rpc client response error", err, "method", method, "cost", time.Since(start), "req", logPayload(req))
	}
	return err
}

func serverLoggerInterceptor(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
	log.ZInfo(ctx, "rpc server request", "method", info.FullMethod, "req", logPayload(req))
	start := time.Now()
	resp, err = handler(ctx, req)
	if err == nil {
		log.ZInfo(ctx, "rpc server response success", "method", info.FullMethod, "cost", time.Since(start), "req", logPayload(req), "resp", logPayload(resp))
	} else {
		log.ZError(ctx, "rpc server response error", err, "method", info.FullMethod, "cost", time.Since(start), "req", logPayload(req))
	}
	return resp, err
}

package push

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pb "github.com/TheJCN/Avito-Course/internal/generated/push/v1"
)

var (
	ErrTransport = errors.New("push transport error")
	ErrClient    = errors.New("push service client error")
	ErrServer    = errors.New("push service server error")
)

type RPCError struct {
	Code codes.Code
	kind error
}

func (e *RPCError) Error() string              { return fmt.Sprintf("push service gRPC %s", e.Code) }
func (e *RPCError) Unwrap() error              { return e.kind }
func (e *RPCError) GRPCStatus() *status.Status { return status.New(e.Code, e.Error()) }

type Client struct {
	conn     *grpc.ClientConn
	client   pb.PushServiceClient
	timeout  time.Duration
	tracer   trace.Tracer
	duration metric.Float64Histogram
}

func New(address string, timeout time.Duration) (*Client, error) {
	address = strings.TrimSpace(address)
	host, port, err := net.SplitHostPort(address)
	portNumber, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || host == "" || portErr != nil || portNumber == 0 {
		return nil, errors.New("PUSH_GRPC_ADDR must be host:port")
	}
	if timeout <= 0 {
		return nil, errors.New("push request timeout must be positive")
	}
	duration, err := otel.Meter("trip-service").Float64Histogram("rpc.client.duration", metric.WithUnit("s"))
	if err != nil {
		return nil, fmt.Errorf("create push gRPC metric: %w", err)
	}
	// The course stub is a local plaintext endpoint exposed by tripgoctl.
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("create push gRPC connection: %w", err)
	}
	return &Client{
		conn: conn, client: pb.NewPushServiceClient(conn), timeout: timeout,
		tracer: otel.Tracer("trip-service/grpc"), duration: duration,
	}, nil
}

func (c *Client) RequestPosition(ctx context.Context, driverID, tripID uuid.UUID) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	const method = pb.PushService_SendPush_FullMethodName
	ctx, span := c.tracer.Start(ctx, method, trace.WithSpanKind(trace.SpanKindClient))
	defer span.End()

	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	if len(carrier) > 0 {
		md, _ := metadata.FromOutgoingContext(ctx)
		md = md.Copy()
		for k, v := range carrier {
			md.Set(k, v)
		}
		ctx = metadata.NewOutgoingContext(ctx, md)
	}

	started := time.Now()
	_, err := c.client.SendPush(ctx, &pb.SendPushRequest{
		RequestId:   uuid.NewString(),
		RecipientId: driverID.String(),
		Kind:        pb.PushKind_PUSH_KIND_REQUEST_POSITION,
		Data:        map[string]string{"trip_id": tripID.String()},
	})
	code := status.Code(err)
	attrs := []attribute.KeyValue{
		attribute.String("rpc.method", method),
		attribute.String("rpc.grpc.status_code", strconv.Itoa(int(code))),
	}
	c.duration.Record(ctx, time.Since(started).Seconds(), metric.WithAttributes(attrs...))
	span.SetAttributes(attrs...)
	if err == nil {
		return nil
	}
	span.SetStatus(otelcodes.Error, code.String())
	return classify(code)
}

func classify(code codes.Code) error {
	var kind error
	switch code {
	case codes.DeadlineExceeded, codes.Canceled:
		kind = ErrTransport
	case codes.InvalidArgument, codes.NotFound, codes.AlreadyExists, codes.PermissionDenied,
		codes.Unauthenticated, codes.ResourceExhausted, codes.FailedPrecondition, codes.OutOfRange:
		kind = ErrClient
	default:
		kind = ErrServer
	}
	return &RPCError{Code: code, kind: kind}
}

func (c *Client) Close() error { return c.conn.Close() }

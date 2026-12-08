package push

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	pb "github.com/TheJCN/Avito-Course/internal/generated/push/v1"
)

type stub struct {
	pb.UnimplementedPushServiceServer
	send func(context.Context, *pb.SendPushRequest) (*pb.SendPushResponse, error)
}

func (s stub) SendPush(ctx context.Context, req *pb.SendPushRequest) (*pb.SendPushResponse, error) {
	return s.send(ctx, req)
}

func listenPush(t *testing.T, implementation pb.PushServiceServer) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	pb.RegisterPushServiceServer(server, implementation)
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		if err := <-done; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Error(err)
		}
	})
	return listener.Addr().String()
}

func connectPush(t *testing.T, address string, timeout time.Duration) *Client {
	t.Helper()
	c, err := New(address, timeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	return c
}

func TestRequestPositionUsesOneConnectionAndPropagatesTrace(t *testing.T) {
	previousTracer := otel.GetTracerProvider()
	previousPropagator := otel.GetTextMapPropagator()
	provider := sdktrace.NewTracerProvider()
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTextMapPropagator(previousPropagator)
		otel.SetTracerProvider(previousTracer)
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	type observed struct {
		request     *pb.SendPushRequest
		addr        string
		traceparent string
	}
	seen := make(chan observed, 2)
	addr := listenPush(t, stub{send: func(ctx context.Context, req *pb.SendPushRequest) (*pb.SendPushResponse, error) {
		remote, _ := peer.FromContext(ctx)
		traceparent := metadata.ValueFromIncomingContext(ctx, "traceparent")
		if remote == nil || len(traceparent) != 1 {
			return nil, status.Error(codes.Internal, "missing request metadata")
		}
		seen <- observed{request: req, addr: remote.Addr.String(), traceparent: traceparent[0]}
		return &pb.SendPushResponse{MessageId: "accepted"}, nil
	}})
	c := connectPush(t, addr, 2*time.Second)
	ctx, span := provider.Tracer("test").Start(context.Background(), "parent")
	defer span.End()
	driverID, tripID := uuid.New(), uuid.New()
	for range 2 {
		if err := c.RequestPosition(ctx, driverID, tripID); err != nil {
			t.Fatal(err)
		}
	}
	a, b := <-seen, <-seen
	if a.addr != b.addr {
		t.Fatal("expected same gRPC connection")
	}
	if a.request.GetRequestId() == b.request.GetRequestId() {
		t.Fatal("expected unique request IDs")
	}
	for _, o := range []observed{a, b} {
		if _, err := uuid.Parse(o.request.GetRequestId()); err != nil {
			t.Fatal(err)
		}
		if o.request.GetRecipientId() != driverID.String() || o.request.GetKind() != pb.PushKind_PUSH_KIND_REQUEST_POSITION ||
			o.request.GetData()["trip_id"] != tripID.String() {
			t.Errorf("unexpected request: %v", o.request)
		}
		if !strings.HasPrefix(o.traceparent, "00-"+span.SpanContext().TraceID().String()+"-") {
			t.Error("wrong propagated trace")
		}
	}
}

func TestRequestPositionStatusAndMetric(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	old := otel.GetMeterProvider()
	otel.SetMeterProvider(provider)
	t.Cleanup(func() {
		otel.SetMeterProvider(old)
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	for _, test := range []struct {
		code codes.Code
		kind error
	}{
		{codes.InvalidArgument, ErrClient},
		{codes.ResourceExhausted, ErrClient},
		{codes.Internal, ErrServer},
		{codes.Unavailable, ErrServer},
		{codes.DeadlineExceeded, ErrTransport},
	} {
		t.Run(test.code.String(), func(t *testing.T) {
			addr := listenPush(t, stub{send: func(context.Context, *pb.SendPushRequest) (*pb.SendPushResponse, error) {
				return nil, status.Error(test.code, "private upstream detail")
			}})
			c := connectPush(t, addr, 2*time.Second)
			err := c.RequestPosition(context.Background(), uuid.New(), uuid.New())
			if !errors.Is(err, test.kind) || status.Code(err) != test.code || strings.Contains(err.Error(), "private") {
				t.Fatalf("got %v, want %s classified as %v without upstream text", err, test.code, test.kind)
			}
		})
	}
	var result metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &result); err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, scope := range result.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "rpc.client.duration" {
				continue
			}
			h, ok := m.Data.(metricdata.Histogram[float64])
			if !ok {
				t.Fatalf("expected histogram, got %T", m.Data)
			}
			for _, point := range h.DataPoints {
				if value, ok := point.Attributes.Value("rpc.grpc.status_code"); ok {
					found[value.AsString()] = true
				}
			}
		}
	}
	for _, code := range []string{"4", "8", "14"} {
		if !found[code] {
			t.Errorf("missing metric label for status %s", code)
		}
	}
}

func TestRequestPositionHonorsOwnTimeout(t *testing.T) {
	addr := listenPush(t, stub{send: func(ctx context.Context, _ *pb.SendPushRequest) (*pb.SendPushResponse, error) {
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}})
	c := connectPush(t, addr, 100*time.Millisecond)
	outer, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := c.RequestPosition(outer, uuid.New(), uuid.New())
	if status.Code(err) != codes.DeadlineExceeded || !errors.Is(err, ErrTransport) || outer.Err() != nil {
		t.Fatalf("expected gateway deadline without canceling parent: %v; parent=%v", err, outer.Err())
	}
}

func TestNewValidatesConfiguration(t *testing.T) {
	for _, address := range []string{"", "localhost", "http://push:9095", ":9095", "localhost:0"} {
		if _, err := New(address, time.Second); err == nil {
			t.Errorf("%q must fail", address)
		}
	}
	if _, err := New("localhost:9095", 0); err == nil {
		t.Fatal("non-positive timeout must fail")
	}
}
